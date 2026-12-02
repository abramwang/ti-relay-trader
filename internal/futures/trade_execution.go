package futures

import (
	"encoding/json"
	"time"

	"ti-relay-trader/internal/timeutil"
)

func (a TestTradeApproval) executionActionAllowed(action string) bool {
	if !a.relayExecution() || a.ExecutionPermission == nil {
		return false
	}
	return action == "order.submit" && a.ExecutionPermission.Submit || action == "order.cancel" && a.ExecutionPermission.Cancel
}

// The original assessment defaults must not become another account's policy.
func legacyAssessmentAccount(scope CommandScope) bool {
	return scope.Route.Env == "test" && scope.Route.BrokerID == "ctp_4900" && scope.Route.AccountID == "300052141" &&
		scope.NativeBrokerID == "4900" && scope.UserID == "300052141" && scope.InvestorID == "300052141"
}

// Relay's configured TEST day policy: explicit markets or legacy assessment.
// This is not a holiday calendar or an OC authorization window.
func relayExecutionTradeGate(route QueryRoute, target TestQueryTarget, a TestTradeApproval, h Heartbeat, now time.Time) (time.Time, error) {
	bad := func() (time.Time, error) { return time.Time{}, ErrQueryPublishGate }
	s := h.Assessment
	if _, err := (HeartbeatInspectionRequest{Route: route, After: "0-0", Limit: 1}).Stream(); err != nil || s == nil || !s.relayExecution() {
		return bad()
	}
	if a.MarketPolicy == nil && (route.BrokerID != "ctp_4900" || route.AccountID != "300052141") {
		return bad()
	}
	action := "order.submit"
	if a.CancelReceiptID > 0 {
		action = "order.cancel"
	}
	if !a.executionActionAllowed(action) {
		return bad()
	}
	local := now.In(timeutil.Location())
	if a.MarketPolicy != nil {
		if a.MarketPolicy.ManualTest && !manualTestRoute(route) {
			return bad()
		}
		end, open := a.MarketPolicy.sessionEnd(local)
		if !open || (!a.MarketPolicy.ManualTest && local.Format("20060102") != target.TradeDate) {
			return bad()
		}
		return end, nil
	}
	if a.CFFEX != nil {
		end, open := cffexIndexSessionEnd(local)
		if a.CFFEX.validate() != nil || !open || local.Format("20060102") != target.TradeDate {
			return bad()
		}
		return end, nil
	}
	segment := assessmentDaySegment(local)
	if local.Format("20060102") != target.TradeDate || segment == 0 {
		return bad()
	}
	endMinute := []int{615, 690, 900}[segment-1]
	return time.Date(local.Year(), local.Month(), local.Day(), endMinute/60, endMinute%60, 0, 0, local.Location()), nil
}

func relayExecutionCommandDeadline(raw []byte, a TestTradeApproval, now time.Time) (time.Time, error) {
	var command struct {
		Action string `json:"action"`
		SentAt string `json:"sent_at"`
	}
	if json.Unmarshal(raw, &command) != nil || commandDigest(raw) != a.CommandSHA256 || !a.executionActionAllowed(command.Action) {
		return time.Time{}, ErrQueryPublishGate
	}
	sent, err := time.Parse(time.RFC3339Nano, command.SentAt)
	if err != nil || sent.After(now) || !now.Before(sent.Add(5*time.Second)) {
		return time.Time{}, ErrQueryPublishGate
	}
	return sent.Add(5 * time.Second), nil
}
