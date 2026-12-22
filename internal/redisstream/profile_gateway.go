package redisstream

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// ProfileGateway is a read-only account probe. A group snapshot may contain
// another account's errors, checkpoint metadata and shared gateway heartbeat.
func (s *RuntimeObservability) ProfileGateway(ctx context.Context, id string, guard ConnectionGuard) (GatewayRuntimeStatus, error) {
	a, ok := s.cfg.AccountRoute(id)
	if !ok || a.AccountID != id || s.cfg.AccountProfile() == "" || guard == nil {
		return GatewayRuntimeStatus{}, ledger.ErrLedgerCaptureBinding
	}
	now := s.now()
	probe := heartbeatProbeCommand{account: a, stream: NewStreams(a.StreamPrefix).HB}
	if !a.Enabled {
		return GatewayRuntimeStatus{
			AccountID: id, BrokerID: a.BrokerID, GatewayID: a.GatewayID, Alias: a.Alias,
			Status: "disabled", BrokerSessionState: "blocked", OrderEntryBlockReason: "ACCOUNT_DISABLED",
			OrderEntryObservedAt: now, OrderEntrySource: "relay_account_config",
		}, nil
	}
	paused, err := s.loginCheckPaused(ctx, a, now)
	if err != nil {
		return GatewayRuntimeStatus{}, err
	}
	if paused {
		probe.tradingPaused = true
		return s.gatewayStatus(now, true, probe, ledger.GatewayIssue{}), nil
	}
	issues, err := s.store.LatestBrokerNotReady(ctx, now.Add(-24*time.Hour), []string{id})
	if err != nil {
		return GatewayRuntimeStatus{}, err
	}
	conn := s.client.Conn()
	defer conn.Close()
	if err := guard(ctx, conn); err != nil {
		return GatewayRuntimeStatus{}, err
	}
	// Bound the work on a busy shared stream. No matching observation in
	// this window means no readiness evidence, never reuse a sibling's row.
	rows, err := conn.XRevRangeN(ctx, probe.stream, "+", "-", 128).Result()
	if err != nil {
		return GatewayRuntimeStatus{}, err
	}
	now = s.now()
	payload, at, err := profileHeartbeat(s.cfg, a, rows, now)
	if err != nil {
		return GatewayRuntimeStatus{}, err
	}
	return s.evaluateGateway(now, true, probe, issues[id], payload, at), nil
}

func profileHeartbeat(cfg config.Config, account config.AccountRouteConfig, rows []redis.XMessage, now time.Time) (heartbeatPayload, time.Time, error) {
	cursor := ledgerStreamCursor{name: NewStreams(account.StreamPrefix).HB, role: SuffixHB}
	for _, row := range rows {
		owner, err := validateProfileMessage(cfg, cursor, row)
		if err != nil {
			return heartbeatPayload{}, time.Time{}, err
		}
		if owner.AccountID != account.AccountID {
			continue
		}
		// Unlike legacy replay, a fresh stream ID cannot substitute for the
		// actual production time of a delayed or re-published heartbeat.
		body, _ := bodyString(row.Values["body"])
		var msg genericMessage
		var payload heartbeatPayload
		if json.Unmarshal([]byte(body), &msg) != nil || json.Unmarshal(msg.Payload, &payload) != nil {
			return heartbeatPayload{}, time.Time{}, ledger.ErrLedgerCaptureBinding
		}
		at := parseTime(msg.ProducedAt)
		managed := strings.TrimSpace(payload.ManagedAccountID)
		if at.IsZero() || at.After(now.Add(time.Second)) || (managed != "" && managed != account.AccountID) {
			return heartbeatPayload{}, time.Time{}, ledger.ErrLedgerCaptureBinding
		}
		if account.BrokerID == "huaxin" {
			payload.tradeDate = huaxinCounterDate(body)
			if cfg.Redis.Env == "test" {
				generation, ok := huaxinHeartbeatGeneration([]byte(body), payload)
				if !ok {
					return heartbeatPayload{}, time.Time{}, ledger.ErrLedgerCaptureBinding
				}
				payload.loginGeneration = generation
			}
		}
		return payload, at, nil
	}
	return heartbeatPayload{}, time.Time{}, nil
}

// R3 has no generation. An upgraded OC mirrors the login generation and
// clears it on disconnect, even if native FrontID/SessionID remain present.
func huaxinHeartbeatGeneration(body []byte, hb heartbeatPayload) (int64, bool) {
	var wire struct {
		Session    string          `json:"counter_session_id"`
		Generation json.RawMessage `json:"connection_generation"`
		Day        json.RawMessage `json:"trade_date"`
		Payload    struct {
			Generation json.RawMessage `json:"connection_generation"`
			Day        json.RawMessage `json:"trade_date"`
		} `json:"payload"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return 0, false
	}
	if wire.Generation == nil && wire.Payload.Generation == nil {
		return 0, true
	}
	if len(wire.Generation) == 0 || string(wire.Generation) != string(wire.Payload.Generation) ||
		wire.Session != hb.CounterSessionID || string(wire.Day) != string(wire.Payload.Day) {
		return 0, false
	}
	if string(wire.Generation) == "null" {
		return 0, hb.BrokerReady != nil && !*hb.BrokerReady && string(wire.Day) == "null"
	}
	var gen int64
	if json.Unmarshal(wire.Generation, &gen) != nil || gen <= 0 || wire.Session == "" {
		return 0, false
	}
	return gen, true
}
