package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/worker"
)

// Two 3s Level-1 intervals plus 2s delivery slack. Measure from the market
// timestamp, never from the HTTP response or the archive check.
const (
	trialL1Interval  = 3 * time.Second
	trialQuoteMaxAge = 2*trialL1Interval + 2*time.Second
)

var trialSecurity = regexp.MustCompile(`^60[0135][0-9]{3}\.SH$`)

type trialLevel struct {
	Level  int         `json:"level"`
	Price  json.Number `json:"price"`
	Volume int64       `json:"volume"`
}

type trialSnapshot struct {
	Security   string       `json:"security_id"`
	Instrument string       `json:"instrument_type"`
	Schema     string       `json:"schema_version"`
	Day        int          `json:"trade_date"`
	At         time.Time    `json:"timestamp"`
	Phase      string       `json:"trading_phase_code"`
	Level      string       `json:"market_level"`
	Close      json.Number  `json:"close"`
	Last       json.Number  `json:"last"`
	Bids       []trialLevel `json:"bids"`
	Asks       []trialLevel `json:"asks"`
	postClose  bool         // explicit local selection, never inferred from the quote
}

// Deliberately narrower than the exchange session: allow time to cancel
// before lunch or closing auctions. A quote is never reused across breaks.
func trialWindow(at time.Time, day string, postClose bool) bool {
	t := timeutil.InBusinessLocation(at)
	m := t.Hour()*60 + t.Minute()
	if t.Format(time.DateOnly) != day || t.Weekday() == time.Sunday || t.Weekday() == time.Saturday {
		return false
	}
	if postClose {
		return m >= 15*60+5 && m < 16*60
	}
	return (m >= 9*60+35 && m < 11*60+25) || (m >= 13*60+5 && m < 14*60+50)
}

func (s trialSnapshot) price(security, day string, now time.Time) (string, error) {
	bad := errors.New("invalid Meridian book for the selected TEST trial window")
	if !trialSecurity.MatchString(security) || s.Security != security || s.Instrument != "stock" || s.Schema != "market_snapshot.v1" || s.Phase != "T" ||
		!trialWindow(now, day, s.postClose) || s.At.After(now) ||
		strconv.Itoa(s.Day) != timeutil.InBusinessLocation(now).Format("20060102") || len(s.Bids) < 2 || len(s.Asks) < 1 {
		return "", bad
	}
	if s.postClose {
		// A closing observation is a reference for a TEST rejection probe,
		// not an extension of the live quote's eight-second lifetime.
		at := timeutil.InBusinessLocation(s.At)
		closePrice, err := s.Close.Float64()
		if at.Format(time.DateOnly) != day || at.Hour() != 15 || at.Minute() != 0 || s.Level != "level1" ||
			!trialDecimal.MatchString(string(s.Close)) || s.Last != s.Close || err != nil || closePrice <= 0 {
			return "", bad
		}
	} else if !trialWindow(s.At, day, false) || now.Sub(s.At) > trialQuoteMaxAge {
		return "", bad
	}
	cents := func(l trialLevel, level int) int64 {
		v := l.Price.String()
		if l.Volume <= 0 || l.Level != level || !trialDecimal.MatchString(v) {
			return 0
		}
		n, _ := new(big.Rat).SetString(v)
		n.Mul(n, big.NewRat(100, 1))
		if !n.IsInt() || !n.Num().IsInt64() {
			return 0
		}
		return n.Num().Int64()
	}
	price, bid, ask := cents(s.Bids[1], 2), cents(s.Bids[0], 1), cents(s.Asks[0], 1)
	if price <= 0 || bid <= price || ask <= bid || ask-price > 10 || price*100 < ask*99 {
		return "", bad
	}
	return fmt.Sprintf("%d.%02d", price/100, price%100), nil
}

var trialDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,8})?$`)

func trialQuote(ctx context.Context, security string, postClose bool) (trialSnapshot, error) {
	var result struct {
		OK   bool `json:"ok"`
		Data struct {
			Rows []trialSnapshot `json:"data"`
			Meta struct {
				Scope string `json:"data_scope"`
			} `json:"meta"`
		} `json:"data"`
	}
	bad := errors.New("Meridian trial quote unavailable")
	if !trialSecurity.MatchString(security) {
		return trialSnapshot{}, bad
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:9092/v1/meridian/market/snapshots?security_ids="+security, nil)
	if err != nil {
		return trialSnapshot{}, bad
	}
	resp, err := client.Do(req)
	if err != nil {
		return trialSnapshot{}, bad
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || resp.StatusCode != 200 || len(raw) > 65536 || ledger.ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &result) != nil ||
		!result.OK || result.Data.Meta.Scope != "realtime" || len(result.Data.Rows) != 1 {
		return trialSnapshot{}, bad
	}
	quote := result.Data.Rows[0]
	quote.postClose = postClose
	return quote, nil
}

func runHuaxinTrial(args []string, out io.Writer) error {
	usage := errors.New("read-only preview; use the main /v1/orders API for trading. Usage: relayctl test-order-trial -config RECEIPTS -profile NAME -account ID -refresh-batch KEY -activity-batch KEY -security-id CODE.SH -date YYYY-MM-DD [-post-close-probe]")
	fs := flag.NewFlagSet("test-order-trial", flag.ContinueOnError)
	v := receiptFlags(fs, usage, "refresh-batch", "activity-batch", "security-id", "date")
	var postClose bool
	fs.BoolFunc("post-close-probe", "", func(value string) error {
		if postClose || value != "true" {
			return usage
		}
		postClose = true
		return nil
	})
	if fs.Parse(args) != nil || fs.NArg() != 0 || len(v) != 7 || !trialSecurity.MatchString(v["security-id"]) {
		return usage
	}
	account, security, day := v["account"], v["security-id"], v["date"]
	cfg, err := receiptProfile(v)
	if err != nil {
		return err
	}
	a, ok := cfg.AccountRoute(account)
	if !ok || len(cfg.Accounts) != 1 || cfg.Service.Environment != config.EnvironmentTest || a.TradingEnabled || !a.Enabled || a.BrokerID != "huaxin" || a.GatewayID != account || !trialWindow(time.Now(), day, postClose) {
		return errors.New("outside the single-account TEST scope or selected trial window")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	pg, err := pgx.ParseConfig(cfg.Database.DSN)
	if err != nil || pg.Database != cfg.Database.ExpectedName {
		return errors.New("invalid trial ledger")
	}
	db := stdlib.OpenDB(*pg)
	defer db.Close()
	snap, err := trialQuote(ctx, security, postClose)
	if err != nil {
		return err
	}
	price, err := snap.price(security, day, time.Now())
	if err != nil {
		return err
	}
	plan := redisstream.TestOrderPlan{RefreshBatch: v["refresh-batch"], ActivityBatch: v["activity-batch"], SecurityID: security, Side: "B", Qty: 100, Price: price}
	report, p, err := redisstream.PreviewTestOrder(ctx, cfg, account, plan)
	if err != nil {
		return err
	}
	if len(p.Sources) != 4 || p.ObservationDay != day || p.SellableQty == nil || *p.SellableQty < 1 || p.Comparison != "gross_within_cash" ||
		p.Sources[2].Nonterminal == nil || *p.Sources[2].Nonterminal != 0 || p.Sources[3].Rows != 0 || p.Sources[3].Transfers == nil || *p.Sources[3].Transfers != 0 {
		return errors.New("trial requires existing sellable holding, sufficient cash and no open orders or fills in the batch")
	}
	for i := 1; i < len(p.Sources); i++ {
		if p.Sources[i].LastProduced.Before(p.Sources[i-1].LastProduced) {
			return errors.New("trial requires balances followed by activity for the current session")
		}
	}
	check := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "test", cfg.AccountProfile())
	boundary, err := redisstream.CheckTestTrialBoundary(ctx, db, cfg, account, p, report, check)
	if err != nil {
		return err
	}
	if err := checkTrialLedger(ctx, db, account, day, p, boundary); err != nil {
		return err
	}
	// Archived evidence takes longer to check than a book update. Refresh
	// without repricing the validated notional.
	fresh, err := trialQuote(ctx, security, postClose)
	if err != nil || fresh.At.Before(snap.At) || (postClose && (!fresh.At.Equal(snap.At) || fresh.Close != snap.Close)) {
		return errors.New("unable to refresh the trial book")
	}
	if err := checkTrialPrice(fresh, p, time.Now(), a); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	source := "meridian_bid2"
	var maxAge any = trialQuoteMaxAge.Milliseconds()
	if postClose {
		source, maxAge = "meridian_closing_bid2_test_probe", nil
	}
	return enc.Encode(map[string]any{"event": "trial_preflight", "environment": "test", "account_id": account, "trade_date": day, "security_id": security,
		"side": "B", "qty": 100, "price": price, "quote_at": fresh.At, "source": source, "session": boundary.Session, "heartbeat": boundary.HeartbeatID,
		"quote_age_ms": time.Since(fresh.At).Milliseconds(), "quote_max_age_ms": maxAge,
		"execute_requested": false, "command_published": false})
}

func checkTrialPrice(s trialSnapshot, p redisstream.TestOrderPreview, now time.Time, a config.AccountRouteConfig) error {
	price, err := s.price(p.Plan.SecurityID, p.ObservationDay, now)
	if err != nil {
		return err
	}
	if price != p.Plan.Price || p.Plan.Qty != 100 || p.Plan.Side != "B" {
		return errors.New("trial quote or intent changed")
	}
	if a.OrderEntrySchedule != nil {
		active, _, err := a.OrderEntrySchedule.ActiveAt(now)
		if err != nil || !active {
			return errors.New("outside configured TEST schedule")
		}
	}
	return nil
}

func checkTrialLedger(ctx context.Context, db *sql.DB, account, day string, p redisstream.TestOrderPreview, b *redisstream.TestTrialBoundary) error {
	var clean bool
	err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM accounts WHERE account_id=$1 AND broker_id='huaxin' AND enabled AND NOT trading_enabled)
		AND NOT EXISTS(SELECT 1 FROM orders WHERE account_id=$1 AND trade_date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM fills WHERE account_id=$1 AND trade_date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM order_cancel_attempts WHERE account_id=$1 AND trade_date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM securities_command_intents WHERE account_id=$1 AND (registered_at AT TIME ZONE 'Asia/Shanghai')::date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM raw_stream_messages WHERE account_id=$1 AND stream_role IN ('event','cmd.trade')
			AND (received_at AT TIME ZONE 'Asia/Shanghai')::date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM raw_stream_messages WHERE account_id=$1 AND stream_role='hb'
			AND received_at >= $3 AND (body#>>'{payload,counter_session_id}' IS DISTINCT FROM $4 OR parse_error IS NOT NULL))
		AND EXISTS(SELECT 1 FROM raw_stream_messages WHERE account_id=$1 AND stream_role='hb'
			AND received_at BETWEEN $3::timestamptz-interval '30 seconds' AND $3 AND body#>>'{payload,counter_session_id}'=$4)`,
		account, day, p.Sources[0].LastProduced, b.Session).Scan(&clean)
	if err != nil {
		return errors.New("trial ledger read failed")
	}
	if !clean {
		return errors.New("today's trial ledger has activity or session continuity is unproven")
	}
	return nil
}
