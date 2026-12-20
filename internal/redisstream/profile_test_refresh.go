package redisstream

import (
	"context"
	"time"

	"ti-relay-trader/internal/config"
)

// TestRefreshReport retains the two independent receipt proofs. A successful
// asset query alone is not a refreshed account or an atomic counter snapshot.
type TestRefreshReport struct {
	Batch     string           `json:"batch"`
	State     string           `json:"state"`
	Asset     TestQueryReport  `json:"asset"`
	Positions *TestQueryReport `json:"positions,omitempty"`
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
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return runTestRefresh(ctx, batch, execute, func(kind string, send bool, session string) TestQueryReport {
		return probeTestQuery(ctx, cfg, account, batch, kind, send, verify, querySessionGuard{session: session})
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
