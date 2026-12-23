package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/redisstream"
)

func TestSimulationMonitorPages(t *testing.T) {
	s := portalServer{cfg: config.Default()}
	s.cfg.Service.Environment = config.EnvironmentProduction
	for _, enabled := range []bool{false, true} {
		if enabled {
			const id = "00000009"
			cfg := config.Default()
			cfg.Service.Environment = config.EnvironmentTest
			cfg.Database.ExpectedName = "paper_test"
			cfg.Redis.Env, cfg.Redis.ProfileSourceID = "test", "demo"
			cfg.Accounts = []config.AccountRouteConfig{{
				AccountID: id, GatewayID: id, BrokerID: "huaxin", Enabled: true,
				StreamPrefix: "relay:test:v1:huaxin:" + id, ProfileDailySnapshotSource: "demo",
			}}
			s.testAccounts = append(cfg.Accounts, config.AccountRouteConfig{AccountID: "00000010", CounterTradeDate: true})
			s.controls = map[string]*accountControls{"test/" + id: {paper: &hxTerminal{account: id, receiver: cfg}}}
			s.standardReads = map[string]bool{id: true}
			s.cfg.Service.FuturesTestViewerURL = "http://example.invalid"
		}
		for _, page := range []string{"operations", "jobs"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/"+page, nil)
			if page == "operations" {
				s.handleOperationsStatus(w, req)
			} else {
				s.handleJobStatus(w, req)
			}
			body := w.Body.String()
			if w.Code != 200 || strings.Contains(body, "simulation-panel") != enabled {
				t.Fatalf("unexpected %s monitor, simulation=%v", page, enabled)
			}
			if enabled && page == "jobs" {
				for _, name := range []string{"pre_open_init", "post_close_capture", "post_close_settlement"} {
					if strings.Count(body, `data-account="00000009" data-job="`+name+`"`) != 1 {
						t.Fatalf("missing or duplicate simulation job %s", name)
					}
				}
				if strings.Contains(body, `data-account="00000010"`) || !strings.Contains(body, "不参与日盘采集") {
					t.Fatal("counter-day accounts must not participate in daily jobs")
				}
			}
		}
	}
}

func TestSimulationHeartbeatSchedule(t *testing.T) {
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	h := redisstream.HuaxinTerminalState{At: start, Heartbeat: "stale", Broker: true, Submit: true, Cancel: true, Session: "old"}
	for _, tc := range []struct {
		minutes int
		counter bool
		want    string
	}{
		{534, false, "off_hours"}, {535, false, "stale"}, {929, false, "stale"}, {930, false, "off_hours"}, {930, true, "stale"},
	} {
		row := simulationGateway{simulationAccount: simulationAccount{CounterDay: tc.counter}}
		row.observe(h, nil, start.Add(time.Duration(tc.minutes)*time.Minute))
		if row.Status != tc.want || row.At == nil || row.Session != "" || row.Broker != nil || row.Submit != nil || row.Cancel != nil {
			t.Errorf("historical observation: %+v", row)
		}
	}
}
