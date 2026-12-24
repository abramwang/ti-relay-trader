package redisstream

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// A missing parent alone is never sufficient. This review only covers a
// terminal, zero-volume external rejection, not a failed fill or query page.
func (s StreamRuntimeStatus) zeroVolumeRejection(id, body string, now time.Time) (*ArchivedRejection, string) {
	gap := s.archivedRejection("prod", id, body)
	if gap == nil || gap.BatchFirstOnly || gap.TradeDate >= now.In(timeutil.Location()).Format(time.DateOnly) {
		return nil, ""
	}
	var m genericMessage
	var p struct {
		orderPayload
		Volume      *int64   `json:"order_qty"`
		Leaves      *int64   `json:"leaves_qty"`
		ReportedFee *float64 `json:"fee"`
	}
	if json.Unmarshal([]byte(body), &m) != nil || json.Unmarshal(m.Payload, &p) != nil ||
		m.OriginMessageID != "" || m.RequestID != "" || m.IdempotencyKey != "" ||
		m.CorrelationID != m.GatewayOrderID || m.EventType != "order.event" ||
		p.OrderStreamID != "" || p.ClientOrderID != "" || p.BusinessType != "S" || p.Symbol == "" ||
		(p.TradeSide != "B" && p.TradeSide != "S") || (p.Exchange != "SH" && p.Exchange != "SZ") ||
		p.RejectCode != "BROKER_REJECTED" || p.AdapterStatusCode != -10 ||
		p.Volume == nil || *p.Volume != 0 || p.Leaves == nil || *p.Leaves != 0 ||
		p.SubmittedQty != 0 || p.Qty != 0 || p.InvalidQty != 0 || p.ReportedFee == nil || *p.ReportedFee != 0 ||
		p.CancelledQty != nil && *p.CancelledQty != 0 || p.WithdrawnQty != nil && *p.WithdrawnQty != 0 ||
		m.AdapterContext["order_status_name"] != "fail" || m.AdapterContext["order_status_code"] != float64(-10) ||
		m.AdapterContext["nDealtVol"] != float64(0) || m.AdapterContext["nFee"] != float64(0) ||
		m.AdapterContext["nTotalWithDrawnVol"] != float64(0) {
		return nil, ""
	}
	return gap, m.GatewayOrderID
}

// ReviewHistoricalCheckpoint only changes checkpoint disposition, never
// orders, fills, cash, source messages or stream offsets. An ETF event and
// its full query page must succeed or fail together.
func ReviewHistoricalCheckpoint(ctx context.Context, cfg config.Config, db *sql.DB, account, entry, reply, apply string, review ledger.ETFDebitReview) (map[string]any, error) {
	a, ok := cfg.AccountRoute(account)
	if !ok || !a.Enabled || a.Simulated || a.AccountID != account || a.GatewayID != account || a.BrokerID != "huaxin" || cfg.Service.Environment != config.EnvironmentProduction ||
		cfg.Redis.Env != "prod" || cfg.Database.ExpectedName == "" || !validCheckpointStreamID(entry) || (reply == "" && review != nil) ||
		a.StreamPrefix != "relay:prod:v1:huaxin:"+a.GatewayID || (reply != "" && !validCheckpointStreamID(reply)) {
		return nil, errors.New("verified production Huaxin route and exact entry required")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: apply == "", Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var database string
	if err := tx.QueryRowContext(ctx, "SELECT current_database()").Scan(&database); err != nil || database != cfg.Database.ExpectedName {
		return nil, errors.New("database identity unverified")
	}
	repo := ledger.NewRepository(tx)
	service, err := NewRuntimeObservability(cfg, repo, nil)
	if err != nil {
		return nil, err
	}
	defer service.Close()
	streams := []StreamRuntimeStatus{}
	source := "reviewed_external_zero_volume_rejection"
	entries := []string{entry}
	if reply != "" {
		source = "reviewed_etf_purchase_candidates"
		entries = append(entries, reply)
	}
	now := service.now()
	for i, id := range entries {
		role := []string{SuffixEvent, SuffixReply}[i]
		key := a.StreamPrefix + ":" + role
		cp, err := repo.GetStreamCheckpoint(ctx, key)
		if err != nil {
			return nil, err
		}
		info := service.client.XInfoStream(ctx, key)
		s := service.streamStatus(true, streamProbeCommands{account: a, role: role, streamKey: key, checkpoint: cp, info: info})
		s.CheckpointErrorState = s.checkpointErrorState(now)
		if s.CheckpointErrorState != "historical_pending" || s.ActiveError["stream_id"] != id ||
			cp.Metadata["last_recovered_error"] != nil || info.Val().LastEntry.ID != cp.LastStreamID || cp.Role != role {
			return nil, errors.New("expected a single historical error at a clean, caught-up checkpoint")
		}
		streams = append(streams, s)
	}
	observed := make(map[string]any, len(streams))
	for _, s := range streams {
		observed[s.Role] = s.ActiveError["observed_at"]
	}
	report := map[string]any{"account_id": account, "gateway_id": a.GatewayID, "stream_id": entry, "recovery_source": source, "observed_at": observed}
	if reply == "" {
		ref, ok := streams[0].rejectionRef(now)
		if !ok {
			return nil, errors.New("not an external rejection checkpoint")
		}
		rows, err := repo.ReadCheckpointOrderEvents(ctx, []ledger.StreamRef{ref})
		if err != nil {
			return nil, err
		}
		body := rows[ref]
		gap, order := streams[0].zeroVolumeRejection(entry, body, now)
		if gap == nil {
			return nil, errors.New("missing or conflicting zero-volume rejection evidence")
		}
		if err := ledger.CheckIsolatedRejection(ctx, tx, ref, account, gap.TradeDate, order); err != nil {
			return nil, err
		}
		report["rejection"], report["body_sha256"] = gap, fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	} else {
		const missing = " payload incomplete for ledger write: missing symbol, ordinary trade_side"
		if streams[0].LastError != entry+": fill.event"+missing || streams[1].LastError != reply+": fill_page"+missing {
			return nil, errors.New("not paired ETF fill exceptions")
		}
		facts, err := ledger.ReviewETFArchive(ctx, tx, a.StreamPrefix, account, entry, reply, now, review)
		if err != nil {
			return nil, err
		}
		report["reply_entry"] = reply
		if review != nil {
			source = "reviewed_etf_purchase_debits"
			report["recovery_source"] = source
			report["etf_cash_substitution_debit"] = facts
		} else {
			report["etf_cash_substitution_candidate"] = facts
		}
		report["cash_settlement_verified"] = false
	}
	// Bind approval to the route, exact errors and reviewed evidence. A moving
	// healthy tail is rechecked independently, not part of the approval token.
	raw, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	report["review_sha256"], report["applied"] = digest, false
	if apply == "" {
		return report, nil
	}
	if apply != digest {
		return nil, errors.New("review digest mismatch")
	}
	report["applied"] = true
	for _, s := range streams {
		head, err := service.client.XInfoStream(ctx, s.StreamKey).Result()
		if err != nil || head.LastGeneratedID != s.CheckpointID || head.LastEntry.ID != s.CheckpointID {
			return nil, errors.New("stream changed during review")
		}
		evidence := map[string]any{"account_id": account, "gateway_id": a.GatewayID, "stream_id": s.ActiveError["stream_id"],
			"code": s.ActiveError["code"], "message": s.LastError, "observed_at": s.ActiveError["observed_at"],
			"recovery_source": source, "recovered_at": service.now(), "checkpoint_id": s.CheckpointID, "review": report}
		changed, err := repo.RecoverStreamCheckpoint(ctx, s.StreamKey, s.CheckpointID, s.LastError, evidence)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, errors.New("checkpoint changed during review")
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return report, nil
}
