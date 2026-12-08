package futures

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// Terminal-only evidence, not an order wire field or a replacement ErrorID.
type TerminalOrderDiagnostic struct {
	AccountID        string  `json:"account_id"`
	GatewayOrderID   string  `json:"gateway_order_id"`
	CounterSessionID string  `json:"counter_session_id"`
	TradeDate        string  `json:"trade_date"`
	EventMessageID   string  `json:"event_message_id"`
	StreamEntryID    string  `json:"stream_entry_id"`
	Source           string  `json:"source"`
	RawHex           string  `json:"raw_hex"`
	Encoding         string  `json:"encoding,omitempty"`
	Message          *string `json:"message"`
	EmbeddedCode     *string `json:"embedded_code"`
	NativeErrorCode  *string `json:"native_error_code,omitempty"`
	DecodeError      string  `json:"decode_error,omitempty"`
}

func terminalOrderDiagnostic(event TradeEvent, entryID string) *TerminalOrderDiagnostic {
	if event.Order == nil || event.Order.GatewayStatus != "rejected" {
		return nil
	}
	var envelope struct {
		Context struct {
			Error *struct {
				ID  *int64 `json:"ErrorID"`
				Hex string `json:"ErrorMsg_hex"`
			} `json:"native_error"`
			Raw struct {
				Status *struct {
					Hex        string `json:"hex"`
					Terminated bool   `json:"terminated"`
				} `json:"StatusMsg"`
			} `json:"ctp_raw"`
		} `json:"adapter_context"`
	}
	if json.Unmarshal(event.Raw, &envelope) != nil || envelope.Context.Raw.Status == nil && envelope.Context.Error == nil {
		return nil
	}
	s := envelope.Context.Raw.Status
	o := event.Order
	d := &TerminalOrderDiagnostic{AccountID: o.AccountID, GatewayOrderID: o.GatewayOrderID, CounterSessionID: o.CounterSessionID,
		TradeDate: o.TradeDate, EventMessageID: event.MessageID, StreamEntryID: entryID, Source: "adapter_context.ctp_raw.StatusMsg"}
	if n := envelope.Context.Error; n != nil {
		d.Source, d.RawHex = "adapter_context.native_error.ErrorMsg_hex", n.Hex
		if n.ID != nil {
			code := strconv.FormatInt(*n.ID, 10)
			d.NativeErrorCode = &code
			if *n.ID <= 0 || o.RejectCode != nil && *o.RejectCode != code {
				d.DecodeError = "native_error_code_mismatch"
				return d
			}
		}
		raw, err := hex.DecodeString(n.Hex)
		i := bytes.IndexByte(raw, 0)
		if err != nil || len(raw) != 81 || i < 0 || len(bytes.Trim(raw[i:], "\x00")) != 0 {
			d.DecodeError = "invalid_native_error_bytes"
			return d
		}
		decodeTerminalDiagnostic(d, raw[:i])
		return d
	}
	d.RawHex = s.Hex
	// CTP StatusMsg is an 81-byte field; do not decode malformed/truncated evidence.
	raw, err := hex.DecodeString(s.Hex)
	if err != nil || len(raw) > 81 || bytes.IndexByte(raw, 0) >= 0 || !s.Terminated {
		d.DecodeError = "invalid_status_message_bytes"
		return d
	}
	decodeTerminalDiagnostic(d, raw)
	if d.Message != nil {
		if code, _, ok := strings.Cut(*d.Message, ":"); ok && len(code) > 0 && len(code) <= 12 && strings.Trim(code, "0123456789") == "" {
			d.EmbeddedCode = &code
		}
	}
	return d
}

func decodeTerminalDiagnostic(d *TerminalOrderDiagnostic, raw []byte) {
	if len(raw) == 0 {
		return
	}
	message := string(raw)
	d.Encoding = "UTF-8"
	if !utf8.Valid(raw) {
		decoded, e := simplifiedchinese.GB18030.NewDecoder().Bytes(raw)
		roundtrip, re := simplifiedchinese.GB18030.NewEncoder().Bytes(decoded)
		if e != nil || re != nil || !bytes.Equal(raw, roundtrip) {
			d.DecodeError = "status_message_encoding_unresolved"
			d.Encoding = ""
			return
		}
		message, d.Encoding = string(decoded), "GB18030"
	}
	d.Message = &message
}
