package redisstream

import (
	"errors"
	"testing"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/ledger"
)

func TestHuaxinIntakeAnchor(t *testing.T) {
	b := ledger.ProfileBoundary{ArchiveID: "100-0", Body: "original"}
	rows := []redis.XMessage{{ID: "101-0", Values: map[string]any{"body": "original"}}}
	err := checkIntakeAnchor(b, rows, true)
	if !errors.Is(err, errOutputTailMismatch) || !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatal("newer output must still block", err)
	}
	if err := checkIntakeAnchor(b, rows, false); err != ledger.ErrLedgerCaptureBinding {
		t.Fatal("pinned checkpoint mismatch is not a moving tail", err)
	}
	rows[0].ID = b.ArchiveID
	if err := checkIntakeAnchor(b, rows, true); err != nil {
		t.Fatal(err)
	}
	rows[0].Values["body"] = "changed"
	if err := checkIntakeAnchor(b, rows, true); err != ledger.ErrLedgerCaptureBinding {
		t.Fatal("conflicting body must still block", err)
	}
}
