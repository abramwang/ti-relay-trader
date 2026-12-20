package redisstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
)

func TestReceiptQueryCannotProjectOrdinaryPublisher(t *testing.T) {
	const catalog = `redis_profiles:
  paper: {source_id: fixture, worker_health_addr: "127.0.0.1:19522", test_receive_only: true, environment: test, asset_class: securities, url: "redis://test.invalid", database: {dsn: "postgres://db.invalid/hx_test", expected_name: hx_test}}
accounts:
  - {account_id: demo, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: group, redis_profile: paper, enabled: true}
`
	load := func(raw string) config.Config {
		t.Helper()
		routes, err := config.DecodeAccountRoutes(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := routes.SecuritiesReviewConfig("paper")
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	verify := func(context.Context, string) error { t.Fatal("invalid scope contacted worker"); return nil }
	only := load(catalog)
	if _, err := ProfileGuard(only, verify); err == nil {
		t.Fatal("receipt scope gained a general publisher")
	}
	prod := only
	prod.Service.Environment = config.EnvironmentProduction
	ordinary := load(strings.Replace(catalog, "test_receive_only: true", "test_receive_only: false", 1))
	for _, cfg := range []config.Config{prod, ordinary} {
		if r := ProbeTestQuery(t.Context(), cfg, "demo", "one", "asset", true, verify); r.Problem != "invalid_test_query_scope" || r.Published {
			t.Fatal(r)
		}
	}
	for _, input := range [][3]string{{"sibling", "one", "asset"}, {"demo", "", "asset"}, {"demo", "one", "order.submit"},
		{"demo", "one", "orders"}, {"demo", "one", "fills"}} {
		if r := ProbeTestQuery(t.Context(), only, input[0], input[1], input[2], true, verify); r.Problem != "invalid_test_query_scope" || r.Published {
			t.Fatal(r)
		}
	}
	for _, cfg := range []config.Config{prod, ordinary} {
		if r := QueryTestActivity(t.Context(), cfg, "demo", "one", true, verify); r.Orders.Problem != "invalid_test_query_scope" || r.Orders.Published || r.Fills != nil {
			t.Fatal(r)
		}
	}
}

func TestActivityProofRequiresDistinctBrokerRowsAndExplicitPages(t *testing.T) {
	const empty = `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"p","routing":{"account_id":"demo"},"action":"fill.list.query","result_type":"fill_page","status":"completed","chunk":{"is_last":true},"payload":{"items":[]}}`
	const fill = `{"account_id":"demo","gateway_order_id":"foo","fill_id":"m","symbol":"600000","exchange":"SH","trade_side":"B","price":5,"qty":100,"trade_date":"20260916"}`
	const transfer = `{"gateway_order_id":"foo","fill_id":"t","symbol":"300347","exchange":"SZ","price":0,"qty":100,"trade_side":"R","business_type":"E","record_type":"etf_component_transfer","transfer_type":"etf_redemption_component_transfer","is_transfer":true,"component_symbol":"300347","component_exchange":"SZ","component_qty":100}`
	parse := func(a *testActivityRows, raw string) (int, bool) {
		t.Helper()
		e, err := DecodeEntry("relay:test:v1:huaxin:group:reply", "1-0", map[string]any{"body": raw})
		if err != nil {
			t.Fatal(err)
		}
		return a.addPage(e, []byte(raw))
	}
	var rows testActivityRows
	if n, ok := parse(&rows, strings.Replace(empty, `"items":[]`, `"items":[],"component_transfers":[`+transfer+`]`, 1)); !ok || n != 0 || rows.transfers != 1 {
		t.Fatal("component transfers mixed with fills", n, ok, rows)
	}
	one := strings.Replace(empty, "[]", "["+fill+"]", 1)
	for _, raw := range []string{one, strings.Replace(one, "foo", "bar", 1)} {
		if n, ok := parse(&rows, raw); !ok || n != 1 {
			t.Fatal("fill identity must include the order", n, ok)
		}
	}
	if _, ok := parse(&rows, strings.Replace(one, "20260916", "2026-09-16", 1)); ok {
		t.Fatal("repeated detail counted twice")
	}
	for _, bad := range []string{
		strings.Replace(empty, "[]", "null", 1), strings.Replace(empty, "items", "absent", 1),
		strings.Replace(empty, "[]", "[{}]", 1), strings.Replace(empty, "true", "false", 1),
		strings.Replace(empty, "is_last", "absent", 1), strings.Replace(empty, "fill_page", "order_page", 1),
		strings.Replace(empty, `"status"`, `"code":"QUERY_FAILED","status"`, 1),
		strings.Replace(one, fill, strings.Replace(fill, "demo", "another", 1), 1),
		strings.Replace(one, "fill_id", "absent", 1),
	} {
		if _, ok := parse(&testActivityRows{}, bad); ok {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestWorkingComparisonBoundToLiveOrderQuery(t *testing.T) {
	const account, session, day = "demo", "s", "2046-08-16"
	before := map[string]bool{"retained": true, "other-session": true}
	n := 4
	r := TestQueryReport{Account: account, session: session, counterDay: day, Action: ActionOrderList,
		Published: true, State: "completed", Nonterminal: &n, openOrders: []testOrderKey{
			{day, "retained"}, {day, "new"}, {"", "missing-date"}, {"2046-08-15", "other-session"},
		}}
	got, ok := r.CompareWorkingOrders(account, session, day, before)
	if !ok || got != (TestWorkingMatch{Matched: 1, LedgerOnly: 1, ReplyOnly: 1, UnmatchedDay: 2}) {
		t.Fatal(got, ok)
	}
	for _, invalidate := range []func(*TestQueryReport){
		func(r *TestQueryReport) { r.Account = "another" },
		func(r *TestQueryReport) { r.session = "another" },
		func(r *TestQueryReport) { r.counterDay = "2046-08-17" },
		func(r *TestQueryReport) { r.Published = false },
		func(r *TestQueryReport) { r.State = "pending" },
		func(r *TestQueryReport) { r.Action = ActionFillList },
		func(r *TestQueryReport) { r.Nonterminal = nil },
		func(r *TestQueryReport) { r.openOrders = nil },
	} {
		bad := r
		invalidate(&bad)
		if _, ok := bad.CompareWorkingOrders(account, session, day, before); ok {
			t.Fatal("invalid comparison", bad)
		}
	}
	n, r.openOrders = 0, nil
	if got, ok := r.CompareWorkingOrders(account, session, day, before); !ok || got.LedgerOnly != 2 {
		t.Fatal("completed empty reply must preserve both discrepancies", got, ok)
	}
	if _, ok := r.CompareWorkingOrders(account, session, day, nil); ok {
		t.Fatal("missing ledger read treated as empty")
	}
}

func TestReceiptPositionCompletionRequiresExplicitPage(t *testing.T) {
	const final = `{"action":"account.positions.query","origin_message_id":"cmd","result_type":"position_page","status":"completed","chunk":{"is_last":true},"payload":{"items":[]}}`
	if refresh, err := testReceiptPage([]byte(final)); err != nil || !refresh {
		t.Fatal("valid empty final", err)
	}
	for _, bad := range []string{
		strings.Replace(final, `"items":[]`, `"items":null`, 1),
		strings.Replace(final, `"items":[]`, `"other":[]`, 1),
		strings.Replace(final, `"items":[]`, `"items":[{}]`, 1),
		strings.Replace(final, `"is_last":true`, `"is_last":false`, 1),
		strings.Replace(final, `"is_last":true`, `"is_last":null`, 1),
		strings.Replace(final, `"cmd"`, `""`, 1),
		strings.Replace(final, `"completed"`, `"partial"`, 1),
		strings.Replace(final, "position_page", "asset_page", 1),
		strings.Replace(final, "account.positions.query", "fill.list.query", 1),
	} {
		if refresh, err := testReceiptPage([]byte(bad)); err == nil || refresh {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, other := range []string{
		strings.NewReplacer("completed", "partial", "true", "false").Replace(final),
		`{"status":"failed","action":"account.positions.query","result_type":"error_result"}`,
		`{"status":"accepted","action":"order.submit","result_type":"order_action_receipt"}`,
	} {
		if refresh, err := testReceiptPage([]byte(other)); err != nil || refresh {
			t.Errorf("unexpected position signal %s: %v", other, err)
		}
	}
}

func TestReceiptQueryCutoffUsesDispatchNotBatchDigits(t *testing.T) {
	now := time.Now()
	cmd := testQueryCommand("demo", "9999999999999999999", "positions", now)
	cutoff := positionQueryStaleCutoff(EntryEnvelope{OriginMessageID: cmd.MessageID, RequestID: cmd.RequestID, ProducedAt: now.Add(time.Minute)})
	if !cutoff.Equal(now) || !parseTime(cmd.SentAt).Equal(now) {
		t.Fatal(cmd.MessageID, cutoff)
	}
}
