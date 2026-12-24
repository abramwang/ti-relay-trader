package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/terminalquery"
)

// Share the verified read-only database and per-account notification hubs.
// A terminal grant alone never opts an account into strategy access.
func (s *portalServer) securitiesAPI(deps api.Dependencies, selected, refresh string) (http.Handler, error) {
	requested := make(map[string]bool)
	if refresh != "" {
		for _, id := range strings.Split(refresh, ",") {
			if id == "" || strings.TrimSpace(id) != id || requested[id] {
				return nil, errors.New("invalid securities refresh selection")
			}
			requested[id] = true
		}
	}
	if selected == "" {
		if len(requested) != 0 {
			return nil, errors.New("securities refresh requires a reader")
		}
		return api.NewWithDependencies(s.cfg, s.logger, deps), nil
	}
	enabled := make(map[string]bool)
	var readers []api.SecuritiesProfile
	for _, id := range strings.Split(selected, ",") {
		c := s.controls["test/"+id]
		if id == "" || strings.TrimSpace(id) != id || enabled[id] || s.readLedger == nil || c == nil || c.paper == nil {
			return nil, errors.New("invalid securities read selection or missing receiver")
		}
		h := c.paper
		p := *s.readLedger
		p.Refresh, p.Trading = nil, nil
		p.BaselineSource = nil
		p.SimulationCarry = c.grant.SimulationCarry
		a, ok := p.Config.AccountRoute(id)
		if !ok || h.account != id || !h.receiver.TestReceiveOnly() || h.cache == nil || h.verify == nil ||
			s.testQueryScopes[id] == "" || s.testQueryScopes[id] != terminalquery.Scope(h.receiver, id) {
			return nil, errors.New("securities reader does not match receiver")
		}
		// Import only the verified snapshot binding, not the receiver's
		// transport or any write permissions.
		if route, ok := h.receiver.ProfileJobAccount(id, false); ok {
			if a.CounterTradeDate || a.StreamPrefix != route.StreamPrefix {
				return nil, errors.New("daily snapshot binding does not match reader")
			}
			p.Config.Redis.ProfileSourceID = h.receiver.Redis.ProfileSourceID
			a.NativeAccountID = route.NativeAccountID
			a.ProfileDailySnapshotSource = route.ProfileDailySnapshotSource
			if h.db != nil {
				p.ArchivedPair = func(ctx context.Context, batch string) (redisstream.TestRefreshReport, time.Time, error) {
					return redisstream.ArchivedRefresh(ctx, h.db, h.receiver, id, batch)
				}
			}
		}
		p.Config.Accounts = []config.AccountRouteConfig{a}
		if requested[id] {
			if _, ok := h.receiver.ProfileJobAccount(id, false); !ok || c.grant.Account != id ||
				c.grant.Scope != "test" || len(c.grant.Origins) == 0 || c.grant.Profile != h.receiver.AccountProfile() {
				return nil, errors.New("refresh requires an authorized ordinary simulation receiver")
			}
			p.Refresh = &api.SecuritiesRefresh{Account: id, Allow: c.allowsRefresh, Query: h.refreshAccount}
			p.BaselineSource = redisstream.NewSimulationDayReader(h.receiver, id, h.verify)
			delete(requested, id)
		}
		if c.grant.UnifiedOrders {
			if p.Refresh == nil || h.account != c.grant.Account || h.market == nil || h.db == nil {
				return nil, errors.New("unified orders require the verified account, market and refresh binding")
			}
			if _, err := huaxin.Sender(h.senderFile, h.receiver); err != nil {
				return nil, err
			}
			var view ledger.TrafficView
			p.Trading = &api.SecuritiesTrading{Account: id, Orders: h,
				Traffic: func(ctx context.Context, account string) (redisstream.HuaxinOrderTraffic, error) {
					conn := h.cache.Conn()
					defer conn.Close()
					return redisstream.ReadHuaxinTrafficView(ctx, h.db, conn, h.receiver, account, h.verify, &view)
				},
			}
			if err := h.db.QueryRow(`SELECT to_regclass('securities_reservations') IS NOT NULL`).Scan(&h.conditional); err != nil {
				return nil, err
			}
			if h.conditional {
				// The publisher lock, traffic lock, registration and confirmation
				// need separate connections. Retain their prepared statements
				// between orders without increasing the pool's open limit.
				h.db.SetMaxIdleConns(5)
				store, err := ledger.NewRepository(h.db).SecuritiesCommandStore(h.receiver.Database.ExpectedName)
				if err != nil {
					return nil, err
				}
				p.Trading.Lookup = store.LookupConditional
				p.Trading.LookupCancel = store.LookupCancel
				p.Trading.Window = &h.window
				if err := h.resumeReservations(store); err != nil && !errors.Is(err, sql.ErrNoRows) {
					s.logger.Warn("account reservation start unavailable; new scoped submits require reconciliation", "account", id)
				}
			}
		}
		p.Dependencies.Market = deps.Market
		p.Dependencies.RedisPing = func(ctx context.Context) error { return h.cache.Ping(ctx).Err() }
		p.Dependencies.WorkerPing = func(ctx context.Context) error {
			conn := h.cache.Conn()
			defer conn.Close()
			return redisstream.CheckHuaxinReceiver(ctx, conn, h.receiver, id, h.verify)
		}
		p.Dependencies.AccountGateway = func(ctx context.Context, account string) (redisstream.GatewayRuntimeStatus, error) {
			if c.grant.UnifiedOrders {
				return h.orderReadiness(ctx, account)
			}
			conn := h.cache.Conn()
			defer conn.Close()
			return redisstream.InspectHuaxinGateway(ctx, conn, h.receiver, account, h.verify)
		}
		readers = append(readers, p)
		enabled[id] = true
	}
	if len(requested) != 0 {
		return nil, errors.New("refresh selection outside securities readers")
	}
	handler, err := api.NewWithSecuritiesReads(s.cfg, s.logger, deps, readers)
	if err == nil {
		s.standardReads = enabled
		for id := range enabled {
			c := s.controls["test/"+id]
			c.paper.unifiedOrders = c.grant.UnifiedOrders
		}
	}
	return handler, err
}

func (h *hxTerminal) resumeReservations(store *ledger.SecuritiesCommandStore) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a, err := store.LoadReservationStart(ctx, h.account)
	if err != nil {
		return err
	}
	w, err := accountbaseline.ResumeReservations(a)
	if err != nil {
		return err
	}
	h.window.CompareAndSwap(nil, w)
	return nil
}

// SDK requests have no browser origin. Never accept a cross-site form post
// or trust a public forwarded address behind the internal reverse proxy.
func (c *accountControls) allowsRefresh(r *http.Request) bool {
	if !c.allows(r) {
		return false
	}
	sites, origins := r.Header.Values("Sec-Fetch-Site"), r.Header.Values("Origin")
	if len(sites) == 0 && len(origins) == 0 {
		return true
	}
	return (len(sites) == 0 || len(sites) == 1 && sites[0] == "same-origin") &&
		len(origins) == 1 && origins[0] == controlOrigin(r)
}

func (h *hxTerminal) refreshAccount(ctx context.Context, kind string, opts orderflow.RefreshOptions) redisstream.TestQueryReport {
	if !h.queries.TryLock() {
		return redisstream.TestQueryReport{State: "blocked", Problem: "account_busy"}
	}
	defer h.queries.Unlock()
	return redisstream.RefreshSecuritiesAccount(ctx, h.receiver, h.account, kind, opts.RequestID, opts.TradeDate, h.verify)
}
