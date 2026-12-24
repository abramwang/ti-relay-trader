package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHuaxinTerminalTicket(t *testing.T) {
	meta := `{"meta":{"schema_version":"metadata_instrument.v2"},"data":[{"security_id":"600000.SH","instrument_type":"stock","price_tick":0.01}]}`
	rulesFor := func(id string) (hxOrderRules, error) { return hxReadOrderRules([]byte(meta), id) }
	rules, err := rulesFor("600000.SH")
	if err != nil || rules.tick != "0.01" || rules.lot != 100 {
		t.Fatal(rules, err)
	}
	if _, err := rulesFor("600001.SH"); err == nil {
		t.Fatal("wrong security")
	}
	ticket := hxTicket{"600000.SH", "B", "limit", "10.010", "100"}
	if p, q, err := ticket.validate(rulesFor); err != nil || p != 10.01 || q != 100 {
		t.Fatal(p, q, err)
	}
	for _, bad := range []hxTicket{
		{"60000.SH", "B", "limit", "10", "100"}, {"600000.SH", "B", "market", "10", "100"},
		{"600000.SH", "S", "limit", "10.005", "100"}, {"600000.SH", "B", "limit", "10", "115"},
		{"600000.SH", "B", "limit", "10", "100.5"}, {"600000.SH", "P", "limit", "10", "100"},
	} {
		if _, _, err := bad.validate(rulesFor); err == nil {
			t.Fatal(bad)
		}
	}
}

const hxETFMeta = `{"meta":{"schema_version":"metadata_instrument.v2"},"data":[{"security_id":"515300.SH","exchange":"SH","instrument_type":"etf","price_tick":0.001,"round_lot":100}]}`

func TestHuaxinTerminalETF(t *testing.T) {
	for _, tc := range []struct {
		id, exchange, kind, side, price, qty string
		lot                                  int
		wantErr                              string
	}{
		{"515300.SH", "SH", "etf", "B", "1.335", "100", 100, ""},
		{"159915.SZ", "SZ", "etf", "S", "1.335", "100", 100, ""},
		{"515300", "SH", "etf", "B", "1.335", "100", 100, "代码格式错误"},
		{"515300.SH", "SZ", "etf", "B", "1.335", "100", 100, "市场与代码后缀不一致"},
		{"515300.SH", "SH", "etf", "B", "1.3355", "100", 100, "最小变动价位 0.001"},
		{"515300.SH", "SH", "etf", "B", "1.335", "101", 100, "100 的正整数倍"},
		{"515300.SH", "SH", "etf", "B", "1.335", "100", 200, "200 的正整数倍"},
		{"515300.SH", "SH", "etf", "B", "1.335", "100", 0, "未取得证券每手数量"},
		{"515300.SH", "SH", "etf", "P", "1.335", "100", 100, "方向错误"},
		{"515300.SH", "SH", "etf", "R", "1.335", "100", 100, "方向错误"},
		{"515300.SH", "SH", "fund", "B", "1.335", "100", 100, "不支持的证券品种"},
		{"688001.SH", "SH", "stock", "S", "1.335", "100", 100, ""},
		{"300001.SZ", "SZ", "stock", "B", "1.335", "100", 100, ""},
		{"300001.SZ", "SZ", "stock", "B", "1.335", "100", 200, "200 的正整数倍"},
		{"600000.SH", "SH", "stock", "S", "1.335", "100", 0, "未取得证券每手数量"},
	} {
		ticket := hxTicket{tc.id, tc.side, "limit", tc.price, tc.qty}
		p, q, err := ticket.validate(func(id string) (hxOrderRules, error) {
			meta := fmt.Sprintf(`{"meta":{"schema_version":"metadata_instrument.v2"},"data":[{"security_id":%q,"exchange":%q,"instrument_type":%q,"price_tick":0.001,"round_lot":%d}]}`, tc.id, tc.exchange, tc.kind, tc.lot)
			return hxReadOrderRules([]byte(meta), id)
		})
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%+v: got %v, want %q", tc, err, tc.wantErr)
			}
		} else if err != nil || p != 1.335 || q != 100 {
			t.Errorf("%+v: got %v, %v, %v", tc, p, q, err)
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

func TestHuaxinTerminalPostPublicationAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "terminal.log")
	h := hxTerminal{account: "demo"}
	if err := h.openLog(path); err != nil {
		t.Fatal(err)
	}
	action := hxAction{ID: "operation", Action: "cancel-all"}
	targets := []hxTarget{{ID: "one"}, {ID: "two"}}
	result, err := h.applyBatch(t.Context(), action, targets, func(_ context.Context, i int, target hxTarget) hxResult {
		if i > 0 && (len(h.records) != 2 || h.records[1].Category != "交易") {
			t.Fatal("previous child audit not visible before dispatch")
		}
		return hxResult{Status: "sent", Target: target.ID, Message: "published",
			monitoring: []hxRecord{{Category: "监测", Message: target.ID}}}
	})
	if err != nil || len(result.Results) != 2 || result.Results[0].monitoring != nil {
		t.Fatal(result, err)
	}
	h.log.Close()
	restarted := hxTerminal{account: h.account}
	if err := restarted.openLog(path); err != nil {
		t.Fatal(err)
	}
	restarted.log.Close()
	if len(restarted.records) != 5 {
		t.Fatal(restarted.records)
	}
	for i, target := range targets {
		monitor, trade := restarted.records[2*i], restarted.records[2*i+1]
		if monitor.Category != "监测" || monitor.Message != target.ID || trade.Category != "交易" || !strings.Contains(trade.Message, target.ID) {
			t.Fatal(monitor, trade)
		}
	}
	if err := restarted.record(hxRecord{Category: "监测"}, hxRecord{Category: "交易"}); err != errHxAudit ||
		len(restarted.records) != 5 || restarted.logErr != errHxAudit {
		t.Fatal("log failure did not latch", err)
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
