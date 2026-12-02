package futures

import (
	"strings"
	"testing"
)

func TestCaptureSessionIgnoresOnlyQueryAgePolicy(t *testing.T) {
	_, _, target, _ := assessmentFixture(t)
	for _, age := range []int64{0, 1, 5, 15} {
		other := target
		other.QueryHeartbeatMaxAgeSeconds = age
		if !target.sameCaptureSession(other) || !other.sameCaptureSession(target) {
			t.Fatal("query age changed execution identity", age)
		}
	}
	for name, change := range map[string]func(*TestQueryTarget){
		"source":         func(v *TestQueryTarget) { v.SourceID += "-other" },
		"run":            func(v *TestQueryTarget) { v.ServerRunID = strings.Repeat("f", 40) },
		"epoch":          func(v *TestQueryTarget) { v.Epoch += "-other" },
		"group":          func(v *TestQueryTarget) { v.Group += "-other" },
		"session":        func(v *TestQueryTarget) { v.CounterSessionID += "-other" },
		"day":            func(v *TestQueryTarget) { v.TradeDate = "20260101" },
		"generation":     func(v *TestQueryTarget) { v.ConnectionGeneration++ },
		"invalid_policy": func(v *TestQueryTarget) { v.QueryHeartbeatMaxAgeSeconds = 16 },
	} {
		other := target
		change(&other)
		if target.sameCaptureSession(other) || other.sameCaptureSession(target) {
			t.Fatal("different execution identity accepted", name)
		}
	}
}

func TestReplyProjectionRetainsOriginalQueryAgePolicy(t *testing.T) {
	f := projectionReplyFixture(t, "positions")
	f.p.target.QueryHeartbeatMaxAgeSeconds = 15
	f.append(t, f.raw)
	page, err := f.p.Step(f.ctx, f.h, 32)
	if err != nil || page.Delivered != 1 || page.Invalid != 0 {
		t.Fatal(page, err)
	}
	// f.result checks the stored target against the original publication.
	if got := f.result(t); got == nil || got.State != "ready" {
		t.Fatal(got)
	}
	f.p, err = NewReplyProjector(f.store, f.c.Scope, f.p.target)
	if err != nil {
		t.Fatal(err)
	}
	f.append(t, f.raw)
	page, err = f.p.Step(f.ctx, f.h, 32)
	if err != nil || page.Delivered != 1 || len(f.result(t).Snapshot.Positions) != 1 {
		t.Fatal("restart duplicated or changed original result", page, err)
	}
}
