package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"ti-relay-trader/internal/api"
	relayconfig "ti-relay-trader/internal/config"
	"ti-relay-trader/internal/credentials"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/logging"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/orderflow"
	relayperformance "ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/worker"
)

type docPage struct {
	Slug        string
	Title       string
	Path        string
	Description string
}

type pageData struct {
	Title            string
	Active           string
	Summary          string
	Generated        string
	Head             template.HTML
	Content          template.HTML
	Scripts          template.HTML
	Docs             []docPage
	Doc              *docPage
	EnvironmentLabel string
	EnvironmentClass string
}

//go:embed web/templates/*.html
//go:embed web/static/api-console.catalog.json
//go:embed web/static/api-console.css
//go:embed web/static/api-console.js
//go:embed web/static/echarts.min.js
//go:embed web/static/futures-account.css
//go:embed web/static/futures-account.js
//go:embed web/static/futures-command-history.js
//go:embed web/static/futures-execution.js
//go:embed web/static/futures-logs.js
//go:embed web/static/futures-monitor.js
//go:embed web/static/futures-notices.js
//go:embed web/static/futures-runtime-logs.css
//go:embed web/static/futures-runtime-logs.js
//go:embed web/static/futures-trading-control.js
//go:embed web/static/job-status.css
//go:embed web/static/job-status.js
//go:embed web/static/lucide-LICENSE.txt
//go:embed web/static/lucide-chevron-left.svg
//go:embed web/static/lucide-chevron-right.svg
//go:embed web/static/lucide-download.svg
//go:embed web/static/lucide-refresh-cw.svg
//go:embed web/static/operations-status.css
//go:embed web/static/operations-status.js
//go:embed web/static/portal-ui.css
//go:embed web/static/research-costs.css
//go:embed web/static/research-costs.js
//go:embed web/static/trade-terminal.css
//go:embed web/static/trade-terminal.js
//go:embed web/static/trade-controls.js
var portalAssets embed.FS

var apiConsoleTemplate = template.Must(template.ParseFS(portalAssets, "web/templates/api_console.html"))
var tradeTerminalTemplate = template.Must(template.ParseFS(portalAssets, "web/templates/trade_terminal.html"))
var jobStatusTemplate = template.Must(template.ParseFS(portalAssets, "web/templates/job_status.html"))
var operationsStatusTemplate = template.Must(template.ParseFS(portalAssets, "web/templates/operations_status.html"))
var portalTemplate = template.Must(template.ParseFS(portalAssets, "web/templates/portal.html"))

var (
	addr              = flag.String("addr", "0.0.0.0:9092", "HTTP listen address")
	rootDir           = flag.String("root", ".", "project root directory")
	cfgPath           = flag.String("config", os.Getenv(relayconfig.EnvPath), "optional relay config file path")
	accountRoutesPath = flag.String("account-routes", "", "dedicated loopback securities API with an account routing catalog")

	publicURL          = "http://relay-trader.quantstage.com"
	serviceEnvironment = string(relayconfig.EnvironmentTest)

	docs = []docPage{
		{
			Slug:        "readme",
			Title:       "README",
			Path:        "README.md",
			Description: "新进程接手、运行摘要、职责边界、只读检查和按需文档入口。",
		},
		{
			Slug:        "readme-history-20261209",
			Title:       "README 历史归档（2026-12-09）",
			Path:        "docs/README_HISTORY_20261209.md",
			Description: "本轮精简前的完整记录，仅供追溯，不代表当前权限或待办。",
		},
		{
			Slug:        "roadmap-history-20261209",
			Title:       "路线图历史归档（2026-12-09）",
			Path:        "docs/ROADMAP_HISTORY_20261209.md",
			Description: "旧阶段清单和联调流水；当前优先级以开发路线图为准。",
		},
		{
			Slug:        "readme-history-20260826",
			Title:       "README 历史归档",
			Path:        "docs/README_HISTORY_20260826.md",
			Description: "README 精简前的完整实现清单、风险记录和逐日工作日志，仅供历史追溯。",
		},
		{
			Slug:        "architecture",
			Title:       "架构与当前实现",
			Path:        "docs/ARCHITECTURE.md",
			Description: "Go + Python 分工、服务边界、多账户模型、Redis Stream、持久化和当前主链路。",
		},
		{
			Slug:        "oc-credential-management",
			Title:       "OC 账户凭据管理",
			Path:        "docs/OC_CREDENTIAL_MANAGEMENT.md",
			Description: "OC 托管账户的加密信封、版本轮换、Web/CLI 运维、心跳门禁和上线步骤。",
		},
		{
			Slug:        "roadmap",
			Title:       "开发路线图",
			Path:        "docs/ROADMAP.md",
			Description: "当前工作线、建议优先级、真实缺项、外部依赖和完成标准。",
		},
		{
			Slug:        "data-model",
			Title:       "数据模型与落盘",
			Path:        "docs/DATA_MODEL.md",
			Description: "PostgreSQL 落盘口径、C++ 结构体参考、标准字段映射、编号唯一性和账表约束。",
		},
		{
			Slug:        "migrations",
			Title:       "PostgreSQL Migration",
			Path:        "docs/MIGRATIONS.md",
			Description: "首批交易账本 migration、表清单、关键约束和执行方式。",
		},
		{
			Slug:        "trading-api-schema",
			Title:       "交易接口 Schema",
			Path:        "docs/TRADING_API_SCHEMA.md",
			Description: "统一 A 股交易接口对象、枚举、校验、状态机和 Redis 映射。",
		},
		{
			Slug:        "api-test-console",
			Title:       "接口测试台",
			Path:        "docs/API_TEST_CONSOLE.md",
			Description: "Apifox 风格 API 联调页面、当前能力、安全边界和后续计划。",
		},
		{
			Slug:        "trading-terminal",
			Title:       "交易终端",
			Path:        "docs/TRADING_TERMINAL.md",
			Description: "成熟交易软件风格手动测试台、页面结构、接口接入和实时刷新计划。",
		},
		{
			Slug:        "performance-analysis",
			Title:       "绩效分析设计",
			Path:        "docs/PERFORMANCE_ANALYSIS_DESIGN.md",
			Description: "交易终端绩效分析页的指标口径、数据来源、页面结构和分阶段实现计划。",
		},
		{
			Slug:        "performance-nav-gold",
			Title:       "绩效净值人工金标",
			Path:        "docs/PERFORMANCE_NAV_GOLD.md",
			Description: "人工净值金标的版本化审计、事务导入、幂等规则、独立对比和重建门禁。",
		},
		{
			Slug:        "broker-cash-flow-audit-20260827",
			Title:       "券商资金流水一次性审计",
			Path:        "docs/BROKER_CASH_FLOW_AUDIT_20260827.md",
			Description: "两户 ETF 公募返款、柜台可见资金桥、收盘后现金和 OC 多柜台资金能力边界。",
		},
		{
			Slug:        "fuying13-performance-audit-20260804",
			Title:       "富盈13号绩效起算审计",
			Path:        "docs/FUYING13_PERFORMANCE_AUDIT_20260804.md",
			Description: "富盈13号交割单闭合、历史费用与终态修复、交易质量及绩效起算边界。",
		},
		{
			Slug:        "python-sdk",
			Title:       "Python SDK",
			Path:        "docs/PYTHON_SDK.md",
			Description: "面向策略开发的 9092 API Python 客户端封装设计。",
		},
		{
			Slug:        "chronos-relay-sdk-acceptance-20260902",
			Title:       "Chronos SDK 验收回执",
			Path:        "docs/CHRONOS_RELAY_SDK_ACCEPTANCE_20260902.md",
			Description: "Chronos P0/P1、价格精度和发布要求的 Relay 侧逐项验收结论。",
		},
		{
			Slug:        "chronos-position-baseline-20261013",
			Title:       "Chronos 完整持仓基线",
			Path:        "docs/CHRONOS_POSITION_BASELINE_RESPONSE_20261013.md",
			Description: "盘前与收盘持仓基线、完整性证明、分页、SDK 0.1.45 和只读验收。",
		},
		{
			Slug:        "chronos-fill-time-semantics-20260915",
			Title:       "Chronos 成交时间语义",
			Path:        "docs/CHRONOS_FILL_TIME_SEMANTICS_20260915.md",
			Description: "明确逐笔成交使用 fill.matched_at，并区分测试柜台订单状态时钟。",
		},
		{
			Slug:        "meridian-instrument-price-tick-requirements-20260902",
			Title:       "Meridian 证券价位契约验收",
			Path:        "docs/MERIDIAN_INSTRUMENT_PRICE_TICK_REQUIREMENTS_20260902.md",
			Description: "沪深股票、ETF、可转债的权威最小价位、质量状态、Relay 接入与验收结果。",
		},
		{
			Slug:        "python-dataframe-policy",
			Title:       "Python DataFrame 版本策略",
			Path:        "docs/PYTHON_DATAFRAME_POLICY.md",
			Description: "QuantStage pandas 共同基线、Relay 零运行时依赖边界和隔离工具约束。",
		},
		{
			Slug:        "operations",
			Title:       "运行配置与任务管理",
			Path:        "docs/OPERATIONS.md",
			Description: "本地配置文件、凭据管理、cron 后台任务和部署运行约定。",
		},
		{
			Slug:        "runtime-processes",
			Title:       "API 与 Worker 常驻进程",
			Path:        "docs/RUNTIME_PROCESSES.md",
			Description: "生产进程拆分、跨进程事件桥、独立健康检查、日志、自启动和回滚入口。",
		},
		{
			Slug:        "release-checklist",
			Title:       "发布检查清单",
			Path:        "docs/RELEASE_CHECKLIST.md",
			Description: "生产只读自动验收、发布观察、数据保护和版本回滚步骤。",
		},
		{
			Slug:        "trading-day-workflow",
			Title:       "交易日流程",
			Path:        "docs/TRADING_DAY_WORKFLOW.md",
			Description: "东八区时间口径、盘前初始化和收盘后结算流程。",
		},
		{
			Slug:        "redis-stream-probe",
			Title:       "Redis Stream 探测",
			Path:        "docs/REDIS_STREAM_PROBE.md",
			Description: "前置测试环境 Redis Stream 只读探测命令、输出和联调顺序。",
		},
		{
			Slug:        "redis-ledger-sync",
			Title:       "Redis 账本同步",
			Path:        "docs/REDIS_LEDGER_SYNC.md",
			Description: "Redis reply/event 到 PostgreSQL 账本的批处理同步、幂等策略和字段缺口。",
		},
		{
			Slug:        "third-party-integration",
			Title:       "前置服务对接手册",
			Path:        "docs/THIRD_PARTY_INTEGRATION_GUIDE.md",
			Description: "Redis Stream 协议、命令、回包、事件、心跳、DLQ 和验收流程。",
		},
		{
			Slug:        "oc-actual-fee-integration",
			Title:       "OC 订单实际费用对接",
			Path:        "docs/OC_ACTUAL_FEE_INTEGRATION_GUIDE_20260801.md",
			Description: "OC fee.list.query、fee_page、订单级费用幂等和历史查询边界。",
		},
		{
			Slug:        "oc-v1-2-compatibility",
			Title:       "OC v1.2 兼容通知",
			Path:        "docs/RELAY_COMPATIBILITY_NOTICE_20260730.md",
			Description: "OC v1.2 撤单拒绝、真实就绪心跳、命令校验、幂等恢复和联合验收要求。",
		},
		{
			Slug:        "oc-v1-2-relay-implementation",
			Title:       "OC v1.2 Relay 实施记录",
			Path:        "docs/OC_V1_2_RELAY_COMPATIBILITY_20260730.md",
			Description: "Relay 兼容改造、数据库迁移、测试结果和下一交易窗口待验收项。",
		},
		{
			Slug:        "oc-v1-2-validation-20260803",
			Title:       "OC v1.2 全日收盘验收",
			Path:        "docs/OC_V1_2_VALIDATION_REPORT_20260803.md",
			Description: "历史 PEL 恢复、实时账本、订单费用、撤单拒绝、收盘快照和资金查询终态验收结果。",
		},
		{
			Slug:        "oc-v1-2-validation-20260804",
			Title:       "OC v1.2 修复生产复测",
			Path:        "docs/OC_V1_2_VALIDATION_REPORT_20260804.md",
			Description: "资金查询唯一终态、持仓成本增强及当日订单成交费用质量复测结果。",
		},
		{
			Slug:        "oc-compatibility-20260803",
			Title:       "OC 资金终态与持仓成本兼容",
			Path:        "docs/RELAY_COMPATIBILITY_NOTICE_20260803.md",
			Description: "OC 资金查询单一终态、持仓总成本质量字段和市值边界。",
		},
		{
			Slug:        "tests",
			Title:       "测试目录索引",
			Path:        "tests/README.md",
			Description: "测试目录约定、当前状态和后续补充计划。",
		},
	}

	headingPattern = regexp.MustCompile(`^(#{1,4})\s+(.+)$`)
	numberPattern  = regexp.MustCompile(`^\d+\.\s+(.+)$`)
	sdkLinkPattern = regexp.MustCompile(`\[([^\[\]]+)\]\((/sdk/relay-sdk-[0-9]+\.[0-9]+\.[0-9]+\.tar\.gz(?:\.sha256)?)\)`)
)

func main() {
	flag.Parse()
	addrWasSet := false
	var routesSet, configSet bool
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "addr":
			addrWasSet = true
		case "config":
			configSet = true
		case "account-routes":
			routesSet = true
		}
	})
	if routesSet {
		if configSet || !addrWasSet || flag.NArg() != 0 {
			exitError("use -account-routes FILE with an explicit loopback -addr and without -config")
		}
		if err := runSecuritiesProfiles(*accountRoutesPath, *addr); err != nil {
			exitError("securities profiles: %v", err)
		}
		return
	}

	absRoot, err := filepath.Abs(*rootDir)
	if err != nil {
		exitError("resolve project root: %v", err)
	}

	cfg, err := loadPortalConfig(*cfgPath)
	if err != nil {
		exitError("load config: %v", err)
	}
	if cfg.Service.PublicURL != "" {
		publicURL = cfg.Service.PublicURL
	}
	serviceEnvironment = string(cfg.Service.Environment)

	logger, err := logging.New(os.Stdout, cfg.Service.LogLevel, cfg.Service.LogFormat)
	if err != nil {
		exitError("create logger: %v", err)
	}

	switch cfg.Service.Mode {
	case relayconfig.ModeDocs:
		err = runDocsPortal(absRoot, *cfg, *addr, addrWasSet, logger)
	case relayconfig.ModeAPI:
		err = runAPIServer(*cfg, *addr, addrWasSet, logger)
	case relayconfig.ModeWorker:
		err = runWorkerMode(*cfg, logger)
	default:
		err = fmt.Errorf("unsupported service mode %q", cfg.Service.Mode)
	}
	if err != nil {
		logger.Error("relay_service_stopped", "error", err)
		os.Exit(1)
	}
}

func runDocsPortal(absRoot string, cfg relayconfig.Config, flagAddr string, addrWasSet bool, logger *slog.Logger) error {
	listenAddr := cfg.Service.DocsAddr
	if addrWasSet {
		listenAddr = flagAddr
	}

	eventHub := events.NewHub()
	apiDeps, ledgerWriter, apiCleanup, err := buildAPIDependencies(cfg, logger)
	apiDeps.Events = eventHub
	if err != nil {
		logger.Warn("relay_docs_api_dependencies_unavailable", "error", err)
		apiDeps = api.Dependencies{Events: eventHub}
		ledgerWriter = nil
		apiCleanup = func() {}
	}
	defer apiCleanup()
	stopEventBridge := startPostgresEventBridge(context.Background(), cfg, eventHub, &apiDeps, logger)
	defer stopEventBridge()
	stopLedgerSync := startLedgerSyncLoop(context.Background(), cfg, ledgerWriter, apiDeps.Orders, eventHub, logger)
	defer stopLedgerSync()

	mux := http.NewServeMux()
	server := &portalServer{
		root:                     absRoot,
		logger:                   logger,
		cfg:                      cfg,
		configPath:               strings.TrimSpace(*cfgPath),
		aliases:                  apiDeps.Accounts,
		credentialAdminAvailable: apiDeps.CredentialAdmin != nil && len(strings.TrimSpace(apiDeps.CredentialToken)) >= 32,
	}
	closeLedger, err := server.bindTerminalLedger(mux, os.Getenv("RELAY_TERMINAL_TEST_LEDGER_CONFIG"),
		os.Getenv("RELAY_TERMINAL_TEST_LEDGER_EVENTS") == "true")
	if err != nil {
		// A broken optional projection must not take down the live API.
		// Bookmarks for disabled accounts still fail closed.
		logger.Error("terminal_test_ledger_disabled", "error", err)
	} else {
		defer closeLedger()
		if err := server.bindTerminalQuery(mux, os.Getenv("RELAY_TERMINAL_TEST_QUERY_CONFIG")); err != nil {
			logger.Error("terminal_test_query_disabled", "error", err)
		}
	}
	closeControls, err := server.bindControls(mux, os.Getenv("RELAY_TERMINAL_CONTROLS_CONFIG"), apiDeps)
	if err != nil {
		logger.Error("terminal_controls_disabled", "error", err)
	} else {
		defer closeControls()
	}
	mux.HandleFunc("/", server.handleHome)
	mux.HandleFunc("/healthz", server.handleHealthz)
	readAccounts, refreshAccounts := os.Getenv("RELAY_SECURITIES_READ_ACCOUNTS"), os.Getenv("RELAY_SECURITIES_REFRESH_ACCOUNTS")
	apiHandler, err := server.securitiesAPI(apiDeps, readAccounts, refreshAccounts)
	if err != nil && refreshAccounts != "" {
		logger.Error("securities_refresh_accounts_disabled", "error", err)
		apiHandler, err = server.securitiesAPI(apiDeps, readAccounts, "")
	}
	if err != nil {
		logger.Error("securities_read_accounts_disabled", "error", err)
		apiHandler = api.NewWithDependencies(cfg, logger, apiDeps)
	}
	mux.Handle("/v1/", apiHandler)
	server.bindPublicFiles(mux)
	mux.HandleFunc("/api-console", server.handleAPIConsole)
	mux.HandleFunc("/trade", server.handleTradeTerminal)
	if cfg.Service.FuturesTestViewerURL != "" {
		viewer, viewerErr := server.futuresViewerHandler()
		if viewerErr != nil {
			return viewerErr
		}
		mux.Handle(futuresViewerPrefix, viewer)
		mux.Handle(futuresViewerPrefix+"/", viewer)
	}
	mux.HandleFunc("/jobs", server.handleJobStatus)
	mux.HandleFunc("/operations", server.handleOperationsStatus)
	if len(server.testAccounts) != 0 {
		mux.HandleFunc("GET /operations/simulation", server.handleSimulationGateways)
	}

	logger.Info("relay_service_listening",
		"mode", cfg.Service.Mode,
		"addr", listenAddr,
		"public_url", cfg.Service.PublicURL,
		"project_root", absRoot,
		"api_console_enabled", true,
		"order_service_enabled", apiDeps.Orders != nil,
	)
	var handler http.Handler = mux
	if cfg.Service.Environment == relayconfig.EnvironmentTest && cfg.Database.DSN == "" && apiDeps.FuturesTerminal != nil {
		handler = futuresViewerMarker(handler, cfg.FuturesTerminal.ExecutionEnabled && apiDeps.FuturesOrders != nil)
	}
	return http.ListenAndServe(listenAddr, httpx.RequestLogger(logger)(handler))
}

func runAPIServer(cfg relayconfig.Config, flagAddr string, addrWasSet bool, logger *slog.Logger) error {
	cfg = redisstream.ApplyProbeEnv(cfg)
	listenAddr := cfg.Service.APIAddr
	if addrWasSet {
		listenAddr = flagAddr
	}

	eventHub := events.NewHub()
	deps, ledgerWriter, cleanup, err := buildAPIDependencies(cfg, logger)
	deps.Events = eventHub
	if err != nil {
		return err
	}
	defer cleanup()
	stopEventBridge := startPostgresEventBridge(context.Background(), cfg, eventHub, &deps, logger)
	defer stopEventBridge()
	stopLedgerSync := startLedgerSyncLoop(context.Background(), cfg, ledgerWriter, deps.Orders, eventHub, logger)
	defer stopLedgerSync()

	logger.Info("relay_service_listening",
		"mode", cfg.Service.Mode,
		"addr", listenAddr,
		"public_url", cfg.Service.PublicURL,
		"order_service_enabled", deps.Orders != nil,
	)
	return http.ListenAndServe(listenAddr, api.NewWithDependencies(cfg, logger, deps))
}

func buildAPIDependencies(cfg relayconfig.Config, logger *slog.Logger) (api.Dependencies, redisstream.LedgerWriter, func(), error) {
	cleanup := func() {}
	if strings.TrimSpace(cfg.Database.DSN) == "" {
		logger.Warn("relay_api_order_service_unavailable", "reason", "database.dsn is required")
		deps, closeTerminal, err := buildStandaloneFuturesDependencies(cfg)
		return deps, nil, closeTerminal, err
	}

	db, err := openAPIDatabase(cfg)
	if err != nil {
		return api.Dependencies{}, nil, cleanup, err
	}
	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	cleanup = func() {
		_ = db.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Each scoped pool checks its database on connect. An unavailable
	// database must not prevent unrelated profiles from starting.
	if cfg.AccountProfile() == "" {
		if err := db.PingContext(ctx); err != nil {
			cleanup()
			return api.Dependencies{}, nil, func() {}, err
		}
	}

	var publisher orderflow.CommandPublisher
	var redisPublisher *redisstream.RedisCommandPublisher
	var profileGuard redisstream.ConnectionGuard
	if strings.TrimSpace(cfg.Redis.URL) == "" {
		logger.Warn("relay_api_trade_commands_unavailable", "reason", "redis.url is required")
	} else {
		if cfg.AccountProfile() != "" {
			check := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
			profileGuard, err = redisstream.ProfileGuard(cfg, check)
			if err == nil {
				redisPublisher, err = redisstream.OpenProfileCommandPublisher(cfg.Redis, profileGuard)
			}
		} else {
			redisPublisher, err = redisstream.OpenRedisCommandPublisher(cfg.Redis)
		}
		if err != nil {
			cleanup()
			return api.Dependencies{}, nil, func() {}, err
		}
		publisher = redisPublisher
		previousCleanup := cleanup
		cleanup = func() {
			_ = redisPublisher.Close()
			previousCleanup()
		}
	}

	repo := ledger.NewRepository(db)
	marketClient, err := market.NewMeridianClient(cfg.Market)
	if err != nil {
		logger.Warn("relay_api_market_client_unavailable", "error", err)
	}
	perfOptions := relayperformance.ConfiguredOptions(cfg.Performance)
	perfOptions.Store, perfOptions.Calendar, perfOptions.Market = repo, marketClient, marketClient
	perfOptions.HistoricalPartialDayOrderExpiry = cfg.Service.Environment == relayconfig.EnvironmentProduction
	perf, err := relayperformance.New(perfOptions)
	if err != nil {
		cleanup()
		return api.Dependencies{}, nil, func() {}, err
	}
	orders, err := orderflow.New(orderflow.Options{
		Config:    cfg,
		Ledger:    repo,
		Publisher: publisher,
	})
	if err != nil {
		cleanup()
		return api.Dependencies{}, nil, func() {}, err
	}

	var runtimeOperations *redisstream.RuntimeObservability
	if strings.TrimSpace(cfg.Redis.URL) != "" {
		runtimeOperations, err = redisstream.NewRuntimeObservability(cfg, repo, marketClient)
		if err != nil {
			logger.Warn("relay_runtime_observability_unavailable", "error", err)
		} else {
			previousCleanup := cleanup
			cleanup = func() {
				_ = runtimeOperations.Close()
				previousCleanup()
			}
		}
	}

	var credentialAdmin *credentials.Manager
	credentialAdminToken := ""
	if cfg.Operations.CredentialAdminEnabled {
		protocolEnvironment, environmentErr := credentials.ProtocolEnvironment(cfg.Service.Environment)
		var key credentials.KeyMaterial
		var keyErr error
		if environmentErr == nil {
			key, keyErr = credentials.LoadKeyMaterial(protocolEnvironment)
		}
		tokenEnv := credentials.AdminTokenEnv
		if cfg.AccountProfile() != "" {
			tokenEnv = cfg.Operations.CredentialAdminTokenEnv
		}
		credentialAdminToken = strings.TrimSpace(os.Getenv(tokenEnv))
		switch {
		case environmentErr != nil:
			logger.Warn("relay_credential_admin_unavailable", "reason", "unsupported service environment")
		case keyErr != nil:
			logger.Warn("relay_credential_admin_unavailable", "reason", "credential encryption key is not configured")
		case len(credentialAdminToken) < 32:
			logger.Warn("relay_credential_admin_unavailable", "reason", "administrator token must contain at least 32 characters")
		default:
			secretStore, storeErr := credentials.OpenRedisSecretStoreWithGuard(cfg.Redis.URL, profileGuard)
			if storeErr != nil {
				logger.Warn("relay_credential_admin_unavailable", "reason", "credential Redis store could not be opened")
			} else {
				credentialAdmin, err = credentials.NewManager(credentials.ManagerOptions{
					Store: secretStore, Audit: credentials.NewSQLAuditStore(db), Environment: protocolEnvironment,
					BrokerID: "huaxin", Key: key,
				})
				if err != nil {
					_ = secretStore.Close()
					logger.Warn("relay_credential_admin_unavailable", "reason", "credential manager initialization failed")
				} else {
					previousCleanup := cleanup
					cleanup = func() {
						_ = secretStore.Close()
						previousCleanup()
					}
				}
			}
		}
	}

	deps := api.Dependencies{
		Orders:          orders,
		Jobs:            repo,
		Settlements:     repo,
		Accounts:        repo,
		Performance:     perf,
		ResearchCosts:   &relayperformance.ResearchCostReader{DB: db},
		CycleReviews:    repo,
		CredentialToken: credentialAdminToken,
		Market:          marketClient,
		DatabasePing:    db.PingContext,
	}
	if runtimeOperations != nil {
		if cfg.AccountProfile() != "" {
			deps.AccountGateway = func(ctx context.Context, id string) (redisstream.GatewayRuntimeStatus, error) {
				return runtimeOperations.ProfileGateway(ctx, id, profileGuard)
			}
		} else {
			deps.Operations = runtimeOperations
		}
	}
	if credentialAdmin != nil {
		deps.CredentialAdmin = credentialAdmin
	}
	if cfg.FuturesTerminal.ManifestFile != "" && cfg.Service.Environment == relayconfig.EnvironmentTest {
		terminal, _, closeTerminal, openErr := openFuturesTerminal(cfg)
		if openErr != nil {
			logger.Warn("ctp_terminal_unavailable", "reason", "observation database or manifest validation")
		} else {
			previousCleanup := cleanup
			cleanup = func() { closeTerminal(); previousCleanup() }
			deps.FuturesTerminal = terminal
			if cfg.FuturesTerminal.ExecutionEnabled || terminal.HasOrderPolicy() {
				checkCtx, checkCancel := context.WithTimeout(ctx, 5*time.Second)
				execution, executionErr := terminal.NewOrderService(checkCtx, cfg.Redis.URL, cfg.FuturesTerminal.Database.ExpectedName, marketClient)
				checkCancel()
				if executionErr != nil {
					logger.Warn("ctp_execution_unavailable", "reason", "TEST policy or database validation failed")
				} else {
					deps.FuturesOrders = execution
				}
			}
		}
	}
	if redisPublisher != nil {
		deps.RedisPing = redisPublisher.Ping
	}
	if !cfg.EmbeddedLedgerSyncEnabled() {
		deps.WorkerPing = worker.ProfileHealthCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
	}
	return deps, repo, cleanup, nil
}

func startLedgerSyncLoop(ctx context.Context, cfg relayconfig.Config, writer redisstream.LedgerWriter, refresher orderflow.AccountRefresher, eventHub *events.Hub, logger *slog.Logger) func() {
	if !cfg.EmbeddedLedgerSyncEnabled() {
		logger.Info("relay_ledger_sync_loop_disabled", "reason", "external worker configured")
		return func() {}
	}
	if writer == nil || strings.TrimSpace(cfg.Redis.URL) == "" {
		logger.Warn("relay_ledger_sync_loop_disabled", "reason", "redis url or ledger writer missing")
		return func() {}
	}

	syncCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var autoRefresh *orderflow.AutoRefreshScheduler
	if cfg.AutoRefreshEnabled() && refresher != nil {
		autoRefresh = orderflow.NewAutoRefreshScheduler(orderflow.AutoRefreshSchedulerOptions{
			Refresher: refresher,
			Logger:    logger.With("component", "auto-refresh"),
			Debounce:  time.Duration(cfg.AutoRefresh.DebounceSeconds) * time.Second,
			Cooldown:  time.Duration(cfg.AutoRefresh.CooldownSeconds) * time.Second,
			Timeout:   time.Duration(cfg.AutoRefresh.TimeoutSeconds) * time.Second,
		})
		logger.Info("relay_auto_refresh_enabled",
			"debounce", fmt.Sprintf("%ds", cfg.AutoRefresh.DebounceSeconds),
			"cooldown", fmt.Sprintf("%ds", cfg.AutoRefresh.CooldownSeconds),
			"timeout", fmt.Sprintf("%ds", cfg.AutoRefresh.TimeoutSeconds),
		)
	} else {
		logger.Info("relay_auto_refresh_disabled", "enabled", cfg.AutoRefreshEnabled(), "refresher_available", refresher != nil)
	}
	go func() {
		defer close(done)
		var checkpoints redisstream.LedgerCheckpointStore
		if checkpointStore, ok := writer.(redisstream.LedgerCheckpointStore); ok {
			checkpoints = checkpointStore
			logger.Info("relay_ledger_sync_checkpoints_enabled")
		} else {
			logger.Warn("relay_ledger_sync_checkpoints_unavailable")
		}
		err := redisstream.RunLedgerSyncLoop(syncCtx, cfg, writer, redisstream.LedgerSyncLoopOptions{
			StartID:     "0",
			Count:       200,
			Block:       time.Second,
			Roles:       []string{redisstream.SuffixReply, redisstream.SuffixEvent, redisstream.SuffixDLQ},
			Checkpoints: checkpoints,
			OnTradeChange: func(_ context.Context, change redisstream.LedgerTradeChange) {
				if autoRefresh == nil {
					return
				}
				reason := fmt.Sprintf("ledger:%s order_events=%d fills=%d transfers=%d", change.LastStreamID, change.OrderEvents, change.Fills, change.Transfers)
				autoRefresh.RequestAccounts(change.AccountIDs, reason)
			},
			OnLedgerChange: func(_ context.Context, change redisstream.LedgerChange) {
				events.PublishLedgerChange(eventHub, change)
			},
		}, logger.With("component", "ledger-sync-loop"))
		if err != nil && syncCtx.Err() == nil {
			logger.Error("relay_ledger_sync_loop_stopped", "error", err)
		}
	}()

	return func() {
		cancel()
		if autoRefresh != nil {
			autoRefresh.Stop()
		}
		<-done
	}
}

func startPostgresEventBridge(ctx context.Context, cfg relayconfig.Config, eventHub *events.Hub, deps *api.Dependencies, logger *slog.Logger) func() {
	if cfg.EmbeddedLedgerSyncEnabled() {
		return func() {}
	}
	if strings.TrimSpace(cfg.Database.DSN) == "" {
		logger.Warn("relay_postgres_event_listener_disabled", "reason", "database.dsn is required")
		return func() {}
	}
	listener := events.StartPostgresListener(ctx, cfg.Database.DSN, eventHub, logger.With("component", "postgres-event-listener"))
	deps.EventBridgePing = listener.Health
	return listener.Close
}

func runWorkerMode(cfg relayconfig.Config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return worker.Run(ctx, cfg, logger)
}

func loadPortalConfig(path string) (*relayconfig.Config, error) {
	if strings.TrimSpace(path) == "" {
		cfg := relayconfig.Default()
		return &cfg, nil
	}
	return relayconfig.Load(path)
}

func exitError(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "relay: "+format+"\n", args...)
	os.Exit(1)
}

type portalServer struct {
	readLedger               *api.SecuritiesProfile
	standardReads            map[string]bool
	controls                 map[string]*accountControls
	testAccounts             []relayconfig.AccountRouteConfig
	testLedgerEvents         bool
	testQueryScopes          map[string]string
	testQuery                *terminalQuery
	publicFiles              map[string][]byte
	root                     string
	logger                   *slog.Logger
	cfg                      relayconfig.Config
	configPath               string
	aliases                  api.AccountAliasStore
	credentialAdminAvailable bool
}

func (s *portalServer) handleHome(w http.ResponseWriter, r *http.Request) {
	if isTradeTerminalPath(r.URL.Path) || isTradeTerminalPath(r.URL.EscapedPath()) {
		s.handleTradeTerminal(w, r)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	envLabel, _ := environmentView(s.cfg.Service.Environment)
	accountSummary := summarizePortalAccounts(s.cfg.Accounts)
	accountList := portalAccountList(s.cfg.Accounts)
	accountAliases := s.accountAliases(r.Context())
	accountRows := portalAccountRowsHTML(s.cfg.Accounts, envLabel, accountAliases)
	if len(s.testAccounts) > 0 {
		accountSummary.Configured += len(s.testAccounts)
		accountList = fmt.Sprintf("实盘 %d · 仿真 %d", len(s.cfg.Accounts), len(s.testAccounts))
		accountRows = portalAccountRowsHTML(s.cfg.Accounts, "实盘", accountAliases)
		for _, a := range s.testAccounts {
			label := "仿真账本"
			if s.controls["test/"+a.AccountID] != nil {
				label = "华鑫仿真"
			}
			accountRows += portalAccountRowsHTML([]relayconfig.AccountRouteConfig{a}, label, nil)
		}
		envLabel = "按账户"
	}
	configPath := strings.TrimSpace(s.configPath)
	if configPath == "" {
		configPath = "默认内置配置"
	}
	redisState := "未配置"
	if strings.TrimSpace(s.cfg.Redis.URL) != "" {
		redisState = "已配置"
	}
	databaseState := "未配置"
	if strings.TrimSpace(s.cfg.Database.DSN) != "" {
		databaseState = "已配置"
	}
	autoRefreshState := "关闭"
	if s.cfg.AutoRefreshEnabled() {
		autoRefreshState = "开启"
	}
	tradingState := "关闭"
	if accountSummary.TradingEnabled > 0 {
		tradingState = "开启"
	}

	content := `
<section class="page-heading">
  <div>
    <h1>总览</h1>
    <p>运行环境、账户路由与交易安全边界</p>
  </div>
  <a class="btn" href="/">刷新状态</a>
</section>
<div class="overview-dashboard">
  <div class="overview-primary">
    <section class="panel overview-hero">
      <div class="hero-copy">
        <p class="eyebrow">ACCOUNT · ORDER · FILL · PERFORMANCE</p>
        <h2>Relay Trader</h2>
        <p>账户、资金持仓、委托成交、绩效与交易日任务。</p>
        <div class="actions">
          <a href="/trade">打开交易终端</a>
          <a href="/api-console">接口工作台</a>
          <a href="/jobs">后台任务</a>
          <a href="/operations">运行运维</a>
          <a href="/docs/python-sdk">Python SDK</a>
        </div>
      </div>
    </section>
    <section class="entry-grid">
      <a class="entry" href="/trade"><span>↗</span><strong>交易终端</strong><small>行情、下单、资金、持仓、委托、成交与绩效</small></a>
      <a class="entry" href="/api-console"><span>API</span><strong>接口工作台</strong><small>标准交易与查询接口，写操作受服务端权限控制</small></a>
      <a class="entry" href="/jobs"><span>JOB</span><strong>后台任务</strong><small>盘前初始化、盘后结算与历史运行报告</small></a>
      <a class="entry" href="/operations"><span>OPS</span><strong>运行运维</strong><small>Gateway 心跳、Stream lag、checkpoint 与死信审核</small></a>
      <a class="entry" href="/docs"><span>DEV</span><strong>开发者中心</strong><small>文档、SDK、Schema 与测试</small></a>
    </section>
    <section class="panel route-panel">
      <div class="panel-header"><span>环境与账户路由</span><small>` + html.EscapeString(accountList) + `</small></div>
      <div class="table-wrap">
        <table class="data-table">
          <thead><tr><th>环境</th><th>账户</th><th>别名</th><th>所属券商</th><th>Gateway</th><th>查询</th><th>交易权限</th></tr></thead>
          <tbody>` + accountRows + `</tbody>
        </table>
      </div>
    </section>
  </div>
  <aside class="overview-aside">
    <section class="panel">
      <div class="panel-header">运行边界</div>
      <div class="metric-grid">
        <div class="metric"><span>端口</span><strong>9092</strong></div>
        <div class="metric"><span>环境</span><strong>` + html.EscapeString(envLabel) + `</strong></div>
        <div class="metric"><span>Redis</span><strong>` + redisState + `</strong></div>
        <div class="metric"><span>数据库</span><strong>` + databaseState + `</strong></div>
        <div class="metric"><span>账户路由</span><strong>` + fmt.Sprintf("%d", accountSummary.Configured) + `</strong></div>
        <div class="metric"><span>下单权限</span><strong>` + tradingState + `</strong></div>
      </div>
      <div class="runtime-path"><span>服务地址</span><code>` + publicURL + `</code></div>
    </section>
    <section class="panel">
      <div class="panel-header">安全约束</div>
      <div class="security-copy">
        <div class="danger-banner">实盘下单、批量下单和撤单均需确认。</div>
        <div class="kv"><span>环境隔离</span><strong>服务端配置</strong></div>
        <div class="kv"><span>账户隔离</span><strong>account_id</strong></div>
        <div class="kv"><span>Query-only</span><strong>保持原权限</strong></div>
        <div class="kv"><span>自动刷新</span><strong>` + autoRefreshState + `</strong></div>
      </div>
    </section>
`
	if len(s.testAccounts) == 0 {
		content += `    <details class="panel environment-control">
      <summary>环境切换与本机命令</summary>
      <div class="environment-control-body">
        <p class="env-note">SDK 只连接 Relay；测试/生产 Redis、账户路由和交易权限由服务端决定。</p>
        <p class="env-note">当前配置：<code>` + html.EscapeString(configPath) + `</code></p>
        ` + s.environmentSwitchHTML() + `
      </div>
    </details>`
	}
	content += `
  </aside>
</div>`

	s.render(w, pageData{
		Title:   "relay 文档门户",
		Active:  "home",
		Summary: "9092 文档门户模式",
		Content: template.HTML(content),
	})
}

type portalAccountSummary struct {
	Configured     int
	Enabled        int
	TradingEnabled int
}

type environmentSwitchOption struct {
	Label               string
	Path                string
	Command             string
	StatusText          string
	StatusClass         string
	Warning             string
	Current             bool
	Exists              bool
	RedisConfigured     bool
	DatabaseConfigured  bool
	AutoRefreshEnabled  bool
	AccountSummary      portalAccountSummary
	ExpectedEnvironment relayconfig.Environment
	ServiceEnvironment  relayconfig.Environment
}

func environmentView(environment relayconfig.Environment) (string, string) {
	if environment == relayconfig.EnvironmentProduction {
		return "生产环境", "production"
	}
	return "测试环境", "test"
}

func summarizePortalAccounts(accounts []relayconfig.AccountRouteConfig) portalAccountSummary {
	summary := portalAccountSummary{Configured: len(accounts)}
	for _, account := range accounts {
		if account.Enabled {
			summary.Enabled++
		}
		if account.TradingEnabled {
			summary.TradingEnabled++
		}
	}
	return summary
}

func portalAccountList(accounts []relayconfig.AccountRouteConfig) string {
	if len(accounts) == 0 {
		return "无账户路由"
	}
	items := make([]string, 0, len(accounts))
	for _, account := range accounts {
		state := "disabled"
		if account.Enabled && account.TradingEnabled {
			state = "trading"
		} else if account.Enabled {
			state = "query-only"
		}
		items = append(items, fmt.Sprintf("%s/%s/%s(%s)", account.BrokerID, account.GatewayID, account.AccountID, state))
	}
	sort.Strings(items)
	return strings.Join(items, ", ")
}

func portalAccountRowsHTML(accounts []relayconfig.AccountRouteConfig, environment string, aliases map[string]string) string {
	if len(accounts) == 0 {
		return `<tr><td colspan="7" class="empty-cell">尚无账户路由</td></tr>`
	}
	var b strings.Builder
	for _, account := range accounts {
		alias := strings.TrimSpace(aliases[account.AccountID])
		if alias == "" {
			alias = strings.TrimSpace(account.Alias)
		}
		if alias == "" {
			alias = "--"
		}
		queryStatus := "关闭"
		if environment == "仿真账本" {
			queryStatus = "仅查账本"
		} else if account.Enabled {
			queryStatus = "可查询"
		}
		tradingStatus := "只读"
		if environment == "华鑫仿真" {
			queryStatus, tradingStatus = "凭证解锁", "凭证解锁"
		} else if account.TradingEnabled {
			tradingStatus = "可交易"
		}
		fmt.Fprintf(
			&b,
			`<tr><td>%s</td><td class="mono">%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>`,
			html.EscapeString(environment),
			html.EscapeString(account.AccountID),
			html.EscapeString(alias),
			html.EscapeString(brokerDisplayLabel(account.BrokerID)),
			html.EscapeString(account.GatewayID),
			queryStatus,
			tradingStatus,
		)
	}
	return b.String()
}

func brokerDisplayLabel(brokerID string) string {
	brokerID = strings.TrimSpace(brokerID)
	switch strings.ToLower(brokerID) {
	case "huaxin":
		return "华鑫证券 (huaxin)"
	default:
		return brokerID
	}
}

func (s *portalServer) accountAliases(ctx context.Context) map[string]string {
	if s.aliases == nil || len(s.cfg.Accounts) == 0 {
		return nil
	}
	accountIDs := make([]string, 0, len(s.cfg.Accounts))
	for _, account := range s.cfg.Accounts {
		accountIDs = append(accountIDs, account.AccountID)
	}
	aliases, err := s.aliases.AccountAliases(ctx, accountIDs)
	if err != nil {
		s.logger.Warn("portal_account_alias_lookup_failed", "error", err)
		return nil
	}
	return aliases
}

func (s *portalServer) environmentSwitchHTML() string {
	options := s.environmentSwitchOptions()
	var b strings.Builder
	b.WriteString(`<div class="env-switch"><div class="env-switch-head"><strong>环境切换</strong><span>网页只展示状态和本机命令，真实切换必须登录服务器执行脚本。</span></div><div class="env-switch-grid">`)
	for _, option := range options {
		current := ""
		if option.Current {
			current = `<span class="env-current">当前运行</span>`
		}
		command := option.Command
		if !option.Exists {
			command = "先创建 " + option.Path
		}
		warning := ""
		if option.Warning != "" {
			warning = `<p class="env-warning">` + html.EscapeString(option.Warning) + `</p>`
		}
		b.WriteString(`<div class="env-switch-card ` + html.EscapeString(option.StatusClass) + `">`)
		b.WriteString(`<div class="env-switch-title"><strong>` + html.EscapeString(option.Label) + `</strong><span class="env-status ` + html.EscapeString(option.StatusClass) + `">` + html.EscapeString(option.StatusText) + `</span>` + current + `</div>`)
		b.WriteString(`<p><span>配置文件</span><b>` + html.EscapeString(option.Path) + `</b></p>`)
		b.WriteString(`<div class="env-switch-metrics">`)
		b.WriteString(`<div><span>账户</span><b>` + fmt.Sprintf("%d/%d", option.AccountSummary.Enabled, option.AccountSummary.Configured) + `</b></div>`)
		b.WriteString(`<div><span>下单账户</span><b>` + fmt.Sprintf("%d", option.AccountSummary.TradingEnabled) + `</b></div>`)
		b.WriteString(`<div><span>Redis</span><b>` + yesNo(option.RedisConfigured) + `</b></div>`)
		b.WriteString(`<div><span>DB</span><b>` + yesNo(option.DatabaseConfigured) + `</b></div>`)
		b.WriteString(`<div><span>自动刷新</span><b>` + yesNo(option.AutoRefreshEnabled) + `</b></div>`)
		b.WriteString(`</div>`)
		b.WriteString(`<pre class="env-command"><code>` + html.EscapeString(command) + `</code></pre>`)
		b.WriteString(warning)
		b.WriteString(`</div>`)
	}
	b.WriteString(`</div><p class="env-note">生产切换脚本默认拒绝 <code>trading_enabled=true</code> 的生产配置；确需开放生产交易时，需要在服务器本机显式追加安全确认参数。</p></div>`)
	return b.String()
}

func (s *portalServer) environmentSwitchOptions() []environmentSwitchOption {
	type optionDef struct {
		label       string
		expected    relayconfig.Environment
		candidates  []string
		commandArg  string
		missingPath string
	}
	defs := []optionDef{
		{
			label:       "测试环境",
			expected:    relayconfig.EnvironmentTest,
			candidates:  []string{"config/relay.test.yaml", "config/relay.local.yaml"},
			commandArg:  "test",
			missingPath: "config/relay.test.yaml",
		},
		{
			label:       "生产环境",
			expected:    relayconfig.EnvironmentProduction,
			candidates:  []string{"config/relay.prod.yaml"},
			commandArg:  "production",
			missingPath: "config/relay.prod.yaml",
		},
	}

	options := make([]environmentSwitchOption, 0, len(defs))
	currentPath := absPath(s.configPath)
	for _, def := range defs {
		path, exists := firstExistingProjectPath(s.root, def.candidates)
		if path == "" {
			path = filepath.Join(s.root, def.missingPath)
		}
		option := environmentSwitchOption{
			Label:               def.label,
			Path:                projectRelativePath(s.root, path),
			Command:             filepath.Join(s.root, "scripts", "switch-relay-env.sh") + " " + def.commandArg,
			ExpectedEnvironment: def.expected,
			Exists:              exists,
			StatusClass:         "missing",
			StatusText:          "缺配置",
		}
		if !exists {
			option.Warning = "未找到本地配置。请先按 example 模板创建未跟踪配置文件，并确认凭据不进入 Git。"
			options = append(options, option)
			continue
		}
		cfg, err := relayconfig.Load(path)
		if err != nil {
			option.StatusClass = "invalid"
			option.StatusText = "校验失败"
			option.Warning = err.Error()
			options = append(options, option)
			continue
		}
		option.ServiceEnvironment = cfg.Service.Environment
		option.AccountSummary = summarizePortalAccounts(cfg.Accounts)
		option.RedisConfigured = strings.TrimSpace(cfg.Redis.URL) != ""
		option.DatabaseConfigured = strings.TrimSpace(cfg.Database.DSN) != ""
		option.AutoRefreshEnabled = cfg.AutoRefreshEnabled()
		option.Current = absPath(path) == currentPath
		option.StatusClass = "ready"
		option.StatusText = "可切换"
		if option.Current {
			option.StatusClass = "current"
			option.StatusText = "运行中"
		}
		if cfg.Service.Environment != def.expected {
			option.StatusClass = "invalid"
			option.StatusText = "环境不符"
			option.Warning = fmt.Sprintf("配置内 service.environment=%s，与目标 %s 不一致。", cfg.Service.Environment, def.expected)
		}
		if def.expected == relayconfig.EnvironmentProduction && option.AccountSummary.TradingEnabled > 0 {
			option.Warning = "生产配置中存在 trading_enabled=true。切换脚本默认拒绝，除非服务器本机显式确认开放生产交易。"
			if !option.Current {
				option.StatusClass = "guarded"
				option.StatusText = "需确认"
			}
		}
		options = append(options, option)
	}
	return options
}

func yesNo(value bool) string {
	if value {
		return "是"
	}
	return "否"
}

func firstExistingProjectPath(root string, candidates []string) (string, bool) {
	for _, candidate := range candidates {
		path := filepath.Join(root, candidate)
		if _, err := os.Stat(path); err == nil {
			return path, true
		}
	}
	return "", false
}

func absPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

func projectRelativePath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

func (s *portalServer) handleAPIConsole(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api-console" {
		http.NotFound(w, r)
		return
	}

	var body bytes.Buffer
	if err := apiConsoleTemplate.Execute(&body, map[string]string{
		"PublicURL": publicURL,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.render(w, pageData{
		Title:   "接口测试台",
		Active:  "console",
		Summary: "Form-based API console",
		Head:    template.HTML(`<link rel="stylesheet" href="/assets/api-console.css?v=20260801-0006">`),
		Content: template.HTML(body.String()),
		Scripts: template.HTML(`<script defer src="/assets/api-console.js?v=20260806-0001"></script>`),
	})
}

func (s *portalServer) handleTradeTerminal(w http.ResponseWriter, r *http.Request) {
	if !isTradeTerminalPath(r.URL.Path) && !isTradeTerminalPath(r.URL.EscapedPath()) {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	templateData := map[string]string{
		"PublicURL":        publicURL,
		"Environment":      string(s.cfg.Service.Environment),
		"EnvironmentClass": "test",
		"EnvironmentLabel": "测试环境",
	}
	if s.cfg.Service.Environment == relayconfig.EnvironmentProduction {
		templateData["EnvironmentClass"] = "production"
		templateData["EnvironmentLabel"] = "生产环境"
	}
	w.Header().Set("Cache-Control", "no-store")
	if !s.terminalSelection(r, templateData) {
		http.NotFound(w, r)
		return
	}
	if len(s.controls) > 0 {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		if c := s.controls["test/"+templateData["SelectedAccount"]]; c != nil && templateData["TestLedger"] != "" && c.allows(r) {
			templateData["PaperTrading"] = "true"
			templateData["EnvironmentLabel"] = "华鑫仿真"
		}
	}
	if templateData["TestLedger"] != "" && s.cfg.Service.FuturesTestViewerURL != "" {
		templateData["FuturesViewerLabel"] = "飞泰期货 TEST"
		if !s.cfg.Service.FuturesTestTradingEnabled {
			templateData["FuturesViewerLabel"] += " · 只读"
		}
	}
	if mode := templateData["TestQueryMode"]; mode != "" {
		w.Header().Set(terminalModeHeader, mode)
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	}
	if err := tradeTerminalTemplate.Execute(w, templateData); err != nil {
		s.logger.Error("render_trade_terminal_failed", "error", err)
	}
}

func isTradeTerminalPath(path string) bool {
	path = strings.TrimSpace(path)
	return path == "/trade" ||
		strings.HasPrefix(path, "/trade#") ||
		strings.HasPrefix(path, "/trade%23") ||
		strings.HasPrefix(path, "/trade/")
}

func (s *portalServer) handleJobStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/jobs" {
		http.NotFound(w, r)
		return
	}

	var body bytes.Buffer
	if err := jobStatusTemplate.Execute(&body, map[string]any{
		"PublicURL":  publicURL,
		"Simulation": s.simulationDirectory(),
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.render(w, pageData{
		Title:   "任务状态",
		Active:  "jobs",
		Summary: "Daily jobs and background process monitor",
		Head:    template.HTML(`<link rel="stylesheet" href="/assets/job-status.css?v=20261223-01">`),
		Content: template.HTML(body.String()),
		Scripts: template.HTML(`<script defer src="/assets/job-status.js?v=20261223-01"></script>`),
	})
}

func (s *portalServer) handleOperationsStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/operations" {
		http.NotFound(w, r)
		return
	}

	var body bytes.Buffer
	if err := operationsStatusTemplate.Execute(&body, map[string]any{
		"Simulation":             len(s.testAccounts) > 0,
		"FuturesTest":            s.cfg.Service.FuturesTestViewerURL != "",
		"PublicURL":              publicURL,
		"Environment":            serviceEnvironment,
		"CredentialAdminEnabled": s.credentialAdminAvailable,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.render(w, pageData{
		Title:   "运行运维",
		Active:  "operations",
		Summary: "Gateway heartbeat, Redis Stream lag and dead-letter operations",
		Head:    template.HTML(`<link rel="stylesheet" href="/assets/operations-status.css?v=20261223-01">`),
		Content: template.HTML(body.String()),
		Scripts: template.HTML(`<script defer src="/assets/operations-status.js?v=20261223-01"></script>`),
	})
}

func (s *portalServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"service":    "relay-docs",
		"mode":       "documentation-portal",
		"status":     "ok",
		"public_url": publicURL,
		"time":       timeutil.Now().Format(time.RFC3339Nano),
	})
}

func (s *portalServer) handleDocsIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/docs" {
		http.NotFound(w, r)
		return
	}

	var b strings.Builder
	b.WriteString(`<section class="panel"><h1>文档</h1><div class="doc-list">`)
	for _, doc := range s.documents() {
		if _, ok := s.publicFiles["/raw/"+doc.Path]; !ok {
			continue
		}
		fmt.Fprintf(&b, `<a class="doc-item" href="/docs/%s"><strong>%s</strong><span>%s</span><code>%s</code></a>`,
			html.EscapeString(doc.Slug),
			html.EscapeString(doc.Title),
			html.EscapeString(doc.Description),
			html.EscapeString(doc.Path),
		)
	}
	b.WriteString(`</div></section>`)

	s.render(w, pageData{
		Title:   "文档",
		Active:  "docs",
		Content: template.HTML(b.String()),
		Docs:    s.documents(),
	})
}

func (s *portalServer) handleDoc(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/docs/")
	if r.URL.Path == "/tests" {
		slug = "tests"
	}
	doc, ok := s.findDoc(slug)
	if !ok {
		http.NotFound(w, r)
		return
	}

	body, ok := s.publicFiles["/raw/"+doc.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}

	var content strings.Builder
	fmt.Fprintf(&content, `<div class="doc-tools"><a href="/raw/%s">Raw</a></div>`, html.EscapeString(doc.Path))
	content.WriteString(renderMarkdown(string(body)))

	active := "docs"
	if slug == "tests" {
		active = "tests"
	}
	s.render(w, pageData{
		Title:   doc.Title,
		Active:  active,
		Summary: doc.Path,
		Content: template.HTML(content.String()),
		Docs:    s.documents(),
		Doc:     &doc,
	})
}

func (s *portalServer) render(w http.ResponseWriter, data pageData) {
	data.Generated = timeutil.Now().Format("2006-01-02 15:04:05")
	data.EnvironmentLabel, data.EnvironmentClass = environmentView(s.cfg.Service.Environment)
	if len(s.testAccounts) > 0 && (data.Active == "home" || data.Active == "operations" || data.Active == "jobs") {
		data.EnvironmentLabel, data.EnvironmentClass = "实盘 / 仿真", "mixed"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := portalTemplate.Execute(w, data); err != nil {
		s.logger.Error("render_page_failed", "error", err)
	}
}

func (s *portalServer) findDoc(slug string) (docPage, bool) {
	for _, doc := range s.documents() {
		if doc.Slug == slug {
			return doc, true
		}
	}
	return docPage{}, false
}

func renderMarkdown(md string) string {
	lines := strings.Split(md, "\n")
	var b strings.Builder
	inCode := false
	inUL := false
	inOL := false
	inTable := false

	closeLists := func() {
		if inUL {
			b.WriteString("</ul>")
			inUL = false
		}
		if inOL {
			b.WriteString("</ol>")
			inOL = false
		}
	}
	closeTable := func() {
		if inTable {
			b.WriteString("</tbody></table>")
			inTable = false
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			closeLists()
			closeTable()
			if inCode {
				b.WriteString("</code></pre>")
				inCode = false
			} else {
				b.WriteString("<pre><code>")
				inCode = true
			}
			continue
		}
		if inCode {
			b.WriteString(html.EscapeString(line))
			b.WriteByte('\n')
			continue
		}
		if trimmed == "" {
			closeLists()
			closeTable()
			continue
		}
		if isMarkdownTableRow(trimmed) {
			closeLists()
			if isMarkdownTableSeparator(trimmed) {
				continue
			}
			if !inTable {
				b.WriteString("<table><tbody>")
				inTable = true
			}
			b.WriteString("<tr>")
			for _, cell := range splitTableRow(trimmed) {
				fmt.Fprintf(&b, "<td>%s</td>", inlineMarkdown(cell))
			}
			b.WriteString("</tr>")
			continue
		}
		closeTable()
		if match := headingPattern.FindStringSubmatch(trimmed); match != nil {
			closeLists()
			level := len(match[1])
			fmt.Fprintf(&b, "<h%d>%s</h%d>", level, inlineMarkdown(match[2]), level)
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			if inOL {
				b.WriteString("</ol>")
				inOL = false
			}
			if !inUL {
				b.WriteString("<ul>")
				inUL = true
			}
			fmt.Fprintf(&b, "<li>%s</li>", inlineMarkdown(strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))))
			continue
		}
		if match := numberPattern.FindStringSubmatch(trimmed); match != nil {
			if inUL {
				b.WriteString("</ul>")
				inUL = false
			}
			if !inOL {
				b.WriteString("<ol>")
				inOL = true
			}
			fmt.Fprintf(&b, "<li>%s</li>", inlineMarkdown(match[1]))
			continue
		}
		closeLists()
		fmt.Fprintf(&b, "<p>%s</p>", inlineMarkdown(trimmed))
	}
	closeLists()
	closeTable()
	if inCode {
		b.WriteString("</code></pre>")
	}
	return b.String()
}

func isMarkdownTableRow(line string) bool {
	return strings.HasPrefix(line, "|") && strings.HasSuffix(line, "|")
}

func isMarkdownTableSeparator(line string) bool {
	for _, char := range strings.Trim(line, "| ") {
		if char != '-' && char != ':' && char != '|' && char != ' ' {
			return false
		}
	}
	return true
}

func splitTableRow(line string) []string {
	trimmed := strings.Trim(line, "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func inlineMarkdown(text string) string {
	escaped := html.EscapeString(text)
	escaped = strings.ReplaceAll(escaped, "`", "")
	return sdkLinkPattern.ReplaceAllString(escaped, `<a href="$2">$1</a>`)
}

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Title}} - relay</title>
  <style>
    :root {
      --bg: #f8f9ff;
      --panel: #ffffff;
      --panel-soft: #eff4ff;
      --surface-high: #dee9fc;
      --text: #121c2a;
      --muted: #3d4947;
      --muted-2: #6d7a77;
      --line: #bcc9c6;
      --line-soft: #d9e3f6;
      --accent: #00685f;
      --accent-strong: #008378;
      --accent-soft: #e5f5f2;
      --blue: #0058be;
      --code: #edf2f8;
      --shadow: 0 2px 8px rgba(18, 28, 42, 0.05);
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      background: var(--bg);
      color: var(--text);
      font: 15px/1.6 Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
    }
    header {
      position: sticky;
      top: 0;
      z-index: 10;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 18px;
      height: 56px;
      padding: 0 32px;
      border-bottom: 1px solid var(--line);
      background: rgba(255,255,255,0.98);
      backdrop-filter: blur(10px);
    }
    .brand {
      display: flex;
      align-items: baseline;
      gap: 10px;
      color: var(--text);
      text-decoration: none;
      font-weight: 800;
      font-size: 20px;
      letter-spacing: 0;
    }
    .brand span {
      color: var(--muted-2);
      font-size: 12px;
      font-weight: 600;
    }
    nav {
      display: flex;
      gap: 20px;
      flex-wrap: wrap;
      justify-content: flex-end;
    }
    nav a, .actions a, .doc-tools a {
      display: inline-flex;
      align-items: center;
      min-height: 36px;
      padding: 7px 0;
      border: 0;
      border-bottom: 2px solid transparent;
      border-radius: 0;
      color: var(--text);
      background: transparent;
      text-decoration: none;
      font-weight: 650;
      font-size: 14px;
    }
    nav a:hover, nav a.active, .actions a:hover, .doc-tools a:hover {
      color: var(--accent);
      border-bottom-color: var(--accent);
      background: transparent;
    }
    .actions a, .doc-tools a {
      min-height: 36px;
      padding: 7px 12px;
      border: 1px solid var(--line);
      border-radius: 6px;
      background: #fff;
      font-size: 13px;
    }
    .actions a:hover, .doc-tools a:hover {
      border-color: var(--accent);
      background: var(--accent-soft);
    }
    main {
      width: min(1280px, calc(100vw - 64px));
      margin: 28px auto 56px;
    }
    .meta {
      display: flex;
      flex-wrap: wrap;
      gap: 10px 18px;
      margin-bottom: 18px;
      color: var(--muted-2);
      font-size: 13px;
    }
    .app-page {
      min-width: 0;
    }
    .hero, .panel {
      border: 1px solid var(--line);
      border-radius: 8px;
      background: var(--panel);
      box-shadow: var(--shadow);
    }
    .hero {
      padding: 28px 30px;
    }
    .env-console {
      margin-top: 16px;
      padding: 22px;
      border: 1px solid var(--line);
      border-radius: 8px;
      background: #fff;
      box-shadow: var(--shadow);
    }
    .env-console.production {
      border-color: #f3b8bf;
      background: #fff8f9;
    }
    .env-console.test {
      border-color: #adc6ff;
      background: #f8fbff;
    }
    .env-console-head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
    }
    .env-console-head h2 {
      margin: 0;
    }
    .env-console-head strong {
      display: inline-flex;
      align-items: center;
      min-height: 34px;
      padding: 7px 12px;
      border-radius: 6px;
      background: var(--accent);
      color: #fff;
      white-space: nowrap;
    }
    .env-console.production .env-console-head strong {
      background: #c8102e;
    }
    .env-metrics {
      display: grid;
      grid-template-columns: repeat(6, minmax(0, 1fr));
      gap: 10px;
      margin: 18px 0 14px;
    }
    .env-metrics div {
      min-height: 64px;
      padding: 10px;
      border: 1px solid var(--line);
      border-radius: 6px;
      background: rgba(255,255,255,0.86);
    }
    .env-metrics span {
      display: block;
      margin-bottom: 6px;
      color: var(--muted-2);
      font-size: 12px;
    }
    .env-metrics b {
      display: block;
      overflow: hidden;
      color: var(--text);
      font-size: 13px;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    .env-note {
      color: var(--muted-2);
      font-size: 13px;
    }
    .env-switch {
      margin: 16px 0;
      padding: 14px;
      border: 1px solid var(--line);
      border-radius: 8px;
      background: rgba(255,255,255,0.78);
    }
    .env-switch-head {
      display: flex;
      align-items: baseline;
      justify-content: space-between;
      gap: 12px;
      margin-bottom: 12px;
    }
    .env-switch-head strong {
      color: var(--text);
      font-size: 15px;
    }
    .env-switch-head span {
      color: var(--muted);
      font-size: 12px;
    }
    .env-switch-grid {
      display: grid;
      grid-template-columns: repeat(2, minmax(0, 1fr));
      gap: 12px;
    }
    .env-switch-card {
      padding: 12px;
      border: 1px solid var(--line);
      border-radius: 8px;
      background: #fff;
    }
    .env-switch-card.current {
      border-color: var(--blue);
      box-shadow: inset 0 0 0 1px rgba(0,88,190,0.12);
    }
    .env-switch-card.guarded {
      border-color: #f59e0b;
      background: #fffbeb;
    }
    .env-switch-card.invalid,
    .env-switch-card.missing {
      border-color: #fecaca;
      background: #fff7f7;
    }
    .env-switch-title {
      display: flex;
      align-items: center;
      gap: 8px;
      margin-bottom: 10px;
    }
    .env-switch-title strong {
      font-size: 14px;
    }
    .env-status,
    .env-current {
      display: inline-flex;
      align-items: center;
      min-height: 22px;
      padding: 3px 7px;
      border-radius: 999px;
      background: #eef2ff;
      color: #3730a3;
      font-size: 12px;
      font-weight: 750;
    }
    .env-status.current,
    .env-current {
      background: #d8e2ff;
      color: #004395;
    }
    .env-status.guarded {
      background: #fef3c7;
      color: #92400e;
    }
    .env-status.invalid,
    .env-status.missing {
      background: #fee2e2;
      color: #991b1b;
    }
    .env-switch-card p {
      margin: 8px 0;
      color: var(--muted);
      font-size: 12px;
    }
    .env-switch-card p span {
      display: block;
      margin-bottom: 4px;
    }
    .env-switch-card p b {
      color: var(--text);
      word-break: break-all;
    }
    .env-switch-metrics {
      display: grid;
      grid-template-columns: repeat(5, minmax(0, 1fr));
      gap: 6px;
      margin: 10px 0;
    }
    .env-switch-metrics div {
      min-height: 48px;
      padding: 7px;
      border: 1px solid var(--line);
      border-radius: 6px;
      background: #f8fafc;
    }
    .env-switch-metrics span {
      display: block;
      color: var(--muted);
      font-size: 11px;
    }
    .env-switch-metrics b {
      display: block;
      margin-top: 4px;
      color: var(--text);
      font-size: 12px;
    }
    .env-command {
      margin: 10px 0 0;
      padding: 9px;
      overflow-x: auto;
      border-radius: 6px;
      background: #111827;
      color: #e5e7eb;
      font-size: 12px;
    }
    .env-warning {
      color: #991b1b !important;
      font-weight: 650;
    }
    .eyebrow {
      margin: 0 0 8px;
      color: var(--accent);
      font-size: 12px;
      font-weight: 800;
      text-transform: uppercase;
      letter-spacing: 0.08em;
    }
    h1, h2, h3, h4 { line-height: 1.25; }
    h1 { margin: 0 0 12px; font-size: 32px; letter-spacing: 0; }
    h2 { margin-top: 28px; font-size: 22px; letter-spacing: 0; }
    h3 { margin-top: 22px; font-size: 18px; }
    p { margin: 10px 0; }
    .actions {
      display: flex;
      flex-wrap: wrap;
      gap: 9px;
      margin-top: 22px;
    }
    .grid {
      display: grid;
      grid-template-columns: repeat(4, minmax(0, 1fr));
      gap: 14px;
      margin-top: 16px;
    }
    .card, .doc-item {
      display: flex;
      flex-direction: column;
      gap: 8px;
      min-height: 118px;
      padding: 18px;
      border: 1px solid var(--line);
      border-radius: 8px;
      background: var(--panel);
      color: var(--text);
      text-decoration: none;
    }
    .card:hover, .doc-item:hover {
      border-color: var(--accent);
      box-shadow: var(--shadow);
    }
    .card span, .doc-item span {
      color: var(--muted);
      font-size: 13px;
    }
    .doc-list {
      display: grid;
      grid-template-columns: repeat(2, minmax(0, 1fr));
      gap: 14px;
      margin-top: 18px;
    }
    .panel, article {
      padding: 26px;
    }
    article {
      border: 1px solid var(--line);
      border-radius: 8px;
      background: var(--panel);
      box-shadow: var(--shadow);
      overflow-x: auto;
    }
    .doc-tools {
      display: flex;
      justify-content: flex-end;
      margin-bottom: 16px;
    }
    code {
      padding: 2px 5px;
      border-radius: 5px;
      background: var(--code);
      font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
      font-size: 0.92em;
    }
    pre {
      padding: 16px;
      border-radius: 8px;
      overflow-x: auto;
      background: #101828;
      color: #eef2f6;
      line-height: 1.45;
    }
    pre code {
      padding: 0;
      background: transparent;
      color: inherit;
    }
    .tree {
      min-height: 220px;
      white-space: pre;
    }
    table {
      width: 100%;
      margin: 16px 0;
      border-collapse: collapse;
      font-size: 14px;
    }
    tr:nth-child(even) td {
      background: #fbfcff;
    }
    td, th {
      border: 1px solid var(--line-soft);
      padding: 8px 10px;
      vertical-align: top;
    }
    th {
      background: var(--panel-soft);
      color: var(--text);
      font-size: 12px;
      text-transform: uppercase;
    }
    td:first-child {
      font-weight: 650;
      white-space: nowrap;
    }
    footer {
      width: min(1280px, calc(100vw - 64px));
      margin: 0 auto 24px;
      color: var(--muted);
      font-size: 12px;
    }
    @media (max-width: 860px) {
      header { height: auto; align-items: flex-start; padding: 14px 18px; flex-direction: column; }
      nav { justify-content: flex-start; }
      main { width: min(100vw - 24px, 1280px); margin-top: 18px; }
      .grid, .doc-list { grid-template-columns: 1fr; }
      .env-metrics { grid-template-columns: repeat(2, minmax(0, 1fr)); }
      .env-console-head { align-items: flex-start; flex-direction: column; }
      .env-switch-head { align-items: flex-start; flex-direction: column; }
      .env-switch-grid { grid-template-columns: 1fr; }
      .env-switch-metrics { grid-template-columns: repeat(2, minmax(0, 1fr)); }
      .hero, .panel, article { padding: 20px; }
    }
  </style>
  {{.Head}}
</head>
<body>
  <header>
    <a class="brand" href="/">Relay Trader <span>9092</span></a>
    <nav>
      <a class="{{if eq .Active "home"}}active{{end}}" href="/">首页</a>
      <a class="{{if eq .Active "docs"}}active{{end}}" href="/docs">文档</a>
      <a class="{{if eq .Active "console"}}active{{end}}" href="/api-console">API Console</a>
      <a href="/trade">交易终端</a>
      <a class="{{if eq .Active "jobs"}}active{{end}}" href="/jobs">任务</a>
      <a href="/docs/python-sdk">SDK</a>
      <a class="{{if eq .Active "tests"}}active{{end}}" href="/tests">测试</a>
      <a href="/healthz">健康</a>
    </nav>
  </header>
  <main>
    <div class="meta">
      <span>生成时间: {{.Generated}}</span>
      {{if .Summary}}<span>{{.Summary}}</span>{{end}}
    </div>
    {{if or (eq .Active "home") (eq .Active "console") (eq .Active "jobs")}}
      <div class="app-page {{.Active}}-page">{{.Content}}</div>
    {{else}}
      <article>{{.Content}}</article>
    {{end}}
  </main>
  <footer>relay documentation portal. Basic API discovery is available here; trading and ledger routes follow the loaded local config.</footer>
  {{.Scripts}}
</body>
</html>`))
