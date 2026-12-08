package futures

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type captureReadFaultHook struct {
	process func(context.Context, redis.Cmder, redis.ProcessHook) error
}

func (h captureReadFaultHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h captureReadFaultHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h captureReadFaultHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { return h.process(ctx, cmd, next) }
}

func TestCaptureReadErrorsAreScopedAndRedacted(t *testing.T) {
	for _, item := range []struct {
		err   error
		retry bool
	}{
		{io.EOF, true}, {io.ErrUnexpectedEOF, true}, {syscall.ECONNRESET, true},
		{&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNREFUSED}, true},
		{&net.OpError{Op: "dial", Net: "unix", Err: syscall.ENOENT}, true},
		{syscall.ENOENT, false},
		{context.DeadlineExceeded, true}, {context.Canceled, false},
		{redis.Nil, false}, {errors.New("NOAUTH secret-endpoint"), false},
		{errors.New("WRONGTYPE"), false}, {ErrStreamHistory, false},
	} {
		e := redisCaptureReadError("redis_xread", item.err)
		var read *captureReadError
		if !errors.As(e, &read) || read.retry != item.retry || !errors.Is(e, item.err) || strings.Contains(e.Error(), "secret-endpoint") {
			t.Fatal(e, item.retry)
		}
	}
	var read *captureReadError
	if errors.As(io.EOF, &read) {
		t.Fatal("unclassified PG/commit failure became retryable")
	}
}

func TestCaptureServiceReadReconnect(t *testing.T) {
	for _, scenario := range []string{"xread", "after_commit", "verifier", "changed_epoch", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, s, store, p, c := captureServiceFixture(t)
			keys := serviceKeys(s)
			for _, key := range keys {
				residentAppend(t, ctx, s, key, "1-0", `{"original":true}`)
			}
			run, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			var armed atomic.Bool
			var failed atomic.Int32
			hook := captureReadFaultHook{process: func(ctx context.Context, cmd redis.Cmder, next redis.ProcessHook) error {
				match := cmd.Name() == "xread" && cmd.Args()[4] == keys["reply"]
				if scenario == "after_commit" {
					match = cmd.Name() == "xrange" && cmd.Args()[1] == keys["reply"] && cmd.Args()[2] == "2-0"
				}
				if scenario == "verifier" {
					match = cmd.Name() == "xinfo" && cmd.Args()[1] == "groups" && cmd.Args()[2] == p.prefix()+":cmd.query"
				}
				if armed.Load() && match && failed.Add(1) <= 3 {
					return io.EOF
				}
				return next(ctx, cmd)
			}}
			s.reader.client.AddHook(hook)
			p.client.AddHook(hook)
			ready := map[string]string{}
			reconnecting := 0
			recovered := false
			o := DefaultResidentCaptureOptions()
			o.MinDelay, o.MaxDelay, o.StepTimeout = 10*time.Millisecond, 20*time.Millisecond, time.Second
			err := followTestPairMode(run, s, store, p, o, c.InitialCheckpoints, func(v ResidentCaptureProgress) error {
				if v.Phase == "stopped" {
					return nil
				}
				if v.Phase == "reconnecting" {
					reconnecting++
					health, _, e := readCaptureHealth(ctx, store.db, s.scope, p.target)
					if e == nil || health.Ready || v.CheckpointVerified || v.FailureStage == "" || v.Checkpoint.Owner != ready[v.Stream] {
						return errors.New("retry renewed readiness or changed owner")
					}
					if scenario == "after_commit" && v.Checkpoint.Cursor != "2-0" {
						return errors.New("lost committed frontier")
					}
					if scenario == "changed_epoch" {
						return s.reader.client.Set(ctx, p.prefix()+":cmd.trade:transport-epoch", "changed", 0).Err()
					}
					if scenario == "cancel" {
						cancel()
					}
					return nil
				}
				if v.CheckpointVerified && v.Checkpoint.Cursor == "1-0" {
					ready[v.Stream] = v.Checkpoint.Owner
				}
				if len(ready) == 2 && !armed.Load() {
					armed.Store(true)
					residentAppend(t, ctx, s, keys["reply"], "2-0", `{"after_disconnect":true}`)
				}
				if reconnecting > 0 && v.Stream == keys["reply"] && v.Checkpoint.Cursor == "2-0" {
					health, _, e := readCaptureHealth(ctx, store.db, s.scope, p.target)
					if e == nil && health.Ready {
						if v.Checkpoint.Owner != ready[v.Stream] || v.FailureReason != "" {
							return errors.New("invalid recovery")
						}
						recovered = true
						cancel()
					}
				}
				return nil
			}, false, &c)
			if scenario == "changed_epoch" {
				if !errors.Is(err, ErrQueryPublishGate) || recovered {
					t.Fatal(err, recovered)
				}
			} else if err != context.Canceled || recovered != (scenario != "cancel") {
				t.Fatal(err, recovered)
			}
			if reconnecting == 0 {
				t.Fatal("fault not exercised")
			}
			want := 3
			if scenario == "changed_epoch" || scenario == "cancel" {
				want = 2
			}
			if got := storedCount(t, store.db, "futures_stream_inbox"); got != want {
				t.Fatal("lost/duplicated raw rows", got, want)
			}
			assertServiceStopped(t, ctx, store, s, p)
		})
	}
}

func TestCaptureHealthReconnectingCannotBeRenewedByPeer(t *testing.T) {
	ctx, s, store, p, _ := residentFixture(t)
	w, err := startCaptureHealth(ctx, store.db, s, p.target)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	defer w.stop()
	observe := func(role, phase string) {
		t.Helper()
		key, _ := s.StreamConfig(role).stream()
		if err := w.observe(ctx, ResidentCaptureProgress{Stream: key, Phase: phase, CheckpointVerified: phase != "reconnecting"}); err != nil {
			t.Fatal(err)
		}
	}
	observe("reply", "waiting_stream")
	observe("event", "waiting_stream")
	observe("reply", "reconnecting")
	observe("event", "idle")
	if v, _, err := readCaptureHealth(ctx, store.db, s.scope, p.target); err == nil || v.Ready {
		t.Fatal(v, err)
	}
	observe("reply", "idle")
	if v, _, err := readCaptureHealth(ctx, store.db, s.scope, p.target); err != nil || !v.Ready {
		t.Fatal(v, err)
	}
}

func TestCaptureServiceLazyReadReconnect(t *testing.T) {
	ctx, s, store, p, c := captureServiceFixture(t)
	run, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	key, _ := s.StreamConfig("reply").stream()
	var failed atomic.Bool
	s.reader.client.AddHook(captureReadFaultHook{process: func(ctx context.Context, cmd redis.Cmder, next redis.ProcessHook) error {
		if cmd.Name() == "type" && cmd.Args()[1] == key && failed.CompareAndSwap(false, true) {
			return io.EOF
		}
		return next(ctx, cmd)
	}})
	recovered := false
	err := RunTestCaptureService(run, s, store, p, c, func(v ResidentCaptureProgress) error {
		if v.Stream == key && v.Phase == "waiting_stream" && failed.Load() && v.CheckpointVerified {
			recovered = true
			cancel()
		}
		return nil
	})
	if err != context.Canceled || !recovered || storedCount(t, store.db, "futures_stream_receivers") != 0 {
		t.Fatal(err, recovered)
	}
}
