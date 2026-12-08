package futures

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func diagnosticEvent(t *testing.T, text string) TradeEvent {
	t.Helper()
	b, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"adapter_context": map[string]any{"ctp_raw": map[string]any{"StatusMsg": map[string]any{"hex": hex.EncodeToString(b), "terminated": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	return TradeEvent{MessageID: "synthetic-event", Raw: raw, Order: &OrderRow{TradeRow: TradeRow{AccountID: "test", GatewayOrderID: "order", CounterSessionID: "session", TradeDate: "20261208"}, GatewayStatus: "rejected"}}
}

func TestTerminalStatusMessageIsDiagnosticNotErrorID(t *testing.T) {
	e := diagnosticEvent(t, "50077:已撤单报单被拒绝DCE:资金不够")
	d := terminalOrderDiagnostic(e, "123-0")
	if d == nil || d.Message == nil || *d.Message != "50077:已撤单报单被拒绝DCE:资金不够" || d.EmbeddedCode == nil || *d.EmbeddedCode != "50077" || d.Encoding != "GB18030" || d.StreamEntryID != "123-0" {
		t.Fatal(d)
	}
	if e.Order.RejectCode != nil || e.Order.RejectMessage != nil {
		t.Fatal("diagnostic must not invent standard rejection fields")
	}
	for _, text := range []string{"001:raw", "CTP:insufficient funds", "funds too low", ""} {
		d = terminalOrderDiagnostic(diagnosticEvent(t, text), "124-0")
		if text == "001:raw" && (d.EmbeddedCode == nil || *d.EmbeddedCode != "001") {
			t.Fatal(d)
		}
		if text != "001:raw" && d.EmbeddedCode != nil {
			t.Fatal("invented code", d)
		}
	}
	e.Order.GatewayStatus = "working"
	if terminalOrderDiagnostic(e, "123-0") != nil {
		t.Fatal("not a rejection")
	}
}

func TestTerminalStatusMessageInvalidBytesRemainUnknown(t *testing.T) {
	for _, tc := range []struct {
		hex        string
		terminated bool
	}{{"ff", true}, {"00", true}, {"nothex", true}, {strings.Repeat("31", 82), true}, {"313a", false}} {
		e := diagnosticEvent(t, "31:raw")
		e.Raw, _ = json.Marshal(map[string]any{"adapter_context": map[string]any{"ctp_raw": map[string]any{"StatusMsg": map[string]any{"hex": tc.hex, "terminated": tc.terminated}}}})
		d := terminalOrderDiagnostic(e, "123-0")
		if d == nil || d.Message != nil || d.EmbeddedCode != nil || d.DecodeError == "" || d.RawHex != tc.hex {
			t.Fatal(tc, d)
		}
	}
}
