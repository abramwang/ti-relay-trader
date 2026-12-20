package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHuaxinTerminalLimits(t *testing.T) {
	l := hxLimits{Daily: 30, Second: 20, CancelBP: 5000}
	for _, tc := range []struct {
		name                    string
		c                       hxCounts
		cancel, paused, blocked bool
		want                    string
	}{
		{"day equality", hxCounts{Orders: 25, Cancels: 4}, false, false, false, "单日申报达到"},
		{"day exceeded by cancel", hxCounts{Orders: 25, Cancels: 5}, true, false, true, "单日申报超限"},
		{"rate equality", hxCounts{Orders: 19, Second: 19}, false, false, false, "达到 20 笔/s"},
		{"rate exceeded", hxCounts{Orders: 20, Second: 20}, true, false, true, "第 21 笔"},
		{"ratio equality", hxCounts{Orders: 4, Cancels: 1}, true, true, false, "达到 50.00%"},
		{"ratio exceeded", hxCounts{Orders: 4, Cancels: 2}, true, false, true, "3/4"},
		{"ratio does not block submission", hxCounts{Orders: 4, Cancels: 3}, false, false, false, ""},
		{"no denominator", hxCounts{}, true, false, true, "无当日"},
		{"pause", hxCounts{}, false, true, true, "暂停"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := l.check(tc.c, tc.cancel, tc.paused)
			if (err != nil) != tc.blocked {
				t.Fatal(msg, err)
			}
			if err != nil {
				msg = err.Error()
			}
			if !strings.Contains(msg, tc.want) || (tc.want == "" && msg != "") {
				t.Fatal(msg)
			}
		})
	}
	if _, err := (hxLimits{30, 20, 3333}).check(hxCounts{Orders: 3}, true, false); err == nil {
		t.Fatal("rounded 1/3 down to 33.33%")
	}
	for _, bad := range []hxLimits{{0, 20, 5000}, {100, 0, 5000}, {100, 20, 0}, {100, 20, 10001}} {
		if bad.valid() {
			t.Fatal(bad)
		}
	}
}

func TestHuaxinTerminalTicket(t *testing.T) {
	meta := `{"ok":true,"data":{"meta":{"schema_version":"metadata_instrument.v2"},"data":[{"security_id":"600000.SH","instrument_type":"stock","price_tick":0.01}]}}`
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

func TestHuaxinTerminalLocalOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "terminal.log")
	h := hxTerminal{day: hxToday(), account: "demo"}
	if err := h.openLog(path); err != nil {
		t.Fatal(err)
	}
	server := h.handler("127.0.0.1:9176", "fixture")
	post := func(id int, edit func(*http.Request)) *httptest.ResponseRecorder {
		a := hxAction{ID: fmt.Sprintf("%032x", id), Day: h.day, Action: "limits", Limits: hxLimits{50, 20, 5000}}
		if id == 2 {
			a.Action = "pause"
		}
		if id == 3 {
			a.Action = "rate-check"
		}
		body, _ := json.Marshal(a)
		req := httptest.NewRequest("POST", "http://127.0.0.1:9176/action", strings.NewReader(string(body)))
		req.RemoteAddr = "127.0.0.1:1111"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:9176")
		req.Header.Set("X-Huaxin-Test", "manual")
		req.SetBasicAuth("relay", "fixture")
		if edit != nil {
			edit(req)
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Host = "outside.invalid" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:4455" },
		func(r *http.Request) { r.Header.Set("Origin", "http://outside.invalid") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") },
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Del("X-Huaxin-Test") },
	} {
		if post(1, edit).Code < 400 || len(h.records) > 0 {
			t.Fatal("unsafe access")
		}
	}
	if post(1, nil).Code != 200 || post(1, nil).Code != 409 || post(2, nil).Code != 200 {
		t.Fatal("controls")
	}
	if r := post(3, nil); r.Code != 200 || !strings.Contains(r.Body.String(), "第 21 笔") || !strings.Contains(r.Body.String(), "未发柜台") {
		t.Fatal(r.Body.String())
	}
	h.log.Close()
	restarted := hxTerminal{day: h.day, account: h.account}
	if err := restarted.openLog(path); err != nil {
		t.Fatal(err)
	}
	if !restarted.paused || restarted.limits.CancelBP != 5000 || !restarted.seen[fmt.Sprintf("%032x", 1)] {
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
