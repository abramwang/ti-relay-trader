package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbmigrations "ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/ledger"
)

func periodFixture() (ledger.PerformanceNAV, []brokerFundsRow, []brokerCashFlowRow) {
	anchor := ledger.PerformanceNAV{AccountID: "period-a", TradeDate: "2026-11-13", Version: 1, IsCurrent: true, Status: "provisional", CloseEconomicNAV: 999.99, CumulativeNAV: 1, OpenEconomicNAV: 1000, FormulaVersion: "fixture", Source: "fixture"}
	funds := []brokerFundsRow{{TradeDate: "20261113", CashCents: 100000, TotalCents: 100000, RowNumber: 2},
		{TradeDate: "20261116", CashCents: 90000, TotalCents: 91000, DailyPnLCents: 1000, WithdrawalCents: 10000, MarketCents: 1000, RowNumber: 3}}
	flows := []brokerCashFlowRow{{TradeDate: "20261116", TradeTime: "09:18:43", FlowID: "00009", Subject: "银证转帐取", OutCents: 10000, Summary: "fixture"}}
	return anchor, funds, flows
}

func TestBrokerPeriodExactCashAndOpeningBasis(t *testing.T) {
	a, f, c := periodFixture()
	navs, cash, err := buildBrokerPeriodNAVs(a, f, c, []string{"2026-11-16"}, strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	n := navs[0]
	if n.OpenEconomicNAV != 999.99 || n.CloseEconomicNAV != 910 || n.ExternalNetFlow != -100 || n.AccountDayPnL != 10.01 || n.ReturnDenominator != 899.99 {
		t.Fatalf("wrong money: %+v", n)
	}
	if n.PnLComponents["recovery"].(map[string]any)["opening_basis_adjustment"] != .01 || n.Status != "provisional" || n.PnLComponents["account_ledger_verified"] != false {
		t.Fatal("basis/quality misrepresented")
	}
	if cash[0].EffectiveAt.Format("15:04:05-07:00") != "09:18:43+08:00" || cash[0].EntryID != "broker-cash-flow:period-a:00009" || cash[0].Status != "draft" {
		t.Fatalf("cash identity: %+v", cash[0])
	}
	if n.FormulaVersion != brokerPeriodFormula || !n.FinalizedAt.IsZero() {
		t.Fatal("finalized scope fabricated")
	}
}

func TestBrokerPeriodGuards(t *testing.T) {
	for _, name := range []string{"duplicate_cash", "missing_time", "cash_bridge", "asset_bridge", "calendar_gap", "gross_legs", "nan_anchor", "blocked_anchor", "missing_anchor"} {
		t.Run(name, func(t *testing.T) {
			a, f, c := periodFixture()
			dates := []string{"2026-11-16"}
			switch name {
			case "duplicate_cash":
				c = append(c, c[0])
			case "missing_time":
				c[0].TradeTime = ""
			case "cash_bridge":
				f[1].CashCents++
			case "asset_bridge":
				f[1].DailyPnLCents++
			case "calendar_gap":
				dates = []string{"2026-11-14", "2026-11-16"}
			case "gross_legs":
				f[1].DepositCents = 1
				f[1].WithdrawalCents++
			case "nan_anchor":
				a.CloseEconomicNAV = math.NaN()
			case "blocked_anchor":
				a.Status = "blocked"
			case "missing_anchor":
				a.TradeDate = "2026-11-12"
			}
			if _, _, err := buildBrokerPeriodNAVs(a, f, c, dates, strings.Repeat("a", 64)); err == nil {
				t.Fatal("unsafe recovery accepted")
			}
		})
	}
}

func TestBrokerPeriodIntradayFlowAndNoCapitalFallback(t *testing.T) {
	a, f, c := periodFixture()
	a.CloseEconomicNAV = 1000
	c[0].TradeTime = "12:15:00"
	n, _, err := buildBrokerPeriodNAVs(a, f, c, []string{"2026-11-16"}, strings.Repeat("a", 64))
	if err != nil || n[0].ReturnDenominator != 950 {
		t.Fatalf("weight: %v %+v", err, n)
	}
	c[0].TradeTime = "15:15:26"
	n, _, err = buildBrokerPeriodNAVs(a, f, c, []string{"2026-11-16"}, strings.Repeat("a", 64))
	if err != nil || n[0].ReturnDenominator != 1000 {
		t.Fatal("post-close flow altered return capital")
	}
	a.CloseEconomicNAV = 100
	c[0].TradeTime = "09:00:00"
	if _, _, err = buildBrokerPeriodNAVs(a, f, c, []string{"2026-11-16"}, strings.Repeat("a", 64)); err == nil {
		t.Fatal("nonpositive denominator accepted")
	}
}

func TestBrokerPeriodPrivateFileAndCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	digest, err := writeBrokerPeriodFile(path, map[string]string{"kind": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0600 {
		t.Fatal("nonprivate output")
	}
	if _, err = writeBrokerPeriodFile(path, nil); err == nil {
		t.Fatal("overwrote evidence")
	}
	var got map[string]string
	if err = readBrokerPeriodJSON(path, digest, &got); err != nil {
		t.Fatal(err)
	}
	if err = readBrokerPeriodJSON(path, strings.Repeat("0", 64), &got); err == nil {
		t.Fatal("wrong hash accepted")
	}
	for _, args := range [][]string{nil, {"-apply"}, {"-config", "unused", "-output", "unused", "-backup", "unused", "-confirmed-by", "operator", "-apply"}} {
		if runBrokerPeriodRecovery(args) == nil {
			t.Fatal("unsafe CLI accepted")
		}
	}
}

func periodSourceFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	a := brokerPeriodAudit{Schema: "relay.broker_period_review.v1", Account: "period-a", Sources: map[string]brokerStatementFile{}}
	bodies := map[string]string{
		"funds":      "客户号,客户资金,入金,出金,市值,当日盈亏,总资产,交易日,\nperiod-a,1000,0,0,0,0,1000,20261113,\nperiod-a,900,0,100,10,10,910,20261116,\n",
		"cash_flows": "交易日期,交易时间,资金账户,流水号,股票代码,股票名称,业务科目,投资者,名称,入金,出金,资金余额,操作摘要,\n20261116,09:18:43,period-a01,00009,,,银证转帐取,period-a,fixture,0,100,fixture,\n",
	}
	for _, kind := range []string{"funds", "cash_flows", "orders", "executions", "settlements", "positions"} {
		body := bodies[kind]
		if body == "" {
			body = "客户号,\nperiod-a,\n"
		}
		path := filepath.Join(root, kind+".csv")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		rows := strings.Count(body, "\n") - 1
		a.Sources[kind] = brokerStatementFile{Path: path, SHA256: fmtPeriodSHA([]byte(body)), Rows: rows}
	}
	path := filepath.Join(root, "audit.json")
	digest, err := writeBrokerPeriodFile(path, a)
	if err != nil {
		t.Fatal(err)
	}
	return path, digest
}

func fmtPeriodSHA(body []byte) string { return fmt.Sprintf("%x", sha256.Sum256(body)) }

func TestBrokerPeriodSources(t *testing.T) {
	path, digest := periodSourceFixture(t)
	a, f, c, err := loadBrokerPeriodSources(path, digest)
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 2 || len(c) != 1 || c[0].FlowID != "00009" {
		t.Fatal("cash shape or ID lost")
	}
	if err = os.WriteFile(a.Sources["funds"].Path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = loadBrokerPeriodSources(path, digest); err == nil {
		t.Fatal("changed original accepted")
	}
}

func TestBrokerPeriodRetryChecksCashIdentityAndEvidence(t *testing.T) {
	for _, changed := range []string{"unchanged", "currency", "idempotency", "type", "source", "evidence", "confirmation"} {
		t.Run(changed, func(t *testing.T) {
			a, funds, flows := periodFixture()
			navs, cash, err := buildBrokerPeriodNAVs(a, funds, flows, []string{"2026-11-16"}, strings.Repeat("a", 64))
			if err != nil {
				t.Fatal(err)
			}
			p := brokerPeriodPlan{Account: a.AccountID, Anchor: a, BeforeNAV: []ledger.PerformanceNAV{a}, NAVs: navs, NewCash: cash, Operator: "fixture", BackupSHA: strings.Repeat("b", 64)}
			digest := strings.Repeat("c", 64)
			nav := navs[0]
			nav.PnLComponents = clonePeriodComponents(nav.PnLComponents)
			nav.Source = "relay.broker_period_recovery:" + digest
			nav.PnLComponents["publication"] = map[string]any{"plan_sha256": digest, "backup_sha256": p.BackupSHA, "confirmed_by": p.Operator}
			entry := cash[0]
			entry.RawPayload = clonePeriodComponents(entry.RawPayload)
			entry.RawPayload["plan_sha256"] = digest
			entry.Status, entry.CreatedBy, entry.ConfirmedBy = "confirmed", p.Operator, p.Operator
			entry.ConfirmedAt = time.Now()
			switch changed {
			case "currency":
				entry.Currency = "USD"
			case "idempotency":
				entry.IdempotencyKey = "different"
			case "type":
				entry.LedgerType = "deposit"
			case "source":
				entry.Source = "different"
			case "evidence":
				entry.RawPayload["broker_flow_id"] = "different"
			case "confirmation":
				entry.ConfirmedAt = time.Time{}
			}
			if brokerPeriodAlreadyApplied(p, []ledger.PerformanceNAV{a, nav}, []ledger.CashLedgerEntry{entry}, digest) != (changed == "unchanged") {
				t.Fatal("cash change was not distinguished from a completed retry")
			}
		})
	}
}

func TestBrokerPeriodPostgres(t *testing.T) {
	dsn := os.Getenv("RELAY_BROKER_PERIOD_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var user string
	var local bool
	if err = db.QueryRowContext(ctx, `SELECT current_user, inet_server_addr() IS NULL`).Scan(&user, &local); err != nil || user != "relay_period_test" || !local {
		t.Fatal("disposable local cluster required")
	}
	old, _ := os.Getwd()
	if err = os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	migrations, _, err := loadResearchMigration()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if _, err = dbmigrations.NewRunner(db).Up(ctx, migrations[:32]); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO accounts(account_id,broker_id) VALUES('period-a','huaxin'),('period-b','huaxin')`); err != nil {
		t.Fatal(err)
	}
	a, f, c := periodFixture()
	repo := ledger.NewRepository(db)
	a, err = repo.UpsertPerformanceNAV(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	path, sha := periodSourceFixture(t)
	navs, flows, err := buildBrokerPeriodNAVs(a, f, c, []string{"2026-11-16"}, sha)
	if err != nil {
		t.Fatal(err)
	}
	p := brokerPeriodPlan{Schema: "relay.broker_period_plan.v1", Account: a.AccountID, Anchor: a, BeforeNAV: []ledger.PerformanceNAV{a}, BeforeCash: []ledger.CashLedgerEntry{}, Dates: []string{"2026-11-16"}, NAVs: navs, NewCash: flows, AuditPath: path, AuditSHA: sha, Operator: "fixture", BackupSHA: strings.Repeat("b", 64)}
	digest := strings.Repeat("c", 64)
	for _, commit := range []bool{false, true} {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		n, c, e := applyBrokerPeriod(ctx, tx, p, digest)
		if e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
		if n != 1 || c != 1 {
			t.Fatal("unexpected write count")
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		var count int
		if err = db.QueryRowContext(ctx, `SELECT count(*) FROM cash_ledger WHERE account_id='period-a'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if (!commit && count != 0) || (commit && count != 1) {
			t.Fatal("transaction not atomic")
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	n, cnt, err := applyBrokerPeriod(ctx, tx, p, digest)
	if err != nil || n != 0 || cnt != 0 {
		t.Fatalf("repeat did not recognize commit: %d/%d %v", n, cnt, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err = db.QueryRowContext(ctx, `SELECT to_jsonb(n) FROM performance_nav_versions n WHERE account_id='period-a' AND trade_date='2026-11-13'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj["is_current"] != true || obj["version"] != float64(1) {
		t.Fatal("old NAV replaced")
	}
	if _, err = db.ExecContext(ctx, `UPDATE performance_nav_versions SET account_day_pnl=account_day_pnl+1 WHERE account_id='period-a' AND trade_date='2026-11-16'`); err != nil {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, _, err = applyBrokerPeriod(ctx, tx, p, digest); err == nil {
		t.Fatal("modified publication accepted as retry")
	}
}
