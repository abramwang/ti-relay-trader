package main

import (
	"context"
	"net/http"
	"sync"
	"time"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
)

type simulationAccount struct {
	AccountID  string `json:"account_id"`
	Alias      string `json:"alias"`
	CounterDay bool   `json:"counter_trade_date"`
	Enabled    bool   `json:"enabled"`
	Daily      bool   `json:"daily_snapshots"`
}

func (s *portalServer) simulationDirectory() []simulationAccount {
	rows := make([]simulationAccount, 0, len(s.testAccounts))
	for _, a := range s.testAccounts {
		row := simulationAccount{AccountID: a.AccountID, Alias: a.Alias, CounterDay: a.CounterTradeDate, Enabled: a.Enabled}
		if c := s.controls["test/"+a.AccountID]; c != nil && c.paper != nil && s.standardReads[a.AccountID] {
			_, row.Daily = c.paper.receiver.ProfileJobAccount(a.AccountID, false)
		}
		rows = append(rows, row)
	}
	return rows
}

type simulationGateway struct {
	simulationAccount
	Status     string     `json:"status"`
	At         *time.Time `json:"last_heartbeat_at,omitempty"`
	TradeDate  string     `json:"trade_date,omitempty"`
	Session    string     `json:"counter_session_id,omitempty"`
	Generation int64      `json:"connection_generation,omitempty"`
	Broker     *bool      `json:"broker_ready,omitempty"`
	Submit     *bool      `json:"accepting_trade_commands,omitempty"`
	Cancel     *bool      `json:"accepting_cancel_commands,omitempty"`
}

// Project only the OC observation. Neither a historical heartbeat nor
// terminal trading permissions are evidence of current broker readiness.
func (g *simulationGateway) observe(h redisstream.HuaxinTerminalState, err error, now time.Time) {
	g.Status = "unavailable"
	if !h.At.IsZero() {
		g.At = &h.At
	}
	if h.Heartbeat == "stale" {
		g.Status = "stale"
		local := timeutil.InBusinessLocation(now)
		minutes := local.Hour()*60 + local.Minute()
		if !g.CounterDay && (minutes < 8*60+55 || minutes >= 15*60+30 || local.Weekday() == time.Saturday || local.Weekday() == time.Sunday) {
			g.Status = "off_hours"
		}
		return
	}
	if g.At == nil || h.Heartbeat != "fresh" {
		return
	}
	// The OC may already be publishing while it waits for a login session.
	g.Status = "broker_not_ready"
	if err != nil {
		return
	}
	if h.Broker {
		g.Status = "online"
	}
	g.TradeDate, g.Session, g.Generation = h.TradeDate, h.Session, h.Generation
	g.Broker, g.Submit, g.Cancel = &h.Broker, &h.Submit, &h.Cancel
}

func (s *portalServer) handleSimulationGateways(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "simulation monitor takes no route overrides", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	accounts := s.simulationDirectory()
	rows := make([]simulationGateway, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		rows[i] = simulationGateway{simulationAccount: a, Status: "unavailable"}
		c := s.controls["test/"+a.AccountID]
		if !a.Enabled || c == nil || c.paper == nil || c.paper.account != a.AccountID || c.paper.cache == nil {
			continue
		}
		// A slow receiver must not suppress its peers. Do not enter the
		// terminal's mutable order, traffic or log paths to read a pulse.
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := c.paper
			conn := t.cache.Conn()
			defer conn.Close()
			h, err := redisstream.InspectHuaxinTerminal(ctx, conn, t.receiver, a.AccountID, t.verify)
			rows[i].observe(h, err, time.Now())
		}()
	}
	wg.Wait()
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"environment": "test", "gateways": rows})
}
