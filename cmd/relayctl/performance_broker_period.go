package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/timeutil"
)

// Reuse the existing protected, user-authorized provisional publication contract.
// The period calculation and original flow timing are explicitly identified below.
const brokerPeriodFormula = performance.ProvisionalReconstructionFormula

var brokerPeriodMoneyPattern = regexp.MustCompile(`^[+-]?[0-9]{1,10}(\.[0-9]{1,6})?$`)

type brokerPeriodAudit struct {
	Schema  string                         `json:"schema"`
	Account string                         `json:"account_id"`
	Sources map[string]brokerStatementFile `json:"sources"`
}

type brokerPeriodPlan struct {
	Schema     string                   `json:"schema"`
	Database   string                   `json:"database"`
	Account    string                   `json:"account_id"`
	AuditPath  string                   `json:"audit_path"`
	AuditSHA   string                   `json:"audit_sha256"`
	BackupSHA  string                   `json:"backup_sha256"`
	Anchor     ledger.PerformanceNAV    `json:"anchor"`
	Dates      []string                 `json:"dates"`
	BeforeNAV  []ledger.PerformanceNAV  `json:"before_nav"`
	BeforeCash []ledger.CashLedgerEntry `json:"before_cash"`
	NAVs       []ledger.PerformanceNAV  `json:"navs"`
	NewCash    []ledger.CashLedgerEntry `json:"new_cash"`
	Operator   string                   `json:"confirmed_by"`
}

func readBrokerPeriodJSON(path, digest string, target any) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(digest) != 64 || fmt.Sprintf("%x", sha256.Sum256(body)) != digest {
		return errors.New("broker period evidence SHA256 mismatch")
	}
	return json.Unmarshal(body, target)
}

func writeBrokerPeriodFile(path string, value any) (string, error) {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", err
	}
	body = append(body, '\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err = f.Write(body); err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(body)), nil
}

func loadBrokerPeriodSources(path, digest string) (brokerPeriodAudit, []brokerFundsRow, []brokerCashFlowRow, error) {
	var audit brokerPeriodAudit
	if err := readBrokerPeriodJSON(path, digest, &audit); err != nil {
		return audit, nil, nil, err
	}
	if audit.Schema != "relay.broker_period_review.v1" || audit.Account == "" {
		return audit, nil, nil, errors.New("invalid reviewed broker period")
	}
	data := map[string]*brokerCSV{}
	for _, kind := range []string{"funds", "cash_flows", "orders", "executions", "settlements", "positions"} {
		source, ok := audit.Sources[kind]
		if !ok {
			return audit, nil, nil, fmt.Errorf("missing %s source", kind)
		}
		parsed, actual, err := readBrokerCSV(source.Path)
		if err != nil {
			return audit, nil, nil, err
		}
		if actual != source.SHA256 || len(parsed.rows) != source.Rows || source.Rows > 100000 {
			return audit, nil, nil, errors.New("broker source changed after review")
		}
		// Normalize only the documented missing balance column, never arbitrary widths.
		if kind == "cash_flows" && len(parsed.header) == 14 && parsed.header[11] == "资金余额" && parsed.header[12] == "操作摘要" {
			for i, row := range parsed.rows {
				if len(row) == 13 {
					fixed := append([]string{}, row[:11]...)
					fixed = append(fixed, "")
					parsed.rows[i] = append(fixed, row[11:]...)
				}
			}
		}
		for _, row := range parsed.rows {
			if len(row) != len(parsed.header) {
				return audit, nil, nil, errors.New("broker CSV width mismatch")
			}
			accountField := "客户号"
			if kind == "cash_flows" {
				accountField = "投资者"
			}
			owner, err := parsed.value(row, accountField)
			if err != nil || owner != audit.Account {
				return audit, nil, nil, errors.New("broker source account mismatch")
			}
			if kind == "cash_flows" {
				fundAccount, err := parsed.value(row, "资金账户")
				if err != nil || fundAccount != audit.Account+"01" {
					return audit, nil, nil, errors.New("cash account mismatch")
				}
			}
			if kind == "funds" || kind == "cash_flows" {
				fields := []string{"客户资金", "入金", "出金", "市值", "当日盈亏", "总资产"}
				if kind == "cash_flows" {
					fields = []string{"入金", "出金"}
				}
				for _, field := range fields {
					v, e := parsed.value(row, field)
					if e != nil || !brokerPeriodMoneyPattern.MatchString(v) {
						return audit, nil, nil, errors.New("missing broker monetary value")
					}
					if _, e = parseBrokerMoneyCents(v); e != nil {
						return audit, nil, nil, e
					}
				}
			}
		}
		body, err := os.ReadFile(source.Path)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(body)) != actual {
			return audit, nil, nil, errors.New("source changed while reading")
		}
		data[kind] = parsed
	}
	funds, _, err := parseBrokerFunds(data["funds"])
	if err != nil {
		return audit, nil, nil, err
	}
	flows, _, _, _, err := parseAndAuditCashFlows(data["cash_flows"], funds)
	if err != nil {
		return audit, nil, nil, err
	}
	if err = validateBrokerPeriodMoney(funds, flows); err != nil {
		return audit, nil, nil, err
	}
	return audit, funds, flows, nil
}

func validateBrokerPeriodMoney(funds []brokerFundsRow, flows []brokerCashFlowRow) error {
	if len(funds) < 2 || len(funds) > 366 || len(flows) > 100000 {
		return errors.New("period needs a prior broker asset row")
	}
	net, deposits, withdrawals := map[string]int64{}, map[string]int64{}, map[string]int64{}
	days, ids := map[string]bool{}, map[string]bool{}
	for _, row := range funds {
		for _, v := range []int64{row.TotalCents, row.CashCents, row.MarketCents, row.DepositCents, row.WithdrawalCents, row.DailyPnLCents} {
			if v <= -1_000_000_000_000 || v >= 1_000_000_000_000 {
				return errors.New("broker money exceeds audit bound")
			}
		}
		if row.TotalCents <= 0 || row.TotalCents >= 100_000_000_000_000 || row.DepositCents < 0 || row.WithdrawalCents < 0 || days[row.TradeDate] {
			return errors.New("invalid funds amount or duplicate date")
		}
		days[row.TradeDate] = true
	}
	for _, flow := range flows {
		if !days[flow.TradeDate] || flow.FlowID == "" || ids[flow.FlowID] || flow.InCents < 0 || flow.OutCents < 0 || flow.InCents >= 1_000_000_000_000 || flow.OutCents >= 1_000_000_000_000 || (flow.InCents != 0 && flow.OutCents != 0) {
			return errors.New("invalid, duplicate or out-of-period cash flow")
		}
		if parsed, err := time.Parse("15:04:05", flow.TradeTime); err != nil || parsed.Format("15:04:05") != flow.TradeTime {
			return errors.New("broker cash time is not explicit")
		}
		ids[flow.FlowID] = true
		net[flow.TradeDate] += flow.InCents - flow.OutCents
		switch flow.Subject {
		case "银证转帐存":
			if flow.InCents <= 0 || flow.OutCents != 0 {
				return errors.New("deposit legs disagree")
			}
			deposits[flow.TradeDate] += flow.InCents
		case "银证转帐取":
			if flow.OutCents <= 0 || flow.InCents != 0 {
				return errors.New("withdrawal legs disagree")
			}
			withdrawals[flow.TradeDate] += flow.OutCents
		}
	}
	for i, row := range funds {
		if row.DepositCents != deposits[row.TradeDate] || row.WithdrawalCents != withdrawals[row.TradeDate] {
			return errors.New("external cash gross legs disagree with funds")
		}
		if i == 0 {
			continue
		}
		prev := funds[i-1]
		if row.TradeDate <= prev.TradeDate || row.CashCents-prev.CashCents != net[row.TradeDate] || row.TotalCents-prev.TotalCents != row.DepositCents-row.WithdrawalCents+row.DailyPnLCents {
			return fmt.Errorf("broker cash/asset bridge differs on %s", row.TradeDate)
		}
	}
	return nil
}

func buildBrokerPeriodNAVs(anchor ledger.PerformanceNAV, funds []brokerFundsRow, flows []brokerCashFlowRow, dates []string, auditSHA string) ([]ledger.PerformanceNAV, []ledger.CashLedgerEntry, error) {
	for _, v := range []float64{anchor.CloseEconomicNAV, anchor.CumulativeNAV} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v >= 1e10 {
			return nil, nil, errors.New("invalid NAV anchor amount")
		}
	}
	if anchor.Status == "blocked" || anchor.AccountID == "" || !anchor.IsCurrent || anchor.CloseEconomicNAV <= 0 || anchor.CumulativeNAV <= 0 || len(auditSHA) != 64 {
		return nil, nil, errors.New("valid current NAV anchor required")
	}
	if err := validateBrokerPeriodMoney(funds, flows); err != nil {
		return nil, nil, err
	}
	index := -1
	for i, row := range funds {
		if compactToISODate(row.TradeDate) == anchor.TradeDate {
			index = i
		}
	}
	if index < 0 || index+1 >= len(funds) || len(dates) != len(funds)-index-1 {
		return nil, nil, errors.New("broker period/calendar does not continue anchor")
	}
	byDay := map[string][]brokerCashFlowRow{}
	for _, flow := range flows {
		if flow.Subject == "银证转帐存" || flow.Subject == "银证转帐取" {
			byDay[flow.TradeDate] = append(byDay[flow.TradeDate], flow)
		}
	}
	previous, unit := anchor.CloseEconomicNAV, anchor.CumulativeNAV
	var navs []ledger.PerformanceNAV
	var cash []ledger.CashLedgerEntry
	for i, row := range funds[index+1:] {
		day := compactToISODate(row.TradeDate)
		if day != dates[i] {
			return nil, nil, errors.New("broker dates differ from verified trading calendar")
		}
		external := centsFloat(row.DepositCents - row.WithdrawalCents)
		close := centsFloat(row.TotalCents)
		pnl := roundComparison(close - previous - external)
		basis := roundComparison(centsFloat(funds[index+i].TotalCents) - previous)
		weighted := previous
		details := []map[string]any{}
		for _, flow := range byDay[row.TradeDate] {
			at, err := time.ParseInLocation("20060102 15:04:05", flow.TradeDate+" "+flow.TradeTime, timeutil.Location())
			if err != nil {
				return nil, nil, err
			}
			amount := centsFloat(flow.InCents - flow.OutCents)
			weight := brokerFlowWeight(flow.TradeTime)
			weighted += amount * weight
			details = append(details, map[string]any{"flow_id": flow.FlowID, "amount": amount, "weight": weight, "effective_at": at, "effective_time_precision": "second", "summary": flow.Summary})
			id := "broker-cash-flow:" + anchor.AccountID + ":" + flow.FlowID
			kind := "deposit"
			if amount < 0 {
				kind = "withdraw"
			}
			cash = append(cash, ledger.CashLedgerEntry{EntryID: id, IdempotencyKey: id, AccountID: anchor.AccountID, TradeDate: day,
				LedgerType: kind, FlowClass: "external_flow", Currency: "CNY", Amount: amount, CashBucket: "broker_total_cash", CounterpartyBucket: "bank", EffectiveAt: at,
				Status: "draft", Source: "broker_period_recovery", Description: "Broker CSV external flow with original identity and time",
				RawPayload: map[string]any{"broker_flow_id": flow.FlowID, "audit_sha256": auditSHA, "broker_time_provided": true, "summary": flow.Summary}})
		}
		weighted = roundComparison(weighted)
		if weighted <= 0 || math.IsNaN(weighted) || math.IsInf(weighted, 0) {
			return nil, nil, errors.New("nonpositive return capital; no denominator fallback")
		}
		rate := roundBrokerRatio(pnl / weighted)
		unit = roundBrokerRatio(unit * (1 + rate))
		flags := []string{"user_authorized_provisional_reconstruction", "broker_statement_period_recovery", "account_ledger_not_fully_reconciled", "private_settlement_coverage_unverified", "etf_asset_inclusion_unverified", "strategy_attribution_pending"}
		if basis != 0 {
			flags = append(flags, "opening_basis_adjustment_disclosed")
		}
		navs = append(navs, ledger.PerformanceNAV{AccountID: anchor.AccountID, TradeDate: day, IsCurrent: true, Status: "provisional", FormulaVersion: brokerPeriodFormula,
			OpenEconomicNAV: previous, ExternalNetFlow: external, AccountDayPnL: pnl, CloseEconomicNAV: close, ReturnDenominator: weighted, DailyReturn: rate, CumulativeNAV: unit,
			QualityFlags: flags, Source: "relay.broker_period_recovery",
			PnLComponents: map[string]any{"account_ledger_verified": false, "continuity_verified": true,
				"authorization": map[string]any{"approved": true, "scope": "provisional_only", "evidence_type": "user_requested_broker_csv_recovery"},
				"broker_statement": map[string]any{"reported_close_asset": close, "reported_open_asset": centsFloat(funds[index+i].TotalCents),
					"reported_daily_pnl": centsFloat(row.DailyPnLCents), "cash_total": centsFloat(row.CashCents), "reported_market_value": centsFloat(row.MarketCents), "market_value": centsFloat(row.MarketCents),
					"reported_deposit": centsFloat(row.DepositCents), "reported_withdrawal": centsFloat(row.WithdrawalCents), "external_flow_details": details, "source_row": row.RowNumber, "audit_sha256": auditSHA},
				"recovery": map[string]any{"scope": "account_level_broker_period_only", "calculation_method": "broker_period_with_original_cash_time.v1", "opening_basis_adjustment": basis, "anchor_date": anchor.TradeDate, "anchor_version": anchor.Version,
					"anchor_quality_flags": anchor.QualityFlags, "final_settlement_verified": false, "asset_inclusion_verified": false, "cost_ledger_rebuilt": false, "recurring_import": false,
					"return_weight_policy": "modified_dietz_0930_1500_broker_cash_time"},
				"market_valuation": map[string]any{"price_source": "broker_statement", "close_visible_cash": centsFloat(row.CashCents), "close_position_value": centsFloat(row.MarketCents),
					"broker_reported_other_asset": centsFloat(row.TotalCents - row.CashCents - row.MarketCents), "broker_cost_usage": "excluded"}}})
		previous = close
	}
	return navs, cash, nil
}

func brokerPeriodCurrent(ctx context.Context, tx *sql.Tx, account string) ([]ledger.PerformanceNAV, []ledger.CashLedgerEntry, error) {
	repo := ledger.NewRepository(tx)
	navs, err := repo.ListPerformanceNAVs(ctx, account, "", "")
	if err != nil {
		return nil, nil, err
	}
	cash, err := repo.ListCashLedgerEntries(ctx, ledger.CashLedgerQuery{AccountID: account, FlowClass: "external_flow", Limit: 1000})
	if err != nil {
		return nil, nil, err
	}
	if len(cash) >= 1000 {
		return nil, nil, errors.New("cash evidence may be truncated")
	}
	return navs, cash, nil
}

func brokerPeriodBackup(ctx context.Context, tx *sql.Tx, account string) (json.RawMessage, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT jsonb_build_object('schema','relay.broker_period_backup.v1','account_id',$1::text,'database',current_database(),
	'captured_at',statement_timestamp(),'nav',COALESCE((SELECT jsonb_agg(to_jsonb(n) ORDER BY trade_date,version) FROM performance_nav_versions n WHERE account_id=$1),'[]'::jsonb),
	'cash',COALESCE((SELECT jsonb_agg(to_jsonb(c) ORDER BY cash_ledger_pk) FROM cash_ledger c WHERE account_id=$1),'[]'::jsonb),
	'account',(SELECT to_jsonb(a) FROM accounts a WHERE account_id=$1))`, account).Scan(&raw)
	return json.RawMessage(raw), err
}

func applyBrokerPeriod(ctx context.Context, tx *sql.Tx, p brokerPeriodPlan, planSHA string) (int, int, error) {
	if p.Schema != "relay.broker_period_plan.v1" || p.Account != p.Anchor.AccountID || p.Operator == "" || len(planSHA) != 64 {
		return 0, 0, errors.New("invalid broker period plan")
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE performance_nav_versions, cash_ledger IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return 0, 0, err
	}
	current, cash, err := brokerPeriodCurrent(ctx, tx, p.Account)
	if err != nil {
		return 0, 0, err
	}
	audit, funds, flows, err := loadBrokerPeriodSources(p.AuditPath, p.AuditSHA)
	if err != nil {
		return 0, 0, err
	}
	if audit.Account != p.Account {
		return 0, 0, errors.New("plan account differs from evidence")
	}
	expected, expectedCash, err := buildBrokerPeriodNAVs(p.Anchor, funds, flows, p.Dates, p.AuditSHA)
	if err != nil {
		return 0, 0, err
	}
	if reconstructionSHA(expected) != reconstructionSHA(p.NAVs) || reconstructionSHA(expectedCash) != reconstructionSHA(p.NewCash) {
		return 0, 0, errors.New("plan arithmetic differs from verified source")
	}
	if reconstructionSHA(current) != reconstructionSHA(p.BeforeNAV) || reconstructionSHA(cash) != reconstructionSHA(p.BeforeCash) {
		// A retry may observe a committed result after losing the CLI response.
		if brokerPeriodAlreadyApplied(p, current, cash, planSHA) {
			return 0, 0, nil
		}
		return 0, 0, errors.New("NAV/cash changed since review; no overwrite")
	}
	if len(current) == 0 || reconstructionSHA(current[len(current)-1]) != reconstructionSHA(p.Anchor) {
		return 0, 0, errors.New("anchor is no longer the last current NAV")
	}
	for _, row := range cash {
		if row.TradeDate > p.Anchor.TradeDate && row.TradeDate <= p.Dates[len(p.Dates)-1] && row.Status != "voided" {
			return 0, 0, errors.New("existing external flow inside recovery period requires explicit reconciliation")
		}
	}
	repo := ledger.NewRepository(tx)
	for _, entry := range expectedCash {
		entry.CreatedBy = p.Operator
		entry.RawPayload["plan_sha256"] = planSHA
		created, e := repo.CreateCashLedgerEntry(ctx, entry)
		if e != nil {
			return 0, 0, e
		}
		if _, e = repo.ConfirmCashLedgerEntry(ctx, p.Account, created.EntryID, p.Operator, timeutil.Now()); e != nil {
			return 0, 0, e
		}
	}
	for _, nav := range expected {
		nav.Source = "relay.broker_period_recovery:" + planSHA
		nav.PnLComponents["publication"] = map[string]any{"plan_sha256": planSHA, "backup_sha256": p.BackupSHA, "confirmed_by": p.Operator}
		if _, e := repo.UpsertPerformanceNAV(ctx, nav); e != nil {
			return 0, 0, e
		}
	}
	return len(expected), len(expectedCash), nil
}

func brokerPeriodAlreadyApplied(p brokerPeriodPlan, navs []ledger.PerformanceNAV, cash []ledger.CashLedgerEntry, digest string) bool {
	if len(navs) != len(p.BeforeNAV)+len(p.NAVs) || len(cash) != len(p.BeforeCash)+len(p.NewCash) {
		return false
	}
	if reconstructionSHA(navs[:len(p.BeforeNAV)]) != reconstructionSHA(p.BeforeNAV) {
		return false
	}
	for i, want := range p.NAVs {
		got := navs[len(p.BeforeNAV)+i]
		if got.AccountID != p.Account || got.TradeDate != want.TradeDate || !got.IsCurrent {
			return false
		}
		want.Source = "relay.broker_period_recovery:" + digest
		want.PnLComponents = clonePeriodComponents(want.PnLComponents)
		want.PnLComponents["publication"] = map[string]any{"plan_sha256": digest, "backup_sha256": p.BackupSHA, "confirmed_by": p.Operator}
		if !sameProvisionalNAV(got, want) {
			return false
		}
	}
	byID := map[string]ledger.CashLedgerEntry{}
	for _, row := range cash {
		byID[row.EntryID] = row
	}
	for _, old := range p.BeforeCash {
		if reconstructionSHA(byID[old.EntryID]) != reconstructionSHA(old) {
			return false
		}
	}
	for _, want := range p.NewCash {
		got, ok := byID[want.EntryID]
		payload := clonePeriodComponents(want.RawPayload)
		payload["plan_sha256"] = digest
		if !ok || got.AccountID != p.Account || got.Status != "confirmed" || got.FlowClass != want.FlowClass || got.TradeDate != want.TradeDate || got.Amount != want.Amount || !got.EffectiveAt.Equal(want.EffectiveAt) ||
			got.IdempotencyKey != want.IdempotencyKey || got.Currency != want.Currency || got.LedgerType != want.LedgerType || got.CashBucket != want.CashBucket || got.CounterpartyBucket != want.CounterpartyBucket ||
			got.Source != want.Source || got.Description != want.Description || got.CreatedBy != p.Operator || got.ConfirmedBy != p.Operator || got.ConfirmedAt.IsZero() || reconstructionSHA(got.RawPayload) != reconstructionSHA(payload) {
			return false
		}
	}
	return true
}

func clonePeriodComponents(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func runBrokerPeriodRecovery(args []string) error {
	f := flag.NewFlagSet("performance-broker-period-recover", flag.ContinueOnError)
	configPath := f.String("config", "", "production config")
	auditPath := f.String("audit", "", "reviewed audit JSON")
	auditSHA := f.String("audit-sha256", "", "audit SHA256")
	output := f.String("output", "", "new private plan/result file")
	backup := f.String("backup", "", "new scoped backup on preview; pinned existing backup on apply")
	backupSHA := f.String("backup-sha256", "", "backup SHA256 for apply")
	planPath := f.String("plan", "", "reviewed plan for apply")
	planSHA := f.String("plan-sha256", "", "plan SHA256 for apply")
	operator := f.String("confirmed-by", "", "operator recording user-authorized provisional recovery")
	apply := f.Bool("apply", false, "append only reviewed provisional NAV and exact external cash flows")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *configPath == "" || *output == "" || *backup == "" || strings.TrimSpace(*operator) == "" {
		return errors.New("config/output/backup/confirmed-by required")
	}
	if *apply {
		if *planPath == "" || len(*planSHA) != 64 || len(*backupSHA) != 64 {
			return errors.New("apply requires pinned plan and backup")
		}
	} else if *auditPath == "" || len(*auditSHA) != 64 {
		return errors.New("preview requires pinned audit")
	}
	if _, err := os.Lstat(*output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("output already exists")
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if cfg.Service.Environment != config.EnvironmentProduction || cfg.Database.ExpectedName != "relay_trader" {
		return errors.New("production identity required; no environment switching")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := openPerformanceDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: !*apply, Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var database string
	if err = tx.QueryRowContext(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		return err
	}
	if database != cfg.Database.ExpectedName {
		return errors.New("database mismatch")
	}
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='5s'`); err != nil {
		return err
	}
	var p brokerPeriodPlan
	if *apply {
		if err = readBrokerPeriodJSON(*planPath, *planSHA, &p); err != nil {
			return err
		}
		var b struct {
			Schema   string `json:"schema"`
			Account  string `json:"account_id"`
			Database string `json:"database"`
		}
		if err = readBrokerPeriodJSON(*backup, *backupSHA, &b); err != nil {
			return err
		}
		if b.Schema != "relay.broker_period_backup.v1" || b.Account != p.Account || b.Database != database || p.BackupSHA != *backupSHA || p.Database != database || p.Operator != *operator {
			return errors.New("backup/plan/operator mismatch")
		}
		n, c, e := applyBrokerPeriod(ctx, tx, p, *planSHA)
		if e != nil {
			return e
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		result := map[string]any{"committed": true, "nav_rows_written": n, "cash_rows_written": c, "account_id": p.Account, "date_to": p.Dates[len(p.Dates)-1], "plan_sha256": *planSHA, "status": "provisional", "broker_commands": 0, "account_permissions_changed": false}
		if _, err = writeBrokerPeriodFile(*output, result); err != nil {
			return fmt.Errorf("transaction committed; result write failed; inspect original plan before retry: %w", err)
		}
		return writeJSON(result)
	}
	audit, funds, flows, err := loadBrokerPeriodSources(*auditPath, *auditSHA)
	if err != nil {
		return err
	}
	navs, cash, err := brokerPeriodCurrent(ctx, tx, audit.Account)
	if err != nil {
		return err
	}
	if len(navs) == 0 {
		return errors.New("existing current NAV anchor required; no inception fabrication")
	}
	anchor := navs[len(navs)-1]
	client, err := market.NewMeridianClient(cfg.Market)
	if err != nil {
		return err
	}
	start, err := time.ParseInLocation("2006-01-02", anchor.TradeDate, timeutil.Location())
	if err != nil {
		return err
	}
	last := compactToISODate(funds[len(funds)-1].TradeDate)
	var dates []string
	for day := start.AddDate(0, 0, 1); day.Format("2006-01-02") <= last; day = day.AddDate(0, 0, 1) {
		cal, e := client.TradingDayStatus(ctx, day.Format("20060102"))
		if e != nil {
			return e
		}
		if !cal.IsTradingDayKnown {
			return errors.New("trading calendar unverified")
		}
		if cal.IsTradingDay {
			dates = append(dates, day.Format("2006-01-02"))
		}
	}
	p = brokerPeriodPlan{Schema: "relay.broker_period_plan.v1", Database: database, Account: audit.Account, AuditPath: *auditPath, AuditSHA: *auditSHA, Anchor: anchor, Dates: dates, BeforeNAV: navs, BeforeCash: cash, Operator: *operator}
	p.NAVs, p.NewCash, err = buildBrokerPeriodNAVs(anchor, funds, flows, dates, *auditSHA)
	if err != nil {
		return err
	}
	for _, entry := range cash {
		if entry.TradeDate > anchor.TradeDate && entry.TradeDate <= last && entry.Status != "voided" {
			return errors.New("existing external cash in target period requires review")
		}
	}
	b, err := brokerPeriodBackup(ctx, tx, audit.Account)
	if err != nil {
		return err
	}
	p.BackupSHA, err = writeBrokerPeriodFile(*backup, b)
	if err != nil {
		return err
	}
	digest, err := writeBrokerPeriodFile(*output, p)
	if err != nil {
		return err
	}
	return writeJSON(map[string]any{"plan": *output, "plan_sha256": digest, "backup_sha256": p.BackupSHA, "account_id": p.Account, "nav_rows": len(p.NAVs), "cash_rows": len(p.NewCash), "date_to": last, "database_writes": 0, "status": "provisional_preview"})
}
