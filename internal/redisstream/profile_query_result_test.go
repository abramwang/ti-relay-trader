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
	for _, input := range [][3]string{{"sibling", "one", "asset"}, {"demo", "", "asset"}, {"demo", "one", "order.submit"}} {
		if r := ProbeTestQuery(t.Context(), only, input[0], input[1], input[2], true, verify); r.Problem != "invalid_test_query_scope" || r.Published {
			t.Fatal(r)
		}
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
