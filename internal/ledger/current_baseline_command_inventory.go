package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
)

// Local physical observations, not proof of delivery, broker acceptance or
// coverage of every possible writer. Never return another account's raw data.
type CurrentBaselineCommandInventory struct {
	TradeRows                   int    `json:"trade_rows"`
	QueryRows                   int    `json:"query_rows"`
	InvalidRows                 int    `json:"invalid_rows"`
	DuplicateMessageIDs         int    `json:"duplicate_message_ids"`
	Registered                  int    `json:"registered"`
	Undispatched                int    `json:"registered_not_dispatched"`
	DispatchUnknown             int    `json:"dispatch_unknown"`
	Published                   int    `json:"published"`
	Matched                     int    `json:"published_exact_archive"`
	ArchivedWithoutRegistration int    `json:"archived_without_registration"`
	PublishedWithoutArchive     int    `json:"published_without_archive"`
	PublicationConflicts        int    `json:"publication_conflicts"`
	SHA256                      string `json:"sha256"`
}

func (i CurrentBaselineCommandInventory) Reasons() []string {
	var reasons []string
	if i.InvalidRows+i.DuplicateMessageIDs > 0 {
		reasons = append(reasons, "command_archive_identity_invalid")
	}
	if i.Undispatched+i.DispatchUnknown > 0 {
		reasons = append(reasons, "command_dispatch_unresolved")
	}
	if i.ArchivedWithoutRegistration > 0 {
		reasons = append(reasons, "trade_archive_registration_missing")
	}
	if i.PublishedWithoutArchive+i.PublicationConflicts > 0 {
		reasons = append(reasons, "trade_publication_archive_mismatch")
	}
	return reasons
}

// This breakdown uses the archive timestamp, not the order's trade date.
// A batch counts once. None of these observations settles a prior obligation.
type TestTradeArchiveDay struct {
	Date         string                 `json:"date_shanghai"`
	Submit       TestTradeArchiveCounts `json:"order_submit"`
	Batch        TestTradeArchiveCounts `json:"order_batch_submit"`
	Cancel       TestTradeArchiveCounts `json:"order_cancel"`
	Unclassified int                    `json:"unclassified"`
}

type TestTradeArchiveCounts struct {
	Rows         int `json:"archive_rows"`
	Matched      int `json:"published_exact_archive"`
	Unregistered int `json:"without_registration"`
	Conflicts    int `json:"publication_conflicts"`
}

func (d *TestTradeArchiveDay) observe(at time.Time, action string, valid, registered, matched bool) {
	if d == nil || timeutil.InBusinessLocation(at).Format(time.DateOnly) != d.Date {
		return
	}
	counts := map[string]*TestTradeArchiveCounts{
		"order.submit": &d.Submit, "order.batch.submit": &d.Batch, "order.cancel": &d.Cancel,
	}[action]
	if !valid || counts == nil {
		d.Unclassified++
		return
	}
	counts.Rows++
	switch {
	case matched:
		counts.Matched++
	case !registered:
		counts.Unregistered++
	default:
		counts.Conflicts++
	}
}

func (q *TestReceiptQuery) CommandInventory(ctx context.Context, day *TestTradeArchiveDay) (*CurrentBaselineCommandInventory, error) {
	return readCommandInventory(ctx, q.tx, "test", q.account, strings.TrimSuffix(q.stream, ":cmd.query"), day)
}

func baselineCommandInventory(ctx context.Context, tx *sql.Tx, scope CurrentBaselineScope) (*CurrentBaselineCommandInventory, error) {
	return readCommandInventory(ctx, tx, scope.Environment, scope.AccountID, currentBaselineStreamPrefix(scope), nil)
}

func (h *CurrentBaselineSourceHealth) observeCommandInventory(ctx context.Context, tx *sql.Tx, scope CurrentBaselineScope) error {
	inv, err := baselineCommandInventory(ctx, tx, scope)
	if err != nil {
		return err
	}
	h.CommandInventory = inv
	if inv == nil {
		h.reason("command_inventory_unavailable")
	} else {
		for _, reason := range inv.Reasons() {
			h.reason(reason)
		}
	}
	return nil
}

func readCommandInventory(ctx context.Context, tx *sql.Tx, env, account, prefix string, day *TestTradeArchiveDay) (*CurrentBaselineCommandInventory, error) {
	available, err := securitiesCommandTracking(ctx, tx)
	if err != nil || !available {
		return nil, err // pre-registration schema: unknown, never a verified zero
	}
	inv := &CurrentBaselineCommandInventory{}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	trade, query := prefix+":cmd.trade", prefix+":cmd.query"
	if err = enc.Encode([]string{"command_inventory.v1", env, account, prefix}); err != nil {
		return nil, err
	}
	type publication struct{ id, digest string }
	registered := map[string]publication{}
	expected := map[string]bool{}
	budget := 0
	rows, err := tx.QueryContext(ctx, securitiesCommandSelect+`WHERE i.stream_key=$1 ORDER BY i.command_id LIMIT $2`, trade, currentBaselineMaxRows+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, e := scanSecuritiesCommand(rows)
		if e != nil {
			return nil, e
		}
		inv.Registered++
		budget += len(r.Body)
		if inv.Registered > currentBaselineMaxRows || budget > currentBaselineMaxBytes {
			return nil, ErrCurrentBaselineLimit
		}
		if err = enc.Encode([]any{r.ID, r.Environment, r.AccountID, r.BodySHA256, r.State, r.StreamID}); err != nil {
			return nil, err
		}
		if r.Environment != env || r.AccountID != account {
			inv.PublicationConflicts++
			continue
		}
		p := publication{digest: r.BodySHA256}
		switch r.State {
		case "published":
			p.id = *r.StreamID
			if expected[p.id] {
				inv.PublicationConflicts++
			}
			expected[p.id] = true
			inv.Published++
		case "dispatch_unknown":
			inv.DispatchUnknown++
		default:
			inv.Undispatched++
		}
		registered[r.MessageID] = p
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}

	// Use neither the indexed role nor account to select rows. An overwritten
	// index can also evade account-scoped revision triggers on older schemas.
	rows, err = tx.QueryContext(ctx, `SELECT raw_message_pk::text,stream_key,stream_id,direction,stream_role,
COALESCE(account_id,''),COALESCE(origin_message_id,''),COALESCE(message_type,''),COALESCE(action,''),
COALESCE(idempotency_key,''),COALESCE(body_text,''),received_at,CASE WHEN parse_error IS NULL THEN
COALESCE(body=body_text::jsonb AND body->>'message_id'=origin_message_id AND body->>'message_type'=message_type
AND body->>'action'=action AND body->>'idempotency_key'=idempotency_key
AND body->'payload'->>'account_id'=account_id,false) ELSE false END
FROM raw_stream_messages WHERE stream_key IN ($1,$2) ORDER BY raw_stream_messages.raw_message_pk LIMIT $3`, trade, query, currentBaselineMaxRows+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var pk, stream, id, direction, role, owner, message, kind, action, key, body string
		var indexed bool
		var at time.Time
		if err = rows.Scan(&pk, &stream, &id, &direction, &role, &owner, &message, &kind, &action, &key, &body, &at, &indexed); err != nil {
			return nil, err
		}
		budget += len(body)
		if inv.TradeRows+inv.QueryRows >= currentBaselineMaxRows || budget > currentBaselineMaxBytes {
			return nil, ErrCurrentBaselineLimit
		}
		digest := baselineHash([]byte(body))
		if err = enc.Encode([]any{pk, stream, id, direction, role, owner, message, kind, action, key, digest, indexed}); err != nil {
			return nil, err
		}
		cmp, e := CompareCurrentBaselineStreamIDs(id, "0-0")
		valid := e == nil && cmp > 0 && indexed && direction == "in" && stream == prefix+":"+role && owner == account && kind == "command"
		if message != "" && seen[message] {
			inv.DuplicateMessageIDs++
		}
		seen[message] = true
		if stream == query {
			inv.QueryRows++
			valid = valid && validInventoryQuery(body, account, message, action, key)
		} else {
			inv.TradeRows++
			_, _, e := securitiesCommandHashes(SecuritiesCommandIntent{Environment: env, AccountID: account, StreamKey: stream,
				MessageID: message, Action: action, IdempotencyKey: key, Body: body})
			valid = valid && e == nil
			p, ok := registered[message]
			matched := ok && valid && p.id == id && p.digest == digest && expected[id]
			day.observe(at, action, valid, ok, matched)
			switch {
			case !ok:
				inv.ArchivedWithoutRegistration++
				if expected[id] {
					inv.PublicationConflicts++
				}
			case !matched:
				inv.PublicationConflicts++
			default:
				inv.Matched++
			}
			delete(expected, id)
		}
		if !valid {
			inv.InvalidRows++
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	inv.PublishedWithoutArchive = len(expected)
	inv.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return inv, nil
}

func validInventoryQuery(body, account, message, action, key string) bool {
	switch action {
	case "account.asset.query", "account.positions.query", "order.list.query", "fill.list.query", "fee.list.query":
	default:
		return false
	}
	var w struct {
		Protocol string    `json:"protocol"`
		Kind     string    `json:"message_type"`
		Message  string    `json:"message_id"`
		Action   string    `json:"action"`
		Key      string    `json:"idempotency_key"`
		SentAt   time.Time `json:"sent_at"`
		Payload  struct {
			Account string `json:"account_id"`
		} `json:"payload"`
	}
	return validBaselineText(message) && validBaselineText(key) && ValidateCurrentBaselineSourceJSON([]byte(body)) == nil &&
		json.Unmarshal([]byte(body), &w) == nil && w.Protocol == "relay.stream.v1" && w.Kind == "command" &&
		w.Message == message && w.Action == action && w.Key == key && !w.SentAt.IsZero() && w.Payload.Account == account
}
