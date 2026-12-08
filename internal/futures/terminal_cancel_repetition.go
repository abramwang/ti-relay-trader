package futures

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

type CancelRepetitionActivity struct {
	RepeatedCount int64                   `json:"repeated_count"`
	Groups        []CancelRepetitionGroup `json:"groups"`
	Error         string                  `json:"error,omitempty"`
}

type CancelRepetitionGroup struct {
	Symbol     string                  `json:"symbol"`
	Exchange   string                  `json:"exchange"`
	TradeSide  string                  `json:"trade_side"`
	OffsetType string                  `json:"offset_type"`
	HedgeType  string                  `json:"hedge_type"`
	OrderQty   Count                   `json:"order_qty"`
	LimitPrice Price                   `json:"limit_price"`
	Cancels    []CancelRepetitionOrder `json:"cancels"`
}

type CancelRepetitionOrder struct {
	CommandID      int64     `json:"command_id"`
	CancelID       string    `json:"cancel_id"`
	GatewayOrderID string    `json:"gateway_order_id"`
	PublishedAt    time.Time `json:"published_at"`
}

// Match the original order quantity/price, not the changing unfilled remainder.
// Distinct published cancel commands count; retries of one command do not.
func readCancelRepetition(ctx context.Context, tx *sql.Tx, a TerminalAccountConfig, day string) (*CancelRepetitionActivity, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.command_id,c.body,c.body_sha256,c.scope_json,p.finished_at,
		parent.body,parent.body_sha256,parent.scope_json,
		COALESCE(pp.state='published' AND pp.target_json->'target'->>'source_id'=$2
		AND pp.target_json->'target'->>'trade_date'=$3,false)
		FROM futures_test_trade_publications p JOIN futures_commands c USING(command_id)
		LEFT JOIN futures_command_reservations r ON r.route_key=c.route_key AND r.kind='gateway'
		AND r.trade_date=$3 AND r.identity=convert_from(c.body,'UTF8')::jsonb->'payload'->>'gateway_order_id'
		LEFT JOIN futures_commands parent ON parent.command_id=r.command_id AND parent.route_key=c.route_key
		LEFT JOIN futures_test_trade_publications pp ON pp.command_id=parent.command_id
		WHERE c.route_key=$1 AND c.stream_suffix='cmd.trade' AND p.action='order.cancel' AND p.state='published'
		AND p.target_json->'target'->>'source_id'=$2 AND p.target_json->'target'->>'trade_date'=$3
		ORDER BY c.command_id DESC`, string(commandRouteBytes(a.Scope.Route)), a.SourceID, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &CancelRepetitionActivity{Groups: []CancelRepetitionGroup{}}
	groups := map[string]int{}
	for rows.Next() {
		var raw, scopeRaw, parentRaw, parentScopeRaw []byte
		var digest string
		var parentDigest sql.NullString
		var published bool
		var cancel CancelRepetitionOrder
		if err := rows.Scan(&cancel.CommandID, &raw, &digest, &scopeRaw, &cancel.PublishedAt, &parentRaw, &parentDigest, &parentScopeRaw, &published); err != nil {
			return nil, err
		}
		command, err := DecodeCommand(raw, a.Scope, "cmd.trade")
		var scope, parentScope CommandScope
		if err != nil || commandDigest(raw) != digest || command.Action != "order.cancel" || command.Cancel == nil || command.Cancel.TradeDate != day ||
			json.Unmarshal(scopeRaw, &scope) != nil || scope != a.Scope || !published || !parentDigest.Valid || commandDigest(parentRaw) != parentDigest.String ||
			json.Unmarshal(parentScopeRaw, &parentScope) != nil || parentScope != a.Scope {
			return nil, fmt.Errorf("invalid published cancel observation")
		}
		parent, err := decodeSubmitSyntax(parentRaw, a.Scope.Route.AccountID, day)
		if err != nil || parent.Action != "order.submit" || len(parent.Orders) != 1 || parent.Orders[0].GatewayOrderID != command.Cancel.GatewayOrderID {
			return nil, fmt.Errorf("cancel original order unavailable")
		}
		intent := parent.Orders[0]
		cancel.CancelID, cancel.GatewayOrderID = command.Cancel.CancelID, command.Cancel.GatewayOrderID
		key, price := repetitionIntentKey(intent)
		if i, ok := groups[key]; ok {
			out.Groups[i].Cancels = append(out.Groups[i].Cancels, cancel)
			out.RepeatedCount++
		} else {
			groups[key] = len(out.Groups)
			out.Groups = append(out.Groups, CancelRepetitionGroup{intent.Symbol, intent.Exchange, intent.TradeSide, intent.OffsetType, intent.HedgeType, intent.OrderQty, price, []CancelRepetitionOrder{cancel}})
		}
	}
	return out, rows.Err()
}
