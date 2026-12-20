package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHuaxinTerminalTicket(t *testing.T) {
	meta := `{"meta":{"schema_version":"metadata_instrument.v2"},"data":[{"security_id":"600000.SH","instrument_type":"stock","price_tick":0.01}]}`
	tick, err := hxReadTick(strings.NewReader(meta), "600000.SH")
	if err != nil || tick != "0.01" {
		t.Fatal(tick, err)
	}
	if _, err := hxReadTick(strings.NewReader(meta), "600001.SH"); err == nil {
		t.Fatal("wrong security")
	}
	ticket := hxTicket{"600000.SH", "B", "limit", "10.010", "100"}
	tickFor := func(string) (string, error) { return tick, nil }
	if p, q, err := ticket.validate(tickFor); err != nil || p != 10.01 || q != 100 {
		t.Fatal(p, q, err)
	}
	for _, bad := range []hxTicket{
		{"60000.SH", "B", "limit", "10", "100"}, {"600000.SH", "B", "market", "10", "100"},
		{"600000.SH", "S", "limit", "10.005", "100"}, {"600000.SH", "B", "limit", "10", "115"},
		{"600000.SH", "B", "limit", "10", "100.5"}, {"600000.SH", "P", "limit", "10", "100"},
	} {
		if _, _, err := bad.validate(tickFor); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestHuaxinTerminalAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "terminal.log")
	h := hxTerminal{day: hxToday(), account: "demo"}
	if err := h.openLog(path); err != nil {
		t.Fatal(err)
	}
	a := hxAction{ID: strings.Repeat("a", 32)}
	l := hxLimits{Daily: 50, Second: 20, CancelBP: 5000}
	pause := true
	if err := h.record(hxRecord{Request: &a, Settings: &l, Paused: &pause}); err != nil {
		t.Fatal(err)
	}
	h.log.Close()
	restarted := hxTerminal{day: h.day, account: h.account}
	if err := restarted.openLog(path); err != nil {
		t.Fatal(err)
	}
	if !restarted.paused || restarted.limits.CancelBP != 5000 || !restarted.seen[a.ID] {
		t.Fatal("state lost")
	}
	restarted.log.WriteString("{")
	restarted.log.Close()
	if err := restarted.openLog(path); err == nil {
		t.Fatal("accepted incomplete tail")
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("unsafe log permissions")
	}
}

func TestHuaxinTerminalBatchUnknown(t *testing.T) {
	h := hxTerminal{account: "demo"}
	if err := h.openLog(filepath.Join(t.TempDir(), "terminal.log")); err != nil {
		t.Fatal(err)
	}
	defer h.log.Close()
	targets := []hxTarget{{ID: "1"}, {ID: "2"}, {ID: "3"}}
	calls := 0
	res, err := h.applyBatch(t.Context(), hxAction{Action: "cancel-all"}, targets, func(ctx context.Context, i int, target hxTarget) hxResult {
		calls++
		return hxResult{Target: target.ID, Status: "unknown"}
	})
	if err != nil || calls != 1 || len(res.Results) != 3 || res.Results[2].Status != "skipped" {
		t.Fatal(res, err)
	}
}
