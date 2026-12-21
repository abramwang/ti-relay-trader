package redisstream

import (
	"context"
	"database/sql"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// TestRefreshReport retains the two independent receipt proofs. A successful
// asset query alone is not a refreshed account or an atomic counter snapshot.
type TestRefreshReport struct {
	Batch     string           `json:"batch"`
	State     string           `json:"state"`
	Asset     TestQueryReport  `json:"asset"`
	Positions *TestQueryReport `json:"positions,omitempty"`
}

// ArchivedRefresh reads the original command and every reply in one
// read-only transaction. It has no Redis client or dispatch path.
func ArchivedRefresh(ctx context.Context, db *sql.DB, cfg config.Config, account, batch string) (TestRefreshReport, time.Time, error) {
	r := TestRefreshReport{Batch: batch, Positions: &TestQueryReport{}}
	var start time.Time
	a, ok := testReceiptAccount(cfg, account)
	opt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil || !ok || !testBatch.MatchString(batch) {
		return r, start, ledger.ErrLedgerCaptureBinding
	}
	q, err := ledger.BeginTestReceiptQuery(ctx, db, cfg.Database.ExpectedName, a.StreamPrefix, account, profileBinding(cfg, opt.DB, a.StreamPrefix), false)
	if err != nil {
		return r, start, err
	}
	defer q.Close()
	s := NewStreams(a.StreamPrefix)
	for _, step := range []struct {
		kind   string
		result *TestQueryReport
	}{{"asset", &r.Asset}, {"positions", r.Positions}} {
		cmd := testQueryCommand(account, batch, step.kind, time.Now())
		*step.result = TestQueryReport{Account: account, Profile: cfg.AccountProfile(), Action: cmd.Action, RequestID: cmd.RequestID}
		found := inspectTestQuery(ctx, q, cfg, s, batch, step.kind, step.result, func(at time.Time, _ EntryEnvelope) bool {
			if start.IsZero() {
				start = at
			}
			return !at.Before(start)
		})
		if !found || step.result.State != "completed" || step.result.Rows == nil {
			return r, start, ledger.ErrLedgerCaptureConflict
		}
	}
	r.State = "completed"
	return r, start, nil
}

// TestActivityReport is separate from the terminal refresh contract. It
// counts returned broker rows, not the account's entire historical book.
type TestActivityReport struct {
	Batch  string           `json:"batch"`
	State  string           `json:"state"`
	Orders TestQueryReport  `json:"orders"`
	Fills  *TestQueryReport `json:"fills,omitempty"`
}

// QueryTestActivity is used by the operator CLI and Huaxin TEST terminal. No command is sent
// for fills unless this call published and verified the preceding orders.
func QueryTestActivity(ctx context.Context, cfg config.Config, account, batch string, execute bool, verify func(context.Context, string) error) TestActivityReport {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r := TestActivityReport{Batch: batch}
	r.State, r.Orders, r.Fills = runReceiptPair(ctx, "orders", "fills", execute, func(kind string, send bool, session string) TestQueryReport {
		return probeTestQuery(ctx, cfg, account, batch, kind, send, verify, querySessionGuard{session: session})
	})
	return r
}

// ContinueTestActivity never sends orders. The original heartbeat must be
// supplied explicitly; normal inspection of a batch never takes this path.
func ContinueTestActivity(ctx context.Context, cfg config.Config, account, batch, heartbeat string, execute bool, verify func(context.Context, string) error) TestActivityReport {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r := TestActivityReport{Batch: batch}
	r.Orders = probeTestQuery(ctx, cfg, account, batch, "orders", false, verify, querySessionGuard{})
	r.State = r.Orders.State
	if r.State == "ready" || heartbeat == "" {
		r.Orders.block("batch_orders_proof_required")
		r.State = "blocked"
		return r
	}
	if r.State != "completed" {
		return r
	}
	fills := refreshStep(ctx, func(kind string, send bool, session string) TestQueryReport {
		return probeTestQuery(ctx, cfg, account, batch, kind, send, verify, querySessionGuard{session: session, ordersHeartbeat: heartbeat})
	}, "fills", execute, "")
	r.Fills, r.State = &fills, fills.State
	return r
}

// RefreshTestReceipts authorizes both queries only on a fresh, explicit call.
// An existing asset command is inspection-only, even when it completed before
// the previous caller crashed or ran out of time.
func RefreshTestReceipts(ctx context.Context, cfg config.Config, account, batch string, execute bool, verify func(context.Context, string) error) TestRefreshReport {
	return refreshReceipts(ctx, cfg, account, batch, "", execute, verify)
}

// RefreshDayReceipts is the same command pair as the manual terminal, with
// the caller's calendar day checked on each watched heartbeat. The caller
// supplies the collection deadline; no archive can authorize the next leg.
func RefreshDayReceipts(ctx context.Context, cfg config.Config, account, batch, day string, execute bool, verify func(context.Context, string) error) TestRefreshReport {
	d, err := time.Parse(time.DateOnly, day)
	_, bounded := ctx.Deadline()
	if _, ok := cfg.ProfileJobAccount(account, false); !ok || !bounded || err != nil || d.Year() == 0 {
		r := TestQueryReport{Account: account}
		return TestRefreshReport{Batch: batch, State: "blocked", Asset: r.block("invalid_snapshot_scope")}
	}
	return refreshReceipts(ctx, cfg, account, batch, day, execute, verify)
}

func refreshReceipts(ctx context.Context, cfg config.Config, account, batch, day string, execute bool, verify func(context.Context, string) error) TestRefreshReport {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return runTestRefresh(ctx, batch, execute, func(kind string, send bool, session string) TestQueryReport {
		return probeTestQuery(ctx, cfg, account, batch, kind, send, verify, querySessionGuard{session: session, snapshotDay: day})
	})
}

type refreshProbe func(kind string, send bool, session string) TestQueryReport

func runTestRefresh(ctx context.Context, batch string, execute bool, probe refreshProbe) TestRefreshReport {
	r := TestRefreshReport{Batch: batch}
	r.State, r.Asset, r.Positions = runReceiptPair(ctx, "asset", "positions", execute, probe)
	return r
}

func runReceiptPair(ctx context.Context, first, second string, execute bool, probe refreshProbe) (string, TestQueryReport, *TestQueryReport) {
	head := refreshStep(ctx, probe, first, execute, "")
	if head.State != "completed" {
		return head.State, head, nil
	}
	if head.Rows == nil || (first == "asset" && *head.Rows != 1) || (head.Published && head.session == "") {
		head.block("batch_" + first + "_unverified")
		return head.State, head, nil
	}
	tail := refreshStep(ctx, probe, second, execute && head.Published, head.session)
	if tail.State == "ready" {
		return "incomplete", head, &tail
	}
	return tail.State, head, &tail
}

func refreshStep(ctx context.Context, probe refreshProbe, kind string, execute bool, session string) TestQueryReport {
	// Check the original key first. Wait briefly for the receiver's next
	// snapshot or an ACK, never retry an EXEC (even a WATCH conflict).
	preview := probe(kind, false, session)
	for i := 0; i < 3 && preview.State == "blocked" && (preview.Problem == "hb_not_caught_up" ||
		((kind == "positions" || kind == "fills") && execute && preview.Problem == "command_group_not_drained")); i++ {
		if !waitRefresh(ctx) {
			return preview
		}
		preview = probe(kind, false, session)
	}
	if !execute || preview.State != "ready" {
		return preview
	}
	if ctx.Err() != nil {
		return preview.block("refresh_deadline")
	}
	sent := probe(kind, true, preview.session)
	if sent.State != "published" || !sent.Published {
		return sent
	}
	// From here all reads are inspection only. Preserve the original IDs
	// even if the ledger becomes unavailable while waiting for the reply.
	for waitRefresh(ctx) {
		current := probe(kind, false, sent.session)
		if current.CommandID != sent.CommandID || current.MessageID != sent.MessageID || current.State == "ready" {
			sent.State, sent.Problem = "unknown", "refresh_archive_unverified"
			return sent
		}
		current.Published, current.HeartbeatID, current.session = true, sent.HeartbeatID, sent.session
		current.counterDay = sent.counterDay
		sent = current
		if current.State != "pending" {
			return current
		}
	}
	sent.State, sent.Problem = "pending", "refresh_wait_expired"
	return sent
}

func waitRefresh(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(250 * time.Millisecond):
		return ctx.Err() == nil
	}
}
