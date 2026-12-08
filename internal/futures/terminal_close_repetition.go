package futures

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// This is a warning-only observation of distinct published single orders.
// No SDK call, broker acceptance, fill or permission is inferred from it.
type CloseRepetitionActivity struct {
	RepeatedCount int64                  `json:"repeated_count"`
	Groups        []CloseRepetitionGroup `json:"groups"`
}

type CloseRepetitionGroup struct {
	Symbol     string                 `json:"symbol"`
	Exchange   string                 `json:"exchange"`
	TradeSide  string                 `json:"trade_side"`
	OffsetType string                 `json:"offset_type"`
	HedgeType  string                 `json:"hedge_type"`
	OrderQty   Count                  `json:"order_qty"`
	LimitPrice Price                  `json:"limit_price"`
	Orders     []CloseRepetitionOrder `json:"orders"`
}

type CloseRepetitionOrder struct {
	CommandID      int64     `json:"command_id"`
	GatewayOrderID string    `json:"gateway_order_id"`
	PublishedAt    time.Time `json:"published_at"`
}

func readCloseRepetition(ctx context.Context, tx *sql.Tx, a TerminalAccountConfig, day string) (*CloseRepetitionActivity, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.command_id,c.body,c.body_sha256,p.finished_at
		FROM futures_test_trade_publications p JOIN futures_commands c USING(command_id)
		WHERE c.route_key=$1 AND c.stream_suffix='cmd.trade'
		AND p.action='order.submit' AND p.state='published'
		AND p.target_json->'target'->>'source_id'=$2
		AND p.target_json->'target'->>'trade_date'=$3
		ORDER BY c.command_id DESC`, string(commandRouteBytes(a.Scope.Route)), a.SourceID, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &CloseRepetitionActivity{Groups: []CloseRepetitionGroup{}}
	groups := map[string]int{}
	for rows.Next() {
		var raw []byte
		var digest string
		var order CloseRepetitionOrder
		if err := rows.Scan(&order.CommandID, &raw, &digest, &order.PublishedAt); err != nil {
			return nil, err
		}
		command, err := decodeSubmitSyntax(raw, a.Scope.Route.AccountID, "")
		if err != nil || commandDigest(raw) != digest || command.Action != "order.submit" || len(command.Orders) != 1 {
			return nil, fmt.Errorf("invalid published close observation")
		}
		intent := command.Orders[0]
		if intent.OffsetType == "O" {
			continue
		}
		if intent.TradeDate != day {
			return nil, fmt.Errorf("published close day mismatch")
		}
		order.GatewayOrderID = intent.GatewayOrderID
		key, price := repetitionIntentKey(intent)
		if i, ok := groups[key]; ok {
			out.Groups[i].Orders = append(out.Groups[i].Orders, order)
			out.RepeatedCount++
		} else {
			groups[key] = len(out.Groups)
			out.Groups = append(out.Groups, CloseRepetitionGroup{intent.Symbol, intent.Exchange, intent.TradeSide, intent.OffsetType, intent.HedgeType, intent.OrderQty, price, []CloseRepetitionOrder{order}})
		}
	}
	return out, rows.Err()
}

func repetitionIntentKey(intent SubmitIntent) (string, Price) {
	// Preserve exact decimal equality, without binary floating-point rounding.
	price := string(intent.LimitPrice)
	if strings.Contains(price, ".") {
		price = strings.TrimSuffix(strings.TrimRight(price, "0"), ".")
	}
	return fmt.Sprintf("%q", []string{intent.Symbol, intent.Exchange, intent.TradeSide, intent.OffsetType, intent.HedgeType, fmt.Sprint(intent.OrderQty), price}), Price(price)
}
