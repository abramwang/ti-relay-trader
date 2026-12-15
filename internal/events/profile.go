package events

import (
	"context"
	"encoding/json"
	"log/slog"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// Each account owns its replay window and cursor epoch, even when its
// notifications arrive through the same LISTEN connection and OC gateway.
type profileEvents struct {
	database string
	accounts map[string]accountFeed
}

type accountFeed struct {
	prefix string
	hub    *Hub
}

func StartProfilePostgresListener(parent context.Context, cfg config.Config, logger *slog.Logger) *PostgresListener {
	p := &profileEvents{database: cfg.Database.ExpectedName, accounts: make(map[string]accountFeed)}
	for _, a := range cfg.Accounts {
		p.accounts[a.AccountID] = accountFeed{prefix: a.StreamPrefix, hub: NewHub()}
	}
	return startListener(parent, cfg.Database.DSN, nil, p, logger)
}

func (l *PostgresListener) AccountHub(id string) *Hub {
	if l == nil || l.profile == nil {
		return nil
	}
	return l.profile.accounts[id].hub
}

func (p *profileEvents) gap(reason string) {
	for id, feed := range p.accounts {
		feed.hub.Publish(Event{
			Type: TypeGap, Source: "postgres-event-listener", AccountIDs: []string{id},
			Data: map[string]any{"reason": reason, "reconciliation_required": true},
		})
	}
}

// The grouped worker emits only scoped, post-commit ledger notifications.
// Never fan out unscoped, legacy, aggregate or client-supplied control events.
func (p *profileEvents) receive(payload string) bool {
	raw := []byte(payload)
	var envelope postgresEventEnvelope
	if ledger.ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &envelope) != nil || envelope.Schema != PostgresEventSchema {
		return false
	}
	e := envelope.Event
	if e.Source != "redis-ledger-sync" || len(e.AccountIDs) != 1 || e.LastStreamID == "" {
		return false
	}
	id := e.AccountIDs[0]
	feed, ok := p.accounts[id]
	data, valid := e.Data.(map[string]any)
	if !ok || !valid || data["last_stream_id"] != e.LastStreamID {
		return false
	}
	role, _ := data["role"].(string)
	if (role != redisstream.SuffixReply && role != redisstream.SuffixEvent) || e.Stream != feed.prefix+":"+role {
		return false
	}
	switch e.Type {
	case TypeOrderChanged, TypeFillChanged, TypeAssetChanged, TypePositionsChanged:
	case TypeOrderCancelRejected:
		attempt, ok := data["cancel_attempt"].(map[string]any)
		if !ok || attempt["account_id"] != id || attempt["stream_key"] != e.Stream {
			return false
		}
	default:
		return false
	}
	for key, value := range data {
		switch key {
		case "role", "last_stream_id":
		case "orders", "order_events", "cancel_attempts", "cancel_failures", "fills", "transfers", "assets", "positions":
			if _, ok := value.(float64); !ok {
				return false
			}
		case "cancel_attempt":
			if e.Type != TypeOrderCancelRejected {
				return false
			}
		default:
			return false
		}
	}
	feed.hub.Publish(e)
	return true
}
