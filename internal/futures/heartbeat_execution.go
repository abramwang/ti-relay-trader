package futures

import "encoding/json"

// The existing OC runtime name now also carries execution-only evidence.
// Never infer this contract from absent legacy fields or from ready=true.
func (a HeartbeatAssessment) relayExecution() bool { return a.AuthorizationOwner == "relay" }

func (a *HeartbeatAssessment) decodeRelayExecution(raw rawObject, h Heartbeat) error {
	if textField(raw, "authorization_owner") != "relay" || h.Operations == nil || h.Operations.QueryReason == "query_window_closed" {
		return ErrQueryPublishGate
	}
	for _, key := range []string{"assessment_id", "expires_at", "permission_profile", "symbol", "exchange"} {
		if _, exists := raw[key]; exists {
			return ErrQueryPublishGate
		}
	}
	l, err := shape(raw["process_lifecycle"], []string{"mode", "process_duration_seconds"}, nil)
	if err != nil || textField(l, "mode") != "resident_execution.v1" {
		return ErrQueryPublishGate
	}
	n, err := nullableInteger(l["process_duration_seconds"])
	if err != nil || n == nil || *n < 0 || *n > 86400 {
		return ErrQueryPublishGate
	}
	// OC's historical quote check is diagnostic, not a Relay prerequisite.
	if b, exists := raw["per_command_native_validation"]; exists && !literal(b, "true") && !literal(b, "false") {
		return ErrQueryPublishGate
	}
	if b, exists := raw["constraint_symbol"]; exists {
		if json.Unmarshal(b, &a.ConstraintSymbol) != nil || literal(b, "null") ||
			(a.ConstraintSymbol != "" && !native(a.ConstraintSymbol, 80, false)) {
			return ErrQueryPublishGate
		}
	}
	a.AuthorizationOwner, a.ResidentDurationSeconds = "relay", *n
	if err := a.decodeResidentDiagnostics(raw, h); err != nil {
		return err
	}
	if _, present := raw["trade_preparation_pending"]; !present {
		// OC can publish a fault after its journal becomes unreadable. This
		// exact diagnostic shape carries no snapshot or execution-state claim.
		keys := []string{"authorization_owner", "per_command_native_validation", "process_lifecycle", "query_execution", "runtime_blocked_reason"}
		if len(raw) != len(keys) {
			return ErrQueryPublishGate
		}
		for _, key := range keys {
			if _, present := raw[key]; !present {
				return ErrQueryPublishGate
			}
		}
		if h.State != "DEGRADED" || h.StateText != "recovery_blocked" || a.RuntimeBlockedReason == "" ||
			a.TransportRecoveryClear || h.BrokerReady || h.SettlementConfirmed || h.OrderSnapshotReady ||
			h.AcceptingTradeCommands || h.AcceptingCancelCommands || h.Operations.AcceptingQueryCommands ||
			h.Operations.QueryReason != "recovery_blocked" || h.Operations.SubmitReason != "recovery_blocked" || h.Operations.CancelReason != "recovery_blocked" ||
			!literal(raw["per_command_native_validation"], "false") {
			return ErrQueryPublishGate
		}
		a.callbackCountsUnavailable, a.minimalBlockedDiagnostics = true, true
		return nil
	}
	for key, dst := range map[string]*bool{"trade_preparation_pending": &a.TradePreparationPending, "trade_response_pending": &a.TradeResponsePending} {
		if !literal(raw[key], "true") && !literal(raw[key], "false") {
			return ErrQueryPublishGate
		}
		*dst = literal(raw[key], "true")
	}
	return nil
}
