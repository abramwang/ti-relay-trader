package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/timeutil"
)

const (
	monitoringStartMinute = 8*60 + 55
	monitoringEndMinute   = 15*60 + 30
)

type ObservabilityStore interface {
	ListStreamCheckpoints(ctx context.Context) ([]ledger.StreamCheckpoint, error)
	DeadLetterStatusCounts(ctx context.Context) (map[string]int64, error)
	ListDeadLetters(ctx context.Context, query ledger.DeadLetterQuery) (ledger.DeadLetterPage, error)
	AddDeadLetterReview(ctx context.Context, review ledger.DeadLetterReview) (ledger.DeadLetterReview, error)
	ListDeadLetterReviews(ctx context.Context, streamKey, streamID string) ([]ledger.DeadLetterReview, error)
	ListAccountLifecycleEvents(ctx context.Context, environment, account string) ([]ledger.AccountLifecycleEvent, error)
	LatestBrokerNotReady(ctx context.Context, since time.Time, accounts []string) (map[string]ledger.GatewayIssue, error)
}

type TradingDayCalendar interface {
	TradingDayStatus(ctx context.Context, date string) (market.TradingDayStatus, error)
}

type RuntimeObservability struct {
	cfg      config.Config
	store    ObservabilityStore
	calendar TradingDayCalendar
	client   *redis.Client
	now      func() time.Time

	mu       sync.Mutex
	cached   RuntimeSnapshot
	cacheEnd time.Time
}

type RuntimeSnapshot struct {
	GeneratedAt                  time.Time              `json:"generated_at"`
	Environment                  string                 `json:"environment"`
	MonitoringActive             bool                   `json:"monitoring_active"`
	MonitoringReason             string                 `json:"monitoring_reason"`
	TradingDate                  string                 `json:"trading_date"`
	TradingDayKnown              bool                   `json:"trading_day_known"`
	IsTradingDay                 bool                   `json:"is_trading_day"`
	PreviousOrCurrentTradingDate string                 `json:"previous_or_current_trading_date,omitempty"`
	ActionsWriteEnabled          bool                   `json:"actions_write_enabled"`
	Summary                      RuntimeSummary         `json:"summary"`
	Gateways                     []GatewayRuntimeStatus `json:"gateways"`
	Streams                      []StreamRuntimeStatus  `json:"streams"`
	DeadLetters                  map[string]int64       `json:"dead_letters"`
	Errors                       []string               `json:"errors,omitempty"`
}

type RuntimeSummary struct {
	GatewaysOnline     int   `json:"gateways_online"`
	GatewaysPaused     int   `json:"gateways_paused"`
	GatewaysAttention  int   `json:"gateways_attention"`
	GatewaysOffHours   int   `json:"gateways_off_hours"`
	StreamsHealthy     int   `json:"streams_healthy"`
	StreamsPaused      int   `json:"streams_paused"`
	StreamsAttention   int   `json:"streams_attention"`
	TotalLag           int64 `json:"total_lag"`
	PendingDeadLetters int64 `json:"pending_dead_letters"`

	CheckpointErrors CheckpointErrorSummary `json:"checkpoint_errors"`
}

type GatewayRuntimeStatus struct {
	TradeDate               string     `json:"trade_date,omitempty"`
	AccountID               string     `json:"account_id"`
	Alias                   string     `json:"alias,omitempty"`
	BrokerID                string     `json:"broker_id"`
	GatewayID               string     `json:"gateway_id"`
	CounterSessionID        string     `json:"counter_session_id,omitempty"`
	Status                  string     `json:"status"`
	State                   string     `json:"state,omitempty"`
	StateText               string     `json:"state_text,omitempty"`
	ComponentID             string     `json:"component_id,omitempty"`
	ComponentRole           string     `json:"component_role,omitempty"`
	RedisReady              *bool      `json:"redis_ready,omitempty"`
	BrokerReady             *bool      `json:"broker_ready,omitempty"`
	OrderSnapshotReady      *bool      `json:"order_snapshot_ready,omitempty"`
	AcceptingTradeCommands  *bool      `json:"accepting_trade_commands,omitempty"`
	AcceptingCancelCommands *bool      `json:"accepting_cancel_commands,omitempty"`
	CredentialStatus        string     `json:"credential_status,omitempty"`
	CredentialVersion       int64      `json:"credential_version,omitempty"`
	CredentialKeyID         string     `json:"credential_key_id,omitempty"`
	CredentialSource        string     `json:"credential_source,omitempty"`
	ManagedAccountID        string     `json:"managed_account_id,omitempty"`
	LastHeartbeatAt         *time.Time `json:"last_heartbeat_at,omitempty"`
	HeartbeatAgeSecs        int64      `json:"heartbeat_age_seconds,omitempty"`
	PendingTrades           int64      `json:"pending_trade_count"`
	PendingQueries          int64      `json:"pending_query_count"`
	BrokerNotReady          bool       `json:"broker_not_ready"`
	LastIssueCode           string     `json:"last_issue_code,omitempty"`
	LastIssueMessage        string     `json:"last_issue_message,omitempty"`
	LastIssueAt             *time.Time `json:"last_issue_at,omitempty"`
	CounterMode             string     `json:"counter_mode,omitempty"`
	OrderEntryReady         bool       `json:"order_entry_ready"`
	BrokerSessionState      string     `json:"broker_session_state"`
	OrderEntryBlockReason   string     `json:"order_entry_block_reason,omitempty"`
	OrderEntryObservedAt    time.Time  `json:"observed_at"`
	OrderEntryNextChangeAt  *time.Time `json:"next_transition_at,omitempty"`
	OrderEntryTimezone      string     `json:"order_entry_timezone,omitempty"`
	OrderEntrySource        string     `json:"order_entry_readiness_source"`
}

type StreamRuntimeStatus struct {
	AccountID          string         `json:"account_id"`
	BrokerID           string         `json:"broker_id"`
	GatewayID          string         `json:"gateway_id"`
	Role               string         `json:"role"`
	StreamKey          string         `json:"stream_key"`
	Exists             bool           `json:"exists"`
	Length             int64          `json:"length"`
	LatestStreamID     string         `json:"latest_stream_id,omitempty"`
	LatestAt           *time.Time     `json:"latest_at,omitempty"`
	CheckpointID       string         `json:"checkpoint_id,omitempty"`
	LastConsumedAt     *time.Time     `json:"last_consumed_at,omitempty"`
	Lag                int64          `json:"lag"`
	LagCapped          bool           `json:"lag_capped,omitempty"`
	Status             string         `json:"status"`
	LastError          string         `json:"last_error,omitempty"`
	ActiveError        map[string]any `json:"active_error"`
	LastRecoveredError map[string]any `json:"last_recovered_error,omitempty"`
	ProcessedCount     int64          `json:"processed_count"`
	ErrorCount         int64          `json:"error_count"`
	CheckpointMeta     map[string]any `json:"checkpoint_metadata,omitempty"`

	CheckpointErrorState string             `json:"checkpoint_error_state,omitempty"`
	ArchivedRejection    *ArchivedRejection `json:"archived_rejection,omitempty"`
}

type heartbeatPayload struct {
	tradeDate               string
	loginGeneration         int64
	ComponentID             string `json:"component_id"`
	ComponentRole           string `json:"component_role"`
	CounterSessionID        string `json:"counter_session_id"`
	State                   string `json:"state"`
	StateText               string `json:"state_text"`
	RedisReady              *bool  `json:"redis_ready"`
	BrokerReady             *bool  `json:"broker_ready"`
	OrderSnapshotReady      *bool  `json:"order_snapshot_ready"`
	AcceptingTradeCommands  *bool  `json:"accepting_trade_commands"`
	AcceptingCancelCommands *bool  `json:"accepting_cancel_commands"`
	CredentialStatus        string `json:"credential_status"`
	CredentialVersion       int64  `json:"credential_version"`
	CredentialKeyID         string `json:"credential_key_id"`
	CredentialSource        string `json:"credential_source"`
	ManagedAccountID        string `json:"managed_account_id"`
	PendingTradeCount       int64  `json:"pending_trade_count"`
	PendingQueryCount       int64  `json:"pending_query_count"`
}

type streamProbeCommands struct {
	tradingPaused bool
	account       config.AccountRouteConfig
	role          string
	streamKey     string
	checkpoint    ledger.StreamCheckpoint
	info          *redis.XInfoStreamCmd
	lag           *redis.Cmd
}

type heartbeatProbeCommand struct {
	tradingPaused bool
	account       config.AccountRouteConfig
	stream        string
	latest        *redis.XMessageSliceCmd
}

const streamLagLua = `
local cursor = ARGV[1]
local limit = tonumber(ARGV[2])
local count = 0
local batch_size = 250
while count < limit do
    local take = math.min(batch_size + 1, limit - count + 1)
    local entries = redis.call('XRANGE', KEYS[1], cursor, '+', 'COUNT', take)
    if #entries == 0 then
        break
    end
    local advanced = false
    for index = 1, #entries do
        local id = entries[index][1]
        if id ~= cursor then
            count = count + 1
            advanced = true
            if count >= limit then
                return count
            end
        end
    end
    local last_id = entries[#entries][1]
    if last_id == cursor or not advanced then
        break
    end
    cursor = last_id
end
return count
`

func NewRuntimeObservability(cfg config.Config, store ObservabilityStore, calendar TradingDayCalendar) (*RuntimeObservability, error) {
	if store == nil {
		return nil, errors.New("observability store is required")
	}
	if strings.TrimSpace(cfg.Redis.URL) == "" {
		return nil, errors.New("redis.url is required for runtime observability")
	}
	options, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return nil, fmt.Errorf("parse observability redis url: %w", err)
	}
	if cfg.AccountProfile() != "" {
		options.MaxRetries = -1
		options.ContextTimeoutEnabled = true
	}
	return &RuntimeObservability{
		cfg:      cfg,
		store:    store,
		calendar: calendar,
		client:   redis.NewClient(options),
		now:      timeutil.Now,
	}, nil
}

func (service *RuntimeObservability) Close() error {
	if service == nil || service.client == nil {
		return nil
	}
	return service.client.Close()
}

func (service *RuntimeObservability) ActionsWriteEnabled() bool {
	return service != nil && service.cfg.Operations.ActionsWriteEnabled
}

func (service *RuntimeObservability) Snapshot(ctx context.Context, force bool) (RuntimeSnapshot, error) {
	if service == nil || service.client == nil || service.store == nil {
		return RuntimeSnapshot{}, errors.New("runtime observability is unavailable")
	}
	now := service.now()
	service.mu.Lock()
	defer service.mu.Unlock()
	if !force && !service.cached.GeneratedAt.IsZero() && now.Before(service.cacheEnd) {
		return service.cached, nil
	}

	snapshot := service.buildSnapshot(ctx, now)
	service.cached = snapshot
	service.cacheEnd = now.Add(time.Duration(service.cfg.Operations.SnapshotCacheSeconds) * time.Second)
	return snapshot, nil
}

func (service *RuntimeObservability) ListDeadLetters(ctx context.Context, query ledger.DeadLetterQuery) (ledger.DeadLetterPage, error) {
	return service.store.ListDeadLetters(ctx, query)
}

func (service *RuntimeObservability) AddDeadLetterReview(ctx context.Context, review ledger.DeadLetterReview) (ledger.DeadLetterReview, error) {
	return service.store.AddDeadLetterReview(ctx, review)
}

func (service *RuntimeObservability) ListDeadLetterReviews(ctx context.Context, streamKey, streamID string) ([]ledger.DeadLetterReview, error) {
	return service.store.ListDeadLetterReviews(ctx, streamKey, streamID)
}

func (service *RuntimeObservability) buildSnapshot(ctx context.Context, now time.Time) RuntimeSnapshot {
	snapshot := RuntimeSnapshot{
		GeneratedAt:         now,
		Environment:         string(service.cfg.Service.Environment),
		TradingDate:         now.Format("2006-01-02"),
		ActionsWriteEnabled: service.cfg.Operations.ActionsWriteEnabled,
		Gateways:            make([]GatewayRuntimeStatus, 0, len(service.cfg.Accounts)),
		Streams:             make([]StreamRuntimeStatus, 0, len(service.cfg.Accounts)*4),
		DeadLetters: map[string]int64{
			"pending":      0,
			"recovered":    0,
			"acknowledged": 0,
			"ignored":      0,
			"replayed":     0,
		},
	}
	var tradingDay market.TradingDayStatus
	snapshot.MonitoringActive, snapshot.MonitoringReason, tradingDay = service.monitoringWindow(ctx, now)
	snapshot.TradingDayKnown = tradingDay.IsTradingDayKnown
	snapshot.IsTradingDay = tradingDay.IsTradingDay
	snapshot.PreviousOrCurrentTradingDate = tradingDay.PreviousOrCurrentTradingDate

	checkpoints, err := service.store.ListStreamCheckpoints(ctx)
	if err != nil {
		snapshot.Errors = append(snapshot.Errors, "checkpoint query failed")
	}
	checkpointByStream := make(map[string]ledger.StreamCheckpoint, len(checkpoints))
	for _, checkpoint := range checkpoints {
		checkpointByStream[checkpoint.StreamKey] = checkpoint
	}

	streamCommands, heartbeatCommands := service.queueRedisProbes(ctx, checkpointByStream, &snapshot)
	var monitored []string
	for _, command := range heartbeatCommands {
		if !command.tradingPaused {
			monitored = append(monitored, command.account.AccountID)
		}
	}
	issues, err := service.store.LatestBrokerNotReady(ctx, now.Add(-24*time.Hour), monitored)
	if err != nil {
		snapshot.Errors = append(snapshot.Errors, "broker issue query failed")
		issues = map[string]ledger.GatewayIssue{}
	}
	counts, err := service.store.DeadLetterStatusCounts(ctx)
	if err != nil {
		snapshot.Errors = append(snapshot.Errors, "dead letter count failed")
	} else {
		for status, count := range counts {
			snapshot.DeadLetters[status] = count
		}
	}

	_, _ = service.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for index := range streamCommands {
			streamCommands[index].info = pipe.XInfoStream(ctx, streamCommands[index].streamKey)
		}
		for index := range heartbeatCommands {
			if heartbeatCommands[index].tradingPaused {
				continue
			}
			heartbeatCommands[index].latest = pipe.XRevRangeN(ctx, heartbeatCommands[index].stream, "+", "-", 1)
		}
		return nil
	})
	service.queueLagProbes(ctx, streamCommands)

	for _, command := range streamCommands {
		status := service.streamStatus(snapshot.MonitoringActive, command)
		snapshot.Streams = append(snapshot.Streams, status)
		switch status.Status {
		case "ok", "idle", "off_hours":
			snapshot.Summary.StreamsHealthy++
		case "trading_paused":
			snapshot.Summary.StreamsPaused++
		default:
			snapshot.Summary.StreamsAttention++
		}
		if status.Lag > 0 {
			snapshot.Summary.TotalLag += status.Lag
		}
	}
	for _, command := range heartbeatCommands {
		status := service.gatewayStatus(now, snapshot.MonitoringActive, command, issues[command.account.AccountID])
		snapshot.Gateways = append(snapshot.Gateways, status)
		switch status.Status {
		case "online":
			snapshot.Summary.GatewaysOnline++
		case "trading_paused":
			snapshot.Summary.GatewaysPaused++
		case "off_hours":
			snapshot.Summary.GatewaysOffHours++
		default:
			snapshot.Summary.GatewaysAttention++
		}
	}
	snapshot.Summary.PendingDeadLetters = snapshot.DeadLetters["pending"]
	service.recoverCheckpointErrors(ctx, &snapshot)
	snapshot.describeCheckpointErrors()
	return snapshot
}

func (service *RuntimeObservability) queueLagProbes(ctx context.Context, commands []streamProbeCommands) {
	limit := service.cfg.Operations.LagCriticalEntries + 1
	if limit < 1 {
		limit = 1
	}
	_, _ = service.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for index := range commands {
			if commands[index].role == SuffixHB {
				continue
			}
			checkpointID := strings.TrimSpace(commands[index].checkpoint.LastStreamID)
			if checkpointID == "" || commands[index].info == nil {
				continue
			}
			info, err := commands[index].info.Result()
			if err != nil || info.LastGeneratedID == checkpointID {
				continue
			}
			commands[index].lag = pipe.Eval(ctx, streamLagLua, []string{commands[index].streamKey}, checkpointID, limit)
		}
		return nil
	})
}

// Lifecycle events annotate monitoring only. Read-only access alone does not
// imply a pause, and history must never override an enabled trading route.
func (service *RuntimeObservability) loginCheckPaused(ctx context.Context, account config.AccountRouteConfig, now time.Time) (bool, error) {
	env := service.cfg.Service.Environment
	if env != config.EnvironmentProduction || account.TradingEnabled {
		return false, nil
	}
	events, err := service.store.ListAccountLifecycleEvents(ctx, string(env), account.AccountID)
	if err != nil {
		return false, err
	}
	local := timeutil.InBusinessLocation(now)
	date, clock := local.Format("2006-01-02"), local.Format("15:04:05")
	// Repository order is effective date/time followed by recording order.
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.EffectiveDate > date || (e.EffectiveDate == date && e.EffectiveTime != nil && *e.EffectiveTime > clock) {
			continue
		}
		return e.Action == "trading_paused", nil
	}
	return false, nil
}

func (service *RuntimeObservability) queueRedisProbes(
	ctx context.Context,
	checkpoints map[string]ledger.StreamCheckpoint,
	snapshot *RuntimeSnapshot,
) ([]streamProbeCommands, []heartbeatProbeCommand) {
	streamCommands := make([]streamProbeCommands, 0, len(service.cfg.Accounts)*4)
	heartbeatCommands := make([]heartbeatProbeCommand, 0, len(service.cfg.Accounts))
	for _, account := range service.cfg.Accounts {
		if !account.Enabled {
			continue
		}
		paused, err := service.loginCheckPaused(ctx, account, snapshot.GeneratedAt)
		if err != nil {
			snapshot.Errors = append(snapshot.Errors, "account lifecycle query failed: "+account.AccountID)
		}
		streams := NewStreams(account.StreamPrefix)
		for _, role := range []string{SuffixReply, SuffixEvent, SuffixHB, SuffixDLQ} {
			streamKey := streamNameForRole(streams, role)
			streamCommands = append(streamCommands, streamProbeCommands{
				tradingPaused: paused,
				account:       account,
				role:          role,
				streamKey:     streamKey,
				checkpoint:    checkpoints[streamKey],
			})
		}
		heartbeatCommands = append(heartbeatCommands, heartbeatProbeCommand{
			tradingPaused: paused,
			account:       account,
			stream:        streams.HB,
		})
	}
	return streamCommands, heartbeatCommands
}

func (service *RuntimeObservability) monitoringWindow(ctx context.Context, now time.Time) (bool, string, market.TradingDayStatus) {
	var status market.TradingDayStatus
	var calendarErr error
	if service.calendar != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		status, calendarErr = service.calendar.TradingDayStatus(checkCtx, now.Format("2006-01-02"))
	} else {
		calendarErr = errors.New("calendar unavailable")
	}

	if service.cfg.Service.Environment == config.EnvironmentTest {
		hasTestSchedule := false
		for _, account := range service.cfg.Accounts {
			if !account.Enabled || account.OrderEntrySchedule == nil {
				continue
			}
			hasTestSchedule = true
			active, _, err := account.OrderEntrySchedule.ActiveAt(now)
			if err != nil {
				return false, "test_counter_schedule_invalid", status
			}
			if active {
				return true, "test_counter_session", status
			}
		}
		if hasTestSchedule {
			return false, "test_counter_off_hours", status
		}
	}

	if calendarErr != nil || !status.IsTradingDayKnown {
		return false, "calendar_unavailable", status
	}
	if !status.IsTradingDay {
		return false, "non_trading_day", status
	}
	hour, minute, _ := now.Clock()
	minutes := hour*60 + minute
	if minutes < monitoringStartMinute || minutes >= monitoringEndMinute {
		return false, "off_hours", status
	}
	return true, "trading_session", status
}

func (service *RuntimeObservability) streamStatus(monitoringActive bool, command streamProbeCommands) StreamRuntimeStatus {
	checkpoint := command.checkpoint
	status := StreamRuntimeStatus{
		AccountID:      command.account.AccountID,
		BrokerID:       command.account.BrokerID,
		GatewayID:      command.account.GatewayID,
		Role:           command.role,
		StreamKey:      command.streamKey,
		CheckpointID:   checkpoint.LastStreamID,
		Lag:            -1,
		Status:         "unknown",
		LastError:      checkpoint.LastError,
		ProcessedCount: checkpoint.ProcessedCount,
		ErrorCount:     checkpoint.ErrorCount,
		CheckpointMeta: checkpoint.Metadata,
	}
	if checkpoint.LastError != "" {
		status.ActiveError = map[string]any{"code": "CHECKPOINT_ERROR", "message": checkpoint.LastError, "stream_id": checkpointErrorStreamID(checkpoint.Metadata, checkpoint.LastError)}
	}
	if value, exists := checkpoint.Metadata["active_error"]; exists {
		status.ActiveError, _ = value.(map[string]any)
	}
	status.LastRecoveredError, _ = checkpoint.Metadata["last_recovered_error"].(map[string]any)
	if !checkpoint.LastProcessedAt.IsZero() {
		lastConsumedAt := checkpoint.LastProcessedAt
		status.LastConsumedAt = &lastConsumedAt
	}
	if command.info == nil {
		status.LastError = firstNonEmpty(status.LastError, "redis probe unavailable")
		return status
	}
	info, err := command.info.Result()
	if err != nil {
		if isMissingStream(err) {
			status.Lag = 0
			status.Status = "idle"
			return status
		}
		status.LastError = firstNonEmpty(status.LastError, "redis stream info failed")
		return status
	}
	status.Exists = true
	status.Length = info.Length
	status.LatestStreamID = info.LastGeneratedID
	if latestAt := producedAtFromStreamID(info.LastGeneratedID); !latestAt.IsZero() {
		status.LatestAt = &latestAt
	}
	checkpointID := strings.TrimSpace(checkpoint.LastStreamID)
	lagLimit := service.cfg.Operations.LagCriticalEntries + 1
	switch {
	case command.role == SuffixHB:
		status.Lag = 0
	case checkpointID == "":
		status.Lag = info.Length
		if lagLimit > 0 && status.Lag >= lagLimit {
			status.Lag = lagLimit
			status.LagCapped = true
		}
	case info.LastGeneratedID == checkpointID:
		status.Lag = 0
	case command.lag != nil:
		if lag, err := command.lag.Int64(); err == nil {
			status.Lag = lag
			if lagLimit > 0 && status.Lag >= lagLimit {
				status.LagCapped = true
			}
		}
	case info.Length == 0:
		status.Lag = 0
	}

	switch {
	case command.tradingPaused && status.Lag == 0 && status.readOnlyLoginFailure():
		// Keep the checkpoint intact; a pause is not evidence of recovery.
		status.Status = "trading_paused"
		status.CheckpointErrorState = "paused_login"
	case status.ActiveError != nil:
		status.Status = "error"
	case status.Lag < 0:
		status.Status = "unknown"
	case status.Lag >= service.cfg.Operations.LagCriticalEntries:
		status.Status = "critical"
	case status.Lag >= service.cfg.Operations.LagWarningEntries:
		status.Status = "warning"
	case status.Lag == 0 && status.LatestAt == nil:
		status.Status = "idle"
	default:
		status.Status = "ok"
	}
	if !monitoringActive {
		status.Status = "off_hours"
	}
	return status
}

func (s StreamRuntimeStatus) readOnlyLoginFailure() bool {
	if s.Role != SuffixReply || s.ActiveError["code"] != "BROKER_NOT_READY" {
		return false
	}
	switch s.ActiveError["action"] {
	case ActionAccountAsset, ActionAccountPositions, ActionOrderList, ActionFillList, ActionFeeList:
		return true
	}
	return false
}

func (service *RuntimeObservability) gatewayStatus(
	now time.Time,
	monitoringActive bool,
	command heartbeatProbeCommand,
	issue ledger.GatewayIssue,
) GatewayRuntimeStatus {
	var payload heartbeatPayload
	var producedAt time.Time
	if !command.tradingPaused && command.latest != nil {
		messages, err := command.latest.Result()
		if err == nil && len(messages) > 0 {
			envelope, decodeErr := DecodeEntry(command.stream, messages[0].ID, messages[0].Values)
			if decodeErr == nil {
				_ = json.Unmarshal(envelope.Payload, &payload)
				producedAt = envelope.ProducedAt
				if command.account.BrokerID == "huaxin" {
					body, _ := bodyString(messages[0].Values["body"])
					payload.tradeDate = huaxinCounterDate(body)
				}
			}
		}
	}
	return service.evaluateGateway(now, monitoringActive, command, issue, payload, producedAt)
}

func (service *RuntimeObservability) evaluateGateway(now time.Time, monitoringActive bool, command heartbeatProbeCommand,
	issue ledger.GatewayIssue, payload heartbeatPayload, producedAt time.Time,
) GatewayRuntimeStatus {
	status := GatewayRuntimeStatus{
		AccountID: command.account.AccountID,
		Alias:     command.account.Alias,
		BrokerID:  command.account.BrokerID,
		GatewayID: command.account.GatewayID,
		Status:    "unknown",
	}
	if command.tradingPaused {
		status.Status = "trading_paused"
		service.applyOrderEntryReadiness(&status, command.account, now)
		status.OrderEntrySource = "relay_account_config"
		return status
	}
	status.ComponentID = payload.ComponentID
	status.ComponentRole = payload.ComponentRole
	status.CounterSessionID = strings.TrimSpace(payload.CounterSessionID)
	status.State = payload.State
	status.StateText = payload.StateText
	status.RedisReady = payload.RedisReady
	status.BrokerReady = payload.BrokerReady
	status.OrderSnapshotReady = payload.OrderSnapshotReady
	status.AcceptingTradeCommands = payload.AcceptingTradeCommands
	status.AcceptingCancelCommands = payload.AcceptingCancelCommands
	status.CredentialStatus = strings.TrimSpace(payload.CredentialStatus)
	status.CredentialVersion = payload.CredentialVersion
	status.CredentialKeyID = strings.TrimSpace(payload.CredentialKeyID)
	status.CredentialSource = strings.TrimSpace(payload.CredentialSource)
	status.ManagedAccountID = strings.TrimSpace(payload.ManagedAccountID)
	status.PendingTrades = payload.PendingTradeCount
	status.PendingQueries = payload.PendingQueryCount
	if !producedAt.IsZero() {
		lastHeartbeatAt := producedAt
		status.LastHeartbeatAt = &lastHeartbeatAt
		status.HeartbeatAgeSecs = maxInt64(0, int64(now.Sub(lastHeartbeatAt).Seconds()))
		if age := now.Sub(lastHeartbeatAt); age >= -time.Second && age <= time.Duration(service.cfg.Operations.HeartbeatStaleSeconds)*time.Second &&
			status.State == "UP" && boolIsTrue(status.BrokerReady) && boolIsTrue(status.RedisReady) &&
			status.ManagedAccountID == command.account.AccountID && status.CounterSessionID != "" {
			status.TradeDate = payload.tradeDate
		}
	}
	if !issue.ReceivedAt.IsZero() {
		status.LastIssueCode = issue.Code
		status.LastIssueMessage = issue.Message
		lastIssueAt := issue.ReceivedAt
		status.LastIssueAt = &lastIssueAt
		status.BrokerNotReady = monitoringActive && now.Sub(issue.ReceivedAt) <= 5*time.Minute
	}
	if !monitoringActive {
		status.Status = "off_hours"
	} else {
		state := strings.ToUpper(strings.TrimSpace(status.State))
		stateText := strings.ToLower(strings.TrimSpace(status.StateText))
		credentialStatus := strings.ToLower(strings.TrimSpace(status.CredentialStatus))
		switch {
		case stateText == "credential_not_ready" || (credentialStatus != "" && credentialStatus != "loaded"):
			status.Status = "credential_not_ready"
		case credentialStatus == "loaded" && (status.ManagedAccountID == "" || status.ManagedAccountID != command.account.AccountID):
			status.Status = "credential_identity_mismatch"
		case credentialStatus == "loaded" && (status.CredentialVersion < 1 || status.CredentialKeyID == "" || status.CredentialSource != "relay_redis_encrypted"):
			status.Status = "credential_metadata_invalid"
		case status.BrokerNotReady || boolIsFalse(status.BrokerReady) || stateText == "broker_not_ready":
			status.Status = "broker_not_ready"
		case strings.Contains(stateText, "reconnect") || strings.Contains(state, "RECONNECT"):
			status.Status = "reconnecting"
		case status.LastHeartbeatAt == nil:
			status.Status = "missing"
		case status.HeartbeatAgeSecs > int64(service.cfg.Operations.HeartbeatStaleSeconds):
			status.Status = "stale"
		case state == "UP" &&
			!boolIsFalse(status.RedisReady) &&
			!boolIsFalse(status.OrderSnapshotReady) &&
			!boolIsFalse(status.AcceptingTradeCommands) &&
			!boolIsFalse(status.AcceptingCancelCommands):
			status.Status = "online"
		default:
			status.Status = "degraded"
		}
	}
	service.applyOrderEntryReadiness(&status, command.account, now)
	return status
}

func (service *RuntimeObservability) applyOrderEntryReadiness(
	status *GatewayRuntimeStatus,
	account config.AccountRouteConfig,
	now time.Time,
) {
	status.OrderEntryObservedAt = now
	status.OrderEntrySource = "oc_heartbeat"
	status.BrokerSessionState = "blocked"
	if account.OrderEntrySchedule != nil {
		status.CounterMode = strings.TrimSpace(account.OrderEntrySchedule.CounterMode)
		status.OrderEntryTimezone = strings.TrimSpace(account.OrderEntrySchedule.Timezone)
		status.OrderEntrySource = "oc_heartbeat+configured_test_schedule"
	}
	if !account.TradingEnabled {
		status.OrderEntryBlockReason = "RELAY_TRADING_DISABLED"
		return
	}
	if status.LastHeartbeatAt == nil {
		status.BrokerSessionState = "disconnected"
		status.OrderEntryBlockReason = "HEARTBEAT_MISSING"
		return
	}
	if status.HeartbeatAgeSecs > int64(service.cfg.Operations.HeartbeatStaleSeconds) {
		status.BrokerSessionState = "disconnected"
		status.OrderEntryBlockReason = "HEARTBEAT_STALE"
		return
	}
	state := strings.ToUpper(strings.TrimSpace(status.State))
	stateText := strings.ToLower(strings.TrimSpace(status.StateText))
	credentialStatus := strings.ToLower(strings.TrimSpace(status.CredentialStatus))
	if stateText == "credential_not_ready" || (credentialStatus != "" && credentialStatus != "loaded") {
		status.OrderEntryBlockReason = "OC_CREDENTIAL_NOT_READY"
		return
	}
	if credentialStatus == "loaded" && (status.ManagedAccountID == "" || status.ManagedAccountID != account.AccountID) {
		status.OrderEntryBlockReason = "OC_CREDENTIAL_IDENTITY_MISMATCH"
		return
	}
	if credentialStatus == "loaded" && (status.CredentialVersion < 1 || status.CredentialKeyID == "" || status.CredentialSource != "relay_redis_encrypted") {
		status.OrderEntryBlockReason = "OC_CREDENTIAL_METADATA_INVALID"
		return
	}
	if status.BrokerNotReady || stateText == "broker_not_ready" ||
		boolIsFalse(status.RedisReady) || boolIsFalse(status.BrokerReady) ||
		strings.Contains(stateText, "reconnect") || strings.Contains(state, "RECONNECT") {
		status.BrokerSessionState = "disconnected"
		status.OrderEntryBlockReason = "BROKER_DISCONNECTED"
		return
	}
	if !boolIsTrue(status.AcceptingTradeCommands) {
		status.OrderEntryBlockReason = "OC_TRADE_COMMANDS_PAUSED"
		return
	}
	if state != "UP" || !boolIsTrue(status.RedisReady) || !boolIsTrue(status.BrokerReady) {
		status.BrokerSessionState = "starting"
		status.OrderEntryBlockReason = "OC_STARTING"
		return
	}
	if !boolIsTrue(status.OrderSnapshotReady) {
		status.BrokerSessionState = "starting"
		status.OrderEntryBlockReason = "ORDER_SNAPSHOT_NOT_READY"
		return
	}
	if account.OrderEntrySchedule != nil {
		active, next, err := account.OrderEntrySchedule.ActiveAt(now)
		if !next.IsZero() {
			status.OrderEntryNextChangeAt = &next
		}
		if err != nil {
			status.OrderEntryBlockReason = "ORDER_ENTRY_SCHEDULE_INVALID"
			return
		}
		if !active {
			status.OrderEntryBlockReason = "OUTSIDE_TEST_COUNTER_WINDOW"
			return
		}
	}
	status.OrderEntryReady = true
	status.BrokerSessionState = "ready"
}

func boolIsFalse(value *bool) bool {
	return value != nil && !*value
}

func boolIsTrue(value *bool) bool {
	return value != nil && *value
}

func maxInt64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
