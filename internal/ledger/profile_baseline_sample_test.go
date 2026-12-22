package ledger

import (
	"testing"
	"time"
)

func TestBaselineSampleDayArchiveUsesShanghaiAndKeepsConflicts(t *testing.T) {
	d := TestTradeArchiveDay{Date: "2026-12-22"}
	at := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	d.observe(at.Add(-time.Nanosecond), "order.submit", true, false, false)
	d.observe(at, "order.submit", true, true, true)
	d.observe(at, "order.batch.submit", true, false, false)
	d.observe(at, "order.cancel", true, true, false)
	d.observe(at, "order.cancel", false, false, false)
	d.observe(at.Add(24*time.Hour), "order.cancel", true, true, true)
	if d.Submit != (TestTradeArchiveCounts{Rows: 1, Matched: 1}) ||
		d.Batch != (TestTradeArchiveCounts{Rows: 1, Unregistered: 1}) ||
		d.Cancel != (TestTradeArchiveCounts{Rows: 1, Conflicts: 1}) || d.Unclassified != 1 {
		t.Fatal(d)
	}
}
