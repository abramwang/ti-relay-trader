package redisstream

import (
	"context"
	"testing"
)

func TestRefreshExistingBatchNeverContinuesOrRepublishes(t *testing.T) {
	one, zero := 1, 0
	for _, tc := range []struct {
		asset, positions, want string
	}{
		{"completed", "ready", "incomplete"},
		{"completed", "completed", "completed"},
		{"completed", "pending", "pending"},
		{"failed", "", "failed"},
		{"pending", "", "pending"},
		{"unknown", "", "unknown"},
		{"blocked", "", "blocked"},
	} {
		t.Run(tc.asset+"-"+tc.positions, func(t *testing.T) {
			result := runTestRefresh(t.Context(), "existing", true, func(kind string, send bool, _ string) TestQueryReport {
				if send {
					t.Fatal("reissued existing batch")
				}
				if kind == "asset" {
					return TestQueryReport{State: tc.asset, Rows: &one}
				}
				if tc.positions == "" {
					t.Fatal("unexpected positions inspection")
				}
				return TestQueryReport{State: tc.positions, Rows: &zero}
			})
			if result.State != tc.want || result.Asset.Published || (result.Positions != nil) != (tc.positions != "") {
				t.Fatal(result)
			}
		})
	}
}

func TestRefreshOnlyRechecksReadOnlyPreview(t *testing.T) {
	var reads, sends int
	report := runTestRefresh(t.Context(), "new", true, func(kind string, send bool, session string) TestQueryReport {
		if kind != "asset" {
			t.Fatal("positions after failed asset")
		}
		if send {
			sends++
			if session != "live" {
				t.Fatal("unbound dispatch")
			}
			return TestQueryReport{State: "blocked", Problem: "query_boundary_changed"}
		}
		reads++
		if reads == 1 {
			return TestQueryReport{State: "blocked", Problem: "hb_not_caught_up"}
		}
		return TestQueryReport{State: "ready", session: "live"}
	})
	if report.State != "blocked" || sends != 1 || reads != 2 {
		t.Fatal(report, sends, reads)
	}
}

func TestRefreshStopsOnMissingArchiveOrDeadline(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		var sends int
		report := runTestRefresh(ctx, "new", true, func(kind string, send bool, _ string) TestQueryReport {
			if kind != "asset" {
				t.Fatal("positions despite missing proof")
			}
			if send {
				sends++
				if deadline {
					cancel()
				}
				return TestQueryReport{State: "published", Published: true, CommandID: "1-0", MessageID: "one", session: "live"}
			}
			return TestQueryReport{State: "ready", session: "live"}
		})
		cancel()
		want := "unknown"
		if deadline {
			want = "pending"
		}
		if report.State != want || !report.Asset.Published || report.Asset.CommandID != "1-0" || sends != 1 {
			t.Fatal(report, sends)
		}
	}
}
