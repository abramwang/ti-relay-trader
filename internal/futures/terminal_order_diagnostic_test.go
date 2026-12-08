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

func TestTerminalNativePositionErrorPreservesOriginal(t *testing.T) {
	const prefix = "4354503ac6bdb2d6c1bfb3acb9fdb3d6b2d6c1bf"
	raw := prefix + strings.Repeat("00", 81-len(prefix)/2)
	e := diagnosticEvent(t, "unused")
	code, message := "30", "CTP ErrorID=30"
	e.Order.RejectCode, e.Order.RejectMessage = &code, &message
	makeRaw := func(id any, field string) []byte {
		b, _ := json.Marshal(map[string]any{"adapter_context": map[string]any{"native_error": map[string]any{"ErrorID": id, "ErrorMsg_hex": field}}})
		return b
	}
	e.Raw = makeRaw(30, raw)
	d := terminalOrderDiagnostic(e, "123-0")
	if d == nil || d.Message == nil || *d.Message != "CTP:平仓量超过持仓量" || d.NativeErrorCode == nil || *d.NativeErrorCode != "30" || d.RawHex != raw || d.Source != "adapter_context.native_error.ErrorMsg_hex" || d.EmbeddedCode != nil {
		t.Fatal(d)
	}
	if *e.Order.RejectMessage != "CTP ErrorID=30" {
		t.Fatal("standard field rewritten")
	}
	for _, bad := range []string{prefix, raw[:len(raw)-2], strings.Repeat("31", 81), raw[:len(raw)-2] + "31", "nothex"} {
		e.Raw = makeRaw(30, bad)
		d = terminalOrderDiagnostic(e, "123-0")
		if d == nil || d.Message != nil || d.DecodeError == "" || d.RawHex != bad {
			t.Fatal(d)
		}
	}
	e.Raw = makeRaw(31, raw)
	d = terminalOrderDiagnostic(e, "123-0")
	if d.Message != nil || d.DecodeError != "native_error_code_mismatch" {
		t.Fatal(d)
	}
	e.Raw = makeRaw(nil, raw)
	d = terminalOrderDiagnostic(e, "123-0")
	if d.Message == nil || d.NativeErrorCode != nil {
		t.Fatal("unknown ID invented", d)
	}
}
