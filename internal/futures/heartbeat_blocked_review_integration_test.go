package futures

import (
	"bytes"
	"testing"
)

func TestBlockedReviewDurableOriginals(t *testing.T) {
	for _, c := range blockedReviewCases(t) {
		t.Run(c.Storage, func(t *testing.T) {
			db, _, ctx := queryTestDB(t)
			cfg := streamTestConfig("hb")
			cfg.Scope = CommandScope{blockedReviewRoute(), "4900", "300052141", "300052141"}
			s, owner := openStream(t, db, ctx, cfg)
			rows := make([]StreamInput, 0, len(c.Published))
			for _, p := range c.Published {
				rows = append(rows, StreamInput{p.EntryID, []byte(p.Body)})
			}
			captureStream(t, s, ctx, owner, "0-0", rows...)
			next, err := s.Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			page, err := s.HeartbeatAudit(ctx, next, 0, 10)
			if err != nil || len(page) != 3 {
				t.Fatal("resume lost heartbeat evidence", err)
			}
			for i, item := range page {
				if !bytes.Equal(item.Receipt.Raw, rows[i].Raw) || commandDigest(item.Receipt.Raw) != c.Published[i].SHA256 ||
					item.Decoded == nil || item.DecodeError != "" || !item.Decoded.Assessment.minimalBlockedDiagnostics {
					t.Fatal("raw fault heartbeat changed or was rejected", item.DecodeError)
				}
				if _, ready := item.Decoded.queryCollection(); ready {
					t.Fatal("historical diagnostics restored readiness")
				}
			}
			status, err := s.Status(ctx, next)
			if err != nil || status.Cursor != "104-0" || status.Pending != 3 || status.Delivered != 0 || status.Quarantined != 0 {
				t.Fatal("diagnostics were falsely handed off", status, err)
			}
		})
	}
}
