package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AccountLifecycleEvent records an observed decision, not an executable permission.
// EffectiveTime is optional: a date-only source must not become a midnight timestamp.
type AccountLifecycleEvent struct {
	Environment   string     `json:"environment"`
	EventID       string     `json:"event_id"`
	AccountID     string     `json:"account_id"`
	EffectiveDate string     `json:"effective_date"`
	EffectiveTime *string    `json:"effective_time"`
	Action        string     `json:"action"`
	Reason        string     `json:"reason"`
	EvidenceRef   string     `json:"evidence_ref"`
	RecordedBy    string     `json:"recorded_by"`
	RecordedAt    *time.Time `json:"recorded_at,omitempty"`
}

var ErrLifecycleConflict = errors.New("account lifecycle event identity conflicts with existing evidence")

func (e AccountLifecycleEvent) Validate() error {
	if e.Environment != "production" && e.Environment != "test" {
		return errors.New("invalid lifecycle environment")
	}
	for name, value := range map[string]string{"event_id": e.EventID, "account_id": e.AccountID, "reason": e.Reason, "evidence_ref": e.EvidenceRef, "recorded_by": e.RecordedBy} {
		if value == "" || strings.TrimSpace(value) != value || len(value) > 2048 {
			return fmt.Errorf("invalid lifecycle %s", name)
		}
	}
	d, err := time.Parse("2006-01-02", e.EffectiveDate)
	if err != nil || d.Format("2006-01-02") != e.EffectiveDate {
		return errors.New("lifecycle effective_date must be YYYY-MM-DD")
	}
	if e.EffectiveTime != nil {
		layout := "15:04"
		if len(*e.EffectiveTime) == 8 {
			layout = "15:04:05"
		}
		t, err := time.Parse(layout, *e.EffectiveTime)
		if err != nil || t.Format(layout) != *e.EffectiveTime {
			return errors.New("lifecycle effective_time must be HH:MM or HH:MM:SS (Asia/Shanghai), or null")
		}
	}
	switch e.Action {
	case "account_disabled", "account_enabled", "trading_paused", "trading_resumed":
	default:
		return errors.New("invalid lifecycle action")
	}
	return nil
}

func (r *Repository) RecordAccountLifecycleEvent(ctx context.Context, e AccountLifecycleEvent) error {
	if err := e.Validate(); err != nil {
		return err
	}
	// Same identity/content is idempotent; different content cannot overwrite history.
	result, err := r.exec.ExecContext(ctx, `INSERT INTO account_lifecycle_events
 (environment,event_id,account_id,effective_date,effective_time,action,reason,evidence_ref,recorded_by,recorded_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
 ON CONFLICT (environment,event_id) DO UPDATE SET event_id=account_lifecycle_events.event_id
 WHERE account_lifecycle_events.account_id=EXCLUDED.account_id
 AND account_lifecycle_events.effective_date=EXCLUDED.effective_date
 AND account_lifecycle_events.effective_time IS NOT DISTINCT FROM EXCLUDED.effective_time
 AND account_lifecycle_events.action=EXCLUDED.action
 AND account_lifecycle_events.reason=EXCLUDED.reason
 AND account_lifecycle_events.evidence_ref=EXCLUDED.evidence_ref
 AND account_lifecycle_events.recorded_by=EXCLUDED.recorded_by`,
		e.Environment, e.EventID, e.AccountID, e.EffectiveDate, e.EffectiveTime, e.Action, e.Reason, e.EvidenceRef, e.RecordedBy, r.now())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLifecycleConflict
	}
	return nil
}

func (r *Repository) ListAccountLifecycleEvents(ctx context.Context, environment, account string) ([]AccountLifecycleEvent, error) {
	q, err := r.queryer()
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT environment,event_id,account_id,effective_date::text,effective_time,action,reason,evidence_ref,recorded_by,recorded_at
 FROM account_lifecycle_events WHERE environment=$1 AND account_id=$2
 ORDER BY effective_date,effective_time NULLS FIRST,recorded_at,event_id`, environment, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AccountLifecycleEvent{}
	for rows.Next() {
		var e AccountLifecycleEvent
		if err := rows.Scan(&e.Environment, &e.EventID, &e.AccountID, &e.EffectiveDate, &e.EffectiveTime, &e.Action, &e.Reason, &e.EvidenceRef, &e.RecordedBy, &e.RecordedAt); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}
