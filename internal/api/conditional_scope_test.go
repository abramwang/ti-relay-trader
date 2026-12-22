package api

import (
	"net/http"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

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
