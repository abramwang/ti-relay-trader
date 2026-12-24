package api

import (
	"bufio"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/credentials"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/futures"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/orderflow"
	relayperformance "ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

type Dependencies struct {
	FuturesTerminal FuturesTerminalReader
	FuturesOrders   FuturesOrderService
	Orders          OrderService
	Jobs            JobRunStore
	Settlements     SettlementStore
	Accounts        AccountAliasStore
	Performance     PerformanceService
	ResearchCosts   ResearchCostService
	CycleReviews    CycleReviewStore
	Operations      OperationsService
	CredentialAdmin CredentialAdminService
	CredentialToken string
	Market          *market.MeridianClient
	Events          *events.Hub
	AccountEvents   func(string) *events.Hub
	AccountGateway  func(context.Context, string) (redisstream.GatewayRuntimeStatus, error)
	DatabasePing    HealthCheckFunc
	RedisPing       HealthCheckFunc
	WorkerPing      HealthCheckFunc
	EventBridgePing HealthCheckFunc
}

type HealthCheckFunc func(context.Context) error

type FuturesTerminalReader interface {
	Snapshot(context.Context) []futures.TerminalAccount
}

type FuturesOrderService interface {
	Submit(context.Context, futures.OrderExecutionRequest) (futures.OrderExecutionResult, error)
	Lookup(context.Context, string, string) (futures.OrderExecutionResult, error)
}

const (
	settlementPageLimit          = 500
	settlementMaxRows            = 20000
	settlementAccountConcurrency = 3
	settlementValuationTimeout   = 30 * time.Second
)

type SingleOrderService interface {
	SubmitOrder(ctx context.Context, req trading.SubmitOrderRequest, opts orderflow.SubmitOptions) (orderflow.SubmitOrderResult, error)
	CancelOrder(ctx context.Context, req trading.CancelOrderRequest, opts orderflow.CancelOptions) (orderflow.CancelOrderResult, error)
}

type OrderService interface {
	SingleOrderService
	BatchSubmitOrders(ctx context.Context, req trading.BatchSubmitOrderRequest, opts orderflow.BatchSubmitOptions) (orderflow.BatchSubmitOrderResult, error)
	ListOrders(ctx context.Context, query trading.OrderQuery) (orderflow.ListOrdersResult, error)
	ListFills(ctx context.Context, query trading.FillQuery) (orderflow.ListFillsResult, error)
	GetAsset(ctx context.Context, accountID string) (orderflow.GetAssetResult, error)
	ListPositions(ctx context.Context, query trading.PositionQuery) (orderflow.ListPositionsResult, error)
	RefreshAsset(ctx context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error)
	RefreshPositions(ctx context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error)
	RefreshOrders(ctx context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error)
	RefreshFills(ctx context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error)
	RefreshFees(ctx context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error)
	ListOrderFees(ctx context.Context, query ledger.OrderFeeRecordQuery) (orderflow.ListOrderFeesResult, error)
}

type componentTransferService interface {
	ListComponentTransfers(ctx context.Context, query trading.ComponentTransferQuery) (orderflow.ListComponentTransfersResult, error)
}

type JobRunStore interface {
	UpsertJobRun(ctx context.Context, run ledger.JobRun) (ledger.JobRun, error)
	LatestJobRuns(ctx context.Context, jobNames []string) ([]ledger.JobRun, error)
	ListJobRuns(ctx context.Context, query ledger.JobRunQuery) ([]ledger.JobRun, error)
}

type SettlementStore interface {
	GetAssetSnapshot(ctx context.Context, accountID string, tradeDate string, snapshotType string) (trading.Asset, error)
	ListPositionSnapshots(ctx context.Context, query trading.PositionQuery) ([]trading.Position, error)
	PrunePositionSnapshots(ctx context.Context, accountID string, tradeDate string, snapshotType string, keep []trading.Position) (int64, error)
	UpsertAssetSnapshotForDate(ctx context.Context, asset trading.Asset, tradeDate string, snapshotType string, source string, rawPayload any, capturedAt time.Time) error
	UpsertPositionSnapshotWithType(ctx context.Context, position trading.Position, snapshotType string, source string, rawPayload any, capturedAt time.Time) error
	UpsertReconciliationRun(ctx context.Context, run ledger.ReconciliationRun) (ledger.ReconciliationRun, error)
	UpsertReconciliationInput(ctx context.Context, input ledger.ReconciliationInput) error
	UpsertReconciliationBreak(ctx context.Context, item ledger.ReconciliationBreak) error
	ListReconciliationBreaks(ctx context.Context, query ledger.ReconciliationBreakQuery) ([]ledger.ReconciliationBreak, error)
	GetDailyPerformance(ctx context.Context, accountID string, tradeDate string) (ledger.DailyPerformance, error)
	ListDailyPerformance(ctx context.Context, accountID string, dateFrom string, dateTo string) ([]ledger.DailyPerformance, error)
	RawStreamSummary(ctx context.Context, accountID string, start time.Time, end time.Time) ([]ledger.RawStreamSummaryBucket, error)
}

type CommandStatusStore interface {
	GetCommandStatus(ctx context.Context, originMessageID string) (ledger.CommandStatus, error)
}

type OrderCancelAttemptStore interface {
	ListOrderCancelAttempts(ctx context.Context, query ledger.OrderCancelAttemptQuery) ([]ledger.OrderCancelAttempt, error)
}

type AccountAliasStore interface {
	AccountAliases(ctx context.Context, accountIDs []string) (map[string]string, error)
	UpsertAccountAlias(ctx context.Context, accountID string, brokerID string, alias string) error
}

type feeRuleReader interface {
	ListFeeRules(ctx context.Context, query ledger.FeeRuleQuery) ([]ledger.FeeRule, error)
}

type PerformanceService interface {
	feeRuleReader
	CreateFeeRule(ctx context.Context, rule ledger.FeeRule) (ledger.FeeRule, error)
	CreateCashLedgerEntry(ctx context.Context, entry ledger.CashLedgerEntry) (ledger.CashLedgerEntry, error)
	ListCashLedgerEntries(ctx context.Context, query ledger.CashLedgerQuery) ([]ledger.CashLedgerEntry, error)
	ConfirmCashLedgerEntry(ctx context.Context, accountID, entryID, operator string) (ledger.CashLedgerEntry, error)
	VoidCashLedgerEntry(ctx context.Context, accountID, entryID, operator string) (ledger.CashLedgerEntry, error)
	CreateNavBaseline(ctx context.Context, baseline ledger.NavBaseline) (ledger.NavBaseline, error)
	ListNavBaselines(ctx context.Context, accountID string) ([]ledger.NavBaseline, error)
	CalculateContributions(ctx context.Context, accountID, tradeDate string) (relayperformance.ContributionResult, error)
	CalculateTradeQuality(ctx context.Context, accountID, dateFrom, dateTo string) (relayperformance.TradeQualityResult, error)
	CalculateReverseRepo(ctx context.Context, accountID, tradeDate string, persist bool) (relayperformance.ReverseRepoResult, error)
	ListReverseRepoAccruals(ctx context.Context, accountID, tradeDate string) ([]ledger.ReverseRepoAccrual, error)
	CalculateEconomicNAV(ctx context.Context, accountID, tradeDate string, options relayperformance.EconomicNAVOptions) (relayperformance.EconomicNAVResult, error)
	ReconcileEconomicNAV(ctx context.Context, accountID, tradeDate string, options relayperformance.EconomicNAVReconcileOptions) (relayperformance.EconomicNAVReconcileResult, error)
	ReviewNAVReconciliation(ctx context.Context, accountID, tradeDate string, options relayperformance.NAVReconciliationReviewOptions) (relayperformance.NAVReconciliationReviewResult, error)
	ListPerformanceNAVs(ctx context.Context, accountID, dateFrom, dateTo string) ([]ledger.PerformanceNAV, error)
	ListNAVReconciliations(ctx context.Context, accountID, dateFrom, dateTo string) ([]ledger.NAVReconciliation, error)
	GetPerformanceInception(ctx context.Context, accountID string) (ledger.PerformanceInception, error)
	UpsertPerformanceInception(ctx context.Context, item ledger.PerformanceInception) (ledger.PerformanceInception, error)
	CalculateCostLedger(ctx context.Context, accountID, tradeDate string, options relayperformance.CostLedgerOptions) (relayperformance.CostLedgerResult, error)
}

type OperationsService interface {
	Snapshot(ctx context.Context, force bool) (redisstream.RuntimeSnapshot, error)
	ListDeadLetters(ctx context.Context, query ledger.DeadLetterQuery) (ledger.DeadLetterPage, error)
	AddDeadLetterReview(ctx context.Context, review ledger.DeadLetterReview) (ledger.DeadLetterReview, error)
	ListDeadLetterReviews(ctx context.Context, streamKey, streamID string) ([]ledger.DeadLetterReview, error)
	ActionsWriteEnabled() bool
}

type CredentialAdminService interface {
	Status(ctx context.Context, accountID string, verifyDecryption bool) (credentials.CredentialStatus, error)
	Rotate(ctx context.Context, accountID, operator string, plaintext credentials.BrokerCredentials) (credentials.RotationResult, error)
	Disable(ctx context.Context, accountID, operator string) (credentials.DisableResult, error)
}

type PerformanceSeriesSummary struct {
	AccountID                string   `json:"account_id"`
	DateFrom                 string   `json:"date_from"`
	DateTo                   string   `json:"date_to"`
	Count                    int      `json:"count"`
	StartNetAsset            float64  `json:"start_net_asset"`
	EndNetAsset              float64  `json:"end_net_asset"`
	TotalPnL                 float64  `json:"total_pnl"`
	TotalReturn              float64  `json:"total_return"`
	MaxDrawdown              float64  `json:"max_drawdown"`
	BenchmarkSecurityID      string   `json:"benchmark_security_id,omitempty"`
	BenchmarkError           string   `json:"benchmark_error,omitempty"`
	BenchmarkStartClose      *float64 `json:"benchmark_start_close,omitempty"`
	BenchmarkEndClose        *float64 `json:"benchmark_end_close,omitempty"`
	BenchmarkTotalReturn     *float64 `json:"benchmark_total_return,omitempty"`
	BenchmarkMaxDrawdown     *float64 `json:"benchmark_max_drawdown,omitempty"`
	ExcessTotalReturn        *float64 `json:"excess_total_return,omitempty"`
	BenchmarkObservationDays int      `json:"benchmark_observation_days,omitempty"`
}

type PerformanceDefaultRange struct {
	AccountID       string `json:"account_id"`
	ReferenceDate   string `json:"reference_date"`
	DateFrom        string `json:"date_from"`
	DateTo          string `json:"date_to"`
	Available       bool   `json:"available"`
	FallbackApplied bool   `json:"fallback_applied"`
	AnchorSource    string `json:"anchor_source,omitempty"`
}

var errSettlementStoreUnavailable = errors.New("settlement store is unavailable")
var errMarketClientUnavailable = errors.New("meridian market client is unavailable")
var errBenchmarkBarsUnavailable = errors.New("benchmark bars are unavailable")
var errPerformanceScopeConflict = errors.New("performance query spans independently published NAV scopes")
var errPerformanceServiceUnavailable = errors.New("performance service is unavailable")

type publishedNAVRange struct {
	DateFrom string `json:"date_from"`
	DateTo   string `json:"date_to"`
	Count    int    `json:"count"`
	Scope    string `json:"scope"`
}

type performanceScopeConflict struct {
	Ranges []publishedNAVRange `json:"published_ranges"`
}

func (err *performanceScopeConflict) Error() string {
	parts := make([]string, 0, len(err.Ranges))
	for _, item := range err.Ranges {
		parts = append(parts, fmt.Sprintf("%s至%s（%d个日期）", item.DateFrom, item.DateTo, item.Count))
	}
	return "历史净值尚未连续，当前仅发布：" + strings.Join(parts, "、") + "。请分段查看，未恢复日期不能按零收益拼接。"
}

func (err *performanceScopeConflict) Unwrap() error { return errPerformanceScopeConflict }

type Server struct {
	simulationBaseline *simulationReader
	archivedPair       ArchivedPairReader

	readOnlyProfile bool
	singleTrades    *SecuritiesTrading
	refresh         *SecuritiesRefresh
	futuresTerminal FuturesTerminalReader
	futuresOrders   FuturesOrderService
	cfg             config.Config
	logger          *slog.Logger
	started         time.Time
	orders          OrderService
	jobs            JobRunStore
	settles         SettlementStore
	aliases         AccountAliasStore
	perf            PerformanceService
	researchCosts   ResearchCostService
	cycleReviews    CycleReviewStore
	ops             OperationsService
	credentialAdmin CredentialAdminService
	credentialToken string
	market          *market.MeridianClient
	events          *events.Hub
	accountEvents   func(string) *events.Hub
	accountGateway  func(context.Context, string) (redisstream.GatewayRuntimeStatus, error)
	health          statusHealthChecks
}

type statusHealthChecks struct {
	Database    HealthCheckFunc
	Redis       HealthCheckFunc
	Worker      HealthCheckFunc
	EventBridge HealthCheckFunc
}

func New(cfg config.Config, logger *slog.Logger) http.Handler {
	return NewWithDependencies(cfg, logger, Dependencies{})
}

func newServer(cfg config.Config, logger *slog.Logger, deps Dependencies) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	marketClient := deps.Market
	if marketClient == nil {
		var err error
		marketClient, err = market.NewMeridianClient(cfg.Market)
		if err != nil {
			logger.Warn("meridian_client_unavailable", "error", err)
		}
	}

	server := &Server{
		futuresTerminal: deps.FuturesTerminal,
		futuresOrders:   deps.FuturesOrders,
		cfg:             cfg,
		logger:          logger,
		started:         timeutil.Now(),
		orders:          deps.Orders,
		jobs:            deps.Jobs,
		settles:         deps.Settlements,
		aliases:         deps.Accounts,
		perf:            deps.Performance,
		researchCosts:   deps.ResearchCosts,
		cycleReviews:    deps.CycleReviews,
		ops:             deps.Operations,
		credentialAdmin: deps.CredentialAdmin,
		credentialToken: strings.TrimSpace(deps.CredentialToken),
		market:          marketClient,
		events:          deps.Events,
		accountEvents:   deps.AccountEvents,
		accountGateway:  deps.AccountGateway,
		health: statusHealthChecks{
			Database:    deps.DatabasePing,
			Redis:       deps.RedisPing,
			Worker:      deps.WorkerPing,
			EventBridge: deps.EventBridgePing,
		},
	}
	if server.events == nil {
		server.events = events.NewHub()
	}
	return server
}

func NewWithDependencies(cfg config.Config, logger *slog.Logger, deps Dependencies) http.Handler {
	server := newServer(cfg, logger, deps)
	return httpx.RequestLogger(server.logger)(server.routes())
}

func (server *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", server.handleHealthz)
	mux.HandleFunc("/v1/status", server.handleStatus)
	mux.HandleFunc("/v1/schema", server.handleSchema)
	mux.HandleFunc("/v1/account-routes", server.handleAccountRoutes)
	mux.HandleFunc("/v1/accounts", server.handleAccounts)
	mux.HandleFunc("/v1/futures/terminal", server.handleFuturesTerminal)
	mux.HandleFunc("/v1/futures/commands", server.handleFuturesCommands)
	mux.HandleFunc("/v1/futures/logs", server.handleFuturesLogs)
	mux.HandleFunc("/v1/futures/trading-control", server.handleFuturesTradingControl)
	mux.HandleFunc("/v1/futures/price-preview", server.handleFuturesPricePreview)
	mux.HandleFunc("/v1/futures/orders/preview", server.handleFuturesOrderPreview)
	mux.HandleFunc("/v1/futures/orders", server.handleFuturesOrderSubmit)
	mux.HandleFunc("/v1/futures/order-command", server.handleFuturesOrderCommand)
	mux.HandleFunc("/v1/futures/order-command/reconcile", server.handleFuturesOrderReconcile)
	mux.HandleFunc("/v1/futures/cancels", server.handleFuturesCancel)
	mux.HandleFunc("/v1/futures/cancel-command", server.handleFuturesCancelCommand)
	mux.HandleFunc("/v1/accounts/", server.handleAccountPath)
	mux.HandleFunc("/v1/performance/settings", server.handlePerformanceSettings)
	mux.HandleFunc("/v1/performance/fee-rules", server.handlePerformanceFeeRules)
	mux.HandleFunc("/v1/meridian/metadata/instruments", server.handleMeridianMetadataInstruments)
	mux.HandleFunc("/v1/meridian/metadata/status", server.handleMeridianMetadataStatus)
	mux.HandleFunc("/v1/meridian/metadata/adjust-factors", server.handleMeridianMetadataAdjustFactors)
	mux.HandleFunc("/v1/meridian/market/bars", server.handleMeridianMarketBars)
	mux.HandleFunc("/v1/meridian/market/snapshots", server.handleMeridianMarketSnapshots)
	mux.HandleFunc("/v1/meridian/market/etf-components", server.handleMeridianMarketETFComponents)
	mux.HandleFunc("/v1/meridian/market/etf-cash-components", server.handleMeridianMarketETFCashComponents)
	mux.HandleFunc("/v1/meridian/market/etf-pcf-status", server.handleMeridianMarketETFPCFStatus)
	mux.HandleFunc("/v1/meridian/stream/market/bars", server.handleMeridianMarketBarStream)
	mux.HandleFunc("/v1/meridian/stream/market/snapshots", server.handleMeridianMarketSnapshotStream)
	mux.HandleFunc("/v1/meridian/futures/status", server.handleMeridianFuturesStatus)
	mux.HandleFunc("/v1/meridian/futures/instruments", server.handleMeridianFuturesInstruments)
	mux.HandleFunc("/v1/meridian/futures/snapshots", server.handleMeridianFuturesSnapshots)
	mux.HandleFunc("/v1/meridian/futures/bars", server.handleMeridianFuturesBars)
	mux.HandleFunc("/v1/meridian/stream/futures/snapshots", server.handleMeridianFuturesSnapshotStream)
	mux.HandleFunc("/v1/meridian/stream/futures/bars", server.handleMeridianFuturesBarStream)
	mux.HandleFunc("/v1/events/stream", server.handleEventsStream)
	mux.HandleFunc("/v1/jobs/runs", server.handleJobRuns)
	mux.HandleFunc("/v1/command-status/", server.handleCommandStatus)
	mux.HandleFunc("/v1/order-cancel-attempts", server.handleOrderCancelAttempts)
	mux.HandleFunc("/v1/operations/status", server.handleOperationsStatus)
	mux.HandleFunc("/v1/operations/dlq/reviews", server.handleDeadLetterReviews)
	mux.HandleFunc("/v1/operations/dlq/review", server.handleDeadLetterReview)
	mux.HandleFunc("/v1/operations/dlq", server.handleDeadLetters)
	mux.HandleFunc("/v1/admin/credentials", server.handleCredentialAdmin)
	mux.HandleFunc("/v1/admin/credentials/rotate", server.handleCredentialRotate)
	mux.HandleFunc("/v1/admin/credentials/disable", server.handleCredentialDisable)
	mux.HandleFunc("/v1/settlements/snapshots", server.handleSettlementSnapshots)
	mux.HandleFunc("/v1/reconciliations/breaks", server.handleReconciliationBreaks)
	mux.HandleFunc("/v1/reconciliations/review-report", server.handleDailyReviewReport)
	mux.HandleFunc("/v1/history/orders", server.handleHistoryOrders)
	mux.HandleFunc("/v1/history/fills", server.handleHistoryFills)
	mux.HandleFunc("/v1/history/transfers", server.handleHistoryComponentTransfers)
	mux.HandleFunc("/v1/orders", server.handleOrders)
	mux.HandleFunc("/v1/orders/", server.handleOrderPath)
	mux.HandleFunc("/v1/fills", server.handleFills)
	mux.HandleFunc("/v1/transfers", server.handleComponentTransfers)
	mux.HandleFunc("/", server.handleNotFound)

	return mux
}

func (s *Server) handleCommandStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	store, ok := s.settles.(CommandStatusStore)
	if !ok || store == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "command status store is unavailable", nil)
		return
	}
	originMessageID, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/v1/command-status/"))
	if err != nil || strings.TrimSpace(originMessageID) == "" || strings.Contains(originMessageID, "/") {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid origin_message_id", nil)
		return
	}
	result, err := store.GetCommandStatus(r.Context(), originMessageID)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if (s.cfg.AccountProfile() != "" || s.readOnlyProfile || r.URL.Query().Has("account_id")) && !commandBelongsTo(result, r.URL.Query().Get("account_id")) {
		httpx.WriteNotFound(w, r)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleOrderCancelAttempts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	store, ok := s.settles.(OrderCancelAttemptStore)
	if !ok || store == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "cancel attempt store is unavailable", nil)
		return
	}
	query, err := parseOrderCancelAttemptQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid cancel attempt query", err.Error())
		return
	}
	if _, ok := s.cfg.AccountRoute(query.AccountID); !ok {
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "account route not found", nil)
		return
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	query.Limit = limit
	query.Cursor = strings.TrimSpace(query.Cursor)
	offset, err := strconv.Atoi(firstNonEmpty(query.Cursor, "0"))
	if err != nil || offset < 0 {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid cancel attempt query", "cursor must be a non-negative offset")
		return
	}
	fetchQuery := query
	if limit < 500 {
		fetchQuery.Limit = limit + 1
	}
	attempts, err := store.ListOrderCancelAttempts(r.Context(), fetchQuery)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	nextCursor := ""
	if len(attempts) > limit {
		attempts = attempts[:limit]
		nextCursor = strconv.Itoa(offset + limit)
	} else if limit == 500 && len(attempts) == limit {
		nextCursor = strconv.Itoa(offset + limit)
	}
	httpx.WriteOK(w, r, http.StatusOK, OrderCancelAttemptPage{
		CancelAttempts: attempts,
		Query:          query,
		Count:          len(attempts),
		NextCursor:     nextCursor,
	})
}

func (s *Server) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	hub := s.events
	accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
	if s.cfg.AccountProfile() != "" || s.accountEvents != nil {
		if s.accountEvents == nil || s.health.EventBridge == nil || s.health.EventBridge(r.Context()) != nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account event bridge unavailable", nil)
			return
		}
		hub = s.accountEvents(accountID)
		if hub == nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account event stream unavailable", nil)
			return
		}
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "streaming is not supported", nil)
		return
	}
	lastEventID := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if lastEventID == "" {
		lastEventID = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	ch, resume, unsubscribe := hub.SubscribeFrom(r.Context(), events.Subscription{
		AccountID: accountID,
		Buffer:    64,
	}, lastEventID)
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = io.WriteString(w, "retry: 3000\n\n")
	if err := writeSSEEvent(w, events.Event{
		Type:       events.TypeConnected,
		AccountIDs: accountIDsForFilter(accountID),
		Time:       timeutil.Now(),
		Source:     "relay-api",
		Data: map[string]any{
			"account_id":              accountID,
			"request_id":              httpx.RequestID(r),
			"requested_cursor":        resume.RequestedCursor,
			"current_cursor":          resume.CurrentCursor,
			"oldest_cursor":           resume.OldestCursor,
			"resume_status":           resume.Status,
			"replayed_events":         len(resume.Events),
			"replay_capacity":         hub.ReplayCapacity(),
			"reconciliation_required": resume.ReconciliationRequired,
		},
	}); err != nil {
		return
	}
	flusher.Flush()
	if resume.Status == "gap" {
		if err := writeSSEEvent(w, events.Event{
			ID:         resume.CurrentCursor,
			Type:       events.TypeGap,
			AccountIDs: accountIDsForFilter(accountID),
			Time:       timeutil.Now(),
			Source:     "relay-api",
			Data: map[string]any{
				"reason":                  resume.Reason,
				"requested_cursor":        resume.RequestedCursor,
				"oldest_cursor":           resume.OldestCursor,
				"current_cursor":          resume.CurrentCursor,
				"reconciliation_required": true,
			},
		}); err != nil {
			return
		}
		flusher.Flush()
	} else {
		for _, event := range resume.Events {
			if err := writeSSEEvent(w, event); err != nil {
				return
			}
			flusher.Flush()
		}
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case event, ok := <-ch:
			if !ok {
				return
			}
			if err := writeSSEEvent(w, event); err != nil {
				return
			}
			flusher.Flush()
		case now := <-heartbeat.C:
			if err := writeSSEEvent(w, events.Event{
				Type:       events.TypeHeartbeat,
				AccountIDs: accountIDsForFilter(accountID),
				Time:       timeutil.InBusinessLocation(now),
				Source:     "relay-api",
				Data: map[string]any{
					"current_cursor": hub.CurrentCursor(),
				},
			}); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func writeSSEEvent(w io.Writer, event events.Event) error {
	if event.Type == "" {
		event.Type = "relay.event"
	}
	if event.Time.IsZero() {
		event.Time = timeutil.Now()
	} else {
		event.Time = timeutil.InBusinessLocation(event.Time)
	}
	if event.ID != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", event.ID); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "event: %s\n", event.Type); err != nil {
		return err
	}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if _, err := fmt.Fprintf(w, "data: %s\n", line); err != nil {
			return err
		}
	}
	_, err = io.WriteString(w, "\n")
	return err
}

func accountIDsForFilter(accountID string) []string {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil
	}
	return []string{accountID}
}

func (s *Server) handleMeridianMetadataInstruments(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MetadataInstruments(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_metadata_instruments_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian metadata request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian metadata request failed")
}

func (s *Server) handleMeridianMetadataStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MetadataStatus(r.Context())
	if err != nil {
		s.logger.Warn("meridian_metadata_status_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian metadata status request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian metadata status request failed")
}

func (s *Server) handleMeridianMetadataAdjustFactors(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MetadataAdjustFactors(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_metadata_adjust_factors_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian metadata request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian metadata request failed")
}

func (s *Server) handleMeridianMarketSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MarketSnapshots(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_market_snapshots_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian market request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian market request failed")
}

func (s *Server) handleMeridianMarketBars(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MarketBars(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_market_bars_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian market request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian market request failed")
}

func (s *Server) handleMeridianMarketETFComponents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MarketETFComponents(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_market_etf_components_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian ETF PCF request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian ETF PCF request failed")
}

func (s *Server) handleMeridianMarketETFCashComponents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MarketETFCashComponents(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_market_etf_cash_components_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian ETF PCF request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian ETF PCF request failed")
}

func (s *Server) handleMeridianMarketETFPCFStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.MarketETFPCFStatus(r.Context())
	if err != nil {
		s.logger.Warn("meridian_market_etf_pcf_status_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian ETF PCF status request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian ETF PCF status request failed")
}

func (s *Server) handleMeridianMarketBarStream(w http.ResponseWriter, r *http.Request) {
	s.handleMeridianMarketStream(w, r, "bars", s.marketBarStream)
}

func (s *Server) handleMeridianMarketSnapshotStream(w http.ResponseWriter, r *http.Request) {
	s.handleMeridianMarketStream(w, r, "snapshots", s.marketSnapshotStream)
}

func (s *Server) handleMeridianFuturesStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.FuturesStatus(r.Context())
	if err != nil {
		s.logger.Warn("meridian_futures_status_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian futures status request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian futures status request failed")
}

func (s *Server) handleMeridianFuturesSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.FuturesSnapshots(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_futures_snapshots_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian futures request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian futures request failed")
}

func (s *Server) handleMeridianFuturesInstruments(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.FuturesInstruments(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_futures_instruments_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian futures instruments request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian futures instruments request failed")
}

func (s *Server) handleMeridianFuturesBars(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	response, err := s.market.FuturesBars(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_futures_bars_failed", "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian futures request failed", err.Error())
		return
	}
	s.writeMeridianResponse(w, r, response, "meridian futures request failed")
}

func (s *Server) handleMeridianFuturesSnapshotStream(w http.ResponseWriter, r *http.Request) {
	s.handleMeridianMarketStream(w, r, "futures_snapshots", s.futuresSnapshotStream)
}

func (s *Server) handleMeridianFuturesBarStream(w http.ResponseWriter, r *http.Request) {
	s.handleMeridianMarketStream(w, r, "futures_bars", s.futuresBarStream)
}

func (s *Server) marketBarStream(ctx context.Context, values url.Values) (*http.Response, error) {
	return s.market.MarketBarStream(ctx, values)
}

func (s *Server) marketSnapshotStream(ctx context.Context, values url.Values) (*http.Response, error) {
	return s.market.MarketSnapshotStream(ctx, values)
}

func (s *Server) futuresSnapshotStream(ctx context.Context, values url.Values) (*http.Response, error) {
	return s.market.FuturesSnapshotStream(ctx, values)
}

func (s *Server) futuresBarStream(ctx context.Context, values url.Values) (*http.Response, error) {
	return s.market.FuturesBarStream(ctx, values)
}

func (s *Server) handleMeridianMarketStream(
	w http.ResponseWriter,
	r *http.Request,
	resource string,
	open func(context.Context, url.Values) (*http.Response, error),
) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.market == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "streaming is not supported", nil)
		return
	}

	response, err := open(r.Context(), r.URL.Query())
	if err != nil {
		s.logger.Warn("meridian_market_stream_failed", "resource", resource, "error", err)
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "meridian market stream request failed", err.Error())
		return
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusBadRequest {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		code := httpx.CodeBadRequest
		if response.StatusCode >= http.StatusInternalServerError {
			code = httpx.CodeUnavailable
		}
		httpx.WriteError(w, r, response.StatusCode, code, "meridian market stream request failed", string(body))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher.Flush()

	reader := bufio.NewReader(response.Body)
	for {
		line, readErr := reader.ReadString('\n')
		if line != "" {
			if _, err := io.WriteString(w, line); err != nil {
				return
			}
			flusher.Flush()
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				s.logger.Warn("meridian_market_stream_read_failed", "resource", resource, "error", readErr)
			}
			return
		}
		select {
		case <-r.Context().Done():
			return
		default:
		}
	}
}

func (s *Server) enrichOrderNames(ctx context.Context, orders []trading.Order) {
	if len(orders) == 0 {
		return
	}
	names := s.instrumentNames(ctx, orderSecurityIDs(orders))
	if len(names) == 0 {
		return
	}
	for i := range orders {
		if strings.TrimSpace(orders[i].Name) != "" {
			continue
		}
		if name := names[securityID(orders[i].Symbol, string(orders[i].Exchange))]; name != "" {
			orders[i].Name = name
		}
	}
}

func (s *Server) enrichFillNames(ctx context.Context, fills []trading.Fill) {
	if len(fills) == 0 {
		return
	}
	names := s.instrumentNames(ctx, fillSecurityIDs(fills))
	if len(names) == 0 {
		return
	}
	for i := range fills {
		if strings.TrimSpace(fills[i].Name) != "" {
			continue
		}
		if name := names[securityID(fills[i].Symbol, string(fills[i].Exchange))]; name != "" {
			fills[i].Name = name
		}
	}
}

func (s *Server) enrichComponentTransferNames(ctx context.Context, transfers []trading.ComponentTransfer) {
	if len(transfers) == 0 {
		return
	}
	ids := make([]string, 0, len(transfers)*2)
	for _, transfer := range transfers {
		ids = append(ids,
			securityID(transfer.Symbol, string(transfer.Exchange)),
			securityID(transfer.ComponentSymbol, string(transfer.ComponentExchange)),
		)
	}
	names := s.instrumentNames(ctx, ids)
	if len(names) == 0 {
		return
	}
	for i := range transfers {
		if strings.TrimSpace(transfers[i].Name) == "" {
			transfers[i].Name = names[securityID(transfers[i].Symbol, string(transfers[i].Exchange))]
		}
		if strings.TrimSpace(transfers[i].ComponentName) == "" {
			transfers[i].ComponentName = names[securityID(transfers[i].ComponentSymbol, string(transfers[i].ComponentExchange))]
		}
	}
}

func (s *Server) enrichPositionNames(ctx context.Context, positions []trading.Position) {
	if len(positions) == 0 {
		return
	}
	names := s.instrumentNames(ctx, positionSecurityIDs(positions))
	if len(names) == 0 {
		return
	}
	for i := range positions {
		if strings.TrimSpace(positions[i].Name) != "" {
			continue
		}
		if name := names[securityID(positions[i].Symbol, string(positions[i].Exchange))]; name != "" {
			positions[i].Name = name
		}
	}
}

type positionFillCost struct {
	symbol   string
	exchange trading.Exchange
	quantity int64
	qty      int64
	amount   float64
}

func (cost positionFillCost) averageCost() (float64, bool) {
	if cost.qty <= 0 || cost.amount <= 0 {
		return 0, false
	}
	return cost.amount / float64(cost.qty), true
}

func (s *Server) enrichPositionsForPnL(ctx context.Context, positions []trading.Position, query trading.PositionQuery) {
	if len(positions) == 0 {
		return
	}
	tradeDate := positionPnLTradeDate(query)
	costs := map[string]positionFillCost{}
	if !query.History {
		costs = s.todayBuyCostsForPositions(ctx, positions, query.AccountID, tradeDate)
	}
	for i := range positions {
		if positionNeedsFillDerivedCost(positions[i]) {
			cost := costs[securityID(positions[i].Symbol, string(positions[i].Exchange))]
			if avgCost, ok := cost.averageCost(); ok && cost.qty >= positions[i].Quantity {
				positions[i].AvgCost = avgCost
			}
		}
	}

	quotes := map[string]positionMarketQuote{}
	if !query.History {
		quotes = s.positionMarketQuotes(ctx, positions, tradeDate)
	}
	for i := range positions {
		id := securityID(positions[i].Symbol, string(positions[i].Exchange))
		applyPositionPnL(&positions[i], quotes[id], costs[id])
	}
}

func positionPnLTradeDate(query trading.PositionQuery) string {
	if normalized, err := normalizeAPIDate(query.TradeDate); err == nil && normalized != "" {
		return normalized
	}
	return timeutil.Now().Format("2006-01-02")
}

func (s *Server) todayBuyCostsForPositions(ctx context.Context, positions []trading.Position, accountID string, tradeDate string) map[string]positionFillCost {
	if s.orders == nil || len(positions) == 0 || strings.TrimSpace(accountID) == "" {
		return nil
	}
	needed := make(map[string]positionFillCost)
	for _, position := range positions {
		targetQuantity := effectiveTodayPositionQty(position)
		if positionNeedsFillDerivedCost(position) {
			targetQuantity = position.Quantity
		}
		if targetQuantity <= 0 {
			continue
		}
		if id := securityID(position.Symbol, string(position.Exchange)); id != "" {
			target := needed[id]
			target.symbol = position.Symbol
			target.exchange = position.Exchange
			if targetQuantity > target.quantity {
				target.quantity = targetQuantity
			}
			needed[id] = target
		}
	}
	if len(needed) == 0 {
		return nil
	}

	costs := make(map[string]positionFillCost, len(needed))
	for id, target := range needed {
		cursor := ""
		for page := 0; page < 20; page++ {
			result, err := s.orders.ListFills(ctx, trading.FillQuery{
				AccountID: accountID,
				Symbol:    target.symbol,
				Exchange:  target.exchange,
				TradeDate: tradeDate,
				Limit:     500,
				Cursor:    cursor,
			})
			if err != nil {
				s.logger.Warn("position_cost_enrichment_failed", "account_id", accountID, "symbol", target.symbol, "exchange", target.exchange, "error", err)
				return costs
			}
			cost := costs[id]
			for _, fill := range result.Fills {
				if (fill.TradeSide != trading.TradeSideBuy && fill.TradeSide != trading.TradeSidePurchase) || fill.Qty <= 0 || fill.Price <= 0 {
					continue
				}
				cost.qty += fill.Qty
				cost.amount += fill.Price * float64(fill.Qty)
			}
			costs[id] = cost
			cursor = strings.TrimSpace(result.NextCursor)
			if cursor == "" || cost.qty >= target.quantity {
				break
			}
		}
	}
	return costs
}

type positionMarketQuote struct {
	open    float64
	last    float64
	hasOpen bool
	hasLast bool
}

func (s *Server) positionMarketQuotes(ctx context.Context, positions []trading.Position, tradeDate string) map[string]positionMarketQuote {
	if s.market == nil || len(positions) == 0 {
		return nil
	}
	ids := positionSecurityIDs(positions)
	if tradeDate != timeutil.Now().Format("2006-01-02") {
		return s.historicalPositionMarketQuotes(ctx, ids, tradeDate)
	}
	quotes := make(map[string]positionMarketQuote, len(ids))
	const chunkSize = 200
	for offset := 0; offset < len(ids); offset += chunkSize {
		end := offset + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[offset:end]
		values := url.Values{}
		values.Set("security_ids", strings.Join(chunk, ","))
		values.Set("trade_date", strings.ReplaceAll(tradeDate, "-", ""))
		values.Set("market_level", "level1")
		values.Set("limit", strconv.Itoa(len(chunk)))
		response, err := s.market.MarketSnapshots(ctx, values)
		if err != nil {
			s.logger.Warn("position_market_quotes_failed", "trade_date", tradeDate, "error", err)
			continue
		}
		if response.StatusCode >= http.StatusBadRequest {
			s.logger.Warn("position_market_quotes_bad_status", "trade_date", tradeDate, "status", response.StatusCode)
			continue
		}
		for _, row := range meridianRows(response.Payload) {
			id := normalizeSecurityID(stringFromAny(row["security_id"]))
			if id == "" {
				continue
			}
			var quote positionMarketQuote
			if openPrice, ok := floatFromAny(row["open"]); ok && openPrice > 0 {
				quote.open = openPrice
				quote.hasOpen = true
			}
			if lastPrice, ok := floatFromAny(row["last"]); ok && lastPrice > 0 {
				quote.last = lastPrice
				quote.hasLast = true
			} else if previousClose, ok := floatFromAny(row["pre_close"]); ok && previousClose > 0 {
				quote.last = previousClose
				quote.hasLast = true
			}
			if quote.hasOpen || quote.hasLast {
				quotes[id] = quote
			}
		}
	}

	missing := positionQuoteIDsWithoutLast(ids, quotes)
	if len(missing) == 0 {
		return quotes
	}
	previous, err := s.previousTradingDate(ctx, tradeDate)
	if err != nil {
		s.logger.Warn("position_previous_close_date_failed", "trade_date", tradeDate, "missing_count", len(missing), "error", err)
		return quotes
	}
	for id, fallback := range s.historicalPositionMarketQuotes(ctx, missing, previous) {
		if !fallback.hasLast || fallback.last <= 0 {
			continue
		}
		quote := quotes[id]
		if quote.hasLast {
			continue
		}
		quote.last = fallback.last
		quote.hasLast = true
		quotes[id] = quote
	}
	return quotes
}

func positionQuoteIDsWithoutLast(ids []string, quotes map[string]positionMarketQuote) []string {
	missing := make([]string, 0)
	for _, id := range ids {
		if quote := quotes[id]; quote.hasLast && quote.last > 0 {
			continue
		}
		missing = append(missing, id)
	}
	return missing
}

func (s *Server) historicalPositionMarketQuotes(ctx context.Context, ids []string, tradeDate string) map[string]positionMarketQuote {
	quotes := make(map[string]positionMarketQuote, len(ids))
	date := strings.ReplaceAll(tradeDate, "-", "")
	const chunkSize = 200
	for offset := 0; offset < len(ids); offset += chunkSize {
		end := offset + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[offset:end]
		values := url.Values{
			"security_ids": {strings.Join(chunk, ",")},
			"start_date":   {date},
			"end_date":     {date},
			"frequency":    {"1d"},
			"adjustment":   {"none"},
			"limit":        {strconv.Itoa(len(chunk) * 2)},
		}
		response, err := s.market.MarketBars(ctx, values)
		if err != nil {
			s.logger.Warn("position_historical_quotes_failed", "trade_date", tradeDate, "error", err)
			continue
		}
		if response.StatusCode >= http.StatusBadRequest {
			s.logger.Warn("position_historical_quotes_bad_status", "trade_date", tradeDate, "status", response.StatusCode)
			continue
		}
		for _, row := range meridianRows(response.Payload) {
			id := normalizeSecurityID(stringFromAny(row["security_id"]))
			if id == "" {
				continue
			}
			var quote positionMarketQuote
			if openPrice, ok := floatFromAny(row["open"]); ok && openPrice > 0 {
				quote.open = openPrice
				quote.hasOpen = true
			}
			if closePrice, ok := floatFromAny(row["close"]); ok && closePrice > 0 {
				quote.last = closePrice
				quote.hasLast = true
			}
			if quote.hasOpen || quote.hasLast {
				quotes[id] = quote
			}
		}
	}
	return quotes
}

func missingPositionValuations(positions []trading.Position) []string {
	missing := make([]string, 0)
	for _, position := range positions {
		if position.Quantity <= 0 || position.MarketValue > 0 {
			continue
		}
		id := securityID(position.Symbol, string(position.Exchange))
		if id == "" {
			id = strings.TrimSpace(position.Symbol)
		}
		missing = append(missing, id)
	}
	return missing
}

func applyPositionPnL(position *trading.Position, quote positionMarketQuote, todayCost positionFillCost) {
	if position == nil || position.Quantity <= 0 {
		return
	}
	price := position.LastPrice
	if quote.hasLast {
		price = quote.last
		position.LastPrice = price
	}
	if price <= 0 && position.Quantity > 0 && position.MarketValue > 0 {
		price = position.MarketValue / float64(position.Quantity)
	}
	if price > 0 {
		position.MarketValue = price * float64(position.Quantity)
	}
	if position.AvgCost > 0 && position.MarketValue > 0 {
		position.UnrealizedPnL = position.MarketValue - position.AvgCost*float64(position.Quantity)
	}

	todayQty := effectiveTodayPositionQty(*position)
	oldQty := position.Quantity - todayQty
	if oldQty < 0 {
		oldQty = 0
	}
	openPrice := 0.0
	if quote.hasOpen {
		openPrice = quote.open
	}
	if openPrice <= 0 && oldQty > 0 && price > 0 {
		openPrice = price
	}
	todayCostPrice := position.AvgCost
	if avgCost, ok := todayCost.averageCost(); ok {
		todayCostPrice = avgCost
	}
	dayCostAmount := 0.0
	if oldQty > 0 && openPrice > 0 {
		dayCostAmount += float64(oldQty) * openPrice
	}
	if todayQty > 0 && todayCostPrice > 0 {
		dayCostAmount += float64(todayQty) * todayCostPrice
	}
	if dayCostAmount <= 0 || position.MarketValue <= 0 {
		return
	}
	position.DayUnrealizedPnL = position.MarketValue - dayCostAmount
}

func effectiveTodayPositionQty(position trading.Position) int64 {
	todayQty := position.TodayQty
	if todayQty <= 0 && position.SellableQty >= 0 && position.SellableQty < position.Quantity {
		todayQty = position.Quantity - position.SellableQty
	}
	if todayQty < 0 {
		return 0
	}
	if todayQty > position.Quantity {
		return position.Quantity
	}
	return todayQty
}

func positionNeedsFillDerivedCost(position trading.Position) bool {
	return position.AvgCost == 0 && position.Quantity > 0 && position.SellableQty == 0
}

func (s *Server) instrumentNames(ctx context.Context, ids []string) map[string]string {
	if s.market == nil || len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	names := make(map[string]string, len(ids))
	const chunkSize = 100
	for offset := 0; offset < len(ids); offset += chunkSize {
		end := offset + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		limit := end - offset
		if limit < 100 {
			limit = 100
		}
		response, err := s.market.MetadataInstruments(ctx, url.Values{
			"security_ids": {strings.Join(ids[offset:end], ",")},
			"limit":        {strconv.Itoa(limit)},
		})
		if err != nil {
			s.logger.Warn("instrument_name_enrichment_failed", "error", err)
			return names
		}
		if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusBadRequest {
			s.logger.Warn("instrument_name_enrichment_failed", "status", response.StatusCode, "url", response.URL)
			continue
		}
		for _, row := range meridianRows(response.Payload) {
			id := normalizeSecurityID(stringFromMap(row, "security_id"))
			name := strings.TrimSpace(stringFromMap(row, "name"))
			if id != "" && name != "" {
				names[id] = name
			}
		}
	}
	return names
}

func orderSecurityIDs(orders []trading.Order) []string {
	ids := make([]string, 0, len(orders))
	seen := make(map[string]struct{}, len(orders))
	for _, order := range orders {
		id := securityID(order.Symbol, string(order.Exchange))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

func positionSecurityIDs(positions []trading.Position) []string {
	ids := make([]string, 0, len(positions))
	seen := make(map[string]struct{}, len(positions))
	for _, position := range positions {
		id := securityID(position.Symbol, string(position.Exchange))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

func fillSecurityIDs(fills []trading.Fill) []string {
	ids := make([]string, 0, len(fills))
	seen := make(map[string]struct{}, len(fills))
	for _, fill := range fills {
		id := securityID(fill.Symbol, string(fill.Exchange))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

func securityID(symbol string, exchange string) string {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	exchange = normalizeExchange(exchange, symbol)
	if symbol == "" || exchange == "" {
		return ""
	}
	if strings.Contains(symbol, ".") {
		return normalizeSecurityID(symbol)
	}
	return symbol + "." + exchange
}

func normalizeSecurityID(value string) string {
	raw := strings.ToUpper(strings.TrimSpace(value))
	if raw == "" {
		return ""
	}
	parts := strings.SplitN(raw, ".", 2)
	if len(parts) == 1 {
		exchange := normalizeExchange("", parts[0])
		if exchange == "" {
			return ""
		}
		return parts[0] + "." + exchange
	}
	exchange := normalizeExchange(parts[1], parts[0])
	if exchange == "" {
		return ""
	}
	return parts[0] + "." + exchange
}

func normalizeExchange(value string, symbol string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "SH", "XSHG", "SHSE", "SSE":
		return "SH"
	case "SZ", "XSHE", "SZSE":
		return "SZ"
	case "BJ", "XBSE", "BSE":
		return "BJ"
	}
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	switch {
	case strings.HasPrefix(symbol, "6"), strings.HasPrefix(symbol, "5"), strings.HasPrefix(symbol, "9"):
		return "SH"
	case strings.HasPrefix(symbol, "0"), strings.HasPrefix(symbol, "1"), strings.HasPrefix(symbol, "2"), strings.HasPrefix(symbol, "3"):
		return "SZ"
	case strings.HasPrefix(symbol, "4"), strings.HasPrefix(symbol, "8"):
		return "BJ"
	default:
		return ""
	}
}

func meridianRows(payload map[string]any) []map[string]any {
	rows, ok := payload["data"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		values, ok := row.(map[string]any)
		if ok {
			out = append(out, values)
		}
	}
	return out
}

func (s *Server) writeMeridianResponse(w http.ResponseWriter, r *http.Request, response market.MeridianResponse, message string) {
	if response.StatusCode >= http.StatusBadRequest {
		code := httpx.CodeBadRequest
		if response.StatusCode >= http.StatusInternalServerError {
			code = httpx.CodeUnavailable
		}
		httpx.WriteError(w, r, response.StatusCode, code, message, response.Payload)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, response.Payload)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}

	httpx.WriteOK(w, r, http.StatusOK, s.statusPayload(r.Context(), "ok", false))
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}

	httpx.WriteOK(w, r, http.StatusOK, s.statusPayload(r.Context(), "ok", true))
}

func (s *Server) handleSchema(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}

	httpx.WriteOK(w, r, http.StatusOK, trading.Catalog())
}

// CTP accounts still come from the separate futures terminal manifest.
func (s *Server) securitiesAccountView(account config.AccountRouteConfig, alias string) AccountView {
	return AccountView{
		AccountID:          account.AccountID,
		Alias:              alias,
		BrokerID:           account.BrokerID,
		GatewayID:          account.GatewayID,
		Enabled:            account.Enabled,
		TradingEnabled:     account.TradingEnabled,
		Simulated:          account.Simulated,
		Environment:        string(s.cfg.Service.Environment),
		AssetClass:         config.AssetSecurities,
		PerformanceEnabled: account.ProfilePerformanceEnabled,
	}
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}

	writeSecuritiesAccounts(w, r, []*Server{s}, s.cfg.Service.Environment)
}

func (s *Server) handleAccountRoutes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}

	aliasOverrides, source := s.accountAliasOverrides(r.Context())
	routes := make([]AccountRouteView, 0, len(s.cfg.Accounts))
	for _, account := range s.cfg.Accounts {
		streams := redisstream.NewStreams(account.StreamPrefix)
		routes = append(routes, AccountRouteView{
			AccountView:  s.securitiesAccountView(account, effectiveAccountAlias(account, aliasOverrides)),
			StreamPrefix: streams.Prefix,
			QueryEnabled: account.Enabled,
			ReadOnly:     account.Enabled && !account.TradingEnabled,
			Streams: AccountRouteStreamsView{
				CmdTrade: streams.CmdTrade,
				CmdQuery: streams.CmdQuery,
				Reply:    streams.Reply,
				Event:    streams.Event,
				HB:       streams.HB,
				DLQ:      streams.DLQ,
			},
		})
	}

	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"source":      source,
		"environment": string(s.cfg.Service.Environment),
		"redis_env":   s.cfg.Redis.Env,
		"protocol":    redisstream.Protocol,
		"summary":     summarizeAccounts(s.cfg.Accounts),
		"routes":      routes,
	})
}

func (s *Server) accountAliasOverrides(ctx context.Context) (map[string]string, string) {
	accountIDs := make([]string, 0, len(s.cfg.Accounts))
	for _, account := range s.cfg.Accounts {
		accountIDs = append(accountIDs, account.AccountID)
	}
	aliasOverrides := map[string]string{}
	source := "config"
	if s.aliases != nil {
		aliases, err := s.aliases.AccountAliases(ctx, accountIDs)
		if err != nil {
			s.logger.Warn("account_alias_lookup_failed", "error", err)
		} else {
			aliasOverrides = aliases
			if len(aliases) > 0 {
				source = "config+database"
			}
		}
	}
	return aliasOverrides, source
}

func effectiveAccountAlias(account config.AccountRouteConfig, aliasOverrides map[string]string) string {
	if override := strings.TrimSpace(aliasOverrides[account.AccountID]); override != "" {
		return override
	}
	return strings.TrimSpace(account.Alias)
}

func (s *Server) handleAccountPath(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/accounts/")
	path = strings.Trim(path, "/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || len(parts) > 4 {
		httpx.WriteNotFound(w, r)
		return
	}
	accountID, err := url.PathUnescape(parts[0])
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid account_id path", err.Error())
		return
	}
	switch parts[1] {
	case "readiness":
		if len(parts) != 2 {
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		s.handleAccountReadiness(w, r, accountID)
	case "alias":
		if len(parts) != 2 {
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method != http.MethodPatch {
			httpx.WriteMethodNotAllowed(w, r, http.MethodPatch)
			return
		}
		s.handleAccountAlias(w, r, accountID)
	case "asset":
		if len(parts) == 3 {
			if parts[2] != "refresh" {
				httpx.WriteNotFound(w, r)
				return
			}
			if r.Method != http.MethodPost {
				httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
				return
			}
			s.handleRefreshAsset(w, r, accountID)
			return
		}
		if r.Method != http.MethodGet {
			httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		s.handleAccountAsset(w, r, accountID)
	case "positions":
		if len(parts) == 3 {
			if parts[2] == "baseline" {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handlePositionBaseline(w, r, accountID)
				return
			}
			if parts[2] == "history" {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handleAccountPositions(w, r, accountID, true)
				return
			}
			if parts[2] != "refresh" {
				httpx.WriteNotFound(w, r)
				return
			}
			if r.Method != http.MethodPost {
				httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
				return
			}
			s.handleRefreshPositions(w, r, accountID)
			return
		}
		if r.Method != http.MethodGet {
			httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		s.handleAccountPositions(w, r, accountID, false)
	case "orders":
		if len(parts) != 3 || parts[2] != "refresh" {
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		s.handleRefreshOrders(w, r, accountID)
	case "fills":
		if len(parts) != 3 || parts[2] != "refresh" {
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		s.handleRefreshFills(w, r, accountID)
	case "fees":
		if len(parts) == 3 {
			if parts[2] != "refresh" {
				httpx.WriteNotFound(w, r)
				return
			}
			if r.Method != http.MethodPost {
				httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
				return
			}
			s.handleRefreshFees(w, r, accountID)
			return
		}
		if r.Method != http.MethodGet {
			httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		s.handleAccountFees(w, r, accountID)
	case "cash-ledger":
		if len(parts) == 2 {
			switch r.Method {
			case http.MethodGet:
				s.handleListCashLedgerEntries(w, r, accountID)
			case http.MethodPost:
				s.handleCreateCashLedgerEntry(w, r, accountID)
			default:
				httpx.WriteMethodNotAllowed(w, r, "GET, POST")
			}
			return
		}
		if len(parts) != 4 || (parts[3] != "confirm" && parts[3] != "void") {
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		entryID, err := url.PathUnescape(parts[2])
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid entry_id path", err.Error())
			return
		}
		if parts[3] == "confirm" {
			s.handleConfirmCashLedgerEntry(w, r, accountID, entryID)
			return
		}
		s.handleVoidCashLedgerEntry(w, r, accountID, entryID)
	case "performance":
		if len(parts) != 3 && len(parts) != 4 {
			httpx.WriteNotFound(w, r)
			return
		}
		switch parts[2] {
		case "cycle-reviews":
			if len(parts) != 3 {
				httpx.WriteNotFound(w, r)
				return
			}
			if r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handleCycleReviews(w, r, accountID)
		case "research-cost-versions", "research-cost-comparison":
			if len(parts) != 3 {
				httpx.WriteNotFound(w, r)
				return
			}
			if r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handleResearchCosts(w, r, accountID, parts[2] == "research-cost-versions")
		case "contributions":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handlePerformanceContributions(w, r, accountID)
		case "trade-quality":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handlePerformanceTradeQuality(w, r, accountID)
		case "daily":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handleDailyPerformance(w, r, accountID, s.history())
		case "series":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handlePerformanceSeries(w, r, accountID, s.history())
		case "lifecycle":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handleAccountLifecycle(w, r, accountID)
		case "default-range":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handlePerformanceDefaultRange(w, r, accountID)
		case "series.csv":
			if len(parts) != 3 || r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			s.handlePerformanceSeriesCSV(w, r, accountID)
		case "baselines":
			if len(parts) != 3 {
				httpx.WriteNotFound(w, r)
				return
			}
			switch r.Method {
			case http.MethodGet:
				s.handleListNavBaselines(w, r, accountID)
			case http.MethodPost:
				s.handleCreateNavBaseline(w, r, accountID)
			default:
				httpx.WriteMethodNotAllowed(w, r, "GET, POST")
			}
		case "inception":
			if len(parts) != 3 {
				httpx.WriteNotFound(w, r)
				return
			}
			switch r.Method {
			case http.MethodGet:
				s.handlePerformanceInception(w, r, accountID, false)
			case http.MethodPost:
				s.handlePerformanceInception(w, r, accountID, true)
			default:
				httpx.WriteMethodNotAllowed(w, r, "GET, POST")
			}
		case "cost-ledger":
			if len(parts) == 4 && parts[3] == "preview" && r.Method == http.MethodGet {
				s.handleCalculateCostLedger(w, r, accountID, false)
				return
			}
			if len(parts) == 4 && parts[3] == "rebuild" && r.Method == http.MethodPost {
				s.handleCalculateCostLedger(w, r, accountID, true)
				return
			}
			httpx.WriteNotFound(w, r)
		case "reverse-repo":
			if len(parts) == 3 {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handleCalculateReverseRepo(w, r, accountID, false)
				return
			}
			if len(parts) == 4 && parts[3] == "rebuild" {
				if r.Method != http.MethodPost {
					httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
					return
				}
				s.handleCalculateReverseRepo(w, r, accountID, true)
				return
			}
			if len(parts) == 4 && parts[3] == "accruals" {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handleListReverseRepoAccruals(w, r, accountID)
				return
			}
			httpx.WriteNotFound(w, r)
		case "economic-nav":
			if len(parts) == 3 {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handleListPerformanceNAVs(w, r, accountID, s.history())
				return
			}
			if len(parts) == 4 && parts[3] == "preview" {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handleCalculateEconomicNAV(w, r, accountID, false)
				return
			}
			if len(parts) == 4 && parts[3] == "rebuild" {
				if r.Method != http.MethodPost {
					httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
					return
				}
				s.handleCalculateEconomicNAV(w, r, accountID, true)
				return
			}
			if len(parts) == 4 && parts[3] == "reconcile" {
				switch r.Method {
				case http.MethodGet:
					s.handleReconcileEconomicNAV(w, r, accountID, false)
				case http.MethodPost:
					s.handleReconcileEconomicNAV(w, r, accountID, true)
				default:
					httpx.WriteMethodNotAllowed(w, r, "GET, POST")
				}
				return
			}
			httpx.WriteNotFound(w, r)
		case "nav-reconciliations":
			if len(parts) == 3 {
				if r.Method != http.MethodGet {
					httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
					return
				}
				s.handleListNAVReconciliations(w, r, accountID, s.history())
				return
			}
			if len(parts) == 4 && (parts[3] == "confirm" || parts[3] == "block") {
				if r.Method != http.MethodPost {
					httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
					return
				}
				s.handleReviewNAVReconciliation(w, r, accountID, parts[3])
				return
			}
			httpx.WriteNotFound(w, r)
		default:
			httpx.WriteNotFound(w, r)
		}
	default:
		httpx.WriteNotFound(w, r)
	}
}

func (s *Server) handleAccountReadiness(w http.ResponseWriter, r *http.Request, accountID string) {
	account, ok := s.cfg.AccountRoute(accountID)
	if !ok {
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "account route not found", nil)
		return
	}
	if s.cfg.AccountProfile() != "" || s.readOnlyProfile {
		gateway, ok := s.profileGateway(w, r, account)
		if ok {
			s.writeAccountReadiness(w, r, account, gateway.OrderEntryObservedAt, []redisstream.GatewayRuntimeStatus{gateway})
		}
		return
	}
	if s.ops == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "runtime observability is unavailable", nil)
		return
	}
	force, _ := strconv.ParseBool(strings.TrimSpace(r.URL.Query().Get("force")))
	snapshot, err := s.ops.Snapshot(r.Context(), force)
	if err != nil {
		s.logger.Warn("account_readiness_snapshot_failed", "account_id", accountID, "error", err)
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account readiness query failed", nil)
		return
	}
	s.writeAccountReadiness(w, r, account, snapshot.GeneratedAt, snapshot.Gateways)
}

func (s *Server) writeAccountReadiness(w http.ResponseWriter, r *http.Request, account config.AccountRouteConfig, at time.Time, gateways []redisstream.GatewayRuntimeStatus) {
	view := AccountReadinessView{
		AccountID:             account.AccountID,
		BrokerID:              account.BrokerID,
		GatewayID:             account.GatewayID,
		Environment:           string(s.cfg.Service.Environment),
		OrderEntryReady:       false,
		BrokerSessionState:    "blocked",
		OrderEntryBlockReason: "ACCOUNT_DISABLED",
		ObservedAt:            at,
	}
	for _, gateway := range gateways {
		if gateway.AccountID != account.AccountID {
			continue
		}
		view.CounterMode = gateway.CounterMode
		view.CounterSessionID = gateway.CounterSessionID
		view.TradeDate = gateway.TradeDate
		view.AcceptingCancelCommands = gateway.AcceptingCancelCommands
		view.OrderEntryReady = gateway.OrderEntryReady
		view.BrokerSessionState = gateway.BrokerSessionState
		view.OrderEntryBlockReason = gateway.OrderEntryBlockReason
		view.ObservedAt = gateway.OrderEntryObservedAt
		view.NextTransitionAt = gateway.OrderEntryNextChangeAt
		view.OrderEntryTimezone = gateway.OrderEntryTimezone
		view.ReadinessSource = gateway.OrderEntrySource
		view.GatewayState = gateway.State
		view.GatewayStateText = gateway.StateText
		view.RedisReady = gateway.RedisReady
		view.BrokerReady = gateway.BrokerReady
		view.OrderSnapshotReady = gateway.OrderSnapshotReady
		view.AcceptingTradeCommands = gateway.AcceptingTradeCommands
		view.CredentialStatus = gateway.CredentialStatus
		view.CredentialVersion = gateway.CredentialVersion
		view.CredentialKeyID = gateway.CredentialKeyID
		view.CredentialSource = gateway.CredentialSource
		view.ManagedAccountID = gateway.ManagedAccountID
		view.LastHeartbeatAt = gateway.LastHeartbeatAt
		break
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"readiness": view})
}

func (s *Server) handleAccountAlias(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.aliases == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account alias store is unavailable", nil)
		return
	}
	account, ok := s.cfg.AccountRoute(accountID)
	if !ok {
		httpx.WriteNotFound(w, r)
		return
	}

	defer r.Body.Close()
	var req AccountAliasRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid request body", err.Error())
		return
	}
	alias := strings.TrimSpace(req.Alias)
	if len([]rune(alias)) > 24 {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "alias must be 24 characters or fewer", nil)
		return
	}

	if err := s.aliases.UpsertAccountAlias(r.Context(), account.AccountID, account.BrokerID, alias); err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "update account alias failed", err.Error())
		return
	}
	effectiveAlias := alias
	if effectiveAlias == "" {
		effectiveAlias = strings.TrimSpace(account.Alias)
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"account": s.securitiesAccountView(account, effectiveAlias),
	})
}

func (s *Server) handleOrders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.handleSubmitOrder(w, r)
	case http.MethodGet:
		s.handleListOrders(w, r)
	default:
		httpx.WriteMethodNotAllowed(w, r, "GET, POST")
	}
}

func (s *Server) handleOrderPath(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/orders/")
	path = strings.Trim(path, "/")
	if path == "batch" {
		if s.readOnlyProfile {
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		s.handleBatchSubmitOrders(w, r)
		return
	}

	parts := strings.Split(path, "/")
	if len(parts) == 2 && parts[1] == "cancel" {
		if r.Method != http.MethodPost {
			httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		s.handleCancelOrder(w, r, parts[0])
		return
	}

	httpx.WriteNotFound(w, r)
}

func (s *Server) singleOrderService() SingleOrderService {
	if s.singleTrades != nil {
		return s.singleTrades.Orders
	}
	return s.orders
}

func (s *Server) handleSubmitOrder(w http.ResponseWriter, r *http.Request) {
	orders := s.singleOrderService()
	if orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}

	defer r.Body.Close()
	var input struct {
		trading.SubmitOrderRequest
		Condition json.RawMessage `json:"condition"`
		RawPrice  json.RawMessage `json:"price"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid request body", err.Error())
		return
	}
	req := input.SubmitOrderRequest
	// Never let rounding onto a valid tick change the caller's limit price.
	if len(input.RawPrice) > 48 || json.Unmarshal(input.RawPrice, &req.Price) != nil || req.Price <= 0 {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid order price", nil)
		return
	}
	raw, valid := new(big.Rat).SetString(string(input.RawPrice))
	wire, _ := new(big.Rat).SetString(strconv.FormatFloat(req.Price, 'g', -1, 64))
	if !valid || raw.Cmp(wire) != 0 {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "order price cannot be represented exactly", nil)
		return
	}
	if input.Condition != nil || len(r.Header.Values(conditionalEnvironmentHeader)) != 0 {
		s.submitConditional(w, r, req, input.Condition)
		return
	}
	result, err := orders.SubmitOrder(r.Context(), req, orderflow.SubmitOptions{
		RequestID: httpx.RequestID(r),
	})
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}

	status := http.StatusAccepted
	if result.Replayed {
		status = http.StatusOK
	}
	httpx.WriteOK(w, r, status, result)
}

func (s *Server) handleBatchSubmitOrders(w http.ResponseWriter, r *http.Request) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}

	defer r.Body.Close()
	var req trading.BatchSubmitOrderRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid request body", err.Error())
		return
	}

	result, err := s.orders.BatchSubmitOrders(r.Context(), req, orderflow.BatchSubmitOptions{
		RequestID: httpx.RequestID(r),
	})
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}

	status := http.StatusAccepted
	if result.Replayed {
		status = http.StatusOK
	}
	httpx.WriteOK(w, r, status, result)
}

func (s *Server) handleCancelOrder(w http.ResponseWriter, r *http.Request, gatewayOrderID string) {
	orders := s.singleOrderService()
	if orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}

	decodedGatewayOrderID, err := url.PathUnescape(gatewayOrderID)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid gateway_order_id path", err.Error())
		return
	}

	defer r.Body.Close()
	var req trading.CancelOrderRequest
	if r.Body != nil && r.ContentLength != 0 {
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid request body", err.Error())
			return
		}
	}
	if req.GatewayOrderID == "" {
		req.GatewayOrderID = decodedGatewayOrderID
	} else if req.GatewayOrderID != decodedGatewayOrderID {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "gateway_order_id path and body mismatch", nil)
		return
	}

	if len(r.Header.Values(conditionalEnvironmentHeader)) != 0 {
		if _, ok := s.conditionalStream(req.AccountID, r.Header); !ok || !s.accountSubmitEnabled(req.AccountID) {
			httpx.WriteError(w, r, http.StatusConflict, "ACCOUNT_SCOPE_MISMATCH", "cancel account route mismatch", nil)
			return
		}
		if !conditionalID.MatchString(req.CancelID) || !conditionalID.MatchString(req.IdempotencyKey) {
			httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "explicit cancel ID and idempotency key required", nil)
			return
		}
	}
	result, err := orders.CancelOrder(r.Context(), req, orderflow.CancelOptions{
		RequestID: httpx.RequestID(r),
	})
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}

	status := http.StatusAccepted
	if result.Replayed {
		status = http.StatusOK
	}
	httpx.WriteOK(w, r, status, result)
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	query, err := parseOrderQuery(r.URL.Query(), true)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid order query", err.Error())
		return
	}
	s.writeOrderList(w, r, query)
}

func (s *Server) handleHistoryOrders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	query, err := parseOrderQuery(r.URL.Query(), false)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid history order query", err.Error())
		return
	}
	query.History = true
	s.writeOrderList(w, r, query)
}

func (s *Server) writeOrderList(w http.ResponseWriter, r *http.Request, query trading.OrderQuery) {
	enrich, err := parseEnrichQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid order query", err.Error())
		return
	}
	result, err := s.orders.ListOrders(r.Context(), query)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if enrich {
		s.enrichOrderNames(r.Context(), result.Orders)
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleAccountAsset(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	enrich, err := parseEnrichQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid asset query", err.Error())
		return
	}
	if tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date")); tradeDate != "" {
		normalizedDate, err := normalizeAPIDate(tradeDate)
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid trade_date", nil)
			return
		}
		if _, ok := s.cfg.AccountRoute(accountID); !ok {
			s.writeOrderError(w, r, orderflow.ErrRouteNotFound)
			return
		}
		if s.settles == nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "settlement store is unavailable", nil)
			return
		}
		asset, err := s.settles.GetAssetSnapshot(r.Context(), accountID, normalizedDate, "close")
		if err != nil {
			if errors.Is(err, ledger.ErrAssetNotFound) {
				httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "close asset snapshot is unavailable", nil)
			} else {
				s.writeOrderError(w, r, err)
			}
			return
		}
		if enrich {
			// Recovered snapshots may be imported later; the requested ledger date is authoritative.
			asset = s.enrichCloseAssetWithPublishedDayPnL(r.Context(), asset, normalizedDate)
		}
		httpx.WriteOK(w, r, http.StatusOK, map[string]any{"asset": asset, "trade_date": normalizedDate, "snapshot_type": "close"})
		return
	}
	result, err := s.orders.GetAsset(r.Context(), accountID)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if enrich {
		result.Asset = s.enrichAssetWithPositionTotals(r.Context(), result.Asset)
		result.Asset = s.enrichAssetWithReverseRepo(r.Context(), result.Asset)
		result.Asset = s.enrichAssetWithPublishedDayPnL(r.Context(), result.Asset)
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) enrichAssetWithPositionTotals(ctx context.Context, asset trading.Asset) trading.Asset {
	if s.orders == nil || strings.TrimSpace(asset.AccountID) == "" || asset.MarketValue != 0 {
		return asset
	}
	positions, err := s.collectCurrentPositions(ctx, asset.AccountID)
	if err != nil {
		s.logger.Warn("asset_position_totals_unavailable", "account_id", asset.AccountID, "error", err)
		return asset
	}
	totals := summarizePositionAssetTotals(positions)
	if totals.marketValue <= 0 {
		enrichmentCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		s.enrichPositionsForPnL(enrichmentCtx, positions, trading.PositionQuery{AccountID: asset.AccountID})
		cancel()
		totals = summarizePositionAssetTotals(positions)
	}
	if totals.marketValue <= 0 {
		return asset
	}
	return applyPositionTotalsToAsset(asset, totals)
}

func applyPositionTotalsToAsset(asset trading.Asset, totals assetPositionTotals) trading.Asset {
	asset.MarketValue = totals.marketValue
	asset.StockValue = totals.stockValue
	asset.FundValue = totals.fundValue
	asset.PositionProfit = totals.positionProfit
	asset.DayProfit = totals.dayPositionProfit + asset.CloseProfit - asset.Commission
	cashTotal := asset.CashTotal
	if cashTotal == 0 {
		cashTotal = asset.CashAvailable
	}
	asset.NetAsset = cashTotal + totals.marketValue + asset.ReverseRepoReceivable
	return asset
}

func (s *Server) enrichAssetWithReverseRepo(ctx context.Context, asset trading.Asset) trading.Asset {
	if s.orders == nil || strings.TrimSpace(asset.AccountID) == "" {
		return asset
	}
	tradeDate := timeutil.Now().Format("2006-01-02")
	if !asset.UpdatedAt.IsZero() {
		// Cash and repo principal must refer to the same snapshot, including on closed days.
		tradeDate = timeutil.InBusinessLocation(asset.UpdatedAt).Format("2006-01-02")
	}
	fills, err := s.listReverseRepoFills(ctx, asset.AccountID, tradeDate)
	if err != nil {
		s.logger.Warn("asset_reverse_repo_unavailable", "account_id", asset.AccountID, "trade_date", tradeDate, "error", err)
		return asset
	}
	return applyReverseRepoReceivableToAsset(asset, relayperformance.ReverseRepoPrincipalFromFillsAsOf(fills, asset.UpdatedAt))
}

func applyReverseRepoReceivableToAsset(asset trading.Asset, principal float64) trading.Asset {
	asset.ReverseRepoReceivable = principal
	cashTotal := asset.CashTotal
	if cashTotal == 0 {
		cashTotal = asset.CashAvailable
	}
	asset.NetAsset = cashTotal + asset.MarketValue + principal
	return asset
}

func (s *Server) listReverseRepoFills(ctx context.Context, accountID string, tradeDate string) ([]trading.Fill, error) {
	fills := make([]trading.Fill, 0)
	for _, product := range relayperformance.OneDayReverseRepos() {
		query := trading.FillQuery{
			AccountID: accountID,
			TradeDate: tradeDate,
			Symbol:    product.Symbol,
			Exchange:  product.Exchange,
			History:   true,
			Limit:     settlementPageLimit,
		}
		for {
			result, err := s.orders.ListFills(ctx, query)
			if err != nil {
				return nil, err
			}
			for _, fill := range result.Fills {
				if strings.TrimSpace(fill.Symbol) == query.Symbol && fill.Exchange == query.Exchange {
					fills = append(fills, fill)
				}
			}
			if len(fills) > settlementMaxRows || (result.NextCursor != "" && result.NextCursor == query.Cursor) {
				return nil, fmt.Errorf("reverse repo fill pagination incomplete for %s", product.Symbol)
			}
			if result.NextCursor == "" {
				break
			}
			query.Cursor = result.NextCursor
		}
	}
	return fills, nil
}

func (s *Server) collectCurrentPositions(ctx context.Context, accountID string) ([]trading.Position, error) {
	const pageLimit = 2000
	positions := make([]trading.Position, 0)
	cursor := ""
	for page := 0; page < 20; page++ {
		result, err := s.orders.ListPositions(ctx, trading.PositionQuery{
			AccountID: accountID,
			Limit:     pageLimit,
			Cursor:    cursor,
		})
		if err != nil {
			return nil, err
		}
		positions = append(positions, result.Positions...)
		if result.NextCursor == "" {
			return positions, nil
		}
		cursor = result.NextCursor
	}
	return positions, nil
}

type assetPositionTotals struct {
	marketValue       float64
	stockValue        float64
	fundValue         float64
	positionProfit    float64
	dayPositionProfit float64
}

func summarizePositionAssetTotals(positions []trading.Position) assetPositionTotals {
	var totals assetPositionTotals
	for _, position := range positions {
		marketValue := position.MarketValue
		if marketValue == 0 && position.Quantity != 0 && position.LastPrice != 0 {
			marketValue = float64(position.Quantity) * position.LastPrice
		}
		totals.marketValue += marketValue
		totals.positionProfit += position.UnrealizedPnL
		totals.dayPositionProfit += position.DayUnrealizedPnL
		if isFundLikePosition(position) {
			totals.fundValue += marketValue
		} else {
			totals.stockValue += marketValue
		}
	}
	return totals
}

func (s *Server) previousTradingDate(ctx context.Context, tradeDate string) (string, error) {
	if s.market == nil {
		return "", errMarketClientUnavailable
	}
	parsed, err := time.ParseInLocation("2006-01-02", tradeDate, timeutil.Location())
	if err != nil {
		return "", fmt.Errorf("parse settlement trade date: %w", err)
	}
	status, err := s.market.TradingDayStatus(ctx, parsed.AddDate(0, 0, -1).Format("20060102"))
	if err != nil {
		return "", fmt.Errorf("resolve previous trading date: %w", err)
	}
	previous, err := normalizeAPIDate(status.PreviousOrCurrentTradingDate)
	if err != nil {
		return "", fmt.Errorf("normalize previous trading date: %w", err)
	}
	if previous >= tradeDate {
		return "", fmt.Errorf("previous trading date %s is not before %s", previous, tradeDate)
	}
	return previous, nil
}

func applySettlementPositionQuotes(positions []trading.Position, fills []trading.Fill, quotes map[string]positionMarketQuote) {
	costs := settlementBuyCosts(fills)
	for i := range positions {
		position := &positions[i]
		id := securityID(position.Symbol, string(position.Exchange))
		cost := costs[id]
		if positionNeedsFillDerivedCost(*position) {
			if avg, ok := cost.averageCost(); ok && cost.qty >= position.Quantity {
				position.AvgCost = avg
			}
		}
		applyPositionPnL(position, quotes[id], cost)
	}
}

func clearPositionValuations(positions []trading.Position) {
	for i := range positions {
		positions[i].LastPrice = 0
		positions[i].MarketValue = 0
		positions[i].UnrealizedPnL = 0
		positions[i].DayUnrealizedPnL = 0
	}
}

func applyPositionCloseValuations(positions []trading.Position, quotes map[string]positionMarketQuote) {
	for i := range positions {
		quote := quotes[securityID(positions[i].Symbol, string(positions[i].Exchange))]
		if !quote.hasLast || quote.last <= 0 || positions[i].Quantity <= 0 {
			continue
		}
		positions[i].LastPrice = quote.last
		positions[i].MarketValue = quote.last * float64(positions[i].Quantity)
		if positions[i].AvgCost > 0 {
			positions[i].UnrealizedPnL = positions[i].MarketValue - positions[i].AvgCost*float64(positions[i].Quantity)
		}
	}
}

func isFundLikePosition(position trading.Position) bool {
	symbol := strings.TrimSpace(position.Symbol)
	if symbol == "" {
		return false
	}
	exchange := position.Exchange
	return (exchange == trading.ExchangeSH && strings.HasPrefix(symbol, "5")) ||
		(exchange == trading.ExchangeSZ && strings.HasPrefix(symbol, "1"))
}

func (s *Server) handleAccountPositions(w http.ResponseWriter, r *http.Request, accountID string, forceHistory bool) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	query, err := parsePositionQuery(accountID, r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid position query", err.Error())
		return
	}
	if forceHistory {
		query.History = true
	}
	enrich, err := parseEnrichQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid position query", err.Error())
		return
	}
	result, err := s.orders.ListPositions(r.Context(), query)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if enrich {
		enrichmentCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		s.enrichPositionNames(enrichmentCtx, result.Positions)
		s.enrichPositionsForPnL(enrichmentCtx, result.Positions, query)
		cancel()
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleDailyPerformance(w http.ResponseWriter, r *http.Request, accountID string, h performanceHistory) {
	if h.settles == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "settlement store is unavailable", nil)
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	if tradeDate == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	normalizedTradeDate, err := normalizeAPIDate(tradeDate)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid trade_date", err.Error())
		return
	}
	performance, err := h.settles.GetDailyPerformance(r.Context(), accountID, normalizedTradeDate)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if h.nav != nil {
		navs, navErr := h.nav.ListPerformanceNAVs(r.Context(), accountID, "", normalizedTradeDate)
		if navErr != nil {
			s.writePerformanceError(w, r, navErr)
			return
		}
		performance = overlayPerformanceNAVSeries([]ledger.DailyPerformance{performance}, navs)[0]
	}
	h.write(w, r, map[string]any{
		"performance": performance,
	})
}

func (s *Server) handlePerformanceContributions(w http.ResponseWriter, r *http.Request, accountID string) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	if tradeDate != "" {
		normalized, err := normalizeAPIDate(tradeDate)
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid trade_date", err.Error())
			return
		}
		tradeDate = normalized
	}
	result, err := s.perf.CalculateContributions(r.Context(), accountID, tradeDate)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"contribution": result})
}

func (s *Server) handlePerformanceTradeQuality(w http.ResponseWriter, r *http.Request, accountID string) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	dateFrom := strings.TrimSpace(r.URL.Query().Get("date_from"))
	dateTo := strings.TrimSpace(r.URL.Query().Get("date_to"))
	if tradeDate != "" && (dateFrom != "" || dateTo != "") {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "trade_date cannot be combined with date_from or date_to", nil)
		return
	}
	if tradeDate != "" {
		normalized, err := normalizeAPIDate(tradeDate)
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid trade_date", err.Error())
			return
		}
		dateFrom = normalized
		dateTo = normalized
	} else {
		var err error
		if dateFrom != "" {
			dateFrom, err = normalizeAPIDate(dateFrom)
			if err != nil {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid date_from", err.Error())
				return
			}
		}
		if dateTo != "" {
			dateTo, err = normalizeAPIDate(dateTo)
			if err != nil {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid date_to", err.Error())
				return
			}
		}
	}
	result, err := s.perf.CalculateTradeQuality(r.Context(), accountID, dateFrom, dateTo)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"trade_quality": result})
}

func (s *Server) handlePerformanceSeries(w http.ResponseWriter, r *http.Request, accountID string, h performanceHistory) {
	series, summary, err := s.performanceSeriesFromRequest(r, accountID, h)
	if err != nil {
		s.writePerformanceSeriesError(w, r, err)
		return
	}
	if h.scope != nil && series == nil {
		series = []ledger.DailyPerformance{}
	}
	h.write(w, r, map[string]any{
		"summary": summary,
		"series":  series,
	})
}

func (s *Server) handlePerformanceDefaultRange(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.perf == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance service is unavailable", nil)
		return
	}
	if s.jobs == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "job run store is unavailable", nil)
		return
	}
	referenceDate := strings.TrimSpace(r.URL.Query().Get("reference_date"))
	if referenceDate == "" {
		referenceDate = timeutil.Now().Format("2006-01-02")
	}
	normalizedReference, err := normalizeAPIDate(referenceDate)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid reference_date", err.Error())
		return
	}
	result, err := s.performanceDefaultRange(r.Context(), accountID, normalizedReference)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"default_range": result})
}

func (s *Server) performanceDefaultRange(ctx context.Context, accountID string, referenceDate string) (PerformanceDefaultRange, error) {
	dateFrom, err := previousCalendarMonthDate(referenceDate)
	if err != nil {
		return PerformanceDefaultRange{}, err
	}
	result := PerformanceDefaultRange{
		AccountID:     accountID,
		ReferenceDate: referenceDate,
		DateFrom:      dateFrom,
		DateTo:        referenceDate,
	}

	navs, err := s.perf.ListPerformanceNAVs(ctx, accountID, "", referenceDate)
	if err != nil {
		return PerformanceDefaultRange{}, err
	}
	runs, err := s.jobs.ListJobRuns(ctx, ledger.JobRunQuery{
		JobNames: []string{"performance_canonical"},
		Limit:    500,
	})
	if err != nil && !errors.Is(err, ledger.ErrJobRunNotFound) {
		return PerformanceDefaultRange{}, err
	}
	canonicalRuns := make(map[string][]ledger.JobRun)
	for _, run := range runs {
		if run.TargetTradeDate <= referenceDate {
			canonicalRuns[run.TargetTradeDate] = append(canonicalRuns[run.TargetTradeDate], run)
		}
	}
	sort.SliceStable(navs, func(i, j int) bool { return navs[i].TradeDate > navs[j].TradeDate })
	for _, nav := range navs {
		if nav.AccountID != accountID || nav.TradeDate > referenceDate {
			continue
		}
		verified := slices.ContainsFunc(canonicalRuns[nav.TradeDate], func(run ledger.JobRun) bool {
			return canonicalRunVerifiedNAV(run, nav)
		})
		anchorSource, authoritative := authoritativePerformanceNAVSource(nav, verified)
		if !authoritative {
			continue
		}
		dateFrom, err = previousCalendarMonthDate(nav.TradeDate)
		if err != nil {
			return PerformanceDefaultRange{}, err
		}
		result.DateFrom = dateFrom
		result.DateTo = nav.TradeDate
		result.Available = true
		result.FallbackApplied = nav.TradeDate != referenceDate
		result.AnchorSource = anchorSource
		return result, nil
	}
	return result, nil
}

func previousCalendarMonthDate(value string) (string, error) {
	normalized, err := normalizeAPIDate(value)
	if err != nil {
		return "", err
	}
	parsed, err := time.Parse("2006-01-02", normalized)
	if err != nil {
		return "", err
	}
	targetMonth := time.Date(parsed.Year(), parsed.Month()-1, 1, 0, 0, 0, 0, time.UTC)
	lastTargetDay := targetMonth.AddDate(0, 1, -1).Day()
	targetDay := parsed.Day()
	if targetDay > lastTargetDay {
		targetDay = lastTargetDay
	}
	return time.Date(targetMonth.Year(), targetMonth.Month(), targetDay, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), nil
}

func canonicalRunVerifiedNAV(run ledger.JobRun, nav ledger.PerformanceNAV) bool {
	status := strings.ToLower(strings.TrimSpace(run.Status))
	if run.JobName != "performance_canonical" || run.TargetTradeDate != nav.TradeDate ||
		(status != "succeeded" && status != "completed") {
		return false
	}
	report := run.Report
	in := func(key string) bool { return slices.Contains(reviewStrings(report[key]), nav.AccountID) }
	if !in("selected_account_ids") || !in("performance_published_accounts") || in("performance_blocked_accounts") {
		return false
	}
	// Legacy reports have account-level publication but no version receipts.
	// A day-wide completion flag alone never proves this account's NAV.
	_, hasRows := report["performance_publications"]
	_, hasPoll := report["poll_finished"]
	_, hasVerified := report["canonical_verified_accounts"]
	if !hasRows && !hasPoll && !hasVerified {
		return report["canonical_completed"] == true
	}
	if report["poll_finished"] != true || !in("canonical_verified_accounts") || in("canonical_unverified_accounts") ||
		!nav.IsCurrent || nav.PerformanceNAVPK <= 0 || nav.Version <= 0 {
		return false
	}
	var found bool
	for _, row := range reviewMapSlice(report["performance_publications"]) {
		if row["account_id"] != nav.AccountID {
			continue
		}
		if found || row["publication_status"] != "published" || row["canonical_price"] != true ||
			row["formula_version"] != nav.FormulaVersion || row["nav_status"] != nav.Status ||
			fmt.Sprint(row["performance_nav_pk"]) != strconv.FormatInt(nav.PerformanceNAVPK, 10) ||
			fmt.Sprint(row["version"]) != strconv.Itoa(nav.Version) {
			return false
		}
		found = true
	}
	return found
}

func authoritativePerformanceNAVSource(nav ledger.PerformanceNAV, canonicalRunSucceeded bool) (string, bool) {
	if nav.Status == "blocked" || !isOfficialPerformanceNAVFormula(nav.FormulaVersion) {
		return "", false
	}
	if nav.FormulaVersion == "broker_statement_nav.v1" || nav.FormulaVersion == "broker_cash_repo_carveout.v1" {
		return "broker_statement", true
	}
	if nav.FormulaVersion == "broker_reconstructed_economic_nav.v1" && nav.PnLComponents["account_ledger_verified"] == true {
		return "broker_reconstructed_economic_nav", true
	}
	if nav.FormulaVersion == relayperformance.ProvisionalReconstructionFormula && nav.Status == "provisional" && nav.PnLComponents["continuity_verified"] == true {
		authorization, _ := nav.PnLComponents["authorization"].(map[string]any)
		if authorization["approved"] == true && authorization["scope"] == "provisional_only" {
			return "user_authorized_provisional_reconstruction", true
		}
		return "", false
	}
	flags := make(map[string]bool, len(nav.QualityFlags))
	for _, flag := range nav.QualityFlags {
		flags[flag] = true
	}
	valuation, _ := nav.PnLComponents["market_valuation"].(map[string]any)
	priceSource, _ := valuation["price_source"].(string)
	canonicalPrices := strings.TrimSpace(priceSource) == "meridian_1d_pre_close_and_close" &&
		!flags["meridian_level1_close_fallback"] &&
		!flags["meridian_daily_bars_unavailable"]
	if !canonicalPrices {
		return "", false
	}
	if strings.EqualFold(nav.Status, "finalized") {
		return "finalized_nav", true
	}
	if canonicalRunSucceeded {
		return "performance_canonical", true
	}
	return "", false
}

func (s *Server) handlePerformanceSeriesCSV(w http.ResponseWriter, r *http.Request, accountID string) {
	series, summary, err := s.performanceSeriesFromRequest(r, accountID, s.history())
	if err != nil {
		s.writePerformanceSeriesError(w, r, err)
		return
	}
	filename := fmt.Sprintf("relay-performance-%s-%s-%s.csv", sanitizeFilenamePart(accountID), summary.DateFrom, summary.DateTo)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	_ = writer.Write([]string{
		"account_id",
		"trade_date",
		"net_asset",
		"previous_net_asset",
		"open_net_asset",
		"overnight_adjustment",
		"asset_change",
		"intraday_pnl",
		"intraday_return",
		"open_snapshot_source",
		"daily_pnl",
		"return_rate",
		"cumulative_return",
		"drawdown",
		"benchmark_security_id",
		"benchmark_close",
		"benchmark_return",
		"benchmark_cumulative_return",
		"benchmark_drawdown",
		"excess_return",
		"excess_cumulative_return",
		"cash_available",
		"cash_total",
		"market_value",
		"position_market_value",
		"unrealized_pnl",
		"day_unrealized_pnl",
		"settled_profit",
		"realized_pnl",
		"gross_pnl",
		"net_pnl",
		"fills_count",
		"buy_amount",
		"sell_amount",
		"turnover",
		"fee_total",
		"open_captured_at",
		"captured_at",
		"formula_version",
		"performance_status",
		"quality_flags",
		"external_net_flow",
		"reference_open_capital",
		"formal_return_denominator",
		"reference_daily_return",
		"reference_capital_after_net_flow",
		"reference_position_value",
		"reference_position_value_source",
		"reference_position_value_date",
		"reference_position_ratio_before",
		"reference_position_ratio_after",
		"reference_retained_capital",
		"reference_retained_capital_return",
		"reference_retained_capital_status",
		"reference_index",
		"reference_drawdown",
		"reference_series_policy",
		"reference_series_status",
	})
	for _, item := range series {
		row := []string{
			item.AccountID,
			item.TradeDate,
			formatCSVFloat(item.NetAsset),
			formatCSVFloat(item.PreviousNetAsset),
			formatCSVFloat(item.OpenNetAsset),
			formatCSVFloat(item.OvernightAdjustment),
			formatCSVFloat(item.AssetChange),
			formatCSVFloat(item.IntradayPnL),
			formatCSVFloat(item.IntradayReturn),
			item.OpenSnapshotSource,
			formatCSVFloat(item.DailyPnL),
			formatCSVFloat(item.ReturnRate),
			formatCSVFloat(item.CumulativeReturn),
			formatCSVFloat(item.Drawdown),
			item.BenchmarkSecurityID,
			formatCSVOptionalFloat(item.BenchmarkClose),
			formatCSVOptionalFloat(item.BenchmarkReturn),
			formatCSVOptionalFloat(item.BenchmarkCumulative),
			formatCSVOptionalFloat(item.BenchmarkDrawdown),
			formatCSVOptionalFloat(item.ExcessReturn),
			formatCSVOptionalFloat(item.ExcessCumulative),
			formatCSVFloat(item.CashAvailable),
			formatCSVFloat(item.CashTotal),
			formatCSVFloat(item.MarketValue),
			formatCSVFloat(item.PositionMarketValue),
			formatCSVFloat(item.UnrealizedPnL),
			formatCSVFloat(item.DayUnrealizedPnL),
			formatCSVFloat(item.SettledProfit),
			formatCSVFloat(item.RealizedPnL),
			formatCSVFloat(item.GrossPnL),
			formatCSVFloat(item.NetPnL),
			strconv.FormatInt(item.FillsCount, 10),
			formatCSVFloat(item.BuyAmount),
			formatCSVFloat(item.SellAmount),
			formatCSVFloat(item.Turnover),
			formatCSVFloat(item.FeeTotal),
			formatCSVTime(item.OpenCapturedAt),
			formatCSVTime(item.CapturedAt),
			item.FormulaVersion,
			item.PerformanceStatus,
			strings.Join(item.QualityFlags, "|"),
			formatCSVFloat(item.ExternalNetFlow),
		}
		row = append(row, performanceCapitalReferenceCSV(item.CapitalReference)...)
		_ = writer.Write(row)
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		s.logger.Warn("performance_series_csv_write_failed", "error", err)
	}
}

func (s *Server) handlePerformanceSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"settings_write_enabled": s.cfg.Performance.SettingsWriteEnabled,
		"formula_version":        s.cfg.Performance.FormulaVersion,
		"auto_tolerance_cny":     s.cfg.Performance.AutoToleranceCNY,
		"auto_tolerance_bp":      s.cfg.Performance.AutoToleranceBP,
		"warning_tolerance_cny":  s.cfg.Performance.WarningToleranceCNY,
		"warning_tolerance_bp":   s.cfg.Performance.WarningToleranceBP,
	})
}

func (s *Server) feeReader() feeRuleReader {
	if s.readOnlyProfile {
		// Only the selected account's read-only ledger. No performance
		// writer, fallback to production or synthesized default fee rule.
		reader, _ := s.settles.(feeRuleReader)
		return reader
	}
	return s.perf
}

func (s *Server) handlePerformanceFeeRules(w http.ResponseWriter, r *http.Request) {
	reader := s.feeReader()
	if reader == nil || r.Method != http.MethodGet && (s.readOnlyProfile || s.perf == nil) {
		s.writePerformanceError(w, r, errPerformanceServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		limit, err := parseLimit(r.URL.Query().Get("limit"))
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fee rule query", err.Error())
			return
		}
		if limit > 500 {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "fee rule limit must not exceed 500", nil)
			return
		}
		if limit == 0 {
			limit = 200
		}
		accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		if status != "" && status != "active" && status != "draft" && status != "retired" {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fee rule status", nil)
			return
		}
		effectiveOn := strings.TrimSpace(r.URL.Query().Get("effective_on"))
		if effectiveOn != "" {
			effectiveOn, err = normalizeAPIDate(effectiveOn)
			if err != nil {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fee rule effective_on", err.Error())
				return
			}
		}
		rules, err := reader.ListFeeRules(r.Context(), ledger.FeeRuleQuery{
			AccountID:   accountID,
			Status:      status,
			EffectiveOn: effectiveOn,
			Limit:       limit,
			FetchExtra:  true,
		})
		if err != nil {
			s.writePerformanceError(w, r, err)
			return
		}
		var scope any
		if a, ok := s.cfg.AccountRoute(accountID); accountID != "" && ok {
			for _, rule := range rules {
				if rule.AccountID != accountID {
					httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "fee rule scope mismatch", nil)
					return
				}
			}
			scope = s.securitiesAccountView(a, "")
		}
		isComplete := len(rules) <= limit
		if !isComplete {
			rules = rules[:limit]
		}
		if rules == nil {
			rules = []ledger.FeeRule{}
		}
		httpx.WriteOK(w, r, http.StatusOK, map[string]any{
			"scope": scope, "rules": rules, "count": len(rules), "is_complete": isComplete,
			"query": map[string]any{"account_id": accountID, "status": status, "effective_on": effectiveOn, "limit": limit},
		})
	case http.MethodPost:
		if !s.requirePerformanceWrite(w, r) {
			return
		}
		defer r.Body.Close()
		var rule ledger.FeeRule
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&rule); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fee rule body", err.Error())
			return
		}
		if _, ok := s.cfg.AccountRoute(strings.TrimSpace(rule.AccountID)); !ok {
			httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "account route not found", nil)
			return
		}
		created, err := s.perf.CreateFeeRule(r.Context(), rule)
		if err != nil {
			s.writePerformanceError(w, r, err)
			return
		}
		httpx.WriteOK(w, r, http.StatusCreated, map[string]any{"rule": created})
	default:
		httpx.WriteMethodNotAllowed(w, r, "GET, POST")
	}
}

func (s *Server) handleListCashLedgerEntries(w http.ResponseWriter, r *http.Request, accountID string) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid cash ledger query", err.Error())
		return
	}
	entries, err := s.perf.ListCashLedgerEntries(r.Context(), ledger.CashLedgerQuery{
		AccountID: accountID,
		TradeDate: r.URL.Query().Get("trade_date"),
		DateFrom:  r.URL.Query().Get("date_from"),
		DateTo:    r.URL.Query().Get("date_to"),
		FlowClass: r.URL.Query().Get("flow_class"),
		Status:    r.URL.Query().Get("status"),
		Limit:     limit,
	})
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"entries": entries, "count": len(entries)})
}

func (s *Server) handleCreateCashLedgerEntry(w http.ResponseWriter, r *http.Request, accountID string) {
	if !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	defer r.Body.Close()
	var entry ledger.CashLedgerEntry
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entry); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid cash ledger body", err.Error())
		return
	}
	entry.AccountID = accountID
	created, err := s.perf.CreateCashLedgerEntry(r.Context(), entry)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusCreated, map[string]any{"entry": created})
}

func (s *Server) handleConfirmCashLedgerEntry(w http.ResponseWriter, r *http.Request, accountID, entryID string) {
	if !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	operator, err := operatorFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid cash ledger transition body", err.Error())
		return
	}
	entry, err := s.perf.ConfirmCashLedgerEntry(r.Context(), accountID, entryID, operator)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"entry": entry})
}

func (s *Server) handleVoidCashLedgerEntry(w http.ResponseWriter, r *http.Request, accountID, entryID string) {
	if !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	operator, err := operatorFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid cash ledger transition body", err.Error())
		return
	}
	entry, err := s.perf.VoidCashLedgerEntry(r.Context(), accountID, entryID, operator)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"entry": entry})
}

func (s *Server) handleListNavBaselines(w http.ResponseWriter, r *http.Request, accountID string) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	baselines, err := s.perf.ListNavBaselines(r.Context(), accountID)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"baselines": baselines, "count": len(baselines)})
}

func (s *Server) handleCreateNavBaseline(w http.ResponseWriter, r *http.Request, accountID string) {
	if !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	defer r.Body.Close()
	var baseline ledger.NavBaseline
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&baseline); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid nav baseline body", err.Error())
		return
	}
	baseline.AccountID = accountID
	created, err := s.perf.CreateNavBaseline(r.Context(), baseline)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusCreated, map[string]any{"baseline": created})
}

func (s *Server) handlePerformanceInception(w http.ResponseWriter, r *http.Request, accountID string, write bool) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	if !write {
		item, err := s.perf.GetPerformanceInception(r.Context(), accountID)
		if err != nil {
			s.writePerformanceError(w, r, err)
			return
		}
		httpx.WriteOK(w, r, http.StatusOK, map[string]any{"inception": item})
		return
	}
	if !s.requirePerformanceWrite(w, r) {
		return
	}
	defer r.Body.Close()
	var item ledger.PerformanceInception
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&item); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid performance inception body", err.Error())
		return
	}
	item.AccountID = accountID
	saved, err := s.perf.UpsertPerformanceInception(r.Context(), item)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"inception": saved})
}

func (s *Server) handleCalculateCostLedger(w http.ResponseWriter, r *http.Request, accountID string, persist bool) {
	if persist && !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	if tradeDate == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	result, err := s.perf.CalculateCostLedger(r.Context(), accountID, tradeDate, relayperformance.CostLedgerOptions{Persist: persist})
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"cost_ledger": result})
}

func (s *Server) handleCalculateReverseRepo(w http.ResponseWriter, r *http.Request, accountID string, persist bool) {
	if persist && !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	if tradeDate == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	result, err := s.perf.CalculateReverseRepo(r.Context(), accountID, tradeDate, persist)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"reverse_repo": result})
}

func (s *Server) handleListReverseRepoAccruals(w http.ResponseWriter, r *http.Request, accountID string) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	if tradeDate == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	accruals, err := s.perf.ListReverseRepoAccruals(r.Context(), accountID, tradeDate)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"accruals": accruals, "count": len(accruals)})
}

func (s *Server) handleCalculateEconomicNAV(w http.ResponseWriter, r *http.Request, accountID string, persist bool) {
	if persist && !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	req := EconomicNAVRequest{
		TradeDate: strings.TrimSpace(r.URL.Query().Get("trade_date")),
		Status:    strings.TrimSpace(r.URL.Query().Get("status")),
	}
	if persist && r.Body != nil {
		defer r.Body.Close()
		var body EconomicNAVRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid economic nav body", err.Error())
			return
		}
		if strings.TrimSpace(body.TradeDate) != "" {
			req.TradeDate = strings.TrimSpace(body.TradeDate)
		}
		if strings.TrimSpace(body.Status) != "" {
			req.Status = strings.TrimSpace(body.Status)
		}
	}
	if req.TradeDate == "" {
		req.TradeDate = timeutil.Now().Format("2006-01-02")
	}
	result, err := s.perf.CalculateEconomicNAV(r.Context(), accountID, req.TradeDate, relayperformance.EconomicNAVOptions{
		Persist: persist,
		Status:  req.Status,
	})
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"economic_nav": result})
}

func (s *Server) handleReconcileEconomicNAV(w http.ResponseWriter, r *http.Request, accountID string, persist bool) {
	if persist && !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	req := EconomicNAVRequest{
		TradeDate:         strings.TrimSpace(r.URL.Query().Get("trade_date")),
		ObservedTradeDate: strings.TrimSpace(r.URL.Query().Get("observed_trade_date")),
	}
	if persist && r.Body != nil {
		defer r.Body.Close()
		var body EconomicNAVRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid economic nav reconciliation body", err.Error())
			return
		}
		if strings.TrimSpace(body.TradeDate) != "" {
			req.TradeDate = strings.TrimSpace(body.TradeDate)
		}
		if strings.TrimSpace(body.ObservedTradeDate) != "" {
			req.ObservedTradeDate = strings.TrimSpace(body.ObservedTradeDate)
		}
	}
	if req.TradeDate == "" {
		req.TradeDate = timeutil.Now().Format("2006-01-02")
	}
	result, err := s.perf.ReconcileEconomicNAV(r.Context(), accountID, req.TradeDate, relayperformance.EconomicNAVReconcileOptions{
		Persist:           persist,
		ObservedTradeDate: req.ObservedTradeDate,
	})
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"economic_nav_reconciliation": result})
}

func (s *Server) handleListPerformanceNAVs(w http.ResponseWriter, r *http.Request, accountID string, h performanceHistory) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	dateFrom, dateTo, err := dateRangeFromQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid economic nav query", err.Error())
		return
	}
	navs, err := h.nav.ListPerformanceNAVs(r.Context(), accountID, dateFrom, dateTo)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	h.write(w, r, map[string]any{"navs": navs, "count": len(navs)})
}

func (s *Server) handleListNAVReconciliations(w http.ResponseWriter, r *http.Request, accountID string, h performanceHistory) {
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	dateFrom, dateTo, err := dateRangeFromQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid nav reconciliation query", err.Error())
		return
	}
	items, err := h.nav.ListNAVReconciliations(r.Context(), accountID, dateFrom, dateTo)
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	h.write(w, r, map[string]any{"reconciliations": items, "count": len(items)})
}

func (s *Server) handleReviewNAVReconciliation(w http.ResponseWriter, r *http.Request, accountID string, action string) {
	if !s.requirePerformanceWrite(w, r) {
		return
	}
	if err := s.requirePerformanceAccount(accountID); err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	query := r.URL.Query()
	req := NAVReconciliationReviewRequest{
		TradeDate:        strings.TrimSpace(query.Get("trade_date")),
		ReconciliationID: strings.TrimSpace(query.Get("reconciliation_id")),
		Operator:         strings.TrimSpace(query.Get("operator")),
		Note:             strings.TrimSpace(query.Get("note")),
		Force:            parseBool(query.Get("force")),
	}
	if r.Body != nil {
		defer r.Body.Close()
		var body NAVReconciliationReviewRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid nav reconciliation review body", err.Error())
			return
		}
		if strings.TrimSpace(body.TradeDate) != "" {
			req.TradeDate = strings.TrimSpace(body.TradeDate)
		}
		if strings.TrimSpace(body.ReconciliationID) != "" {
			req.ReconciliationID = strings.TrimSpace(body.ReconciliationID)
		}
		if strings.TrimSpace(body.Operator) != "" {
			req.Operator = strings.TrimSpace(body.Operator)
		}
		if strings.TrimSpace(body.Note) != "" {
			req.Note = strings.TrimSpace(body.Note)
		}
		req.Force = req.Force || body.Force
	}
	if req.TradeDate == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "trade_date is required", nil)
		return
	}
	result, err := s.perf.ReviewNAVReconciliation(r.Context(), accountID, req.TradeDate, relayperformance.NAVReconciliationReviewOptions{
		Action:           action,
		ReconciliationID: req.ReconciliationID,
		Operator:         req.Operator,
		Note:             req.Note,
		Force:            req.Force,
	})
	if err != nil {
		s.writePerformanceError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"nav_reconciliation_review": result})
}

func (s *Server) performanceSeriesFromRequest(r *http.Request, accountID string, h performanceHistory) ([]ledger.DailyPerformance, PerformanceSeriesSummary, error) {
	if h.settles == nil {
		return nil, PerformanceSeriesSummary{}, errSettlementStoreUnavailable
	}
	values := r.URL.Query()
	dateFrom := strings.TrimSpace(values.Get("date_from"))
	dateTo := strings.TrimSpace(values.Get("date_to"))
	if tradeDate := strings.TrimSpace(values.Get("trade_date")); tradeDate != "" {
		dateFrom = tradeDate
		dateTo = tradeDate
	}
	if dateFrom == "" && dateTo == "" {
		dateTo = timeutil.Now().Format("2006-01-02")
		dateFrom = dateTo
	}
	if dateFrom == "" {
		dateFrom = dateTo
	}
	if dateTo == "" {
		dateTo = dateFrom
	}
	normalizedDateFrom, err := normalizeAPIDate(dateFrom)
	if err != nil {
		return nil, PerformanceSeriesSummary{}, fmt.Errorf("%w: invalid date_from: %v", ledger.ErrInvalidLedgerInput, err)
	}
	normalizedDateTo, err := normalizeAPIDate(dateTo)
	if err != nil {
		return nil, PerformanceSeriesSummary{}, fmt.Errorf("%w: invalid date_to: %v", ledger.ErrInvalidLedgerInput, err)
	}
	series, err := h.settles.ListDailyPerformance(r.Context(), accountID, normalizedDateFrom, normalizedDateTo)
	if err != nil {
		return nil, PerformanceSeriesSummary{}, err
	}
	if h.nav != nil {
		navs, navErr := h.nav.ListPerformanceNAVs(r.Context(), accountID, normalizedDateFrom, normalizedDateTo)
		if navErr != nil {
			return nil, PerformanceSeriesSummary{}, navErr
		}
		if err := validatePerformanceNAVScope(navs); err != nil {
			return nil, PerformanceSeriesSummary{}, err
		}
		series = mergePerformanceNAVDates(series, navs)
		series = overlayPerformanceNAVSeries(series, navs)
		var prior *ledger.PerformanceNAV
		if len(series) > 0 {
			if reader, ok := h.nav.(interface {
				PreviousPerformanceNAV(context.Context, string, string) (*ledger.PerformanceNAV, error)
			}); ok {
				var priorErr error
				prior, priorErr = reader.PreviousPerformanceNAV(r.Context(), accountID, series[0].TradeDate)
				if priorErr != nil {
					if h.scope != nil {
						return nil, PerformanceSeriesSummary{}, priorErr
					}
					prior = nil
					s.logger.Warn("performance_capital_reference_prior_unavailable", "account_id", accountID, "error", priorErr)
				}
			}
		}
		series = overlayPerformanceCapitalReferences(series, navs, prior)
	}
	series, summary := buildPerformanceSeries(accountID, normalizedDateFrom, normalizedDateTo, series)
	buildCapitalReferenceSeries(series)
	if benchmarkSecurityID := strings.TrimSpace(values.Get("benchmark_security_id")); benchmarkSecurityID != "" {
		if s.market == nil {
			return nil, PerformanceSeriesSummary{}, errMarketClientUnavailable
		}
		if err := s.applyBenchmarkSeries(r.Context(), series, &summary, benchmarkSecurityID); err != nil {
			if !errors.Is(err, errBenchmarkBarsUnavailable) {
				return nil, PerformanceSeriesSummary{}, err
			}
			summary.BenchmarkError = err.Error()
			for index := range series {
				series[index].QualityFlags = appendUniqueStrings(series[index].QualityFlags, "benchmark_bars_unavailable")
			}
		}
	}
	return series, summary, nil
}

func (s *Server) writePerformanceSeriesError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errPerformanceScopeConflict) {
		var conflict *performanceScopeConflict
		if errors.As(err, &conflict) {
			httpx.WriteError(w, r, http.StatusConflict, "PERFORMANCE_SCOPE_CONFLICT", conflict.Error(), conflict)
		} else {
			httpx.WriteError(w, r, http.StatusConflict, "PERFORMANCE_SCOPE_CONFLICT", "历史净值尚未连续，请分别查询已发布的历史段与后续账户净值", err.Error())
		}
		return
	}
	if errors.Is(err, errSettlementStoreUnavailable) {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "settlement store is unavailable", nil)
		return
	}
	if errors.Is(err, errMarketClientUnavailable) {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "meridian market client is unavailable", nil)
		return
	}
	if errors.Is(err, errBenchmarkBarsUnavailable) {
		httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "benchmark bars request failed", err.Error())
		return
	}
	s.writeOrderError(w, r, err)
}

func buildPerformanceSeries(accountID string, dateFrom string, dateTo string, series []ledger.DailyPerformance) ([]ledger.DailyPerformance, PerformanceSeriesSummary) {
	summary := PerformanceSeriesSummary{
		AccountID: accountID,
		DateFrom:  dateFrom,
		DateTo:    dateTo,
		Count:     len(series),
	}
	if len(series) == 0 {
		return series, summary
	}
	if hasResearchPerformanceSeries(series) {
		return buildResearchPerformanceSeries(series, summary)
	}
	if hasLegacyDiagnosticSeries(series) {
		return series, summary
	}
	base := series[0].PreviousNetAsset
	if base <= 0 {
		base = series[0].NetAsset
	}
	peak := base
	if peak <= 0 {
		peak = series[0].NetAsset
	}
	maxDrawdown := 0.0
	for idx := range series {
		netAsset := series[idx].NetAsset
		if base > 0 {
			series[idx].CumulativeReturn = (netAsset - base) / base
		}
		if netAsset > peak {
			peak = netAsset
		}
		if peak > 0 {
			series[idx].Drawdown = (netAsset - peak) / peak
		}
		if series[idx].Drawdown < maxDrawdown {
			maxDrawdown = series[idx].Drawdown
		}
	}
	endNetAsset := series[len(series)-1].NetAsset
	summary.StartNetAsset = base
	summary.EndNetAsset = endNetAsset
	if base > 0 {
		summary.TotalPnL = endNetAsset - base
		summary.TotalReturn = summary.TotalPnL / base
	}
	summary.MaxDrawdown = maxDrawdown
	return series, summary
}

func overlayPerformanceNAVSeries(series []ledger.DailyPerformance, navs []ledger.PerformanceNAV) []ledger.DailyPerformance {
	byDate := make(map[string]ledger.PerformanceNAV, len(navs))
	for _, nav := range navs {
		if !isOfficialPerformanceNAVFormula(nav.FormulaVersion) {
			continue
		}
		byDate[nav.TradeDate] = nav
	}
	previousClose := 0.0
	if len(series) > 0 {
		for _, nav := range navs {
			if nav.TradeDate < series[0].TradeDate && nav.Status != "blocked" && isOfficialPerformanceNAVFormula(nav.FormulaVersion) &&
				(nav.FormulaVersion == "broker_cash_repo_carveout.v1") == (byDate[series[0].TradeDate].FormulaVersion == "broker_cash_repo_carveout.v1") {
				previousClose = nav.CloseEconomicNAV
			}
		}
	}
	previousCarveout := len(series) > 0 && byDate[series[0].TradeDate].FormulaVersion == "broker_cash_repo_carveout.v1"
	for index := range series {
		nav, ok := byDate[series[index].TradeDate]
		if !ok {
			series[index].ExternalNetFlow = 0
			series[index].CashFlowEvents = nil
			series[index].PerformanceStatus = "blocked"
			series[index].FormulaVersion = "legacy_cash_snapshot_diagnostic"
			series[index].PreviousNetAsset = 0
			series[index].OpenNetAsset = 0
			series[index].NetAsset = 0
			series[index].OvernightAdjustment = 0
			series[index].AssetChange = 0
			series[index].IntradayPnL = 0
			series[index].IntradayReturn = 0
			series[index].DailyPnL = 0
			series[index].ReturnRate = 0
			series[index].CumulativeReturn = 0
			series[index].Drawdown = 0
			series[index].UnrealizedPnL = 0
			series[index].UnrealizedPnLAvailable = false
			series[index].QualityFlags = appendUniqueStrings(series[index].QualityFlags,
				"official_performance_nav_unavailable",
				"cash_only_snapshot_not_performance_nav",
				"excluded_from_official_performance_series",
			)
			continue
		}
		carveout := nav.FormulaVersion == "broker_cash_repo_carveout.v1"
		if carveout != previousCarveout {
			previousClose = 0
		}
		previousCarveout = carveout
		series[index].PerformanceStatus = nav.Status
		series[index].FormulaVersion = nav.FormulaVersion
		series[index].ExternalNetFlow = nav.ExternalNetFlow
		series[index].CashFlowEvents = performanceCashEvents(nav)
		series[index].NetAsset = nav.CloseEconomicNAV
		series[index].OpenNetAsset = nav.OpenEconomicNAV
		series[index].PreviousNetAsset = previousClose
		if previousClose > 0 {
			series[index].OvernightAdjustment = nav.OpenEconomicNAV - previousClose
			series[index].AssetChange = nav.CloseEconomicNAV - previousClose
		} else {
			series[index].OvernightAdjustment = 0
			series[index].AssetChange = 0
		}
		series[index].DailyPnL = nav.AccountDayPnL
		series[index].NetPnL = nav.AccountDayPnL
		series[index].GrossPnL = nav.AccountDayPnL + series[index].FeeTotal
		series[index].ReturnRate = nav.DailyReturn
		series[index].IntradayPnL = nav.AccountDayPnL
		series[index].IntradayReturn = nav.DailyReturn
		series[index].CumulativeReturn = nav.CumulativeNAV - 1
		series[index].QualityFlags = removeStringValues(series[index].QualityFlags, "overnight_adjustment_unclassified")
		series[index].QualityFlags = appendUniqueStrings(series[index].QualityFlags, nav.QualityFlags...)
		if valuation, ok := nav.PnLComponents["market_valuation"].(map[string]any); ok {
			if value, ok := floatFromAny(valuation["close_position_value"]); ok {
				series[index].PositionMarketValue = value
			}
		}
		series[index].UnrealizedPnL = 0
		series[index].UnrealizedPnLAvailable = false
		if statement, ok := nav.PnLComponents["broker_statement"].(map[string]any); ok {
			if value, ok := floatFromAny(statement["cash_total"]); ok {
				series[index].CashAvailable = value
				series[index].CashTotal = value
			}
			if value, ok := floatFromAny(statement["market_value"]); ok {
				series[index].MarketValue = value
				series[index].StockValue = value
				series[index].PositionMarketValue = value
			}
			series[index].OpenSnapshotSource = "broker_statement"
		}
		if observation, ok := nav.PnLComponents["trading_observation"].(map[string]any); ok {
			if value, ok := floatFromAny(observation["positions_count"]); ok {
				series[index].PositionsCount = int64(value)
			}
			if value, ok := floatFromAny(observation["fills_count"]); ok {
				series[index].FillsCount = int64(value)
			}
			if value, ok := floatFromAny(observation["buy_amount"]); ok {
				series[index].BuyAmount = value
			}
			if value, ok := floatFromAny(observation["sell_amount"]); ok {
				series[index].SellAmount = value
			}
			if value, ok := floatFromAny(observation["turnover"]); ok {
				series[index].Turnover = value
			}
			if value, ok := floatFromAny(observation["fee_total"]); ok {
				series[index].FeeTotal = value
			}
		}
		series[index].NetPnL = nav.AccountDayPnL
		series[index].GrossPnL = nav.AccountDayPnL + series[index].FeeTotal
		series[index].QualityFlags = appendUniqueStrings(series[index].QualityFlags, "broker_unrealized_pnl_excluded")
		if nav.Status == "blocked" {
			series[index].QualityFlags = appendUniqueStrings(series[index].QualityFlags, "performance_nav_blocked")
		}
		if nav.Status != "blocked" {
			previousClose = nav.CloseEconomicNAV
		}
	}
	return series
}

func mergePerformanceNAVDates(series []ledger.DailyPerformance, navs []ledger.PerformanceNAV) []ledger.DailyPerformance {
	present := make(map[string]bool, len(series))
	for _, item := range series {
		present[item.TradeDate] = true
	}
	for _, nav := range navs {
		if present[nav.TradeDate] || !isOfficialPerformanceNAVFormula(nav.FormulaVersion) {
			continue
		}
		capturedAt := nav.FinalizedAt
		if capturedAt.IsZero() {
			capturedAt = nav.UpdatedAt
		}
		series = append(series, ledger.DailyPerformance{
			AccountID:         nav.AccountID,
			TradeDate:         nav.TradeDate,
			PerformanceStatus: nav.Status,
			FormulaVersion:    nav.FormulaVersion,
			CapturedAt:        capturedAt,
		})
		present[nav.TradeDate] = true
	}
	sort.Slice(series, func(i, j int) bool { return series[i].TradeDate < series[j].TradeDate })
	return series
}

func isOfficialPerformanceNAVFormula(value string) bool {
	return strings.HasPrefix(value, "performance_economic_nav.v2") || value == "broker_statement_nav.v1" || value == "broker_cash_repo_carveout.v1" || value == "broker_reconstructed_economic_nav.v1" || value == relayperformance.ProvisionalReconstructionFormula
}

func validatePerformanceNAVScope(navs []ledger.PerformanceNAV) error {
	carveout, account := false, false
	ranges := make(map[bool]publishedNAVRange)
	for _, nav := range navs {
		if nav.Status == "blocked" || !isOfficialPerformanceNAVFormula(nav.FormulaVersion) {
			continue
		}
		isCarveout := nav.FormulaVersion == "broker_cash_repo_carveout.v1"
		if isCarveout {
			carveout = true
		} else {
			account = true
		}
		item := ranges[isCarveout]
		if item.DateFrom == "" || nav.TradeDate < item.DateFrom {
			item.DateFrom = nav.TradeDate
		}
		if nav.TradeDate > item.DateTo {
			item.DateTo = nav.TradeDate
		}
		item.Count++
		item.Scope = "account_economic_nav"
		if isCarveout {
			item.Scope = "cash_repo_excluding_prior_bonds"
		}
		ranges[isCarveout] = item
	}
	if carveout && account {
		items := []publishedNAVRange{ranges[true], ranges[false]}
		sort.Slice(items, func(i, j int) bool { return items[i].DateFrom < items[j].DateFrom })
		return &performanceScopeConflict{Ranges: items}
	}
	return nil
}

func hasLegacyDiagnosticSeries(series []ledger.DailyPerformance) bool {
	for _, item := range series {
		if item.FormulaVersion == "legacy_cash_snapshot_diagnostic" {
			return true
		}
	}
	return false
}

func removeStringValues(values []string, removed ...string) []string {
	blocked := make(map[string]bool, len(removed))
	for _, value := range removed {
		blocked[value] = true
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if !blocked[value] {
			result = append(result, value)
		}
	}
	return result
}

func hasResearchPerformanceSeries(series []ledger.DailyPerformance) bool {
	for _, item := range series {
		if isOfficialPerformanceNAVFormula(item.FormulaVersion) {
			return true
		}
	}
	return false
}

func buildResearchPerformanceSeries(series []ledger.DailyPerformance, summary PerformanceSeriesSummary) ([]ledger.DailyPerformance, PerformanceSeriesSummary) {
	cumulative := 1.0
	peak := 1.0
	maxDrawdown := 0.0
	totalPnL := 0.0
	started := false
	for index := range series {
		item := &series[index]
		if !isOfficialPerformanceNAVFormula(item.FormulaVersion) || item.PerformanceStatus == "blocked" {
			item.QualityFlags = appendUniqueStrings(item.QualityFlags, "excluded_from_official_performance_series")
			continue
		}
		if !started {
			summary.StartNetAsset = item.OpenNetAsset
			started = true
		}
		cumulative *= 1 + item.ReturnRate
		item.CumulativeReturn = cumulative - 1
		if cumulative > peak {
			peak = cumulative
		}
		item.Drawdown = cumulative/peak - 1
		if item.Drawdown < maxDrawdown {
			maxDrawdown = item.Drawdown
		}
		totalPnL += item.DailyPnL
		summary.EndNetAsset = item.NetAsset
	}
	if started {
		summary.TotalPnL = totalPnL
		summary.TotalReturn = cumulative - 1
		summary.MaxDrawdown = maxDrawdown
	}
	return series, summary
}

func appendUniqueStrings(values []string, extras ...string) []string {
	seen := make(map[string]struct{}, len(values)+len(extras))
	for _, value := range values {
		seen[value] = struct{}{}
	}
	for _, value := range extras {
		if _, ok := seen[value]; ok || strings.TrimSpace(value) == "" {
			continue
		}
		values = append(values, value)
		seen[value] = struct{}{}
	}
	return values
}

func (s *Server) applyBenchmarkSeries(ctx context.Context, series []ledger.DailyPerformance, summary *PerformanceSeriesSummary, securityID string) error {
	securityID = strings.TrimSpace(securityID)
	if summary != nil {
		summary.BenchmarkSecurityID = securityID
	}
	if securityID == "" || len(series) == 0 {
		return nil
	}

	closes, err := s.benchmarkCloses(ctx, securityID, series)
	if err != nil {
		return err
	}

	var startClose float64
	var previousClose float64
	var lastClose float64
	var peakClose float64
	var maxDrawdown float64
	observations := 0
	for idx := range series {
		series[idx].BenchmarkSecurityID = securityID
		normalizedDate, err := normalizeAPIDate(series[idx].TradeDate)
		if err != nil {
			continue
		}
		closePrice, ok := closes[normalizedDate]
		if !ok || closePrice <= 0 {
			continue
		}
		series[idx].BenchmarkClose = floatPtr(closePrice)
		if observations == 0 {
			startClose = closePrice
			previousClose = closePrice
			peakClose = closePrice
			series[idx].BenchmarkReturn = floatPtr(0)
			series[idx].ExcessReturn = floatPtr(0)
		} else if previousClose > 0 {
			benchmarkReturn := (closePrice - previousClose) / previousClose
			series[idx].BenchmarkReturn = floatPtr(benchmarkReturn)
			series[idx].ExcessReturn = floatPtr(series[idx].ReturnRate - benchmarkReturn)
		}
		if startClose > 0 {
			benchmarkCumulative := (closePrice - startClose) / startClose
			series[idx].BenchmarkCumulative = floatPtr(benchmarkCumulative)
			series[idx].ExcessCumulative = floatPtr(series[idx].CumulativeReturn - benchmarkCumulative)
		}
		if closePrice > peakClose {
			peakClose = closePrice
		}
		if peakClose > 0 {
			series[idx].BenchmarkDrawdown = floatPtr((closePrice - peakClose) / peakClose)
		}
		if series[idx].BenchmarkDrawdown != nil && *series[idx].BenchmarkDrawdown < maxDrawdown {
			maxDrawdown = *series[idx].BenchmarkDrawdown
		}
		previousClose = closePrice
		lastClose = closePrice
		observations++
	}
	if summary != nil && observations > 0 {
		summary.BenchmarkStartClose = floatPtr(startClose)
		summary.BenchmarkEndClose = floatPtr(lastClose)
		if startClose > 0 {
			benchmarkTotalReturn := (lastClose - startClose) / startClose
			summary.BenchmarkTotalReturn = floatPtr(benchmarkTotalReturn)
			summary.ExcessTotalReturn = floatPtr(summary.TotalReturn - benchmarkTotalReturn)
		}
		summary.BenchmarkMaxDrawdown = floatPtr(maxDrawdown)
		summary.BenchmarkObservationDays = observations
	}
	return nil
}

func meridianErrorMessage(payload map[string]any) string {
	if message, ok := payload["message"].(string); ok && strings.TrimSpace(message) != "" {
		return strings.TrimSpace(message)
	}
	if code, ok := payload["code"].(string); ok && strings.TrimSpace(code) != "" {
		return strings.TrimSpace(code)
	}
	return "meridian returned an error payload"
}

func floatFromAny(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func stringFromAny(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

func formatCSVFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func formatCSVOptionalFloat(value *float64) string {
	if value == nil {
		return ""
	}
	return formatCSVFloat(*value)
}

func floatPtr(value float64) *float64 {
	return &value
}

func formatCSVTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return timeutil.FormatRFC3339Nano(value)
}

func sanitizeFilenamePart(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", "\"", "_", " ", "_", "\t", "_", "\n", "_", "\r", "_")
	return replacer.Replace(value)
}

func (s *Server) handleRefreshAsset(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	opts, err := refreshOptionsFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid refresh query", err.Error())
		return
	}
	result, err := s.orders.RefreshAsset(r.Context(), accountID, opts)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, result)
}

func (s *Server) handleRefreshPositions(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	opts, err := refreshOptionsFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid refresh query", err.Error())
		return
	}
	result, err := s.orders.RefreshPositions(r.Context(), accountID, opts)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, result)
}

func (s *Server) handleRefreshOrders(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	opts, err := refreshOptionsFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid refresh query", err.Error())
		return
	}
	result, err := s.orders.RefreshOrders(r.Context(), accountID, opts)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, result)
}

func (s *Server) handleRefreshFills(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	opts, err := refreshOptionsFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid refresh query", err.Error())
		return
	}
	result, err := s.orders.RefreshFills(r.Context(), accountID, opts)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, result)
}

func (s *Server) handleRefreshFees(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	opts, err := refreshOptionsFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid refresh query", err.Error())
		return
	}
	result, err := s.orders.RefreshFees(r.Context(), accountID, opts)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, result)
}

func (s *Server) handleAccountFees(w http.ResponseWriter, r *http.Request, accountID string) {
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	query, err := parseOrderFeeQuery(accountID, r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fee query", err.Error())
		return
	}
	result, err := s.orders.ListOrderFees(r.Context(), query)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func refreshOptionsFromRequest(r *http.Request) (orderflow.RefreshOptions, error) {
	opts := orderflow.RefreshOptions{RequestID: httpx.RequestID(r)}
	rawTradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
	if rawTradeDate == "" {
		return opts, nil
	}
	normalized, err := normalizeAPIDate(rawTradeDate)
	if err != nil {
		return orderflow.RefreshOptions{}, err
	}
	opts.TradeDate = strings.ReplaceAll(normalized, "-", "")
	return opts, nil
}

func (s *Server) handleFills(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	query, err := parseFillQuery(r.URL.Query(), true)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fill query", err.Error())
		return
	}
	s.writeFillList(w, r, query)
}

func (s *Server) handleHistoryFills(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}
	query, err := parseFillQuery(r.URL.Query(), false)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid history fill query", err.Error())
		return
	}
	query.History = true
	s.writeFillList(w, r, query)
}

func (s *Server) writeFillList(w http.ResponseWriter, r *http.Request, query trading.FillQuery) {
	enrich, err := parseEnrichQuery(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid fill query", err.Error())
		return
	}
	result, err := s.orders.ListFills(r.Context(), query)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if enrich {
		s.enrichFillNames(r.Context(), result.Fills)
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleComponentTransfers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	service, ok := s.orders.(componentTransferService)
	if !ok {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "component transfer service is unavailable", nil)
		return
	}
	query, err := parseComponentTransferQuery(r.URL.Query(), true)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid component transfer query", err.Error())
		return
	}
	result, err := service.ListComponentTransfers(r.Context(), query)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	s.enrichComponentTransferNames(r.Context(), result.Transfers)
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleHistoryComponentTransfers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	service, ok := s.orders.(componentTransferService)
	if !ok {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "component transfer service is unavailable", nil)
		return
	}
	query, err := parseComponentTransferQuery(r.URL.Query(), false)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid history component transfer query", err.Error())
		return
	}
	query.History = true
	result, err := service.ListComponentTransfers(r.Context(), query)
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	s.enrichComponentTransferNames(r.Context(), result.Transfers)
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleJobRuns(w http.ResponseWriter, r *http.Request) {
	if s.jobs == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "job run store is unavailable", nil)
		return
	}
	switch r.Method {
	case http.MethodGet:
		names := splitQueryCSV(r.URL.Query()["job_name"])
		tradeDate := strings.TrimSpace(r.URL.Query().Get("trade_date"))
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		var runs []ledger.JobRun
		var err error
		if tradeDate != "" || limit > 0 {
			runs, err = s.jobs.ListJobRuns(r.Context(), ledger.JobRunQuery{
				JobNames:  names,
				TradeDate: tradeDate,
				Limit:     limit,
			})
		} else {
			runs, err = s.jobs.LatestJobRuns(r.Context(), names)
		}
		if err != nil && !errors.Is(err, ledger.ErrJobRunNotFound) {
			if errors.Is(err, ledger.ErrInvalidLedgerInput) {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid job run query", err.Error())
				return
			}
			s.logger.Warn("job_runs_query_failed", "error", err)
			httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "job run query failed", nil)
			return
		}
		if runs == nil {
			runs = []ledger.JobRun{}
		}
		httpx.WriteOK(w, r, http.StatusOK, map[string]any{"runs": runs, "count": len(runs)})
	case http.MethodPost:
		defer r.Body.Close()
		var req JobRunRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid job run body", err.Error())
			return
		}
		run, err := jobRunFromRequest(req)
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid job run", err.Error())
			return
		}
		saved, err := s.jobs.UpsertJobRun(r.Context(), run)
		if err != nil {
			s.writeOrderError(w, r, err)
			return
		}
		httpx.WriteOK(w, r, http.StatusAccepted, map[string]any{"run": saved})
	default:
		httpx.WriteMethodNotAllowed(w, r, "GET, POST")
	}
}

func (s *Server) handleOperationsStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.ops == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "runtime observability is unavailable", nil)
		return
	}
	force, _ := strconv.ParseBool(strings.TrimSpace(r.URL.Query().Get("force")))
	snapshot, err := s.ops.Snapshot(r.Context(), force)
	if err != nil {
		s.logger.Warn("runtime_observability_snapshot_failed", "error", err)
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "runtime observability query failed", nil)
		return
	}
	if reader, ok := s.ops.(interface {
		WithArchivedRejections(context.Context, redisstream.RuntimeSnapshot) redisstream.RuntimeSnapshot
	}); ok {
		snapshot = reader.WithArchivedRejections(r.Context(), snapshot)
	}
	aliasOverrides, _ := s.accountAliasOverrides(r.Context())
	if len(aliasOverrides) > 0 && len(snapshot.Gateways) > 0 {
		snapshot.Gateways = append([]redisstream.GatewayRuntimeStatus(nil), snapshot.Gateways...)
		for index := range snapshot.Gateways {
			if alias := strings.TrimSpace(aliasOverrides[snapshot.Gateways[index].AccountID]); alias != "" {
				snapshot.Gateways[index].Alias = alias
			}
		}
	}
	futuresAccounts := []futures.TerminalAccount{}
	futuresError := ""
	if s.cfg.Service.Environment == config.EnvironmentTest && s.cfg.FuturesTerminal.ManifestFile != "" {
		if reader, ok := s.futuresTerminal.(interface {
			Heartbeats(context.Context) []futures.TerminalAccount
		}); ok {
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			futuresAccounts = reader.Heartbeats(ctx)
			cancel()
			for i := range futuresAccounts {
				if alias := strings.TrimSpace(aliasOverrides[futuresAccounts[i].AccountID]); alias != "" {
					futuresAccounts[i].Alias = alias
				}
			}
		} else {
			futuresError = "observation_reader_unavailable"
		}
	}
	httpx.WriteOK(w, r, http.StatusOK, struct {
		redisstream.RuntimeSnapshot
		FuturesAccounts []futures.TerminalAccount `json:"futures_accounts"`
		FuturesError    string                    `json:"futures_error,omitempty"`
	}{snapshot, futuresAccounts, futuresError})
}

type credentialRotateRequest struct {
	AccountID       string `json:"account_id"`
	Operator        string `json:"operator"`
	ConfirmAccount  string `json:"confirm_account,omitempty"`
	BrokerLoginUser string `json:"broker_login_user"`
	BrokerPassword  string `json:"broker_password"`
	DynamicPassword string `json:"dynamic_password"`
}

type credentialDisableRequest struct {
	AccountID      string `json:"account_id"`
	Operator       string `json:"operator"`
	ConfirmAccount string `json:"confirm_account"`
}

func (s *Server) handleCredentialAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if !s.authorizeCredentialAdmin(w, r) {
		return
	}
	accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
	if !s.credentialAccountAllowed(accountID) {
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "managed credential account not found", nil)
		return
	}
	status, err := s.credentialAdmin.Status(r.Context(), accountID, true)
	if err != nil {
		s.logger.Warn("credential_admin_status_failed", "account_id", accountID, "error", err)
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "credential status query failed", nil)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"status":                        status,
		"write_enabled":                 true,
		"restart_required_after_change": true,
	})
}

func (s *Server) handleCredentialRotate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if !s.authorizeCredentialAdmin(w, r) {
		return
	}
	defer r.Body.Close()
	var request credentialRotateRequest
	if err := decodeCredentialAdminRequest(w, r, &request); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid credential rotation body", nil)
		return
	}
	request.AccountID = strings.TrimSpace(request.AccountID)
	if !s.credentialAccountAllowed(request.AccountID) {
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "managed credential account not found", nil)
		return
	}
	if s.cfg.Service.Environment == config.EnvironmentProduction && strings.TrimSpace(request.ConfirmAccount) != request.AccountID {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "production credential rotation requires exact account confirmation", nil)
		return
	}
	if strings.TrimSpace(request.Operator) == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "credential operator is required", nil)
		return
	}
	plaintext := credentials.BrokerCredentials{
		BrokerLoginUser: request.BrokerLoginUser,
		BrokerPassword:  request.BrokerPassword,
		DynamicPassword: request.DynamicPassword,
	}
	if err := credentials.ValidateBrokerCredentials(plaintext); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "broker login user and password are required", nil)
		return
	}
	result, err := s.credentialAdmin.Rotate(r.Context(), request.AccountID, request.Operator, plaintext)
	plaintext = credentials.BrokerCredentials{}
	request.BrokerLoginUser = ""
	request.BrokerPassword = ""
	request.DynamicPassword = ""
	if err != nil {
		s.logger.Error("credential_admin_rotate_failed", "account_id", request.AccountID, "error", err)
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "credential rotation failed; inspect credential audit", nil)
		return
	}
	httpx.WriteOK(w, r, http.StatusCreated, map[string]any{"rotation": result})
}

func (s *Server) handleCredentialDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if !s.authorizeCredentialAdmin(w, r) {
		return
	}
	defer r.Body.Close()
	var request credentialDisableRequest
	if err := decodeCredentialAdminRequest(w, r, &request); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid credential disable body", nil)
		return
	}
	request.AccountID = strings.TrimSpace(request.AccountID)
	if !s.credentialAccountAllowed(request.AccountID) {
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "managed credential account not found", nil)
		return
	}
	if strings.TrimSpace(request.ConfirmAccount) != request.AccountID {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "credential disable requires exact account confirmation", nil)
		return
	}
	if strings.TrimSpace(request.Operator) == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "credential operator is required", nil)
		return
	}
	result, err := s.credentialAdmin.Disable(r.Context(), request.AccountID, request.Operator)
	if err != nil {
		s.logger.Error("credential_admin_disable_failed", "account_id", request.AccountID, "error", err)
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "credential disable failed; inspect credential audit", nil)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"disable": result})
}

func (s *Server) authorizeCredentialAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !s.cfg.Operations.CredentialAdminEnabled || s.credentialAdmin == nil || len(s.credentialToken) < 32 {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "credential administration is disabled", nil)
		return false
	}
	authorization := r.Header.Get("Authorization")
	if !strings.HasPrefix(authorization, "Bearer ") {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "credential administrator authorization failed", nil)
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(authorization, "Bearer "))
	if len(provided) != len(s.credentialToken) || subtle.ConstantTimeCompare([]byte(provided), []byte(s.credentialToken)) != 1 {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "credential administrator authorization failed", nil)
		return false
	}
	if s.cfg.AccountProfile() != "" && !s.profileSenderReady(r.Context()) {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "credential store profile not verified", nil)
		return false
	}
	return true
}

func (s *Server) credentialAccountAllowed(accountID string) bool {
	account, ok := s.cfg.AccountRoute(strings.TrimSpace(accountID))
	return ok && strings.TrimSpace(account.BrokerID) == "huaxin"
}

func decodeCredentialAdminRequest(w http.ResponseWriter, r *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New("credential request contains trailing data")
	}
	return nil
}

func (s *Server) handleDeadLetters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.ops == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "runtime observability is unavailable", nil)
		return
	}
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page_size")))
	result, err := s.ops.ListDeadLetters(r.Context(), ledger.DeadLetterQuery{
		AccountID: r.URL.Query().Get("account_id"),
		Status:    r.URL.Query().Get("status"),
		Page:      page,
		PageSize:  pageSize,
	})
	if err != nil {
		s.writeOperationsError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleDeadLetterReview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if s.ops == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "runtime observability is unavailable", nil)
		return
	}
	if !s.ops.ActionsWriteEnabled() {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "operations actions write is disabled", nil)
		return
	}
	defer r.Body.Close()
	var request DeadLetterReviewRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid dead letter review body", err.Error())
		return
	}
	review, err := s.ops.AddDeadLetterReview(r.Context(), ledger.DeadLetterReview{
		StreamKey: request.StreamKey,
		StreamID:  request.StreamID,
		Status:    request.Status,
		Operator:  request.Operator,
		Note:      request.Note,
	})
	if err != nil {
		s.writeOperationsError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusCreated, map[string]any{"review": review})
}

func (s *Server) handleDeadLetterReviews(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.ops == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "runtime observability is unavailable", nil)
		return
	}
	reviews, err := s.ops.ListDeadLetterReviews(
		r.Context(),
		r.URL.Query().Get("stream_key"),
		r.URL.Query().Get("stream_id"),
	)
	if err != nil {
		s.writeOperationsError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"reviews": reviews,
		"count":   len(reviews),
	})
}

func (s *Server) writeOperationsError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ledger.ErrInvalidLedgerInput):
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid operations request", err.Error())
	case errors.Is(err, ledger.ErrDeadLetterNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "dead letter not found", err.Error())
	default:
		s.logger.Warn("operations_request_failed", "error", err)
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "operations request failed", nil)
	}
}

func (s *Server) handleSettlementSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if s.orders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "order service is unavailable", nil)
		return
	}

	defer r.Body.Close()
	var req SettlementSnapshotRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid settlement snapshot body", err.Error())
		return
	}
	if s.settles == nil && (!req.DryRun || strings.TrimSpace(req.InputSnapshotType) != "") {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "settlement store is unavailable", nil)
		return
	}

	result, err := s.buildSettlementSnapshot(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid settlement snapshot request", err.Error())
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, result)
}

func (s *Server) handleReconciliationBreaks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.settles == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "settlement store is unavailable", nil)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	breaks, err := s.settles.ListReconciliationBreaks(r.Context(), ledger.ReconciliationBreakQuery{
		RunID:     r.URL.Query().Get("run_id"),
		AccountID: r.URL.Query().Get("account_id"),
		Status:    r.URL.Query().Get("status"),
		Limit:     limit,
	})
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "reconciliation break query failed", nil)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"breaks": breaks})
}

func (s *Server) buildSettlementSnapshot(ctx context.Context, req SettlementSnapshotRequest) (SettlementSnapshotResult, error) {
	tradeDate, err := normalizeAPIDate(firstNonEmpty(req.TradeDate, timeutil.Now().Format("2006-01-02")))
	if err != nil {
		return SettlementSnapshotResult{}, err
	}
	snapshotType := firstNonEmpty(req.SnapshotType, "close")
	switch snapshotType {
	case "intraday", "open", "broker_close", "close", "reconcile":
	default:
		return SettlementSnapshotResult{}, fmt.Errorf("snapshot_type must be intraday, open, broker_close, close, or reconcile")
	}
	inputSnapshotType := strings.TrimSpace(req.InputSnapshotType)
	if inputSnapshotType != "" {
		switch inputSnapshotType {
		case "intraday", "open", "broker_close", "close", "reconcile":
		default:
			return SettlementSnapshotResult{}, fmt.Errorf("input_snapshot_type must be intraday, open, broker_close, close, or reconcile")
		}
		if inputSnapshotType == snapshotType {
			return SettlementSnapshotResult{}, fmt.Errorf("input_snapshot_type must differ from snapshot_type")
		}
	}
	source := firstNonEmpty(req.Source, "post_close_settlement")
	accountIDs := settlementAccountIDs(req.AccountIDs, s.cfg.Accounts)
	if len(accountIDs) == 0 {
		return SettlementSnapshotResult{}, fmt.Errorf("account_ids is required when no enabled accounts are configured")
	}
	runID := firstNonEmpty(req.RunID, fmt.Sprintf("%s-%s", source, strings.ReplaceAll(tradeDate, "-", "")))
	startedAt := timeutil.Now()
	capturedAt := startedAt
	if value := strings.TrimSpace(req.CapturedAt); value != "" {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return SettlementSnapshotResult{}, fmt.Errorf("captured_at must be RFC3339 with timezone: %w", err)
		}
		capturedAt = timeutil.InBusinessLocation(parsed)
		if capturedAt.Format("2006-01-02") != tradeDate {
			return SettlementSnapshotResult{}, fmt.Errorf("captured_at date must match trade_date")
		}
	}
	if req.SnapshotOnly && strings.TrimSpace(req.CapturedAt) == "" {
		return SettlementSnapshotResult{}, fmt.Errorf("snapshot_only requires captured_at")
	}
	captureOnly := req.SnapshotOnly || snapshotType == "broker_close"
	result := SettlementSnapshotResult{
		RunID:             runID,
		TradeDate:         tradeDate,
		SnapshotType:      snapshotType,
		Source:            source,
		Status:            "completed",
		DryRun:            req.DryRun,
		InputSnapshotType: inputSnapshotType,
		SnapshotOnly:      captureOnly,
		Accounts:          make([]SettlementSnapshotAccountResult, 0, len(accountIDs)),
		Errors:            []string{},
		StartedAt:         timeutil.FormatRFC3339Nano(startedAt),
		CapturedAt:        timeutil.FormatRFC3339Nano(capturedAt),
	}

	accountResults := make([]SettlementSnapshotAccountResult, len(accountIDs))
	jobs := make(chan int)
	workerCount := min(settlementAccountConcurrency, len(accountIDs))
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for index := range jobs {
				accountResults[index] = s.buildAccountSettlementSnapshot(ctx, accountIDs[index], tradeDate, snapshotType, inputSnapshotType, source, runID, req.DryRun, captureOnly, capturedAt, startedAt)
			}
		}()
	}
	for index := range accountIDs {
		jobs <- index
	}
	close(jobs)
	workers.Wait()

	for _, accountResult := range accountResults {
		result.Accounts = append(result.Accounts, accountResult)
		result.AssetSnapshots += boolAsInt(accountResult.AssetSnapshotWritten)
		result.PositionSnapshots += accountResult.PositionSnapshotsWritten
		result.OrdersCount += accountResult.OrdersCount
		result.FillsCount += accountResult.FillsCount
		result.NonTerminalOrders += accountResult.NonTerminalOrders
		result.DayEndExpiredOrders += accountResult.DayEndExpiredOrders
		result.ReconciliationInputs += accountResult.ReconciliationInputs
		result.ReconciliationBreaks += accountResult.ReconciliationBreaks
		if len(accountResult.Errors) > 0 {
			result.AccountErrors++
			result.Warnings = append(result.Warnings, accountWarnings(accountResult)...)
		}
	}

	result.CompletedAt = timeutil.FormatRFC3339Nano(timeutil.Now())
	if !req.DryRun && !captureOnly {
		run, err := s.settles.UpsertReconciliationRun(ctx, ledger.ReconciliationRun{
			RunID:        runID,
			TradeDate:    tradeDate,
			Status:       reconciliationStatus(result.Status),
			Source:       source,
			StartedAt:    startedAt,
			CompletedAt:  timeutil.Now(),
			Summary:      result.summary(),
			ErrorMessage: firstErrorSummary(result.Errors),
		})
		if err != nil {
			result.Status = "failed"
			result.Errors = append(result.Errors, fmt.Sprintf("reconciliation run: %v", err))
		} else {
			result.ReconciliationRun = &run
			for _, accountResult := range result.Accounts {
				for _, input := range accountResult.inputs {
					if err := s.settles.UpsertReconciliationInput(ctx, input); err != nil {
						result.Status = "failed"
						result.Errors = append(result.Errors, fmt.Sprintf("reconciliation input %s/%s: %v", input.Source, input.InputType, err))
					}
				}
				for _, item := range accountResult.breaks {
					if err := s.settles.UpsertReconciliationBreak(ctx, item); err != nil {
						result.Status = "failed"
						result.Errors = append(result.Errors, fmt.Sprintf("reconciliation break %s/%s: %v", item.BreakType, item.ObjectID, err))
					}
				}
				if err := s.resolveSupersededReconciliationBreaks(ctx, runID, accountResult.AccountID, accountResult.breaks); err != nil {
					result.Status = "failed"
					result.Errors = append(result.Errors, fmt.Sprintf("resolve reconciliation breaks %s: %v", accountResult.AccountID, err))
				}
			}
			if result.Status == "failed" {
				run, err := s.settles.UpsertReconciliationRun(ctx, ledger.ReconciliationRun{
					RunID:        runID,
					TradeDate:    tradeDate,
					Status:       "failed",
					Source:       source,
					StartedAt:    startedAt,
					CompletedAt:  timeutil.Now(),
					Summary:      result.summary(),
					ErrorMessage: firstErrorSummary(result.Errors),
				})
				if err == nil {
					result.ReconciliationRun = &run
				}
			}
		}
	}
	return result, nil
}

func (s *Server) resolveSupersededReconciliationBreaks(ctx context.Context, runID string, accountID string, current []ledger.ReconciliationBreak) error {
	openBreaks, err := s.settles.ListReconciliationBreaks(ctx, ledger.ReconciliationBreakQuery{
		RunID:     runID,
		AccountID: accountID,
		Status:    "open",
		Limit:     1000,
	})
	if err != nil {
		return err
	}
	currentKeys := make(map[string]struct{}, len(current))
	for _, item := range current {
		currentKeys[reconciliationBreakKey(item)] = struct{}{}
	}
	resolvedAt := timeutil.Now()
	for _, item := range openBreaks {
		if item.Status != "open" {
			continue
		}
		if _, exists := currentKeys[reconciliationBreakKey(item)]; exists {
			continue
		}
		item.Status = "resolved"
		item.ResolvedAt = resolvedAt
		item.InternalPayload = cloneMap(item.InternalPayload)
		item.InternalPayload["resolution_source"] = "successful_settlement_rerun"
		item.InternalPayload["resolved_at"] = timeutil.FormatRFC3339Nano(resolvedAt)
		if err := s.settles.UpsertReconciliationBreak(ctx, item); err != nil {
			return err
		}
	}
	return nil
}

func reconciliationBreakKey(item ledger.ReconciliationBreak) string {
	return strings.Join([]string{item.RunID, item.AccountID, item.BreakType, item.ObjectType, item.ObjectID}, "\x00")
}

func (s *Server) buildAccountSettlementSnapshot(ctx context.Context, accountID string, tradeDate string, snapshotType string, inputSnapshotType string, source string, runID string, dryRun bool, snapshotOnly bool, capturedAt time.Time, rawWindowStart time.Time) SettlementSnapshotAccountResult {
	out := SettlementSnapshotAccountResult{AccountID: accountID, Breaks: []ledger.ReconciliationBreak{}}
	assetResult := orderflow.GetAssetResult{}
	positionResult := orderflow.ListPositionsResult{}
	valuationSource := "broker_raw"
	valuationTradeDate := tradeDate
	accountCapturedAt := capturedAt
	var err error
	if inputSnapshotType != "" {
		assetResult.Asset, err = s.settles.GetAssetSnapshot(ctx, accountID, tradeDate, inputSnapshotType)
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s asset: %v", inputSnapshotType, err))
		} else if inputSnapshotType == "broker_close" && assetResult.Asset.UpdatedAt.IsZero() {
			out.Errors = append(out.Errors, "broker_close asset observation time is missing")
		} else if !assetResult.Asset.UpdatedAt.IsZero() {
			accountCapturedAt = assetResult.Asset.UpdatedAt
		}
		positionResult, err = s.listAllSettlementPositions(ctx, trading.PositionQuery{AccountID: accountID, TradeDate: tradeDate, SnapshotType: inputSnapshotType, History: true})
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s positions: %v", inputSnapshotType, err))
		}
		positionResult.Count = len(positionResult.Positions)
		if !snapshotOnly && len(positionResult.Positions) == 0 && assetResult.Asset.MarketValue > 0 {
			out.Errors = append(out.Errors, fmt.Sprintf("%s positions are missing for reported market value %.6f", inputSnapshotType, assetResult.Asset.MarketValue))
		}
	} else {
		assetResult, err = s.orders.GetAsset(ctx, accountID)
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("asset: %v", err))
		}
		positionResult, err = s.listAllSettlementPositions(ctx, trading.PositionQuery{AccountID: accountID})
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("positions: %v", err))
		}
	}
	brokerAsset := assetResult.Asset
	brokerPositions := append([]trading.Position(nil), positionResult.Positions...)
	ordersResult := orderflow.ListOrdersResult{}
	fillsResult := orderflow.ListFillsResult{}
	var fillsErr error
	if !snapshotOnly {
		ordersResult, err = s.listAllSettlementOrders(ctx, accountID, tradeDate)
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("orders: %v", err))
		}
		fillsResult, fillsErr = s.listAllSettlementFills(ctx, accountID, tradeDate)
		if fillsErr != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("fills: %v", fillsErr))
		}
	}
	if len(positionResult.Positions) > 0 && !snapshotOnly {
		enrichmentCtx, cancel := context.WithTimeout(ctx, settlementValuationTimeout)
		clearPositionValuations(positionResult.Positions)
		if snapshotType == "open" {
			previous, previousErr := s.previousTradingDate(enrichmentCtx, tradeDate)
			if previousErr != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("open valuation date: %v", previousErr))
			} else {
				valuationSource = "meridian_1d_previous_close"
				valuationTradeDate = previous
				quotes := s.historicalPositionMarketQuotes(enrichmentCtx, positionSecurityIDs(positionResult.Positions), previous)
				applyPositionCloseValuations(positionResult.Positions, quotes)
			}
		} else {
			valuationSource = "meridian_level1_last"
			if tradeDate != timeutil.Now().Format("2006-01-02") {
				valuationSource = "meridian_1d_close"
			}
			// Settlement already has the full fill ledger. Per-security UI cost
			// queries must not consume the budget needed to value the snapshot.
			quotes := s.positionMarketQuotes(enrichmentCtx, positionResult.Positions, tradeDate)
			applySettlementPositionQuotes(positionResult.Positions, fillsResult.Fills, quotes)
		}
		cancel()
		missing := missingPositionValuations(positionResult.Positions)
		strictValuation := snapshotType == "open" || (snapshotType == "close" && inputSnapshotType != "")
		if strictValuation && len(missing) > 0 {
			preview := missing
			if len(preview) > 10 {
				preview = preview[:10]
			}
			out.Errors = append(out.Errors, fmt.Sprintf("%s market valuation missing for %d positions: %s", snapshotType, len(missing), strings.Join(preview, ",")))
		}
		if len(missing) == 0 {
			assetResult.Asset = applyPositionTotalsToAsset(assetResult.Asset, summarizePositionAssetTotals(positionResult.Positions))
		}
	} else if !snapshotOnly && (snapshotType == "open" || snapshotType == "close") {
		assetResult.Asset = applyPositionTotalsToAsset(assetResult.Asset, assetPositionTotals{})
	}
	reverseRepoSource := "not_applied"
	if !snapshotOnly {
		if snapshotType == "close" && inputSnapshotType == "broker_close" && fillsErr == nil {
			assetResult.Asset = applyReverseRepoReceivableToAsset(assetResult.Asset, relayperformance.ReverseRepoPrincipalFromFillsAsOf(fillsResult.Fills, accountCapturedAt))
			reverseRepoSource = "ordinary_fill_ledger"
		}
	}
	if strings.TrimSpace(assetResult.Asset.AccountID) != "" {
		asset := assetResult.Asset
		out.Asset = &asset
	}
	out.PositionsCount = len(positionResult.Positions)
	out.OrdersCount = len(ordersResult.Orders)
	out.FillsCount = len(fillsResult.Fills)
	for _, order := range ordersResult.Orders {
		if !order.IsTerminal && !order.Status.Terminal() {
			if settlementDayOrderExpired(order, tradeDate, accountCapturedAt, snapshotType) {
				out.DayEndExpiredOrders++
				if len(out.DayEndExpiredOrderIDs) < 20 {
					out.DayEndExpiredOrderIDs = append(out.DayEndExpiredOrderIDs, order.GatewayOrderID)
				}
				continue
			}
			out.NonTerminalOrders++
			if len(out.NonTerminalOrderIDs) < 20 {
				out.NonTerminalOrderIDs = append(out.NonTerminalOrderIDs, order.GatewayOrderID)
			}
		}
	}

	rawBase := map[string]any{
		"run_id":              runID,
		"trade_date":          tradeDate,
		"snapshot_type":       snapshotType,
		"input_snapshot_type": inputSnapshotType,
		"source":              source,
		"valuation": map[string]any{
			"source":     valuationSource,
			"trade_date": valuationTradeDate,
		},
		"reverse_repo": map[string]any{
			"principal_receivable": assetResult.Asset.ReverseRepoReceivable,
			"source":               reverseRepoSource,
			"cash_observed_at":     assetResult.Asset.UpdatedAt,
		},
	}
	rawSummary := []ledger.RawStreamSummaryBucket{}
	if s.settles != nil && !snapshotOnly {
		rawSummary, err = s.settles.RawStreamSummary(ctx, accountID, rawWindowStart, timeutil.Now())
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("raw stream summary: %v", err))
		}
	}

	if !snapshotOnly {
		out.inputs = append(out.inputs,
			reconciliationInput(runID, source, accountID, "relay_ledger_summary", accountCapturedAt, relayLedgerSummaryPayload(accountID, tradeDate, assetResult.Asset, positionResult.Positions, ordersResult.Orders, fillsResult.Fills, out, rawBase)),
			reconciliationInput(runID, source, accountID, "pnl_input_summary", accountCapturedAt, pnlInputSummaryPayload(assetResult.Asset, positionResult.Positions, fillsResult.Fills)),
			reconciliationInput(runID, source, accountID, "redis_raw_summary", accountCapturedAt, map[string]any{
				"account_id": accountID,
				"trade_date": tradeDate,
				"window": map[string]any{
					"start": timeutil.FormatRFC3339Nano(rawWindowStart),
					"end":   timeutil.FormatRFC3339Nano(timeutil.Now()),
				},
				"buckets": rawSummary,
			}),
			reconciliationInput(runID, source, accountID, "counter_query_summary", accountCapturedAt, map[string]any{
				"account_id": accountID,
				"trade_date": tradeDate,
				"errors":     out.Errors,
				"queries": map[string]any{
					"asset_ok":     assetResult.Asset.AccountID != "",
					"positions_ok": positionResult.Positions != nil,
					"orders_ok":    ordersResult.Orders != nil,
					"fills_ok":     fillsResult.Fills != nil,
				},
			}),
		)

		for _, errText := range out.Errors {
			out.breaks = append(out.breaks, reconciliationBreak(runID, accountID, "account_refresh_failed", "critical", "account", accountID, map[string]any{"error": errText}, nil, "settlement account query or raw summary failed"))
		}
		for _, order := range ordersResult.Orders {
			if !order.IsTerminal && !order.Status.Terminal() {
				if settlementDayOrderExpired(order, tradeDate, accountCapturedAt, snapshotType) {
					item := reconciliationBreak(runID, accountID, "non_terminal_order", "info", "order", order.GatewayOrderID, dayEndExpiryPayload(order), nil, "queued A-share day order expired at trading-day close without a final broker callback")
					item.Status = "resolved"
					item.ResolvedAt = timeutil.AShareTradingDayClose(tradeDate)
					out.breaks = append(out.breaks, item)
					continue
				}
				out.breaks = append(out.breaks, reconciliationBreak(runID, accountID, "non_terminal_order", "warning", "order", order.GatewayOrderID, orderBreakPayload(order), nil, "order is not terminal at settlement"))
			}
		}
		out.breaks = append(out.breaks, orderFillQuantityBreaks(runID, accountID, ordersResult.Orders, fillsResult.Fills)...)
	}

	if len(out.Errors) == 0 && !dryRun {
		assetRaw := cloneMap(rawBase)
		assetRaw["asset"] = assetResult.Asset
		assetRaw["broker_asset"] = brokerAsset
		if err := s.settles.UpsertAssetSnapshotForDate(ctx, assetResult.Asset, tradeDate, snapshotType, source, assetRaw, accountCapturedAt); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("asset snapshot: %v", err))
			out.breaks = append(out.breaks, reconciliationBreak(runID, accountID, "asset_snapshot_missing", "critical", "asset", accountID, map[string]any{"error": err.Error(), "snapshot_type": snapshotType}, assetRaw, fmt.Sprintf("asset %s snapshot was not written", snapshotType)))
		} else {
			out.AssetSnapshotWritten = true
		}
		for index, position := range positionResult.Positions {
			position.TradeDate = tradeDate
			position.SnapshotType = snapshotType
			positionRaw := cloneMap(rawBase)
			positionRaw["position"] = position
			if index < len(brokerPositions) {
				positionRaw["broker_position"] = brokerPositions[index]
			}
			if err := s.settles.UpsertPositionSnapshotWithType(ctx, position, snapshotType, source, positionRaw, accountCapturedAt); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("position snapshot %s/%s.%s: %v", snapshotType, position.Symbol, position.Exchange, err))
				out.breaks = append(out.breaks, reconciliationBreak(runID, accountID, "position_snapshot_missing", "critical", "position", fmt.Sprintf("%s.%s", position.Symbol, position.Exchange), map[string]any{"error": err.Error(), "snapshot_type": snapshotType}, positionRaw, fmt.Sprintf("position %s snapshot was not written", snapshotType)))
				continue
			}
			out.PositionSnapshotsWritten++
		}
		if len(out.Errors) == 0 {
			if _, err := s.settles.PrunePositionSnapshots(ctx, accountID, tradeDate, snapshotType, positionResult.Positions); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("position snapshot prune %s: %v", snapshotType, err))
			}
		}
	}

	out.ReconciliationInputs = len(out.inputs)
	out.ReconciliationBreaks = openReconciliationBreakCount(out.breaks)
	out.Breaks = append(out.Breaks, out.breaks...)
	return out
}

func settlementBuyCosts(fills []trading.Fill) map[string]positionFillCost {
	costs := make(map[string]positionFillCost)
	for _, fill := range fills {
		if (fill.TradeSide != trading.TradeSideBuy && fill.TradeSide != trading.TradeSidePurchase) || fill.Qty <= 0 || fill.Price <= 0 {
			continue
		}
		id := securityID(fill.Symbol, string(fill.Exchange))
		cost := costs[id]
		cost.qty += fill.Qty
		cost.amount += fill.Price * float64(fill.Qty)
		costs[id] = cost
	}
	return costs
}

func (s *Server) listAllSettlementPositions(ctx context.Context, query trading.PositionQuery) (orderflow.ListPositionsResult, error) {
	query.Limit = settlementPageLimit
	combined := orderflow.ListPositionsResult{Query: query, Positions: []trading.Position{}}
	seen := map[string]bool{}
	for {
		var rows []trading.Position
		var next string
		if query.History {
			positions, err := s.settles.ListPositionSnapshots(ctx, query)
			if err != nil {
				return combined, err
			}
			rows = positions
			if len(rows) == query.Limit {
				offset, _ := strconv.Atoi(query.Cursor)
				next = strconv.Itoa(offset + query.Limit)
			}
		} else {
			result, err := s.orders.ListPositions(ctx, query)
			if err != nil {
				return combined, err
			}
			rows, next = result.Positions, result.NextCursor
		}
		for _, position := range rows {
			key := position.Symbol + "." + string(position.Exchange)
			if seen[key] {
				return combined, fmt.Errorf("settlement positions changed or duplicated at %s", key)
			}
			seen[key] = true
			combined.Positions = append(combined.Positions, position)
		}
		combined.Count = len(combined.Positions)
		if combined.Count > ledger.PositionBaselineMaxRows {
			return combined, fmt.Errorf("settlement positions exceeded %d rows", ledger.PositionBaselineMaxRows)
		}
		if next == "" {
			return combined, nil
		}
		if next == query.Cursor {
			return combined, fmt.Errorf("settlement position cursor did not advance")
		}
		query.Cursor = next
	}
}

func (s *Server) listAllSettlementOrders(ctx context.Context, accountID string, tradeDate string) (orderflow.ListOrdersResult, error) {
	query := trading.OrderQuery{AccountID: accountID, TradeDate: tradeDate, History: true, Limit: settlementPageLimit}
	combined := orderflow.ListOrdersResult{Query: query}
	for {
		result, err := s.orders.ListOrders(ctx, query)
		if err != nil {
			return combined, err
		}
		combined.Orders = append(combined.Orders, result.Orders...)
		combined.Count = len(combined.Orders)
		if result.NextCursor == "" {
			return combined, nil
		}
		if len(combined.Orders) >= settlementMaxRows {
			return combined, fmt.Errorf("settlement order query exceeded %d rows", settlementMaxRows)
		}
		query.Cursor = result.NextCursor
	}
}

func (s *Server) listAllSettlementFills(ctx context.Context, accountID string, tradeDate string) (orderflow.ListFillsResult, error) {
	query := trading.FillQuery{AccountID: accountID, TradeDate: tradeDate, History: true, Limit: settlementPageLimit}
	combined := orderflow.ListFillsResult{Query: query}
	for {
		result, err := s.orders.ListFills(ctx, query)
		if err != nil {
			return combined, err
		}
		combined.Fills = append(combined.Fills, result.Fills...)
		combined.Count = len(combined.Fills)
		if result.NextCursor == "" {
			return combined, nil
		}
		if len(combined.Fills) >= settlementMaxRows {
			return combined, fmt.Errorf("settlement fill query exceeded %d rows", settlementMaxRows)
		}
		query.Cursor = result.NextCursor
	}
}

func reconciliationInput(runID string, source string, accountID string, inputType string, capturedAt time.Time, payload map[string]any) ledger.ReconciliationInput {
	return ledger.ReconciliationInput{
		RunID:      runID,
		Source:     source,
		InputType:  accountID + ":" + inputType,
		Payload:    payload,
		CapturedAt: capturedAt,
	}
}

func reconciliationBreak(runID string, accountID string, breakType string, severity string, objectType string, objectID string, internalPayload map[string]any, externalPayload map[string]any, description string) ledger.ReconciliationBreak {
	return ledger.ReconciliationBreak{
		RunID:           runID,
		AccountID:       accountID,
		BreakType:       breakType,
		Severity:        severity,
		Status:          "open",
		ObjectType:      objectType,
		ObjectID:        objectID,
		InternalPayload: internalPayload,
		ExternalPayload: externalPayload,
		Description:     description,
	}
}

func relayLedgerSummaryPayload(accountID string, tradeDate string, asset trading.Asset, positions []trading.Position, orders []trading.Order, fills []trading.Fill, result SettlementSnapshotAccountResult, rawBase map[string]any) map[string]any {
	payload := cloneMap(rawBase)
	payload["account_id"] = accountID
	payload["trade_date"] = tradeDate
	payload["asset"] = map[string]any{
		"account_id":              asset.AccountID,
		"net_asset":               asset.NetAsset,
		"cash_available":          asset.CashAvailable,
		"market_value":            asset.MarketValue,
		"reverse_repo_receivable": asset.ReverseRepoReceivable,
	}
	payload["counts"] = map[string]any{
		"positions":              len(positions),
		"orders":                 len(orders),
		"fills":                  len(fills),
		"non_terminal_orders":    result.NonTerminalOrders,
		"day_end_expired_orders": result.DayEndExpiredOrders,
	}
	payload["non_terminal_order_ids"] = result.NonTerminalOrderIDs
	payload["day_end_expired_order_ids"] = result.DayEndExpiredOrderIDs
	return payload
}

func pnlInputSummaryPayload(asset trading.Asset, positions []trading.Position, fills []trading.Fill) map[string]any {
	var positionMarketValue float64
	for _, position := range positions {
		positionMarketValue += position.MarketValue
	}
	var dayUnrealizedPnL float64
	for _, position := range positions {
		dayUnrealizedPnL += position.DayUnrealizedPnL
	}
	var buyAmount float64
	var sellAmount float64
	var feeTotal float64
	for _, fill := range fills {
		amount := fill.Price * float64(fill.Qty)
		feeTotal += fill.Fee
		switch fill.TradeSide {
		case trading.TradeSideBuy, trading.TradeSidePurchase:
			buyAmount += amount
		case trading.TradeSideSell, trading.TradeSideRedemption:
			sellAmount += amount
		}
	}
	return map[string]any{
		"asset": map[string]any{
			"net_asset":               asset.NetAsset,
			"cash_available":          asset.CashAvailable,
			"market_value":            asset.MarketValue,
			"reverse_repo_receivable": asset.ReverseRepoReceivable,
			"day_profit":              asset.DayProfit,
			"position_profit":         asset.PositionProfit,
			"close_profit":            asset.CloseProfit,
		},
		"positions": map[string]any{
			"count":              len(positions),
			"market_value":       positionMarketValue,
			"day_unrealized_pnl": dayUnrealizedPnL,
		},
		"fills": map[string]any{
			"count":       len(fills),
			"buy_amount":  buyAmount,
			"sell_amount": sellAmount,
			"fee_total":   feeTotal,
		},
	}
}

func orderFillQuantityBreaks(runID string, accountID string, orders []trading.Order, fills []trading.Fill) []ledger.ReconciliationBreak {
	fillQtyByOrder := make(map[string]int64)
	for _, fill := range fills {
		fillQtyByOrder[fill.GatewayOrderID] += fill.Qty
	}
	out := make([]ledger.ReconciliationBreak, 0)
	for _, order := range orders {
		if order.TradeSide == trading.TradeSidePurchase || order.TradeSide == trading.TradeSideRedemption {
			continue
		}
		if order.CumFilledQty == 0 {
			continue
		}
		fillQty := fillQtyByOrder[order.GatewayOrderID]
		if fillQty == order.CumFilledQty {
			continue
		}
		out = append(out, reconciliationBreak(runID, accountID, "order_fill_qty_mismatch", "warning", "order", order.GatewayOrderID, orderBreakPayload(order), map[string]any{"fill_qty": fillQty}, "order cum_filled_qty does not match summed fill qty"))
	}
	return out
}

func orderBreakPayload(order trading.Order) map[string]any {
	return map[string]any{
		"gateway_order_id": order.GatewayOrderID,
		"status":           order.Status,
		"gateway_status":   order.GatewayStatus,
		"is_terminal":      order.IsTerminal,
		"order_qty":        order.OrderQty,
		"cum_filled_qty":   order.CumFilledQty,
		"leaves_qty":       order.LeavesQty,
	}
}

func dayEndExpiryPayload(order trading.Order) map[string]any {
	payload := orderBreakPayload(order)
	payload["adapter_status_name"] = order.AdapterStatusName
	payload["business_type"] = order.BusinessType
	payload["effective_status"] = trading.OrderStatusCancelled
	payload["raw_status_preserved"] = true
	payload["terminal_time_basis"] = "A_share_trading_day_close"
	return payload
}

func settlementDayOrderExpired(order trading.Order, tradeDate string, observedAt time.Time, snapshotType string) bool {
	closeAt := timeutil.AShareTradingDayClose(tradeDate)
	return snapshotType == "close" && !closeAt.IsZero() && !observedAt.Before(closeAt) && trading.IsQueuedDayOrderExpiryCandidate(order)
}

func openReconciliationBreakCount(items []ledger.ReconciliationBreak) int {
	count := 0
	for _, item := range items {
		if item.Status == "" || item.Status == "open" {
			count++
		}
	}
	return count
}

func (s *Server) writeOrderError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ledger.ErrCurrentBaselineStale), errors.Is(err, ledger.ErrOrderCondition):
		httpx.WriteError(w, r, http.StatusConflict, "ORDER_CONDITION_FAILED", err.Error(), nil)
	case errors.Is(err, ledger.ErrSecuritiesCommandConflict):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeIdempotencyConflict, "different original intent", nil)
	case errors.Is(err, trading.ErrInvalidSchema):
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid order request", err.Error())
	case errors.Is(err, ledger.ErrInvalidLedgerInput):
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid ledger request", err.Error())
	case errors.Is(err, ledger.ErrAssetNotFound):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeAssetNotReady, "asset snapshot is not ready", err.Error())
	case errors.Is(err, ledger.ErrOrderNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "order not found", err.Error())
	case errors.Is(err, orderflow.ErrRouteNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "account route not found", err.Error())
	case errors.Is(err, orderflow.ErrAccountDisabled), errors.Is(err, orderflow.ErrTradingDisabled):
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "account is not enabled for trading", err.Error())
	case errors.Is(err, orderflow.ErrMissingPublisher):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "redis command publisher is unavailable", err.Error())
	case errors.Is(err, ledger.ErrSecuritiesCommandUncertain):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "command publication is unconfirmed; reconcile the original identity and do not resend", err.Error())
	case errors.Is(err, orderflow.ErrIdempotencyConflict):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeIdempotencyConflict, "idempotency key conflicts with an existing order", err.Error())
	case errors.Is(err, orderflow.ErrDuplicateGatewayOrder):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "gateway_order_id already exists", err.Error())
	case errors.Is(err, traffic.ErrBlocked), errors.Is(err, traffic.ErrUnavailable):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, err.Error(), nil)
	case errors.Is(err, orderflow.ErrUnsupportedBusinessType):
		httpx.WriteError(w, r, http.StatusNotImplemented, httpx.CodeNotImplemented, "order business type is not supported", err.Error())
	case errors.Is(err, orderflow.ErrOrderTerminalNotCancelable), errors.Is(err, orderflow.ErrOrderWithoutLeavesNotCancelable):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "order cannot be cancelled", err.Error())
	default:
		s.logger.Error("order_request_failed", "error", err)
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "order request failed", nil)
	}
}

func parseOrderQuery(values url.Values, defaultToday bool) (trading.OrderQuery, error) {
	limit, err := parseLimit(values.Get("limit"))
	if err != nil {
		return trading.OrderQuery{}, err
	}
	history := parseBool(values.Get("history"))
	tradeDate, dateFrom, dateTo := parseDateQuery(values)
	if defaultToday && !history && tradeDate == "" && dateFrom == "" && dateTo == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	return trading.OrderQuery{
		ApplyDayEnd:     true,
		AccountID:       values.Get("account_id"),
		GatewayOrderID:  values.Get("gateway_order_id"),
		ClientOrderID:   values.Get("client_order_id"),
		OriginMessageID: values.Get("origin_message_id"),
		Symbol:          values.Get("symbol"),
		Exchange:        trading.Exchange(values.Get("exchange")),
		Status:          trading.OrderStatus(values.Get("status")),
		TradeDate:       tradeDate,
		DateFrom:        dateFrom,
		DateTo:          dateTo,
		History:         history,
		StrategyType:    values.Get("strategy_type"),
		StrategyID:      values.Get("strategy_id"),
		BasketID:        values.Get("basket_id"),
		ParentOrderID:   values.Get("parent_order_id"),
		T0OrderGroupID:  values.Get("t0_order_group_id"),
		Limit:           limit,
		Cursor:          values.Get("cursor"),
	}, nil
}

func parseOrderCancelAttemptQuery(values url.Values) (ledger.OrderCancelAttemptQuery, error) {
	limit, err := parseLimit(values.Get("limit"))
	if err != nil {
		return ledger.OrderCancelAttemptQuery{}, err
	}
	accountID := strings.TrimSpace(values.Get("account_id"))
	if accountID == "" {
		return ledger.OrderCancelAttemptQuery{}, fmt.Errorf("account_id is required")
	}
	tradeDate, dateFrom, dateTo := parseDateQuery(values)
	return ledger.OrderCancelAttemptQuery{
		AccountID:      accountID,
		TradeDate:      tradeDate,
		DateFrom:       dateFrom,
		DateTo:         dateTo,
		GatewayOrderID: values.Get("gateway_order_id"),
		Status:         values.Get("status"),
		Limit:          limit,
		Cursor:         values.Get("cursor"),
	}, nil
}

func parseFillQuery(values url.Values, defaultToday bool) (trading.FillQuery, error) {
	limit, err := parseLimit(values.Get("limit"))
	if err != nil {
		return trading.FillQuery{}, err
	}
	history := parseBool(values.Get("history"))
	tradeDate, dateFrom, dateTo := parseDateQuery(values)
	if defaultToday && !history && tradeDate == "" && dateFrom == "" && dateTo == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	return trading.FillQuery{
		AccountID:      values.Get("account_id"),
		GatewayOrderID: values.Get("gateway_order_id"),
		Symbol:         values.Get("symbol"),
		Exchange:       trading.Exchange(values.Get("exchange")),
		TradeDate:      tradeDate,
		DateFrom:       dateFrom,
		DateTo:         dateTo,
		History:        history,
		StrategyType:   values.Get("strategy_type"),
		StrategyID:     values.Get("strategy_id"),
		BasketID:       values.Get("basket_id"),
		ParentOrderID:  values.Get("parent_order_id"),
		T0OrderGroupID: values.Get("t0_order_group_id"),
		Limit:          limit,
		Cursor:         values.Get("cursor"),
	}, nil
}

func parseComponentTransferQuery(values url.Values, defaultToday bool) (trading.ComponentTransferQuery, error) {
	limit, err := parseLimit(values.Get("limit"))
	if err != nil {
		return trading.ComponentTransferQuery{}, err
	}
	history := parseBool(values.Get("history"))
	tradeDate, dateFrom, dateTo := parseDateQuery(values)
	if defaultToday && !history && tradeDate == "" && dateFrom == "" && dateTo == "" {
		tradeDate = timeutil.Now().Format("2006-01-02")
	}
	return trading.ComponentTransferQuery{
		AccountID:      values.Get("account_id"),
		GatewayOrderID: values.Get("gateway_order_id"),
		Symbol:         values.Get("symbol"),
		Exchange:       trading.Exchange(values.Get("exchange")),
		TradeDate:      tradeDate,
		DateFrom:       dateFrom,
		DateTo:         dateTo,
		History:        history,
		BasketID:       values.Get("basket_id"),
		Limit:          limit,
		Cursor:         values.Get("cursor"),
	}, nil
}

func parsePositionQuery(accountID string, values url.Values) (trading.PositionQuery, error) {
	limit, err := parseLimit(values.Get("limit"))
	if err != nil {
		return trading.PositionQuery{}, err
	}
	return trading.PositionQuery{
		AccountID:    accountID,
		Symbol:       values.Get("symbol"),
		Exchange:     trading.Exchange(values.Get("exchange")),
		TradeDate:    values.Get("trade_date"),
		DateFrom:     values.Get("date_from"),
		DateTo:       values.Get("date_to"),
		SnapshotType: values.Get("snapshot_type"),
		History:      parseBool(values.Get("history")),
		Limit:        limit,
		Cursor:       values.Get("cursor"),
	}, nil
}

func parseDateQuery(values url.Values) (string, string, string) {
	return values.Get("trade_date"), values.Get("date_from"), values.Get("date_to")
}

func parseOrderFeeQuery(accountID string, values url.Values) (ledger.OrderFeeRecordQuery, error) {
	limit, err := parseLimit(values.Get("limit"))
	if err != nil {
		return ledger.OrderFeeRecordQuery{}, err
	}
	var feeComplete *bool
	if raw := strings.TrimSpace(values.Get("fee_complete")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return ledger.OrderFeeRecordQuery{}, fmt.Errorf("fee_complete must be true or false")
		}
		feeComplete = &value
	}
	return ledger.OrderFeeRecordQuery{
		AccountID:      accountID,
		TradeDate:      values.Get("trade_date"),
		DateFrom:       values.Get("date_from"),
		DateTo:         values.Get("date_to"),
		GatewayOrderID: values.Get("gateway_order_id"),
		FeeComplete:    feeComplete,
		Limit:          limit,
		Cursor:         values.Get("cursor"),
	}, nil
}

func parseBool(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}

func parseEnrichQuery(values url.Values) (bool, error) {
	raw := strings.TrimSpace(values.Get("enrich"))
	if raw == "" {
		return true, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("enrich must be true or false")
	}
	return value, nil
}

func splitQueryCSV(values []string) []string {
	var output []string
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item != "" {
				output = append(output, item)
			}
		}
	}
	return output
}

func parseLimit(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil {
		return 0, err
	}
	if limit < 0 {
		return 0, errors.New("limit must be non-negative")
	}
	return limit, nil
}

func dateRangeFromQuery(values url.Values) (string, string, error) {
	dateFrom := strings.TrimSpace(values.Get("date_from"))
	dateTo := strings.TrimSpace(values.Get("date_to"))
	if tradeDate := strings.TrimSpace(values.Get("trade_date")); tradeDate != "" {
		dateFrom = tradeDate
		dateTo = tradeDate
	}
	if dateFrom != "" {
		normalized, err := normalizeAPIDate(dateFrom)
		if err != nil {
			return "", "", fmt.Errorf("invalid date_from: %w", err)
		}
		dateFrom = normalized
	}
	if dateTo != "" {
		normalized, err := normalizeAPIDate(dateTo)
		if err != nil {
			return "", "", fmt.Errorf("invalid date_to: %w", err)
		}
		dateTo = normalized
	}
	if dateFrom != "" && dateTo != "" && dateFrom > dateTo {
		return "", "", errors.New("date_from must be <= date_to")
	}
	return dateFrom, dateTo, nil
}

func operatorFromRequest(r *http.Request) (string, error) {
	defer r.Body.Close()
	if r.Body == nil || r.ContentLength == 0 {
		return "operator", nil
	}
	var req PerformanceOperatorRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			return "operator", nil
		}
		return "", err
	}
	operator := strings.TrimSpace(req.Operator)
	if operator == "" {
		operator = "operator"
	}
	return operator, nil
}

func (s *Server) requirePerformanceAccount(accountID string) error {
	if s.perf == nil {
		return errPerformanceServiceUnavailable
	}
	if _, ok := s.cfg.AccountRoute(strings.TrimSpace(accountID)); !ok {
		return orderflow.ErrRouteNotFound
	}
	return nil
}

func (s *Server) requirePerformanceWrite(w http.ResponseWriter, r *http.Request) bool {
	if !s.cfg.Performance.SettingsWriteEnabled {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "performance settings write is disabled", nil)
		return false
	}
	return true
}

func (s *Server) writePerformanceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ledger.ErrNAVConflict):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "economic NAV or reconciliation changed or protected; review the current version", nil)
	case errors.Is(err, errPerformanceServiceUnavailable):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance service is unavailable", nil)
	case errors.Is(err, sql.ErrNoRows):
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "performance record not found", err.Error())
	case errors.Is(err, ledger.ErrAssetNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "asset snapshot not found", err.Error())
	case errors.Is(err, orderflow.ErrRouteNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, httpx.CodeNotFound, "account route not found", err.Error())
	case errors.Is(err, ledger.ErrInvalidLedgerInput):
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid performance request", err.Error())
	default:
		s.logger.Error("performance_request_failed", "error", err)
		httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "performance request failed", nil)
	}
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	httpx.WriteNotFound(w, r)
}

func (s *Server) statusPayload(ctx context.Context, status string, includeDependencies bool) StatusView {
	view := StatusView{
		Service:            "relay-api",
		Mode:               string(s.cfg.Service.Mode),
		Environment:        string(s.cfg.Service.Environment),
		Status:             status,
		PublicURL:          s.cfg.Service.PublicURL,
		Timezone:           s.cfg.Service.Timezone,
		TradingDay:         currentTradingDayStatus(),
		StartedAt:          s.started,
		UptimeSeconds:      int64(time.Since(s.started).Seconds()),
		AccountsConfigured: len(s.cfg.Accounts),
		Accounts:           summarizeAccounts(s.cfg.Accounts),
		JobsConfigured:     len(s.cfg.Jobs),
		Jobs:               jobScheduleViews(s.cfg.Jobs, s.cfg.Service.Timezone),
	}
	if includeDependencies {
		view.Dependencies = s.dependencyStatus(ctx)
		view.Runtime = s.runtimeStatus(ctx)
		if view.Runtime != nil {
			view.Dependencies["stream_runtime"] = DependencyStatus{
				Status:     view.Runtime.Status,
				Configured: true,
			}
		}
		if view.Runtime != nil && view.Runtime.TradingDayKnown {
			isTradingDay := view.Runtime.IsTradingDay
			view.TradingDay.IsTradingDay = &isTradingDay
			view.TradingDay.PreviousOrCurrentTradingDate = view.Runtime.PreviousOrCurrentTradingDate
			view.TradingDay.Source = "meridian"
		} else {
			view.TradingDay = s.meridianTradingDayStatus(ctx, view.TradingDay)
		}
		if view.TradingDay.IsTradingDay != nil && !*view.TradingDay.IsTradingDay {
			view.TradingDay.Phase = "non_trading"
		}
		view.Status = statusFromDependencies(view.Dependencies)
		view.JobRuns = s.latestJobRunStatus(ctx)
	}
	return view
}

func (s *Server) runtimeStatus(ctx context.Context) *RuntimeStatusView {
	if s.ops == nil {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	snapshot, err := s.ops.Snapshot(checkCtx, false)
	if err != nil {
		return &RuntimeStatusView{Status: "unavailable", GeneratedAt: timeutil.Now()}
	}
	status := "ok"
	if snapshot.Summary.GatewaysAttention > 0 ||
		snapshot.Summary.StreamsAttention > 0 ||
		snapshot.Summary.PendingDeadLetters > 0 {
		status = "attention"
	}
	return &RuntimeStatusView{
		Status:                       status,
		MonitoringActive:             snapshot.MonitoringActive,
		MonitoringReason:             snapshot.MonitoringReason,
		GeneratedAt:                  snapshot.GeneratedAt,
		TradingDayKnown:              snapshot.TradingDayKnown,
		IsTradingDay:                 snapshot.IsTradingDay,
		PreviousOrCurrentTradingDate: snapshot.PreviousOrCurrentTradingDate,
		Summary:                      snapshot.Summary,
		DeadLetters:                  snapshot.DeadLetters,
		ActionsWriteEnabled:          snapshot.ActionsWriteEnabled,
	}
}

func (s *Server) meridianTradingDayStatus(ctx context.Context, view TradingDayStatusView) TradingDayStatusView {
	if s.market == nil {
		return view
	}
	checkCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	status, err := s.market.TradingDayStatus(checkCtx, view.Date)
	if err != nil {
		s.logger.Warn("meridian_trading_day_status_failed", "error", err)
		view.CalendarError = "meridian trading-day unavailable"
		return view
	}
	view.Source = "meridian"
	if status.IsTradingDayKnown {
		isTradingDay := status.IsTradingDay
		view.IsTradingDay = &isTradingDay
	}
	view.PreviousOrCurrentTradingDate = status.PreviousOrCurrentTradingDate
	return view
}

func (s *Server) latestJobRunStatus(ctx context.Context) map[string]JobRunStatusView {
	if s.jobs == nil {
		return nil
	}
	names := []string{
		"pre_open_init",
		"post_close_capture",
		"post_close_settlement",
		"performance_daily",
		"performance_canonical",
	}
	checkCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	runs, err := s.jobs.LatestJobRuns(checkCtx, names)
	if err != nil {
		if errors.Is(err, ledger.ErrJobRunNotFound) {
			return map[string]JobRunStatusView{}
		}
		return map[string]JobRunStatusView{
			"_error": {Status: "unavailable", ErrorSummary: "job run query failed"},
		}
	}
	out := make(map[string]JobRunStatusView, len(runs))
	for _, run := range runs {
		out[run.JobName] = jobRunStatusView(run)
	}
	return out
}

func (s *Server) dependencyStatus(ctx context.Context) map[string]DependencyStatus {
	dependencies := map[string]DependencyStatus{
		"database":      s.pingDependency(ctx, strings.TrimSpace(s.cfg.Database.DSN) != "", s.health.Database),
		"redis":         s.pingDependency(ctx, strings.TrimSpace(s.cfg.Redis.URL) != "", s.health.Redis),
		"order_service": serviceDependency(s.orders != nil),
		"market":        serviceDependency(s.market != nil),
		"event_stream":  serviceDependency(s.events != nil),
		"auto_refresh":  configDependency(s.cfg.AutoRefreshEnabled()),
	}
	if s.cfg.EmbeddedLedgerSyncEnabled() {
		dependencies["worker"] = DependencyStatus{Status: "ok", Configured: true, Message: "embedded"}
		dependencies["event_bridge"] = DependencyStatus{Status: "ok", Configured: true, Message: "embedded"}
	} else {
		dependencies["worker"] = s.pingDependency(ctx, true, s.health.Worker)
		dependencies["event_bridge"] = s.pingDependency(ctx, true, s.health.EventBridge)
	}
	return dependencies
}

func (s *Server) pingDependency(ctx context.Context, configured bool, checker HealthCheckFunc) DependencyStatus {
	if !configured {
		return DependencyStatus{Status: "not_configured", Configured: false}
	}
	if checker == nil {
		return DependencyStatus{Status: "unavailable", Configured: true, Message: "health checker unavailable"}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := checker(checkCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			return DependencyStatus{Status: "timeout", Configured: true, LatencyMs: int64(time.Since(started) / time.Millisecond), Message: "ping timeout"}
		}
		return DependencyStatus{Status: "error", Configured: true, LatencyMs: int64(time.Since(started) / time.Millisecond), Message: "ping failed"}
	}
	return DependencyStatus{Status: "ok", Configured: true, LatencyMs: int64(time.Since(started) / time.Millisecond)}
}

func serviceDependency(available bool) DependencyStatus {
	if !available {
		return DependencyStatus{Status: "unavailable", Configured: false}
	}
	return DependencyStatus{Status: "ok", Configured: true}
}

func configDependency(enabled bool) DependencyStatus {
	if !enabled {
		return DependencyStatus{Status: "disabled", Configured: true}
	}
	return DependencyStatus{Status: "ok", Configured: true}
}

func statusFromDependencies(dependencies map[string]DependencyStatus) string {
	for _, name := range []string{"database", "redis", "order_service", "worker", "event_bridge", "stream_runtime"} {
		dep, ok := dependencies[name]
		if !ok {
			continue
		}
		if name == "order_service" && dep.Status != "ok" {
			return "degraded"
		}
		if name == "stream_runtime" && dep.Status != "ok" {
			return "degraded"
		}
		if dep.Configured && dep.Status != "ok" {
			return "degraded"
		}
	}
	return "ok"
}

func summarizeAccounts(accounts []config.AccountRouteConfig) AccountStatusSummary {
	summary := AccountStatusSummary{Configured: len(accounts)}
	for _, account := range accounts {
		if account.Enabled {
			summary.Enabled++
		}
		if account.TradingEnabled {
			summary.TradingEnabled++
		}
		if account.Simulated {
			summary.Simulated++
		}
	}
	return summary
}

func jobScheduleViews(jobs map[string]config.JobConfig, timezone string) map[string]JobScheduleView {
	if len(jobs) == 0 {
		return nil
	}
	out := make(map[string]JobScheduleView, len(jobs))
	for name, job := range jobs {
		out[name] = JobScheduleView{
			JobName:              name,
			Enabled:              job.Enabled,
			Schedule:             strings.TrimSpace(job.Schedule),
			ExpectedTime:         expectedTimeFromCron(job.Schedule),
			Trigger:              strings.TrimSpace(job.Trigger),
			DependsOn:            strings.TrimSpace(job.DependsOn),
			UpstreamSchedule:     strings.TrimSpace(job.UpstreamSchedule),
			UpstreamExpectedTime: expectedTimeFromCron(job.UpstreamSchedule),
			ReadyDeadline:        strings.TrimSpace(job.ReadyDeadline),
			RetryUntil:           strings.TrimSpace(job.RetryUntil),
			Timezone:             timezone,
		}
	}
	return out
}

func expectedTimeFromCron(schedule string) string {
	fields := strings.Fields(schedule)
	if len(fields) < 2 {
		return ""
	}
	minute, errMinute := strconv.Atoi(fields[0])
	hour, errHour := strconv.Atoi(fields[1])
	if errMinute != nil || errHour != nil || minute < 0 || minute > 59 || hour < 0 || hour > 23 {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

type StatusView struct {
	Service            string                      `json:"service"`
	Mode               string                      `json:"mode"`
	Environment        string                      `json:"environment"`
	Status             string                      `json:"status"`
	PublicURL          string                      `json:"public_url"`
	Timezone           string                      `json:"timezone"`
	TradingDay         TradingDayStatusView        `json:"trading_day"`
	StartedAt          time.Time                   `json:"started_at"`
	UptimeSeconds      int64                       `json:"uptime_seconds"`
	AccountsConfigured int                         `json:"accounts_configured"`
	Accounts           AccountStatusSummary        `json:"accounts"`
	JobsConfigured     int                         `json:"jobs_configured"`
	Jobs               map[string]JobScheduleView  `json:"jobs,omitempty"`
	Dependencies       map[string]DependencyStatus `json:"dependencies,omitempty"`
	JobRuns            map[string]JobRunStatusView `json:"job_runs,omitempty"`
	Runtime            *RuntimeStatusView          `json:"runtime,omitempty"`
}

type RuntimeStatusView struct {
	Status                       string                     `json:"status"`
	MonitoringActive             bool                       `json:"monitoring_active"`
	MonitoringReason             string                     `json:"monitoring_reason"`
	GeneratedAt                  time.Time                  `json:"generated_at,omitempty"`
	TradingDayKnown              bool                       `json:"trading_day_known"`
	IsTradingDay                 bool                       `json:"is_trading_day"`
	PreviousOrCurrentTradingDate string                     `json:"previous_or_current_trading_date,omitempty"`
	Summary                      redisstream.RuntimeSummary `json:"summary"`
	DeadLetters                  map[string]int64           `json:"dead_letters,omitempty"`
	ActionsWriteEnabled          bool                       `json:"actions_write_enabled"`
}

type TradingDayStatusView struct {
	Date                         string `json:"date"`
	Timezone                     string `json:"timezone"`
	Phase                        string `json:"phase"`
	IsTradingDay                 *bool  `json:"is_trading_day,omitempty"`
	PreviousOrCurrentTradingDate string `json:"previous_or_current_trading_date,omitempty"`
	Source                       string `json:"source,omitempty"`
	CalendarError                string `json:"calendar_error,omitempty"`
}

type JobRunStatusView struct {
	RunID           string `json:"run_id,omitempty"`
	JobName         string `json:"job_name,omitempty"`
	TargetTradeDate string `json:"target_trade_date,omitempty"`
	Status          string `json:"status"`
	Skipped         bool   `json:"skipped,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	FinishedAt      string `json:"finished_at,omitempty"`
	DurationMS      int64  `json:"duration_ms,omitempty"`
	ErrorSummary    string `json:"error_summary,omitempty"`
}

type JobScheduleView struct {
	JobName              string `json:"job_name"`
	Enabled              bool   `json:"enabled"`
	Schedule             string `json:"schedule,omitempty"`
	ExpectedTime         string `json:"expected_time,omitempty"`
	Trigger              string `json:"trigger,omitempty"`
	DependsOn            string `json:"depends_on,omitempty"`
	UpstreamSchedule     string `json:"upstream_schedule,omitempty"`
	UpstreamExpectedTime string `json:"upstream_expected_time,omitempty"`
	ReadyDeadline        string `json:"ready_deadline,omitempty"`
	RetryUntil           string `json:"retry_until,omitempty"`
	Timezone             string `json:"timezone"`
}

type AccountStatusSummary struct {
	Configured     int `json:"configured"`
	Enabled        int `json:"enabled"`
	TradingEnabled int `json:"trading_enabled"`
	Simulated      int `json:"simulated"`
}

type DependencyStatus struct {
	Status     string `json:"status"`
	Configured bool   `json:"configured"`
	LatencyMs  int64  `json:"latency_ms,omitempty"`
	Message    string `json:"message,omitempty"`
}

type AccountView struct {
	PerformanceEnabled *bool             `json:"performance_enabled,omitempty"`
	Environment        string            `json:"environment"`
	AssetClass         config.AssetClass `json:"asset_class"`
	AccountID          string            `json:"account_id"`
	Alias              string            `json:"alias,omitempty"`
	BrokerID           string            `json:"broker_id"`
	GatewayID          string            `json:"gateway_id"`
	Enabled            bool              `json:"enabled"`
	TradingEnabled     bool              `json:"trading_enabled"`
	Simulated          bool              `json:"simulated"`
}

type AccountReadinessView struct {
	TradeDate               string     `json:"trade_date,omitempty"`
	AcceptingCancelCommands *bool      `json:"accepting_cancel_commands,omitempty"`
	AccountID               string     `json:"account_id"`
	BrokerID                string     `json:"broker_id"`
	GatewayID               string     `json:"gateway_id"`
	Environment             string     `json:"environment"`
	CounterMode             string     `json:"counter_mode,omitempty"`
	CounterSessionID        string     `json:"counter_session_id,omitempty"`
	OrderEntryReady         bool       `json:"order_entry_ready"`
	BrokerSessionState      string     `json:"broker_session_state"`
	OrderEntryBlockReason   string     `json:"order_entry_block_reason,omitempty"`
	ObservedAt              time.Time  `json:"observed_at"`
	NextTransitionAt        *time.Time `json:"next_transition_at,omitempty"`
	OrderEntryTimezone      string     `json:"order_entry_timezone,omitempty"`
	ReadinessSource         string     `json:"order_entry_readiness_source,omitempty"`
	GatewayState            string     `json:"gateway_state,omitempty"`
	GatewayStateText        string     `json:"gateway_state_text,omitempty"`
	RedisReady              *bool      `json:"redis_ready,omitempty"`
	BrokerReady             *bool      `json:"broker_ready,omitempty"`
	OrderSnapshotReady      *bool      `json:"order_snapshot_ready,omitempty"`
	AcceptingTradeCommands  *bool      `json:"accepting_trade_commands,omitempty"`
	CredentialStatus        string     `json:"credential_status,omitempty"`
	CredentialVersion       int64      `json:"credential_version,omitempty"`
	CredentialKeyID         string     `json:"credential_key_id,omitempty"`
	CredentialSource        string     `json:"credential_source,omitempty"`
	ManagedAccountID        string     `json:"managed_account_id,omitempty"`
	LastHeartbeatAt         *time.Time `json:"last_heartbeat_at,omitempty"`
}

type OrderCancelAttemptPage struct {
	CancelAttempts []ledger.OrderCancelAttempt    `json:"cancel_attempts"`
	Query          ledger.OrderCancelAttemptQuery `json:"query"`
	Count          int                            `json:"count"`
	NextCursor     string                         `json:"next_cursor,omitempty"`
}

type AccountRouteView struct {
	AccountView
	StreamPrefix string                  `json:"stream_prefix"`
	QueryEnabled bool                    `json:"query_enabled"`
	ReadOnly     bool                    `json:"read_only"`
	Streams      AccountRouteStreamsView `json:"streams"`
}

type AccountRouteStreamsView struct {
	CmdTrade string `json:"cmd_trade"`
	CmdQuery string `json:"cmd_query"`
	Reply    string `json:"reply"`
	Event    string `json:"event"`
	HB       string `json:"hb"`
	DLQ      string `json:"dlq"`
}

type AccountAliasRequest struct {
	Alias string `json:"alias"`
}

type PerformanceOperatorRequest struct {
	Operator string `json:"operator,omitempty"`
}

type DeadLetterReviewRequest struct {
	StreamKey string `json:"stream_key"`
	StreamID  string `json:"stream_id"`
	Status    string `json:"status"`
	Operator  string `json:"operator"`
	Note      string `json:"note,omitempty"`
}

type EconomicNAVRequest struct {
	TradeDate         string `json:"trade_date,omitempty"`
	ObservedTradeDate string `json:"observed_trade_date,omitempty"`
	Status            string `json:"status,omitempty"`
}

type NAVReconciliationReviewRequest struct {
	TradeDate        string `json:"trade_date,omitempty"`
	ReconciliationID string `json:"reconciliation_id,omitempty"`
	Operator         string `json:"operator,omitempty"`
	Note             string `json:"note,omitempty"`
	Force            bool   `json:"force,omitempty"`
}

type JobRunRequest struct {
	RunID           string         `json:"run_id,omitempty"`
	JobName         string         `json:"job_name,omitempty"`
	TargetTradeDate string         `json:"target_trade_date,omitempty"`
	Timezone        string         `json:"timezone,omitempty"`
	Status          string         `json:"status,omitempty"`
	Trigger         string         `json:"trigger,omitempty"`
	Skipped         bool           `json:"skipped,omitempty"`
	StartedAt       time.Time      `json:"started_at,omitempty"`
	FinishedAt      time.Time      `json:"finished_at,omitempty"`
	DurationMS      int64          `json:"duration_ms,omitempty"`
	Report          map[string]any `json:"report,omitempty"`
	ErrorSummary    string         `json:"error_summary,omitempty"`
}

type SettlementSnapshotRequest struct {
	RunID             string   `json:"run_id,omitempty"`
	TradeDate         string   `json:"trade_date,omitempty"`
	AccountIDs        []string `json:"account_ids,omitempty"`
	SnapshotType      string   `json:"snapshot_type,omitempty"`
	InputSnapshotType string   `json:"input_snapshot_type,omitempty"`
	Source            string   `json:"source,omitempty"`
	CapturedAt        string   `json:"captured_at,omitempty"`
	SnapshotOnly      bool     `json:"snapshot_only,omitempty"`
	DryRun            bool     `json:"dry_run,omitempty"`
}

type SettlementSnapshotResult struct {
	RunID                string                            `json:"run_id"`
	TradeDate            string                            `json:"trade_date"`
	SnapshotType         string                            `json:"snapshot_type"`
	InputSnapshotType    string                            `json:"input_snapshot_type,omitempty"`
	Source               string                            `json:"source"`
	Status               string                            `json:"status"`
	DryRun               bool                              `json:"dry_run,omitempty"`
	SnapshotOnly         bool                              `json:"snapshot_only,omitempty"`
	StartedAt            string                            `json:"started_at"`
	CapturedAt           string                            `json:"captured_at"`
	CompletedAt          string                            `json:"completed_at"`
	AssetSnapshots       int                               `json:"asset_snapshots"`
	PositionSnapshots    int                               `json:"position_snapshots"`
	OrdersCount          int                               `json:"orders_count"`
	FillsCount           int                               `json:"fills_count"`
	NonTerminalOrders    int                               `json:"non_terminal_orders"`
	DayEndExpiredOrders  int                               `json:"day_end_expired_orders"`
	ReconciliationInputs int                               `json:"reconciliation_inputs"`
	ReconciliationBreaks int                               `json:"reconciliation_breaks"`
	AccountErrors        int                               `json:"account_error_count,omitempty"`
	Accounts             []SettlementSnapshotAccountResult `json:"accounts"`
	ReconciliationRun    *ledger.ReconciliationRun         `json:"reconciliation_run,omitempty"`
	Warnings             []string                          `json:"warnings,omitempty"`
	Errors               []string                          `json:"errors,omitempty"`
}

type SettlementSnapshotAccountResult struct {
	AccountID                string                       `json:"account_id"`
	Asset                    *trading.Asset               `json:"asset,omitempty"`
	AssetSnapshotWritten     bool                         `json:"asset_snapshot_written"`
	PositionsCount           int                          `json:"positions_count"`
	PositionSnapshotsWritten int                          `json:"position_snapshots_written"`
	OrdersCount              int                          `json:"orders_count"`
	FillsCount               int                          `json:"fills_count"`
	NonTerminalOrders        int                          `json:"non_terminal_orders"`
	NonTerminalOrderIDs      []string                     `json:"non_terminal_order_ids,omitempty"`
	DayEndExpiredOrders      int                          `json:"day_end_expired_orders"`
	DayEndExpiredOrderIDs    []string                     `json:"day_end_expired_order_ids,omitempty"`
	Errors                   []string                     `json:"errors,omitempty"`
	ReconciliationInputs     int                          `json:"reconciliation_inputs"`
	ReconciliationBreaks     int                          `json:"reconciliation_breaks"`
	Breaks                   []ledger.ReconciliationBreak `json:"breaks,omitempty"`
	inputs                   []ledger.ReconciliationInput
	breaks                   []ledger.ReconciliationBreak
}

func (result SettlementSnapshotResult) summary() map[string]any {
	return map[string]any{
		"run_id":                 result.RunID,
		"trade_date":             result.TradeDate,
		"snapshot_type":          result.SnapshotType,
		"input_snapshot_type":    result.InputSnapshotType,
		"source":                 result.Source,
		"status":                 result.Status,
		"dry_run":                result.DryRun,
		"snapshot_only":          result.SnapshotOnly,
		"captured_at":            result.CapturedAt,
		"asset_snapshots":        result.AssetSnapshots,
		"position_snapshots":     result.PositionSnapshots,
		"orders_count":           result.OrdersCount,
		"fills_count":            result.FillsCount,
		"non_terminal_orders":    result.NonTerminalOrders,
		"day_end_expired_orders": result.DayEndExpiredOrders,
		"reconciliation_inputs":  result.ReconciliationInputs,
		"reconciliation_breaks":  result.ReconciliationBreaks,
		"account_error_count":    result.AccountErrors,
		"accounts":               result.Accounts,
		"warnings":               result.Warnings,
		"errors":                 result.Errors,
	}
}

func jobRunFromRequest(req JobRunRequest) (ledger.JobRun, error) {
	report := req.Report
	if report == nil {
		report = map[string]any{}
	}
	jobName := firstNonEmpty(req.JobName, stringFromMap(report, "job"))
	targetTradeDate := req.TargetTradeDate
	if targetTradeDate == "" {
		if tradingDay, ok := report["trading_day"].(map[string]any); ok {
			targetTradeDate = stringFromMap(tradingDay, "target_trade_date")
		}
	}
	status := req.Status
	if status == "" {
		status = "succeeded"
		if boolFromMap(report, "skipped") || req.Skipped {
			status = "skipped"
		}
		if ok, exists := report["ok"].(bool); exists && !ok {
			status = "failed"
		}
	}
	errorSummary := req.ErrorSummary
	if errorSummary == "" {
		if errorsValue, ok := report["errors"].([]any); ok && len(errorsValue) > 0 {
			errorSummary = fmt.Sprint(errorsValue[0])
		}
	}
	// A completed batch can contain failed accounts. Keep its successful
	// snapshots, but do not advertise the entire close job as successful.
	if jobName == "post_close_settlement" && (status == "succeeded" || status == "completed") && !boolFromMap(report, "dry_run") {
		if failure := settlementJobFailure(report); failure != "" {
			status = "failed"
			if errorSummary == "" {
				errorSummary = failure
			}
		}
	}
	return ledger.JobRun{
		RunID:           req.RunID,
		JobName:         jobName,
		TargetTradeDate: targetTradeDate,
		Timezone:        firstNonEmpty(req.Timezone, stringFromMap(report, "timezone"), timeutil.LocationName),
		Status:          status,
		Trigger:         req.Trigger,
		Skipped:         req.Skipped || boolFromMap(report, "skipped"),
		StartedAt:       req.StartedAt,
		FinishedAt:      req.FinishedAt,
		DurationMS:      req.DurationMS,
		Report:          report,
		ErrorSummary:    errorSummary,
	}, nil
}

func settlementJobFailure(report map[string]any) string {
	wrapper, ok := report["settlement_snapshot"].(map[string]any)
	if !ok {
		return ""
	}
	raw, err := json.Marshal(wrapper["result"])
	if err != nil {
		return ""
	}
	var result SettlementSnapshotResult
	if err := json.Unmarshal(raw, &result); err != nil || result.DryRun {
		return ""
	}
	for _, account := range result.Accounts {
		if len(account.Errors) > 0 {
			return fmt.Sprintf("%s: %s", account.AccountID, account.Errors[0])
		}
		if !account.AssetSnapshotWritten || account.PositionSnapshotsWritten != account.PositionsCount {
			return fmt.Sprintf("%s: close snapshot publication incomplete", account.AccountID)
		}
	}
	if result.AccountErrors > 0 {
		return fmt.Sprintf("close snapshot failed for %d accounts", result.AccountErrors)
	}
	return ""
}

func currentTradingDayStatus() TradingDayStatusView {
	now := timeutil.Now()
	return TradingDayStatusView{
		Date:     now.Format("2006-01-02"),
		Timezone: timeutil.LocationName,
		Phase:    tradingPhase(now),
		Source:   "local",
	}
}

func tradingPhase(now time.Time) string {
	local := timeutil.InBusinessLocation(now)
	hour, minute, _ := local.Clock()
	minutes := hour*60 + minute
	switch {
	case minutes < 9*60+15:
		return "pre_open"
	case minutes < 9*60+30:
		return "call_auction"
	case minutes < 11*60+30:
		return "continuous"
	case minutes < 13*60:
		return "lunch_break"
	case minutes < 15*60:
		return "continuous"
	default:
		return "post_close"
	}
}

func jobRunStatusView(run ledger.JobRun) JobRunStatusView {
	return JobRunStatusView{
		RunID:           run.RunID,
		JobName:         run.JobName,
		TargetTradeDate: run.TargetTradeDate,
		Status:          run.Status,
		Skipped:         run.Skipped,
		StartedAt:       optionalBusinessTime(run.StartedAt),
		FinishedAt:      optionalBusinessTime(run.FinishedAt),
		DurationMS:      run.DurationMS,
		ErrorSummary:    run.ErrorSummary,
	}
}

func optionalBusinessTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return timeutil.FormatRFC3339Nano(value)
}

func stringFromMap(values map[string]any, key string) string {
	if values == nil {
		return ""
	}
	if value, ok := values[key]; ok {
		return strings.TrimSpace(fmt.Sprint(value))
	}
	return ""
}

func boolFromMap(values map[string]any, key string) bool {
	if values == nil {
		return false
	}
	value, ok := values[key]
	if !ok {
		return false
	}
	if boolValue, ok := value.(bool); ok {
		return boolValue
	}
	return parseBool(fmt.Sprint(value))
}

func normalizeAPIDate(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("trade_date is required")
	}
	layout := "2006-01-02"
	if len(value) == 8 {
		layout = "20060102"
	}
	parsed, err := time.ParseInLocation(layout, value, timeutil.Location())
	if err != nil {
		return "", errors.New("trade_date must be YYYYMMDD or YYYY-MM-DD")
	}
	return parsed.Format("2006-01-02"), nil
}

func settlementAccountIDs(requested []string, configured []config.AccountRouteConfig) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(accountID string) {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" {
			return
		}
		if _, ok := seen[accountID]; ok {
			return
		}
		seen[accountID] = struct{}{}
		out = append(out, accountID)
	}
	for _, accountID := range requested {
		add(accountID)
	}
	if len(out) > 0 {
		return out
	}
	for _, account := range configured {
		if account.Enabled {
			add(account.AccountID)
		}
	}
	return out
}

func cloneMap(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

func boolAsInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func reconciliationStatus(status string) string {
	if status == "failed" {
		return "failed"
	}
	return "completed"
}

func accountWarnings(account SettlementSnapshotAccountResult) []string {
	warnings := make([]string, 0, len(account.Errors))
	for _, errText := range account.Errors {
		warnings = append(warnings, fmt.Sprintf("%s: %s", account.AccountID, errText))
	}
	return warnings
}

func firstErrorSummary(errors []string) string {
	if len(errors) == 0 {
		return ""
	}
	if len(errors) > 5 {
		errors = errors[:5]
	}
	return strings.Join(errors, "; ")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			return value
		}
	}
	return ""
}
