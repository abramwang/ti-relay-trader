package futures

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"strings"
)

// Local event observations do not certify the incomplete full-account query.
func (r *TerminalReader) localOrders(ctx context.Context, a TerminalAccountConfig) ([]OrderRow, error) {
	view, err := r.localEventRows(ctx, a)
	if err != nil {
		return nil, err
	}
	return view.orders, nil
}

type terminalLocalEvents struct {
	orders      []OrderRow
	fills       []FillRow
	diagnostics []TerminalOrderDiagnostic
}

func (r *TerminalReader) localEventRows(ctx context.Context, a TerminalAccountConfig) (*terminalLocalEvents, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT i.body,i.body_sha256,c.body,c.body_sha256,c.scope_json,p.target_json,s.config_json,i.entry_id FROM futures_stream_inbox i JOIN futures_stream_receivers s USING(stream_key) JOIN futures_commands c ON convert_from(c.body,'UTF8')::jsonb->>'message_id'=convert_from(i.body,'UTF8')::jsonb->>'origin_message_id' JOIN futures_test_trade_publications p USING(command_id) WHERE i.stream_key=$1 AND c.route_key=$2 AND p.action='order.submit' AND p.state='published' AND i.state<>'quarantined' ORDER BY i.receipt_id LIMIT 10001`, strings.TrimSuffix(queryReplyStream(a.Scope.Route), "reply")+"event", string(commandRouteBytes(a.Scope.Route)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projections := map[string]*tradeProjection{}
	diagnostics := map[string]TerminalOrderDiagnostic{}
	count := 0
	for rows.Next() {
		count++
		if count > 10000 {
			return nil, ErrAuditCapacity
		}
		var raw, digest, cmdRaw, scopeRaw, targetRaw, sourceRaw []byte
		var cmdDigest, entryID string
		if err = rows.Scan(&raw, &digest, &cmdRaw, &cmdDigest, &scopeRaw, &targetRaw, &sourceRaw, &entryID); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		if !bytes.Equal(sum[:], digest) || commandDigest(cmdRaw) != cmdDigest {
			return nil, ErrStreamIdentity
		}
		var scope CommandScope
		var binding struct {
			Target TestQueryTarget `json:"target"`
		}
		if json.Unmarshal(scopeRaw, &scope) != nil || scope != a.Scope || json.Unmarshal(targetRaw, &binding) != nil || binding.Target.Validate() != nil {
			return nil, ErrStreamIdentity
		}
		var source StreamConfig
		if json.Unmarshal(sourceRaw, &source) != nil || source.Scope != scope || source.Role != "event" || source.SourceID != binding.Target.SourceID || (a.SourceID != "" && source.SourceID != a.SourceID) {
			return nil, ErrStreamIdentity
		}
		c, err := DecodeCommand(cmdRaw, scope, "cmd.trade")
		if err != nil {
			return nil, err
		}
		event, err := DecodeTradeEvent(raw, EventContext{Scope: TradeScope{Route: scope.Route, NativeBrokerID: scope.NativeBrokerID, InvestorID: scope.InvestorID, TradeDate: binding.Target.TradeDate}, ExpectedOrigin: &c.MessageID})
		if err != nil {
			return nil, err
		}
		session := ""
		if event.Order != nil {
			session = event.Order.CounterSessionID
		} else {
			session = event.Fill.CounterSessionID
		}
		if len(c.Orders) != 1 || session != binding.Target.CounterSessionID || !c.Orders[0].matches(event, c.SubmitCommand) {
			return nil, ErrStreamIdentity
		}
		day := binding.Target.TradeDate
		p := projections[day]
		if p == nil {
			p = newTradeProjection(TradeScope{Route: scope.Route, NativeBrokerID: scope.NativeBrokerID, InvestorID: scope.InvestorID, TradeDate: day})
			projections[day] = p
		}
		if event.Order != nil {
			p.order(*event.Order)
			if d := terminalOrderDiagnostic(event, entryID); d != nil {
				diagnostics[day+":"+event.Order.GatewayOrderID] = *d
			}
		} else {
			p.fill(commandDigest(raw), *event.Fill)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := &terminalLocalEvents{orders: []OrderRow{}, fills: []FillRow{}}
	for _, p := range projections {
		p.reconcile()
		if len(p.report.Conflicts) != 0 {
			return nil, ErrLocalProjectionConflict
		}
		for _, o := range p.report.Orders {
			result.orders = append(result.orders, o.Order)
			if d, ok := diagnostics[o.Order.TradeDate+":"+o.Order.GatewayOrderID]; ok && o.Order.GatewayStatus == "rejected" {
				result.diagnostics = append(result.diagnostics, d)
			}
		}
		for _, f := range p.report.Executions {
			result.fills = append(result.fills, f.Fill)
		}
	}
	sort.Slice(result.orders, func(i, j int) bool { return result.orders[i].GatewayOrderID > result.orders[j].GatewayOrderID })
	sort.Slice(result.diagnostics, func(i, j int) bool {
		return result.diagnostics[i].GatewayOrderID > result.diagnostics[j].GatewayOrderID
	})
	sort.Slice(result.fills, func(i, j int) bool { return result.fills[i].FillID > result.fills[j].FillID })
	return result, nil
}
