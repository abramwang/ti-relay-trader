package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

func TestConditionalUnavailableStopsBeforeSender(t *testing.T) {
	orders := &fakeOrderSubmitter{}
	reads := 0
	s := &Server{cfg: simulationReaderConfig(), readOnlyProfile: true, settles: ledger.NewRepository(nil),
		singleTrades: &SecuritiesTrading{Account: "a", Orders: orders,
			Traffic: func(context.Context, string) (redisstream.HuaxinOrderTraffic, error) {
				t.Fatal("unexpected traffic check")
				return redisstream.HuaxinOrderTraffic{}, nil
			},
			Lookup: func(context.Context, string, string) (ledger.ConditionalReceipt, error) {
				return ledger.ConditionalReceipt{}, ledger.ErrSecuritiesCommandNotFound
			},
		},
		simulationBaseline: &simulationReader{read: func(context.Context) (redisstream.TestBaselineSources, error) {
			reads++
			return redisstream.TestBaselineSources{Problems: []string{"reply_not_caught_up"}}, nil
		}},
	}
	day := timeutil.Now()
	order := trading.SubmitOrderRequest{AccountID: "a", TradeDate: day.Format(time.DateOnly), GatewayOrderID: "first", BasketID: "parent", IdempotencyKey: "key"}
	raw := []byte(`{"baseline_id":"fixed","ledger_revision":"1","policy_revision":1,"fee_rule_id":"fee","fee_rule_version":1}`)
	for i, reason := range []string{"fixed_baseline_unavailable", "reply_not_caught_up"} {
		if i == 1 {
			fixed := new(accountbaseline.DayWindow)
			fixed.Manifest.BaselineID = "fixed"
			fixed.Manifest.Scope.TradeDate = day.Format("20060102")
			s.simulationBaseline.fixed = fixed
		}
		w := httptest.NewRecorder()
		s.submitConditional(w, httptest.NewRequest("POST", "/v1/orders", nil), order, raw)
		if w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"ORDER_CONDITION_FAILED"`) || !strings.Contains(w.Body.String(), `"reasons":["`+reason+`"]`) || orders.req.AccountID != "" || reads != i {
			t.Fatalf("unsafe rejection: %d %s reads=%d", w.Code, w.Body.String(), reads)
		}
	}
}

func TestConditionalStreamBinding(t *testing.T) {
	const id = "00012345"
	for env, redis := range map[config.Environment]string{config.EnvironmentTest: "test", config.EnvironmentProduction: "prod"} {
		t.Run(string(env), func(t *testing.T) {
			s := &Server{}
			s.cfg.Service.Environment = env
			s.cfg.Redis.Env = redis
			prefix := "relay:" + redis + ":v1:huaxin:" + id
			s.cfg.Accounts = []config.AccountRouteConfig{{AccountID: id, BrokerID: "huaxin", GatewayID: id, StreamPrefix: prefix}}
			header := http.Header{}
			if _, ok := s.conditionalStream(id, header); ok != (env == config.EnvironmentTest) {
				t.Fatal("unscoped request must be TEST only")
			}
			header.Set(conditionalEnvironmentHeader, string(env))
			stream, ok := s.conditionalStream(id, header)
			if !ok || stream != prefix+":cmd.trade" || s.conditionalEnabled(id) {
				t.Fatal("binding must identify the stream without granting access")
			}
			var v ledger.ConditionalReceipt
			v.StreamKey, v.AccountID, v.Order.AccountID = stream, id, id
			v.IdempotencyKey, v.Order.IdempotencyKey = "original", "original"
			if !matchesConditionalScope(v, id, "original", stream) || matchesConditionalScope(v, id, "original", stream+"x") ||
				matchesConditionalScope(v, id, "other", stream) {
				t.Fatal("receipt binding")
			}
			v.Order.AccountID = "other"
			if matchesConditionalScope(v, id, "original", stream) {
				t.Fatal("wrong nested account")
			}
			if _, ok := s.conditionalStream("other", header); ok {
				t.Fatal("wrong account")
			}
			route := &s.cfg.Accounts[0]
			for _, field := range []*string{&route.BrokerID, &route.GatewayID, &route.StreamPrefix, &s.cfg.Redis.Env} {
				old := *field
				*field = "wrong"
				if _, ok := s.conditionalStream(id, header); ok {
					t.Fatal("accepted mismatch in", old)
				}
				*field = old
			}
			for _, value := range []string{"", "prod", "test", "production", "test, production"} {
				if value != string(env) {
					header.Set(conditionalEnvironmentHeader, value)
					if _, ok := s.conditionalStream(id, header); ok {
						t.Fatal("wrong assertion", value)
					}
				}
			}
		})
	}
}
