package accountbaseline

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"ti-relay-trader/internal/ledger"
)

type UnarchivedOutputObservation struct {
	RecordID             string                                 `json:"record_id"`
	Source               string                                 `json:"source"`
	Evidence             ledger.CurrentBaselineUnarchivedOutput `json:"evidence"`
	ObservationOnly      bool                                   `json:"observation_only"`
	QuantityAdditive     bool                                   `json:"quantity_additive"`
	ExecutionVerified    bool                                   `json:"execution_verified"`
	ClosesResponsibility bool                                   `json:"closes_responsibility"`
	Flags                []string                               `json:"flags"`
}

func appendUnarchivedOutputs(c *ledger.CurrentBaselineCandidate, src *ledger.CurrentBaselineCommandSources, budget *int) error {
	if src == nil || src.UnarchivedOutputs == nil {
		return nil
	}
	if len(c.Resources["commands"])+len(src.UnarchivedOutputs) > 100000 {
		return ledger.ErrCurrentBaselineLimit
	}
	seen := map[string]bool{}
	for _, r := range src.UnarchivedOutputs {
		ref := r.Receipt
		_, _, physical := physicalID(r.EntryID)
		env := c.Scope.Environment
		if env == "production" {
			env = "prod"
		}
		currentStream := fmt.Sprintf("relay:%s:v1:%s:%s:%s", env, c.Scope.BrokerID, c.Scope.GatewayID, r.Role)
		if (r.Role != "reply" && r.Role != "event" && r.Role != "dlq") ||
			(r.Stream != currentStream && !otherOutputReceiptMatches(c, r.Stream, r.Role)) {
			return ledger.ErrCurrentBaselineInput
		}
		sequence, err := strconv.ParseInt(ref.BatchSequence, 10, 64)
		if err != nil || sequence <= 0 || strconv.FormatInt(sequence, 10) != ref.BatchSequence {
			return ledger.ErrCurrentBaselineInput
		}
		if !physical || ref.AttemptID == "" || ref.Ordinal < 0 || ref.BodyBytes != len(r.Body) || ref.BodySHA256 != digest(r.Body) ||
			ref.ReceivedAt.IsZero() || ref.ReceivedAt.After(c.CompletedAt) {
			return ledger.ErrCurrentBaselineInput
		}
		switch ref.Outcome {
		case "applied", "read_failed", "application_failed":
		default:
			return ledger.ErrCurrentBaselineInput
		}
		// Observation identity includes the attempt, not a synthetic business ID.
		key := rowKey("unarchived-output", r.Stream, ref.AttemptID, strconv.Itoa(ref.Ordinal))
		if seen[key] {
			return ledger.ErrCurrentBaselineInput
		}
		seen[key] = true
		o := UnarchivedOutputObservation{RecordID: key, Source: "durable_output_without_archive", Evidence: r, ObservationOnly: true, Flags: []string{"output_archive_missing", "output_business_effects_unverified"}}
		if r.Stream != currentStream {
			o.Flags = append(o.Flags, "output_other_registered_route")
		}
		if ref.Outcome != "applied" {
			o.Flags = append(o.Flags, "output_application_unproven")
		}
		raw, err := json.Marshal(o)
		if err != nil {
			return err
		}
		*budget += len(r.Body) + len(raw)
		if *budget > 64<<20 {
			return ledger.ErrCurrentBaselineLimit
		}
		c.Resources["commands"] = append(c.Resources["commands"], ledger.CurrentBaselineRecord{Key: key, Document: raw})
	}
	if len(src.UnarchivedOutputs) > 0 {
		c.Limitations = append(c.Limitations, ledger.CurrentBaselineLimitation{Code: "retained_outputs_without_archive", Resource: "commands", RecordIDs: []string{}, Detail: "Original receipt bytes are retained separately, including failed application and malformed/non-UTF8 input. No archive, order or successful query is fabricated."})
	}
	sort.Slice(c.Resources["commands"], func(i, j int) bool { return c.Resources["commands"][i].Key < c.Resources["commands"][j].Key })
	return nil
}

func otherOutputReceiptMatches(c *ledger.CurrentBaselineCandidate, stream, role string) bool {
	if c.SourceHealth == nil || !c.SourceHealth.ReceiptTrackingAvailable {
		return false
	}
	for _, r := range c.SourceHealth.Receipts {
		if !r.OtherRoute || !r.Found || !r.BindingMatched || r.Binding == nil || r.Stream != stream || r.Role != role {
			continue
		}
		b := r.Binding
		key, err := b.Stream()
		return err == nil && key == stream && b.Role == role && b.Environment == c.Scope.Environment &&
			b.AccountID == c.Scope.AccountID && b.BrokerID == c.Scope.BrokerID && b.GatewayID != c.Scope.GatewayID
	}
	return false
}
