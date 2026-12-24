package redisstream

import (
	"context"
	"errors"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

// Some simulation fill pages carry only the calendar day. Never infer the
// broker day from the query, a later heartbeat, or the latest order.
func (e EntryEnvelope) bindTestFillDays(ctx context.Context, w LedgerWriter, fills []trading.Fill, items []fillPayload) error {
	if !e.huaxinTestAccount(e.Routing.AccountID) || e.Action != ActionFillList {
		return nil
	}
	var gateways []string
	keys := make(map[int]ledger.HuaxinFillOrderKey)
	for i, f := range fills {
		if f.AccountID != e.Routing.AccountID {
			return errors.New("Huaxin TEST fill page account mismatch")
		}
		if f.OrderID <= 0 || f.OrderStreamID == "" || f.GatewayOrderID == "" {
			continue
		}
		d, err := parseCompactTradeDate(items[i].TradeDate)
		if err != nil {
			continue
		}
		keys[i] = ledger.HuaxinFillOrderKey{Gateway: f.GatewayOrderID, Stream: strings.TrimSpace(f.OrderStreamID),
			OrderID: f.OrderID, Symbol: f.Symbol, Exchange: string(f.Exchange), Side: string(f.TradeSide), ReportedDay: d.Format(time.DateOnly)}
		gateways = append(gateways, f.GatewayOrderID)
	}
	if len(gateways) == 0 {
		return nil
	}
	days, err := w.TestFillOrderDays(ctx, e.Routing.AccountID, gateways)
	if err != nil {
		return err
	}
	for i, key := range keys {
		day, ok := days[key]
		if !ok {
			continue
		}
		f := &fills[i]
		if day == "" || (stringFromMap(items[i].AdapterContext, "broker_trade_date") != "" && day != f.TradeDate) {
			return errors.New("ambiguous or conflicting Huaxin TEST fill order day")
		}
		if key.ReportedDay == day || f.TradeDate == day {
			continue
		}
		f.AdapterContext = mergeContextMaps(f.AdapterContext, map[string]any{
			"relay_trade_date_source": "matched_order_broker_trade_date", "relay_reported_trade_date": f.TradeDate,
		})
		f.TradeDate = day
	}
	return nil
}

// A test receipt can arrive before publication bookkeeping completes. Bind
// only to its dispatched origin, never to the latest heartbeat or order row.
func (e *EntryEnvelope) loadSubmissionDays(ctx context.Context, writer LedgerWriter) error {
	if e.OriginMessageID == "" || !e.huaxinTestAccount(e.Routing.AccountID) {
		return nil
	}
	event := e.EventType == "order.event" || e.EventType == "fill.event"
	reply := e.MessageType == "reply" && (e.Action == ActionOrderBatchSubmit ||
		(e.Action == ActionOrderSubmit && (e.Status == "failed" || e.Status == "rejected")))
	if !event && !reply {
		return nil
	}
	stream := strings.TrimSuffix(e.Stream, roleFromStream(e.Stream)) + SuffixCmdTrade
	days, err := writer.TestSubmissionDays(ctx, e.Routing.AccountID, stream, e.OriginMessageID)
	e.submissionDays = days
	return err
}

// R3 may put the local calendar date in trade_date, with the simulator's
// TradingDay only in broker_trade_date and only after the first acceptance.
func (e EntryEnvelope) huaxinTradeDate(account, gateway, reported string, item map[string]any) (string, map[string]any, error) {
	if !e.huaxinTestAccount(e.Routing.AccountID) {
		return reported, nil, nil
	}
	if account != e.Routing.AccountID {
		return "", nil, errors.New("Huaxin TEST callback account mismatch")
	}
	day, source := e.submissionDays[gateway], "submitted_trade_date"
	if e.submissionDays != nil && (day == "" || (e.GatewayOrderID != "" && e.GatewayOrderID != gateway)) {
		return "", nil, errors.New("Huaxin TEST callback does not match submitted order")
	}
	contexts := []map[string]any{item}
	// A query page may contain many orders. Its envelope isn't row evidence.
	if !strings.HasSuffix(e.Action, ".query") {
		contexts = append(contexts, e.AdapterContext)
	}
	for _, values := range contexts {
		if values["broker_trade_date"] == nil || values["broker_trade_date"] == "" {
			continue
		}
		native, err := parseCompactTradeDate(stringFromMap(values, "broker_trade_date"))
		if err != nil || native.Year() == 0 {
			return "", nil, errors.New("invalid Huaxin TEST broker_trade_date")
		}
		if day != "" && day != native.Format(time.DateOnly) {
			return "", nil, errors.New("conflicting Huaxin TEST broker and order trading days")
		}
		day, source = native.Format(time.DateOnly), "broker_trade_date"
	}
	if day == "" {
		return reported, nil, nil
	}
	extra := map[string]any{"relay_trade_date_source": source}
	if d, err := parseCompactTradeDate(reported); reported != "" && (err != nil || d.Format(time.DateOnly) != day) {
		extra["relay_reported_trade_date"] = reported
	}
	return day, extra, nil
}
