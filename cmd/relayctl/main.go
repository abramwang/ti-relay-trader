package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"ti-relay-trader/internal/config"
	dbmigrations "ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	relayperformance "ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "huaxin-query-review":
		if err := runHuaxinQueryReview(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "securities-snapshot":
		if err := runSecuritiesSnapshot(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "terminal-test-refresh":
		if err := runTerminalTestRefresh(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "test-order-access":
		if err := runHuaxinTrialAccess(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "test-order-trial":
		if err := runHuaxinTrial(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "test-receipts-review":
		if err := runTestReceiptsReview(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "test-receipts-query":
		if err := runTestReceiptsQuery(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "performance-scope-check":
		if err := runPerformanceScopeCheck(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "account-handoff-check", "test-receipts-prepare":
		if err := runHandoffCommand(os.Args[1], os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "account-routes-check":
		if err := runAccountRoutesCheck(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "performance-broker-period-recover":
		if err := runBrokerPeriodRecovery(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "ledger-receipts":
		if err := runLedgerReceipts(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "performance-daily-cost-publish":
		if err := runDailyCostPublish(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "performance-fuying13-daily-review":
		if err := runFuyingDailyReview(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "performance-cycle-review-publish":
		if err := runCycleReviewPublish(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "performance-provisional-recovery-20261115":
		if err := runProvisionalRecovery(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-provisional-recovery-20261115: %v\n", err)
			os.Exit(1)
		}
	case "performance-core-cost-publish":
		if err := runCoreCostPublish(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-core-cost-publish: %v\n", err)
			os.Exit(1)
		}
	case "performance-cost-continue":
		if err := runCostContinuation(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-cost-continue: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-transfer-preview-20261115":
		if err := runFuyingTransferPreview(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl transfer preview: %v\n", err)
			os.Exit(1)
		}
	case "performance-research-query-evidence":
		if err := runResearchQueryEvidence(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-research-query-evidence: %v\n", err)
			os.Exit(1)
		}
	case "performance-research-input-replay":
		if err := runResearchInputReplay(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-research-input-replay: %v\n", err)
			os.Exit(1)
		}
	case "performance-research-source-check":
		if err := runResearchSourceCheck(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-research-source-check: %v\n", err)
			os.Exit(1)
		}
	case "performance-research-cost-compare":
		if err := runResearchCostCompare(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-research-cost-compare: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-cost-import-20261114":
		if err := runFuyingResearchImport(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-cost-import-20261114: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-remaining-audit-20261113":
		if err := runFuyingRemainingAudit(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-remaining-audit-20261113: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-cost-continuity-20261113":
		if err := runFuyingCostContinuity(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-cost-continuity-20261113: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-split-audit-20261113":
		if err := runFuyingSplitAudit(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-split-audit-20261113: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-cash-timing-20261113":
		if err := runFuyingCashTiming(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-cash-timing-20261113: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-repo-bridge-20261112":
		if err := runFuyingRepoBridge(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-repo-bridge-20261112: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-cash-review-20261111":
		if err := runFuyingCashReview(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-cash-review-20261111: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-review-20261110":
		if err := runFuying13Review20261110(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-review-20261110: %v\n", err)
			os.Exit(1)
		}
	case "performance-etf-transfer-review":
		if err := runETFTransferReview(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-etf-transfer-review: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-continuous-recovery":
		if err := runFuyingContinuousRecovery(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-continuous-recovery: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-carveout-publish":
		if err := runFuyingCarveoutPublication(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-carveout-publish: %v\n", err)
			os.Exit(1)
		}
	case "performance-fuying13-recovery-20261019":
		if err := runFuying13Recovery20261019(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fuying13-recovery-20261019: %v\n", err)
			os.Exit(1)
		}
	case "performance-fee-rules-publish":
		if err := runFeeRulesPublish(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-fee-rules-publish: %v\n", err)
			os.Exit(1)
		}
	case "checkpoint-review":
		if err := runCheckpointReview(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl checkpoint-review: %v\n", err)
			os.Exit(1)
		}
	case "checkpoint-reconcile":
		if err := runCheckpointReconcile(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl checkpoint-reconcile: %v\n", err)
			os.Exit(1)
		}
	case "ledger-sync":
		if err := runLedgerSync(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl ledger-sync: %v\n", err)
			os.Exit(1)
		}
	case "ledger-replay":
		if err := runLedgerReplay(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl ledger-replay: %v\n", err)
			os.Exit(1)
		}
	case "migrate":
		if err := runMigrate(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl migrate: %v\n", err)
			os.Exit(1)
		}
	case "performance-rebuild":
		if err := runPerformanceRebuild(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-rebuild: %v\n", err)
			os.Exit(1)
		}
	case "account-lifecycle-record":
		if err := runAccountLifecycleRecord(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl account-lifecycle-record: %v\n", err)
			os.Exit(1)
		}
	case "performance-gold-import":
		if err := runPerformanceGoldImport(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-gold-import: %v\n", err)
			os.Exit(1)
		}
	case "performance-gold-compare":
		if err := runPerformanceGoldCompare(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-gold-compare: %v\n", err)
			os.Exit(1)
		}
	case "performance-broker-statement":
		if err := runPerformanceBrokerStatement(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-broker-statement: %v\n", err)
			os.Exit(1)
		}
	case "performance-broker-funds-audit":
		if err := runPerformanceBrokerFundsAudit(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-broker-funds-audit: %v\n", err)
			os.Exit(1)
		}
	case "performance-broker-basis-20261110":
		if err := runBrokerBasis20261110(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-broker-basis-20261110: %v\n", err)
			os.Exit(1)
		}
	case "performance-settlement-20261110":
		if err := runSettlement20261110(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-settlement-20261110: %v\n", err)
			os.Exit(1)
		}
	case "performance-recovery-20261027":
		if err := runPerformanceRecovery20261027(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-recovery-20261027: %v\n", err)
			os.Exit(1)
		}
	case "performance-recovery-20261027-apply":
		if err := runPerformanceRecovery20261027Apply(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-recovery-20261027-apply: %v\n", err)
			os.Exit(1)
		}
	case "performance-recovery-20261016":
		if err := runPerformanceRecovery20261016(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl performance-recovery-20261016: %v\n", err)
			os.Exit(1)
		}
	case "redis-probe":
		if err := runRedisProbe(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl redis-probe: %v\n", err)
			os.Exit(1)
		}
	case "redis-scan":
		if err := runRedisScan(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl redis-scan: %v\n", err)
			os.Exit(1)
		}
	case "credentials":
		if err := runCredentials(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "relayctl credentials: %v\n", err)
			os.Exit(1)
		}
	case "-h", "--help", "help":
		usage()
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

type performanceRebuildItem struct {
	AccountID  string                             `json:"account_id"`
	TradeDate  string                             `json:"trade_date"`
	Cost       relayperformance.CostLedgerResult  `json:"cost_ledger"`
	NAV        relayperformance.EconomicNAVResult `json:"economic_nav"`
	Comparison *performanceComparison             `json:"current_comparison,omitempty"`
	Error      string                             `json:"error,omitempty"`
}

type performanceRebuildReport struct {
	DateFrom       string                   `json:"date_from"`
	DateTo         string                   `json:"date_to"`
	Persist        bool                     `json:"persist"`
	PreviewChain   bool                     `json:"preview_chain,omitempty"`
	CompareCurrent bool                     `json:"compare_current,omitempty"`
	Items          []performanceRebuildItem `json:"items"`
	SkippedDays    []string                 `json:"skipped_days,omitempty"`
}

func runPerformanceRebuild(args []string) error {
	flags := flag.NewFlagSet("performance-rebuild", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", os.Getenv(config.EnvPath), "relay YAML config path")
	accountsValue := flags.String("accounts", "", "comma-separated account ids")
	dateFromValue := flags.String("date-from", "", "first trade date, YYYYMMDD or YYYY-MM-DD")
	dateToValue := flags.String("date-to", "", "last trade date, defaults to date-from")
	persist := flags.Bool("persist", false, "publish eligible costs, NAV and reconciliation together per account and day")
	previewChain := flags.Bool("preview-chain", false, "carry eligible preview costs and NAVs in memory, with a read-only database transaction")
	compareCurrent := flags.Bool("compare-current", false, "compare chained previews with the stored cost, NAV and reconciliation in the same read-only snapshot")
	timeout := flags.Duration("timeout", 5*time.Minute, "rebuild timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *previewChain && *persist {
		return fmt.Errorf("-preview-chain cannot be combined with -persist")
	}
	if *compareCurrent && !*previewChain {
		return fmt.Errorf("-compare-current requires -preview-chain")
	}
	accounts := splitCSV(*accountsValue)
	if len(accounts) == 0 {
		return fmt.Errorf("-accounts is required")
	}
	if *persist || *compareCurrent {
		seen := make(map[string]bool, len(accounts))
		for _, account := range accounts {
			if seen[account] {
				return fmt.Errorf("duplicate account in performance batch")
			}
			seen[account] = true
		}
	}
	dateFrom, err := parseCLITradeDate(*dateFromValue)
	if err != nil {
		return fmt.Errorf("invalid date-from: %w", err)
	}
	dateTo := dateFrom
	if strings.TrimSpace(*dateToValue) != "" {
		dateTo, err = parseCLITradeDate(*dateToValue)
		if err != nil {
			return fmt.Errorf("invalid date-to: %w", err)
		}
	}
	if dateTo.Before(dateFrom) {
		return fmt.Errorf("date-to must not be before date-from")
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", cfg.Database.DSN)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return err
	}
	marketClient, err := market.NewMeridianClient(cfg.Market)
	if err != nil {
		return err
	}
	var store relayperformance.Store = ledger.NewRepository(db)
	var preview *performancePreviewStore
	var previewTx *sql.Tx
	if *previewChain {
		tx, txErr := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if txErr != nil {
			return txErr
		}
		defer tx.Rollback()
		previewTx = tx
		preview = &performancePreviewStore{Repository: ledger.NewRepository(tx), costs: make(map[string]map[string][]ledger.PositionCostState), navs: make(map[string]map[string]ledger.PerformanceNAV)}
		store = preview
	}
	options := relayperformance.ConfiguredOptions(cfg.Performance)
	options.Store, options.Calendar, options.Market = store, marketClient, marketClient
	service, err := relayperformance.New(options)
	if err != nil {
		return err
	}
	report := performanceRebuildReport{
		DateFrom:       dateFrom.Format("2006-01-02"),
		DateTo:         dateTo.Format("2006-01-02"),
		Persist:        *persist,
		PreviewChain:   *previewChain,
		CompareCurrent: *compareCurrent,
	}
	chainFailures := make(map[string]string)
	for date := dateFrom; !date.After(dateTo); date = date.AddDate(0, 0, 1) {
		dateText := date.Format("2006-01-02")
		calendar, calendarErr := marketClient.TradingDayStatus(ctx, date.Format("20060102"))
		if calendarErr != nil {
			return fmt.Errorf("trading calendar %s: %w", dateText, calendarErr)
		}
		if calendar.IsTradingDayKnown && !calendar.IsTradingDay {
			report.SkippedDays = append(report.SkippedDays, dateText)
			continue
		}
		for _, accountID := range accounts {
			item := performanceRebuildItem{AccountID: accountID, TradeDate: dateText}
			if failedDate := chainFailures[accountID]; failedDate != "" {
				item.Error = "preview chain stopped after blocked or failed date " + failedDate
				if *persist {
					item.Error = "publication chain stopped after blocked or failed date " + failedDate
				}
				report.Items = append(report.Items, item)
				continue
			}
			if *persist {
				err = publishPerformanceDay(ctx, db, options, &item)
			} else {
				err = calculatePerformanceDay(ctx, service, &item, false)
				if err == nil && *compareCurrent {
					item.Comparison, err = compareStoredPerformance(ctx, previewTx, item)
				}
			}
			if err != nil {
				item.Error = err.Error()
			}
			if preview != nil || *persist {
				if err != nil || !performanceResultPublishable(item.Cost.Status, item.NAV.Status) {
					chainFailures[accountID] = dateText
				} else if preview != nil {
					preview.remember(accountID, dateText, item.Cost.Positions, item.NAV.NAV)
				}
			}
			report.Items = append(report.Items, item)
		}
	}
	return writeJSON(report)
}

func performanceCostPublishable(status string) bool {
	status = strings.TrimSpace(status)
	return status == "calculated" || status == "estimated"
}

func performanceResultPublishable(costStatus, navStatus string) bool {
	navStatus = strings.TrimSpace(navStatus)
	return performanceCostPublishable(costStatus) &&
		(navStatus == "provisional" || navStatus == "finalized")
}

func parseCLITradeDate(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if parsed, err := time.ParseInLocation(layout, value, timeutil.Location()); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("expected YYYYMMDD or YYYY-MM-DD")
}

func runLedgerSync(args []string) error {
	flags := flag.NewFlagSet("ledger-sync", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", os.Getenv(config.EnvPath), "relay YAML config path")
	databaseURL := flags.String("database-url", os.Getenv("RELAY_DATABASE_URL"), "PostgreSQL DSN override")
	prefix := flags.String("stream-prefix", "", "override stream prefix, for example relay:prod:v1:huaxin:00030484")
	startID := flags.String("from", "0", "Redis Stream ID to read after; use 0 for backfill or $ for new messages")
	count := flags.Int64("count", 100, "maximum messages to read per stream")
	block := flags.Duration("block", 0, "optional XREAD block duration")
	roles := flags.String("roles", "reply,event", "comma-separated output stream roles to sync")
	timeout := flags.Duration("timeout", 30*time.Second, "sync timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	*cfg = redisstream.ApplyProbeEnv(*cfg)

	dsn := strings.TrimSpace(*databaseURL)
	if dsn == "" {
		dsn = strings.TrimSpace(cfg.Database.DSN)
	}
	if dsn == "" {
		return fmt.Errorf("database DSN is required; set -database-url, RELAY_DATABASE_URL, or config.database.dsn")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return err
	}

	var prefixes []string
	if strings.TrimSpace(*prefix) != "" {
		prefixes = []string{strings.TrimSpace(*prefix)}
	}

	repo := ledger.NewRepository(db)
	report, err := redisstream.SyncLedger(ctx, *cfg, repo, redisstream.LedgerSyncOptions{
		Prefixes: prefixes,
		StartID:  *startID,
		Count:    *count,
		Block:    *block,
		Roles:    splitCSV(*roles),
	})
	if err != nil {
		return err
	}
	return writeJSON(report)
}

func runLedgerReplay(args []string) error {
	flags := flag.NewFlagSet("ledger-replay", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", os.Getenv(config.EnvPath), "relay YAML config path")
	databaseURL := flags.String("database-url", os.Getenv("RELAY_DATABASE_URL"), "PostgreSQL DSN override")
	accountID := flags.String("account-id", "", "optional account filter")
	dateFrom := flags.String("date-from", "", "optional received-date lower bound, YYYY-MM-DD in Asia/Shanghai")
	dateTo := flags.String("date-to", "", "optional received-date upper bound, YYYY-MM-DD in Asia/Shanghai")
	stages := flags.String("stages", "orders,fills,transfers", "comma-separated replay stages: orders,fills,transfers")
	timeout := flags.Duration("timeout", 15*time.Minute, "replay timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	dsn := strings.TrimSpace(*databaseURL)
	if dsn == "" {
		dsn = strings.TrimSpace(cfg.Database.DSN)
	}
	if dsn == "" {
		return fmt.Errorf("database DSN is required; set -database-url, RELAY_DATABASE_URL, or config.database.dsn")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return err
	}

	repo := ledger.NewRepository(db)
	report, err := redisstream.ReplayArchivedLedger(ctx, db, repo, redisstream.ArchiveReplayOptions{
		AccountID: *accountID,
		DateFrom:  *dateFrom,
		DateTo:    *dateTo,
		Stages:    splitCSV(*stages),
	})
	if err != nil {
		return err
	}
	if err := writeJSON(report); err != nil {
		return err
	}
	for _, stage := range report.Stages {
		if stage.ErrorCount > 0 {
			return fmt.Errorf("%s replay completed with %d message errors", stage.Name, stage.ErrorCount)
		}
	}
	return nil
}

func runMigrate(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("missing migrate action: status, up, or down")
	}
	action := args[0]
	flags := flag.NewFlagSet("migrate "+action, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", os.Getenv(config.EnvPath), "relay YAML config path")
	databaseURL := flags.String("database-url", os.Getenv("RELAY_DATABASE_URL"), "PostgreSQL DSN override")
	dir := flags.String("dir", "migrations/postgres", "migration directory")
	steps := flags.Int("steps", 1, "rollback steps for down")
	timeout := flags.Duration("timeout", 30*time.Second, "database operation timeout")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	dsn := strings.TrimSpace(*databaseURL)
	if dsn == "" {
		dsn = strings.TrimSpace(cfg.Database.DSN)
	}
	if dsn == "" {
		return fmt.Errorf("database DSN is required; set -database-url, RELAY_DATABASE_URL, or config.database.dsn")
	}

	migrations, err := dbmigrations.LoadDir(*dir)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	runner, err := dbmigrations.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer runner.Close()

	switch action {
	case "status":
		statuses, err := runner.Status(ctx, migrations)
		if err != nil {
			return err
		}
		return writeJSON(statuses)
	case "up":
		applied, err := runner.Up(ctx, migrations)
		if err != nil {
			return err
		}
		return writeJSON(applied)
	case "down":
		rolledBack, err := runner.Down(ctx, migrations, *steps)
		if err != nil {
			return err
		}
		return writeJSON(rolledBack)
	default:
		return fmt.Errorf("unknown migrate action %q", action)
	}
}

func runRedisProbe(args []string) error {
	flags := flag.NewFlagSet("redis-probe", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", os.Getenv(config.EnvPath), "relay YAML config path")
	prefix := flags.String("stream-prefix", "", "override stream prefix, for example relay:prod:v1:huaxin:00030484")
	samples := flags.Int("samples", 3, "latest message summaries per stream")
	timeout := flags.Duration("timeout", 5*time.Second, "probe timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	*cfg = redisstream.ApplyProbeEnv(*cfg)

	var prefixes []string
	if strings.TrimSpace(*prefix) != "" {
		prefixes = []string{strings.TrimSpace(*prefix)}
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	report, err := redisstream.Probe(ctx, *cfg, redisstream.ProbeOptions{
		SamplesPerStream: *samples,
		Prefixes:         prefixes,
	})
	if err != nil {
		return err
	}

	return writeJSON(report)
}

func runRedisScan(args []string) error {
	flags := flag.NewFlagSet("redis-scan", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", os.Getenv(config.EnvPath), "relay YAML config path")
	pattern := flags.String("pattern", "", "Redis key pattern, defaults to relay:<redis.env>:v1:*:*")
	count := flags.Int64("count", 200, "SCAN count hint")
	timeout := flags.Duration("timeout", 10*time.Second, "scan timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	*cfg = redisstream.ApplyProbeEnv(*cfg)

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	report, err := redisstream.ScanStreams(ctx, *cfg, redisstream.StreamScanOptions{
		Pattern: *pattern,
		Count:   *count,
	})
	if err != nil {
		return err
	}
	return writeJSON(report)
}

func loadConfig(path string) (*config.Config, error) {
	if strings.TrimSpace(path) == "" {
		cfg := config.Default()
		return &cfg, nil
	}
	return config.Load(path)
}

func usage() {
	_, _ = fmt.Fprintln(os.Stderr, `relayctl commands:
  account-routes-check  Validate routing offline (-config FILE or -production-config FILE -test-config FILE; no connections or changes)
  huaxin-query-review  Read ordinary Huaxin archived page evidence (-config FILE [-profile NAME] -account ID -trade-date YYYY-MM-DD; PostgreSQL read only)
  performance-scope-check  Compare API account scope to the catalog ledger read-only (-config FILE -account ID -expect-scope SHA256)
  account-handoff-check Compare existing securities receipts read-only (-config FILE -profile NAME -legacy-config FILE [-verify-history])
  test-receipts-prepare Review TEST intake or bind existing receipts (-config FILE -profile NAME -legacy-config FILE [-bind-digest SHA256])
  test-receipts-review  Read TEST obligations, compare a manual order or verify -baseline-sources against Redis (never sends)
  test-order-access     Verify or provision a private Huaxin TEST sender offline (never sends)
  test-order-trial      Read-only Huaxin TEST order preview (trade via the main /v1/orders API)
  test-receipts-query   Inspect a Huaxin TEST query or pair (-config FILE -profile NAME -account ID -batch KEY -kind asset|positions|refresh|activity [-after-orders-heartbeat ID] [-execute])
  securities-snapshot   Ordinary TEST snapshot (-config FILE -profile NAME -account ID -trade-date YYYY-MM-DD -run-id ID -kind open|broker_close|close -batch KEY|-capture-run-id ID|-collect [-publish]; close supports read-only -verify-prices; only -collect -publish sends queries)
  account-lifecycle-record  Record evidence-backed operating dates (dry-run default; no permission or NAV change)
  checkpoint-reconcile  Audit and recover a TEST reply checkpoint with four read-only queries
  checkpoint-review  Review a historical Huaxin rejection or paired ETF event/page (default read-only)
  ledger-sync    Archive Redis reply/event streams into PostgreSQL ledger
  ledger-receipts  Plan or explicitly apply a TEST-only atomic receiver handoff
  ledger-replay  Rebuild order/fill/transfer ledgers from archived raw stream messages
  migrate        Run PostgreSQL migration status/up/down
  performance-rebuild  Rebuild trusted position costs and v2 economic NAVs
  performance-fee-rules-publish  Preview or atomically publish approved account budget rules
  performance-gold-import  Validate or import versioned manual NAV gold
  performance-gold-compare Compare database NAV gold with economic NAV previews
  performance-broker-statement  Audit a complete broker export and optionally publish confirmed account NAV
  performance-broker-period-recover  Preview or append reviewed provisional NAV from a bounded broker export
  performance-broker-funds-audit  One-time recovery of broker asset bases and external flows
  performance-broker-basis-20261110  Reviewed broker asset bases only; does not publish economic NAV
  performance-settlement-20261110  Preview or apply the reviewed November ETF settlement recovery
  performance-fuying13-review-20261110  Read-only cost continuity and cash PCF review; never publishes NAV
  performance-fuying13-cash-review-20261111  Read-only broker cash and overnight ETF cycle evidence
  performance-fuying13-cash-timing-20261113  Offline verified-source cash bridge; candidates excluded, never publishes NAV
  performance-fuying13-split-audit-20261113  Preflight or append three confirmed October 15 allocation links; never publishes NAV
  performance-fuying13-cost-continuity-20261113  Read-only cost carry and basis movement checks against the stored opening anchor
  performance-fuying13-cost-import-20261114  Preflight or archive the pinned research cost chain; isolated migration 42, never NAV
  performance-research-cost-compare  Read-only daily comparison of an explicit research version with stored costs and current audits
  performance-cost-continue  Continue a stored clean cost anchor using PG and Meridian only; read-only, no CSV or NAV publication
  performance-fuying13-daily-review  Read-only formal cost and daily attribution verification for November 10-13
  performance-daily-cost-publish  Append reviewed November 13 continuation costs; no NAV writes
  performance-core-cost-publish  Reverify and atomically publish a zero-origin cost-only recovery; explicit apply and backup required
  performance-cycle-review-publish  Publish immutable cycle review evidence, never daily NAV; apply requires backup
  performance-provisional-recovery-20261115  Authorized provisional NAV; optional reviewed broker refresh through November 13
  performance-fuying13-transfer-preview-20261115  Superseded: November 13 transfer failed; refuses the old outflow scenario
  performance-research-source-check  Observe source row changes without granting cost or NAV publication
  performance-research-input-replay  Offline replay of sealed research inputs; no database or network access
  performance-research-query-evidence  Read-only historical task/terminal/archive evidence; no publication
  performance-fuying13-remaining-audit-20261113  Review or append October 23 and November 3 ownership audits; no NAV writes
  performance-fuying13-repo-bridge-20261112  Read-only repo interest accrual/receipt bridge; never publishes NAV
  performance-etf-transfer-review  Read-only stored ETF component linkage evidence (no market or OC queries)
  performance-fuying13-recovery-20261019  Audit the reviewed ETF-settlement-free historical segment
  performance-fuying13-carveout-publish  Publish the user-approved April cash/repo carve-out only
  performance-fuying13-continuous-recovery  Audit the prior source/posting NAV plan; publication suspended
  redis-probe    Read-only Redis Stream probe using relay config
  redis-scan     Read-only Redis key scan for relay stream accounts
  credentials    Rotate, verify, or disable encrypted OC account credentials

Examples:
  RELAY_DATABASE_URL=postgres://... REDIS_URL=redis://... go run ./cmd/relayctl ledger-sync -stream-prefix relay:prod:v1:huaxin:00030484 -count 20
  go run ./cmd/relayctl ledger-replay -config config/relay.prod.yaml -date-from 2026-07-01
  go run ./cmd/relayctl ledger-replay -config config/relay.prod.yaml -stages orders
  RELAY_DATABASE_URL=postgres://... go run ./cmd/relayctl migrate status
  go run ./cmd/relayctl migrate up -config config/relay.local.yaml
  go run ./cmd/relayctl migrate down -config config/relay.local.yaml -steps 1
  go run ./cmd/relayctl performance-rebuild -config config/relay.prod.yaml -accounts 307000051387 -date-from 20260729 -date-to 20260731 -persist
  go run ./cmd/relayctl performance-gold-import -config config/relay.prod.yaml -account 314000046830 -input testdata/performance/314000046830_manual_nav_202607.csv -confirmed-by user -persist
  go run ./cmd/relayctl performance-gold-compare -config config/relay.prod.yaml -account 314000046830 -date-from 20260701 -date-to 20260731
  go run ./cmd/relayctl performance-broker-statement -config config/relay.prod.yaml -account 314000046830 -dir reference -confirmed-by user -persist
  go run ./cmd/relayctl performance-broker-funds-audit -config config/relay.prod.yaml -account 307000051388 -funds reference/307000051388_资金.csv -transaction-detail reference/307000051388_资金流水.csv -date-from 20260909 -date-to 20260921 -confirmed-by user -persist
  RELAY_CONFIG_PATH=config/relay.local.yaml go run ./cmd/relayctl redis-probe
  go run ./cmd/relayctl redis-probe -config config/relay.local.yaml -samples 2
  go run ./cmd/relayctl redis-probe -config config/relay.local.yaml -stream-prefix relay:prod:v1:huaxin:00030484
  go run ./cmd/relayctl redis-scan -config config/relay.prod.yaml
  go run ./cmd/relayctl credentials status -config config/relay.prod.yaml -account 314000046830
  go run ./cmd/relayctl credentials rotate -config config/relay.prod.yaml -account 314000046830 -operator relay-admin -input -`)
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func writeJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
