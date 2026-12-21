package redisstream

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/timeutil"
)

func TestMonitoringWindowUsesTradingCalendarAndSession(t *testing.T) {
	location := timeutil.Location()
	service := &RuntimeObservability{
		calendar: fakeTradingCalendar{status: market.TradingDayStatus{
			IsTradingDay:      true,
			IsTradingDayKnown: true,
		}},
	}

	active, reason, tradingDay := service.monitoringWindow(
		context.Background(),
		time.Date(2026, 7, 30, 10, 0, 0, 0, location),
	)
	if !active || reason != "trading_session" || !tradingDay.IsTradingDayKnown || !tradingDay.IsTradingDay {
		t.Fatalf("monitoring window = %v %q %+v", active, reason, tradingDay)
	}

	active, reason, _ = service.monitoringWindow(
		context.Background(),
		time.Date(2026, 7, 30, 15, 29, 0, 0, location),
	)
	if !active || reason != "trading_session" {
		t.Fatalf("post-close monitoring window = %v %q", active, reason)
	}

	active, reason, _ = service.monitoringWindow(
		context.Background(),
		time.Date(2026, 7, 30, 15, 30, 0, 0, location),
	)
	if active || reason != "off_hours" {
		t.Fatalf("off-hours monitoring window = %v %q", active, reason)
	}
}

func TestMonitoringWindowUsesConfiguredTestCounterSchedule(t *testing.T) {
	location := timeutil.Location()
	schedule := &config.OrderEntryScheduleConfig{
		CounterMode: "huaxin_7x24_test",
		Timezone:    "Asia/Shanghai",
		Windows: []config.OrderEntryWindowConfig{
			{Start: "13:15", End: "13:25"},
			{Start: "13:30", End: "15:30"},
		},
	}
	service := &RuntimeObservability{
		cfg: config.Config{
			Service: config.ServiceConfig{Environment: config.EnvironmentTest},
			Accounts: []config.AccountRouteConfig{{
				AccountID: "a1", Enabled: true, OrderEntrySchedule: schedule,
			}},
		},
		calendar: fakeTradingCalendar{status: market.TradingDayStatus{
			IsTradingDay:      false,
			IsTradingDayKnown: true,
		}},
	}

	active, reason, _ := service.monitoringWindow(
		context.Background(),
		time.Date(2026, 9, 20, 13, 14, 44, 0, location),
	)
	if active || reason != "test_counter_off_hours" {
		t.Fatalf("test counter before window = %v %q", active, reason)
	}
	active, reason, _ = service.monitoringWindow(
		context.Background(),
		time.Date(2026, 9, 20, 13, 15, 0, 0, location),
	)
	if !active || reason != "test_counter_session" {
		t.Fatalf("test counter window = %v %q", active, reason)
	}
}

func TestStreamStatusUsesRealLagThresholdsAndSuppressesOffHours(t *testing.T) {
	ctx := context.Background()
	service := &RuntimeObservability{cfg: config.Config{
		Operations: config.OperationsConfig{
			LagWarningEntries:  10,
			LagCriticalEntries: 100,
		},
	}}
	info := redis.NewXInfoStreamCmd(ctx, "relay:prod:v1:huaxin:a1:event")
	info.SetVal(&redis.XInfoStream{Length: 200, LastGeneratedID: "1785308335135-0"})
	lag := redis.NewCmd(ctx)
	lag.SetVal(int64(25))
	command := streamProbeCommands{
		account: config.AccountRouteConfig{
			AccountID: "a1",
			BrokerID:  "huaxin",
			GatewayID: "a1",
		},
		role:      SuffixEvent,
		streamKey: "relay:prod:v1:huaxin:a1:event",
		checkpoint: ledger.StreamCheckpoint{
			LastStreamID: "1785308000000-0",
		},
		info: info,
		lag:  lag,
	}

	status := service.streamStatus(true, command)
	if status.Status != "warning" || status.Lag != 25 {
		t.Fatalf("stream status = %+v", status)
	}
	status = service.streamStatus(false, command)
	if status.Status != "off_hours" || status.Lag != 25 {
		t.Fatalf("off-hours stream status = %+v", status)
	}
}

type pauseMonitorStore struct {
	ObservabilityStore
	events        []ledger.AccountLifecycleEvent
	err           error
	monitored     []string
	heartbeatKeys []string
}

func (s *pauseMonitorStore) ListAccountLifecycleEvents(_ context.Context, env, id string) ([]ledger.AccountLifecycleEvent, error) {
	if env != "production" || id != "paused" {
		return nil, nil
	}
	return s.events, s.err
}

func (s *pauseMonitorStore) ListStreamCheckpoints(context.Context) ([]ledger.StreamCheckpoint, error) {
	return nil, nil
}

func (s *pauseMonitorStore) DeadLetterStatusCounts(context.Context) (map[string]int64, error) {
	return nil, nil
}

func (s *pauseMonitorStore) LatestBrokerNotReady(_ context.Context, _ time.Time, accounts []string) (map[string]ledger.GatewayIssue, error) {
	s.monitored = accounts
	return nil, nil
}

func (s *pauseMonitorStore) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (s *pauseMonitorStore) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (s *pauseMonitorStore) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(_ context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			switch c := cmd.(type) {
			case *redis.XMessageSliceCmd:
				s.heartbeatKeys = append(s.heartbeatKeys, c.Args()[1].(string))
			case *redis.XInfoStreamCmd:
				c.SetVal(&redis.XInfoStream{})
			}
		}
		return nil
	}
}

func TestPausedAccountSkipsOnlyLoginProbes(t *testing.T) {
	resume := "10:30"
	store := &pauseMonitorStore{events: []ledger.AccountLifecycleEvent{
		{EffectiveDate: "2026-12-08", Action: "trading_paused"},
		{EffectiveDate: "2026-12-14", EffectiveTime: &resume, Action: "trading_resumed"},
	}}
	client := redis.NewClient(&redis.Options{})
	defer client.Close()
	client.AddHook(store)
	service := &RuntimeObservability{
		cfg: config.Config{
			Service: config.ServiceConfig{Environment: config.EnvironmentProduction},
			Accounts: []config.AccountRouteConfig{
				{AccountID: "paused", Enabled: true, StreamPrefix: "a"},
				{AccountID: "readonly", Enabled: true, StreamPrefix: "b"},
			},
			Operations: config.OperationsConfig{LagWarningEntries: 10, LagCriticalEntries: 100},
		},
		calendar: fakeTradingCalendar{status: market.TradingDayStatus{IsTradingDay: true, IsTradingDayKnown: true}},
		client:   client,
		store:    store,
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, timeutil.Location())
	snapshot := service.buildSnapshot(context.Background(), now)
	if len(store.monitored) != 1 || store.monitored[0] != "readonly" || len(store.heartbeatKeys) != 1 || store.heartbeatKeys[0] != "b:hb" {
		t.Fatalf("login probes: accounts=%v keys=%v", store.monitored, store.heartbeatKeys)
	}
	g := snapshot.Gateways[0]
	if g.Status != "trading_paused" || g.OrderEntryReady || g.OrderEntryBlockReason != "RELAY_TRADING_DISABLED" || g.BrokerReady != nil ||
		snapshot.Summary.GatewaysPaused != 1 || snapshot.Summary.GatewaysAttention != 1 || snapshot.Summary.GatewaysOnline != 0 || len(snapshot.Streams) != 8 {
		t.Fatalf("paused gateway=%+v summary=%+v", g, snapshot.Summary)
	}
	route := service.cfg.Accounts[0]
	if paused, err := service.loginCheckPaused(context.Background(), route, now.Add(30*time.Minute).UTC()); err != nil || paused {
		t.Fatal("an effective resume must restore monitoring")
	}
	route.TradingEnabled = true
	if paused, err := service.loginCheckPaused(context.Background(), route, now); err != nil || paused {
		t.Fatal("pause history must not hide a trading route")
	}
	route.TradingEnabled = false
	service.cfg.Service.Environment = config.EnvironmentTest
	if paused, err := service.loginCheckPaused(context.Background(), route, now); err != nil || paused {
		t.Fatal("production history must not affect test accounts")
	}
	service.cfg.Service.Environment = config.EnvironmentProduction
	store.err = context.DeadlineExceeded
	snapshot = service.buildSnapshot(context.Background(), now)
	if len(snapshot.Errors) != 1 || snapshot.Summary.GatewaysPaused != 0 || snapshot.Summary.GatewaysAttention != 2 {
		t.Fatalf("missing lifecycle evidence must not silence monitoring: %+v", snapshot.Summary)
	}
}

func TestPausedLoginErrorRemainsAuditable(t *testing.T) {
	ctx := context.Background()
	service := &RuntimeObservability{cfg: config.Config{Operations: config.OperationsConfig{LagWarningEntries: 10, LagCriticalEntries: 100}}}
	info := redis.NewXInfoStreamCmd(ctx, "test:reply")
	info.SetVal(&redis.XInfoStream{Length: 1, LastGeneratedID: "1-0"})
	active := map[string]any{"code": "BROKER_NOT_READY", "action": ActionAccountPositions}
	cmd := streamProbeCommands{tradingPaused: true, role: SuffixReply, info: info,
		checkpoint: ledger.StreamCheckpoint{LastStreamID: "1-0", LastError: "original error", Metadata: map[string]any{"active_error": active}}}
	got := service.streamStatus(true, cmd)
	afterHours := service.streamStatus(false, cmd)
	snapshot := RuntimeSnapshot{Streams: []StreamRuntimeStatus{afterHours}}
	snapshot.describeCheckpointErrors()
	if afterHours.Status != "off_hours" || snapshot.Summary.CheckpointErrors.PausedLogin != 1 {
		t.Fatalf("pause lost outside monitoring hours: %+v", snapshot)
	}
	if got.Status != "trading_paused" || got.ActiveError["code"] != "BROKER_NOT_READY" || got.LastError != "original error" {
		t.Fatalf("pause must not clear the checkpoint: %+v", got)
	}
	for _, tc := range []struct {
		paused             bool
		code, action, role string
	}{
		{false, "BROKER_NOT_READY", ActionAccountPositions, SuffixReply},
		{true, "BROKER_NOT_READY", ActionOrderSubmit, SuffixReply},
		{true, "BROKER_NOT_READY", ActionAccountPositions, SuffixEvent},
		{true, "CHECKPOINT_ERROR", ActionAccountPositions, SuffixReply},
		{true, "MULTIPLE_CHECKPOINT_ERRORS", ActionAccountPositions, SuffixReply},
	} {
		cmd.tradingPaused, cmd.role = tc.paused, tc.role
		active["code"], active["action"] = tc.code, tc.action
		if got := service.streamStatus(true, cmd); got.Status != "error" {
			t.Errorf("unexpectedly suppressed %+v", tc)
		}
	}
	active["code"] = "BROKER_NOT_READY"
	cmd.checkpoint.LastStreamID = ""
	if got := service.streamStatus(true, cmd); got.Lag != 1 || got.Status != "error" {
		t.Fatalf("backlog must remain visible: %+v", got)
	}
}

func TestGatewayStatusClassifiesHeartbeatAndBrokerNotReady(t *testing.T) {
	location := timeutil.Location()
	now := time.Date(2026, 7, 30, 10, 0, 20, 0, location)
	payload, err := json.Marshal(map[string]any{
		"component_id":              "oc.huaxin.a1",
		"component_role":            "broker_trader_gateway",
		"counter_session_id":        "session-20260730-a",
		"trade_date":                "20460816",
		"managed_account_id":        "a1",
		"state":                     "UP",
		"state_text":                "running",
		"redis_ready":               true,
		"broker_ready":              true,
		"order_snapshot_ready":      true,
		"accepting_trade_commands":  true,
		"accepting_cancel_commands": true,
		"pending_trade_count":       1,
		"pending_query_count":       0,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"protocol":     Protocol,
		"message_type": "heartbeat",
		"message_id":   "hb-1",
		"trade_date":   "20460816",
		"produced_at":  now.Add(-5 * time.Second).Format(time.RFC3339Nano),
		"payload":      json.RawMessage(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := redis.NewXMessageSliceCmd(context.Background())
	latest.SetVal([]redis.XMessage{{
		ID:     "1785308335135-0",
		Values: map[string]any{"body": string(body)},
	}})
	service := &RuntimeObservability{cfg: config.Config{
		Operations: config.OperationsConfig{HeartbeatStaleSeconds: 30},
	}}
	command := heartbeatProbeCommand{
		account: config.AccountRouteConfig{
			AccountID:      "a1",
			Alias:          "生产账户",
			BrokerID:       "huaxin",
			GatewayID:      "a1",
			Enabled:        true,
			TradingEnabled: true,
		},
		stream: "relay:prod:v1:huaxin:a1:hb",
		latest: latest,
	}

	status := service.gatewayStatus(now, true, command, ledger.GatewayIssue{})
	if status.Status != "online" || status.PendingTrades != 1 || status.HeartbeatAgeSecs != 5 ||
		status.BrokerReady == nil || !*status.BrokerReady ||
		status.AcceptingCancelCommands == nil || !*status.AcceptingCancelCommands ||
		!status.OrderEntryReady || status.BrokerSessionState != "ready" ||
		status.CounterSessionID != "session-20260730-a" || status.CounterMode != "" || status.TradeDate != "2046-08-16" {
		t.Fatalf("gateway status = %+v", status)
	}
	if stale := service.gatewayStatus(now.Add(time.Minute), true, command, ledger.GatewayIssue{}); stale.TradeDate != "" {
		t.Fatal("stale heartbeat retained a current counter date")
	}
	other := command
	other.account.AccountID = "other"
	if sibling := service.gatewayStatus(now, true, other, ledger.GatewayIssue{}); sibling.TradeDate != "" {
		t.Fatal("another account inherited a counter date")
	}

	status = service.gatewayStatus(now, true, command, ledger.GatewayIssue{
		AccountID:  "a1",
		Code:       "BROKER_NOT_READY",
		Message:    "login pending",
		ReceivedAt: now.Add(-time.Minute),
	})
	if status.Status != "broker_not_ready" || !status.BrokerNotReady {
		t.Fatalf("broker not ready status = %+v", status)
	}
}

func TestGatewayStatusUsesOCLatchedOrderEntryState(t *testing.T) {
	location := timeutil.Location()
	now := time.Date(2026, 9, 17, 15, 42, 0, 0, location)
	payload, err := json.Marshal(map[string]any{
		"component_id":              "oc.huaxin.a1",
		"component_role":            "broker_trader_gateway",
		"counter_session_id":        "hxproc-current",
		"state":                     "DEGRADED",
		"state_text":                "counter_order_entry_not_ready",
		"redis_ready":               true,
		"broker_ready":              true,
		"order_snapshot_ready":      true,
		"accepting_trade_commands":  false,
		"accepting_cancel_commands": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"protocol":     Protocol,
		"message_type": "heartbeat",
		"message_id":   "hb-test-counter-state-reject",
		"produced_at":  now.Add(-5 * time.Second).Format(time.RFC3339Nano),
		"payload":      json.RawMessage(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := redis.NewXMessageSliceCmd(context.Background())
	latest.SetVal([]redis.XMessage{{
		ID:     "1789630915000-0",
		Values: map[string]any{"body": string(body)},
	}})
	schedule := &config.OrderEntryScheduleConfig{
		CounterMode: "huaxin_7x24_test",
		Timezone:    "Asia/Shanghai",
		Windows: []config.OrderEntryWindowConfig{
			{Start: "15:40", End: "17:40"},
		},
	}
	service := &RuntimeObservability{cfg: config.Config{
		Service:    config.ServiceConfig{Environment: config.EnvironmentTest},
		Operations: config.OperationsConfig{HeartbeatStaleSeconds: 600},
	}}
	command := heartbeatProbeCommand{
		account: config.AccountRouteConfig{
			AccountID: "a1", BrokerID: "huaxin", GatewayID: "a1", Enabled: true, TradingEnabled: true,
			OrderEntrySchedule: schedule,
		},
		stream: "relay:prod:v1:huaxin:a1:hb",
		latest: latest,
	}
	status := service.gatewayStatus(now, true, command, ledger.GatewayIssue{})
	if status.OrderEntryReady || status.Status != "degraded" ||
		status.BrokerSessionState != "blocked" ||
		status.OrderEntryBlockReason != "OC_TRADE_COMMANDS_PAUSED" ||
		status.OrderEntrySource != "oc_heartbeat+configured_test_schedule" {
		t.Fatalf("OC latched order-entry status = %+v", status)
	}
}

func TestGatewayStatusBlocksCredentialFailuresAndIdentityMismatch(t *testing.T) {
	location := timeutil.Location()
	now := time.Date(2026, 9, 18, 10, 0, 0, 0, location)
	buildStatus := func(t *testing.T, payload map[string]any) GatewayRuntimeStatus {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"protocol": Protocol, "message_type": "heartbeat", "message_id": "hb-credential",
			"produced_at": now.Add(-time.Second).Format(time.RFC3339Nano), "payload": payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		latest := redis.NewXMessageSliceCmd(context.Background())
		latest.SetVal([]redis.XMessage{{ID: "1789700000000-0", Values: map[string]any{"body": string(body)}}})
		service := &RuntimeObservability{cfg: config.Config{Operations: config.OperationsConfig{HeartbeatStaleSeconds: 30}}}
		return service.gatewayStatus(now, true, heartbeatProbeCommand{
			account: config.AccountRouteConfig{AccountID: "501000114077", BrokerID: "huaxin", GatewayID: "501000114077", TradingEnabled: true},
			stream:  "relay:test:v1:huaxin:501000114077:hb", latest: latest,
		}, ledger.GatewayIssue{})
	}

	base := map[string]any{
		"state": "DEGRADED", "state_text": "credential_not_ready", "redis_ready": true,
		"broker_ready": false, "order_snapshot_ready": false, "accepting_trade_commands": false,
		"credential_status": "decrypt_failed", "credential_version": 2,
		"credential_key_id": "hx-test-202609", "credential_source": "relay_redis_encrypted",
		"managed_account_id": "501000114077",
	}
	status := buildStatus(t, base)
	if status.Status != "credential_not_ready" || status.OrderEntryReady ||
		status.OrderEntryBlockReason != "OC_CREDENTIAL_NOT_READY" || status.CredentialVersion != 2 {
		t.Fatalf("credential failure status = %+v", status)
	}

	base["state"] = "UP"
	base["state_text"] = "running"
	base["broker_ready"] = true
	base["order_snapshot_ready"] = true
	base["accepting_trade_commands"] = true
	base["accepting_cancel_commands"] = true
	base["credential_status"] = "loaded"
	base["managed_account_id"] = "307000051387"
	status = buildStatus(t, base)
	if status.Status != "credential_identity_mismatch" || status.OrderEntryReady || status.OrderEntryBlockReason != "OC_CREDENTIAL_IDENTITY_MISMATCH" {
		t.Fatalf("credential identity mismatch status = %+v", status)
	}
}

func TestGatewayStatusUsesOCV12ReadinessFlags(t *testing.T) {
	location := timeutil.Location()
	now := time.Date(2026, 7, 30, 9, 1, 10, 0, location)
	payload, err := json.Marshal(map[string]any{
		"component_id":              "oc.huaxin.a1",
		"component_role":            "broker_trader_gateway",
		"state":                     "DEGRADED",
		"state_text":                "initial_order_sync_pending",
		"redis_ready":               true,
		"broker_ready":              true,
		"order_snapshot_ready":      false,
		"accepting_trade_commands":  true,
		"accepting_cancel_commands": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"protocol":     Protocol,
		"message_type": "heartbeat",
		"message_id":   "hb-v12",
		"produced_at":  now.Add(-time.Second).Format(time.RFC3339Nano),
		"payload":      json.RawMessage(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := redis.NewXMessageSliceCmd(context.Background())
	latest.SetVal([]redis.XMessage{{
		ID:     "1785308335135-0",
		Values: map[string]any{"body": string(body)},
	}})
	service := &RuntimeObservability{cfg: config.Config{
		Operations: config.OperationsConfig{HeartbeatStaleSeconds: 30},
	}}
	status := service.gatewayStatus(now, true, heartbeatProbeCommand{
		account: config.AccountRouteConfig{AccountID: "a1", BrokerID: "huaxin", GatewayID: "a1"},
		stream:  "relay:prod:v1:huaxin:a1:hb",
		latest:  latest,
	}, ledger.GatewayIssue{})

	if status.Status != "degraded" || status.OrderSnapshotReady == nil || *status.OrderSnapshotReady ||
		status.AcceptingCancelCommands == nil || *status.AcceptingCancelCommands {
		t.Fatalf("gateway v1.2 readiness status = %+v", status)
	}
}

func TestGatewayStatusCombinesHeartbeatWithTestCounterSchedule(t *testing.T) {
	location := timeutil.Location()
	now := time.Date(2026, 9, 15, 13, 14, 44, 0, location)
	payload, err := json.Marshal(map[string]any{
		"component_id":              "oc.huaxin.a1",
		"component_role":            "broker_trader_gateway",
		"counter_session_id":        "session-20260915-a",
		"state":                     "UP",
		"state_text":                "running",
		"redis_ready":               true,
		"broker_ready":              true,
		"order_snapshot_ready":      true,
		"accepting_trade_commands":  true,
		"accepting_cancel_commands": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"protocol":     Protocol,
		"message_type": "heartbeat",
		"message_id":   "hb-test-counter",
		"produced_at":  now.Add(-time.Second).Format(time.RFC3339Nano),
		"payload":      json.RawMessage(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := redis.NewXMessageSliceCmd(context.Background())
	latest.SetVal([]redis.XMessage{{
		ID:     "1789449283000-0",
		Values: map[string]any{"body": string(body)},
	}})
	schedule := &config.OrderEntryScheduleConfig{
		CounterMode: "huaxin_7x24_test",
		Timezone:    "Asia/Shanghai",
		Windows: []config.OrderEntryWindowConfig{
			{Start: "13:15", End: "13:25"},
			{Start: "13:30", End: "15:30"},
		},
	}
	service := &RuntimeObservability{cfg: config.Config{
		Operations: config.OperationsConfig{HeartbeatStaleSeconds: 30},
	}}
	command := heartbeatProbeCommand{
		account: config.AccountRouteConfig{
			AccountID:          "a1",
			BrokerID:           "huaxin",
			GatewayID:          "a1",
			Enabled:            true,
			TradingEnabled:     true,
			OrderEntrySchedule: schedule,
		},
		stream: "relay:prod:v1:huaxin:a1:hb",
		latest: latest,
	}

	status := service.gatewayStatus(now, false, command, ledger.GatewayIssue{})
	if status.OrderEntryReady || status.BrokerSessionState != "blocked" ||
		status.OrderEntryBlockReason != "OUTSIDE_TEST_COUNTER_WINDOW" ||
		status.OrderEntryNextChangeAt == nil ||
		status.OrderEntryNextChangeAt.Format(time.RFC3339) != "2026-09-15T13:15:00+08:00" {
		t.Fatalf("before test window status = %+v", status)
	}

	now = time.Date(2026, 9, 15, 13, 15, 0, 0, location)
	status = service.gatewayStatus(now, true, command, ledger.GatewayIssue{})
	if !status.OrderEntryReady || status.BrokerSessionState != "ready" ||
		status.OrderEntryBlockReason != "" || status.CounterMode != "huaxin_7x24_test" ||
		status.CounterSessionID != "session-20260915-a" {
		t.Fatalf("inside test window status = %+v", status)
	}
}

func TestStreamLagLuaAgainstConfiguredRedis(t *testing.T) {
	configPath := os.Getenv(config.EnvPath)
	if configPath == "" {
		t.Skip("RELAY_CONFIG_PATH is not set")
	}
	if !filepath.IsAbs(configPath) {
		configPath = filepath.Join("..", "..", configPath)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("load integration config: %v", err)
	}
	options, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		t.Fatalf("parse redis url: %v", err)
	}
	client := redis.NewClient(options)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, account := range cfg.Accounts {
		streamKey := NewStreams(account.StreamPrefix).Event
		info, infoErr := client.XInfoStream(ctx, streamKey).Result()
		if infoErr != nil || info.Length < 2 {
			continue
		}
		const limit = int64(10)
		got, evalErr := client.Eval(ctx, streamLagLua, []string{streamKey}, info.FirstEntry.ID, limit).Int64()
		if evalErr != nil {
			t.Fatalf("evaluate lag script for %s: %v", streamKey, evalErr)
		}
		want := info.Length - 1
		if want > limit {
			want = limit
		}
		if got != want {
			t.Fatalf("lag from first entry for %s = %d, want %d", streamKey, got, want)
		}
		return
	}
	t.Skip("no configured event stream with at least two entries")
}

type fakeTradingCalendar struct {
	status market.TradingDayStatus
	err    error
}

func (calendar fakeTradingCalendar) TradingDayStatus(context.Context, string) (market.TradingDayStatus, error) {
	return calendar.status, calendar.err
}
