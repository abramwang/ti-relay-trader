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

// RefreshTestReceipts authorizes both queries only on a fresh, explicit call.
// An existing asset command is inspection-only, even when it completed before
// the previous caller crashed or ran out of time.
func RefreshTestReceipts(ctx context.Context, cfg config.Config, account, batch string, execute bool, verify func(context.Context, string) error) TestRefreshReport {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return runTestRefresh(ctx, batch, execute, func(kind string, send bool, session string) TestQueryReport {
		return probeTestQuery(ctx, cfg, account, batch, kind, send, verify, session)
	})
}

type refreshProbe func(kind string, send bool, session string) TestQueryReport

func runTestRefresh(ctx context.Context, batch string, execute bool, probe refreshProbe) TestRefreshReport {
	r := TestRefreshReport{Batch: batch}
	r.Asset = refreshStep(ctx, probe, "asset", execute, "")
	r.State = r.Asset.State
	if r.Asset.State != "completed" {
		return r
	}
	if r.Asset.Rows == nil || *r.Asset.Rows != 1 || (r.Asset.Published && r.Asset.session == "") {
		r.Asset.block("batch_asset_unverified")
		r.State = "blocked"
		return r
	}
	pos := refreshStep(ctx, probe, "positions", execute && r.Asset.Published, r.Asset.session)
	r.Positions, r.State = &pos, pos.State
	if pos.State == "ready" {
		r.State = "incomplete"
	}
	return r
}

func refreshStep(ctx context.Context, probe refreshProbe, kind string, execute bool, session string) TestQueryReport {
	// Check the original key first. Wait briefly for the receiver's next
	// snapshot or an ACK, never retry an EXEC (even a WATCH conflict).
	preview := probe(kind, false, session)
	for i := 0; i < 3 && preview.State == "blocked" && (preview.Problem == "hb_not_caught_up" ||
		(kind == "positions" && execute && preview.Problem == "command_group_not_drained")); i++ {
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
