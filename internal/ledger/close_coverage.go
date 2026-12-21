package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"sort"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

// CloseCoverage compares a day's recorded executions with one published
// capture. No gaps observed is not proof of settlement or execution readiness.
type CloseCoverage struct {
	CaptureRunID      string           `json:"capture_run_id"`
	LastMatchedAt     string           `json:"last_matched_at,omitempty"`
	FillCount         int              `json:"fill_count"`
	FilledOrderCount  int              `json:"filled_order_count"`
	UnverifiedRows    int              `json:"unverified_rows"`
	Cash              CloseCutoff      `json:"cash"`
	FillReply         *FillReplyReview `json:"fill_reply"`
	Fees              *FeeReview       `json:"fees"`
	TimingOrFeeOrders int              `json:"timing_or_fee_orders"`
	OrderSamples      []CloseOrderGap  `json:"order_samples,omitempty"`
}

// OrderCheckCode is a display-only locator shared with Chronos. Never use a
// truncated digest to group fills, resolve an order or authorize a command.
func OrderCheckCode(id string) string {
	return baselineHash([]byte(id))[:12]
}

type CloseOrderGap struct {
	CheckCode      string `json:"check_code"`
	LastMatchedAt  string `json:"last_matched_at"`
	AfterCash      int    `json:"fills_after_cash,omitempty"`
	AfterFillReply int    `json:"fills_after_fill_reply,omitempty"`
	AfterFees      int    `json:"fills_after_fees,omitempty"`
	FeeGap         string `json:"fee_gap,omitempty"`
}

const closeOrderSampleLimit = 10

type FillReplyReview struct {
	CloseCutoff
	LedgerOnly       int              `json:"ledger_only"`
	ReplyOnly        int              `json:"reply_only"`
	ReplyOnlyOrders  int              `json:"reply_only_orders,omitempty"`
	ReplyOnlySamples []ReplyOnlyOrder `json:"reply_only_samples,omitempty"`
}

// These counts describe query rows, not economic executions. A missing
// symbol can overlap an ETF purchase or redemption on the same row.
type ReplyOnlyOrder struct {
	CheckCode      string `json:"check_code"`
	Rows           int    `json:"rows"`
	MissingSymbol  int    `json:"missing_symbol,omitempty"`
	ETFPurchases   int    `json:"etf_purchases,omitempty"`
	ETFRedemptions int    `json:"etf_redemptions,omitempty"`
}

type FeeReview struct {
	CloseCutoff
	OrdersWithoutCompleteFee int `json:"orders_without_complete_fee"`
}

type CloseCutoff struct {
	ObservedAt  string `json:"observed_at"`
	LaterFills  int    `json:"later_fills"`
	LaterOrders int    `json:"later_orders"`
}

type coverageKey struct{ order, id string }

type capturedFill struct {
	at            time.Time
	missingSymbol bool
	etfSide       trading.TradeSide
}

type capturedRows struct {
	at    time.Time
	fills map[coverageKey]capturedFill
	fees  map[string]time.Time // order ID -> last complete fee observation
}

type coveragePage struct {
	captureReplyHeader
	Request string `json:"request_id"`
	Code    string `json:"code"`
	Day     string `json:"trade_date"`
	Chunk   struct {
		Last *bool `json:"is_last"`
	} `json:"chunk"`
	Payload struct {
		Account string `json:"account_id"`
		Day     string `json:"trade_date"`
		FeeAt   string `json:"fee_as_of"`
		Count   *int   `json:"item_count"`
		Items   []struct {
			Account    string `json:"account_id"`
			Day        string `json:"trade_date"`
			Order      string `json:"gateway_order_id"`
			Fill       string `json:"fill_id"`
			Symbol     string `json:"symbol"`
			Business   string `json:"business_type"`
			Side       string `json:"trade_side"`
			MatchedAt  string `json:"matched_at"`
			FeeID      string `json:"fee_record_id"`
			Scope      string `json:"record_scope"`
			Source     string `json:"fee_source"`
			Complete   bool   `json:"fee_complete"`
			Associated bool   `json:"association_complete"`
			FeeAt      string `json:"fee_as_of"`
		} `json:"items"`
	} `json:"payload"`
}

// Compare against the original batch rather than the mutable latest fee
// rows. A later refresh must not silently repair an older observation.
func (c publishedCapture) readCoveragePages(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day, action, result string, t baselineQueryTerminal) (*capturedRows, error) {
	pages, err := c.readPages(ctx, tx, route, day, action, t)
	if err != nil || len(pages.Bodies) == 0 {
		return nil, err
	}
	return c.decodeCoveragePages(route, day, action, result, pages), nil
}

func (c publishedCapture) decodeCoveragePages(route BrokerCloseRoute, day, action, result string, pages DayOrderPages) *capturedRows {
	compactDay := strings.ReplaceAll(day, "-", "")
	sameDay := func(d string) bool { return d == "" || d == day || d == compactDay }
	matches := func(id, d string) bool {
		return (id == "" || id == route.AccountID || id == c.NativeAccountID) && sameDay(d)
	}
	out := &capturedRows{fills: map[coverageKey]capturedFill{}, fees: map[string]time.Time{}}
	seen := map[string]bool{}
	seenFees := map[string]bool{}
	rowCount := 0
	for i, body := range pages.Bodies {
		var page coveragePage
		last := i == len(pages.Bodies)-1
		if ValidateCurrentBaselineSourceJSON(body) != nil || json.Unmarshal(body, &page) != nil || page.Protocol != "relay.stream.v1" || page.MessageType != "reply" ||
			page.Action != action || page.ResultType != result || page.OriginMessageID != pages.MessageID || page.MessageID == "" || seen[page.MessageID] ||
			(page.Request != "" && page.Request != pages.RequestID) || page.Route.Env != "prod" || page.Route.AccountID != route.AccountID ||
			page.Route.GatewayID != route.GatewayID || page.Route.BrokerID != route.BrokerID || !sameDay(page.Day) ||
			!matches(page.Payload.Account, page.Payload.Day) || page.Chunk.Last == nil || *page.Chunk.Last != last ||
			(last && page.Status != "completed") || (!last && page.Status != "partial") || (page.Code != "" && page.Code != "OK") ||
			!captureBusinessTime("broker_close", day, page.ProducedAt) || page.ProducedAt.Before(c.StartedAt.Add(-2*time.Second)) || page.ProducedAt.After(c.CapturedAt) ||
			page.Payload.Items == nil || (page.Payload.Count != nil && *page.Payload.Count != len(page.Payload.Items)) {
			return nil
		}
		seen[page.MessageID] = true
		rowCount += len(page.Payload.Items)
		if rowCount > PositionBaselineMaxRows {
			return nil
		}
		if result == "fill_page" {
			out.at = page.ProducedAt
		} else if page.Payload.FeeAt != "" {
			at, err := time.Parse(time.RFC3339Nano, page.Payload.FeeAt)
			if err != nil || !captureBusinessTime("broker_close", day, at) {
				return nil
			}
			if at.After(out.at) {
				out.at = at
			}
		}
		for _, row := range page.Payload.Items {
			if !matches(row.Account, row.Day) {
				return nil
			}
			if result == "fill_page" {
				key := coverageKey{row.Order, row.Fill}
				if _, duplicate := out.fills[key]; row.Fill == "" || row.Order == "" || duplicate {
					return nil
				}
				at, _ := time.Parse(time.RFC3339Nano, row.MatchedAt)
				fill := capturedFill{at: at, missingSymbol: strings.TrimSpace(row.Symbol) == ""}
				if strings.TrimSpace(row.Business) == string(trading.BusinessTypeETF) {
					fill.etfSide = trading.TradeSide(strings.TrimSpace(row.Side))
				}
				out.fills[key] = fill
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, row.FeeAt)
			if row.FeeID == "" || seenFees[row.FeeID] || err != nil ||
				at.In(timeutil.Location()).Format("2006-01-02") != day || at.After(c.CapturedAt) {
				return nil
			}
			seenFees[row.FeeID] = true
			if at.After(out.at) {
				out.at = at
			}
			if row.Order != "" && (row.Scope == "order" || row.Scope == "") && row.Complete && row.Associated &&
				row.Source != "" && row.Source != "unavailable" && at.After(out.fees[row.Order]) {
				out.fees[row.Order] = at
			}
		}
	}
	if !captureBusinessTime("broker_close", day, out.at) || out.at.After(c.CapturedAt) {
		return nil
	}
	return out
}

type coverageFill struct {
	id, order string
	at        time.Time
}

func (r *FillReplyReview) summarizeReplyOnly(unmatched map[coverageKey]capturedFill) {
	r.ReplyOnly = len(unmatched)
	orders := make(map[string]ReplyOnlyOrder)
	var ids []string
	for key, fill := range unmatched {
		order, seen := orders[key.order]
		if !seen {
			ids = append(ids, key.order)
		}
		order.Rows++
		if fill.missingSymbol {
			order.MissingSymbol++
		}
		switch fill.etfSide {
		case trading.TradeSidePurchase:
			order.ETFPurchases++
		case trading.TradeSideRedemption:
			order.ETFRedemptions++
		}
		orders[key.order] = order
	}
	r.ReplyOnlyOrders = len(ids)
	sort.Slice(ids, func(i, j int) bool {
		a, b := orders[ids[i]].Rows, orders[ids[j]].Rows
		if a != b {
			return a > b
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids[:min(len(ids), closeOrderSampleLimit)] {
		order := orders[id]
		order.CheckCode = OrderCheckCode(id)
		r.ReplyOnlySamples = append(r.ReplyOnlySamples, order)
	}
}

func summarizeCoverage(day, runID string, cashAt time.Time, fills, fees *capturedRows, rows []coverageFill) *CloseCoverage {
	out := &CloseCoverage{CaptureRunID: runID, Cash: CloseCutoff{ObservedAt: baselineTime(cashAt)}}
	var unmatched map[coverageKey]capturedFill
	if fills != nil {
		unmatched = maps.Clone(fills.fills)
		out.FillReply = &FillReplyReview{CloseCutoff: CloseCutoff{ObservedAt: baselineTime(fills.at)}}
	}
	if fees != nil {
		out.Fees = &FeeReview{CloseCutoff: CloseCutoff{ObservedAt: baselineTime(fees.at)}}
	}
	type orderObservation struct {
		last time.Time
		gap  CloseOrderGap
	}
	orders := map[string]orderObservation{}
	var latest time.Time
	for _, f := range rows {
		// Summary rows have synthetic timestamps; created_at is a receipt
		// time and cannot establish whether a fill occurred after capture.
		if f.id == "" || strings.HasPrefix(f.id, "relay-summary:") || f.order == "" {
			out.UnverifiedRows++
			continue
		}
		// Matching identities need not have a usable execution clock.
		if fills != nil {
			key := coverageKey{f.order, f.id}
			if _, matched := fills.fills[key]; !matched {
				out.FillReply.LedgerOnly++
			} else {
				delete(unmatched, key)
			}
		}
		if f.at.IsZero() || f.at.In(timeutil.Location()).Format("2006-01-02") != day {
			out.UnverifiedRows++
			continue
		}
		out.FillCount++
		if f.at.After(latest) {
			latest = f.at
		}
		order := orders[f.order]
		if f.at.After(order.last) {
			order.last = f.at
		}
		if f.at.After(cashAt) {
			out.Cash.LaterFills++
			order.gap.AfterCash++
		}
		if fills != nil && f.at.After(fills.at) {
			out.FillReply.LaterFills++
			order.gap.AfterFillReply++
		}
		if fees != nil && f.at.After(fees.at) {
			out.Fees.LaterFills++
			order.gap.AfterFees++
		}
		orders[f.order] = order
	}
	if len(unmatched) > 0 {
		out.FillReply.summarizeReplyOnly(unmatched)
	}
	out.FilledOrderCount = len(orders)
	out.LastMatchedAt = baselineTime(latest)
	var affected []string
	for id, order := range orders {
		if order.gap.AfterCash > 0 {
			out.Cash.LaterOrders++
		}
		if order.gap.AfterFillReply > 0 {
			out.FillReply.LaterOrders++
		}
		if order.gap.AfterFees > 0 {
			out.Fees.LaterOrders++
		}
		if fees != nil && order.last.After(fees.fees[id]) {
			out.Fees.OrdersWithoutCompleteFee++
			order.gap.FeeGap = "no_complete_fee"
			if !fees.fees[id].IsZero() {
				order.gap.FeeGap = "before_last_fill"
			}
			orders[id] = order
		}
		if order.gap != (CloseOrderGap{}) {
			affected = append(affected, id)
		}
	}
	out.TimingOrFeeOrders = len(affected)
	sort.Slice(affected, func(i, j int) bool {
		a, b := orders[affected[i]].last, orders[affected[j]].last
		if a.Equal(b) {
			return affected[i] < affected[j]
		}
		return a.After(b)
	})
	for _, id := range affected[:min(len(affected), closeOrderSampleLimit)] {
		order := orders[id]
		order.gap.CheckCode = OrderCheckCode(id)
		order.gap.LastMatchedAt = baselineTime(order.last)
		out.OrderSamples = append(out.OrderSamples, order.gap)
	}
	return out
}

func (repo *Repository) ReviewCloseCoverage(ctx context.Context, route BrokerCloseRoute, day string) (*CloseCoverage, error) {
	db, ok := repo.exec.(*sql.DB)
	if !ok || !route.valid() || route.BrokerID != "huaxin" {
		return nil, ErrInvalidLedgerInput
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := repo.publishedDayCapture(ctx, tx, route, day)
	if err != nil || c.RunID == "" {
		return nil, err
	}
	fills, err := c.readCoveragePages(ctx, tx, route, day, "fill.list.query", "fill_page", c.terms.Fills)
	if err != nil {
		return nil, err
	}
	var fees *capturedRows
	var t baselineQueryTerminal
	if json.Unmarshal(c.terms.Fees, &t) == nil {
		fees, err = c.readCoveragePages(ctx, tx, route, day, "fee.list.query", "fee_page", t)
		if err != nil {
			return nil, err
		}
	}
	// Legacy projection may use envelope.produced_at when both native
	// timestamps are absent. Require a source time before counting a late fill.
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(f.fill_id,''),f.gateway_order_id,f.matched_at,
		COALESCE(f.match_timestamp,0)>0,
		CASE WHEN COALESCE(f.match_timestamp,0)<=0 THEN (
		    SELECT body#>>'{payload,matched_at}' FROM raw_stream_messages m
		    WHERE m.stream_key=f.stream_key AND m.stream_id=f.stream_id AND m.account_id=f.account_id
		    AND m.stream_role='event' AND m.direction='out' AND COALESCE(m.parse_error,'')=''
		    AND m.stream_key=$4 AND m.body#>>'{payload,gateway_order_id}'=f.gateway_order_id
		    AND m.body#>>'{payload,fill_id}'=f.fill_id
		) END
		FROM fills f WHERE f.account_id=$1 AND f.trade_date=$2::date LIMIT $3`,
		route.AccountID, day, PositionBaselineMaxRows+1, strings.TrimSuffix(route.ReplyStream, ":reply")+":event")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var trades []coverageFill
	for rows.Next() {
		var f coverageFill
		var matched sql.NullTime
		var hasTimestamp bool
		var eventTime sql.NullString
		if err := rows.Scan(&f.id, &f.order, &matched, &hasTimestamp, &eventTime); err != nil {
			return nil, err
		}
		if len(trades) >= PositionBaselineMaxRows {
			return nil, ErrPositionBaselineTooLarge
		}
		if !hasTimestamp {
			source, _ := time.Parse(time.RFC3339Nano, eventTime.String)
			if source.IsZero() && fills != nil {
				source = fills.fills[coverageKey{f.order, f.id}].at
			}
			hasTimestamp = !source.IsZero() && source.Truncate(time.Microsecond).Equal(matched.Time)
		}
		if hasTimestamp {
			f.at = matched.Time
		}
		trades = append(trades, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return summarizeCoverage(day, c.RunID, c.cashAt, fills, fees, trades), nil
}
