package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// The original snapshot cohort and the performance subset are different
// selections. Never replace a snapshot scope with the performance job digest.
type PerformancePlanQuery struct {
	TradeDate, OpenRunID, CaptureRunID, CloseRunID string
	OpenScope, CaptureScope, CloseScope            string
	SnapshotIDs                                    []string
	Targets                                        []BrokerCloseRoute
}

type PerformancePlan struct {
	OpenIDs    []string             `json:"open_account_ids"`
	CaptureIDs []string             `json:"captured_account_ids"`
	CloseIDs   []string             `json:"valued_account_ids"`
	Rows       []PerformancePlanRow `json:"accounts"`
}

type PerformancePlanRow struct {
	AccountID        string             `json:"account_id"`
	Status           string             `json:"status"`
	Reason           string             `json:"reason,omitempty"`
	Inputs           *PerformanceInputs `json:"inputs,omitempty"`
	CostRows         int                `json:"cost_rows"`
	NAVVersions      int                `json:"nav_versions"`
	NAVPK            int64              `json:"performance_nav_pk,omitempty"`
	Version          int                `json:"version,omitempty"`
	NAVStatus        string             `json:"nav_status,omitempty"`
	Formula          string             `json:"formula_version,omitempty"`
	ReconciliationID string             `json:"reconciliation_id,omitempty"`
	RecordedPreview  string             `json:"recorded_preview_sha256,omitempty"`
}

// Validate the batch before projecting it onto any single account. A failed
// sibling is allowed; an inconsistent or incomplete account list is not.
func (q PerformancePlanQuery) snapshotIDs(ctx context.Context, tx *sql.Tx, kind, id, scope string) ([]string, error) {
	key := kind + "_snapshot"
	if kind == "close" {
		key = "settlement_snapshot"
	}
	report, err := loadBaselineJob(ctx, tx, q.TradeDate, key, id, scope)
	if err != nil {
		return nil, err
	}
	result, complete := report.Open.Result, report.Open.OK
	switch kind {
	case "broker_close":
		result, complete = report.Capture.Result, report.Capture.OK
	case "close":
		if report.CaptureRunID != q.CaptureRunID {
			return nil, ErrJobRunScopeConflict
		}
		result, complete = report.Settlement.Result, report.Settlement.OK
	}
	slices.Sort(report.Selected)
	if !slices.Equal(report.Selected, q.SnapshotIDs) || result.RunID != id || len(result.Errors) != 0 ||
		!result.validScopedPublication(q.TradeDate, kind) || len(result.Accounts) != len(q.SnapshotIDs) {
		return nil, ErrJobRunScopeConflict
	}
	written := []string{}
	total := 0
	for i, row := range result.Accounts {
		if row.AccountID != q.SnapshotIDs[i] || row.AssetWritten != (len(row.Errors) == 0) {
			return nil, ErrJobRunScopeConflict
		}
		if row.AssetWritten {
			if row.Count == nil || row.Written == nil || *row.Count < 0 || *row.Count != *row.Written {
				return nil, ErrJobRunScopeConflict
			}
			written = append(written, row.AccountID)
			total += *row.Written
		} else if row.Count != nil || row.Written != nil {
			return nil, ErrJobRunScopeConflict
		}
	}
	failures := len(q.SnapshotIDs) - len(written)
	if report.Published == nil || !slices.Equal(written, report.Published) ||
		result.AssetSnapshots == nil || *result.AssetSnapshots != len(written) ||
		result.PositionSnapshots == nil || *result.PositionSnapshots != total ||
		result.AccountErrors == nil || *result.AccountErrors != failures ||
		(result.Status == "completed") != complete || complete != (failures == 0) {
		return nil, ErrJobRunScopeConflict
	}
	return written, nil
}

// InspectPerformancePlan performs no calculation or publication. The caller
// supplies a profile-verified, read-only transaction shared by all targets.
func (repo *Repository) InspectPerformancePlan(ctx context.Context, q PerformancePlanQuery) (PerformancePlan, error) {
	var plan PerformancePlan
	tx, ok := repo.exec.(*sql.Tx)
	day, err := normalizeTradeDate(q.TradeDate)
	if !ok || err != nil || day == "" || day != q.TradeDate || len(q.Targets) == 0 ||
		!slices.IsSorted(q.SnapshotIDs) || !validHandoffToken(q.OpenScope) || !validHandoffToken(q.CaptureScope) ||
		!validHandoffToken(q.CloseScope) || !validBaselineText(q.OpenRunID) || !validBaselineText(q.CaptureRunID) ||
		!validBaselineText(q.CloseRunID) || q.OpenRunID == q.CaptureRunID || q.OpenRunID == q.CloseRunID || q.CaptureRunID == q.CloseRunID {
		return plan, ErrInvalidLedgerInput
	}
	if plan.OpenIDs, err = q.snapshotIDs(ctx, tx, "open", q.OpenRunID, q.OpenScope); err != nil {
		return PerformancePlan{}, err
	}
	if plan.CaptureIDs, err = q.snapshotIDs(ctx, tx, "broker_close", q.CaptureRunID, q.CaptureScope); err != nil {
		return PerformancePlan{}, err
	}
	if plan.CloseIDs, err = q.snapshotIDs(ctx, tx, "close", q.CloseRunID, q.CloseScope); err != nil {
		return PerformancePlan{}, err
	}
	for _, id := range plan.CloseIDs {
		if !slices.Contains(plan.CaptureIDs, id) {
			return PerformancePlan{}, ErrJobRunScopeConflict
		}
	}
	for i, route := range q.Targets {
		if !route.valid() || !slices.Contains(q.SnapshotIDs, route.AccountID) ||
			(i > 0 && q.Targets[i-1].AccountID >= route.AccountID) {
			return PerformancePlan{}, ErrInvalidLedgerInput
		}
		row, err := repo.planPerformanceAccount(ctx, tx, q, plan, route)
		if err != nil {
			return PerformancePlan{}, err
		}
		plan.Rows = append(plan.Rows, row)
	}
	return plan, nil
}

func (repo *Repository) planPerformanceAccount(ctx context.Context, tx *sql.Tx, q PerformancePlanQuery, plan PerformancePlan, a BrokerCloseRoute) (PerformancePlanRow, error) {
	id := a.AccountID
	row := PerformancePlanRow{AccountID: id, Status: "review_required"}
	// Count all versions too: missing current flags must not look like a first publication.
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM performance_nav_versions WHERE account_id=$1 AND trade_date=$2::date",
		id, q.TradeDate).Scan(&row.NAVVersions); err != nil {
		return row, err
	}
	navs, err := repo.ListPerformanceNAVs(ctx, id, q.TradeDate, q.TradeDate)
	if err != nil {
		return row, err
	}
	pairs, err := repo.ListNAVReconciliations(ctx, id, q.TradeDate, q.TradeDate)
	if err != nil {
		return row, err
	}
	costs, err := repo.ListPositionCostStates(ctx, PositionCostStateQuery{AccountID: id, TradeDate: q.TradeDate})
	if err != nil {
		return row, err
	}
	row.CostRows = len(costs)
	if len(navs) == 1 {
		n := navs[0]
		row.NAVPK, row.Version, row.Formula, row.NAVStatus = n.PerformanceNAVPK, n.Version, n.FormulaVersion, n.Status
	}
	if len(pairs) == 1 {
		row.ReconciliationID = pairs[0].ReconciliationID
	}
	switch {
	case !slices.Contains(plan.OpenIDs, id):
		row.Reason = "open_not_published"
	case !slices.Contains(plan.CaptureIDs, id):
		row.Reason = "capture_not_published"
	case !slices.Contains(plan.CloseIDs, id):
		row.Reason = "close_not_published"
	}
	if row.Reason != "" {
		return row, nil
	}
	inputs, err := repo.inspectPerformanceInputs(ctx, PositionBaselineQuery{
		Environment: "production", AccountID: id, BrokerID: a.BrokerID, GatewayID: a.GatewayID,
		TradeDate: q.TradeDate, SnapshotType: "close", Limit: 1,
		Group: &PositionBaselineGroup{Route: a, CaptureScope: q.CaptureScope, CloseScope: q.CloseScope},
	}, q.OpenScope)
	if errors.Is(err, ErrPerformanceInputs) || errors.Is(err, ErrPositionBaselineTooLarge) {
		row.Reason = "snapshot_evidence_unverified"
		return row, nil
	}
	if err != nil {
		return row, err
	}
	if inputs.OpenRunID != q.OpenRunID || inputs.CaptureRunID != q.CaptureRunID || inputs.CloseRunID != q.CloseRunID {
		return row, ErrJobRunScopeConflict
	}
	row.Inputs = &inputs
	if row.NAVVersions == 0 && len(pairs) == 0 && len(navs) == 0 {
		if len(costs) == 0 {
			row.Status = "preview_candidate"
		} else {
			row.Reason = "cost_without_nav"
		}
		return row, nil
	}
	if row.NAVVersions != 1 || len(navs) != 1 || len(pairs) != 1 || row.Version != 1 ||
		row.NAVStatus != "provisional" || navs[0].Source != "relay.economic_nav.grouped" {
		row.Reason = "existing_version_review"
		return row, nil
	}
	pair := pairs[0]
	digest, _ := pair.Details["grouped_preview_sha256"].(string)
	raw, err := json.Marshal(costs)
	if err != nil {
		return row, err
	}
	saved, err := json.Marshal(pair.Details["grouped_inputs"])
	if err != nil {
		return row, err
	}
	var original PerformanceInputs
	if row.NAVPK <= 0 || row.Formula == "" || pair.PerformanceNAVPK != row.NAVPK || pair.ReconciliationID == "" ||
		pair.ObservedTradeDate != q.TradeDate || pair.ProvisionalCloseNAV != navs[0].CloseEconomicNAV ||
		pair.ReviewedBy != "" || !pair.ReviewedAt.IsZero() || !validHandoffToken(digest) ||
		json.Unmarshal(saved, &original) != nil || inputs != original || pair.Details["grouped_cost_sha256"] != baselineHash(raw) {
		row.Reason = "publication_evidence_mismatch"
		return row, nil
	}
	row.Status, row.RecordedPreview = "existing_grouped", digest
	return row, nil
}
