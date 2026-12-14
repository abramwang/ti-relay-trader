package redisstream

import (
	"os"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
	"ti-relay-trader/internal/config"
)

func TestProfileMessageRequiresMatchingWireAndPhysicalRoute(t *testing.T) {
	f, err := os.Open("../../config/account-routes.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	routes, err := config.DecodeAccountRoutes(f)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := routes.SecuritiesWorkerConfig("securities-paper", "127.0.0.1:19234")
	if err != nil {
		t.Fatal(err)
	}
	cursor := ledgerStreamCursor{name: "relay:test:v1:huaxin:paper-001:reply", role: SuffixReply}
	body := `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"m","routing":{"env":"test","broker_id":"huaxin","gateway_id":"paper-001","account_id":"paper-001"},"payload":{"items":[{"account_id":"paper-001"}]}}`
	check := func(c ledgerStreamCursor, b string) error {
		_, err := validateProfileMessage(cfg, c, redis.XMessage{ID: "1-0", Values: map[string]any{"body": b}})
		return err
	}
	if err := check(cursor, body); err != nil {
		t.Fatal(err)
	}
	cfg.Accounts[0].NativeAccountID = "00017A"
	nativeBody := strings.Replace(body, `"items":[{"account_id":"paper-001"`, `"items":[{"account_id":"00017A"`, 1)
	if err := check(cursor, nativeBody); err != nil {
		t.Fatal(err)
	}
	if _, err := validatedLedgerRouting([]byte(nativeBody), cursor.role); err == nil {
		t.Fatal("profile mapping leaked into dedicated receipts")
	}
	for _, bad := range []string{
		strings.Replace(nativeBody, "00017A", "00017A01", 1),
		strings.Replace(nativeBody, "00017A", "paper-00101", 1),
		strings.Replace(nativeBody, "paper-001", "00017A", 1),
		strings.Replace(nativeBody, `"items":[`, `"items":[{"account_id":"live-001"},`, 1),
	} {
		if err := check(cursor, bad); err == nil {
			t.Error("untrusted mapping accepted")
		}
	}
	for _, change := range [][2]string{
		{`"env":"test",`, ""},
		{`"env":"test"`, `"env":"prod"`},
		{`"message_type":"reply"`, `"message_type":"event"`},
		{`"broker_id":"huaxin"`, `"broker_id":"ctp_example"`},
		{`"gateway_id":"paper-001"`, `"gateway_id":"other"`},
		{`"account_id":"paper-001"`, `"account_id":"live-001"`},
		{`"items":[`, `"account":{"account_id":"live-001"},"items":[`},
		{`"items":[`, `"component_transfers":[{"account_id":"live-001"}],"items":[`},
		{`"items":[`, `"items":[{"account_id":"live-001"},`},
		{`"items":[`, `"items":[{"ACCOUNT_ID":"live-001"},`},
		{`"items":[`, `"orders":[{"account_id":"live-001"}],"items":[`},
		{`"env":"test"`, `"env":"prod","env":"test"`},
	} {
		if err := check(cursor, strings.Replace(body, change[0], change[1], 1)); err == nil {
			t.Errorf("accepted mismatched input: %v", change)
		}
	}
	cursor.name = "relay:prod:v1:huaxin:live-001:reply"
	if err := check(cursor, body); err == nil {
		t.Fatal("accepted wrong physical key")
	}
}
