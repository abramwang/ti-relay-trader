package futures

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"
)

// An explicitly reviewed TEST acceptance boundary is a continuity anchor, not
// an unprocessed business message. It stays quarantined, with its raw bytes.
// No other quarantine, pending input or registered responsibility is excluded.
func checkCloseInputCoverage(ctx context.Context, tx *sql.Tx, streams []string, scope CommandScope, target TestQueryTarget) error {
	rows, err := tx.QueryContext(ctx, `SELECT i.body,i.body_sha256,i.state,i.reason,i.stream_key,i.received_at,
		i.receipt_id=(SELECT min(b.receipt_id) FROM futures_stream_inbox b WHERE b.stream_key=i.stream_key),
		EXISTS(SELECT 1 FROM futures_commands c WHERE c.route_key=$2 AND c.registered_at<=i.received_at)
		FROM futures_stream_inbox i WHERE i.stream_key=ANY($1::text[]) AND i.state<>'delivered'
		ORDER BY i.receipt_id LIMIT 3`, streams, string(commandRouteBytes(scope.Route)))
	if err != nil {
		return err
	}
	type anchor struct {
		raw, digest           []byte
		state, reason, stream string
		received              time.Time
		first, afterCommand   bool
	}
	var anchors []anchor
	for rows.Next() {
		var a anchor
		if err = rows.Scan(&a.raw, &a.digest, &a.state, &a.reason, &a.stream, &a.received, &a.first, &a.afterCommand); err != nil {
			rows.Close()
			return err
		}
		anchors = append(anchors, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(anchors) > 2 {
		return ErrCloseReservation
	}
	for _, a := range anchors {
		if scope.Route.Env != "test" || a.state != "quarantined" || a.reason != "acceptance_baseline_boundary_not_business" || !a.first || a.afterCommand {
			return ErrCloseReservation
		}
		sum := sha256.Sum256(a.raw)
		envelope, err := parseReply(a.raw)
		if err != nil || !bytes.Equal(sum[:], a.digest) || textField(envelope, "protocol") != "relay.stream.v1" || !oneOf(textField(envelope, "message_type"), "reply", "event") {
			return ErrCloseReservation
		}
		role := textField(envelope, "message_type")
		if (role == "reply" && a.stream != queryReplyStream(scope.Route)) || (role == "event" && a.stream != eventStreamForRoute(scope.Route)) {
			return ErrCloseReservation
		}
		var route QueryRoute
		var payload rawObject
		if json.Unmarshal(envelope["routing"], &route) != nil || route != scope.Route || json.Unmarshal(envelope["payload"], &payload) != nil {
			return ErrCloseReservation
		}
		if textField(payload, "product_type") != "futures" || textField(payload, "schema_version") != "ctp.f0.draft.2" {
			return ErrCloseReservation
		}
		day := textField(payload, "trade_date")
		if !validDay(day) || day >= target.TradeDate {
			return ErrCloseReservation
		}
		if _, ok := envelope["trade_date"]; ok && textField(envelope, "trade_date") != day {
			return ErrCloseReservation
		}
		produced, err := time.Parse(time.RFC3339Nano, textField(envelope, "produced_at"))
		if err != nil || produced.After(a.received) {
			return ErrCloseReservation
		}
		message, origin, idem := textField(envelope, "message_id"), textField(envelope, "origin_message_id"), textField(envelope, "idempotency_key")
		if !validID(message) || !validID(origin) || !validID(idem) {
			return ErrCloseReservation
		}
		var registered bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM futures_command_messages WHERE route_key=$1 AND message_id=ANY($2::text[]))
			OR EXISTS(SELECT 1 FROM futures_commands WHERE route_key=$1 AND idempotency_key=$3)
			OR EXISTS(SELECT 1 FROM futures_command_reservations WHERE route_key=$1 AND kind='gateway' AND identity=$4)`,
			string(commandRouteBytes(scope.Route)), []string{message, origin}, idem, textField(payload, "gateway_order_id")).Scan(&registered)
		if err != nil {
			return err
		}
		if registered {
			return ErrCloseReservation
		}
	}
	return nil
}
