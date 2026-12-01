package futures

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func publicationTarget() TestQueryTarget {
	return TestQueryTarget{SourceID: "synthetic-source", ServerRunID: strings.Repeat("a", 40), Epoch: "synthetic-epoch", Group: "synthetic-group", CounterSessionID: "synthetic-session", TradeDate: "20261117", ConnectionGeneration: 1}
}

func TestQueryPublishTargetStrict(t *testing.T) {
	target := publicationTarget()
	raw, _ := json.Marshal(target)
	if _, err := DecodeTestQueryTarget(raw); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(map[string]any){
		func(m map[string]any) { delete(m, "epoch") },
		func(m map[string]any) { m["connection_generation"] = nil },
		func(m map[string]any) { m["connection_generation"] = 0 },
		func(m map[string]any) { m["server_run_id"] = "unknown" },
		func(m map[string]any) { m["trade_date"] = "20260230" },
		func(m map[string]any) { m["extra"] = true },
	} {
		if _, err := DecodeTestQueryTarget(editBody(t, raw, change)); err == nil {
			t.Fatal("unsafe target accepted")
		}
	}
	dup := append([]byte(`{"epoch":"other",`), raw[1:]...)
	if _, err := DecodeTestQueryTarget(dup); err == nil {
		t.Fatal("duplicate target accepted")
	}
}

func TestQueryHeartbeatExplicitTESTAge(t *testing.T) {
	raw := executionAuthorityHeartbeats(t)[0]
	scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
	h, err := DecodeHeartbeat(raw, scope.Route)
	if err != nil {
		t.Fatal(err)
	}
	target := publicationTarget()
	target.CounterSessionID, target.TradeDate = h.CounterSessionID, h.TradeDate
	row := StreamInput{EntryID: "1-0", Raw: raw}
	if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt.Add(6*time.Second)); err == nil {
		t.Fatal("default query age changed")
	}
	target.QueryHeartbeatMaxAgeSeconds = 15
	for _, age := range []time.Duration{0, 6 * time.Second, 15*time.Second - time.Nanosecond} {
		proof, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt.Add(age))
		if err != nil || !proof.ExpiresAt.Equal(h.ProducedAt.Add(15*time.Second)) {
			t.Fatal("explicit TEST query policy", proof, err)
		}
	}
	if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt.Add(15*time.Second)); err == nil {
		t.Fatal("expired query proof accepted")
	}
	encoded, _ := json.Marshal(target)
	if decoded, err := DecodeTestQueryTarget(encoded); err != nil || decoded != target {
		t.Fatal("policy lost in target round trip", err)
	}
	for _, value := range []any{nil, 0, -1, 16, 1.5, "15", true} {
		bad := editBody(t, encoded, func(m map[string]any) { m["query_heartbeat_max_age_seconds"] = value })
		if _, err := DecodeTestQueryTarget(bad); err == nil {
			t.Fatal("invalid explicit age", value)
		}
	}
	for _, change := range []func(map[string]any){
		func(m map[string]any) { m["counter_session_id"] = "old-session" },
		func(m map[string]any) { m["trade_date"] = "20261119" },
		func(m map[string]any) { m["produced_at"] = h.ProducedAt.Add(3 * time.Second).Format(time.RFC3339Nano) },
	} {
		bad := StreamInput{EntryID: "2-0", Raw: editBody(t, raw, change)}
		if _, err := testQueryHeartbeatProof(bad, scope, target, h.ProducedAt); err == nil {
			t.Fatal("binding or future timestamp bypassed")
		}
	}
	// An execution heartbeat with querying disabled remains disabled.
	row.Raw = executionAuthorityHeartbeats(t)[1]
	if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt); err == nil {
		t.Fatal("query false bypassed")
	}
	row.Raw = raw
	scope.Route.Env = "prod"
	if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt); err == nil {
		t.Fatal("TEST query policy escaped to production")
	}
}

func TestQueryAgeDoesNotChangeOtherModesOrTrade(t *testing.T) {
	v, _, target, approval := assessmentFixture(t)
	target.QueryHeartbeatMaxAgeSeconds = 15
	now := time.Now()
	row := assessmentHeartbeat(t, v.scope().Route, target, now)
	if _, err := testQueryHeartbeatProof(row, v.scope(), target, now); err == nil {
		t.Fatal("execution query policy applied to a legacy heartbeat")
	}
	if _, err := testTradeHeartbeatProof(row, v.scope().Route, target, approval, now); err != nil {
		t.Fatal("fresh trade control", err)
	}
	approval.Market.ObservedAt = assessmentTime(now.Add(6 * time.Second))
	if _, err := testTradeHeartbeatProof(row, v.scope().Route, target, approval, now.Add(6*time.Second)); err == nil {
		t.Fatal("query age weakened trade heartbeat age")
	}
	executionTime, _ := time.Parse(time.RFC3339, "2026-11-17T13:40:00+08:00")
	v, _, target, approval, row = executionTradeFixture(t, executionTime)
	target.QueryHeartbeatMaxAgeSeconds = 15
	if _, err := testTradeHeartbeatProof(row, v.scope().Route, target, approval, executionTime); err != nil {
		t.Fatal("fresh execution trade control", err)
	}
	approval.Market.ObservedAt = assessmentTime(executionTime.Add(6 * time.Second))
	if _, err := testTradeHeartbeatProof(row, v.scope().Route, target, approval, executionTime.Add(6*time.Second)); err == nil {
		t.Fatal("query age weakened execution trade age")
	}
}

func TestQueryPublisherOfflineSourceAndNoRetry(t *testing.T) {
	c := sourceFixture()
	s, err := NewTestStreamSource(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	target := publicationTarget()
	target.SourceID = s.String()
	p, err := NewTestQueryPublisher(c, target)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	opts := p.client.Options()
	if opts.MaxRetries != 0 || opts.DialerRetries != 1 || opts.Protocol != 2 || opts.MaxActiveConns != 1 {
		t.Fatal("unsafe retry/pool settings")
	}
	target.SourceID = "other"
	if _, err := NewTestQueryPublisher(c, target); err == nil {
		t.Fatal("wrong source accepted")
	}
	c.Scope.Route.Env = "prod"
	if _, err := NewTestQueryPublisher(c, target); err == nil {
		t.Fatal("prod publisher accepted")
	}
}
