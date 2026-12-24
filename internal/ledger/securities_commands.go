package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	ErrSecuritiesCommandNotFound  = errors.New("registered securities command not found")
	ErrSecuritiesCommandConflict  = errors.New("registered securities command identity conflict")
	ErrSecuritiesCommandUncertain = errors.New("command publication is unconfirmed; reconcile original identity, do not resend")
)

type SecuritiesCommandIntent struct {
	Environment    string `json:"environment"`
	AccountID      string `json:"account_id"`
	StreamKey      string `json:"stream_key"`
	Action         string `json:"action"`
	MessageID      string `json:"message_id"`
	IdempotencyKey string `json:"idempotency_key"`
	Body           string `json:"original_body"`
}

type SecuritiesCommandRecord struct {
	SecuritiesCommandIntent
	ID           string     `json:"command_id"`
	BodySHA256   string     `json:"body_sha256"`
	IntentSHA256 string     `json:"intent_sha256"`
	State        string     `json:"publication_state"`
	StreamID     *string    `json:"stream_id"`
	RegisteredAt time.Time  `json:"registered_at"`
	DispatchedAt *time.Time `json:"dispatched_at"`
	PublishedAt  *time.Time `json:"published_at"`
}

type SecuritiesCommandStore struct {
	db               *sql.DB
	expectedDatabase string
	environment      string
	routes           map[string]SecuritiesProductionRoute
}

// New binaries cannot silently fall back to post-send-only archival after an
// account has registered history. Older binaries still require an operator
// cutover; this read guard is not a multi-writer activation handshake.
func (repo *Repository) CheckLegacySecuritiesPublication(ctx context.Context, account string) error {
	db, ok := repo.exec.(*sql.DB)
	if !ok {
		return ErrInvalidLedgerInput
	}
	return checkLegacyPublication(ctx, db, account)
}

func (repo *Repository) SecuritiesCommandStore(expectedDatabase string) (*SecuritiesCommandStore, error) {
	db, ok := repo.exec.(*sql.DB)
	if !ok || expectedDatabase == "" {
		return nil, ErrInvalidLedgerInput
	}
	return &SecuritiesCommandStore{db: db, expectedDatabase: expectedDatabase, environment: "test"}, nil
}

// Optional only for old readers with none of migration 58 installed. A partial
// installation or disabled observer/immutable trigger is never silently ignored.
func securitiesCommandTracking(ctx context.Context, q currentBaselineReader) (bool, error) {
	return commandTrackingIn(ctx, q, "")
}

const commandTrackingSQL = `WITH rels(id) AS MATERIALIZED (
 VALUES (to_regclass($1)),(to_regclass($2)),(to_regclass($3)))
SELECT current_database(),(SELECT count(id) FROM rels),count(*) FROM rels
JOIN pg_class c ON c.oid=rels.id JOIN pg_trigger t ON t.tgrelid=c.oid
JOIN pg_proc p ON p.oid=t.tgfoid AND p.pronamespace=c.relnamespace
WHERE t.tgenabled IN ('O','A') AND (
(t.tgname='account_baseline_revision_watch' AND t.tgtype=29 AND p.proname='observe_account_baseline_revision') OR
(t.tgname='account_baseline_revision_truncate' AND t.tgtype=32 AND p.proname='observe_account_baseline_revision') OR
(t.tgname='securities_command_immutable' AND t.tgtype=27 AND p.proname='reject_account_baseline_mutation') OR
(t.tgname='securities_command_no_truncate' AND t.tgtype=34 AND p.proname='reject_account_baseline_mutation'))`

const (
	intentTable      = "securities_command_intents"
	dispatchTable    = "securities_command_dispatches"
	publicationTable = "securities_command_publications"
)

func commandTrackingIn(ctx context.Context, q currentBaselineReader, expected string) (bool, error) {
	var database string
	var tables, protected int
	err := q.QueryRowContext(ctx, commandTrackingSQL, intentTable, dispatchTable, publicationTable).Scan(&database, &tables, &protected)
	if err != nil {
		return false, err
	}
	return checkedTracking(expected, database, tables, protected)
}

func checkedTracking(expected, database string, tables, protected int) (bool, error) {
	if expected != "" && database != expected {
		return false, ErrInvalidLedgerInput
	}
	if tables == 0 {
		return false, nil
	}
	if tables != 3 || protected != 12 {
		return false, ErrCurrentBaselineTracking
	}
	return true, nil
}

func (s *SecuritiesCommandStore) check(ctx context.Context, q currentBaselineReader) error {
	if s.expectedDatabase == "" {
		return ErrInvalidLedgerInput
	}
	ok, err := commandTrackingIn(ctx, q, s.expectedDatabase)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCurrentBaselineTracking
	}
	return nil
}

func securitiesCommandHashes(in SecuritiesCommandIntent) (string, string, error) {
	if !validSecuritiesStream(in.Environment, in.StreamKey) || len(in.Body) > 1<<20 || ValidateCurrentBaselineSourceJSON([]byte(in.Body)) != nil {
		return "", "", ErrInvalidLedgerInput
	}
	for _, v := range []string{in.AccountID, in.MessageID, in.IdempotencyKey} {
		if !validBaselineText(v) {
			return "", "", ErrInvalidLedgerInput
		}
	}
	if in.Action != "order.submit" && in.Action != "order.batch.submit" && in.Action != "order.cancel" {
		return "", "", ErrInvalidLedgerInput
	}
	var w struct {
		Protocol       string          `json:"protocol"`
		Kind           string          `json:"message_type"`
		MessageID      string          `json:"message_id"`
		IdempotencyKey string          `json:"idempotency_key"`
		Action         string          `json:"action"`
		SentAt         time.Time       `json:"sent_at"`
		Payload        json.RawMessage `json:"payload"`
	}
	var payload struct {
		AccountID string `json:"account_id"`
	}
	if json.Unmarshal([]byte(in.Body), &w) != nil || json.Unmarshal(w.Payload, &payload) != nil || payload.AccountID != in.AccountID || w.Protocol != "relay.stream.v1" || w.Kind != "command" || w.MessageID != in.MessageID || w.IdempotencyKey != in.IdempotencyKey || w.Action != in.Action || w.SentAt.IsZero() {
		return "", "", ErrInvalidLedgerInput
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, w.Payload); err != nil {
		return "", "", err
	}
	intent, _ := json.Marshal([]string{in.Environment, in.AccountID, in.StreamKey, in.Action, in.IdempotencyKey, compact.String()})
	return baselineHash([]byte(in.Body)), baselineHash(intent), nil
}

const securitiesCommandSelect = `SELECT i.command_id::text,i.environment,i.account_id,i.stream_key,i.action,i.message_id,i.idempotency_key,i.body_text,i.body_sha256,i.intent_sha256,i.registered_at,d.dispatched_at,p.published_at,p.stream_id
FROM securities_command_intents i LEFT JOIN securities_command_dispatches d USING(command_id,account_id)
LEFT JOIN securities_command_publications p USING(command_id,account_id) `

func scanSecuritiesCommand(row interface{ Scan(...any) error }) (SecuritiesCommandRecord, error) {
	var r SecuritiesCommandRecord
	err := row.Scan(&r.ID, &r.Environment, &r.AccountID, &r.StreamKey, &r.Action, &r.MessageID, &r.IdempotencyKey, &r.Body, &r.BodySHA256, &r.IntentSHA256, &r.RegisteredAt, &r.DispatchedAt, &r.PublishedAt, &r.StreamID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrSecuritiesCommandNotFound
	}
	if err != nil {
		return r, err
	}
	return verifiedSecuritiesCommand(r)
}

func verifiedSecuritiesCommand(r SecuritiesCommandRecord) (SecuritiesCommandRecord, error) {
	body, intent, err := securitiesCommandHashes(r.SecuritiesCommandIntent)
	if err != nil || body != r.BodySHA256 || intent != r.IntentSHA256 {
		return r, ErrCurrentBaselineCorrupt
	}
	r.State = "registered_not_dispatched"
	if r.DispatchedAt != nil {
		r.State = "dispatch_unknown"
	}
	if r.StreamID != nil {
		if r.DispatchedAt == nil || r.PublishedAt == nil {
			return r, ErrCurrentBaselineCorrupt
		}
		if _, err = CompareCurrentBaselineStreamIDs(*r.StreamID, "0-0"); err != nil || *r.StreamID == "0-0" {
			return r, ErrCurrentBaselineCorrupt
		}
		r.State = "published"
	}
	return r, nil
}

func (s *SecuritiesCommandStore) checkAccount(ctx context.Context, account string) error {
	if s.environment == "production" {
		return s.CheckProductionRoute(ctx, account, s.routes[account].StreamKey)
	}
	return s.check(ctx, s.db)
}

func (s *SecuritiesCommandStore) Get(ctx context.Context, account, action, key string) (SecuritiesCommandRecord, error) {
	if err := s.checkAccount(ctx, account); err != nil {
		return SecuritiesCommandRecord{}, err
	}
	return scanSecuritiesCommand(s.db.QueryRowContext(ctx, securitiesCommandSelect+`WHERE i.environment=$1 AND i.account_id=$2 AND i.action=$3 AND i.idempotency_key=$4`, s.environment, account, action, key))
}

func (s *SecuritiesCommandStore) GetByMessage(ctx context.Context, account, message string) (SecuritiesCommandRecord, error) {
	if err := s.checkAccount(ctx, account); err != nil {
		return SecuritiesCommandRecord{}, err
	}
	return scanSecuritiesCommand(s.db.QueryRowContext(ctx, securitiesCommandSelect+`WHERE i.environment=$1 AND i.account_id=$2 AND i.message_id=$3`, s.environment, account, message))
}

// TestSubmissionDays reads the immutable intent in the receipt transaction.
// A callback can arrive after dispatch but before publication is recorded.
func (repo *Repository) TestSubmissionDays(ctx context.Context, account, stream, origin string) (map[string]string, error) {
	q, err := repo.queryer()
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, securitiesCommandSelect+`WHERE i.environment='test' AND i.account_id=$1
		AND i.stream_key=$2 AND i.message_id=$3 AND i.action IN ('order.submit','order.batch.submit')
		AND d.dispatched_at IS NOT NULL`, account, stream, origin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err() // external event or a non-submit origin
	}
	r, err := scanSecuritiesCommand(rows)
	if err != nil {
		return nil, err
	}
	type target struct {
		Account string `json:"account_id"`
		Order   string `json:"gateway_order_id"`
		Day     string `json:"trade_date"`
	}
	var cmd struct {
		Payload struct {
			target
			Orders []target `json:"orders"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(r.Body), &cmd); err != nil {
		return nil, err
	}
	orders := cmd.Payload.Orders
	if r.Action == "order.submit" {
		orders = []target{cmd.Payload.target}
	}
	days := make(map[string]string, len(orders))
	for _, o := range orders {
		day, err := normalizeTradeDate(o.Day)
		if err != nil || day == "" || o.Account != account || o.Order == "" || days[o.Order] != "" {
			return nil, ErrSecuritiesCommandConflict
		}
		days[o.Order] = day
	}
	return days, nil
}

func (s *SecuritiesCommandStore) Register(ctx context.Context, in SecuritiesCommandIntent) (SecuritiesCommandRecord, bool, error) {
	return s.register(ctx, in, false, nil)
}

// Non-profile TEST senders must stop registering when the old cursors
// change hands. After commit the unpublished intent itself blocks handoff.
func (s *SecuritiesCommandStore) RegisterLegacy(ctx context.Context, in SecuritiesCommandIntent) (SecuritiesCommandRecord, bool, error) {
	if s.environment != "test" {
		return SecuritiesCommandRecord{}, false, ErrLedgerCaptureBinding
	}
	return s.register(ctx, in, true, nil)
}

func (s *SecuritiesCommandStore) register(ctx context.Context, in SecuritiesCommandIntent, legacy bool, reservation *ConditionalRegistration) (SecuritiesCommandRecord, bool, error) {
	return s.registerIntent(ctx, in, legacy, reservation, false)
}

// RegisterAndClaim commits the draft and single-use dispatch claim together.
// Only the caller receiving a successful commit for a newly created intent
// can send. A failed commit or a repeated key never grants another claim.
func (s *SecuritiesCommandStore) RegisterAndClaim(ctx context.Context, in SecuritiesCommandIntent, r *ConditionalRegistration) (SecuritiesCommandRecord, bool, error) {
	if r == nil || r.AccountBasis == nil || !s.validConditional(in, r) {
		return SecuritiesCommandRecord{}, false, ErrLedgerCaptureBinding
	}
	return s.registerIntent(ctx, in, false, r, true)
}

func (s *SecuritiesCommandStore) registerIntent(ctx context.Context, in SecuritiesCommandIntent, legacy bool, reservation *ConditionalRegistration, claim bool) (SecuritiesCommandRecord, bool, error) {
	if in.Environment != s.environment {
		return SecuritiesCommandRecord{}, false, ErrLedgerCaptureBinding
	}
	body, intent, err := securitiesCommandHashes(in)
	if err != nil {
		return SecuritiesCommandRecord{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return SecuritiesCommandRecord{}, false, err
	}
	defer tx.Rollback()
	if legacy {
		if err := lockLegacyGateway(ctx, tx, in.AccountID, in.StreamKey); err != nil {
			return SecuritiesCommandRecord{}, false, err
		}
	}
	if reservation != nil {
		if err := lockBaselinePublication(ctx, tx, in.AccountID); err != nil {
			return SecuritiesCommandRecord{}, false, err
		}
	}
	if err = s.check(ctx, tx); err != nil {
		return SecuritiesCommandRecord{}, false, err
	}
	columns, values := "", ""
	args := []any{in.Environment, in.AccountID, in.StreamKey, in.Action, in.MessageID, in.IdempotencyKey, in.Body, body, intent}
	if s.environment == "production" {
		if err := s.matchProductionRoute(ctx, tx, in.AccountID, in.StreamKey); err != nil {
			return SecuritiesCommandRecord{}, false, err
		}
		columns, values = ",production_binding_sha256", ",$10"
		args = append(args, s.routes[in.AccountID].BindingSHA256)
	}
	if reservation != nil {
		if err = reservation.prepare(ctx, tx, in); err != nil {
			return SecuritiesCommandRecord{}, false, err
		}
	}
	r, err := scanSecuritiesCommand(tx.QueryRowContext(ctx, `INSERT INTO securities_command_intents(environment,account_id,stream_key,action,message_id,idempotency_key,body_text,body_sha256,intent_sha256`+columns+`)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9`+values+`) ON CONFLICT DO NOTHING RETURNING
 command_id::text,environment,account_id,stream_key,action,message_id,idempotency_key,body_text,body_sha256,intent_sha256,registered_at,
 NULL::timestamptz,NULL::timestamptz,NULL::text`, args...))
	created := err == nil
	if errors.Is(err, ErrSecuritiesCommandNotFound) {
		r, err = scanSecuritiesCommand(tx.QueryRowContext(ctx, securitiesCommandSelect+`WHERE i.environment=$1 AND i.account_id=$2 AND i.action=$3 AND i.idempotency_key=$4`, in.Environment, in.AccountID, in.Action, in.IdempotencyKey))
	}
	if errors.Is(err, ErrSecuritiesCommandNotFound) {
		err = ErrSecuritiesCommandConflict
	}
	if err != nil {
		return r, false, err
	}
	if r.IntentSHA256 != intent || created && r.SecuritiesCommandIntent != in {
		return r, false, ErrSecuritiesCommandConflict
	}
	// A new row already passed UNIQUE(message_id). On replay the incoming
	// message ID may instead belong to a different intent.
	if !created {
		var alias bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM securities_command_intents WHERE message_id=$1 AND command_id<>$2::bigint)`, in.MessageID, r.ID).Scan(&alias); err != nil {
			return r, false, err
		}
		if alias {
			return r, false, ErrSecuritiesCommandConflict
		}
	}
	if reservation != nil {
		if !created {
			return r, false, ErrSecuritiesCommandConflict
		}
		if err = reservation.save(ctx, tx, r); err != nil {
			return r, false, err
		}
		if claim {
			if err = tx.QueryRowContext(ctx, `INSERT INTO securities_command_dispatches(command_id,account_id)
				VALUES($1::bigint,$2) RETURNING dispatched_at`, r.ID, r.AccountID).Scan(&r.DispatchedAt); err != nil {
				return r, false, err
			}
			r.State = "dispatch_unknown"
		}
	}
	if err = tx.Commit(); err != nil {
		if reservation != nil {
			return r, false, ErrSecuritiesCommandUncertain
		}
		return r, false, err
	}
	return r, created, nil
}

// A successful claim is permission for this invocation to call XADD once, not
// evidence that Redis or the broker received it. Existing claims never resume.
func (s *SecuritiesCommandStore) Claim(ctx context.Context, r SecuritiesCommandRecord) error {
	if r.Environment != s.environment {
		return ErrLedgerCaptureBinding
	}
	if err := s.checkAccount(ctx, r.AccountID); err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO securities_command_dispatches(command_id,account_id)
SELECT command_id,account_id FROM securities_command_intents WHERE command_id=$1::bigint AND account_id=$2 AND body_sha256=$3
 AND environment=$4 AND stream_key=$5 AND body_text=$6
ON CONFLICT DO NOTHING`, r.ID, r.AccountID, r.BodySHA256, s.environment, r.StreamKey, r.Body)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrSecuritiesCommandUncertain
	}
	return nil
}

func (s *SecuritiesCommandStore) Complete(ctx context.Context, r SecuritiesCommandRecord, streamID string) error {
	if r.Environment != s.environment {
		return ErrLedgerCaptureBinding
	}
	if n, err := CompareCurrentBaselineStreamIDs(streamID, "0-0"); err != nil || n <= 0 {
		return ErrInvalidLedgerInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.check(ctx, tx); err != nil {
		return err
	}
	if s.environment == "production" {
		if err := s.matchProductionRoute(ctx, tx, r.AccountID, r.StreamKey); err != nil {
			return err
		}
	}
	stored, err := scanSecuritiesCommand(tx.QueryRowContext(ctx, securitiesCommandSelect+`WHERE i.command_id=$1::bigint`, r.ID))
	if err != nil {
		return err
	}
	if stored.Environment != s.environment || stored.StreamKey != r.StreamKey || stored.BodySHA256 != r.BodySHA256 || stored.AccountID != r.AccountID || stored.DispatchedAt == nil {
		return ErrSecuritiesCommandConflict
	}
	if stored.StreamID != nil {
		if *stored.StreamID != streamID {
			return ErrSecuritiesCommandConflict
		}
		return tx.Commit()
	}
	var actual string
	err = tx.QueryRowContext(ctx, `INSERT INTO securities_command_publications(command_id,account_id,stream_id)
 VALUES($1::bigint,$2,$3) ON CONFLICT DO NOTHING RETURNING stream_id`, r.ID, r.AccountID, streamID).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `SELECT stream_id FROM securities_command_publications WHERE command_id=$1::bigint`, r.ID).Scan(&actual)
	}
	if err != nil {
		return err
	}
	if actual != streamID {
		return ErrSecuritiesCommandConflict
	}
	var w struct {
		RequestID     string `json:"request_id"`
		CorrelationID string `json:"correlation_id"`
		Payload       struct {
			GatewayOrderID string `json:"gateway_order_id"`
		} `json:"payload"`
	}
	if err = json.Unmarshal([]byte(stored.Body), &w); err != nil {
		return err
	}
	// Unlike the legacy upsert, never overwrite an occupied physical archive.
	result, err := tx.ExecContext(ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,message_type,action,account_id,gateway_order_id,origin_message_id,request_id,correlation_id,idempotency_key,body,body_text,received_at)
VALUES($1,$2,'in','cmd.trade','command',$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,clock_timestamp()) ON CONFLICT DO NOTHING`, stored.StreamKey, streamID, stored.Action, stored.AccountID, nullString(w.Payload.GatewayOrderID), stored.MessageID, nullString(w.RequestID), nullString(w.CorrelationID), stored.IdempotencyKey, stored.Body, stored.Body)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: command archive location already occupied", ErrSecuritiesCommandConflict)
	}
	return tx.Commit()
}
