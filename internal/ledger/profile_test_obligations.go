package ledger

import (
	"context"
	"slices"
	"strings"
	"time"
)

// TEST intake deliberately retains legacy projections, even after a rejected
// batch. These are observations in one ledger snapshot, not broker outcomes.
type TestObligations struct {
	AsOf                    time.Time          `json:"as_of"`
	ReplyCursor             string             `json:"reply_cursor"`
	EventCursor             string             `json:"event_cursor,omitempty"`
	ReplyErrors             int64              `json:"reply_error_count"`
	EventErrors             int64              `json:"event_error_count"`
	KnownBatchRejection     bool               `json:"active_batch_rejection_verified"`
	LedgerEnabled           bool               `json:"ledger_enabled"`
	LedgerTradingEnabled    bool               `json:"ledger_trading_enabled"`
	PublisherBound          bool               `json:"production_publisher_bound"`
	PublisherBusy           bool               `json:"publisher_lock_observed"`
	Unpublished             int                `json:"unpublished_intents"`
	UnresolvedCommands      bool               `json:"unresolved_archived_commands"`
	UnresolvedCommandRows   int64              `json:"unresolved_command_rows"`
	CommandGroups           []TestCommandGroup `json:"unresolved_command_groups"`
	NonterminalOrders       int64              `json:"nonterminal_orders"`
	Orders                  []TestOrderGroup   `json:"orders"`
	UnresolvedCancellations int64              `json:"unresolved_cancellations"`
	Cancellations           []TestCancelGroup  `json:"cancellations"`
}

type TestCommandGroup struct {
	ArchiveDay    string `json:"archive_date_shanghai"`
	Role          string `json:"stream_role"`
	Action        string `json:"action"`
	ReplyObserved bool   `json:"matching_reply_observed"`
	Count         int64  `json:"count"`
}

type TestOrderGroup struct {
	Day                 string `json:"trade_date"`
	Status              string `json:"status"`
	RejectedBatchMember bool   `json:"rejected_batch_member"`
	OrderEventRecorded  bool   `json:"order_event_recorded"`
	PriorResolution     bool   `json:"prior_resolution_recorded"`
	Count               int64  `json:"count"`
}

type TestCancelGroup struct {
	Day            string `json:"trade_date"`
	Status         string `json:"status"`
	CommandMatched bool   `json:"command_matched"`
	OrderNotFound  bool   `json:"order_not_found_reported"`
	TargetMatch    string `json:"target_match"`
	TargetStatus   string `json:"matched_order_status,omitempty"`
	TargetTerminal *bool  `json:"matched_order_terminal,omitempty"`
	Count          int64  `json:"count"`
}

func (q *TestReceiptQuery) ReviewObligations(ctx context.Context, binding string) (TestObligations, error) {
	return q.reviewObligations(ctx, binding, nil)
}

// TestArchiveProof retains the grouped rows (including unresolved ones),
// never the decision about whether they block the current trading day.
type TestArchiveProof struct {
	key    testArchiveKey
	groups *archiveGroups
}

type testArchiveKey struct {
	ledger, stream, account, binding string
	revision                         CurrentBaselineRevisionEvidence
}

type archiveGroups struct {
	commands []TestCommandGroup
	orders   []TestOrderGroup
}

func (q *TestReceiptQuery) ReviewBaselineObligations(ctx context.Context, binding string, prior TestArchiveProof) (TestObligations, TestArchiveProof, error) {
	revision, err := q.BaselineRevision(ctx)
	if err != nil {
		return TestObligations{}, TestArchiveProof{}, err
	}
	next := TestArchiveProof{key: testArchiveKey{q.IdentityDigest(), q.stream, q.account, binding, revision}}
	// Revision triggers follow row ownership, while history follows physical
	// keys. A foreign, unscoped or mislabeled heartbeat row cannot be reused.
	var scoped bool
	prefix := strings.TrimSuffix(q.stream, ":cmd.query")
	err = q.tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM raw_stream_messages
		WHERE stream_key IN ($1||':cmd.query',$1||':cmd.trade',$1||':reply',$1||':event',$1||':dlq')
		AND (account_id IS DISTINCT FROM $2 OR stream_role IS NULL OR stream_role='hb'))`, prefix, q.account).Scan(&scoped)
	if err != nil {
		return TestObligations{}, TestArchiveProof{}, err
	}
	if scoped && prior.key == next.key {
		next.groups = prior.groups
	}
	report, err := q.reviewObligations(ctx, binding, next.groups)
	if !scoped || err != nil {
		next = TestArchiveProof{}
	} else if next.groups == nil {
		next.groups = &archiveGroups{slices.Clone(report.CommandGroups), slices.Clone(report.Orders)}
	}
	return report, next, err
}

func (q *TestReceiptQuery) reviewObligations(ctx context.Context, binding string, groups *archiveGroups) (TestObligations, error) {
	var report TestObligations
	if q.writable {
		return report, ErrLedgerCaptureBinding
	}
	prefix := strings.TrimSuffix(q.stream, ":cmd.query")
	for _, role := range []string{"reply", "event"} {
		key := prefix + ":" + role
		b, err := q.Boundary(ctx, key)
		if err != nil {
			return TestObligations{}, err
		}
		cp := b.Checkpoint
		if role == "event" && cp == nil && b.ArchiveID == "" {
			continue
		}
		if cp == nil || cp.Role != role || b.Role != role || b.ArchiveID == "" || cp.LastStreamID != b.ArchiveID ||
			b.AccountID != q.account || b.Direction != "out" || b.ParseFailed ||
			cp.Metadata["profile_binding_sha256"] != binding || cp.Metadata["profile_body_sha256"] != baselineHash([]byte(b.Body)) {
			return TestObligations{}, ErrLedgerCaptureBinding
		}
		if role == "reply" {
			report.ReplyCursor, report.ReplyErrors = b.ArchiveID, cp.ErrorCount
			report.KnownBatchRejection = q.KnownBatchRejection(ctx, *cp)
		} else {
			report.EventCursor, report.EventErrors = b.ArchiveID, cp.ErrorCount
		}
	}
	err := q.tx.QueryRowContext(ctx, `SELECT transaction_timestamp(),enabled,trading_enabled FROM accounts
		WHERE broker_id='huaxin' AND account_id=$1`, q.account).Scan(&report.AsOf, &report.LedgerEnabled, &report.LedgerTradingEnabled)
	if err != nil {
		return TestObligations{}, err
	}
	route, held, err := q.Publisher(ctx, q.account)
	if err != nil {
		return TestObligations{}, err
	}
	report.PublisherBound, report.PublisherBusy = route.StreamKey != "", held
	if report.Unpublished, err = q.Unpublished(ctx, q.account); err != nil {
		return TestObligations{}, err
	}
	if groups != nil {
		report.CommandGroups = slices.Clone(groups.commands)
		report.Orders = slices.Clone(groups.orders)
		for _, g := range report.Orders {
			report.NonterminalOrders += g.Count
		}
		for _, g := range report.CommandGroups {
			report.UnresolvedCommandRows += g.Count
		}
		report.UnresolvedCommands = report.UnresolvedCommandRows > 0
	} else {
		if err = q.reviewUnresolvedCommands(ctx, prefix, &report); err != nil {
			return TestObligations{}, err
		}
		if err = q.reviewOpenOrders(ctx, prefix, &report); err != nil {
			return TestObligations{}, err
		}
	}
	if err = q.reviewCancels(ctx, prefix, &report); err != nil {
		return TestObligations{}, err
	}
	return report, nil
}

// Count archive entries, not orders or distinct IDs. A matching reply can
// be partial, accepted or unknown; it is not evidence of a final outcome.
func (q *TestReceiptQuery) reviewUnresolvedCommands(ctx context.Context, prefix string, report *TestObligations) error {
	rows, err := q.tx.QueryContext(ctx, `SELECT to_char(c.received_at AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD'),
		c.stream_role,coalesce(c.action,''),
		EXISTS (SELECT 1 FROM raw_stream_messages r
			WHERE r.stream_key=$1||':reply' AND r.stream_role='reply' AND r.direction='out'
			AND r.message_type='reply' AND r.parse_error IS NULL AND r.account_id=c.account_id
			AND r.action=c.action AND r.body->>'action'=c.action AND c.message_id<>''
			AND r.origin_message_id=c.message_id AND r.body->>'origin_message_id'=c.message_id),
		count(*)
		FROM (`+unresolvedCommandRows+`) c
		GROUP BY 1,2,3,4 ORDER BY 1,2,3,4`, prefix, false)
	if err != nil {
		return err
	}
	defer rows.Close()
	report.CommandGroups = []TestCommandGroup{}
	for rows.Next() {
		var g TestCommandGroup
		if err := rows.Scan(&g.ArchiveDay, &g.Role, &g.Action, &g.ReplyObserved, &g.Count); err != nil {
			return err
		}
		report.CommandGroups = append(report.CommandGroups, g)
		report.UnresolvedCommandRows += g.Count
	}
	report.UnresolvedCommands = report.UnresolvedCommandRows > 0
	return rows.Err()
}

// Count each order once, even if its reply was delivered more than once.
// Use the archive's Shanghai date as in migration 27. A batch rejection is
// not proof that any individual order is terminal.
func (q *TestReceiptQuery) reviewOpenOrders(ctx context.Context, prefix string, report *TestObligations) error {
	rows, err := q.tx.QueryContext(ctx, `SELECT to_char(o.trade_date,'YYYY-MM-DD'),o.status,
		EXISTS (SELECT 1 FROM raw_stream_messages c JOIN raw_stream_messages r
			ON r.origin_message_id=c.body->>'message_id' AND r.account_id=c.account_id AND r.action=c.action
			WHERE c.account_id=o.account_id AND c.body->>'message_id'=o.origin_message_id AND o.origin_message_id<>''
			AND (c.received_at AT TIME ZONE 'Asia/Shanghai')::date=o.trade_date
			AND c.stream_key=$1||':cmd.trade' AND c.stream_role='cmd.trade' AND c.direction='in'
			AND c.message_type='command' AND c.action='order.batch.submit' AND c.parse_error IS NULL AND c.body=c.body_text::jsonb
			AND c.body->>'action'=c.action AND c.body#>>'{payload,account_id}'=o.account_id
			AND c.body#>'{payload,orders}' @> jsonb_build_array(jsonb_build_object('gateway_order_id',o.gateway_order_id))
			AND r.stream_key=$1||':reply' AND r.stream_role='reply' AND r.direction='out' AND r.parse_error IS NULL
			AND r.message_type='reply' AND r.status='rejected' AND r.code='BROKER_NOT_READY' AND r.body=r.body_text::jsonb
			AND r.body#>>'{routing,env}'='test' AND r.body#>>'{routing,broker_id}'='huaxin'
			AND 'relay:test:v1:huaxin:'||(r.body#>>'{routing,gateway_id}')=$1
			AND r.body->>'action'=r.action AND r.body->>'origin_message_id'=o.origin_message_id
			AND r.body->>'status'=r.status AND r.body->>'code'=r.code AND r.body#>>'{routing,account_id}'=o.account_id),
		EXISTS (SELECT 1 FROM order_events e WHERE e.account_id=o.account_id AND e.trade_date=o.trade_date
			AND e.gateway_order_id=o.gateway_order_id AND e.stream_key=$1||':event'),
		EXISTS (SELECT 1 FROM test_legacy_order_resolutions h WHERE h.environment='test'
			AND h.order_pk=o.order_pk AND h.account_id=o.account_id AND h.trade_date=o.trade_date
			AND h.gateway_order_id=o.gateway_order_id),count(*)
		FROM orders o WHERE o.account_id=$2 AND NOT o.is_terminal
		GROUP BY 1,2,3,4,5 ORDER BY 1,2,3,4,5`, prefix, q.account)
	if err != nil {
		return err
	}
	defer rows.Close()
	report.Orders = []TestOrderGroup{}
	for rows.Next() {
		var g TestOrderGroup
		if err := rows.Scan(&g.Day, &g.Status, &g.RejectedBatchMember, &g.OrderEventRecorded, &g.PriorResolution, &g.Count); err != nil {
			return err
		}
		report.Orders = append(report.Orders, g)
		report.NonterminalOrders += g.Count
	}
	return rows.Err()
}

func (q *TestReceiptQuery) reviewCancels(ctx context.Context, prefix string, report *TestObligations) error {
	// The target's ledger state is not evidence that this particular cancel
	// caused it. Keep every unresolved attempt, even when both IDs match.
	rows, err := q.tx.QueryContext(ctx, `WITH attempts AS (
		SELECT a.*,o.status AS target_status,o.is_terminal AS target_terminal,
			CASE
				WHEN o.order_pk IS NULL THEN 'missing'
				WHEN (a.order_id>0 AND o.order_id>0 AND a.order_id<>o.order_id)
					OR (btrim(a.order_stream_id)<>'' AND btrim(o.order_stream_id)<>'' AND a.order_stream_id<>o.order_stream_id)
					THEN 'conflict'
				WHEN a.order_id>0 AND a.order_id=o.order_id AND btrim(a.order_stream_id)<>''
					AND a.order_stream_id=o.order_stream_id THEN 'matched'
				ELSE 'incomplete'
			END AS target_match
		FROM order_cancel_attempts a
		LEFT JOIN orders o ON o.account_id=a.account_id AND o.trade_date=a.trade_date AND o.gateway_order_id=a.gateway_order_id
		WHERE a.account_id=$2 AND (a.reconciliation_required OR a.status IN ('timeout','outcome_unknown'))
	)
	SELECT to_char(a.trade_date,'YYYY-MM-DD'),a.status,
		EXISTS (SELECT 1 FROM raw_stream_messages c WHERE c.stream_key=$1||':cmd.trade'
			AND c.account_id=a.account_id AND c.stream_role='cmd.trade' AND c.direction='in'
			AND c.message_type='command' AND (c.received_at AT TIME ZONE 'Asia/Shanghai')::date=a.trade_date
			AND c.parse_error IS NULL AND c.body=c.body_text::jsonb AND c.action='order.cancel'
			AND c.body->>'action'=c.action AND c.body->>'message_id'=a.origin_message_id AND a.origin_message_id<>''
			AND c.body#>>'{payload,account_id}'=a.account_id AND c.body#>>'{payload,gateway_order_id}'=a.gateway_order_id),
		coalesce(a.code='ORDER_NOT_FOUND',false),a.target_match,
		CASE WHEN a.target_match='matched' THEN a.target_status ELSE '' END,
		CASE WHEN a.target_match='matched' THEN a.target_terminal END,
		count(*) FROM attempts a
		GROUP BY 1,2,3,4,5,6,7 ORDER BY 1,2,3,4,5,6,7`, prefix, q.account)
	if err != nil {
		return err
	}
	defer rows.Close()
	report.Cancellations = []TestCancelGroup{}
	for rows.Next() {
		var g TestCancelGroup
		if err := rows.Scan(&g.Day, &g.Status, &g.CommandMatched, &g.OrderNotFound, &g.TargetMatch,
			&g.TargetStatus, &g.TargetTerminal, &g.Count); err != nil {
			return err
		}
		report.Cancellations = append(report.Cancellations, g)
		report.UnresolvedCancellations += g.Count
	}
	return rows.Err()
}
