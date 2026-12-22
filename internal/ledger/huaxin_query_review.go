package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
)

// A historical PG observation, not a current account baseline. In particular,
// matching page headers cannot establish broker completeness or Redis continuity.
type HuaxinArchiveReview struct {
	ReservationsPresent      bool                     `json:"reservations_table_present"`
	CheckpointErrors         int64                    `json:"checkpoint_error_count"`
	CheckpointErrorEntry     string                   `json:"checkpoint_error_entry,omitempty"`
	RevisionEpochPresent     bool                     `json:"revision_epoch_present"`
	CommandTrackingInstalled bool                     `json:"command_tracking_installed"`
	Account                  string                   `json:"account_id"`
	TradeDate                string                   `json:"trade_date"`
	ReplyStream              string                   `json:"reply_stream"`
	Cursor                   string                   `json:"checkpoint,omitempty"`
	CursorProblem            string                   `json:"checkpoint_problem,omitempty"`
	Queries                  []HuaxinQueryObservation `json:"queries"`
	IndexedSameLogin         bool                     `json:"indexed_same_login"`
}

type HuaxinQueryObservation struct {
	Action     string `json:"action"`
	Origin     string `json:"origin_message_id,omitempty"`
	Pages      int    `json:"logical_pages"`
	Replays    int    `json:"replayed_pages"`
	LastEntry  string `json:"last_physical_entry,omitempty"`
	Session    string `json:"counter_session_id,omitempty"`
	Generation int64  `json:"connection_generation,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

// Legacy ledgers can be inspected before installing the registration schema.
// Never manufacture a ProfileReview or issue any form of writer binding.
func ReviewHuaxinQueries(ctx context.Context, db *sql.DB, expected, account, prefix, date string) (HuaxinArchiveReview, error) {
	start, err := time.ParseInLocation(time.DateOnly, date, timeutil.Location())
	out := HuaxinArchiveReview{Account: account, TradeDate: date, ReplyStream: prefix + ":reply"}
	parts := strings.Split(prefix, ":")
	if err != nil || start.Year() < 1 || !validBaselineText(expected) || !validBaselineText(account) ||
		len(parts) != 5 || parts[0] != "relay" || (parts[1] != "prod" && parts[1] != "test") ||
		parts[2] != "v1" || parts[3] != "huaxin" || !validBaselineText(parts[4]) {
		return out, ErrLedgerCaptureBinding
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var bound, epochTable bool
	err = tx.QueryRowContext(ctx, `SELECT current_database()::text=$1 AND NOT pg_is_in_recovery()
		AND current_setting('transaction_read_only')::boolean, to_regclass('account_baseline_revision_epoch') IS NOT NULL,
		to_regclass('securities_reservations') IS NOT NULL`, expected).Scan(&bound, &epochTable, &out.ReservationsPresent)
	if err != nil || !bound {
		return out, ErrLedgerCaptureBinding
	}
	if epochTable {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_baseline_revision_epoch WHERE singleton AND epoch::text<>'')`).Scan(&out.RevisionEpochPresent)
		if err != nil {
			return out, err
		}
	}
	out.CommandTrackingInstalled, err = securitiesCommandTracking(ctx, tx)
	if err != nil {
		return out, err
	}
	cp, err := NewRepository(tx).GetStreamCheckpoint(ctx, out.ReplyStream)
	switch {
	case errors.Is(err, ErrStreamCheckpointNotFound):
		out.CursorProblem = "checkpoint_missing"
	case err != nil:
		return out, err
	default:
		out.Cursor = cp.LastStreamID
		out.CheckpointErrors = cp.ErrorCount
		if id, ok := cp.Metadata["last_error_stream_id"].(string); ok {
			if _, e := CompareCurrentBaselineStreamIDs(id, "0"); e == nil {
				out.CheckpointErrorEntry = id
			}
		}
		var anchored bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM raw_stream_messages
   WHERE stream_key=$1 AND stream_id=$2 AND stream_role='reply' AND direction='out' AND parse_error IS NULL)`, out.ReplyStream, out.Cursor).Scan(&anchored)
		if err != nil {
			return out, err
		}
		if cp.Role != "reply" || !anchored {
			out.CursorProblem = "checkpoint_unanchored"
		} else if cp.LastError != "" || cp.Metadata["active_error"] != nil {
			out.CursorProblem = "checkpoint_error_marker"
		}
	}
	out.IndexedSameLogin = true
	for _, action := range []string{"account.asset.query", "account.positions.query", "order.list.query", "fill.list.query"} {
		q := HuaxinQueryObservation{Action: action}
		if err := reviewHuaxinQuery(ctx, tx, &q, account, prefix, start); err != nil {
			return out, err
		}
		if q.Problem != "" || len(out.Queries) > 0 && (out.Queries[0].Session != q.Session || out.Queries[0].Generation != q.Generation) {
			out.IndexedSameLogin = false
		}
		if q.LastEntry != "" && out.CursorProblem == "" {
			if cmp, e := CompareCurrentBaselineStreamIDs(out.Cursor, q.LastEntry); e != nil || cmp < 0 {
				out.CursorProblem = "checkpoint_behind_or_invalid"
			}
		}
		out.Queries = append(out.Queries, q)
	}
	return out, nil
}

// Select by original command stream order, not last successful reply or
// replay arrival. A later failed or unverified request remains visible.
func reviewHuaxinQuery(ctx context.Context, tx *sql.Tx, q *HuaxinQueryObservation, account, prefix string, start time.Time) error {
	var matched bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(origin_message_id,''),
  COALESCE(direction='in' AND stream_role='cmd.query' AND message_type='command'
   AND account_id=$2 AND action=$3 AND parse_error IS NULL AND body->>'message_id'=origin_message_id
   AND body->>'action'=action AND body#>>'{payload,account_id}'=account_id AND body->>'request_id'=request_id,false)
  FROM raw_stream_messages WHERE stream_key=$1 AND (account_id=$2 OR body#>>'{payload,account_id}'=$2)
   AND (action=$3 OR body->>'action'=$3) AND received_at >= $4 AND received_at < $5
  ORDER BY split_part(stream_id,'-',1)::numeric DESC,split_part(stream_id,'-',2)::numeric DESC LIMIT 1`,
		prefix+":cmd.query", account, q.Action, start, start.AddDate(0, 0, 1)).Scan(&q.Origin, &matched)
	if errors.Is(err, sql.ErrNoRows) {
		q.Problem = "command_missing"
		return nil
	}
	if err != nil {
		return err
	}
	if !matched || !validBaselineText(q.Origin) {
		q.Problem = "command_unverified"
		return nil
	}

	stream := prefix + ":reply"
	var count int
	var size int64
	// Count physical observations under this archived origin, including
	// retransmissions and rows excluded by the status reader.
	err = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(octet_length(body_text)),0),
  COALESCE(bool_and(COALESCE(direction='out' AND stream_role='reply' AND message_type='reply'
    AND account_id=$3 AND action=$4 AND origin_message_id=$2 AND body->>'origin_message_id'=$2
    AND body->>'status'=status AND parse_error IS NULL AND body=body_text::jsonb,false)),false)
  FROM raw_stream_messages WHERE stream_key=$1 AND origin_message_id=$2`,
		stream, q.Origin, account, q.Action).Scan(&count, &size, &matched)
	if err != nil {
		return err
	}
	switch {
	case count == 0:
		q.Problem = "reply_missing"
		return nil
	case count > currentBaselineMaxRows || size > currentBaselineMaxBytes:
		return ErrCurrentBaselineLimit
	case !matched:
		q.Problem = "reply_archive_unverified"
		return nil
	}
	err = tx.QueryRowContext(ctx, `SELECT stream_id FROM raw_stream_messages WHERE stream_key=$1 AND origin_message_id=$2
  ORDER BY split_part(stream_id,'-',1)::numeric DESC,split_part(stream_id,'-',2)::numeric DESC LIMIT 1`, stream, q.Origin).Scan(&q.LastEntry)
	if err != nil {
		return err
	}
	var pages []HuaxinQueryPage
	status, err := NewRepository(tx).readCommandStatus(ctx, q.Origin, &pages)
	if err != nil {
		return err
	}
	q.Pages, q.Replays = status.ReplyCount, status.ReplayedPages
	switch {
	case status.QueryPageProblem != "":
		q.Problem = status.QueryPageProblem
	case status.Action != q.Action || status.AccountID != account || q.Pages+q.Replays != count:
		q.Problem = "reply_scope_mismatch"
	case !status.Success || status.TerminalCount != 1:
		q.Problem = "query_not_completed"
	case len(pages) == 0:
		q.Problem = "legacy_pages_unverified"
	case len(pages) != q.Pages || status.Replies[0].StreamKey != stream:
		q.Problem = "page_count_mismatch"
	default:
		var first huaxinPageKey
		if err = json.Unmarshal([]byte(pages[0].Body), &first); err != nil {
			return err
		}
		if first.Day != start.Format("20060102") || pages[0].SentAt.In(start.Location()).Format(time.DateOnly) != start.Format(time.DateOnly) {
			q.Problem = "query_day_mismatch"
		} else {
			q.Session, q.Generation = first.Session, first.Generation
		}
	}
	return nil
}
