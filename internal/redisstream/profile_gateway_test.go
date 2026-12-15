package redisstream

import (
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func TestProfileHeartbeatRequiresOwnCurrentEvidence(t *testing.T) {
	cfg := config.Default()
	cfg.Redis.Env = "test"
	a := config.AccountRouteConfig{AccountID: "a", BrokerID: "huaxin", GatewayID: "shared", StreamPrefix: "relay:test:v1:huaxin:shared", Enabled: true, TradingEnabled: true}
	b := a
	b.AccountID = "b"
	cfg.Accounts = []config.AccountRouteConfig{a, b}
	cfg.Operations.HeartbeatStaleSeconds = 30
	now := time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	const body = `{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"hb-1","produced_at":"2026-12-15T02:00:00Z","routing":{"env":"test","broker_id":"huaxin","gateway_id":"shared","account_id":"a"},"payload":{"state":"UP","counter_session_id":"own","redis_ready":true,"broker_ready":true,"order_snapshot_ready":true,"accepting_trade_commands":true,"managed_account_id":"a"}}`
	check := func(at time.Time, entries ...string) (GatewayRuntimeStatus, error) {
		var rows []redis.XMessage
		for _, entry := range entries {
			rows = append(rows, redis.XMessage{ID: "1-0", Values: map[string]any{"body": entry}})
		}
		payload, produced, err := profileHeartbeat(cfg, a, rows, at)
		s := RuntimeObservability{cfg: cfg}
		return s.evaluateGateway(at, true, heartbeatProbeCommand{account: a}, ledger.GatewayIssue{}, payload, produced), err
	}
	other := strings.ReplaceAll(strings.Replace(body, "own", "sibling", 1), `"a"`, `"b"`)
	if g, err := check(now, other, body); err != nil || !g.OrderEntryReady || g.CounterSessionID != "own" {
		t.Fatal(g, err)
	}
	if g, err := check(now, other); err != nil || g.OrderEntryReady || g.OrderEntryBlockReason != "HEARTBEAT_MISSING" {
		t.Fatal(g, err)
	}
	if g, err := check(now.Add(time.Minute), other, body); err != nil || g.OrderEntryReady || g.OrderEntryBlockReason != "HEARTBEAT_STALE" {
		t.Fatal(g, err)
	}
	for _, bad := range []string{
		strings.Replace(body, "02:00:00", "02:10:00", 1),
		strings.Replace(body, "produced_at", "other", 1),
		strings.Replace(body, `"managed_account_id":"a"`, `"managed_account_id":"b"`, 1),
		strings.Replace(body, `"broker_ready":true`, `"broker_ready":"true"`, 1),
		strings.Replace(body, `"env":"test"`, `"env":"prod"`, 1),
	} {
		if g, err := check(now, bad, body); err == nil || g.OrderEntryReady {
			t.Fatal("invalid heartbeat fell back to previous ready", g, err)
		}
	}
}
