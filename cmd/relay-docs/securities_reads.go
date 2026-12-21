package main

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/terminalquery"
)

// Share the verified read-only database and per-account notification hubs.
// A terminal grant alone never opts an account into strategy access.
func (s *portalServer) securitiesAPI(deps api.Dependencies, selected string) (http.Handler, error) {
	if selected == "" {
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
		}
		p.Config.Accounts = []config.AccountRouteConfig{a}
		p.Dependencies.Market = deps.Market
		p.Dependencies.RedisPing = func(ctx context.Context) error { return h.cache.Ping(ctx).Err() }
		p.Dependencies.WorkerPing = func(ctx context.Context) error {
			conn := h.cache.Conn()
			defer conn.Close()
			return redisstream.CheckHuaxinReceiver(ctx, conn, h.receiver, id, h.verify)
		}
		p.Dependencies.AccountGateway = func(ctx context.Context, account string) (redisstream.GatewayRuntimeStatus, error) {
			conn := h.cache.Conn()
			defer conn.Close()
			return redisstream.InspectHuaxinGateway(ctx, conn, h.receiver, account, h.verify)
		}
		readers = append(readers, p)
		enabled[id] = true
	}
	handler, err := api.NewWithSecuritiesReads(s.cfg, s.logger, deps, readers)
	if err == nil {
		s.standardReads = enabled
	}
	return handler, err
}
