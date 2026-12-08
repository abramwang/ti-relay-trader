package futures

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCaptureAutoRestartExplicitAndFailureIsolation(t *testing.T) {
	raw, err := os.ReadFile("../../config/ctp-capture-service.example.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := DecodeCaptureServiceConfig(raw)
	if err != nil || c.AutoReconcileRedisRestart {
		t.Fatal("implicit auto adoption", err)
	}
	c.AutoReconcileRedisRestart = true
	if c.Validate() == nil {
		t.Fatal("unregistered projection enabled auto adoption")
	}
	c.ProjectReplies, c.ProjectLocalEvents = true, true
	if c.Validate() != nil {
		t.Fatal("explicit registered configuration rejected")
	}
	for _, e := range []error{ErrQueryPublishGate, errors.Join(ErrQueryPublishGate, context.Canceled)} {
		if !onlyCaptureBindingFailure(e) {
			t.Fatal(e)
		}
	}
	for _, e := range []error{nil, ErrStreamOwner, errors.Join(ErrQueryPublishGate, ErrStreamHistory), errors.Join(context.Canceled, ErrLocalProjectionConflict)} {
		if onlyCaptureBindingFailure(e) {
			t.Fatal("other failure masked", e)
		}
	}
}

func TestCaptureAutoRestartRealRedis(t *testing.T) {
	for _, scenario := range []string{"continuous", "epoch_changed", "missing_original", "publication_unknown", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			var redis *localStorageRedis
			ctx, source, store, p, c := captureServiceFixture(t, func(r *localStorageRedis) { redis = r })
			c.ProjectLocalEvents, c.ProjectReplies = true, true
			c.AutoReconcileRedisRestart = scenario != "disabled"
			command := residentProjectionCommand(t, ctx, store.db, source.scope, c.Target)
			keys := serviceKeys(source)
			residentAppend(t, ctx, source, p.prefix()+":cmd.trade", "1-0", string(command.Original.Raw))
			residentAppend(t, ctx, source, keys["reply"], "1-0", string(resultTradeBody(t, command, c.Target)))
			residentAppend(t, ctx, source, keys["event"], "1-0", string(assessmentOrderBody(t, command, c.Target, nil)))
			reader := &TerminalReader{db: store.db, sources: []*TestStreamSource{source}, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{{
				Scope: c.Scope, SourceID: c.Target.SourceID, ServerRunID: c.Target.ServerRunID, Epoch: c.Target.Epoch,
				Execution: &TerminalExecutionConfig{CommandGroup: c.Target.Group, AuthorizationPersistent: true, SubmitEnabled: true, CancelEnabled: true},
			}}}}
			run, stop := context.WithTimeout(ctx, 25*time.Second)
			defer stop()
			seen := map[string]bool{}
			restarted, resumed, reconciled := false, false, 0
			newRun := ""
			err := RunTestCaptureService(run, source, store, p, c, func(v ResidentCaptureProgress) error {
				if v.Phase == "redis_restart_reconciled" {
					reconciled++
					if v.BusinessAuthorized || v.RestartReview == nil || v.RestartReview.Originals != 2 || v.RestartReview.Commands != 1 || v.RestartReview.NewRunID != newRun {
						return errors.New("invalid automatic continuity evidence")
					}
					a, err := reader.currentAccount(ctx, 0)
					if err != nil || a.ServerRunID != newRun || reader.manifest.Accounts[0].ServerRunID != c.Target.ServerRunID {
						return errors.New("terminal did not follow committed proof without editing manifest")
					}
					next := c.Target
					next.ServerRunID = newRun
					if h, _, err := readCaptureHealth(ctx, store.db, c.Scope, next); err == nil || h.Ready {
						return errors.New("reconcile granted capture readiness before resuming")
					}
					if _, err := reader.orderTarget(ctx, c.Scope); err == nil {
						return errors.New("transport proof granted order permission without heartbeat")
					}
					return nil
				}
				if v.Phase == "stopped" || !v.CheckpointVerified {
					return nil
				}
				seen[v.Stream] = true
				if !restarted && len(seen) == 2 {
					restarted = true
					redis.stop(t)
					redis.start(t)
					info, err := source.reader.client.Info(ctx, "server").Result()
					if err != nil {
						return err
					}
					newRun = redisStorageField(info, "run_id")
					if newRun == c.Target.ServerRunID {
						return errors.New("Redis did not actually restart")
					}
					if _, err := reader.currentAccount(ctx, 0); err == nil {
						return errors.New("unverified run adopted")
					}
					switch scenario {
					case "epoch_changed":
						return source.reader.client.Set(ctx, p.prefix()+":cmd.trade:transport-epoch", "foreign", 0).Err()
					case "missing_original":
						return source.reader.client.XDel(ctx, keys["event"], "1-0").Err()
					case "publication_unknown":
						_, err = store.db.ExecContext(ctx, `UPDATE futures_test_trade_publications SET state='attempted',entry_id=NULL,finished_at=NULL`)
						return err
					}
				}
				if reconciled > 0 {
					next := c.Target
					next.ServerRunID = newRun
					if h, _, err := readCaptureHealth(ctx, store.db, c.Scope, next); err == nil && h.Ready {
						resumed = true
						stop()
					}
				}
				return nil
			})
			if !restarted {
				t.Fatal("restart not exercised", err)
			}
			if scenario != "continuous" {
				if err == nil || reconciled != 0 || resumed || storedCount(t, store.db, "futures_capture_run_transitions") != 0 {
					t.Fatal("unsafe restart continued", scenario, err)
				}
				return
			}
			if !errors.Is(err, context.Canceled) || !resumed || reconciled != 1 || storedCount(t, store.db, "futures_stream_inbox") != 2 {
				t.Fatal("restart failed or duplicated capture", err, resumed, reconciled)
			}
			// A second receiver process still uses the original config, loading
			// only the already committed transition, with no second reconciliation.
			run2, stop2 := context.WithTimeout(ctx, 8*time.Second)
			defer stop2()
			seen = map[string]bool{}
			err = RunTestCaptureService(run2, source, store, p, c, func(v ResidentCaptureProgress) error {
				if v.RestartReview != nil {
					return errors.New("old config reconciled twice")
				}
				if v.CheckpointVerified && v.Phase != "stopped" {
					seen[v.Stream] = true
					if len(seen) == 2 {
						stop2()
					}
				}
				return nil
			})
			if !errors.Is(err, context.Canceled) || len(seen) != 2 || storedCount(t, store.db, "futures_capture_run_transitions") != 1 {
				t.Fatal("original bootstrap could not resume verified binding", err)
			}
			hb := editBody(t, executionAuthorityHeartbeats(t)[1], func(m map[string]any) {
				m["routing"] = c.Scope.Route
				m["produced_at"] = assessmentTime(time.Now())
				m["counter_session_id"] = "synthetic-next-session"
				payload := m["payload"].(map[string]any)
				payload["counter_session_id"], payload["trade_date"] = m["counter_session_id"], c.Target.TradeDate
			})
			residentAppend(t, ctx, source, p.prefix()+":hb", "1-0", string(hb))
			if _, err := DecodeHeartbeat(hb, c.Scope.Route); err != nil {
				t.Fatal("invalid synthetic execution heartbeat", err)
			}
			if h, state, issue := reader.connection(ctx, 0); issue != "" || h == nil {
				t.Fatal("heartbeat connection after transition", state, issue)
			}
			for _, cancel := range []bool{false, true} {
				target, err := reader.executionTarget(ctx, c.Scope, cancel)
				if err != nil || target.ServerRunID != newRun || target.CounterSessionID != "synthetic-next-session" {
					t.Fatal("execution target used stale manifest or session", target, err)
				}
			}
			logs, err := reader.connectionLogs(ctx, 0, TerminalLogOptions{Kind: "connection", Limit: 100})
			if err != nil || logs.HeartbeatSamples != 1 {
				t.Fatal("connection log rejected proven transition", logs, err)
			}
			next := c.Target
			next.ServerRunID = newRun
			for _, field := range []string{"epoch", "group", "source_id"} {
				if _, err = store.db.ExecContext(ctx, `UPDATE futures_capture_services SET binding_json=jsonb_set(binding_json,ARRAY[$1]::text[],'"foreign"')`, field); err != nil {
					t.Fatal(err)
				}
				if _, err = reader.currentAccount(ctx, 0); err == nil {
					t.Fatal("foreign binding accepted", field)
				}
				if _, err = store.db.ExecContext(ctx, `UPDATE futures_capture_services SET binding_json=$1`, captureBinding(c.Scope, next)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = registeredCaptureTarget(ctx, store.db, c.Scope, c.Target, "foreign-service"); err == nil {
				t.Fatal("foreign service adopted")
			}
			// Missing proof, despite a plausible service run, must be refused.
			if _, err = store.db.ExecContext(ctx, `DELETE FROM futures_capture_run_transitions`); err != nil {
				t.Fatal(err)
			}
			if _, err = reader.currentAccount(ctx, 0); err == nil {
				t.Fatal("unproven service binding adopted")
			}
			foreign := c.Target
			foreign.ServerRunID = strings.Repeat("b", 40)
			if _, err = registeredCaptureTarget(ctx, store.db, c.Scope, foreign, c.ServiceID); err == nil {
				t.Fatal("foreign bootstrap accepted")
			}
		})
	}
}
