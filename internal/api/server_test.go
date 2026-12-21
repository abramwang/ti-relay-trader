package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/credentials"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	relayperformance "ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

func statusConfigWithTradingDay(t *testing.T, isTradingDay bool) config.Config {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metadata/trading-day" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("date") == "" {
			t.Fatal("missing trading-day date query")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"date":                             20260619,
				"is_trading_day":                   isTradingDay,
				"previous_or_current_trading_date": 20260618,
			},
			"meta": map[string]any{"schema_version": "metadata_trading_day_status.v1"},
		})
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	cfg.Market.TimeoutSeconds = 1
	return cfg
}

func TestHealthzEnvelope(t *testing.T) {
	handler := New(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-ID", "req-health")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	var envelope httpx.Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if !envelope.OK {
		t.Fatal("expected ok envelope")
	}
	if envelope.RequestID != "req-health" {
		t.Fatalf("request_id = %q", envelope.RequestID)
	}
}

type fakeCredentialAdmin struct {
	rotated credentials.BrokerCredentials
}

func (fake *fakeCredentialAdmin) Status(_ context.Context, accountID string, _ bool) (credentials.CredentialStatus, error) {
	return credentials.CredentialStatus{
		Environment: "test", BrokerID: "huaxin", AccountID: accountID, Configured: true,
		CredentialVersion: 2, KeyID: "hx-test-202609", DecryptionVerified: true,
	}, nil
}

func (fake *fakeCredentialAdmin) Rotate(_ context.Context, accountID, _ string, plaintext credentials.BrokerCredentials) (credentials.RotationResult, error) {
	fake.rotated = plaintext
	return credentials.RotationResult{
		Environment: "test", BrokerID: "huaxin", AccountID: accountID,
		CredentialVersion: 3, KeyID: "hx-test-202609", RestartRequired: true,
	}, nil
}

func (fake *fakeCredentialAdmin) Disable(_ context.Context, accountID, _ string) (credentials.DisableResult, error) {
	return credentials.DisableResult{Environment: "test", BrokerID: "huaxin", AccountID: accountID, Disabled: true}, nil
}

func TestCredentialAdminRequiresTokenAndNeverEchoesPlaintext(t *testing.T) {
	cfg := config.Default()
	cfg.Operations.CredentialAdminEnabled = true
	cfg.Accounts = []config.AccountRouteConfig{{AccountID: "501000114077", BrokerID: "huaxin", GatewayID: "501000114077"}}
	fake := &fakeCredentialAdmin{}
	token := strings.Repeat("a", 32)
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		CredentialAdmin: fake,
		CredentialToken: token,
	})
	body := `{"account_id":"501000114077","operator":"relay-admin","broker_login_user":"secret-user","broker_password":"secret-password","dynamic_password":"secret-dynamic"}`

	unauthorized := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/rotate", strings.NewReader(body))
	unauthorized.Header.Set("Content-Type", "application/json")
	unauthorizedRecorder := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedRecorder, unauthorized)
	if unauthorizedRecorder.Code != http.StatusForbidden {
		t.Fatalf("unauthorized status = %d", unauthorizedRecorder.Code)
	}
	bareToken := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/rotate", strings.NewReader(body))
	bareToken.Header.Set("Authorization", token)
	bareTokenRecorder := httptest.NewRecorder()
	handler.ServeHTTP(bareTokenRecorder, bareToken)
	if bareTokenRecorder.Code != http.StatusForbidden {
		t.Fatalf("bare token status = %d", bareTokenRecorder.Code)
	}

	request := httptest.NewRequest(http.MethodPost, "/v1/admin/credentials/rotate", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("rotate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	for _, secret := range []string{"secret-user", "secret-password", "secret-dynamic"} {
		if strings.Contains(recorder.Body.String(), secret) {
			t.Fatalf("credential response leaked %q: %s", secret, recorder.Body.String())
		}
	}
	if fake.rotated.BrokerPassword != "secret-password" {
		t.Fatalf("credential manager received %#v", fake.rotated)
	}
}

func TestStatusIncludesDependencyHealth(t *testing.T) {
	cfg := statusConfigWithTradingDay(t, false)
	cfg.Service.Mode = config.ModeDocs
	cfg.Database.DSN = "postgres://configured"
	cfg.Redis.URL = "redis://configured"
	cfg.Jobs = map[string]config.JobConfig{
		"pre_open_init":         {Enabled: true, Schedule: "1 9 * * 1-5"},
		"post_close_capture":    {Enabled: true, Schedule: "1 15 * * 1-5"},
		"post_close_settlement": {Enabled: true, Trigger: "job_success", DependsOn: "post_close_capture"},
		"performance_daily":     {Enabled: true, Trigger: "job_success", DependsOn: "post_close_settlement"},
		"performance_canonical": {
			Enabled:          true,
			Schedule:         "10 17 * * 1-5",
			UpstreamSchedule: "30 16 * * 1-5",
			ReadyDeadline:    "17:05",
			RetryUntil:       "19:10",
		},
	}
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:prod:v1:huaxin:gw-1", Enabled: true, TradingEnabled: true},
		{AccountID: "acct-2", BrokerID: "huaxin", GatewayID: "gw-2", StreamPrefix: "relay:prod:v1:huaxin:gw-2", Enabled: true, Simulated: true},
	}
	dbPinged := false
	redisPinged := false
	jobRuns := &fakeJobRunStore{runs: []ledger.JobRun{
		{
			RunID:           "pre-open-1",
			JobName:         "pre_open_init",
			TargetTradeDate: "2026-06-14",
			Status:          "succeeded",
		},
		{
			RunID:           "canonical-1",
			JobName:         "performance_canonical",
			TargetTradeDate: "2026-06-14",
			Status:          "succeeded",
		},
	}}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{},
		Jobs:   jobRuns,
		DatabasePing: func(_ context.Context) error {
			dbPinged = true
			return nil
		},
		RedisPing: func(_ context.Context) error {
			redisPinged = true
			return nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var envelope struct {
		OK   bool       `json:"ok"`
		Data StatusView `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !envelope.OK || envelope.Data.Status != "ok" || envelope.Data.Mode != string(config.ModeDocs) {
		t.Fatalf("status view = %#v", envelope.Data)
	}
	if envelope.Data.Timezone != "Asia/Shanghai" {
		t.Fatalf("timezone = %q, want Asia/Shanghai", envelope.Data.Timezone)
	}
	if envelope.Data.Environment != string(config.EnvironmentTest) {
		t.Fatalf("environment = %q, want test", envelope.Data.Environment)
	}
	if !dbPinged || !redisPinged {
		t.Fatalf("dependency pings db=%v redis=%v", dbPinged, redisPinged)
	}
	if envelope.Data.Accounts.Configured != 2 || envelope.Data.Accounts.Enabled != 2 || envelope.Data.Accounts.TradingEnabled != 1 || envelope.Data.Accounts.Simulated != 1 {
		t.Fatalf("account summary = %#v", envelope.Data.Accounts)
	}
	if envelope.Data.Dependencies["database"].Status != "ok" || envelope.Data.Dependencies["redis"].Status != "ok" {
		t.Fatalf("dependencies = %#v", envelope.Data.Dependencies)
	}
	if envelope.Data.TradingDay.Timezone != "Asia/Shanghai" || envelope.Data.TradingDay.Phase == "" {
		t.Fatalf("trading day = %#v", envelope.Data.TradingDay)
	}
	if envelope.Data.TradingDay.IsTradingDay == nil || *envelope.Data.TradingDay.IsTradingDay {
		t.Fatalf("trading day is_trading_day = %#v, want false", envelope.Data.TradingDay.IsTradingDay)
	}
	if envelope.Data.TradingDay.Phase != "non_trading" {
		t.Fatalf("trading day phase = %q, want non_trading", envelope.Data.TradingDay.Phase)
	}
	if envelope.Data.TradingDay.PreviousOrCurrentTradingDate != "20260618" || envelope.Data.TradingDay.Source != "meridian" {
		t.Fatalf("trading day meridian fields = %#v", envelope.Data.TradingDay)
	}
	if envelope.Data.JobRuns["pre_open_init"].RunID != "pre-open-1" {
		t.Fatalf("job runs = %#v", envelope.Data.JobRuns)
	}
	if envelope.Data.JobRuns["performance_canonical"].RunID != "canonical-1" {
		t.Fatalf("canonical job run = %#v", envelope.Data.JobRuns)
	}
	wantJobNames := []string{
		"pre_open_init",
		"post_close_capture",
		"post_close_settlement",
		"performance_daily",
		"performance_canonical",
	}
	if strings.Join(jobRuns.latestNames, ",") != strings.Join(wantJobNames, ",") {
		t.Fatalf("latest job names = %#v, want %#v", jobRuns.latestNames, wantJobNames)
	}
	if envelope.Data.Jobs["pre_open_init"].ExpectedTime != "09:01" || envelope.Data.Jobs["post_close_capture"].ExpectedTime != "15:01" {
		t.Fatalf("job schedules = %#v", envelope.Data.Jobs)
	}
	settlementJob := envelope.Data.Jobs["post_close_settlement"]
	if settlementJob.Trigger != "job_success" || settlementJob.DependsOn != "post_close_capture" || settlementJob.ExpectedTime != "" {
		t.Fatalf("settlement job dependency = %#v", settlementJob)
	}
	performanceJob := envelope.Data.Jobs["performance_daily"]
	if performanceJob.Trigger != "job_success" || performanceJob.DependsOn != "post_close_settlement" || performanceJob.ExpectedTime != "" {
		t.Fatalf("performance job dependency = %#v", performanceJob)
	}
	canonicalJob := envelope.Data.Jobs["performance_canonical"]
	if canonicalJob.ExpectedTime != "17:10" || canonicalJob.UpstreamExpectedTime != "16:30" || canonicalJob.ReadyDeadline != "17:05" || canonicalJob.RetryUntil != "19:10" {
		t.Fatalf("canonical job schedule = %#v", canonicalJob)
	}
}

func TestStatusChecksExternalWorkerAndEventBridge(t *testing.T) {
	cfg := statusConfigWithTradingDay(t, false)
	embedded := false
	cfg.Worker.EmbeddedLedgerSync = &embedded
	workerPinged := false
	bridgePinged := false
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{},
		WorkerPing: func(context.Context) error {
			workerPinged = true
			return nil
		},
		EventBridgePing: func(context.Context) error {
			bridgePinged = true
			return nil
		},
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var envelope struct {
		Data StatusView `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !workerPinged || !bridgePinged {
		t.Fatalf("external runtime pings worker=%v bridge=%v", workerPinged, bridgePinged)
	}
	if envelope.Data.Dependencies["worker"].Status != "ok" || envelope.Data.Dependencies["event_bridge"].Status != "ok" {
		t.Fatalf("external runtime dependencies = %#v", envelope.Data.Dependencies)
	}
}

func TestStatusDegradedAndDoesNotLeakDependencyErrors(t *testing.T) {
	cfg := statusConfigWithTradingDay(t, true)
	cfg.Database.DSN = "postgres://configured"
	cfg.Redis.URL = "redis://configured"
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		DatabasePing: func(_ context.Context) error {
			return errors.New("password=secret database refused")
		},
		RedisPing: func(_ context.Context) error {
			return nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	var envelope struct {
		Data StatusView `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if envelope.Data.Status != "degraded" {
		t.Fatalf("status = %q, want degraded", envelope.Data.Status)
	}
	if got := envelope.Data.Dependencies["database"].Message; got != "ping failed" {
		t.Fatalf("database message = %q", got)
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("status leaked dependency error: %s", rec.Body.String())
	}
}

func TestStatusJobRunErrorDoesNotEmitZeroTime(t *testing.T) {
	cfg := statusConfigWithTradingDay(t, true)
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{},
		Jobs:   &fakeJobRunStore{err: errors.New("job store down")},
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var envelope struct {
		Data StatusView `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if strings.Contains(rec.Body.String(), "0001-01-01") {
		t.Fatalf("status leaked zero time: %s", rec.Body.String())
	}
	if got := envelope.Data.JobRuns["_error"].StartedAt; got != "" {
		t.Fatalf("job error started_at = %q, want empty", got)
	}
}

type operationsWithRejection struct {
	*fakeOperationsService
	archiveReads int
}

func (s *operationsWithRejection) WithArchivedRejections(_ context.Context, snapshot redisstream.RuntimeSnapshot) redisstream.RuntimeSnapshot {
	s.archiveReads++
	snapshot.Streams = []redisstream.StreamRuntimeStatus{{
		Role: "event", Status: "error", CheckpointErrorState: "historical_pending",
		ArchivedRejection: &redisstream.ArchivedRejection{
			TradeDate: "2026-12-15", CheckCode: "abcd1234abcd", NoPositiveLimitPrice: true,
		},
	}}
	return snapshot
}

func TestArchivedRejectionOnlyEnrichesOperations(t *testing.T) {
	ops := &operationsWithRejection{fakeOperationsService: &fakeOperationsService{}}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Operations: ops})
	for _, path := range []string{"/v1/status", "/v1/operations/status", "/v1/status"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, `"archived_rejection"`) != (path == "/v1/operations/status") {
			t.Fatalf("unexpected %s response: %d %s", path, rec.Code, body)
		}
	}
	if ops.archiveReads != 1 {
		t.Fatalf("archive reads %d, want one for operations only", ops.archiveReads)
	}
}

func TestOperationsStatusAndDeadLetterQueries(t *testing.T) {
	operations := &fakeOperationsService{
		snapshot: redisstream.RuntimeSnapshot{
			GeneratedAt:      timeutil.Now(),
			Environment:      "production",
			MonitoringActive: true,
			MonitoringReason: "trading_session",
			Summary: redisstream.RuntimeSummary{
				GatewaysOnline:     2,
				StreamsHealthy:     8,
				TotalLag:           3,
				PendingDeadLetters: 1,
			},
			Gateways: []redisstream.GatewayRuntimeStatus{{
				AccountID: "a1",
				Alias:     "生产查询账户a1",
			}},
		},
		deadLetters: ledger.DeadLetterPage{
			Items: []ledger.DeadLetterItem{{
				StreamKey:    "relay:prod:v1:huaxin:a1:dlq",
				StreamID:     "1-0",
				AccountID:    "a1",
				Code:         "UNKNOWN_ACTION",
				ReviewStatus: "pending",
			}},
			Page:       1,
			PageSize:   20,
			TotalCount: 1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Operations: operations,
		Accounts:   &fakeAccountAliasStore{aliases: map[string]string{"a1": "数据库别名"}},
	})

	statusRecorder := httptest.NewRecorder()
	handler.ServeHTTP(statusRecorder, httptest.NewRequest(http.MethodGet, "/v1/operations/status?force=true", nil))
	if statusRecorder.Code != http.StatusOK || !strings.Contains(statusRecorder.Body.String(), `"gateways_online":2`) {
		t.Fatalf("operations status = %d %s", statusRecorder.Code, statusRecorder.Body.String())
	}
	if !strings.Contains(statusRecorder.Body.String(), `"alias":"数据库别名"`) || strings.Contains(statusRecorder.Body.String(), "生产查询账户a1") {
		t.Fatalf("operations status did not apply database alias: %s", statusRecorder.Body.String())
	}
	if !operations.force {
		t.Fatal("operations status did not pass force=true")
	}

	dlqRecorder := httptest.NewRecorder()
	handler.ServeHTTP(dlqRecorder, httptest.NewRequest(http.MethodGet, "/v1/operations/dlq?account_id=a1&status=pending&page=1&page_size=20", nil))
	if dlqRecorder.Code != http.StatusOK || !strings.Contains(dlqRecorder.Body.String(), "UNKNOWN_ACTION") {
		t.Fatalf("dead letter response = %d %s", dlqRecorder.Code, dlqRecorder.Body.String())
	}
	if operations.query.AccountID != "a1" || operations.query.Status != "pending" {
		t.Fatalf("dead letter query = %+v", operations.query)
	}
}

func TestAccountReadinessReturnsTypedGatewayState(t *testing.T) {
	ready := true
	next := time.Date(2026, 9, 15, 13, 25, 0, 0, timeutil.Location())
	observed := time.Date(2026, 9, 15, 13, 15, 0, 0, timeutil.Location())
	operations := &fakeOperationsService{snapshot: redisstream.RuntimeSnapshot{
		GeneratedAt: observed,
		Environment: "test",
		Gateways: []redisstream.GatewayRuntimeStatus{{
			AccountID:              "acct-1",
			BrokerID:               "huaxin",
			GatewayID:              "acct-1",
			State:                  "UP",
			StateText:              "running",
			RedisReady:             &ready,
			BrokerReady:            &ready,
			OrderSnapshotReady:     &ready,
			AcceptingTradeCommands: &ready,
			CounterMode:            "huaxin_7x24_test",
			OrderEntryReady:        true,
			BrokerSessionState:     "ready",
			OrderEntryObservedAt:   observed,
			OrderEntryNextChangeAt: &next,
			OrderEntryTimezone:     "Asia/Shanghai",
			OrderEntrySource:       "oc_heartbeat+configured_test_schedule",
		}},
	}}
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{{
		AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "acct-1", Enabled: true, TradingEnabled: true,
	}}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Operations: operations,
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/readiness?force=true", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("readiness status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `"order_entry_ready":true`) ||
		!strings.Contains(recorder.Body.String(), `"counter_mode":"huaxin_7x24_test"`) ||
		!strings.Contains(recorder.Body.String(), `"next_transition_at":"2026-09-15T13:25:00+08:00"`) {
		t.Fatalf("readiness body = %s", recorder.Body.String())
	}
	if !operations.force {
		t.Fatal("readiness did not pass force=true")
	}
}

func TestDeadLetterReviewWriteGuardAndAudit(t *testing.T) {
	requestBody := `{"stream_key":"relay:prod:v1:huaxin:a1:dlq","stream_id":"1-0","status":"acknowledged","operator":"relay-admin","note":"checked"}`
	operations := &fakeOperationsService{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Operations: operations,
	})

	forbidden := httptest.NewRecorder()
	handler.ServeHTTP(forbidden, httptest.NewRequest(http.MethodPost, "/v1/operations/dlq/review", strings.NewReader(requestBody)))
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("disabled review status = %d, want 403: %s", forbidden.Code, forbidden.Body.String())
	}

	operations.writeEnabled = true
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/v1/operations/dlq/review", strings.NewReader(requestBody)))
	if created.Code != http.StatusCreated {
		t.Fatalf("enabled review status = %d, want 201: %s", created.Code, created.Body.String())
	}
	if operations.review.Operator != "relay-admin" || operations.review.Status != "acknowledged" {
		t.Fatalf("saved review = %+v", operations.review)
	}
}

func TestAccountsFromConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{
			AccountID:      "acct-1",
			Alias:          "一号量化",
			BrokerID:       "huaxin",
			GatewayID:      "gw-1",
			StreamPrefix:   "relay:test:v1:huaxin:gw-1",
			Enabled:        true,
			TradingEnabled: false,
			Simulated:      false,
		},
	}

	handler := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("response is not json: %s", rec.Body.String())
	}
	var envelope struct {
		Data struct {
			Accounts []AccountView `json:"accounts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode accounts: %v", err)
	}
	if len(envelope.Data.Accounts) != 1 || envelope.Data.Accounts[0].Alias != "一号量化" {
		t.Fatalf("accounts = %#v", envelope.Data.Accounts)
	}
	if a := envelope.Data.Accounts[0]; a.Environment != "test" || a.AssetClass != "securities" || a.Simulated {
		t.Fatalf("account scope must not depend on simulated: %#v", a)
	}
}

func TestAccountsPreferDatabaseAlias(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{
			AccountID:      "acct-1",
			Alias:          "配置别名",
			BrokerID:       "huaxin",
			GatewayID:      "gw-1",
			StreamPrefix:   "relay:test:v1:huaxin:gw-1",
			Enabled:        true,
			TradingEnabled: false,
			Simulated:      false,
		},
	}
	store := &fakeAccountAliasStore{aliases: map[string]string{"acct-1": "落库别名"}}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Accounts: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			Source   string        `json:"source"`
			Accounts []AccountView `json:"accounts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode accounts: %v", err)
	}
	if envelope.Data.Source != "config+database" {
		t.Fatalf("source = %q", envelope.Data.Source)
	}
	if len(envelope.Data.Accounts) != 1 || envelope.Data.Accounts[0].Alias != "落库别名" {
		t.Fatalf("accounts = %#v", envelope.Data.Accounts)
	}
	if len(store.aliasIDs) != 1 || store.aliasIDs[0] != "acct-1" {
		t.Fatalf("alias ids = %#v", store.aliasIDs)
	}
}

func TestAccountRoutesExposeRoutingAndPermissions(t *testing.T) {
	cfg := config.Default()
	cfg.Service.Environment = config.EnvironmentProduction
	cfg.Redis.Env = "prod"
	cfg.Accounts = []config.AccountRouteConfig{
		{
			AccountID:      "acct-1",
			Alias:          "配置别名",
			BrokerID:       "huaxin",
			GatewayID:      "gw-1",
			StreamPrefix:   "relay:prod:v1:huaxin:gw-1",
			Enabled:        true,
			TradingEnabled: false,
			Simulated:      false,
		},
		{
			AccountID:      "acct-2",
			BrokerID:       "huaxin",
			GatewayID:      "gw-2",
			StreamPrefix:   "relay:prod:v1:huaxin:gw-2",
			Enabled:        false,
			TradingEnabled: false,
			Simulated:      false,
		},
	}
	store := &fakeAccountAliasStore{aliases: map[string]string{"acct-1": "落库别名"}}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Accounts: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/account-routes", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			Source      string               `json:"source"`
			Environment string               `json:"environment"`
			RedisEnv    string               `json:"redis_env"`
			Protocol    string               `json:"protocol"`
			Summary     AccountStatusSummary `json:"summary"`
			Routes      []AccountRouteView   `json:"routes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode account routes: %v", err)
	}
	if envelope.Data.Source != "config+database" || envelope.Data.Environment != "production" || envelope.Data.RedisEnv != "prod" {
		t.Fatalf("route metadata = %#v", envelope.Data)
	}
	if envelope.Data.Protocol != "relay.stream.v1" {
		t.Fatalf("protocol = %q", envelope.Data.Protocol)
	}
	if envelope.Data.Summary.Configured != 2 || envelope.Data.Summary.Enabled != 1 || envelope.Data.Summary.TradingEnabled != 0 {
		t.Fatalf("summary = %#v", envelope.Data.Summary)
	}
	if len(envelope.Data.Routes) != 2 {
		t.Fatalf("routes = %#v", envelope.Data.Routes)
	}
	first := envelope.Data.Routes[0]
	if first.Environment != "production" || first.AssetClass != "securities" {
		t.Fatalf("first route scope = %#v", first)
	}
	if first.Alias != "落库别名" || !first.QueryEnabled || !first.ReadOnly || first.TradingEnabled {
		t.Fatalf("first route permissions = %#v", first)
	}
	if first.Streams.CmdQuery != "relay:prod:v1:huaxin:gw-1:cmd.query" || first.Streams.Reply != "relay:prod:v1:huaxin:gw-1:reply" {
		t.Fatalf("first route streams = %#v", first.Streams)
	}
	if envelope.Data.Routes[1].QueryEnabled || envelope.Data.Routes[1].ReadOnly {
		t.Fatalf("disabled route permissions = %#v", envelope.Data.Routes[1])
	}
}

func TestUpdateAccountAliasPersistsToStore(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{
			AccountID: "acct-1",
			Alias:     "配置别名",
			BrokerID:  "huaxin",
			GatewayID: "gw-1",
			Enabled:   true,
		},
	}
	store := &fakeAccountAliasStore{}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Accounts: store,
	})
	req := httptest.NewRequest(http.MethodPatch, "/v1/accounts/acct-1/alias", strings.NewReader(`{"alias":"生产一号"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if store.savedAccountID != "acct-1" || store.savedBrokerID != "huaxin" || store.savedAlias != "生产一号" {
		t.Fatalf("saved alias = account:%q broker:%q alias:%q", store.savedAccountID, store.savedBrokerID, store.savedAlias)
	}
	var envelope struct {
		Data struct {
			Account AccountView `json:"account"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode account alias: %v", err)
	}
	if envelope.Data.Account.Alias != "生产一号" {
		t.Fatalf("alias = %q", envelope.Data.Account.Alias)
	}
	if a := envelope.Data.Account; a.Environment != "test" || a.AssetClass != "securities" {
		t.Fatalf("alias must not change account scope: %#v", a)
	}
}

func TestAccountAsset(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{
			Asset: trading.Asset{
				AccountID:     "acct-1",
				CashAvailable: 900000,
				CashTotal:     1000000,
			},
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = ""
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if service.assetAccountID != "acct-1" {
		t.Fatalf("account id = %q", service.assetAccountID)
	}
	if !strings.Contains(rec.Body.String(), `"cash_available":900000`) {
		t.Fatalf("response missing asset: %s", rec.Body.String())
	}
}

func TestAccountAssetMissingSnapshotIsNotReady(t *testing.T) {
	service := &fakeOrderSubmitter{assetErr: fmt.Errorf("read test asset: %w", ledger.ErrAssetNotFound)}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset?enrich=false", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"ASSET_NOT_READY"`) {
		t.Fatalf("response missing ASSET_NOT_READY: %s", rec.Body.String())
	}
}

func TestAccountAssetUnknownAccountIsNotFound(t *testing.T) {
	service := &fakeOrderSubmitter{assetErr: fmt.Errorf("route acct-missing: %w", orderflow.ErrRouteNotFound)}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-missing/asset?enrich=false", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"NOT_FOUND"`) {
		t.Fatalf("response missing NOT_FOUND: %s", rec.Body.String())
	}
}

func TestAccountAssetDatabaseFailureIsInternal(t *testing.T) {
	service := &fakeOrderSubmitter{assetErr: errors.New("database query failed")}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset?enrich=false", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"INTERNAL"`) || strings.Contains(rec.Body.String(), "database query failed") {
		t.Fatalf("response must expose only the stable INTERNAL error: %s", rec.Body.String())
	}
}

func TestAccountAssetEnrichesMissingMarketValueFromPositions(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{
			Asset: trading.Asset{
				AccountID:     "acct-1",
				CashAvailable: 900,
				CashTotal:     1000,
				NetAsset:      1000,
				MarketValue:   0,
			},
		},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{
				{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, MarketValue: 720, UnrealizedPnL: 20},
				{AccountID: "acct-1", Symbol: "510300", Exchange: trading.ExchangeSH, Quantity: 1000, MarketValue: 4818, UnrealizedPnL: -10},
			},
			Count: 2,
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = ""
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	for _, want := range []string{
		`"market_value":5538`,
		`"stock_value":720`,
		`"fund_value":4818`,
		`"position_profit":10`,
		`"net_asset":6538`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("response missing %s: %s", want, rec.Body.String())
		}
	}
}

func TestAccountAssetUsesStoredPositionValuesWithoutMarketLookup(t *testing.T) {
	marketRequests := 0
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		marketRequests++
		http.Error(w, "unexpected market lookup", http.StatusInternalServerError)
	}))
	defer meridian.Close()

	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
			AccountID:   "acct-1",
			CashTotal:   1000,
			MarketValue: 0,
		}},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID:   "acct-1",
				Symbol:      "600000",
				Exchange:    trading.ExchangeSH,
				Quantity:    100,
				MarketValue: 720,
			}},
			Count: 1,
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if marketRequests != 0 {
		t.Fatalf("market requests = %d, want 0", marketRequests)
	}
	if !strings.Contains(rec.Body.String(), `"market_value":720`) {
		t.Fatalf("response missing stored position market value: %s", rec.Body.String())
	}
}

func TestAccountAssetUsesSnapshotPreviousCloseBeforeFirstTrade(t *testing.T) {
	marketRequests := 0
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		marketRequests++
		if r.URL.Path != "/v1/market/snapshots" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"security_id":"600000.SH","open":0,"last":0,"pre_close":9.8}],"meta":{"count":1}}`)
	}))
	defer meridian.Close()

	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
			AccountID: "acct-1", CashAvailable: 900, CashTotal: 1000, NetAsset: 1000,
		}},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH,
				Quantity: 100, SellableQty: 100, AvgCost: 9.5,
			}},
			Count: 1,
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if marketRequests != 1 {
		t.Fatalf("market requests = %d, want only the Level1 snapshot lookup", marketRequests)
	}
	for _, want := range []string{`"market_value":980`, `"net_asset":1980`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("response missing %s: %s", want, rec.Body.String())
		}
	}
}

func TestAccountAssetFallsBackToPreviousDailyCloseBeforeLevel1Exists(t *testing.T) {
	today := timeutil.Now().Format("2006-01-02")
	previous := timeutil.Now().AddDate(0, 0, -1).Format("2006-01-02")
	requests := make([]string, 0, 3)
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/market/snapshots":
			_, _ = io.WriteString(w, `{"data":[],"meta":{"count":0}}`)
		case "/v1/metadata/trading-day":
			_, _ = fmt.Fprintf(w, `{"data":{"date":"%s","is_trading_day":true,"previous_or_current_trading_date":"%s"}}`, strings.ReplaceAll(previous, "-", ""), strings.ReplaceAll(previous, "-", ""))
		case "/v1/market/bars":
			if got := r.URL.Query().Get("security_ids"); got != "600000.SH" {
				t.Fatalf("security_ids = %q", got)
			}
			if got := r.URL.Query().Get("start_date"); got != strings.ReplaceAll(previous, "-", "") {
				t.Fatalf("start_date = %q", got)
			}
			if got := r.URL.Query().Get("end_date"); got != strings.ReplaceAll(previous, "-", "") {
				t.Fatalf("end_date = %q", got)
			}
			if got := r.URL.Query().Get("adjustment"); got != "none" {
				t.Fatalf("adjustment = %q", got)
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"security_id":"600000.SH","trade_date":"%s","open":9.6,"close":9.7}],"meta":{"count":1}}`, strings.ReplaceAll(previous, "-", ""))
		default:
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
	}))
	defer meridian.Close()

	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
			AccountID: "acct-1", CashAvailable: 900, CashTotal: 1000, NetAsset: 1000,
		}},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH,
				Quantity: 100, SellableQty: 100, AvgCost: 9.5,
			}},
			Count: 1,
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(requests) != 3 {
		t.Fatalf("meridian requests = %#v", requests)
	}
	if service.positionQuery.TradeDate != "" {
		t.Fatalf("current position query unexpectedly changed trade date: %#v", service.positionQuery)
	}
	var body struct {
		Data struct {
			Asset trading.Asset `json:"asset"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if math.Abs(body.Data.Asset.MarketValue-970) > 0.000001 || math.Abs(body.Data.Asset.NetAsset-1970) > 0.000001 {
		t.Fatalf("fallback asset for %s = %#v", today, body.Data.Asset)
	}
}

func TestAccountAssetCanSkipEnrichment(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
			AccountID:     "acct-1",
			CashAvailable: 900,
			CashTotal:     1000,
			NetAsset:      1000,
		}},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH,
				Quantity: 100, MarketValue: 720,
			}},
			Count: 1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset?enrich=false", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if service.positionQuery.AccountID != "" {
		t.Fatalf("position query should not run when enrichment is disabled: %#v", service.positionQuery)
	}
	if strings.Contains(rec.Body.String(), `"market_value":720`) {
		t.Fatalf("response unexpectedly enriched: %s", rec.Body.String())
	}
}

func TestAccountAssetIncludesReverseRepoPrincipalReceivable(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
			AccountID: "acct-1", CashAvailable: 1000, CashTotal: 1000, NetAsset: 1000,
		}},
		positionsResult: orderflow.ListPositionsResult{Positions: []trading.Position{}},
		listFillsResult: orderflow.ListFillsResult{Fills: []trading.Fill{
			{FillID: "fill-1", AccountID: "acct-1", GatewayOrderID: "repo-1", Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, Price: 1.5, Qty: 10},
			{FillID: "relay-summary:repo-1", AccountID: "acct-1", GatewayOrderID: "repo-1", Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, Price: 1.5, Qty: 10},
			{FillID: "fill-2", AccountID: "acct-1", GatewayOrderID: "repo-2", Symbol: "131810", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Price: 1.1, Qty: 20},
		}},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if service.fillQuery.Symbol != "131810" || service.fillQuery.Exchange != trading.ExchangeSZ || service.fillQuery.TradeDate == "" {
		t.Fatalf("reverse repo fill query = %#v", service.fillQuery)
	}
	if !strings.Contains(rec.Body.String(), `"reverse_repo_receivable":3000`) || !strings.Contains(rec.Body.String(), `"net_asset":4000`) {
		t.Fatalf("response missing reverse repo asset: %s", rec.Body.String())
	}
}

type datedAssetFillsSubmitter struct {
	*fakeOrderSubmitter
	tradeDate string
}

func (submitter *datedAssetFillsSubmitter) ListFills(ctx context.Context, query trading.FillQuery) (orderflow.ListFillsResult, error) {
	result, err := submitter.fakeOrderSubmitter.ListFills(ctx, query)
	if query.TradeDate != submitter.tradeDate {
		return orderflow.ListFillsResult{}, err
	}
	return result, err
}

func TestAccountAssetRepoUsesSnapshotBusinessDate(t *testing.T) {
	for _, test := range []struct {
		name       string
		capturedAt time.Time
		tradeDate  string
	}{
		{"previous close on a weekend", time.Date(2026, 10, 9, 15, 1, 21, 0, timeutil.Location()), "2026-10-09"},
		{"stale snapshot across a holiday", time.Date(2026, 9, 30, 15, 1, 0, 0, timeutil.Location()), "2026-09-30"},
		{"UTC timestamp uses Shanghai day", time.Date(2026, 10, 8, 17, 0, 0, 0, time.UTC), "2026-10-09"},
		{"missing capture retains current-day fallback", time.Time{}, timeutil.Now().Format("2006-01-02")},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &datedAssetFillsSubmitter{
				tradeDate: test.tradeDate,
				fakeOrderSubmitter: &fakeOrderSubmitter{
					assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
						AccountID: "acct-1", CashTotal: 1000, MarketValue: 100,
						ReverseRepoReceivable: 1000, NetAsset: 2100, UpdatedAt: test.capturedAt,
					}},
					listFillsResult: orderflow.ListFillsResult{Fills: []trading.Fill{{
						FillID: "fill-repo", AccountID: "acct-1", GatewayOrderID: "repo-1",
						Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell,
						Qty: 10, Price: 1.5, MatchedAt: test.capturedAt.Add(-time.Minute),
					}}},
				},
			}
			if !test.capturedAt.IsZero() {
				service.listFillsResult.Fills = append(service.listFillsResult.Fills, trading.Fill{
					FillID: "late-fill", AccountID: "acct-1", GatewayOrderID: "repo-late",
					Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell,
					Qty: 20, Price: 1.5, MatchedAt: test.capturedAt.Add(time.Minute),
				})
			}
			handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/asset", nil))
			var body struct {
				Data struct {
					Asset trading.Asset `json:"asset"`
				} `json:"data"`
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
				t.Fatalf("asset response = %d %s", rec.Code, rec.Body.String())
			}
			if service.fillQuery.TradeDate != test.tradeDate || body.Data.Asset.ReverseRepoReceivable != 1000 || body.Data.Asset.NetAsset != 2100 {
				t.Fatalf("query/asset = %#v / %#v", service.fillQuery, body.Data.Asset)
			}
			if !body.Data.Asset.UpdatedAt.Equal(test.capturedAt) {
				t.Fatal("enrichment changed the snapshot capture time")
			}
		})
	}
}

func TestAccountPositions(t *testing.T) {
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
			Query:     trading.PositionQuery{AccountID: "acct-1", Symbol: "600000", Limit: 10},
			Count:     1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions?symbol=600000&limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if service.positionQuery.AccountID != "acct-1" || service.positionQuery.Symbol != "600000" || service.positionQuery.Limit != 10 {
		t.Fatalf("position query = %#v", service.positionQuery)
	}
	if !strings.Contains(rec.Body.String(), `"count":1`) {
		t.Fatalf("response missing count: %s", rec.Body.String())
	}
}

func TestAccountPositionsCanSkipEnrichment(t *testing.T) {
	marketRequests := 0
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		marketRequests++
		http.Error(w, "unexpected enrichment request", http.StatusInternalServerError)
	}))
	defer meridian.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100,
			}},
			Count: 1,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions?enrich=false", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if marketRequests != 0 {
		t.Fatalf("market requests = %d, want 0", marketRequests)
	}
	if strings.Contains(rec.Body.String(), `"name":`) {
		t.Fatalf("response unexpectedly enriched: %s", rec.Body.String())
	}
}

func TestAccountPositionsEnrichesInstrumentName(t *testing.T) {
	previous := timeutil.Now().AddDate(0, 0, -1).Format("20060102")
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/market/snapshots", "/v1/market/bars":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[],"meta":{"count":0}}`)
			return
		case "/v1/metadata/trading-day":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":{"date":"%s","is_trading_day":true,"previous_or_current_trading_date":"%s"}}`, previous, previous)
			return
		case "/v1/metadata/instruments":
			if got := r.URL.Query().Get("security_ids"); got != "000767.SZ" {
				t.Fatalf("security_ids = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"security_id":"000767.SZ","name":"晋控电力"}],"meta":{"count":1}}`)
			return
		default:
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
	}))
	defer meridian.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{AccountID: "acct-1", Symbol: "000767", Exchange: trading.ExchangeSZ, Quantity: 100}},
			Count:     1,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions?limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"name":"晋控电力"`) {
		t.Fatalf("response missing instrument name: %s", rec.Body.String())
	}
}

func TestAccountPositionsDerivesZeroAvgCostFromTodayBuyFills(t *testing.T) {
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID:   "acct-1",
				Symbol:      "688222",
				Name:        "成都先导",
				Exchange:    trading.ExchangeSH,
				Quantity:    800,
				SellableQty: 0,
				AvgCost:     0,
			}},
			Count: 1,
		},
		listFillsResult: orderflow.ListFillsResult{
			Fills: []trading.Fill{
				{AccountID: "acct-1", Symbol: "688222", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy, Price: 26.09, Qty: 300},
				{AccountID: "acct-1", Symbol: "688222", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy, Price: 26.10, Qty: 200},
				{AccountID: "acct-1", Symbol: "688222", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy, Price: 26.08, Qty: 300},
			},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions?limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body struct {
		Data struct {
			Positions []trading.Position `json:"positions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Data.Positions) != 1 {
		t.Fatalf("positions = %#v", body.Data.Positions)
	}
	if diff := math.Abs(body.Data.Positions[0].AvgCost - 26.08875); diff > 0.000001 {
		t.Fatalf("avg_cost = %.8f, want 26.08875", body.Data.Positions[0].AvgCost)
	}
	if service.fillQuery.AccountID != "acct-1" || service.fillQuery.TradeDate != timeutil.Now().Format("2006-01-02") {
		t.Fatalf("fill query = %#v", service.fillQuery)
	}
}

func TestAccountPositionsSkipsFillQueryForCarriedPositionWithCost(t *testing.T) {
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID:   "acct-1",
				Symbol:      "600000",
				Exchange:    trading.ExchangeSH,
				Quantity:    100,
				SellableQty: 100,
				TodayQty:    0,
				AvgCost:     9.5,
			}},
			Count: 1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions?limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if service.fillQuery.AccountID != "" {
		t.Fatalf("carried position should not query current fills: %#v", service.fillQuery)
	}
}

func TestAccountPositionsComputesTotalAndDayPnLFromQuotesAndTodayFills(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/metadata/instruments":
			_, _ = io.WriteString(w, `{"data":[{"security_id":"600000.SH","name":"浦发银行"}],"meta":{"count":1}}`)
		case "/v1/market/snapshots":
			if got := r.URL.Query().Get("security_ids"); got != "600000.SH" {
				t.Fatalf("security_ids = %q", got)
			}
			_, _ = io.WriteString(w, `{"data":[{"security_id":"600000.SH","open":8.0,"last":11.0}],"meta":{"count":1}}`)
		default:
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
	}))
	defer meridian.Close()

	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID:   "acct-1",
				Symbol:      "600000",
				Exchange:    trading.ExchangeSH,
				Quantity:    300,
				SellableQty: 200,
				TodayQty:    100,
				AvgCost:     9,
			}},
			Count: 1,
		},
		listFillsResult: orderflow.ListFillsResult{
			Fills: []trading.Fill{
				{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy, Price: 10, Qty: 100},
			},
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions?limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body struct {
		Data struct {
			Positions []trading.Position `json:"positions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Data.Positions) != 1 {
		t.Fatalf("positions = %#v", body.Data.Positions)
	}
	position := body.Data.Positions[0]
	for label, gotWant := range map[string][2]float64{
		"market_value":       {position.MarketValue, 3300},
		"unrealized_pnl":     {position.UnrealizedPnL, 600},
		"day_unrealized_pnl": {position.DayUnrealizedPnL, 700},
	} {
		if diff := math.Abs(gotWant[0] - gotWant[1]); diff > 0.000001 {
			t.Fatalf("%s = %.8f, want %.8f", label, gotWant[0], gotWant[1])
		}
	}
}

func TestHistoricalAccountPositions(t *testing.T) {
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{AccountID: "acct-1", TradeDate: "2026-06-12", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
			Query:     trading.PositionQuery{AccountID: "acct-1", History: true, TradeDate: "20260612", Limit: 10},
			Count:     1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions/history?trade_date=20260612&limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !service.positionQuery.History || service.positionQuery.TradeDate != "20260612" {
		t.Fatalf("position query = %#v", service.positionQuery)
	}
}

func TestHistoricalAccountPositionsDoesNotDeriveAvgCostFromTodayFills(t *testing.T) {
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID:   "acct-1",
				TradeDate:   "2026-06-12",
				Symbol:      "688222",
				Exchange:    trading.ExchangeSH,
				Quantity:    800,
				SellableQty: 0,
				AvgCost:     0,
			}},
			Count: 1,
		},
		listFillsResult: orderflow.ListFillsResult{
			Fills: []trading.Fill{{AccountID: "acct-1", Symbol: "688222", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy, Price: 26.09, Qty: 800}},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions/history?trade_date=20260612&limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body struct {
		Data struct {
			Positions []trading.Position `json:"positions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Data.Positions) != 1 || body.Data.Positions[0].AvgCost != 0 {
		t.Fatalf("positions = %#v", body.Data.Positions)
	}
	if service.fillQuery.AccountID != "" {
		t.Fatalf("historical positions should not query current fills: %#v", service.fillQuery)
	}
}

func TestHistoricalAccountPositionsEnrichesInstrumentName(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metadata/instruments" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("security_ids"); got != "601728.SH" {
			t.Fatalf("security_ids = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"security_id":"601728.XSHG","name":"中国电信"}],"meta":{"count":1}}`)
	}))
	defer meridian.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	service := &fakeOrderSubmitter{
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{AccountID: "acct-1", TradeDate: "2026-06-12", Symbol: "601728", Exchange: trading.ExchangeSH, Quantity: 100}},
			Count:     1,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/positions/history?trade_date=20260612&limit=10", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"name":"中国电信"`) {
		t.Fatalf("response missing instrument name: %s", rec.Body.String())
	}
}

func TestRefreshAccountAsset(t *testing.T) {
	service := &fakeOrderSubmitter{
		refreshAssetResult: orderflow.RefreshQueryResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionAccountAsset,
			MessageID: "msg-asset-1",
			StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.query",
			StreamID:  "1-0",
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/asset/refresh", nil)
	req.Header.Set("X-Request-ID", "req-refresh-asset")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.refreshAssetAccountID != "acct-1" || service.refreshAssetRequestID != "req-refresh-asset" {
		t.Fatalf("refresh asset call = %q/%q", service.refreshAssetAccountID, service.refreshAssetRequestID)
	}
	if !strings.Contains(rec.Body.String(), redisstream.ActionAccountAsset) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestQueryStatusReturnsArchivedTerminalState(t *testing.T) {
	store := &fakeSettlementStore{commandStatus: ledger.CommandStatus{
		OriginMessageID:    "msg-asset-1",
		AccountID:          "acct-1",
		Action:             redisstream.ActionAccountAsset,
		ExpectedResultType: "asset_page",
		State:              "completed",
		Terminal:           true,
		Success:            true,
		ReplyCount:         1,
		TerminalCount:      1,
	}}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/command-status/msg-asset-1", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if store.commandStatusMessageID != "msg-asset-1" {
		t.Fatalf("origin_message_id = %q", store.commandStatusMessageID)
	}
	if !strings.Contains(rec.Body.String(), `"state":"completed"`) || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("command status response = %s", rec.Body.String())
	}

	legacyReq := httptest.NewRequest(http.MethodGet, "/v1/query-status/msg-asset-1", nil)
	legacyRec := httptest.NewRecorder()
	handler.ServeHTTP(legacyRec, legacyReq)
	if legacyRec.Code != http.StatusNotFound {
		t.Fatalf("legacy query-status route = %d, want %d", legacyRec.Code, http.StatusNotFound)
	}
}

func TestListOrderCancelAttemptsReturnsAuditablePage(t *testing.T) {
	retrySafe := false
	stateChanged := false
	store := &fakeSettlementStore{cancelAttempts: []ledger.OrderCancelAttempt{
		{
			AttemptID:              "cancel-1",
			AccountID:              "acct-1",
			TradeDate:              "2026-09-16",
			GatewayOrderID:         "gw-cross-day",
			OriginMessageID:        "msg-cancel-1",
			Status:                 "rejected",
			Code:                   "ORDER_NOT_FOUND",
			Message:                "gateway_order_id not found",
			RetrySafe:              &retrySafe,
			OrderStateChanged:      &stateChanged,
			ReconciliationRequired: true,
			OccurredAt:             time.Date(2026, 9, 16, 13, 20, 0, 0, timeutil.Location()),
		},
		{AttemptID: "cancel-lookahead", AccountID: "acct-1"},
	}}
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{{
		AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", Enabled: true,
	}}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/order-cancel-attempts?account_id=acct-1&trade_date=20260916&gateway_order_id=gw-cross-day&status=rejected&limit=1", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if store.cancelAttemptQuery.AccountID != "acct-1" || store.cancelAttemptQuery.TradeDate != "20260916" || store.cancelAttemptQuery.Limit != 2 {
		t.Fatalf("cancel attempt query = %#v", store.cancelAttemptQuery)
	}
	if !strings.Contains(rec.Body.String(), `"code":"ORDER_NOT_FOUND"`) || !strings.Contains(rec.Body.String(), `"next_cursor":"1"`) {
		t.Fatalf("cancel attempt response = %s", rec.Body.String())
	}
}

func TestCommandStatusSeparatesCancelAcceptanceAndTimeout(t *testing.T) {
	noRetry := false
	store := &fakeSettlementStore{commandStatus: ledger.CommandStatus{
		OriginMessageID: "cancel-original", AccountID: "acct-1", Action: redisstream.ActionOrderCancel,
		State: "accepted", Success: true, Terminal: true,
		CancelAttempts: []ledger.OrderCancelAttempt{{
			AttemptID: "cancel-original", GatewayOrderID: "gw-test", Status: "timeout",
			Code: "CANCEL_RESPONSE_TIMEOUT", ReconciliationRequired: true, RetrySafe: &noRetry,
		}},
	}}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Settlements: store})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/command-status/cancel-original", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"accepted"`) ||
		!strings.Contains(rec.Body.String(), `"cancel_attempts":[`) || !strings.Contains(rec.Body.String(), `"status":"timeout"`) ||
		!strings.Contains(rec.Body.String(), `"retry_safe":false`) || !strings.Contains(rec.Body.String(), `"reconciliation_required":true`) {
		t.Fatalf("cancel command status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRefreshAccountPositions(t *testing.T) {
	service := &fakeOrderSubmitter{
		refreshPositionsResult: orderflow.RefreshQueryResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionAccountPositions,
			MessageID: "msg-positions-1",
			StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.query",
			StreamID:  "1-0",
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/positions/refresh", nil)
	req.Header.Set("X-Request-ID", "req-refresh-positions")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.refreshPositionsAccountID != "acct-1" || service.refreshPositionsRequestID != "req-refresh-positions" {
		t.Fatalf("refresh positions call = %q/%q", service.refreshPositionsAccountID, service.refreshPositionsRequestID)
	}
	if !strings.Contains(rec.Body.String(), redisstream.ActionAccountPositions) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestRefreshAccountOrders(t *testing.T) {
	service := &fakeOrderSubmitter{
		refreshOrdersResult: orderflow.RefreshQueryResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderList,
			MessageID: "msg-orders-1",
			StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.query",
			StreamID:  "1-0",
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/orders/refresh?trade_date=20260615", nil)
	req.Header.Set("X-Request-ID", "req-refresh-orders")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.refreshOrdersAccountID != "acct-1" || service.refreshOrdersRequestID != "req-refresh-orders" {
		t.Fatalf("refresh orders call = %q/%q", service.refreshOrdersAccountID, service.refreshOrdersRequestID)
	}
	if service.refreshOrdersTradeDate != "20260615" {
		t.Fatalf("refresh orders trade_date = %q", service.refreshOrdersTradeDate)
	}
	if !strings.Contains(rec.Body.String(), redisstream.ActionOrderList) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestRefreshAccountFills(t *testing.T) {
	service := &fakeOrderSubmitter{
		refreshFillsResult: orderflow.RefreshQueryResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionFillList,
			MessageID: "msg-fills-1",
			StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.query",
			StreamID:  "1-0",
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/fills/refresh?trade_date=2026-06-15", nil)
	req.Header.Set("X-Request-ID", "req-refresh-fills")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.refreshFillsAccountID != "acct-1" || service.refreshFillsRequestID != "req-refresh-fills" {
		t.Fatalf("refresh fills call = %q/%q", service.refreshFillsAccountID, service.refreshFillsRequestID)
	}
	if service.refreshFillsTradeDate != "20260615" {
		t.Fatalf("refresh fills trade_date = %q", service.refreshFillsTradeDate)
	}
	if !strings.Contains(rec.Body.String(), redisstream.ActionFillList) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestRefreshAccountFees(t *testing.T) {
	service := &fakeOrderSubmitter{
		refreshFeesResult: orderflow.RefreshQueryResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionFeeList,
			MessageID: "msg-fees-1",
			StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.query",
			StreamID:  "1-0",
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/fees/refresh?trade_date=2026-08-01", nil)
	req.Header.Set("X-Request-ID", "req-refresh-fees")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.refreshFeesAccountID != "acct-1" || service.refreshFeesRequestID != "req-refresh-fees" {
		t.Fatalf("refresh fees call = %q/%q", service.refreshFeesAccountID, service.refreshFeesRequestID)
	}
	if service.refreshFeesTradeDate != "20260801" || !strings.Contains(rec.Body.String(), redisstream.ActionFeeList) {
		t.Fatalf("refresh fees response/date = %q/%s", service.refreshFeesTradeDate, rec.Body.String())
	}
}

func TestListAccountFees(t *testing.T) {
	complete := true
	service := &fakeOrderSubmitter{listFeesResult: orderflow.ListOrderFeesResult{
		Fees: []ledger.OrderFeeRecord{{
			AccountID:           "acct-1",
			FeeRecordID:         "fee-1",
			TradeDate:           "2026-08-01",
			GatewayOrderID:      "gw-1",
			TotalFee:            6.25,
			FeeComplete:         true,
			AssociationComplete: true,
		}},
		Count: 1,
	}}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/fees?trade_date=20260801&gateway_order_id=gw-1&fee_complete=true&limit=20", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if service.feeQuery.AccountID != "acct-1" || service.feeQuery.TradeDate != "20260801" || service.feeQuery.GatewayOrderID != "gw-1" {
		t.Fatalf("fee query = %#v", service.feeQuery)
	}
	if service.feeQuery.FeeComplete == nil || *service.feeQuery.FeeComplete != complete {
		t.Fatalf("fee_complete = %#v", service.feeQuery.FeeComplete)
	}
	if !strings.Contains(rec.Body.String(), `"total_fee":6.25`) {
		t.Fatalf("response missing fee: %s", rec.Body.String())
	}
}

func TestSchemaDiscovery(t *testing.T) {
	handler := New(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodGet, "/v1/schema", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("response is not json: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "relay.trading.v1alpha1") {
		t.Fatalf("response missing schema version: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), trading.CapabilityBatchChildOutcomes) {
		t.Fatalf("response missing batch outcome capability: %s", rec.Body.String())
	}
}

func TestMeridianMarketSnapshotsProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metadata/trading-day":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260614,
					"is_trading_day":                   false,
					"previous_or_current_trading_date": 20260612,
				},
			})
		case "/v1/market/snapshots":
			if r.URL.Query().Get("trade_date") != "20260612" {
				t.Fatalf("trade_date = %q", r.URL.Query().Get("trade_date"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":  "600000.SH",
					"market_level": "level1",
					"last":         9.67,
					"pre_close":    9.59,
				}},
				"meta": map[string]any{"schema_version": "market_snapshot.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	cfg.Market.TimeoutSeconds = 1
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/meridian/market/snapshots?security_id=600000.SH", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"security_id":"600000.SH"`) || !strings.Contains(rec.Body.String(), `"schema_version":"market_snapshot.v1"`) {
		t.Fatalf("response did not preserve meridian payload: %s", rec.Body.String())
	}
}

func TestMeridianMarketSnapshotStreamProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stream/market/snapshots" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("market_level") != "level1" {
			t.Fatalf("market_level = %q", r.URL.Query().Get("market_level"))
		}
		if r.URL.Query().Get("include_existing") != "true" {
			t.Fatalf("include_existing = %q", r.URL.Query().Get("include_existing"))
		}
		if r.URL.Query().Get("data_scope") != "realtime" {
			t.Fatalf("data_scope = %q", r.URL.Query().Get("data_scope"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: market_snapshots\n")
		_, _ = io.WriteString(w, `data: {"data":[{"security_id":"600000.SH","last":9.66}]}`+"\n\n")
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/meridian/stream/market/snapshots?security_ids=600000.SH", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "event: market_snapshots") || !strings.Contains(rec.Body.String(), `"last":9.66`) {
		t.Fatalf("response did not proxy sse payload: %s", rec.Body.String())
	}
}

func TestMeridianETFPCFProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/market/etf-components":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":           "588200.SH",
					"component_security_id": "688361.SH",
					"stock_amount":          "425",
				}},
				"meta": map[string]any{"schema_version": "etf_component.v1"},
			})
		case "/v1/market/etf-cash-components":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":           "588200.SH",
					"unit_subscribe_redeem": "4500000",
				}},
				"meta": map[string]any{"schema_version": "etf_cash_component.v1"},
			})
		case "/v1/market/etf-pcf-status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"schema_version": "etf_pcf_status.v1"},
				"meta": map[string]any{"schema_version": "etf_pcf_status.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	for _, path := range []string{
		"/v1/meridian/market/etf-components?security_id=588200.SH&trade_date=20260729",
		"/v1/meridian/market/etf-cash-components?security_id=588200.SH&trade_date=20260729",
		"/v1/meridian/market/etf-pcf-status",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d: %s", path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"schema_version"`) {
			t.Fatalf("%s did not preserve Meridian payload: %s", path, rec.Body.String())
		}
	}
}

func TestMeridianMarketBarStreamProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stream/market/bars" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("frequency") != "1m" || r.URL.Query().Get("data_scope") != "realtime" {
			t.Fatalf("bar stream query = %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: market_bars\n")
		_, _ = io.WriteString(w, `data: {"data":[{"security_id":"600000.SH","close":9.66}]}`+"\n\n")
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/meridian/stream/market/bars?security_id=600000.SH", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: market_bars") {
		t.Fatalf("bar SSE response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMeridianFuturesProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/futures/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "latest_snapshot_count": 16})
		case "/v1/futures/snapshots":
			if r.URL.Query().Get("security_id") != "IF2610.CFFEX" {
				t.Fatalf("snapshot query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"security_id": "IF2610.CFFEX", "product_id": "IF", "last": 4620.2}},
				"meta": map[string]any{"schema_version": "futures_market_snapshot.v1"},
			})
		case "/v1/futures/bars":
			if r.URL.Query().Get("series_type") != "contract" || r.URL.Query().Get("trade_date") != "20260930" {
				t.Fatalf("bars query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"security_id": "IF2610.CFFEX", "close": 4620.2}},
				"meta": map[string]any{"schema_version": "futures_minute_bar.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	for _, path := range []string{
		"/v1/meridian/futures/status",
		"/v1/meridian/futures/snapshots?security_id=IF2610.CFFEX",
		"/v1/meridian/futures/bars?security_id=IF2610.CFFEX&trade_date=20260930&series_type=contract",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d: %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestMeridianFuturesStreamProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/futures/stream/snapshots" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("security_id") != "IF2610.CFFEX" || r.URL.Query().Get("include_existing") != "true" {
			t.Fatalf("futures stream query = %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: futures_snapshots\n")
		_, _ = io.WriteString(w, `data: {"data":[{"security_id":"IF2610.CFFEX","last":4620.2}]}`+"\n\n")
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/meridian/stream/futures/snapshots?security_id=IF2610.CFFEX", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: futures_snapshots") {
		t.Fatalf("futures SSE response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestEventsStreamPublishesSSE(t *testing.T) {
	eventHub := events.NewHub()
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Events: eventHub,
	})
	server := httptest.NewServer(handler)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/events/stream?account_id=acct-1", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("request event stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", resp.Header.Get("Content-Type"))
	}

	lines := make(chan string, 16)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()

	waitForSSELine(t, lines, "event: relay.connected")
	eventHub.Publish(events.Event{
		Type:       events.TypeOrderChanged,
		AccountIDs: []string{"acct-1"},
		Data:       map[string]any{"order_events": 1},
	})
	waitForSSELine(t, lines, "event: order.changed")
}

func TestEventsStreamReplaysFromLastEventID(t *testing.T) {
	eventHub := events.NewHubWithReplayCapacity(8)
	first := eventHub.Publish(events.Event{
		Type:       events.TypeOrderChanged,
		AccountIDs: []string{"acct-1"},
	})
	second := eventHub.Publish(events.Event{
		Type:       events.TypeFillChanged,
		AccountIDs: []string{"acct-1"},
	})
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Events: eventHub,
	})
	server := httptest.NewServer(handler)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/events/stream?account_id=acct-1", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Header.Set("Last-Event-ID", first.ID)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("request event stream: %v", err)
	}
	defer resp.Body.Close()

	lines := make(chan string, 32)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	waitForSSELine(t, lines, "event: relay.connected")
	waitForSSELine(t, lines, "id: "+second.ID)
	waitForSSELine(t, lines, "event: fill.changed")
}

func TestEventsStreamMakesRestartGapExplicit(t *testing.T) {
	eventHub := events.NewHubWithReplayCapacity(8)
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Events: eventHub,
	})
	server := httptest.NewServer(handler)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/events/stream?account_id=acct-1", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Header.Set("Last-Event-ID", "evt-old-process-42")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("request event stream: %v", err)
	}
	defer resp.Body.Close()

	lines := make(chan string, 32)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	waitForSSELine(t, lines, "event: relay.connected")
	waitForSSELine(t, lines, "event: relay.gap")
}

func TestMethodNotAllowed(t *testing.T) {
	handler := New(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func waitForSSELine(t *testing.T, lines <-chan string, want string) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stream closed before %q", want)
			}
			if line == want {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %q", want)
		}
	}
}

func TestSubmitOrderAccepted(t *testing.T) {
	submitter := &fakeOrderSubmitter{
		result: orderflow.SubmitOrderResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderSubmit,
			Order: trading.Order{
				AccountID:      "acct-1",
				GatewayOrderID: "gw-1",
				Status:         trading.OrderStatusCreated,
			},
			MessageID:      "msg-1",
			StreamKey:      "relay:prod:v1:huaxin:gw-1:cmd.trade",
			StreamID:       "1-0",
			IdempotencyKey: "idem-1",
			Published: redisstream.CommandPublishResult{
				StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.trade",
				StreamID:  "1-0",
				BodyBytes: 123,
			},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: submitter,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{
		"account_id":"acct-1",
		"symbol":"600000",
		"exchange":"SH",
		"trade_side":"B",
		"business_type":"S",
		"offset_type":"C",
		"price":9.54,
		"qty":100
	}`))
	req.Header.Set("X-Request-ID", "req-submit")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if submitter.requestID != "req-submit" {
		t.Fatalf("request id passed to submitter = %q", submitter.requestID)
	}
	if submitter.req.AccountID != "acct-1" || submitter.req.Symbol != "600000" {
		t.Fatalf("submit request = %#v", submitter.req)
	}
	if !strings.Contains(rec.Body.String(), "msg-1") {
		t.Fatalf("response missing result: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"order.submit"`) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestSubmitOrderReplayReturnsOK(t *testing.T) {
	submitter := &fakeOrderSubmitter{
		result: orderflow.SubmitOrderResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderSubmit,
			Order: trading.Order{
				AccountID:      "acct-1",
				GatewayOrderID: "gateway-1",
				Status:         trading.OrderStatusCancelled,
			},
			IdempotencyKey: "idem-1",
			Replayed:       true,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: submitter,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{
		"account_id":"acct-1",
		"gateway_order_id":"gateway-1",
		"symbol":"600000",
		"exchange":"SH",
		"trade_side":"B",
		"business_type":"S",
		"price":9.67,
		"qty":100,
		"idempotency_key":"idem-1"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"replayed":true`) {
		t.Fatalf("response missing replayed marker: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"order.submit"`) {
		t.Fatalf("replay response missing action: %s", rec.Body.String())
	}
}

func TestSubmitOrderUnavailableWithoutService(t *testing.T) {
	handler := New(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestSubmitOrderTradingDisabled(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{err: orderflow.ErrTradingDisabled},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{
		"account_id":"acct-1",
		"symbol":"600000",
		"exchange":"SH",
		"trade_side":"B",
		"business_type":"S",
		"price":9.54,
		"qty":100
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
}

func TestSubmitOrderMissingPublisherUnavailable(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{err: orderflow.ErrMissingPublisher},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{
		"account_id":"acct-1",
		"symbol":"600000",
		"exchange":"SH",
		"trade_side":"B",
		"business_type":"S",
		"price":9.67,
		"qty":100
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
}

func TestSubmitOrderIdempotencyConflict(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{err: orderflow.ErrIdempotencyConflict},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{
		"account_id":"acct-1",
		"symbol":"600000",
		"exchange":"SH",
		"trade_side":"B",
		"business_type":"S",
		"price":9.67,
		"qty":100,
		"idempotency_key":"idem-1"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"IDEMPOTENCY_CONFLICT"`) {
		t.Fatalf("response missing idempotency code: %s", rec.Body.String())
	}
}

func TestSubmitOrderPublicationUnknown(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{err: ledger.ErrSecuritiesCommandUncertain},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{"account_id":"acct-1","symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","price":9.67,"qty":100,"idempotency_key":"idem-1"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"CONFLICT"`) || !strings.Contains(rec.Body.String(), "do not resend") {
		t.Fatalf("unknown publication must not invite a new order: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubmitOrderUnsupportedBusinessType(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{err: orderflow.ErrUnsupportedBusinessType},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{
		"account_id":"acct-1",
		"symbol":"510300",
		"exchange":"SH",
		"trade_side":"B",
		"business_type":"E",
		"price":4.818,
		"qty":100
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusNotImplemented, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"NOT_IMPLEMENTED"`) {
		t.Fatalf("response missing not implemented code: %s", rec.Body.String())
	}
}

func TestSubmitOrderBadJSON(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{bad-json`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestBatchSubmitOrdersAccepted(t *testing.T) {
	service := &fakeOrderSubmitter{
		batchResult: orderflow.BatchSubmitOrderResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderBatchSubmit,
			Orders: []trading.Order{
				{AccountID: "acct-1", GatewayOrderID: "gw-b1", Status: trading.OrderStatusCreated},
				{AccountID: "acct-1", GatewayOrderID: "gw-b2", Status: trading.OrderStatusCreated},
			},
			MessageID:      "msg-batch-1",
			StreamKey:      "relay:prod:v1:huaxin:gw-1:cmd.trade",
			StreamID:       "3-0",
			IdempotencyKey: "idem-batch-1",
			Published: redisstream.CommandPublishResult{
				StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.trade",
				StreamID:  "3-0",
				BodyBytes: 256,
			},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders/batch", strings.NewReader(`{
		"account_id":"acct-1",
		"orders":[
			{"symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","price":9.67,"qty":100},
			{"symbol":"000001","exchange":"SZ","trade_side":"B","business_type":"S","price":11.24,"qty":100}
		],
		"idempotency_key":"idem-batch-1"
	}`))
	req.Header.Set("X-Request-ID", "req-batch")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.batchReq.AccountID != "acct-1" || len(service.batchReq.Orders) != 2 || service.batchRequestID != "req-batch" {
		t.Fatalf("batch request = %#v request_id=%s", service.batchReq, service.batchRequestID)
	}
	if !strings.Contains(rec.Body.String(), "msg-batch-1") {
		t.Fatalf("response missing result: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"order.batch.submit"`) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestBatchSubmitOrdersReplayReturnsOKWithAction(t *testing.T) {
	service := &fakeOrderSubmitter{
		batchResult: orderflow.BatchSubmitOrderResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderBatchSubmit,
			Orders: []trading.Order{{
				AccountID:      "acct-1",
				ClientOrderID:  "client-b1",
				GatewayOrderID: "gw-b1",
				Status:         trading.OrderStatusWorking,
			}},
			MessageID:      "msg-batch-1",
			StreamKey:      "relay:test:v1:huaxin:gw-1:cmd.trade",
			StreamID:       "3-0",
			IdempotencyKey: "idem-batch-1",
			Replayed:       true,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders/batch", strings.NewReader(`{
		"account_id":"acct-1",
		"orders":[{"client_order_id":"client-b1","gateway_order_id":"gw-b1","symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","price":9.67,"qty":100,"idempotency_key":"idem-child-1"}],
		"idempotency_key":"idem-batch-1"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"order.batch.submit"`) || !strings.Contains(rec.Body.String(), `"replayed":true`) {
		t.Fatalf("batch replay response is incomplete: %s", rec.Body.String())
	}
}

func TestCancelOrderAccepted(t *testing.T) {
	service := &fakeOrderSubmitter{
		cancelResult: orderflow.CancelOrderResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderCancel,
			Order: trading.Order{
				AccountID:      "acct-1",
				GatewayOrderID: "gateway-1",
				Status:         trading.OrderStatusWorking,
			},
			CancelID:       "cancel-1",
			MessageID:      "msg-cancel-1",
			StreamKey:      "relay:prod:v1:huaxin:gw-1:cmd.trade",
			StreamID:       "2-0",
			IdempotencyKey: "idem-cancel-1",
			Published: redisstream.CommandPublishResult{
				StreamKey: "relay:prod:v1:huaxin:gw-1:cmd.trade",
				StreamID:  "2-0",
				BodyBytes: 123,
			},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders/gateway-1/cancel", strings.NewReader(`{
		"account_id":"acct-1",
		"gateway_order_id":"gateway-1"
	}`))
	req.Header.Set("X-Request-ID", "req-cancel")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.cancelReq.GatewayOrderID != "gateway-1" || service.cancelRequestID != "req-cancel" {
		t.Fatalf("cancel request = %#v request_id=%s", service.cancelReq, service.cancelRequestID)
	}
	if !strings.Contains(rec.Body.String(), "msg-cancel-1") {
		t.Fatalf("response missing result: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"order.cancel"`) {
		t.Fatalf("response missing action: %s", rec.Body.String())
	}
}

func TestCancelOrderReplayReturnsOK(t *testing.T) {
	service := &fakeOrderSubmitter{
		cancelResult: orderflow.CancelOrderResult{
			AccountID: "acct-1",
			Action:    redisstream.ActionOrderCancel,
			Order: trading.Order{
				AccountID:      "acct-1",
				GatewayOrderID: "gateway-1",
				Status:         trading.OrderStatusCancelled,
			},
			CancelID:       "cancel-1",
			MessageID:      "msg-cancel-1",
			StreamKey:      "relay:test:v1:huaxin:gw-1:cmd.trade",
			StreamID:       "2-0",
			IdempotencyKey: "idem-cancel-1",
			Replayed:       true,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders/gateway-1/cancel", strings.NewReader(`{
		"account_id":"acct-1",
		"gateway_order_id":"gateway-1",
		"cancel_id":"cancel-1",
		"idempotency_key":"idem-cancel-1"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"order.cancel"`) || !strings.Contains(rec.Body.String(), `"replayed":true`) {
		t.Fatalf("cancel replay response is incomplete: %s", rec.Body.String())
	}
}

func TestCancelOrderPathBodyMismatch(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders/gateway-1/cancel", strings.NewReader(`{
		"account_id":"acct-1",
		"gateway_order_id":"gateway-2"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestCancelOrderTerminalConflict(t *testing.T) {
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: &fakeOrderSubmitter{cancelErr: orderflow.ErrOrderTerminalNotCancelable},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/orders/gateway-1/cancel", strings.NewReader(`{
		"account_id":"acct-1",
		"gateway_order_id":"gateway-1"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body.String())
	}
}

func TestListOrders(t *testing.T) {
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{
			Orders: []trading.Order{{AccountID: "acct-1", GatewayOrderID: "gateway-1"}},
			Query:  trading.OrderQuery{AccountID: "acct-1", Limit: 5},
			Count:  1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/orders?account_id=acct-1&status=working&strategy_type=stock_cross_section&strategy_id=strategy-a&basket_id=basket-1&origin_message_id=msg-batch-1&limit=5", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if service.orderQuery.AccountID != "acct-1" || service.orderQuery.Status != trading.OrderStatusWorking || service.orderQuery.Limit != 5 {
		t.Fatalf("query = %#v", service.orderQuery)
	}
	if service.orderQuery.StrategyType != "stock_cross_section" || service.orderQuery.StrategyID != "strategy-a" || service.orderQuery.BasketID != "basket-1" {
		t.Fatalf("strategy query = %#v", service.orderQuery)
	}
	if service.orderQuery.OriginMessageID != "msg-batch-1" {
		t.Fatalf("origin_message_id = %q", service.orderQuery.OriginMessageID)
	}
	if service.orderQuery.TradeDate != timeutil.Now().Format("2006-01-02") {
		t.Fatalf("default trade date = %q", service.orderQuery.TradeDate)
	}
	if !strings.Contains(rec.Body.String(), `"count":1`) {
		t.Fatalf("response missing count: %s", rec.Body.String())
	}
}

func TestActivityPagesCanSkipEnrichment(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("ledger-only query requested market metadata")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer meridian.Close()
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Count: 1, NextCursor: "2",
			Orders: []trading.Order{{Symbol: "600000", Exchange: trading.ExchangeSH}}},
		listFillsResult: orderflow.ListFillsResult{Count: 1, NextCursor: "2",
			Fills: []trading.Fill{{Symbol: "600000", Exchange: trading.ExchangeSH}}},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: service})
	for _, path := range []string{"/v1/orders", "/v1/fills", "/v1/history/orders", "/v1/history/fills"} {
		for flag, want := range map[string]int{"false": http.StatusOK, "invalid": http.StatusBadRequest} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?account_id=acct-1&cursor=1&limit=1&enrich="+flag, nil))
			if rec.Code != want || (want == http.StatusOK && !strings.Contains(rec.Body.String(), `"next_cursor":"2"`)) {
				t.Fatalf("%s enrich=%s: %d %s", path, flag, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestListOrdersEnrichesInstrumentName(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metadata/instruments" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("security_ids"); got != "000767.SZ" {
			t.Fatalf("security_ids = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"security_id":"000767.SZ","name":"晋控电力"}],"meta":{"count":1}}`)
	}))
	defer meridian.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{
			Orders: []trading.Order{{
				AccountID:      "acct-1",
				GatewayOrderID: "external-1",
				Symbol:         "000767",
				Exchange:       trading.ExchangeSZ,
			}},
			Count: 1,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/orders?account_id=acct-1&limit=5", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"name":"晋控电力"`) {
		t.Fatalf("response missing instrument name: %s", rec.Body.String())
	}
}

func TestHistoryOrdersUsesExplicitDateRange(t *testing.T) {
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Count: 0},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/history/orders?account_id=acct-1&date_from=20260612&date_to=20260613", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !service.orderQuery.History || service.orderQuery.TradeDate != "" || service.orderQuery.DateFrom != "20260612" || service.orderQuery.DateTo != "20260613" {
		t.Fatalf("history order query = %#v", service.orderQuery)
	}
}

func TestListFills(t *testing.T) {
	service := &fakeOrderSubmitter{
		listFillsResult: orderflow.ListFillsResult{
			Fills: []trading.Fill{{FillID: "fill-1", AccountID: "acct-1", GatewayOrderID: "gateway-1"}},
			Query: trading.FillQuery{AccountID: "acct-1", Limit: 5},
			Count: 1,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/fills?account_id=acct-1&strategy_type=etf_t0&t0_order_group_id=t0-1&limit=5", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if service.fillQuery.AccountID != "acct-1" || service.fillQuery.Limit != 5 {
		t.Fatalf("query = %#v", service.fillQuery)
	}
	if service.fillQuery.TradeDate != timeutil.Now().Format("2006-01-02") {
		t.Fatalf("default trade date = %q", service.fillQuery.TradeDate)
	}
	if service.fillQuery.StrategyType != "etf_t0" || service.fillQuery.T0OrderGroupID != "t0-1" {
		t.Fatalf("strategy fill query = %#v", service.fillQuery)
	}
	if !strings.Contains(rec.Body.String(), `"count":1`) {
		t.Fatalf("response missing count: %s", rec.Body.String())
	}
}

func TestListFillsEnrichesInstrumentName(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metadata/instruments" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("security_ids"); got != "601728.SH" {
			t.Fatalf("security_ids = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"security_id":"601728.XSHG","name":"中国电信"}],"meta":{"count":1}}`)
	}))
	defer meridian.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	service := &fakeOrderSubmitter{
		listFillsResult: orderflow.ListFillsResult{
			Fills: []trading.Fill{{
				FillID:         "fill-1",
				AccountID:      "acct-1",
				GatewayOrderID: "external-1",
				Symbol:         "601728",
				Exchange:       trading.ExchangeSH,
			}},
			Count: 1,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/fills?account_id=acct-1&limit=5", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"name":"中国电信"`) {
		t.Fatalf("response missing instrument name: %s", rec.Body.String())
	}
}

func TestJobRunPostPersistsReport(t *testing.T) {
	store := &fakeJobRunStore{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Jobs: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/jobs/runs", strings.NewReader(`{
		"trigger":"unit-test",
		"report":{
			"ok":true,
			"job":"pre_open_init",
			"timezone":"Asia/Shanghai",
			"trading_day":{"target_trade_date":"20260614"}
		}
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if store.saved.JobName != "pre_open_init" || store.saved.TargetTradeDate != "20260614" || store.saved.Trigger != "unit-test" {
		t.Fatalf("saved job run = %#v", store.saved)
	}
}

func TestSettlementSnapshotPostWritesCloseSnapshots(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{
			Asset: trading.Asset{AccountID: "acct-1", NetAsset: 1200000, CashAvailable: 1000000, MarketValue: 200000},
		},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
			Count:     1,
		},
		listOrdersResult: orderflow.ListOrdersResult{
			Orders: []trading.Order{{AccountID: "acct-1", GatewayOrderID: "gw-working", Status: trading.OrderStatusWorking}},
			Count:  1,
		},
		listFillsResult: orderflow.ListFillsResult{
			Fills: []trading.Fill{{FillID: "fill-1", AccountID: "acct-1", GatewayOrderID: "gw-filled"}},
			Count: 1,
		},
	}
	store := &fakeSettlementStore{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders:      service,
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"settlement-20260612",
		"trade_date":"20260612",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"source":"post_close_settlement"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.assetAccountID != "acct-1" || service.positionQuery.AccountID != "acct-1" {
		t.Fatalf("service queries asset=%q positions=%#v", service.assetAccountID, service.positionQuery)
	}
	if service.orderQuery.TradeDate != "2026-06-12" || !service.orderQuery.History {
		t.Fatalf("order query = %#v", service.orderQuery)
	}
	if len(store.assetSnapshots) != 1 || store.assetSnapshots[0].tradeDate != "2026-06-12" || store.assetSnapshots[0].snapshotType != "close" {
		t.Fatalf("asset snapshots = %#v", store.assetSnapshots)
	}
	if len(store.positionSnapshots) != 1 || store.positionSnapshots[0].position.TradeDate != "2026-06-12" || store.positionSnapshots[0].snapshotType != "close" {
		t.Fatalf("position snapshots = %#v", store.positionSnapshots)
	}
	if store.reconciliation.RunID != "settlement-20260612" || store.reconciliation.Status != "completed" {
		t.Fatalf("reconciliation = %#v", store.reconciliation)
	}
	if len(store.inputs) != 4 {
		t.Fatalf("reconciliation inputs = %#v", store.inputs)
	}
	if len(store.breaks) != 1 || store.breaks[0].BreakType != "non_terminal_order" {
		t.Fatalf("reconciliation breaks = %#v", store.breaks)
	}
	if !strings.Contains(rec.Body.String(), `"non_terminal_orders":1`) {
		t.Fatalf("response missing non-terminal count: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"reconciliation_breaks":1`) {
		t.Fatalf("response missing break count: %s", rec.Body.String())
	}
}

func TestSettlementSnapshotPostWritesOpenAssetAndPositions(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metadata/trading-day":
			if r.URL.Query().Get("date") != "20260614" {
				t.Fatalf("previous trading-day query = %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"data":{"date":20260614,"is_trading_day":false,"previous_or_current_trading_date":20260612}}`)
		case "/v1/market/bars":
			query := r.URL.Query()
			if query.Get("security_ids") != "600000.SH" || query.Get("start_date") != "20260612" || query.Get("end_date") != "20260612" || query.Get("adjustment") != "none" {
				t.Fatalf("open valuation bars query = %s", query.Encode())
			}
			_, _ = io.WriteString(w, `{"data":[{"security_id":"600000.SH","trade_date":20260612,"open":9.7,"close":9.8}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer meridian.Close()

	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{
			Asset: trading.Asset{AccountID: "acct-1", NetAsset: 1100000, CashAvailable: 1100000, CashTotal: 1100000},
		},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
			Count:     1,
		},
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders:      service,
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"pre_open_init-20260615",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"open",
		"source":"pre_open_init",
		"captured_at":"2026-06-15T09:01:04.75751+08:00"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 1 || store.assetSnapshots[0].snapshotType != "open" || store.assetSnapshots[0].source != "pre_open_init" {
		t.Fatalf("asset snapshots = %#v", store.assetSnapshots)
	}
	if len(store.positionSnapshots) != 1 || store.positionSnapshots[0].snapshotType != "open" || store.positionSnapshots[0].position.SnapshotType != "open" {
		t.Fatalf("open position snapshots = %#v", store.positionSnapshots)
	}
	if store.positionSnapshots[0].position.LastPrice != 9.8 || math.Abs(store.positionSnapshots[0].position.MarketValue-980) > 0.000001 {
		t.Fatalf("open position valuation = %#v", store.positionSnapshots[0].position)
	}
	if math.Abs(store.assetSnapshots[0].asset.MarketValue-980) > 0.000001 || math.Abs(store.assetSnapshots[0].asset.NetAsset-1100980) > 0.000001 {
		t.Fatalf("open asset valuation = %#v", store.assetSnapshots[0].asset)
	}
	wantCapturedAt := time.Date(2026, 6, 15, 9, 1, 4, 757510000, timeutil.Location())
	if !store.assetSnapshots[0].capturedAt.Equal(wantCapturedAt) || !store.positionSnapshots[0].capturedAt.Equal(wantCapturedAt) {
		t.Fatalf("snapshot captured_at asset=%s position=%s, want %s", store.assetSnapshots[0].capturedAt, store.positionSnapshots[0].capturedAt, wantCapturedAt)
	}
	if !strings.Contains(rec.Body.String(), `"captured_at":"2026-06-15T09:01:04.75751+08:00"`) {
		t.Fatalf("response missing captured_at: %s", rec.Body.String())
	}
	if store.reconciliation.RunID != "pre_open_init-20260615" || store.reconciliation.Source != "pre_open_init" {
		t.Fatalf("reconciliation = %#v", store.reconciliation)
	}
}

func TestOpenSnapshotDoesNotWriteCashOnlyAssetWhenPreviousCloseIsMissing(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metadata/trading-day":
			_, _ = io.WriteString(w, `{"data":{"date":20260614,"is_trading_day":false,"previous_or_current_trading_date":20260612}}`)
		case "/v1/market/bars":
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer meridian.Close()

	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{
			AccountID: "acct-1", CashAvailable: 1100000, CashTotal: 1100000, NetAsset: 1100000,
		}},
		positionsResult: orderflow.ListPositionsResult{Positions: []trading.Position{{
			AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100,
		}}, Count: 1},
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}},
	}
	store := &fakeSettlementStore{}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"pre_open_init-20260615-missing-bars",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"open",
		"source":"pre_open_init"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 0 || len(store.positionSnapshots) != 0 {
		t.Fatalf("missing previous close must not write open snapshots: assets=%#v positions=%#v", store.assetSnapshots, store.positionSnapshots)
	}
	if !strings.Contains(rec.Body.String(), `open market valuation missing for 1 positions: 600000.SH`) {
		t.Fatalf("response missing open valuation error: %s", rec.Body.String())
	}
}

func TestSettlementSnapshotResolvesQueuedAshareDayOrderAtClose(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult:     orderflow.GetAssetResult{Asset: trading.Asset{AccountID: "acct-1", NetAsset: 1000}},
		positionsResult: orderflow.ListPositionsResult{Positions: []trading.Position{}, Count: 0},
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{{
			AccountID:         "acct-1",
			GatewayOrderID:    "queued-expiry",
			TradeDate:         "2026-08-07",
			Symbol:            "159915",
			Exchange:          trading.ExchangeSZ,
			TradeSide:         trading.TradeSideBuy,
			BusinessType:      trading.BusinessTypeStock,
			OrderQty:          1000000,
			LeavesQty:         1000000,
			Status:            trading.OrderStatusWorking,
			GatewayStatus:     trading.GatewayStatusWorking,
			AdapterStatusName: "queued",
		}}, Count: 1},
		listFillsResult: orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post_close_settlement-20260807",
		"trade_date":"20260807",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"source":"post_close_settlement",
		"captured_at":"2026-08-07T15:01:30+08:00"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(store.breaks) != 1 || store.breaks[0].Status != "resolved" || store.breaks[0].Severity != "info" {
		t.Fatalf("reconciliation breaks = %#v", store.breaks)
	}
	if !strings.Contains(rec.Body.String(), `"non_terminal_orders":0`) ||
		!strings.Contains(rec.Body.String(), `"day_end_expired_orders":1`) ||
		!strings.Contains(rec.Body.String(), `"reconciliation_breaks":0`) {
		t.Fatalf("response missing day-end expiry classification: %s", rec.Body.String())
	}
	payload := store.breaks[0].InternalPayload
	if payload["effective_status"] != trading.OrderStatusCancelled || payload["terminal_time_basis"] != "A_share_trading_day_close" || payload["raw_status_preserved"] != true {
		t.Fatalf("expiry payload = %#v", payload)
	}
}

func TestSettlementSnapshotOnlyRecoverySkipsEnrichmentAndReconciliation(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{
			Asset: trading.Asset{AccountID: "acct-1", NetAsset: 1300000},
		},
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{{
				AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH,
				Quantity: 100, SellableQty: 100, AvgCost: 9.5, LastPrice: 9.6,
			}},
			Count: 1,
		},
		listOrdersErr: errors.New("orders must not be queried"),
		listFillsErr:  errors.New("fills must not be queried"),
	}
	store := &fakeSettlementStore{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders:      service,
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"pre_open_init-20260615-recovery",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"open",
		"source":"pre_open_init_recovery",
		"captured_at":"2026-06-15T09:01:04+08:00",
		"snapshot_only":true
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.orderQuery.AccountID != "" || service.fillQuery.AccountID != "" {
		t.Fatalf("snapshot-only recovery queried orders/fills: order=%#v fill=%#v", service.orderQuery, service.fillQuery)
	}
	if len(store.inputs) != 0 || store.reconciliation.RunID != "" {
		t.Fatalf("snapshot-only recovery wrote reconciliation: inputs=%#v run=%#v", store.inputs, store.reconciliation)
	}
	if len(store.positionSnapshots) != 1 || store.positionSnapshots[0].position.LastPrice != 9.6 {
		t.Fatalf("snapshot-only recovery changed source position: %#v", store.positionSnapshots)
	}
	if !strings.Contains(rec.Body.String(), `"snapshot_only":true`) || !strings.Contains(rec.Body.String(), `"reconciliation_inputs":0`) {
		t.Fatalf("response missing snapshot-only summary: %s", rec.Body.String())
	}
}

func TestBrokerCloseSnapshotCapturesCurrentBrokerLedgerWithoutMarketOrReconciliation(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult: orderflow.GetAssetResult{Asset: trading.Asset{AccountID: "acct-1", NetAsset: 1300000}},
		positionsResult: orderflow.ListPositionsResult{Positions: []trading.Position{{
			AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH,
			Quantity: 100, AvgCost: 9.5, LastPrice: 9.6,
		}}, Count: 1},
		listOrdersErr: errors.New("orders must not be queried during broker capture"),
		listFillsErr:  errors.New("fills must not be queried during broker capture"),
	}
	store := &fakeSettlementStore{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post_close_capture-20260615",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"broker_close",
		"source":"post_close_capture"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 1 || store.assetSnapshots[0].snapshotType != "broker_close" {
		t.Fatalf("asset snapshots = %#v", store.assetSnapshots)
	}
	if len(store.positionSnapshots) != 1 || store.positionSnapshots[0].snapshotType != "broker_close" {
		t.Fatalf("position snapshots = %#v", store.positionSnapshots)
	}
	if service.orderQuery.AccountID != "" || service.fillQuery.AccountID != "" || store.reconciliation.RunID != "" {
		t.Fatalf("broker capture queried settlement ledgers or wrote reconciliation")
	}
	if !strings.Contains(rec.Body.String(), `"snapshot_only":true`) {
		t.Fatalf("response missing capture-only state: %s", rec.Body.String())
	}
}

func TestCloseSnapshotCanPromoteBrokerCloseWithoutReadingCurrentAccount(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/market/bars" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		query := r.URL.Query()
		if query.Get("security_ids") != "600000.SH" || query.Get("start_date") != "20260615" || query.Get("end_date") != "20260615" || query.Get("frequency") != "1d" || query.Get("adjustment") != "none" {
			t.Fatalf("historical bars query = %s", query.Encode())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"security_id":"600000.SH","trade_date":20260615,"open":9.7,"close":9.8}],"meta":{"count":1}}`)
	}))
	defer meridian.Close()

	capturedAt := time.Date(2026, 6, 15, 15, 1, 7, 0, timeutil.Location())
	service := &fakeOrderSubmitter{
		assetErr:         errors.New("current asset must not be read"),
		positionsErr:     errors.New("current positions must not be read"),
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{
		assetSnapshotResult: trading.Asset{AccountID: "acct-1", CashTotal: 1300000, NetAsset: 1300000, UpdatedAt: capturedAt},
		positionSnapshotResults: []trading.Position{{
			AccountID: "acct-1", TradeDate: "2026-06-15", SnapshotType: "broker_close",
			Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, UpdatedAt: capturedAt,
		}},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post_close_settlement-20260615",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"input_snapshot_type":"broker_close",
		"source":"post_close_settlement"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if service.assetAccountID != "" || service.positionQuery.AccountID != "" {
		t.Fatalf("promotion read current ledger: asset=%q positions=%#v", service.assetAccountID, service.positionQuery)
	}
	if store.assetSnapshotQueryType != "broker_close" || store.positionSnapshotQuery.SnapshotType != "broker_close" {
		t.Fatalf("source snapshot queries = %q/%#v", store.assetSnapshotQueryType, store.positionSnapshotQuery)
	}
	if len(store.assetSnapshots) != 1 || store.assetSnapshots[0].snapshotType != "close" || !store.assetSnapshots[0].capturedAt.Equal(capturedAt) {
		t.Fatalf("promoted asset snapshots = %#v, response = %s", store.assetSnapshots, rec.Body.String())
	}
	if math.Abs(store.assetSnapshots[0].asset.MarketValue-980) > 0.000001 || math.Abs(store.assetSnapshots[0].asset.NetAsset-1300980) > 0.000001 {
		t.Fatalf("promoted asset valuation = %#v", store.assetSnapshots[0].asset)
	}
	if len(store.positionSnapshots) != 1 || store.positionSnapshots[0].position.LastPrice != 9.8 || math.Abs(store.positionSnapshots[0].position.MarketValue-980) > 0.000001 {
		t.Fatalf("promoted position snapshots = %#v", store.positionSnapshots)
	}
	if store.reconciliation.RunID != "post_close_settlement-20260615" {
		t.Fatalf("reconciliation = %#v", store.reconciliation)
	}
}

func TestCloseSnapshotIncludesReverseRepoPrincipalReceivable(t *testing.T) {
	capturedAt := time.Date(2026, 9, 14, 15, 1, 7, 0, timeutil.Location())
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}},
		listFillsResult: orderflow.ListFillsResult{Fills: []trading.Fill{{
			FillID: "fill-repo", AccountID: "acct-1", GatewayOrderID: "repo-1",
			Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, Price: 1.5, Qty: 10,
			MatchedAt: capturedAt.Add(-time.Minute),
		}}, Count: 1},
	}
	store := &fakeSettlementStore{
		assetSnapshotResult:     trading.Asset{AccountID: "acct-1", CashTotal: 1000, NetAsset: 1000, UpdatedAt: capturedAt},
		positionSnapshotResults: []trading.Position{},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post-close-repo-20260914",
		"trade_date":"20260914",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"input_snapshot_type":"broker_close",
		"source":"post_close_settlement"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(store.assetSnapshots) != 1 {
		t.Fatalf("asset snapshots = %#v", store.assetSnapshots)
	}
	asset := store.assetSnapshots[0].asset
	if asset.ReverseRepoReceivable != 1000 || asset.NetAsset != 2000 {
		t.Fatalf("close reverse repo asset = %#v", asset)
	}
}

func TestCloseSnapshotDoesNotAddReverseRepoFillAfterBrokerCapture(t *testing.T) {
	capturedAt := time.Date(2026, 9, 14, 15, 1, 7, 0, timeutil.Location())
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}},
		listFillsResult: orderflow.ListFillsResult{Fills: []trading.Fill{{
			FillID: "fill-repo-late", AccountID: "acct-1", GatewayOrderID: "repo-late",
			Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, Price: 1.5, Qty: 10,
			MatchedAt: capturedAt.Add(time.Minute),
		}}, Count: 1},
	}
	store := &fakeSettlementStore{
		assetSnapshotResult:     trading.Asset{AccountID: "acct-1", CashTotal: 1000, NetAsset: 1000, UpdatedAt: capturedAt},
		positionSnapshotResults: []trading.Position{},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post-close-repo-late-20260914",
		"trade_date":"20260914",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"input_snapshot_type":"broker_close",
		"source":"post_close_settlement"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(store.assetSnapshots) != 1 {
		t.Fatalf("asset snapshots = %#v", store.assetSnapshots)
	}
	asset := store.assetSnapshots[0].asset
	if asset.ReverseRepoReceivable != 0 || asset.NetAsset != 1000 {
		t.Fatalf("late reverse repo must not be added to older broker cash: %#v", asset)
	}
}

func TestApplyPositionTotalsToAssetIncludesMarketValueWithoutCash(t *testing.T) {
	asset := applyPositionTotalsToAsset(trading.Asset{AccountID: "acct-1"}, assetPositionTotals{
		marketValue: 250000,
		fundValue:   250000,
	})

	if asset.NetAsset != 250000 || asset.MarketValue != 250000 || asset.FundValue != 250000 {
		t.Fatalf("asset = %#v", asset)
	}
}

func TestCloseSnapshotDoesNotOverwriteWhenHistoricalBarsAreMissing(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/market/bars" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[],"meta":{"count":0}}`)
	}))
	defer meridian.Close()

	capturedAt := time.Date(2026, 6, 15, 15, 1, 7, 0, timeutil.Location())
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{
		assetSnapshotResult: trading.Asset{AccountID: "acct-1", NetAsset: 1300000, UpdatedAt: capturedAt},
		positionSnapshotResults: []trading.Position{{
			AccountID: "acct-1", TradeDate: "2026-06-15", SnapshotType: "broker_close",
			Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, UpdatedAt: capturedAt,
		}},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post_close_settlement-20260615",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"input_snapshot_type":"broker_close",
		"source":"post_close_settlement"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 0 || len(store.positionSnapshots) != 0 {
		t.Fatalf("missing market data must not overwrite close snapshots: assets=%#v positions=%#v", store.assetSnapshots, store.positionSnapshots)
	}
	if !strings.Contains(rec.Body.String(), `close market valuation missing for 1 positions: 600000.SH`) {
		t.Fatalf("response missing valuation error: %s", rec.Body.String())
	}
}

func TestCloseSnapshotFromReconcileDoesNotOverwriteWhenHistoricalBarsAreMissing(t *testing.T) {
	meridian := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/market/bars" {
			t.Fatalf("unexpected meridian path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[],"meta":{"count":0}}`)
	}))
	defer meridian.Close()

	capturedAt := time.Date(2026, 6, 15, 15, 1, 7, 0, timeutil.Location())
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{
		assetSnapshotResult: trading.Asset{AccountID: "acct-1", NetAsset: 1300000, UpdatedAt: capturedAt},
		positionSnapshotResults: []trading.Position{{
			AccountID: "acct-1", TradeDate: "2026-06-15", SnapshotType: "reconcile",
			Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, UpdatedAt: capturedAt,
		}},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = meridian.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"historical-close-20260615",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"input_snapshot_type":"reconcile",
		"source":"historical_asset_revaluation_v28"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 0 || len(store.positionSnapshots) != 0 {
		t.Fatalf("missing market data must not overwrite close snapshots: assets=%#v positions=%#v", store.assetSnapshots, store.positionSnapshots)
	}
	if !strings.Contains(rec.Body.String(), `close market valuation missing for 1 positions: 600000.SH`) {
		t.Fatalf("response missing valuation error: %s", rec.Body.String())
	}
}

func TestCloseSnapshotDoesNotTreatAssetOnlyReconcileAsFlatPosition(t *testing.T) {
	service := &fakeOrderSubmitter{
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{
		assetSnapshotResult: trading.Asset{
			AccountID: "acct-1", CashTotal: 1000, MarketValue: 500, NetAsset: 1500,
		},
		positionSnapshotResults: []trading.Position{},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders: service, Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"historical-close-asset-only",
		"trade_date":"20260615",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"input_snapshot_type":"reconcile",
		"source":"historical_asset_revaluation"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 0 || len(store.positionSnapshots) != 0 {
		t.Fatalf("asset-only reconcile must not overwrite close snapshots: assets=%#v positions=%#v", store.assetSnapshots, store.positionSnapshots)
	}
	if !strings.Contains(rec.Body.String(), `reconcile positions are missing for reported market value 500.000000`) {
		t.Fatalf("response missing incomplete input error: %s", rec.Body.String())
	}
}

func TestSettlementSnapshotAccountErrorIsNonFatal(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetErr: errors.New("asset snapshot not found"),
		positionsResult: orderflow.ListPositionsResult{
			Positions: []trading.Position{},
			Count:     0,
		},
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders:      service,
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"pre_open_init-20260617",
		"trade_date":"20260617",
		"account_ids":["acct-new"],
		"snapshot_type":"open",
		"source":"pre_open_init"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.assetSnapshots) != 0 {
		t.Fatalf("asset snapshots = %#v", store.assetSnapshots)
	}
	if store.reconciliation.Status != "completed" || store.reconciliation.ErrorMessage != "" {
		t.Fatalf("reconciliation = %#v", store.reconciliation)
	}
	if len(store.breaks) != 1 || store.breaks[0].BreakType != "account_refresh_failed" || store.breaks[0].AccountID != "acct-new" {
		t.Fatalf("breaks = %#v", store.breaks)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"status":"completed"`) || !strings.Contains(body, `"account_error_count":1`) || !strings.Contains(body, `"warnings"`) {
		t.Fatalf("response missing nonfatal account warning: %s", body)
	}
}

func TestSettlementSnapshotSuccessfulRerunResolvesStaleAccountBreak(t *testing.T) {
	service := &fakeOrderSubmitter{
		assetResult:      orderflow.GetAssetResult{Asset: trading.Asset{AccountID: "acct-1", CashAvailable: 1000}},
		positionsResult:  orderflow.ListPositionsResult{Positions: []trading.Position{}, Count: 0},
		listOrdersResult: orderflow.ListOrdersResult{Orders: []trading.Order{}, Count: 0},
		listFillsResult:  orderflow.ListFillsResult{Fills: []trading.Fill{}, Count: 0},
	}
	store := &fakeSettlementStore{breaks: []ledger.ReconciliationBreak{{
		RunID:      "post_close_settlement-20260820",
		AccountID:  "acct-1",
		BreakType:  "account_refresh_failed",
		Severity:   "critical",
		Status:     "open",
		ObjectType: "account",
		ObjectID:   "acct-1",
		InternalPayload: map[string]any{
			"error": "temporary market timeout",
		},
	}}}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Orders:      service,
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(`{
		"run_id":"post_close_settlement-20260820",
		"trade_date":"20260820",
		"account_ids":["acct-1"],
		"snapshot_type":"close",
		"source":"post_close_settlement"
	}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	if len(store.breaks) != 2 {
		t.Fatalf("break writes = %#v", store.breaks)
	}
	resolved := store.breaks[1]
	if resolved.Status != "resolved" || resolved.ResolvedAt.IsZero() {
		t.Fatalf("resolved break = %#v", resolved)
	}
	if resolved.InternalPayload["resolution_source"] != "successful_settlement_rerun" {
		t.Fatalf("resolution payload = %#v", resolved.InternalPayload)
	}
	if store.breakQuery.RunID != "post_close_settlement-20260820" || store.breakQuery.AccountID != "acct-1" || store.breakQuery.Status != "open" {
		t.Fatalf("break query = %#v", store.breakQuery)
	}
}

func TestOrderFillQuantityBreaksSkipETFTransferOrders(t *testing.T) {
	orders := []trading.Order{
		{
			AccountID:      "acct-1",
			GatewayOrderID: "gw-sell",
			TradeSide:      trading.TradeSideSell,
			BusinessType:   trading.BusinessTypeStock,
			CumFilledQty:   200,
		},
		{
			AccountID:      "acct-1",
			GatewayOrderID: "gw-redemption",
			TradeSide:      trading.TradeSideRedemption,
			BusinessType:   trading.BusinessTypeETF,
			CumFilledQty:   1_000_000,
		},
	}

	breaks := orderFillQuantityBreaks("run-1", "acct-1", orders, nil)

	if len(breaks) != 1 || breaks[0].ObjectID != "gw-sell" {
		t.Fatalf("breaks = %#v, want only the secondary-market sell mismatch", breaks)
	}
}

func TestReconciliationBreaksQuery(t *testing.T) {
	store := &fakeSettlementStore{
		breaks: []ledger.ReconciliationBreak{{
			RunID:      "settlement-20260612",
			AccountID:  "acct-1",
			BreakType:  "non_terminal_order",
			Severity:   "warning",
			Status:     "open",
			ObjectType: "order",
			ObjectID:   "gw-working",
		}},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/reconciliations/breaks?run_id=settlement-20260612&status=open", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if store.breakQuery.RunID != "settlement-20260612" || store.breakQuery.Status != "open" {
		t.Fatalf("break query = %#v", store.breakQuery)
	}
	if !strings.Contains(rec.Body.String(), `"break_type":"non_terminal_order"`) {
		t.Fatalf("response missing break: %s", rec.Body.String())
	}
}

func TestDailyReviewReportAggregatesAccountBlockingAndBreaks(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", Alias: "alpha", BrokerID: "huaxin", GatewayID: "gw-1", Enabled: true},
		{AccountID: "acct-2", BrokerID: "huaxin", GatewayID: "gw-2", Enabled: true},
		{AccountID: "acct-added-later", BrokerID: "huaxin", GatewayID: "gw-3", Enabled: true},
	}
	openAccounts := []any{
		map[string]any{"account_id": "acct-1", "snapshot": map[string]any{"asset": map[string]any{"net_asset": 1000.0}, "positions_count": 1}},
		map[string]any{"account_id": "acct-2", "snapshot": map[string]any{"asset": map[string]any{"net_asset": 2000.0}, "positions_count": 2}},
	}
	openSettled := []any{
		map[string]any{"account_id": "acct-1", "asset_snapshot_written": true, "position_snapshots_written": 1, "positions_count": 1},
		map[string]any{"account_id": "acct-2", "asset_snapshot_written": true, "position_snapshots_written": 2, "positions_count": 2},
	}
	closeAccounts := []any{
		map[string]any{"account_id": "acct-1", "snapshot": map[string]any{"asset": map[string]any{"net_asset": 1010.0}, "positions_count": 1}},
		map[string]any{"account_id": "acct-2", "snapshot_blocked": true, "errors": []any{"refresh timeout"}, "snapshot": map[string]any{"asset": map[string]any{"net_asset": 2000.0}, "positions_count": 2}},
	}
	closeSettled := []any{
		map[string]any{"account_id": "acct-1", "asset_snapshot_written": true, "position_snapshots_written": 1, "positions_count": 1, "orders_count": 12, "fills_count": 9},
	}
	jobs := &fakeJobRunStore{runs: []ledger.JobRun{
		{RunID: "post-1", JobName: "post_close_settlement", TargetTradeDate: "2026-07-31", Status: "succeeded", Report: map[string]any{
			"settlement_run_id":   "post_close_settlement-20260731",
			"accounts":            closeAccounts,
			"settlement_snapshot": map[string]any{"result": map[string]any{"accounts": closeSettled}},
		}},
		{RunID: "pre-1", JobName: "pre_open_init", TargetTradeDate: "2026-07-31", Status: "succeeded", Report: map[string]any{
			"accounts":      openAccounts,
			"open_snapshot": map[string]any{"result": map[string]any{"accounts": openSettled}},
		}},
	}}
	settles := &fakeSettlementStore{breaks: []ledger.ReconciliationBreak{{
		RunID: "post_close_settlement-20260731", AccountID: "acct-1", BreakType: "order_fill_qty_mismatch",
		Severity: "warning", Status: "open", ObjectType: "order", ObjectID: "order-1", Description: "fill qty mismatch",
	}}}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Jobs: jobs, Settlements: settles, Accounts: &fakeAccountAliasStore{aliases: map[string]string{"acct-2": "beta"}},
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/reconciliations/review-report?trade_date=20260731", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data DailyReviewReport `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode review report: %v", err)
	}
	if envelope.Data.Status != "blocked" || envelope.Data.Summary.AttentionAccounts != 1 || envelope.Data.Summary.BlockedAccounts != 1 {
		t.Fatalf("review summary = %#v", envelope.Data)
	}
	if len(envelope.Data.Accounts) != 2 || envelope.Data.Accounts[0].Status != "attention" || envelope.Data.Accounts[1].Status != "blocked" {
		t.Fatalf("review accounts = %#v", envelope.Data.Accounts)
	}
	if envelope.Data.Accounts[0].Close == nil || envelope.Data.Accounts[0].Close.OrdersCount != 12 || envelope.Data.Accounts[0].Close.FillsCount != 9 {
		t.Fatalf("close snapshot = %#v", envelope.Data.Accounts[0].Close)
	}
	if envelope.Data.Accounts[1].Alias != "beta" || settles.breakQuery.RunID != "post_close_settlement-20260731" {
		t.Fatalf("alias/query = %#v / %#v", envelope.Data.Accounts[1], settles.breakQuery)
	}
}

func TestDailyReviewSnapshotUsesPersistedValuedAsset(t *testing.T) {
	updatedAt := time.Date(2026, 9, 15, 9, 1, 2, 0, timeutil.Location())
	store := &fakeSettlementStore{assetSnapshotResult: trading.Asset{
		AccountID:     "acct-1",
		CashAvailable: 900000,
		CashTotal:     900000,
		MarketValue:   125000,
		StockValue:    125000,
		NetAsset:      1025000,
		UpdatedAt:     updatedAt,
	}}
	server := &Server{settles: store}
	snapshot := &DailyReviewSnapshot{
		Persisted: true,
		Asset: map[string]any{
			"cash_available": 900000.0,
			"market_value":   0.0,
			"net_asset":      900000.0,
		},
	}

	result := server.hydrateDailyReviewSnapshotAsset(context.Background(), "acct-1", "2026-09-15", "open", snapshot)

	if result.Asset["market_value"] != 125000.0 || result.Asset["net_asset"] != 1025000.0 {
		t.Fatalf("valued open asset = %#v", result.Asset)
	}
	if result.AssetUpdatedAt != "2026-09-15T09:01:02+08:00" || store.assetSnapshotQueryType != "open" {
		t.Fatalf("snapshot metadata = %q / %q", result.AssetUpdatedAt, store.assetSnapshotQueryType)
	}
}

func TestDailyReviewSnapshotAppliesPartialOpenRecovery(t *testing.T) {
	run := &ledger.JobRun{Report: map[string]any{
		"accounts": []any{
			map[string]any{
				"account_id":       "acct-full",
				"snapshot_blocked": true,
				"errors":           []any{"BROKER_NOT_READY"},
				"snapshot":         map[string]any{"positions_count": 12},
			},
			map[string]any{
				"account_id":       "acct-position-only",
				"snapshot_blocked": true,
				"snapshot": map[string]any{
					"asset":           map[string]any{"net_asset": 1000.0},
					"positions_count": 7,
				},
			},
		},
		"recovery": map[string]any{
			"status":                      "partial_recovered",
			"position_source":             "09:01 OC raw archive",
			"position_accounts":           []any{"acct-full", "acct-position-only"},
			"asset_accounts":              []any{"acct-full"},
			"missing_open_asset_accounts": []any{"acct-position-only"},
		},
	}}

	full := dailyReviewSnapshot(run, "open_snapshot", "acct-full")
	if full == nil || !full.Persisted || full.Blocked || full.PositionSnapshots != 12 {
		t.Fatalf("full recovery snapshot = %#v", full)
	}
	if full.RecoveryStatus != "partial_recovered" || full.RecoverySource != "09:01 OC raw archive" {
		t.Fatalf("full recovery metadata = %#v", full)
	}

	positionOnly := dailyReviewSnapshot(run, "open_snapshot", "acct-position-only")
	if positionOnly == nil || positionOnly.Persisted || !positionOnly.Blocked || positionOnly.PositionSnapshots != 7 {
		t.Fatalf("position-only recovery snapshot = %#v", positionOnly)
	}
	if positionOnly.Asset != nil || positionOnly.AssetUpdatedAt != "" {
		t.Fatalf("position-only recovery exposed stale asset = %#v", positionOnly)
	}
}

func TestDailyPerformanceQuery(t *testing.T) {
	store := &fakeSettlementStore{
		performance: ledger.DailyPerformance{
			AccountID:        "acct-1",
			TradeDate:        "2026-06-12",
			NetAsset:         1200000,
			PreviousNetAsset: 1190000,
			OpenNetAsset:     1195000,
			IntradayPnL:      5000,
			IntradayReturn:   0.0041841004,
			DailyPnL:         10000,
			ReturnRate:       0.0084033613,
			FillsCount:       2,
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/daily?trade_date=20260612", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if store.performanceAccountID != "acct-1" || store.performanceTradeDate != "2026-06-12" {
		t.Fatalf("performance query = %q/%q", store.performanceAccountID, store.performanceTradeDate)
	}
	if !strings.Contains(rec.Body.String(), `"daily_pnl":10000`) {
		t.Fatalf("response missing daily pnl: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"open_net_asset":1195000`) || !strings.Contains(rec.Body.String(), `"intraday_pnl":5000`) {
		t.Fatalf("response missing open-to-close fields: %s", rec.Body.String())
	}
}

func TestMeridianMarketBarsProxy(t *testing.T) {
	var barsQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/market/bars":
			barsQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":     "600000.SH",
					"instrument_type": "stock",
					"trade_date":      20260612,
					"datetime":        "2026-06-12T15:00:00+08:00",
					"frequency":       "1m",
					"adjustment":      "none",
					"close":           9.67,
					"schema_version":  "market_bar.v1",
				}},
				"meta": map[string]any{"schema_version": "market_bar.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	cfg.Market.TimeoutSeconds = 1
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/meridian/market/bars?security_id=600000.SH&trade_date=20260612&frequency=1m&adjustment=none&limit=5", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(barsQuery, "security_id=600000.SH") || !strings.Contains(barsQuery, "frequency=1m") {
		t.Fatalf("query not passed through: %s", barsQuery)
	}
	if !strings.Contains(rec.Body.String(), `"schema_version":"market_bar.v1"`) || !strings.Contains(rec.Body.String(), `"close":9.67`) {
		t.Fatalf("response did not preserve meridian bars payload: %s", rec.Body.String())
	}
}

func TestMeridianAdjustFactorsProxy(t *testing.T) {
	var factorQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metadata/adjust-factors":
			factorQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id": "600000.SH",
					"trade_date":  20260612,
					"adj_factor":  1.2345,
				}},
				"meta": map[string]any{"schema_version": "metadata_adjust_factor.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	cfg.Market.TimeoutSeconds = 1
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/meridian/metadata/adjust-factors?security_id=600000.SH&start_date=20260601&end_date=20260612", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(factorQuery, "security_id=600000.SH") || !strings.Contains(factorQuery, "start_date=20260601") {
		t.Fatalf("query not passed through: %s", factorQuery)
	}
	if !strings.Contains(rec.Body.String(), `"schema_version":"metadata_adjust_factor.v1"`) || !strings.Contains(rec.Body.String(), `"adj_factor":1.2345`) {
		t.Fatalf("response did not preserve meridian adjust factor payload: %s", rec.Body.String())
	}
}

func TestMeridianPriceTickMetadataProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metadata/instruments":
			if r.URL.Query().Get("security_ids") != "600000.SH,510300.SH,110075.SH" {
				t.Fatalf("security_ids = %q", r.URL.Query().Get("security_ids"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"security_id": "600000.SH", "instrument_type": "stock", "price_tick": 0.01, "price_decimals": 2},
					{"security_id": "510300.SH", "instrument_type": "etf", "price_tick": 0.001, "price_decimals": 3},
					{"security_id": "110075.SH", "instrument_type": "convertible_bond", "price_tick": 0.001, "price_decimals": 3},
				},
				"meta": map[string]any{"schema_version": "metadata_instrument.v2"},
			})
		case "/v1/metadata/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"status":             "ok",
					"price_tick_quality": map[string]any{"status": "ready", "covered_count": 7187, "missing_count": 0},
				},
				"meta": map[string]any{"schema_version": "metadata_status.v2"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	cfg.Market.TimeoutSeconds = 1
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})

	instrumentsReq := httptest.NewRequest(http.MethodGet, "/v1/meridian/metadata/instruments?security_ids=600000.SH,510300.SH,110075.SH", nil)
	instrumentsRec := httptest.NewRecorder()
	handler.ServeHTTP(instrumentsRec, instrumentsReq)
	if instrumentsRec.Code != http.StatusOK {
		t.Fatalf("instrument status = %d: %s", instrumentsRec.Code, instrumentsRec.Body.String())
	}
	if !strings.Contains(instrumentsRec.Body.String(), `"schema_version":"metadata_instrument.v2"`) || !strings.Contains(instrumentsRec.Body.String(), `"instrument_type":"convertible_bond"`) || !strings.Contains(instrumentsRec.Body.String(), `"price_tick":0.001`) {
		t.Fatalf("instrument response did not preserve v2 contract: %s", instrumentsRec.Body.String())
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/v1/meridian/metadata/status", nil)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("metadata status = %d: %s", statusRec.Code, statusRec.Body.String())
	}
	if !strings.Contains(statusRec.Body.String(), `"schema_version":"metadata_status.v2"`) || !strings.Contains(statusRec.Body.String(), `"status":"ready"`) || !strings.Contains(statusRec.Body.String(), `"missing_count":0`) {
		t.Fatalf("metadata status response did not preserve v2 contract: %s", statusRec.Body.String())
	}
}

func TestPerformanceSeriesQuery(t *testing.T) {
	store := &fakeSettlementStore{
		performanceSeries: []ledger.DailyPerformance{
			{AccountID: "acct-1", TradeDate: "2026-06-12", NetAsset: 1000, PreviousNetAsset: 900, DailyPnL: 100, ReturnRate: 0.1111111111},
			{AccountID: "acct-1", TradeDate: "2026-06-13", NetAsset: 950, PreviousNetAsset: 1000, DailyPnL: -50, ReturnRate: -0.05},
			{AccountID: "acct-1", TradeDate: "2026-06-14", NetAsset: 1100, PreviousNetAsset: 950, DailyPnL: 150, ReturnRate: 0.1578947368},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/series?date_from=20260612&date_to=20260614", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if store.performanceSeriesAccountID != "acct-1" || store.performanceSeriesDateFrom != "2026-06-12" || store.performanceSeriesDateTo != "2026-06-14" {
		t.Fatalf("series query = %q/%q/%q", store.performanceSeriesAccountID, store.performanceSeriesDateFrom, store.performanceSeriesDateTo)
	}
	if !strings.Contains(rec.Body.String(), `"max_drawdown":-0.05`) || !strings.Contains(rec.Body.String(), `"total_return":0.2222222222222222`) {
		t.Fatalf("response missing performance curve summary: %s", rec.Body.String())
	}
}

func TestPerformanceDefaultRangeUsesLatestCanonicalAccountNAV(t *testing.T) {
	jobs := &fakeJobRunStore{runs: []ledger.JobRun{
		{
			JobName: "performance_canonical", TargetTradeDate: "2026-09-23", Status: "failed",
			Report: map[string]any{"canonical_completed": false},
		},
		{
			JobName: "performance_canonical", TargetTradeDate: "2026-09-22", Status: "succeeded",
			Report: map[string]any{"canonical_completed": true, "selected_account_ids": []string{"acct-1"},
				"performance_published_accounts": []string{"acct-1"}},
		},
		{
			JobName: "performance_canonical", TargetTradeDate: "2026-09-21", Status: "succeeded",
			Report: map[string]any{"canonical_completed": true},
		},
	}}
	performance := &fakePerformanceService{navs: []ledger.PerformanceNAV{
		{
			AccountID: "acct-1", TradeDate: "2026-09-21", Status: "provisional", FormulaVersion: "performance_economic_nav.v2.7",
			PnLComponents: map[string]any{"market_valuation": map[string]any{"price_source": "meridian_1d_pre_close_and_close"}},
		},
		{
			AccountID: "acct-1", TradeDate: "2026-09-22", Status: "provisional", FormulaVersion: "performance_economic_nav.v2.7",
			PnLComponents: map[string]any{"market_valuation": map[string]any{"price_source": "meridian_1d_pre_close_and_close"}},
		},
		{
			AccountID: "acct-1", TradeDate: "2026-09-23", Status: "provisional", FormulaVersion: "performance_economic_nav.v2.7",
			PnLComponents: map[string]any{"market_valuation": map[string]any{"price_source": "meridian_level1_pre_close_and_last"}},
			QualityFlags:  []string{"meridian_level1_close_fallback"},
		},
	}}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Jobs:        jobs,
		Performance: performance,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/default-range?reference_date=20260923", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	for _, expected := range []string{
		`"reference_date":"2026-09-23"`,
		`"date_from":"2026-08-22"`,
		`"date_to":"2026-09-22"`,
		`"available":true`,
		`"fallback_applied":true`,
		`"anchor_source":"performance_canonical"`,
	} {
		if !strings.Contains(rec.Body.String(), expected) {
			t.Fatalf("response missing %s: %s", expected, rec.Body.String())
		}
	}
}

func TestCanonicalRunVerifiesOnlyCurrentAccountVersion(t *testing.T) {
	nav := ledger.PerformanceNAV{
		AccountID: "a", TradeDate: "2026-09-22", PerformanceNAVPK: 7, Version: 2,
		IsCurrent: true, FormulaVersion: "v2", Status: "provisional",
	}
	row := map[string]any{
		"account_id": "a", "performance_nav_pk": json.Number("7"), "version": float64(2),
		"publication_status": "published", "canonical_price": true, "formula_version": "v2", "nav_status": nav.Status,
	}
	run := ledger.JobRun{
		JobName: "performance_canonical", TargetTradeDate: nav.TradeDate, Status: "succeeded",
		Report: map[string]any{
			"poll_finished": true, "canonical_completed": false,
			"selected_account_ids": []any{"a", "b"}, "performance_published_accounts": []any{"a", "b"},
			"canonical_verified_accounts": []any{"a"}, "canonical_unverified_accounts": []any{"b"},
			"performance_publications": []any{row},
		},
	}
	if !canonicalRunVerifiedNAV(run, nav) {
		t.Fatal("unrelated blocked account suppressed a verified version")
	}
	for _, mutate := range []func(*ledger.PerformanceNAV){
		func(v *ledger.PerformanceNAV) { v.AccountID = "b" },
		func(v *ledger.PerformanceNAV) { v.PerformanceNAVPK++ },
		func(v *ledger.PerformanceNAV) { v.Version++ },
		func(v *ledger.PerformanceNAV) { v.FormulaVersion = "v3" },
		func(v *ledger.PerformanceNAV) { v.IsCurrent = false },
	} {
		other := nav
		mutate(&other)
		if canonicalRunVerifiedNAV(run, other) {
			t.Fatal("reused another account or version's verification")
		}
	}
	run.Report["performance_publications"] = []any{row, row}
	if canonicalRunVerifiedNAV(run, nav) {
		t.Fatal("ambiguous version receipts")
	}
	run.Report = map[string]any{"canonical_completed": true}
	if canonicalRunVerifiedNAV(run, nav) {
		t.Fatal("legacy day-only completion was treated as account evidence")
	}
}

func TestPreviousCalendarMonthDateClampsMonthEnd(t *testing.T) {
	for input, expected := range map[string]string{
		"2026-09-22": "2026-08-22",
		"2026-03-31": "2026-02-28",
		"2024-03-31": "2024-02-29",
		"2026-01-30": "2025-12-30",
	} {
		actual, err := previousCalendarMonthDate(input)
		if err != nil {
			t.Fatalf("previousCalendarMonthDate(%q): %v", input, err)
		}
		if actual != expected {
			t.Fatalf("previousCalendarMonthDate(%q) = %q, want %q", input, actual, expected)
		}
	}
}

func TestPerformanceSeriesWithoutV2NAVIsDiagnosticOnly(t *testing.T) {
	series := []ledger.DailyPerformance{
		{AccountID: "acct-1", TradeDate: "2026-07-28", NetAsset: 1000, PreviousNetAsset: 100, DailyPnL: 900, ReturnRate: 9},
		{AccountID: "acct-1", TradeDate: "2026-07-29", NetAsset: 500, PreviousNetAsset: 1000, DailyPnL: -500, ReturnRate: -0.5},
	}

	series = overlayPerformanceNAVSeries(series, nil)
	series, summary := buildPerformanceSeries("acct-1", "2026-07-28", "2026-07-29", series)

	if summary.StartNetAsset != 0 || summary.EndNetAsset != 0 || summary.TotalPnL != 0 || summary.TotalReturn != 0 || summary.MaxDrawdown != 0 {
		t.Fatalf("legacy diagnostic summary = %#v, want zero official metrics", summary)
	}
	for _, item := range series {
		if item.FormulaVersion != "legacy_cash_snapshot_diagnostic" || item.PerformanceStatus != "blocked" {
			t.Fatalf("legacy item status = %#v", item)
		}
		if item.NetAsset != 0 || item.DailyPnL != 0 || item.ReturnRate != 0 || item.CumulativeReturn != 0 || item.Drawdown != 0 {
			t.Fatalf("legacy item leaked official metrics = %#v", item)
		}
	}
}

func TestPerformanceSeriesUsesV2DailyReturnChain(t *testing.T) {
	series := []ledger.DailyPerformance{
		{AccountID: "acct-1", TradeDate: "2026-07-28", NetAsset: 1},
		{AccountID: "acct-1", TradeDate: "2026-07-29", NetAsset: 1},
	}
	navs := []ledger.PerformanceNAV{
		{AccountID: "acct-1", TradeDate: "2026-07-28", Status: "provisional", FormulaVersion: "performance_economic_nav.v2", OpenEconomicNAV: 1000, CloseEconomicNAV: 1100, AccountDayPnL: 100, DailyReturn: 0.1},
		{AccountID: "acct-1", TradeDate: "2026-07-29", Status: "provisional", FormulaVersion: "performance_economic_nav.v2", OpenEconomicNAV: 1100, CloseEconomicNAV: 990, AccountDayPnL: -110, DailyReturn: -0.1},
	}

	series = overlayPerformanceNAVSeries(series, navs)
	series, summary := buildPerformanceSeries("acct-1", "2026-07-28", "2026-07-29", series)

	if math.Abs(summary.TotalReturn-(-0.01)) > 0.0000001 || summary.TotalPnL != -10 || summary.StartNetAsset != 1000 || summary.EndNetAsset != 990 {
		t.Fatalf("v2 summary = %#v", summary)
	}
	if math.Abs(summary.MaxDrawdown-(-0.1)) > 0.0000001 || math.Abs(series[1].CumulativeReturn-(-0.01)) > 0.0000001 {
		t.Fatalf("v2 curve = %#v summary=%#v", series, summary)
	}
}

func TestPerformanceSeriesMergesBrokerStatementNAVWithoutAssetSnapshot(t *testing.T) {
	series := []ledger.DailyPerformance{
		{AccountID: "acct-1", TradeDate: "2026-07-22", NetAsset: 1},
	}
	navs := []ledger.PerformanceNAV{
		{
			AccountID: "acct-1", TradeDate: "2025-12-30", Status: "finalized", FormulaVersion: "broker_statement_nav.v1",
			OpenEconomicNAV: 1000, CloseEconomicNAV: 1010, AccountDayPnL: 10, DailyReturn: 0.01,
			PnLComponents: map[string]any{
				"broker_statement":    map[string]any{"cash_total": 110.0, "market_value": 900.0},
				"trading_observation": map[string]any{"fills_count": 2.0, "buy_amount": 500.0, "fee_total": 1.0},
			},
		},
		{AccountID: "acct-1", TradeDate: "2026-07-22", Status: "provisional", FormulaVersion: "performance_economic_nav.v2.7", OpenEconomicNAV: 1010, CloseEconomicNAV: 1111, AccountDayPnL: 101, DailyReturn: 0.1},
	}

	series = mergePerformanceNAVDates(series, navs)
	series = overlayPerformanceNAVSeries(series, navs)
	series, summary := buildPerformanceSeries("acct-1", "2025-12-30", "2026-07-22", series)

	if len(series) != 2 || series[0].TradeDate != "2025-12-30" {
		t.Fatalf("merged series = %#v", series)
	}
	if series[0].PerformanceStatus != "finalized" || series[0].OpenSnapshotSource != "broker_statement" || series[0].CashTotal != 110 || series[0].MarketValue != 900 || series[0].FillsCount != 2 || series[0].FeeTotal != 1 || series[0].NetPnL != 10 || series[0].GrossPnL != 11 {
		t.Fatalf("broker statement row = %#v", series[0])
	}
	if math.Abs(summary.TotalReturn-0.111) > 0.0000001 || summary.StartNetAsset != 1000 || summary.EndNetAsset != 1111 || summary.TotalPnL != 111 {
		t.Fatalf("mixed official summary = %#v", summary)
	}
}

func TestPerformanceSeriesQueryWithBenchmarkBars(t *testing.T) {
	var queries []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/market/bars" {
			http.NotFound(w, r)
			return
		}
		queries = append(queries, r.URL.RawQuery)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"security_id":    r.URL.Query().Get("security_id"),
				"trade_date":     "20260612",
				"frequency":      "1d",
				"adjustment":     "none",
				"close":          100.0,
				"schema_version": "market_bar.v1",
			}, {"security_id": r.URL.Query().Get("security_id"), "trade_date": "20260613", "close": 105.0}},
			"meta": map[string]any{"schema_version": "market_bar.v1"},
		})
	}))
	defer upstream.Close()

	store := &fakeSettlementStore{
		performanceSeries: []ledger.DailyPerformance{
			{AccountID: "acct-1", TradeDate: "2026-06-12", NetAsset: 1000, PreviousNetAsset: 1000, ReturnRate: 0},
			{AccountID: "acct-1", TradeDate: "2026-06-13", NetAsset: 1120, PreviousNetAsset: 1000, ReturnRate: 0.12},
		},
	}
	cfg := config.Default()
	cfg.Market.BaseURL = upstream.URL
	cfg.Market.TimeoutSeconds = 1
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/series?date_from=20260612&date_to=20260613&benchmark_security_id=000300.SH", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if len(queries) != 1 {
		t.Fatalf("meridian bars calls = %d, want 1: %v", len(queries), queries)
	}
	if !strings.Contains(queries[0], "start_date=20260612") || !strings.Contains(queries[0], "end_date=20260613") || !strings.Contains(queries[0], "frequency=1d") {
		t.Fatalf("benchmark query did not use meridian daily range: %s", queries[0])
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"benchmark_security_id":"000300.SH"`) || !strings.Contains(body, `"benchmark_total_return":0.05`) {
		t.Fatalf("response missing benchmark summary: %s", body)
	}
	if !strings.Contains(body, `"benchmark_observation_days":2`) || !strings.Contains(body, `"excess_total_return"`) {
		t.Fatalf("response missing benchmark observation or excess return: %s", body)
	}
}

func TestPerformanceSeriesCSV(t *testing.T) {
	store := &fakeSettlementStore{
		performanceSeries: []ledger.DailyPerformance{
			{AccountID: "acct-1", TradeDate: "2026-06-12", NetAsset: 1000, PreviousNetAsset: 900, DailyPnL: 100, ReturnRate: 0.1111111111, BenchmarkSecurityID: "000300.SH", BenchmarkClose: floatPtr(4777.32)},
		},
	}
	handler := NewWithDependencies(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{
		Settlements: store,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/series.csv?date_from=20260612&date_to=20260612", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "benchmark_security_id,benchmark_close") || !strings.Contains(rec.Body.String(), "acct-1,2026-06-12,1000") {
		t.Fatalf("csv response missing row: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "open_net_asset,overnight_adjustment,asset_change,intraday_pnl,intraday_return") {
		t.Fatalf("csv response missing open-to-close columns: %s", rec.Body.String())
	}
}

func TestPerformanceSettingsEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Performance.FormulaVersion = "performance_economic_nav.test"
	cfg.Performance.SettingsWriteEnabled = true
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{})
	req := httptest.NewRequest(http.MethodGet, "/v1/performance/settings", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if envelope.Data["formula_version"] != "performance_economic_nav.test" || envelope.Data["settings_write_enabled"] != true {
		t.Fatalf("settings = %#v", envelope.Data)
	}
}

func TestPerformanceWriteDisabledRejectsCashLedgerCreate(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/cash-ledger", strings.NewReader(`{"trade_date":"20260723","ledger_type":"deposit","flow_class":"external","amount":100}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
	if perf.createdCash.AccountID != "" {
		t.Fatalf("cash ledger was created: %#v", perf.createdCash)
	}
}

func TestCreateCashLedgerEntryUsesPathAccount(t *testing.T) {
	cfg := config.Default()
	cfg.Performance.SettingsWriteEnabled = true
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	body := `{"account_id":"wrong","trade_date":"20260723","ledger_type":"deposit","flow_class":"external","amount":100}`
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/cash-ledger", strings.NewReader(body))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusCreated, rec.Body.String())
	}
	if perf.createdCash.AccountID != "acct-1" {
		t.Fatalf("created account_id = %q, want acct-1", perf.createdCash.AccountID)
	}
}

func TestReverseRepoPreviewEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		reverseRepo: relayperformance.ReverseRepoResult{AccountID: "acct-1", TradeDate: "2026-07-23", Orders: 1, Principal: 1000},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/reverse-repo?trade_date=20260723", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.reverseRepoAccountID != "acct-1" || perf.reverseRepoTradeDate != "20260723" || perf.reverseRepoPersist {
		t.Fatalf("reverse repo args account=%q date=%q persist=%v", perf.reverseRepoAccountID, perf.reverseRepoTradeDate, perf.reverseRepoPersist)
	}
}

func TestPerformanceContributionsEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		contribution: relayperformance.ContributionResult{
			AccountID: "acct-1",
			TradeDate: "2026-07-24",
			Contributions: []relayperformance.SecurityContribution{{
				SecurityID:   "600000.SH",
				StrategyType: relayperformance.StrategyStockCrossSection,
			}},
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/contributions?trade_date=20260724", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.contributionAccountID != "acct-1" || perf.contributionTradeDate != "2026-07-24" {
		t.Fatalf("contribution args account=%q date=%q", perf.contributionAccountID, perf.contributionTradeDate)
	}
	if !strings.Contains(rec.Body.String(), `"security_id":"600000.SH"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestPerformanceTradeQualityEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		tradeQuality: relayperformance.TradeQualityResult{
			AccountID: "acct-1",
			DateFrom:  "2026-07-22",
			DateTo:    "2026-07-24",
			Summary: relayperformance.TradeQualitySummary{
				Orders:            10,
				OrdersWithFills:   8,
				ExecutedOrderRate: 0.8,
				RejectedOrders:    1,
			},
			Anomalies: []relayperformance.TradeQualityAnomaly{{
				GatewayOrderID: "order-9",
				Flags:          []string{"rejected_order"},
			}},
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/trade-quality?date_from=20260722&date_to=2026-07-24", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.tradeQualityAccountID != "acct-1" || perf.tradeQualityDateFrom != "2026-07-22" || perf.tradeQualityDateTo != "2026-07-24" {
		t.Fatalf("trade quality args account=%q range=%q..%q", perf.tradeQualityAccountID, perf.tradeQualityDateFrom, perf.tradeQualityDateTo)
	}
	if !strings.Contains(rec.Body.String(), `"executed_order_rate":0.8`) || !strings.Contains(rec.Body.String(), `"gateway_order_id":"order-9"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestEconomicNAVPreviewEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		economicNAV: relayperformance.EconomicNAVResult{
			AccountID: "acct-1",
			TradeDate: "2026-07-24",
			NAV:       ledger.PerformanceNAV{AccountID: "acct-1", TradeDate: "2026-07-24", Status: "provisional"},
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/economic-nav/preview?trade_date=20260724", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.economicNAVAccountID != "acct-1" || perf.economicNAVTradeDate != "20260724" || perf.economicNAVOptions.Persist {
		t.Fatalf("economic nav args account=%q date=%q options=%#v", perf.economicNAVAccountID, perf.economicNAVTradeDate, perf.economicNAVOptions)
	}
}

func TestEconomicNAVReconcilePreviewEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		economicNAVReconciliation: relayperformance.EconomicNAVReconcileResult{
			AccountID:         "acct-1",
			TradeDate:         "2026-07-24",
			ObservedTradeDate: "2026-07-27",
			Status:            "auto_completed",
			Reconciliation:    ledger.NAVReconciliation{AccountID: "acct-1", TradeDate: "2026-07-24", Status: "auto_completed"},
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodGet, "/v1/accounts/acct-1/performance/economic-nav/reconcile?trade_date=20260724&observed_trade_date=20260727", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.economicNAVReconcileAccountID != "acct-1" || perf.economicNAVReconcileTradeDate != "20260724" || perf.economicNAVReconcileOptions.Persist || perf.economicNAVReconcileOptions.ObservedTradeDate != "20260727" {
		t.Fatalf("economic nav reconcile args account=%q date=%q options=%#v", perf.economicNAVReconcileAccountID, perf.economicNAVReconcileTradeDate, perf.economicNAVReconcileOptions)
	}
}

func TestEconomicNAVRebuildRequiresWriteEnabled(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/economic-nav/rebuild", strings.NewReader(`{"trade_date":"20260724"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
	if perf.economicNAVAccountID != "" {
		t.Fatalf("economic nav rebuild was called: %q", perf.economicNAVAccountID)
	}
}

func TestEconomicNAVReconcileRebuildRequiresWriteEnabled(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/economic-nav/reconcile", strings.NewReader(`{"trade_date":"20260724","observed_trade_date":"20260727"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
	if perf.economicNAVReconcileAccountID != "" {
		t.Fatalf("economic nav reconcile rebuild was called: %q", perf.economicNAVReconcileAccountID)
	}
}

func TestEconomicNAVRebuildEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Performance.SettingsWriteEnabled = true
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		economicNAV: relayperformance.EconomicNAVResult{
			AccountID: "acct-1",
			TradeDate: "2026-07-24",
			Persisted: true,
			NAV:       ledger.PerformanceNAV{AccountID: "acct-1", TradeDate: "2026-07-24", Status: "finalized"},
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/economic-nav/rebuild", strings.NewReader(`{"trade_date":"20260724","status":"finalized"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.economicNAVAccountID != "acct-1" || perf.economicNAVTradeDate != "20260724" || !perf.economicNAVOptions.Persist || perf.economicNAVOptions.Status != "finalized" {
		t.Fatalf("economic nav args account=%q date=%q options=%#v", perf.economicNAVAccountID, perf.economicNAVTradeDate, perf.economicNAVOptions)
	}
}

func TestEconomicNAVReconcileRebuildEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Performance.SettingsWriteEnabled = true
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		economicNAVReconciliation: relayperformance.EconomicNAVReconcileResult{
			AccountID:         "acct-1",
			TradeDate:         "2026-07-24",
			ObservedTradeDate: "2026-07-27",
			Status:            "review_required",
			Persisted:         true,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/economic-nav/reconcile", strings.NewReader(`{"trade_date":"20260724","observed_trade_date":"20260727"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.economicNAVReconcileAccountID != "acct-1" || perf.economicNAVReconcileTradeDate != "20260724" || !perf.economicNAVReconcileOptions.Persist || perf.economicNAVReconcileOptions.ObservedTradeDate != "20260727" {
		t.Fatalf("economic nav reconcile args account=%q date=%q options=%#v", perf.economicNAVReconcileAccountID, perf.economicNAVReconcileTradeDate, perf.economicNAVReconcileOptions)
	}
}

func TestNAVReconciliationConfirmRequiresWriteEnabled(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/nav-reconciliations/confirm", strings.NewReader(`{"trade_date":"20260724","operator":"tester"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
	if perf.navReviewAccountID != "" {
		t.Fatalf("nav reconciliation review was called: %q", perf.navReviewAccountID)
	}
}

func TestNAVReconciliationConfirmEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Performance.SettingsWriteEnabled = true
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		navReview: relayperformance.NAVReconciliationReviewResult{
			AccountID: "acct-1",
			TradeDate: "2026-07-24",
			Action:    "confirm",
			Status:    "confirmed",
			Persisted: true,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/nav-reconciliations/confirm", strings.NewReader(`{"trade_date":"20260724","operator":"tester","note":"ok","force":true,"reconciliation_id":"nav-recon-1"}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.navReviewAccountID != "acct-1" || perf.navReviewTradeDate != "20260724" || perf.navReviewOptions.Action != "confirm" || perf.navReviewOptions.Operator != "tester" || !perf.navReviewOptions.Force || perf.navReviewOptions.ReconciliationID != "nav-recon-1" {
		t.Fatalf("nav review args account=%q date=%q options=%#v", perf.navReviewAccountID, perf.navReviewTradeDate, perf.navReviewOptions)
	}
}

func TestNAVReconciliationBlockEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Performance.SettingsWriteEnabled = true
	cfg.Accounts = []config.AccountRouteConfig{
		{AccountID: "acct-1", BrokerID: "huaxin", GatewayID: "gw-1", StreamPrefix: "relay:test:v1:huaxin:gw-1", Enabled: true},
	}
	perf := &fakePerformanceService{
		navReview: relayperformance.NAVReconciliationReviewResult{
			AccountID: "acct-1",
			TradeDate: "2026-07-24",
			Action:    "block",
			Status:    "blocked",
			Persisted: true,
		},
	}
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Performance: perf})
	req := httptest.NewRequest(http.MethodPost, "/v1/accounts/acct-1/performance/nav-reconciliations/block?trade_date=20260724&operator=risk", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if perf.navReviewOptions.Action != "block" || perf.navReviewOptions.Operator != "risk" || perf.navReviewTradeDate != "20260724" {
		t.Fatalf("nav review args account=%q date=%q options=%#v", perf.navReviewAccountID, perf.navReviewTradeDate, perf.navReviewOptions)
	}
}

type fakeOrderSubmitter struct {
	req                       trading.SubmitOrderRequest
	requestID                 string
	result                    orderflow.SubmitOrderResult
	err                       error
	batchReq                  trading.BatchSubmitOrderRequest
	batchRequestID            string
	batchResult               orderflow.BatchSubmitOrderResult
	batchErr                  error
	cancelReq                 trading.CancelOrderRequest
	cancelRequestID           string
	cancelResult              orderflow.CancelOrderResult
	cancelErr                 error
	orderQuery                trading.OrderQuery
	listOrdersResult          orderflow.ListOrdersResult
	listOrdersErr             error
	fillQuery                 trading.FillQuery
	listFillsResult           orderflow.ListFillsResult
	listFillsErr              error
	feeQuery                  ledger.OrderFeeRecordQuery
	listFeesResult            orderflow.ListOrderFeesResult
	listFeesErr               error
	assetAccountID            string
	assetResult               orderflow.GetAssetResult
	assetErr                  error
	positionQuery             trading.PositionQuery
	positionsResult           orderflow.ListPositionsResult
	positionsErr              error
	refreshAssetAccountID     string
	refreshAssetRequestID     string
	refreshAssetResult        orderflow.RefreshQueryResult
	refreshAssetErr           error
	refreshPositionsAccountID string
	refreshPositionsRequestID string
	refreshPositionsResult    orderflow.RefreshQueryResult
	refreshPositionsErr       error
	refreshOrdersAccountID    string
	refreshOrdersRequestID    string
	refreshOrdersTradeDate    string
	refreshOrdersResult       orderflow.RefreshQueryResult
	refreshOrdersErr          error
	refreshFillsAccountID     string
	refreshFillsRequestID     string
	refreshFillsTradeDate     string
	refreshFillsResult        orderflow.RefreshQueryResult
	refreshFillsErr           error
	refreshFeesAccountID      string
	refreshFeesRequestID      string
	refreshFeesTradeDate      string
	refreshFeesResult         orderflow.RefreshQueryResult
	refreshFeesErr            error
}

type fakeJobRunStore struct {
	saved       ledger.JobRun
	runs        []ledger.JobRun
	err         error
	latestNames []string
}

type fakeOperationsService struct {
	snapshot     redisstream.RuntimeSnapshot
	snapshotErr  error
	force        bool
	deadLetters  ledger.DeadLetterPage
	query        ledger.DeadLetterQuery
	writeEnabled bool
	review       ledger.DeadLetterReview
	reviews      []ledger.DeadLetterReview
}

type fakeAccountAliasStore struct {
	aliases        map[string]string
	aliasIDs       []string
	savedAccountID string
	savedBrokerID  string
	savedAlias     string
	err            error
}

type fakePerformanceService struct {
	createdRule                   ledger.FeeRule
	rules                         []ledger.FeeRule
	feeRuleQuery                  ledger.FeeRuleQuery
	createdCash                   ledger.CashLedgerEntry
	cashEntries                   []ledger.CashLedgerEntry
	createdBaseline               ledger.NavBaseline
	baselines                     []ledger.NavBaseline
	contribution                  relayperformance.ContributionResult
	contributionAccountID         string
	contributionTradeDate         string
	tradeQuality                  relayperformance.TradeQualityResult
	tradeQualityAccountID         string
	tradeQualityDateFrom          string
	tradeQualityDateTo            string
	reverseRepo                   relayperformance.ReverseRepoResult
	reverseRepoAccountID          string
	reverseRepoTradeDate          string
	reverseRepoPersist            bool
	economicNAV                   relayperformance.EconomicNAVResult
	economicNAVAccountID          string
	economicNAVTradeDate          string
	economicNAVOptions            relayperformance.EconomicNAVOptions
	economicNAVReconciliation     relayperformance.EconomicNAVReconcileResult
	economicNAVReconcileAccountID string
	economicNAVReconcileTradeDate string
	economicNAVReconcileOptions   relayperformance.EconomicNAVReconcileOptions
	navReview                     relayperformance.NAVReconciliationReviewResult
	navReviewAccountID            string
	navReviewTradeDate            string
	navReviewOptions              relayperformance.NAVReconciliationReviewOptions
	accruals                      []ledger.ReverseRepoAccrual
	navs                          []ledger.PerformanceNAV
	reconciliations               []ledger.NAVReconciliation
	inception                     ledger.PerformanceInception
	costLedger                    relayperformance.CostLedgerResult
	costLedgerAccountID           string
	costLedgerTradeDate           string
	costLedgerOptions             relayperformance.CostLedgerOptions
	err                           error
}

func (service *fakePerformanceService) CreateFeeRule(_ context.Context, rule ledger.FeeRule) (ledger.FeeRule, error) {
	if service.err != nil {
		return ledger.FeeRule{}, service.err
	}
	service.createdRule = rule
	return rule, nil
}

func (service *fakePerformanceService) ListFeeRules(_ context.Context, query ledger.FeeRuleQuery) ([]ledger.FeeRule, error) {
	service.feeRuleQuery = query
	if service.err != nil {
		return nil, service.err
	}
	return service.rules, nil
}

func (service *fakePerformanceService) CreateCashLedgerEntry(_ context.Context, entry ledger.CashLedgerEntry) (ledger.CashLedgerEntry, error) {
	if service.err != nil {
		return ledger.CashLedgerEntry{}, service.err
	}
	service.createdCash = entry
	return entry, nil
}

func (service *fakePerformanceService) ListCashLedgerEntries(_ context.Context, _ ledger.CashLedgerQuery) ([]ledger.CashLedgerEntry, error) {
	if service.err != nil {
		return nil, service.err
	}
	return service.cashEntries, nil
}

func (service *fakePerformanceService) ConfirmCashLedgerEntry(_ context.Context, accountID, entryID, operator string) (ledger.CashLedgerEntry, error) {
	if service.err != nil {
		return ledger.CashLedgerEntry{}, service.err
	}
	return ledger.CashLedgerEntry{AccountID: accountID, EntryID: entryID, ConfirmedBy: operator, Status: "confirmed"}, nil
}

func (service *fakePerformanceService) VoidCashLedgerEntry(_ context.Context, accountID, entryID, operator string) (ledger.CashLedgerEntry, error) {
	if service.err != nil {
		return ledger.CashLedgerEntry{}, service.err
	}
	return ledger.CashLedgerEntry{AccountID: accountID, EntryID: entryID, VoidedBy: operator, Status: "voided"}, nil
}

func (service *fakePerformanceService) CreateNavBaseline(_ context.Context, baseline ledger.NavBaseline) (ledger.NavBaseline, error) {
	if service.err != nil {
		return ledger.NavBaseline{}, service.err
	}
	service.createdBaseline = baseline
	return baseline, nil
}

func (service *fakePerformanceService) ListNavBaselines(_ context.Context, _ string) ([]ledger.NavBaseline, error) {
	if service.err != nil {
		return nil, service.err
	}
	return service.baselines, nil
}

func (service *fakePerformanceService) CalculateContributions(_ context.Context, accountID, tradeDate string) (relayperformance.ContributionResult, error) {
	if service.err != nil {
		return relayperformance.ContributionResult{}, service.err
	}
	service.contributionAccountID = accountID
	service.contributionTradeDate = tradeDate
	return service.contribution, nil
}

func (service *fakePerformanceService) CalculateTradeQuality(_ context.Context, accountID, dateFrom, dateTo string) (relayperformance.TradeQualityResult, error) {
	if service.err != nil {
		return relayperformance.TradeQualityResult{}, service.err
	}
	service.tradeQualityAccountID = accountID
	service.tradeQualityDateFrom = dateFrom
	service.tradeQualityDateTo = dateTo
	return service.tradeQuality, nil
}

func (service *fakePerformanceService) CalculateReverseRepo(_ context.Context, accountID, tradeDate string, persist bool) (relayperformance.ReverseRepoResult, error) {
	if service.err != nil {
		return relayperformance.ReverseRepoResult{}, service.err
	}
	service.reverseRepoAccountID = accountID
	service.reverseRepoTradeDate = tradeDate
	service.reverseRepoPersist = persist
	return service.reverseRepo, nil
}

func (service *fakePerformanceService) ListReverseRepoAccruals(_ context.Context, _, _ string) ([]ledger.ReverseRepoAccrual, error) {
	if service.err != nil {
		return nil, service.err
	}
	return service.accruals, nil
}

func (service *fakePerformanceService) CalculateEconomicNAV(_ context.Context, accountID, tradeDate string, options relayperformance.EconomicNAVOptions) (relayperformance.EconomicNAVResult, error) {
	if service.err != nil {
		return relayperformance.EconomicNAVResult{}, service.err
	}
	service.economicNAVAccountID = accountID
	service.economicNAVTradeDate = tradeDate
	service.economicNAVOptions = options
	return service.economicNAV, nil
}

func (service *fakePerformanceService) ReconcileEconomicNAV(_ context.Context, accountID, tradeDate string, options relayperformance.EconomicNAVReconcileOptions) (relayperformance.EconomicNAVReconcileResult, error) {
	if service.err != nil {
		return relayperformance.EconomicNAVReconcileResult{}, service.err
	}
	service.economicNAVReconcileAccountID = accountID
	service.economicNAVReconcileTradeDate = tradeDate
	service.economicNAVReconcileOptions = options
	return service.economicNAVReconciliation, nil
}

func (service *fakePerformanceService) ReviewNAVReconciliation(_ context.Context, accountID, tradeDate string, options relayperformance.NAVReconciliationReviewOptions) (relayperformance.NAVReconciliationReviewResult, error) {
	if service.err != nil {
		return relayperformance.NAVReconciliationReviewResult{}, service.err
	}
	service.navReviewAccountID = accountID
	service.navReviewTradeDate = tradeDate
	service.navReviewOptions = options
	return service.navReview, nil
}

func (service *fakePerformanceService) ListPerformanceNAVs(_ context.Context, _, _, _ string) ([]ledger.PerformanceNAV, error) {
	if service.err != nil {
		return nil, service.err
	}
	return service.navs, nil
}

func (service *fakePerformanceService) ListNAVReconciliations(_ context.Context, _, _, _ string) ([]ledger.NAVReconciliation, error) {
	if service.err != nil {
		return nil, service.err
	}
	return service.reconciliations, nil
}

func (service *fakePerformanceService) GetPerformanceInception(_ context.Context, _ string) (ledger.PerformanceInception, error) {
	if service.err != nil {
		return ledger.PerformanceInception{}, service.err
	}
	return service.inception, nil
}

func (service *fakePerformanceService) UpsertPerformanceInception(_ context.Context, item ledger.PerformanceInception) (ledger.PerformanceInception, error) {
	if service.err != nil {
		return ledger.PerformanceInception{}, service.err
	}
	service.inception = item
	return item, nil
}

func (service *fakePerformanceService) CalculateCostLedger(_ context.Context, accountID, tradeDate string, options relayperformance.CostLedgerOptions) (relayperformance.CostLedgerResult, error) {
	if service.err != nil {
		return relayperformance.CostLedgerResult{}, service.err
	}
	service.costLedgerAccountID = accountID
	service.costLedgerTradeDate = tradeDate
	service.costLedgerOptions = options
	return service.costLedger, nil
}

type fakeSettlementStore struct {
	assetSnapshots []struct {
		asset        trading.Asset
		tradeDate    string
		snapshotType string
		source       string
		capturedAt   time.Time
	}
	positionSnapshots []struct {
		position     trading.Position
		snapshotType string
		source       string
		capturedAt   time.Time
	}
	reconciliation             ledger.ReconciliationRun
	inputs                     []ledger.ReconciliationInput
	breaks                     []ledger.ReconciliationBreak
	breakQuery                 ledger.ReconciliationBreakQuery
	performance                ledger.DailyPerformance
	performanceAccountID       string
	performanceTradeDate       string
	performanceSeries          []ledger.DailyPerformance
	performanceSeriesAccountID string
	performanceSeriesDateFrom  string
	performanceSeriesDateTo    string
	commandStatus              ledger.CommandStatus
	commandStatusMessageID     string
	cancelAttempts             []ledger.OrderCancelAttempt
	cancelAttemptQuery         ledger.OrderCancelAttemptQuery
	assetSnapshotResult        trading.Asset
	assetSnapshotAccountID     string
	assetSnapshotTradeDate     string
	assetSnapshotQueryType     string
	positionSnapshotResults    []trading.Position
	positionSnapshotQuery      trading.PositionQuery
	prunedSnapshotType         string
	prunedPositions            []trading.Position
	err                        error
}

func (store *fakeSettlementStore) ListOrderCancelAttempts(_ context.Context, query ledger.OrderCancelAttemptQuery) ([]ledger.OrderCancelAttempt, error) {
	store.cancelAttemptQuery = query
	if store.err != nil {
		return nil, store.err
	}
	return append([]ledger.OrderCancelAttempt(nil), store.cancelAttempts...), nil
}

func (store *fakeSettlementStore) GetAssetSnapshot(_ context.Context, accountID string, tradeDate string, snapshotType string) (trading.Asset, error) {
	store.assetSnapshotAccountID = accountID
	store.assetSnapshotTradeDate = tradeDate
	store.assetSnapshotQueryType = snapshotType
	if store.err != nil {
		return trading.Asset{}, store.err
	}
	return store.assetSnapshotResult, nil
}

func (store *fakeSettlementStore) ListPositionSnapshots(_ context.Context, query trading.PositionQuery) ([]trading.Position, error) {
	store.positionSnapshotQuery = query
	if store.err != nil {
		return nil, store.err
	}
	return append([]trading.Position(nil), store.positionSnapshotResults...), nil
}

func (store *fakeSettlementStore) PrunePositionSnapshots(_ context.Context, _ string, _ string, snapshotType string, keep []trading.Position) (int64, error) {
	store.prunedSnapshotType = snapshotType
	store.prunedPositions = append([]trading.Position(nil), keep...)
	if store.err != nil {
		return 0, store.err
	}
	return 0, nil
}

func (store *fakeAccountAliasStore) AccountAliases(_ context.Context, accountIDs []string) (map[string]string, error) {
	if store.err != nil {
		return nil, store.err
	}
	store.aliasIDs = append([]string(nil), accountIDs...)
	aliases := make(map[string]string, len(store.aliases))
	for accountID, alias := range store.aliases {
		aliases[accountID] = alias
	}
	return aliases, nil
}

func (store *fakeAccountAliasStore) UpsertAccountAlias(_ context.Context, accountID string, brokerID string, alias string) error {
	if store.err != nil {
		return store.err
	}
	store.savedAccountID = accountID
	store.savedBrokerID = brokerID
	store.savedAlias = alias
	if store.aliases == nil {
		store.aliases = map[string]string{}
	}
	store.aliases[accountID] = alias
	return nil
}

func (store *fakeSettlementStore) UpsertAssetSnapshotForDate(_ context.Context, asset trading.Asset, tradeDate string, snapshotType string, source string, _ any, capturedAt time.Time) error {
	if store.err != nil {
		return store.err
	}
	store.assetSnapshots = append(store.assetSnapshots, struct {
		asset        trading.Asset
		tradeDate    string
		snapshotType string
		source       string
		capturedAt   time.Time
	}{asset: asset, tradeDate: tradeDate, snapshotType: snapshotType, source: source, capturedAt: capturedAt})
	return nil
}

func (store *fakeSettlementStore) UpsertPositionSnapshotWithType(_ context.Context, position trading.Position, snapshotType string, source string, _ any, capturedAt time.Time) error {
	if store.err != nil {
		return store.err
	}
	store.positionSnapshots = append(store.positionSnapshots, struct {
		position     trading.Position
		snapshotType string
		source       string
		capturedAt   time.Time
	}{position: position, snapshotType: snapshotType, source: source, capturedAt: capturedAt})
	return nil
}

func (store *fakeSettlementStore) UpsertReconciliationRun(_ context.Context, run ledger.ReconciliationRun) (ledger.ReconciliationRun, error) {
	if store.err != nil {
		return ledger.ReconciliationRun{}, store.err
	}
	store.reconciliation = run
	return run, nil
}

func (store *fakeSettlementStore) UpsertReconciliationInput(_ context.Context, input ledger.ReconciliationInput) error {
	if store.err != nil {
		return store.err
	}
	store.inputs = append(store.inputs, input)
	return nil
}

func (store *fakeSettlementStore) UpsertReconciliationBreak(_ context.Context, item ledger.ReconciliationBreak) error {
	if store.err != nil {
		return store.err
	}
	store.breaks = append(store.breaks, item)
	return nil
}

func (store *fakeSettlementStore) ListReconciliationBreaks(_ context.Context, query ledger.ReconciliationBreakQuery) ([]ledger.ReconciliationBreak, error) {
	if store.err != nil {
		return nil, store.err
	}
	store.breakQuery = query
	return store.breaks, nil
}

func (store *fakeSettlementStore) GetDailyPerformance(_ context.Context, accountID string, tradeDate string) (ledger.DailyPerformance, error) {
	if store.err != nil {
		return ledger.DailyPerformance{}, store.err
	}
	store.performanceAccountID = accountID
	store.performanceTradeDate = tradeDate
	return store.performance, nil
}

func (store *fakeSettlementStore) ListDailyPerformance(_ context.Context, accountID string, dateFrom string, dateTo string) ([]ledger.DailyPerformance, error) {
	if store.err != nil {
		return nil, store.err
	}
	store.performanceSeriesAccountID = accountID
	store.performanceSeriesDateFrom = dateFrom
	store.performanceSeriesDateTo = dateTo
	return store.performanceSeries, nil
}

func (store *fakeSettlementStore) RawStreamSummary(_ context.Context, _ string, _ time.Time, _ time.Time) ([]ledger.RawStreamSummaryBucket, error) {
	if store.err != nil {
		return nil, store.err
	}
	return []ledger.RawStreamSummaryBucket{{Role: "event", MessageType: "event", EventType: "order.event", Count: 1}}, nil
}

func (store *fakeSettlementStore) GetCommandStatus(_ context.Context, originMessageID string) (ledger.CommandStatus, error) {
	store.commandStatusMessageID = originMessageID
	if store.err != nil {
		return ledger.CommandStatus{}, store.err
	}
	return store.commandStatus, nil
}

func (store *fakeJobRunStore) UpsertJobRun(_ context.Context, run ledger.JobRun) (ledger.JobRun, error) {
	store.saved = run
	if store.err != nil {
		return ledger.JobRun{}, store.err
	}
	if run.RunID == "" {
		run.RunID = "run-1"
	}
	store.runs = append(store.runs, run)
	return run, nil
}

func (store *fakeJobRunStore) LatestJobRuns(_ context.Context, names []string) ([]ledger.JobRun, error) {
	store.latestNames = append([]string(nil), names...)
	if store.err != nil {
		return nil, store.err
	}
	if len(store.runs) == 0 {
		return nil, ledger.ErrJobRunNotFound
	}
	return store.runs, nil
}

func (store *fakeJobRunStore) ListJobRuns(_ context.Context, query ledger.JobRunQuery) ([]ledger.JobRun, error) {
	if store.err != nil {
		return nil, store.err
	}
	filtered := make([]ledger.JobRun, 0, len(store.runs))
	for _, run := range store.runs {
		if query.TradeDate != "" {
			date, err := normalizeAPIDate(query.TradeDate)
			if err != nil || run.TargetTradeDate != date {
				continue
			}
		}
		filtered = append(filtered, run)
	}
	return filtered, nil
}

func (service *fakeOperationsService) Snapshot(_ context.Context, force bool) (redisstream.RuntimeSnapshot, error) {
	service.force = force
	return service.snapshot, service.snapshotErr
}

func (service *fakeOperationsService) ListDeadLetters(_ context.Context, query ledger.DeadLetterQuery) (ledger.DeadLetterPage, error) {
	service.query = query
	return service.deadLetters, nil
}

func (service *fakeOperationsService) AddDeadLetterReview(_ context.Context, review ledger.DeadLetterReview) (ledger.DeadLetterReview, error) {
	service.review = review
	review.ReviewID = 1
	review.CreatedAt = timeutil.Now()
	return review, nil
}

func (service *fakeOperationsService) ListDeadLetterReviews(_ context.Context, _, _ string) ([]ledger.DeadLetterReview, error) {
	return service.reviews, nil
}

func (service *fakeOperationsService) ActionsWriteEnabled() bool {
	return service.writeEnabled
}

func (submitter *fakeOrderSubmitter) SubmitOrder(_ context.Context, req trading.SubmitOrderRequest, opts orderflow.SubmitOptions) (orderflow.SubmitOrderResult, error) {
	submitter.req = req
	submitter.requestID = opts.RequestID
	if submitter.err != nil {
		return orderflow.SubmitOrderResult{}, submitter.err
	}
	if submitter.result.MessageID == "" && !submitter.result.Replayed {
		return orderflow.SubmitOrderResult{}, errors.New("missing fake result")
	}
	return submitter.result, nil
}

func (submitter *fakeOrderSubmitter) BatchSubmitOrders(_ context.Context, req trading.BatchSubmitOrderRequest, opts orderflow.BatchSubmitOptions) (orderflow.BatchSubmitOrderResult, error) {
	submitter.batchReq = req
	submitter.batchRequestID = opts.RequestID
	if submitter.batchErr != nil {
		return orderflow.BatchSubmitOrderResult{}, submitter.batchErr
	}
	if submitter.batchResult.MessageID == "" && !submitter.batchResult.Replayed {
		return orderflow.BatchSubmitOrderResult{}, errors.New("missing fake batch result")
	}
	return submitter.batchResult, nil
}

func (submitter *fakeOrderSubmitter) CancelOrder(_ context.Context, req trading.CancelOrderRequest, opts orderflow.CancelOptions) (orderflow.CancelOrderResult, error) {
	submitter.cancelReq = req
	submitter.cancelRequestID = opts.RequestID
	if submitter.cancelErr != nil {
		return orderflow.CancelOrderResult{}, submitter.cancelErr
	}
	if submitter.cancelResult.MessageID == "" && !submitter.cancelResult.Replayed {
		return orderflow.CancelOrderResult{}, errors.New("missing fake cancel result")
	}
	return submitter.cancelResult, nil
}

func (submitter *fakeOrderSubmitter) ListOrders(_ context.Context, query trading.OrderQuery) (orderflow.ListOrdersResult, error) {
	submitter.orderQuery = query
	if submitter.listOrdersErr != nil {
		return orderflow.ListOrdersResult{}, submitter.listOrdersErr
	}
	return submitter.listOrdersResult, nil
}

func (submitter *fakeOrderSubmitter) ListFills(_ context.Context, query trading.FillQuery) (orderflow.ListFillsResult, error) {
	submitter.fillQuery = query
	if submitter.listFillsErr != nil {
		return orderflow.ListFillsResult{}, submitter.listFillsErr
	}
	return submitter.listFillsResult, nil
}

func (submitter *fakeOrderSubmitter) ListOrderFees(_ context.Context, query ledger.OrderFeeRecordQuery) (orderflow.ListOrderFeesResult, error) {
	submitter.feeQuery = query
	if submitter.listFeesErr != nil {
		return orderflow.ListOrderFeesResult{}, submitter.listFeesErr
	}
	return submitter.listFeesResult, nil
}

func (submitter *fakeOrderSubmitter) GetAsset(_ context.Context, accountID string) (orderflow.GetAssetResult, error) {
	submitter.assetAccountID = accountID
	if submitter.assetErr != nil {
		return orderflow.GetAssetResult{}, submitter.assetErr
	}
	return submitter.assetResult, nil
}

func (submitter *fakeOrderSubmitter) ListPositions(_ context.Context, query trading.PositionQuery) (orderflow.ListPositionsResult, error) {
	submitter.positionQuery = query
	if submitter.positionsErr != nil {
		return orderflow.ListPositionsResult{}, submitter.positionsErr
	}
	return submitter.positionsResult, nil
}

func (submitter *fakeOrderSubmitter) RefreshAsset(_ context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error) {
	submitter.refreshAssetAccountID = accountID
	submitter.refreshAssetRequestID = opts.RequestID
	if submitter.refreshAssetErr != nil {
		return orderflow.RefreshQueryResult{}, submitter.refreshAssetErr
	}
	return submitter.refreshAssetResult, nil
}

func (submitter *fakeOrderSubmitter) RefreshPositions(_ context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error) {
	submitter.refreshPositionsAccountID = accountID
	submitter.refreshPositionsRequestID = opts.RequestID
	if submitter.refreshPositionsErr != nil {
		return orderflow.RefreshQueryResult{}, submitter.refreshPositionsErr
	}
	return submitter.refreshPositionsResult, nil
}

func (submitter *fakeOrderSubmitter) RefreshOrders(_ context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error) {
	submitter.refreshOrdersAccountID = accountID
	submitter.refreshOrdersRequestID = opts.RequestID
	submitter.refreshOrdersTradeDate = opts.TradeDate
	if submitter.refreshOrdersErr != nil {
		return orderflow.RefreshQueryResult{}, submitter.refreshOrdersErr
	}
	return submitter.refreshOrdersResult, nil
}

func (submitter *fakeOrderSubmitter) RefreshFills(_ context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error) {
	submitter.refreshFillsAccountID = accountID
	submitter.refreshFillsRequestID = opts.RequestID
	submitter.refreshFillsTradeDate = opts.TradeDate
	if submitter.refreshFillsErr != nil {
		return orderflow.RefreshQueryResult{}, submitter.refreshFillsErr
	}
	return submitter.refreshFillsResult, nil
}

func (submitter *fakeOrderSubmitter) RefreshFees(_ context.Context, accountID string, opts orderflow.RefreshOptions) (orderflow.RefreshQueryResult, error) {
	submitter.refreshFeesAccountID = accountID
	submitter.refreshFeesRequestID = opts.RequestID
	submitter.refreshFeesTradeDate = opts.TradeDate
	if submitter.refreshFeesErr != nil {
		return orderflow.RefreshQueryResult{}, submitter.refreshFeesErr
	}
	return submitter.refreshFeesResult, nil
}
