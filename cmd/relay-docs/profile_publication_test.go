package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

// The loopback server receives XADD, but the order service sees no response.
type faultPublication struct {
	*redisstream.RedisCommandPublisher
	store *ledger.SecuritiesCommandStore
	drop  bool
}

func (p *faultPublication) PublishCommandBodyOnce(ctx context.Context, key string, body []byte) (redisstream.CommandPublishResult, error) {
	var cmd redisstream.CommandEnvelope
	if err := json.Unmarshal(body, &cmd); err != nil {
		return redisstream.CommandPublishResult{}, err
	}
	r, err := p.store.GetByMessage(ctx, "fixture-live", cmd.MessageID)
	if err != nil || r.State != "dispatch_unknown" || r.Body != string(body) || r.Environment != "production" {
		return redisstream.CommandPublishResult{}, errors.New("missing durable production claim")
	}
	result, err := p.RedisCommandPublisher.PublishCommandBodyOnce(ctx, key, body)
	if p.drop && err == nil {
		return redisstream.CommandPublishResult{}, errors.New("synthetic lost response")
	}
	return result, err
}

func TestProfileWorkerIsolatedPublication(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	url, client, _, _ := profileRedis(t, binary)
	dsn, db := profilePG(t, pg, "publication_fixture")
	repo := ledger.NewRepository(db)
	plan := fmt.Sprintf(`redis_profiles:
  live: {source_id: fixture-live, environment: production, asset_class: securities, url: %q, database: {dsn: %q, expected_name: publication_fixture}, worker_health_addr: "127.0.0.1:19235"}
accounts:
  - {account_id: fixture-live, environment: production, asset_class: securities, broker_id: huaxin, gateway_id: gw, redis_profile: live, enabled: true, trading_enabled: true}
`, url, dsn)
	catalog, err := config.DecodeAccountRoutes(strings.NewReader(plan))
	if err != nil {
		t.Fatal(err)
	}
	cfgs, err := catalog.SecuritiesAPIConfigs()
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgs[0]
	if cfg.Service.SecuritiesCommandRegistration || cfg.Accounts[0].TradingEnabled {
		t.Fatal("normal production catalog must not grant publication")
	}
	// Only this synthetic Go fixture arms the profile; no CLI/config opt-in.
	cfg.Service.SecuritiesCommandRegistration = true
	cfg.Accounts[0].TradingEnabled = true
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	const account = "fixture-live"
	const stream = "relay:prod:v1:huaxin:gw:cmd.trade"
	if err := client.Set(ctx, redisstream.ProfileSourceKey, "prod:fixture-live", 0).Err(); err != nil {
		t.Fatal(err)
	}
	guard, err := redisstream.ProfileGuard(cfg, func(_ context.Context, proof string) error {
		if len(proof) != 64 {
			return errors.New("no source proof")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := redisstream.OpenProfileCommandPublisher(cfg.Redis, guard)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	routes, err := p.ProductionPublicationRoutes(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store, err := repo.ProductionSecuritiesCommandStore(cfg.Database.ExpectedName, routes)
	if err != nil {
		t.Fatal(err)
	}
	pub := &faultPublication{RedisCommandPublisher: p, store: store}
	service := func(c config.Config) *orderflow.Service {
		t.Helper()
		s, e := orderflow.New(orderflow.Options{Config: c, Ledger: repo, Publisher: pub})
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	legacy := config.Config{Service: config.ServiceConfig{Environment: config.EnvironmentProduction}, Redis: cfg.Redis, Database: cfg.Database, Accounts: cfg.Accounts}
	review := func(want string) {
		t.Helper()
		r := redisstream.ReviewProfileHandoff(ctx, legacy, cfg)
		if len(r.Accounts) != 1 || !slices.Contains(r.Accounts[0].Problems, want) || r.CutoverAuthorized {
			t.Fatalf("expected %s: %+v", want, r)
		}
	}
	nonProfile := legacy
	nonProfile.Service.SecuritiesCommandRegistration = true
	if _, err := orderflow.New(orderflow.Options{Config: nonProfile, Ledger: repo, Publisher: pub}); err == nil {
		t.Fatal("legacy config enabled production registration")
	}
	if _, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: repo, Publisher: pub, CommandJournal: store}); err == nil {
		t.Fatal("accepted a substituted production journal")
	}
	order := func(id string) trading.SubmitOrderRequest {
		return trading.SubmitOrderRequest{AccountID: account, GatewayOrderID: id, ClientOrderID: id, IdempotencyKey: "idem-" + id, Symbol: "000001", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, Qty: 100, Price: 10, TradeDate: "2026-12-14"}
	}
	insert := func(hash string) error {
		_, e := db.ExecContext(ctx, `INSERT INTO securities_production_publishers(account_id,stream_key,binding_sha256) VALUES($1,$2,$3)`, account, stream, hash)
		return e
	}
	remove := func() error {
		_, e := db.ExecContext(ctx, `DELETE FROM securities_production_publishers WHERE account_id=$1`, account)
		return e
	}
	hash := routes[account].BindingSHA256
	blocked := func(c config.Config, reason error) {
		t.Helper()
		if _, e := service(c).SubmitOrder(ctx, order("inactive"), orderflow.SubmitOptions{}); !errors.Is(e, reason) {
			t.Fatal("inactive publisher", e)
		}
		var n int
		if e := db.QueryRowContext(ctx, `SELECT count(*) FROM orders WHERE gateway_order_id='inactive'`).Scan(&n); e != nil || n != 0 {
			t.Fatal("denied route left a draft", n, e)
		}
	}
	blocked(cfg, ledger.ErrLedgerCaptureBinding)
	if err := insert(strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	blocked(cfg, ledger.ErrLedgerCaptureBinding)
	blocked(legacy, ledger.ErrSecuritiesCommandUncertain)
	review("publisher_binding_mismatch")
	if err := remove(); err != nil {
		t.Fatal("unused binding rollback", err)
	}
	down, err := os.ReadFile("../../migrations/postgres/000070_securities_publication_binding.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the downgrade in a rolled-back transaction before registration.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(down)); err != nil {
		t.Fatal("unused schema rollback", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO securities_production_publishers(account_id,stream_key,binding_sha256) VALUES($1,$2,$3)`, account, stream, hash); err != nil {
		t.Fatal(err)
	}
	if err := repo.WithLegacySecuritiesPublication(ctx, account, stream, func(*ledger.Repository) error {
		return errors.New("legacy sender entered a pending activation")
	}); !errors.Is(err, ledger.ErrSecuritiesCommandUncertain) {
		t.Fatal("no protection during activation", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Interleave on a second DB session while the legacy publication lock is held.
	if err := repo.WithLegacySecuritiesPublication(ctx, account, stream, func(_ *ledger.Repository) error {
		review("publisher_busy")
		if err := insert(hash); err == nil || !strings.Contains(err.Error(), "publisher busy") {
			return fmt.Errorf("activation raced the live sender: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service(legacy).SubmitOrder(ctx, order("legacy"), orderflow.SubmitOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := insert(hash); err != nil {
		t.Fatal(err)
	}
	blocked(legacy, ledger.ErrSecuritiesCommandUncertain)
	review("publisher_already_assigned")
	missing := order("missing")
	missing.IdempotencyKey = ""
	if _, err := service(cfg).SubmitOrder(ctx, missing, orderflow.SubmitOptions{}); !errors.Is(err, trading.ErrInvalidSchema) {
		t.Fatal("implicit key", err)
	}
	missing.GatewayOrderID = ""
	if _, err := service(cfg).BatchSubmitOrders(ctx, trading.BatchSubmitOrderRequest{AccountID: account, IdempotencyKey: "batch", Orders: []trading.SubmitOrderRequest{missing}}, orderflow.BatchSubmitOptions{}); !errors.Is(err, trading.ErrInvalidSchema) {
		t.Fatal("implicit child ID", err)
	}
	if _, err := service(cfg).CancelOrder(ctx, trading.CancelOrderRequest{AccountID: account, GatewayOrderID: "legacy", IdempotencyKey: "cancel"}, orderflow.CancelOptions{}); !errors.Is(err, trading.ErrInvalidSchema) {
		t.Fatal("implicit cancel ID", err)
	}
	if r, e := service(cfg).SubmitOrder(ctx, order("legacy"), orderflow.SubmitOptions{}); e != nil || !r.Replayed {
		t.Fatal("legacy receipt not reused", e)
	}
	if n := client.XLen(ctx, stream).Val(); n != 1 {
		t.Fatal("unexpected legacy writes", n)
	}
	for _, action := range []string{"submit", "batch", "cancel"} {
		for _, lost := range []bool{false, true} {
			id := fmt.Sprintf("%s-%t", action, lost)
			t.Run(id, func(t *testing.T) {
				pub.drop = lost
				send := func() (string, bool, error) {
					s := service(cfg)
					switch action {
					case "submit":
						r, e := s.SubmitOrder(ctx, order(id), orderflow.SubmitOptions{})
						return r.MessageID, r.Replayed, e
					case "batch":
						r, e := s.BatchSubmitOrders(ctx, trading.BatchSubmitOrderRequest{AccountID: account, IdempotencyKey: id, Orders: []trading.SubmitOrderRequest{order(id + "a"), order(id + "b")}}, orderflow.BatchSubmitOptions{})
						return r.MessageID, r.Replayed, e
					default:
						r, e := s.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: account, GatewayOrderID: "legacy", CancelID: id, IdempotencyKey: id}, orderflow.CancelOptions{})
						return r.MessageID, r.Replayed, e
					}
				}
				before := client.XLen(ctx, stream).Val()
				first, again, e := send()
				pub.drop = false
				second, replayed, retry := send()
				if lost {
					if !errors.Is(e, ledger.ErrSecuritiesCommandUncertain) || !errors.Is(retry, ledger.ErrSecuritiesCommandUncertain) {
						t.Fatal(e, retry)
					}
				} else if e != nil || retry != nil || again || !replayed || first == "" || first != second {
					t.Fatal("lost original receipt", e, retry)
				}
				rows, e := client.XRevRangeN(ctx, stream, "+", "-", 1).Result()
				if e != nil || len(rows) != 1 || client.XLen(ctx, stream).Val() != before+1 {
					t.Fatal("expected a single XADD", e)
				}
				body := rows[0].Values["body"].(string)
				var cmd redisstream.CommandEnvelope
				if err := json.Unmarshal([]byte(body), &cmd); err != nil {
					t.Fatal(err)
				}
				r, err := store.GetByMessage(ctx, account, cmd.MessageID)
				if err != nil || r.Body != body || r.StreamKey != stream || (lost && (r.StreamID != nil || r.State != "dispatch_unknown")) || (!lost && (r.StreamID == nil || *r.StreamID != rows[0].ID)) {
					t.Fatal("publication evidence mismatch", err)
				}
			})
		}
	}
	review("registered_publication_unresolved")
	if _, err := service(cfg).BatchSubmitOrders(ctx, trading.BatchSubmitOrderRequest{AccountID: account, IdempotencyKey: "batch-true", Orders: []trading.SubmitOrderRequest{order("unrelated")}}, orderflow.BatchSubmitOptions{}); !errors.Is(err, orderflow.ErrIdempotencyConflict) {
		t.Fatal("changed batch", err)
	}
	if _, err := repo.GetOrder(ctx, account, "unrelated"); !errors.Is(err, ledger.ErrOrderNotFound) {
		t.Fatal("conflicting batch reserved child", err)
	}
	blocked(legacy, ledger.ErrSecuritiesCommandUncertain)
	if err := remove(); err == nil {
		t.Fatal("deleted binding with durable history")
	}
	if _, err = db.ExecContext(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "downgrade refused") {
		t.Fatal("unsafe migration rollback", err)
	}
	if n := client.XLen(ctx, stream).Val(); n != 7 {
		t.Fatal("unexpected publication count", n)
	}
}
