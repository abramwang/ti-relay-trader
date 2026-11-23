package futures

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDLQCaptureScopeAndProjectionIsolation(t *testing.T) {
	c := streamTestConfig("dlq")
	key, err := c.stream()
	if err != nil || key != strings.TrimSuffix(queryReplyStream(c.Scope.Route), "reply")+"dlq" {
		t.Fatal(key, err)
	}
	if err := validateRawCapture(c, "dlq"); err != nil {
		t.Fatal(err)
	}
	source := &TestStreamSource{scope: c.Scope, sourceID: c.SourceID}
	h := StreamHandle{config: c, stream: key}
	if !source.matches(h) {
		t.Fatal("configured DLQ source rejected")
	}
	for _, change := range []func(*StreamConfig){
		func(c *StreamConfig) { c.Role = "cmd.trade" },
		func(c *StreamConfig) { c.Role = "reply" },
		func(c *StreamConfig) { c.Scope.Route.Env = "prod" },
		func(c *StreamConfig) { c.Scope.NativeBrokerID = "" },
		func(c *StreamConfig) { c.SourceID = "" },
	} {
		bad := c
		change(&bad)
		if validateRawCapture(bad, "dlq") == nil {
			t.Fatal("invalid DLQ scope accepted", bad)
		}
	}
	// Role is checked before any DB access, even if the body could be a valid event.
	store := &StreamStore{}
	ctx := context.Background()
	if _, err := store.ForwardEvent(ctx, h, 1, "unused"); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal(err)
	}
	if _, err := store.ForwardQuery(ctx, h, 1, nil, "unused", 0); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal(err)
	}
	if _, err := NewStreamDispatcher(ctx, store, h, nil, []EventDispatchBinding{{ScopeKey: "unused"}}, nil); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal(err)
	}
	for _, options := range []TestQueryReceiveOptions{
		{Role: "dlq", Review: []byte(`{}`)}, {Role: "dlq", Evidence: []byte("raw")},
	} {
		if err := ReceiveTestQueryReplies(ctx, nil, nil, nil, options, nil); !errors.Is(err, ErrStreamIdentity) {
			t.Fatal("DLQ accepted query review", err)
		}
	}
}
