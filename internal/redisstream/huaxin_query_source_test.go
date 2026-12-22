package redisstream

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
)

func TestBaselineSampleHuaxinHeartbeats(t *testing.T) {
	b, err := os.ReadFile("../../testdata/fixtures/huaxin_query_source_20261222.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	a := config.AccountRouteConfig{AccountID: "00000000", GatewayID: "00000000", BrokerID: "huaxin", StreamPrefix: "relay:test:v1:huaxin:00000000"}
	cfg := config.Default()
	cfg.Redis.Env = "test"
	cfg.Accounts = []config.AccountRouteConfig{a}
	parse := func(body string) (heartbeatPayload, error) {
		h, _, e := profileHeartbeat(cfg, a, []redis.XMessage{{ID: "1-0", Values: map[string]any{"body": body}}}, time.Date(2026, 12, 22, 1, 32, 0, 0, time.UTC))
		return h, e
	}
	for n, gen := range map[int]int64{1: 1, 6: 0, 7: 2} {
		h, e := parse(lines[n-1])
		if e != nil || h.loginGeneration != gen || h.CounterSessionID != "hxproc-00000000000000ab" || h.BrokerReady == nil || *h.BrokerReady != (gen > 0) ||
			gen > 0 && h.tradeDate != "2026-12-22" || gen == 0 && h.tradeDate != "" {
			t.Fatal(n, h, e)
		}
	}
	for _, bad := range []string{
		strings.Replace(lines[0], `"connection_generation":1`, `"connection_generation":2`, 1),
		strings.Replace(lines[0], `"connection_generation":1,`, "", 1),
		strings.ReplaceAll(lines[0], `"connection_generation":1`, `"connection_generation":0`),
		strings.Replace(lines[0], "hxproc-", "other-", 1),
		strings.Replace(lines[0], "20261222", "20261221", 1),
	} {
		if _, err := parse(bad); err == nil {
			t.Fatal("accepted inconsistent heartbeat")
		}
	}
}
