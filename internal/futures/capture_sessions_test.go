package futures

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func nextCaptureSession(target TestQueryTarget) TestQueryTarget {
	target.CounterSessionID = "synthetic-next-process"
	target.ConnectionGeneration++
	target.TradeDate = "20261208"
	return target
}

func TestRegisteredCaptureHealthFollowsSessionsNotTransport(t *testing.T) {
	ctx, source, store, p, _ := residentFixture(t)
	w, err := startCaptureHealthMode(ctx, store.db, source, p.target, true)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	defer w.stop()
	for _, role := range []string{"reply", "event"} {
		key, _ := source.StreamConfig(role).stream()
		if err := w.observe(ctx, ResidentCaptureProgress{Stream: key, Phase: "waiting_stream", CheckpointVerified: true}); err != nil {
			t.Fatal(err)
		}
	}
	next := nextCaptureSession(p.target)
	if v, _, err := readCaptureHealth(ctx, store.db, source.scope, next); err != nil || !v.Ready {
		t.Fatal("normal OC restart needs no receiver reconfiguration", v, err)
	}
	for _, change := range []func(*TestQueryTarget){
		func(t *TestQueryTarget) { t.ServerRunID = strings.Repeat("b", 40) },
		func(t *TestQueryTarget) { t.SourceID = "different-source" },
		func(t *TestQueryTarget) { t.Epoch = "different-epoch" },
		func(t *TestQueryTarget) { t.Group = "different-group" },
	} {
		other := next
		change(&other)
		if _, _, err := readCaptureHealth(ctx, store.db, source.scope, other); err == nil {
			t.Fatal("transport change accepted", other)
		}
	}
	key, _ := source.StreamConfig("reply").stream()
	if err := w.observe(ctx, ResidentCaptureProgress{Stream: key, Phase: "reconnecting"}); err != nil {
		t.Fatal(err)
	}
	if v, _, err := readCaptureHealth(ctx, store.db, source.scope, next); err == nil || v.Ready {
		t.Fatal("new session bypassed disconnected capture", v, err)
	}
}

func TestRegisteredReplyProjectionKeepsOriginalSession(t *testing.T) {
	f := projectionReplyFixture(t, "positions")
	f.p.followSessions = true
	next := nextCaptureSession(f.target)
	commands, _ := NewCommandStore(f.db)
	register := func(name string) CommandRegistration {
		t.Helper()
		raw := editBody(t, f.c.Original.Raw, func(m map[string]any) {
			m["message_id"], m["request_id"], m["idempotency_key"] = name, "request-"+name, "key-"+name
		})
		c, err := commands.Register(f.ctx, f.c.Scope, "cmd.query", raw, RegistrationEvidence{})
		if err != nil || c.Outcome != "registered" {
			t.Fatal(c, err)
		}
		seedPublishedReview(t, f.db, f.ctx, c, next)
		return c
	}
	c := register("next-query")
	newRaw := boundReply(t, editBody(t, f.raw, func(m map[string]any) {
		m["message_id"] = "next-reply"
		p := m["payload"].(map[string]any)
		p["trade_date"], p["items"] = next.TradeDate, []any{}
		e := m["adapter_context"].(map[string]any)["query_evidence"].(map[string]any)
		e["counter_session_id"], e["connection_generation"] = next.CounterSessionID, next.ConnectionGeneration
	}), c)
	f.append(t, newRaw)
	f.append(t, f.raw) // Old reply arrives after the new process's response.
	page, err := f.p.Step(f.ctx, f.h, 32)
	if err != nil || page.Delivered != 2 || page.Invalid != 0 {
		t.Fatal(page, err)
	}
	old := f.result(t)
	if old == nil || old.State != "ready" || len(old.Snapshot.Positions) != 1 {
		t.Fatal("old facts changed", old)
	}
	other := *f
	other.c, other.target = c, next
	if got := other.result(t); got == nil || got.State != "ready" || len(got.Snapshot.Positions) != 0 {
		t.Fatal("next session not independently projected", got)
	}
	wrong := register("wrong-session-query")
	f.append(t, boundReply(t, f.raw, wrong))
	page, err = f.p.Step(f.ctx, f.h, 32)
	if err != nil || page.Invalid != 1 {
		t.Fatal("old response completed a new request", page, err)
	}
	if storedCount(t, f.db, "futures_trade_observations") != 0 {
		t.Fatal("query became economic transaction")
	}
}

func sessionProjectionCommand(t *testing.T, f projectionFixture, target TestQueryTarget, name string) CommandRegistration {
	t.Helper()
	v, _, _, _ := assessmentFixture(t)
	v.Raw = string(editBody(t, f.command.Original.Raw, func(m map[string]any) {
		m["message_id"], m["request_id"], m["idempotency_key"] = name, "request-"+name, "key-"+name
		p := m["payload"].(map[string]any)
		p["trade_date"], p["gateway_order_id"], p["client_order_id"] = target.TradeDate, "gateway-"+name, "client-"+name
	}))
	s, _ := NewCommandStore(f.db)
	r := registerVector(t, s, f.ctx, v, registrationEvidence(t, v), "registered")
	binding, _ := json.Marshal(map[string]any{"target": target})
	if _, err := f.db.ExecContext(f.ctx, `INSERT INTO futures_test_trade_publications(command_id,assessment_key,action,target_json,proof_json,state,entry_id,finished_at) VALUES($1,$2,'order.submit',$3,'{}','published','1-0',clock_timestamp())`, r.CommandID, "synthetic-"+name, binding); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRegisteredEventProjectionAcrossDaysAndLateOriginals(t *testing.T) {
	f := newProjectionFixture(t)
	f.project.followSessions = true
	next := nextCaptureSession(f.target)
	c := sessionProjectionCommand(t, f, next, "next-order")
	raw := assessmentOrderBody(t, c, next, func(m map[string]any) { m["message_id"] = "next-order-event" })
	f.capture(t, "0-0", "1-0", raw)
	copy := f
	copy.command, copy.target, copy.raw = c, next, raw
	fill := projectionFill(t, copy)
	f.capture(t, "1-0", "2-0", fill)
	f.capture(t, "2-0", "3-0", f.raw)
	f.capture(t, "3-0", "4-0", projectionFill(t, f))
	f.capture(t, "4-0", "5-0", fill)
	page, err := f.project.Step(f.ctx, f.handle, 32)
	if err != nil || page.Applied != 5 || page.Conflicts != 0 || len(page.Deferred) != 0 {
		t.Fatal(page, err)
	}
	if storedCount(t, f.db, "futures_order_states") != 2 || storedCount(t, f.db, "futures_execution_facts") != 2 || storedCount(t, f.db, "futures_trade_observations") != 4 {
		t.Fatal("missing or duplicated economic facts")
	}
	changed := editBody(t, f.raw, func(m map[string]any) {
		m["payload"].(map[string]any)["native_ids"].(map[string]any)["order_sys_id"] = "00999"
	})
	f.capture(t, "5-0", "6-0", changed)
	page, err = f.project.Step(f.ctx, f.handle, 32)
	if err != nil || page.Conflicts != 1 {
		t.Fatal(page, err)
	}
	fresh, err := NewLocalEventProjector(f.ctx, f.store, f.command.Scope, next)
	if err != nil {
		t.Fatal(err)
	}
	fresh.followSessions = true
	if _, err := fresh.Step(f.ctx, f.handle, 32); !errors.Is(err, ErrLocalProjectionConflict) {
		t.Fatal("next-day receiver forgot old conflict", err)
	}
}

func TestRegisteredEventProjectionSameDayReconnect(t *testing.T) {
	f := newProjectionFixture(t)
	f.project.followSessions = true
	next := f.target
	next.ConnectionGeneration++
	next.CounterSessionID = "synthetic-restarted-process"
	c := sessionProjectionCommand(t, f, next, "reconnected-order")
	raw := assessmentOrderBody(t, c, next, func(m map[string]any) {
		m["message_id"] = "reconnected-order-event"
		n := m["payload"].(map[string]any)["native_ids"].(map[string]any)
		n["order_ref"], n["order_sys_id"] = "000000002", "00000124"
	})
	f.capture(t, "0-0", "1-0", raw)
	f.capture(t, "1-0", "2-0", f.raw)
	page, err := f.project.Step(f.ctx, f.handle, 32)
	if err != nil || page.Applied != 2 || len(page.Deferred) != 0 || page.Conflicts != 0 {
		t.Fatal(page, err)
	}
	if storedCount(t, f.db, "futures_trade_scopes") != 1 || storedCount(t, f.db, "futures_order_states") != 2 {
		t.Fatal("restart created a new daily ledger or lost an order")
	}
}

func TestRegisteredEventProjectionLateCancelRejection(t *testing.T) {
	f := cancelRejectionDB(t)
	c := f.register(t)
	f.publishFixture(t, c.CommandID, "published")
	store, _ := NewStreamStore(f.db)
	h, err := store.OpenEventCapture(f.ctx, StreamConfig{Scope: c.Scope, Role: "event", SourceID: f.target.SourceID}, HeartbeatCheckpoint{Cursor: "0-0"}, f.target)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewLocalEventProjector(f.ctx, store, c.Scope, nextCaptureSession(f.target))
	if err != nil {
		t.Fatal(err)
	}
	p.followSessions = true
	captureStream(t, store, f.ctx, h, "0-0", StreamInput{"1-0", f.raw})
	page, err := p.Step(f.ctx, h, 32)
	if err != nil || page.Applied != 1 {
		t.Fatal(page, err)
	}
	status, err := f.events.CancelRejection(f.ctx, f.key, c.CommandID)
	if err != nil || status.State != "rejected" || status.OrderStateChanged || storedCount(t, f.db, "futures_order_states") != 0 {
		t.Fatal("late rejection changed the order", status, err)
	}
}

func TestRegisteredCaptureDoesNotGrantNewHeartbeat(t *testing.T) {
	v, _, target, approval := assessmentFixture(t)
	now := time.Now()
	row := assessmentHeartbeat(t, v.scope().Route, target, now)
	for _, change := range []func(*TestQueryTarget){
		func(t *TestQueryTarget) { t.CounterSessionID = "new-session" },
		func(t *TestQueryTarget) { t.ConnectionGeneration++ },
		func(t *TestQueryTarget) { t.TradeDate = "20261208" },
	} {
		next := target
		change(&next)
		if !target.sameCaptureTransport(next) {
			t.Fatal("normal restart changed transport identity")
		}
		if _, err := testTradeHeartbeatProof(row, v.scope().Route, next, approval, now); err == nil {
			t.Fatal("old heartbeat granted new session trading")
		}
	}
	if _, err := testTradeHeartbeatProof(row, v.scope().Route, target, approval, now.Add(6*time.Second)); err == nil {
		t.Fatal("stale heartbeat granted trading")
	}
}

func TestRegisteredEventProjectionRejectsUnboundSessions(t *testing.T) {
	for _, mode := range []string{"session", "generation_target", "day", "source", "unknown", "origin"} {
		t.Run(mode, func(t *testing.T) {
			f := newProjectionFixture(t)
			f.project.followSessions = true
			raw := f.raw
			var query string
			switch mode {
			case "unknown":
				query = `UPDATE futures_test_trade_publications SET state='attempted',entry_id=NULL,finished_at=NULL`
			case "source":
				query = `UPDATE futures_test_trade_publications SET target_json=jsonb_set(target_json,'{target,source_id}','"foreign"')`
			case "generation_target":
				// Invalid durable target is never repaired from event fields.
				query = `UPDATE futures_test_trade_publications SET target_json=jsonb_set(target_json,'{target,connection_generation}','0')`
			default:
				raw = editBody(t, raw, func(m map[string]any) {
					switch mode {
					case "session":
						m["payload"].(map[string]any)["counter_session_id"] = "other"
					case "day":
						m["payload"].(map[string]any)["trade_date"] = "20261208"
					case "origin":
						m["origin_message_id"] = "unknown-origin"
					}
				})
			}
			if query != "" {
				if _, err := f.db.ExecContext(f.ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			f.capture(t, "0-0", "1-0", raw)
			page, err := f.project.Step(f.ctx, f.handle, 32)
			if mode == "generation_target" {
				if err == nil {
					t.Fatal("invalid durable target accepted")
				}
			} else if err != nil || len(page.Deferred) != 1 {
				t.Fatal(page, err)
			}
			if storedCount(t, f.db, "futures_order_states") != 0 || storedCount(t, f.db, "futures_event_inbox") != 0 {
				t.Fatal("unbound event applied")
			}
		})
	}
}

func TestCaptureServiceFollowsRegisteredNextSession(t *testing.T) {
	ctx, source, store, p, c := captureServiceFixture(t)
	c.ProjectReplies, c.ProjectLocalEvents = true, true
	next := nextCaptureSession(p.target)
	r := residentProjectionCommand(t, ctx, store.db, source.scope, next)
	keys := serviceKeys(source)
	residentAppend(t, ctx, source, keys["event"], "1-0", string(assessmentOrderBody(t, r, next, nil)))
	residentAppend(t, ctx, source, keys["reply"], "1-0", string(resultTradeBody(t, r, next)))
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := time.AfterFunc(10*time.Second, cancel)
	defer watch.Stop()
	sawHealth := false
	err := RunTestCaptureService(run, source, store, p, c, func(v ResidentCaptureProgress) error {
		if v.Phase == "stopped" || sawHealth {
			return nil
		}
		view, _, err := readCaptureHealth(ctx, store.db, source.scope, next)
		if err != nil || !view.Ready || storedCount(t, store.db, "futures_reply_results") != 1 || storedCount(t, store.db, "futures_order_states") != 1 {
			return nil
		}
		sawHealth = true
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || !sawHealth {
		t.Fatal("daily restart required manual target update", err, sawHealth)
	}
	serviceOwners(t, ctx, store, source)
	assertServiceStopped(t, ctx, store, source, p)
}
