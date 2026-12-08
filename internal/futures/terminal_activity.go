package futures

import (
	"context"
	"database/sql"
	"time"
)

// These are unique Relay publications, not SDK calls or exchange acceptances.
// Counts span sessions within a broker TradingDay and never depend on UI pages.
type TerminalActivity struct {
	Scope              string                    `json:"scope"`
	TradeDate          string                    `json:"trade_date,omitempty"`
	DaySource          string                    `json:"day_source,omitempty"`
	SubmitCount        *int64                    `json:"submit_count"`
	CancelCount        *int64                    `json:"cancel_count"`
	PublicationUnknown *int64                    `json:"publication_unknown"`
	ObservedAt         time.Time                 `json:"observed_at"`
	Error              string                    `json:"error,omitempty"`
	CloseRepetition    *CloseRepetitionActivity  `json:"close_repetition"`
	CancelRepetition   *CancelRepetitionActivity `json:"cancel_repetition"`
}

func (r *TerminalReader) activity(ctx context.Context, a TerminalAccountConfig, h *AdvertisedHeartbeat) *TerminalActivity {
	v := &TerminalActivity{Scope: "relay_published_commands", ObservedAt: time.Now(), Error: "activity_store_unavailable"}
	if h != nil && h.TradeDate != nil && validDay(*h.TradeDate) {
		v.TradeDate, v.DaySource = *h.TradeDate, "heartbeat"
	}
	if r.db == nil || a.Scope.validate() != nil || a.SourceID == "" {
		return v
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return v
	}
	defer tx.Rollback()
	key := string(commandRouteBytes(a.Scope.Route))
	if v.TradeDate == "" {
		// Disconnected terminals retain the last known statistics, explicitly
		// dated, rather than inventing a current broker day from wall time.
		err = tx.QueryRowContext(ctx, `SELECT p.target_json->'target'->>'trade_date'
			FROM futures_test_trade_publications p JOIN futures_commands c USING(command_id)
			WHERE c.route_key=$1 AND p.target_json->'target'->>'source_id'=$2
			ORDER BY p.command_id DESC LIMIT 1`, key, a.SourceID).Scan(&v.TradeDate)
		if err == sql.ErrNoRows {
			v.Error = "trading_day_unknown"
			return v
		}
		if err != nil || !validDay(v.TradeDate) {
			return v
		}
		v.DaySource = "last_publication"
	}
	var submit, cancel, unknown int64
	err = tx.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE p.state='published' AND p.action='order.submit'),
		count(*) FILTER (WHERE p.state='published' AND p.action='order.cancel'),
		count(*) FILTER (WHERE p.state='attempted')
		FROM futures_test_trade_publications p JOIN futures_commands c USING(command_id)
		WHERE c.route_key=$1 AND c.stream_suffix='cmd.trade'
		AND p.target_json->'target'->>'source_id'=$2
		AND p.target_json->'target'->>'trade_date'=$3`, key, a.SourceID, v.TradeDate).Scan(&submit, &cancel, &unknown)
	if err != nil {
		return v
	}
	closeActivity, err := readCloseRepetition(ctx, tx, a, v.TradeDate)
	if err != nil {
		return v
	}
	cancelActivity, err := readCancelRepetition(ctx, tx, a, v.TradeDate)
	if err != nil {
		cancelActivity = &CancelRepetitionActivity{Error: "cancel_repetition_unavailable"}
	}
	if tx.Commit() != nil {
		return v
	}
	v.CloseRepetition = closeActivity
	v.CancelRepetition = cancelActivity
	v.SubmitCount, v.CancelCount, v.PublicationUnknown = &submit, &cancel, &unknown
	v.Error = ""
	return v
}
