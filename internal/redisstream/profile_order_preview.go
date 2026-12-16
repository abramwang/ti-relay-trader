package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

// This is a local comparison, not a submit request. No strategy, command
// identity, publisher or credentials can be supplied by the caller.
type TestOrderPlan struct {
	RefreshBatch  string            `json:"refresh_batch"`
	ActivityBatch string            `json:"activity_batch"`
	SecurityID    string            `json:"security_id"`
	Side          trading.TradeSide `json:"side"`
	Price         string            `json:"price"`
	Qty           int64             `json:"qty"`
}

type TestOrderPreview struct {
	Plan              TestOrderPlan       `json:"plan"`
	ObservationDay    string              `json:"observation_day_shanghai"`
	Sources           []TestPreviewSource `json:"sources"`
	Gross             string              `json:"gross_excluding_fees"`
	CashAvailable     string              `json:"observed_cash_available"`
	SellableQty       *int64              `json:"observed_sellable_qty"`
	Comparison        string              `json:"comparison"`
	DayOpenOrders     int64               `json:"same_day_nonterminal_orders"`
	DayPendingCancels int64               `json:"same_day_unresolved_cancellations"`
	PriorOpenOrders   int64               `json:"prior_nonterminal_orders"`
	PriorCancels      int64               `json:"prior_unresolved_cancellations"`
}

type TestPreviewSource struct {
	Action       string    `json:"action"`
	MessageID    string    `json:"message_id"`
	ReplyID      string    `json:"last_reply_entry_id"`
	LastProduced time.Time `json:"last_reply_produced_at"`
	Rows         int       `json:"completed_rows"`
	Nonterminal  *int      `json:"nonterminal_order_rows,omitempty"`
	Transfers    *int      `json:"component_transfer_rows,omitempty"`
}

var (
	errPreviewArchive = errors.New("TEST archive unavailable for order preview")
	previewSymbol     = regexp.MustCompile(`^[0-9]{6}$`)
	previewPrice      = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})(\.[0-9]{1,8})?$`)
	previewCash       = regexp.MustCompile(`^-?[0-9]{1,24}(\.[0-9]{1,24})?$`)
)

// PreviewTestOrder reads all four query results and the obligations in the
// same read-only ledger transaction. Even a positive comparison cannot be
// used as a quote, a reservation or proof of current account readiness.
func PreviewTestOrder(ctx context.Context, cfg config.Config, account string, plan TestOrderPlan) (ledger.TestObligations, TestOrderPreview, error) {
	symbol, exchange, _ := strings.Cut(plan.SecurityID, ".")
	if !testBatch.MatchString(plan.RefreshBatch) || !testBatch.MatchString(plan.ActivityBatch) ||
		!previewSymbol.MatchString(symbol) || !trading.Exchange(exchange).Valid() ||
		(plan.Side != trading.TradeSideBuy && plan.Side != trading.TradeSideSell) ||
		plan.Qty <= 0 || !previewPrice.MatchString(plan.Price) || strings.Trim(plan.Price, "0.") == "" {
		return ledger.TestObligations{}, TestOrderPreview{}, errors.New("invalid TEST order preview input")
	}
	p := TestOrderPreview{Plan: plan}
	report, err := reviewTestObligations(ctx, cfg, account, &p)
	if err != nil {
		if !errors.Is(err, errPreviewArchive) {
			err = errors.New("TEST ledger isolation or obligations could not be verified for preview")
		}
		return ledger.TestObligations{}, TestOrderPreview{}, err
	}
	return report, p, nil
}

func (p *TestOrderPreview) readArchive(ctx context.Context, cfg config.Config, q *ledger.TestReceiptQuery, r ledger.TestObligations) error {
	if !r.LedgerEnabled || r.LedgerTradingEnabled || r.PublisherBound || r.PublisherBusy {
		return ledger.ErrLedgerCaptureBinding
	}
	p.ObservationDay = timeutil.InBusinessLocation(r.AsOf).Format(time.DateOnly)
	for _, g := range r.Orders {
		if g.Day > p.ObservationDay {
			return ledger.ErrLedgerCaptureBinding
		}
		if g.Day == p.ObservationDay {
			p.DayOpenOrders += g.Count
		}
	}
	for _, g := range r.Cancellations {
		if g.Day > p.ObservationDay {
			return ledger.ErrLedgerCaptureBinding
		}
		if g.Day == p.ObservationDay {
			p.DayPendingCancels += g.Count
		}
	}
	p.PriorOpenOrders = r.NonterminalOrders - p.DayOpenOrders
	p.PriorCancels = r.UnresolvedCancellations - p.DayPendingCancels

	streams := NewStreams(cfg.Accounts[0].StreamPrefix)
	for _, step := range []struct{ batch, kind string }{
		{p.Plan.RefreshBatch, "asset"}, {p.Plan.RefreshBatch, "positions"},
		{p.Plan.ActivityBatch, "orders"}, {p.Plan.ActivityBatch, "fills"},
	} {
		var result TestQueryReport
		var src TestPreviewSource
		observe := func(sent time.Time, e EntryEnvelope) bool {
			src.Action, src.LastProduced = e.Action, e.ProducedAt
			return p.observe(sent, e, r.AsOf)
		}
		if !inspectTestQuery(ctx, q, cfg, streams, step.batch, step.kind, &result, observe) || result.State != "completed" || result.Rows == nil {
			return fmt.Errorf("%w: %s not verified for today", errPreviewArchive, step.kind)
		}
		src.MessageID, src.ReplyID, src.Rows = result.MessageID, result.ReplyID, *result.Rows
		src.Nonterminal, src.Transfers = result.Nonterminal, result.Transfers
		p.Sources = append(p.Sources, src)
	}
	return p.compare()
}

// Read source numbers, not enriched balances or a missing field decoded as
// zero. Multiple rows for the requested security are not safe to aggregate.
func (p *TestOrderPreview) observe(sent time.Time, e EntryEnvelope, asOf time.Time) bool {
	if timeutil.InBusinessLocation(sent).Format(time.DateOnly) != p.ObservationDay ||
		timeutil.InBusinessLocation(e.ProducedAt).Format(time.DateOnly) != p.ObservationDay ||
		e.ProducedAt.After(asOf.Add(time.Second)) {
		return false
	}
	switch e.Action {
	case ActionAccountAsset:
		var page struct {
			Account map[string]json.RawMessage `json:"account"`
		}
		if json.Unmarshal(e.Payload, &page) != nil || p.CashAvailable != "" || !previewKeysExact(page.Account, "cash_available") {
			return false
		}
		p.CashAvailable = string(page.Account["cash_available"])
		return previewCash.MatchString(p.CashAvailable)
	case ActionAccountPositions:
		var page struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if json.Unmarshal(e.Payload, &page) != nil {
			return false
		}
		for _, row := range page.Items {
			var symbol, exchange string
			if !previewKeysExact(row, "symbol", "exchange", "quantity", "sellable_qty") ||
				json.Unmarshal(row["symbol"], &symbol) != nil || !previewSymbol.MatchString(symbol) ||
				json.Unmarshal(row["exchange"], &exchange) != nil || !trading.Exchange(exchange).Valid() {
				return false
			}
			if symbol+"."+exchange != p.Plan.SecurityID {
				continue
			}
			var qty, sellable *int64
			if p.SellableQty != nil || json.Unmarshal(row["quantity"], &qty) != nil || qty == nil ||
				json.Unmarshal(row["sellable_qty"], &sellable) != nil || sellable == nil || *sellable < 0 || *sellable > *qty {
				return false
			}
			p.SellableQty = sellable
		}
	}
	return true
}

// Go's struct decoder accepts case aliases; never compare a different
// number from the one the receiver would project.
func previewKeysExact(row map[string]json.RawMessage, fields ...string) bool {
	for key := range row {
		for _, field := range fields {
			if key != field && strings.EqualFold(key, field) {
				return false
			}
		}
	}
	return true
}

func (p *TestOrderPreview) compare() error {
	price, priceOK := new(big.Rat).SetString(p.Plan.Price)
	cash, cashOK := new(big.Rat).SetString(p.CashAvailable)
	if !priceOK || !cashOK {
		return ledger.ErrLedgerCaptureBinding
	}
	gross := new(big.Rat).Mul(price, new(big.Rat).SetInt64(p.Plan.Qty))
	_, fraction, _ := strings.Cut(p.Plan.Price, ".")
	p.Gross = gross.FloatString(len(fraction))
	switch {
	case p.Plan.Side == trading.TradeSideBuy:
		p.Comparison = "gross_within_cash"
		if gross.Cmp(cash) > 0 {
			p.Comparison = "gross_exceeds_cash"
		}
	case p.SellableQty == nil:
		p.Comparison = "position_not_observed"
	case p.Plan.Qty > *p.SellableQty:
		p.Comparison = "qty_exceeds_sellable"
	default:
		p.Comparison = "qty_within_sellable"
	}
	return nil
}
