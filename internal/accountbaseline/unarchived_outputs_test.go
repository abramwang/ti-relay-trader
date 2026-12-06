package accountbaseline

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"ti-relay-trader/internal/ledger"
)

func TestCurrentAccountBaselineUnarchivedOutputValidation(t *testing.T) {
	for _, fault := range []string{"valid", "stream", "role", "hash", "length", "time", "sequence", "ordinal", "entry", "outcome", "duplicate", "limit"} {
		t.Run(fault, func(t *testing.T) {
			s := fixtureSources(t, 0)
			r := ledger.CurrentBaselineUnarchivedOutput{Stream: "relay:test:v1:huaxin:" + s.Scope.GatewayID + ":dlq", Role: "dlq", EntryID: "100-0", Body: []byte{0xff, 0, 0xfe},
				Receipt: ledger.CurrentBaselineReceiptReference{AttemptID: "attempt", BatchSequence: "1", Outcome: "read_failed", ReceivedAt: fixtureStart}}
			r.Receipt.BodySHA256, r.Receipt.BodyBytes = digest(r.Body), len(r.Body)
			switch fault {
			case "stream":
				r.Stream = "relay:prod:v1:huaxin:other:dlq"
			case "role":
				r.Role = "hb"
			case "hash":
				r.Receipt.BodySHA256 = "wrong"
			case "length":
				r.Receipt.BodyBytes++
			case "time":
				r.Receipt.ReceivedAt = s.ReadAt.AddDate(1, 0, 0)
			case "sequence":
				r.Receipt.BatchSequence = "0"
			case "ordinal":
				r.Receipt.Ordinal = -1
			case "entry":
				r.EntryID = "bad"
			case "outcome":
				r.Receipt.Outcome = "unknown"
			}
			s.TradeCommands = &ledger.CurrentBaselineCommandSources{Outputs: []ledger.CurrentBaselineCommandOutput{}, UnarchivedOutputs: []ledger.CurrentBaselineUnarchivedOutput{r}}
			if fault == "duplicate" {
				s.TradeCommands.UnarchivedOutputs = append(s.TradeCommands.UnarchivedOutputs, r)
			}
			if fault == "limit" {
				s.TradeCommands.UnarchivedOutputs = make([]ledger.CurrentBaselineUnarchivedOutput, 100001)
			}
			c, err := Assemble(s, "unarchived", fixtureStart)
			if fault == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				o := unarchivedObservations(t, c)
				if len(o) != 1 || !bytes.Equal(o[0].Evidence.Body, r.Body) || !strings.Contains(strings.Join(o[0].Flags, ","), "output_application_unproven") {
					t.Fatal(o)
				}
			} else {
				want := ledger.ErrCurrentBaselineInput
				if fault == "limit" {
					want = ledger.ErrCurrentBaselineLimit
				}
				if !errors.Is(err, want) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCurrentAccountBaselineOtherRouteReceiptValidation(t *testing.T) {
	for _, fault := range []string{"valid", "unregistered", "binding", "account", "env", "gateway", "protection"} {
		t.Run(fault, func(t *testing.T) {
			s := fixtureSources(t, 0)
			b := ledger.LedgerStreamBinding{Environment: "test", AccountID: s.Scope.AccountID, BrokerID: "huaxin", GatewayID: "old", Role: "dlq", SourceID: "synthetic", ServerRunID: strings.Repeat("b", 40)}
			key, _ := b.Stream()
			h := &ledger.CurrentBaselineSourceHealth{ReceiptTrackingAvailable: true, Receipts: []ledger.CurrentBaselineReceiptObservation{{Stream: key, Role: "dlq", Found: true, BindingMatched: true, OtherRoute: true, Binding: &b}}}
			s.SourceHealth = h
			switch fault {
			case "unregistered":
				h.Receipts = nil
			case "binding":
				h.Receipts[0].BindingMatched = false
			case "account":
				b.AccountID = "other"
			case "env":
				b.Environment = "production"
			case "gateway":
				b.GatewayID = "another"
			case "protection":
				h.ReceiptTrackingAvailable = false
			}
			r := ledger.CurrentBaselineUnarchivedOutput{Stream: key, Role: "dlq", EntryID: "100-0", Body: []byte{0xff, 0},
				Receipt: ledger.CurrentBaselineReceiptReference{AttemptID: "attempt", BatchSequence: "1", Outcome: "read_failed", ReceivedAt: fixtureStart}}
			r.Receipt.BodyBytes, r.Receipt.BodySHA256 = len(r.Body), digest(r.Body)
			s.TradeCommands = &ledger.CurrentBaselineCommandSources{UnarchivedOutputs: []ledger.CurrentBaselineUnarchivedOutput{r}}
			c, err := Assemble(s, "other", fixtureStart)
			if fault == "valid" {
				if err != nil || len(unarchivedObservations(t, c)) != 1 {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ledger.ErrCurrentBaselineInput) {
				t.Fatal("untrusted other-route scope accepted", err)
			}
		})
	}
}
