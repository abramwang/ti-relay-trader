package futures

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// This is a stopped-receiver maintenance operation, not broker readiness or a
// guarantee about records never seen by Relay. It never writes Redis.
type CaptureRestartReview struct {
	OldRunID       string `json:"old_run_id"`
	NewRunID       string `json:"new_run_id"`
	Originals      int    `json:"originals"`
	Commands       int    `json:"commands"`
	EvidenceSHA256 string `json:"evidence_sha256"`
}

func ReconcileTestCaptureRestart(ctx context.Context, store *StreamStore, source *TestStreamSource, c CaptureServiceConfig) (CaptureServiceConfig, CaptureRestartReview, error) {
	var report CaptureRestartReview
	deadline, bounded := ctx.Deadline()
	if !bounded || time.Until(deadline) <= 0 || time.Until(deadline) > 2*time.Minute || store == nil || source == nil || c.Validate() != nil || source.scope != c.Scope || source.String() != c.Target.SourceID {
		return c, report, ErrStreamIdentity
	}
	info, err := source.reader.client.Info(ctx, "server").Result()
	if err != nil {
		return c, report, err
	}
	next := c
	for _, line := range strings.Split(info, "\r\n") {
		if strings.HasPrefix(line, "run_id:") {
			next.Target.ServerRunID = strings.TrimPrefix(line, "run_id:")
		}
	}
	if next.Target.Validate() != nil || next.Target.ServerRunID == c.Target.ServerRunID {
		return c, report, ErrStreamIdentity
	}
	verifier := &TestQueryPublisher{scope: c.Scope, target: next.Target, client: source.reader.client}
	checkSource := func() error {
		for _, role := range []string{"cmd.query", "cmd.trade"} {
			if err := verifier.verifyTransportStream(ctx, role); err != nil {
				return err
			}
		}
		return nil
	}
	if err := checkSource(); err != nil {
		return c, report, err
	}
	tx, err := beginFuturesTransaction(ctx, store.db)
	if err != nil {
		return c, report, err
	}
	defer tx.Rollback()
	route := string(commandRouteBytes(c.Scope.Route))
	var name string
	var locked, same bool
	if err := tx.QueryRowContext(ctx, "SELECT current_database(),pg_try_advisory_xact_lock(hashtextextended($1,0))", "ctp.capture.health.v1/"+route).Scan(&name, &locked); err != nil {
		return c, report, err
	}
	if name != c.Database || !locked {
		return c, report, ErrCaptureUnavailable
	}
	var replyOwner, eventOwner string
	if err := tx.QueryRowContext(ctx, `SELECT service_id=$2 AND binding_json=$3::jsonb,reply_owner,event_owner FROM futures_capture_services WHERE route_key=$1 FOR UPDATE`, route, c.ServiceID, captureBinding(c.Scope, c.Target)).Scan(&same, &replyOwner, &eventOwner); err != nil {
		return c, report, err
	}
	if !same {
		return c, report, ErrStreamIdentity
	}
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM futures_capture_health WHERE route_key=$1 FOR UPDATE`, route).Scan(&state); err != nil {
		return c, report, err
	}
	if state != "stopped" {
		return c, report, ErrCaptureUnavailable
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE futures_commands,futures_test_query_publications,futures_test_trade_publications IN SHARE MODE`); err != nil {
		return c, report, err
	}
	report.OldRunID, report.NewRunID = c.Target.ServerRunID, next.Target.ServerRunID
	digest := sha256.New()
	verifyRaw := func(key, id string, raw, sum []byte) error {
		actual := sha256.Sum256(raw)
		if !bytes.Equal(actual[:], sum) {
			return ErrStreamHistory
		}
		rows, err := source.reader.client.XRangeN(ctx, key, id, id, 1).Result()
		if err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].ID != id || len(rows[0].Values) != 1 || rows[0].Values["body"] != string(raw) {
			return ErrStreamHistory
		}
		return json.NewEncoder(digest).Encode([]string{key, id, hex.EncodeToString(sum)})
	}
	for _, lane := range []struct{ role, owner string }{{"reply", replyOwner}, {"event", eventOwner}} {
		cfg := source.StreamConfig(lane.role)
		key, _ := cfg.stream()
		h := StreamHandle{config: cfg, stream: key, owner: lane.owner}
		usage, err := lockStreamUsage(ctx, tx, h)
		if err != nil {
			return c, report, err
		}
		oldTransport, _ := json.Marshal(struct{ SourceID, RunID, Epoch, Group string }{c.Target.SourceID, c.Target.ServerRunID, c.Target.Epoch, c.Target.Group})
		if err := tx.QueryRowContext(ctx, `SELECT transport_json=$2::jsonb FROM futures_test_reply_sources WHERE stream_key=$1 FOR UPDATE`, key, oldTransport).Scan(&same); err != nil {
			return c, report, err
		}
		if !same {
			return c, report, ErrStreamIdentity
		}
		rows, err := tx.QueryContext(ctx, `SELECT entry_id,body,body_sha256 FROM futures_stream_inbox WHERE stream_key=$1 ORDER BY receipt_id`, key)
		if err != nil {
			return c, report, err
		}
		count := int64(0)
		size := int64(0)
		tail := usage.Cursor == "0-0"
		for rows.Next() {
			var id string
			var raw, sum []byte
			if err := rows.Scan(&id, &raw, &sum); err != nil {
				rows.Close()
				return c, report, err
			}
			if err := verifyRaw(key, id, raw, sum); err != nil {
				rows.Close()
				return c, report, err
			}
			count++
			size += int64(len(raw))
			tail = tail || id == usage.Cursor
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return c, report, err
		}
		if count != usage.Records || size != usage.Bytes || !tail {
			return c, report, ErrStreamHistory
		}
		report.Originals += int(count)
	}
	// Verify published inputs too; an uncertain publication must be reconciled
	// independently, not converted into a fresh sending opportunity.
	rows, err := tx.QueryContext(ctx, `SELECT c.body,decode(c.body_sha256,'hex'),p.state,p.entry_id,p.role FROM futures_commands c JOIN (
        SELECT command_id,state,entry_id,'cmd.query' AS role FROM futures_test_query_publications
        UNION ALL SELECT command_id,state,entry_id,'cmd.trade' AS role FROM futures_test_trade_publications
    ) p USING(command_id) WHERE c.route_key=$1 ORDER BY c.command_id`, route)
	if err != nil {
		return c, report, err
	}
	for rows.Next() {
		var raw, sum []byte
		var state, role string
		var id sql.NullString
		if err := rows.Scan(&raw, &sum, &state, &id, &role); err != nil {
			rows.Close()
			return c, report, err
		}
		if state == "attempted" {
			rows.Close()
			return c, report, ErrQueryPublishUnknown
		}
		if state != "published" {
			continue
		}
		if !id.Valid {
			rows.Close()
			return c, report, ErrStreamIdentity
		}
		if err := verifyRaw(verifier.prefix()+":"+role, id.String, raw, sum); err != nil {
			rows.Close()
			return c, report, err
		}
		report.Commands++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return c, report, err
	}
	if err := checkSource(); err != nil {
		return c, report, err
	}
	report.EvidenceSHA256 = hex.EncodeToString(digest.Sum(nil))
	evidence, _ := json.Marshal(report)
	if _, err = tx.ExecContext(ctx, `INSERT INTO futures_capture_run_transitions(route_key,source_id,epoch,command_group,old_run_id,new_run_id,evidence) VALUES($1,$2,$3,$4,$5,$6,$7)`, route, c.Target.SourceID, c.Target.Epoch, c.Target.Group, c.Target.ServerRunID, next.Target.ServerRunID, evidence); err != nil {
		return c, report, err
	}
	transport, _ := json.Marshal(struct{ SourceID, RunID, Epoch, Group string }{next.Target.SourceID, next.Target.ServerRunID, next.Target.Epoch, next.Target.Group})
	for _, role := range []string{"reply", "event"} {
		key, _ := source.StreamConfig(role).stream()
		if _, err = tx.ExecContext(ctx, `UPDATE futures_test_reply_sources SET transport_json=$2 WHERE stream_key=$1`, key, transport); err != nil {
			return c, report, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE futures_capture_services SET binding_json=$2,updated_at=clock_timestamp() WHERE route_key=$1`, route, captureBinding(c.Scope, next.Target)); err != nil {
		return c, report, err
	}
	if err = tx.Commit(); err != nil {
		return c, report, err
	}
	return next, report, nil
}

func registeredCaptureTransport(ctx context.Context, tx *sql.Tx, scope CommandScope, old, current TestQueryTarget) (bool, error) {
	if old.sameCaptureTransport(current) {
		return true, nil
	}
	adjusted := old
	adjusted.ServerRunID = current.ServerRunID
	if !adjusted.sameCaptureTransport(current) {
		return false, nil
	}
	return registeredCaptureRunTransition(ctx, tx, scope, current, old.ServerRunID)
}

func registeredCaptureRunTransition(ctx context.Context, tx *sql.Tx, scope CommandScope, current TestQueryTarget, oldRunID string) (bool, error) {
	var proven bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE runs(run_id,depth) AS (
        SELECT $5::text,0 UNION ALL
        SELECT t.new_run_id,r.depth+1 FROM runs r JOIN futures_capture_run_transitions t ON t.old_run_id=r.run_id
        WHERE t.route_key=$1 AND t.source_id=$2 AND t.epoch=$3 AND t.command_group=$4 AND r.depth<64
    ) SELECT EXISTS(SELECT 1 FROM runs WHERE run_id=$6)`, string(commandRouteBytes(scope.Route)), current.SourceID, current.Epoch, current.Group, oldRunID, current.ServerRunID).Scan(&proven)
	return proven, err
}
