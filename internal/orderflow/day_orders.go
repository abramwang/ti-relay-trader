package orderflow

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

type dayOrderReader interface {
	DayOrderEvidence(context.Context, ledger.BrokerCloseRoute, string, []string) (ledger.DayOrderCapture, error)
}

type closeKey struct{ account, day string }

// S is also used for other instruments (including repos and listed funds).
// Limit this projection to the ordinary equity segments; unknown instruments
// and non-day validity must keep the original order state.
func ordinaryDayStock(o trading.Order) bool {
	if !dayOrderCandidate(o) || len(o.Symbol) != 6 || strings.Trim(o.Symbol, "0123456789") != "" {
		return false
	}
	switch o.Exchange {
	case trading.ExchangeSH:
		return strings.HasPrefix(o.Symbol, "60") || strings.HasPrefix(o.Symbol, "688") || strings.HasPrefix(o.Symbol, "689")
	case trading.ExchangeSZ:
		return strings.HasPrefix(o.Symbol, "00") || strings.HasPrefix(o.Symbol, "300") || strings.HasPrefix(o.Symbol, "301")
	case trading.ExchangeBJ:
		return strings.HasPrefix(o.Symbol, "92") || strings.HasPrefix(o.Symbol, "43") || strings.HasPrefix(o.Symbol, "8")
	}
	return false
}

func dayOrderCandidate(o trading.Order) bool {
	// Huaxin also reports open partial fills as dealt. Only the combination
	// with a positive remainder and verified individual fills may expire.
	if o.Status == trading.OrderStatusPartiallyFilled && o.CumFilledQty > 0 && o.AdapterStatusCode == -8 && strings.EqualFold(o.AdapterStatusName, "dealt") {
		return !o.IsTerminal && o.BusinessType == trading.BusinessTypeStock && o.GatewayStatus == trading.GatewayStatusWorking &&
			o.LeavesQty > 0 && o.OrderQty-o.CumFilledQty == o.LeavesQty
	}
	return trading.IsQueuedDayOrderExpiryCandidate(o)
}

func (s *Service) dayOrderReader() dayOrderReader {
	prod := s.cfg.Service.Environment == config.EnvironmentProduction && !s.registeredProduction()
	paper := s.cfg.Service.Environment == config.EnvironmentTest && s.cfg.Redis.Env == "test"
	if !prod && !paper {
		return nil
	}
	r, _ := s.ledger.(dayOrderReader)
	return r
}

// The ordinary simulator uses S for both stock and secondary-market ETF
// orders. Creation/redemption, repos and the independent 7x24 clock are not
// covered by the exchange-day rule.
func paperDaySecurity(o trading.Order) bool {
	if o.Status != trading.OrderStatusWorking && o.Status != trading.OrderStatusPartiallyFilled {
		return false
	}
	if ordinaryDayStock(o) {
		return true
	}
	if !dayOrderCandidate(o) || len(o.Symbol) != 6 || strings.Trim(o.Symbol, "0123456789") != "" {
		return false
	}
	return (o.Exchange == trading.ExchangeSZ && strings.HasPrefix(o.Symbol, "15")) ||
		(o.Exchange == trading.ExchangeSH && strings.HasPrefix(o.Symbol, "5"))
}

func (s *Service) applyDayEnd(ctx context.Context, orders []trading.Order) error {
	reader := s.dayOrderReader()
	if reader == nil {
		return nil
	}
	now := s.clock.Now()
	paper := s.cfg.Service.Environment == config.EnvironmentTest
	candidate := ordinaryDayStock
	if paper {
		candidate = paperDaySecurity
	}
	groups := make(map[closeKey][]int)
	for i, o := range orders {
		if !candidate(o) {
			continue
		}
		key := closeKey{o.AccountID, o.TradeDate}
		groups[key] = append(groups[key], i)
	}
	for k, indices := range groups {
		a, ok := s.cfg.AccountRoute(k.account)
		if !ok || a.BrokerID != "huaxin" {
			continue
		}
		if paper {
			if a.CounterTradeDate || a.AccountID != a.GatewayID || a.StreamPrefix != "relay:test:v1:huaxin:"+a.AccountID {
				continue
			}
		} else if a.Simulated || a.StreamPrefix != "relay:prod:v1:huaxin:"+a.GatewayID {
			continue
		}
		closeAt := timeutil.AShareTradingDayClose(k.day)
		if closeAt.IsZero() || now.Before(closeAt) {
			continue
		}
		route := ledger.BrokerCloseRoute{AccountID: k.account, BrokerID: a.BrokerID, GatewayID: a.GatewayID, NativeAccountID: a.NativeAccountID, ReplyStream: a.StreamPrefix + ":reply"}
		ids := make([]string, 0, len(indices))
		for _, i := range indices {
			ids = append(ids, orders[i].GatewayOrderID)
		}
		c, err := reader.DayOrderEvidence(ctx, route, k.day, ids)
		if err != nil {
			return err
		}
		var captured capturedDay
		var verified bool
		if !paper {
			captured, verified = decodeDayCapture(c, route, k.day)
		}
		for _, i := range indices {
			o := &orders[i]
			d := &trading.OrderDayEnd{
				Reason: "pending_review", CaptureRunID: c.RunID,
				OrderQueryID: c.Orders.MessageID, FillQueryID: c.Fills.MessageID,
				RawStatus: o.Status, RawLeavesQty: o.LeavesQty, RawCancelledQty: o.CancelledQty,
			}
			o.DayEnd = d
			if paper {
				event := c.PaperEvents[o.GatewayOrderID]
				d.Basis, d.OrderEventID = "simulation_day_rule", event.ID
				if event.ID == "" || o.OrderID <= 0 || o.OrderStreamID == "" || event.Order.Status != o.Status ||
					o.OriginMessageID == "" || o.OriginMessageID != event.Order.OriginMessageID ||
					!matchesDayOrder(*o, event.Order, c, closeAt) {
					continue
				}
			} else if !verified || !captured.matches(*o, c, closeAt) {
				continue
			}
			d.Reason = "day_end_expired"
			o.Status, o.IsTerminal = trading.OrderStatusCancelled, true
			o.CancelledQty, o.LeavesQty = o.LeavesQty, 0
			o.TerminalAt = closeAt
		}
	}
	return nil
}

type capturedDay struct {
	orders map[string]trading.Order
	fills  map[string]map[string]ledger.DayOrderTrade
}

type closePage struct {
	Routing redisstream.Routing `json:"routing"`
	Day     string              `json:"trade_date"`
	Session string              `json:"counter_session_id"`
	Adapter struct {
		Session string `json:"counter_session_id"`
	} `json:"adapter_context"`
	Chunk struct {
		Last *bool `json:"is_last"`
	} `json:"chunk"`
	Payload struct {
		Session string `json:"counter_session_id"`
		Count   *int   `json:"item_count"`
		Items   []struct {
			Account   string                `json:"account_id"`
			Day       string                `json:"trade_date"`
			Cum       *int64                `json:"cum_filled_qty"`
			Leaves    *int64                `json:"leaves_qty"`
			Terminal  bool                  `json:"is_terminal"`
			Status    trading.OrderStatus   `json:"status"`
			Gateway   trading.GatewayStatus `json:"gateway_status"`
			Validity  json.RawMessage       `json:"time_in_force"`
			Withdrawn int64                 `json:"withdrawn_qty"`
		} `json:"items"`
	} `json:"payload"`
}

// Require both complete raw page sets. Decode through the worker projection,
// without its order-summary fill synthesis. The envelope's routing must be
// explicit: DecodeEntry alone can infer missing fields from a stream name.
func decodeDayCapture(c ledger.DayOrderCapture, r ledger.BrokerCloseRoute, day string) (capturedDay, bool) {
	var empty capturedDay
	if c.RunID == "" || len(c.Orders.Bodies) == 0 || len(c.Fills.Bodies) == 0 {
		return empty, false
	}
	out := capturedDay{map[string]trading.Order{}, map[string]map[string]ledger.DayOrderTrade{}}
	if c.NativeAccountID != "" {
		if r.NativeAccountID != "" && r.NativeAccountID != c.NativeAccountID {
			return empty, false
		}
		r.NativeAccountID = c.NativeAccountID
	}
	seen := map[string]bool{}
	seenOrders := map[string]bool{}
	session := ""
	sameDay := func(s string) bool { return s == day || s == strings.ReplaceAll(day, "-", "") }
	route := redisstream.Routing{Env: "prod", BrokerID: r.BrokerID, GatewayID: r.GatewayID, AccountID: r.AccountID}
	for _, query := range []struct {
		action string
		pages  ledger.DayOrderPages
	}{{redisstream.ActionOrderList, c.Orders}, {redisstream.ActionFillList, c.Fills}} {
		for i, body := range query.pages.Bodies {
			var page closePage
			last := i == len(query.pages.Bodies)-1
			if ledger.ValidateCurrentBaselineSourceJSON(body) != nil || json.Unmarshal(body, &page) != nil ||
				page.Routing != route || page.Chunk.Last == nil || *page.Chunk.Last != last || page.Payload.Items == nil || (page.Day != "" && !sameDay(page.Day)) {
				return empty, false
			}
			if page.Payload.Count != nil && *page.Payload.Count != len(page.Payload.Items) {
				return empty, false
			}
			for _, id := range []string{page.Session, page.Adapter.Session, page.Payload.Session} {
				if id != "" {
					if session != "" && session != id {
						return empty, false
					}
					session = id
				}
			}
			for _, item := range page.Payload.Items {
				if item.Account != "" && item.Account != r.AccountID && item.Account != r.NativeAccountID {
					return empty, false
				}
				if item.Day != "" && !sameDay(item.Day) {
					return empty, false
				}
			}
			e, err := redisstream.DecodeEntry(r.ReplyStream, "", map[string]any{"body": string(body)})
			if err != nil || e.Action != query.action || e.OriginMessageID != query.pages.MessageID || e.MessageID == "" || seen[e.MessageID] ||
				(e.RequestID != "" && e.RequestID != query.pages.RequestID) ||
				e.ProducedAt.Before(c.StartedAt) || e.ProducedAt.After(c.CapturedAt) || (e.Status == "completed") != last || (e.Code != "" && e.Code != "OK") {
				return empty, false
			}
			seen[e.MessageID] = true
			orders, fills, _, err := redisstream.DecodeTradeQueryRecords(e)
			if err != nil || len(orders)+len(fills) != len(page.Payload.Items) {
				return empty, false
			}
			for index, o := range orders {
				item := page.Payload.Items[index]
				if o.AccountID != r.AccountID || o.GatewayOrderID == "" || seenOrders[o.GatewayOrderID] {
					return empty, false
				}
				seenOrders[o.GatewayOrderID] = true
				// A normalized row may infer a status or a date. Only an explicit
				// nonterminal observation with an independently dated order can
				// prove expiry. Keep all other IDs reserved to reject duplicates.
				var tif string
				partial := item.Gateway == "partially_filled" && o.Status == trading.OrderStatusPartiallyFilled && o.CumFilledQty > 0
				if item.Terminal || (item.Gateway != trading.GatewayStatusWorking && !partial) || item.Cum == nil || item.Leaves == nil || item.Withdrawn != 0 ||
					(item.Status != "" && item.Status != trading.OrderStatusAccepted && item.Status != trading.OrderStatusWorking && item.Status != trading.OrderStatusPartiallyFilled) ||
					(item.Status == trading.OrderStatusPartiallyFilled && *item.Cum == 0) ||
					(item.Validity != nil && (json.Unmarshal(item.Validity, &tif) != nil || !strings.EqualFold(tif, "day"))) ||
					(item.Day == "" && o.CreatedAt.In(timeutil.Location()).Format("2006-01-02") != day) {
					continue
				}
				out.orders[o.GatewayOrderID] = o
			}
			for index, f := range fills {
				if page.Payload.Items[index].Day == "" && f.MatchedAt.In(timeutil.Location()).Format("2006-01-02") != day {
					return empty, false
				}
				if f.AccountID != r.AccountID || f.GatewayOrderID == "" || f.FillID == "" || strings.HasPrefix(f.FillID, "relay-summary:") || f.Qty <= 0 {
					return empty, false
				}
				group := out.fills[f.GatewayOrderID]
				if group == nil {
					group = map[string]ledger.DayOrderTrade{}
					out.fills[f.GatewayOrderID] = group
				}
				if _, exists := group[f.FillID]; exists {
					return empty, false
				}
				group[f.FillID] = ledger.DayOrderTrade{ID: f.FillID, Symbol: f.Symbol, Exchange: string(f.Exchange), Side: string(f.TradeSide), Qty: f.Qty, Price: f.Price}
			}
		}
	}
	return out, true
}

func (d capturedDay) matches(o trading.Order, c ledger.DayOrderCapture, closeAt time.Time) bool {
	id := o.GatewayOrderID
	p, found := d.orders[id]
	if !found || !matchesDayOrder(o, p, c, closeAt) {
		return false
	}
	actual := map[string]ledger.DayOrderTrade{}
	for _, f := range c.Trades[id] {
		actual[f.ID] = f
	}
	return len(actual) == len(c.Trades[id]) && maps.Equal(actual, d.fills[id])
}

func matchesDayOrder(o, p trading.Order, c ledger.DayOrderCapture, closeAt time.Time) bool {
	id := o.GatewayOrderID
	if c.Blocked[id] || !dayOrderCandidate(p) || o.LastUpdatedAt.After(c.CapturedAt) ||
		(o.Status == trading.OrderStatusPartiallyFilled && o.CumFilledQty == 0) ||
		o.RejectCode != "" || p.RejectCode != "" || o.AdapterContext["relay_trade_date_normalized"] == true || p.AdapterContext["relay_trade_date_normalized"] == true ||
		o.AccountID != p.AccountID || o.Symbol != p.Symbol || o.TradeSide != p.TradeSide || o.Exchange != p.Exchange || !o.Exchange.Valid() ||
		(o.TradeSide != trading.TradeSideBuy && o.TradeSide != trading.TradeSideSell) || o.LimitPrice != p.LimitPrice ||
		o.OrderID != p.OrderID || o.OrderStreamID != p.OrderStreamID || o.OrderQty != p.OrderQty ||
		!strings.EqualFold(o.AdapterStatusName, p.AdapterStatusName) || o.AdapterStatusCode != p.AdapterStatusCode ||
		(o.CounterSessionID != "" && p.CounterSessionID != "" && o.CounterSessionID != p.CounterSessionID) ||
		o.CumFilledQty != p.CumFilledQty || o.LeavesQty != p.LeavesQty || o.CumFilledQty < 0 || o.OrderQty-o.CumFilledQty != o.LeavesQty ||
		o.CancelledQty != 0 || p.CancelledQty != 0 || o.InvalidQty != 0 || p.InvalidQty != 0 || !o.TerminalAt.IsZero() || !p.TerminalAt.IsZero() {
		return false
	}
	for _, row := range []trading.Order{o, p} {
		if row.CreatedAt.IsZero() || !row.CreatedAt.Before(closeAt) || row.CreatedAt.In(timeutil.Location()).Format("2006-01-02") != o.TradeDate {
			return false
		}
		if tif, exists := row.AdapterContext["time_in_force"]; exists {
			if value, ok := tif.(string); !ok || !strings.EqualFold(value, "day") {
				return false
			}
		}
	}
	left := o.CumFilledQty
	for _, f := range c.Trades[id] {
		if f.Symbol != o.Symbol || f.Exchange != string(o.Exchange) || f.Side != string(o.TradeSide) || f.Qty <= 0 || f.Qty > left {
			return false
		}
		left -= f.Qty
	}
	return left == 0
}

// A status filter is evaluated after projection. Its cursor counts the raw
// candidate rows consumed, not the shorter list returned to the caller.
func (s *Service) listWithDayStatus(ctx context.Context, q trading.OrderQuery, offset int) (ListOrdersResult, error) {
	out := ListOrdersResult{Query: q, Orders: []trading.Order{}}
	fetch := q
	fetch.Limit = maxOrderQueryLimit
	for {
		rows, err := s.ledger.ListOrders(ctx, fetch)
		if err != nil {
			return ListOrdersResult{}, err
		}
		if err = s.applyDayEnd(ctx, rows); err != nil {
			return ListOrdersResult{}, err
		}
		for _, o := range rows {
			if o.Status == q.Status {
				if out.Count == q.Limit {
					out.NextCursor = strconv.Itoa(offset)
					return out, nil
				}
				out.Orders = append(out.Orders, o)
				out.Count++
			}
			offset++
		}
		if len(rows) < fetch.Limit {
			return out, nil
		}
		fetch.Cursor = strconv.Itoa(offset)
	}
}
