package api

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

type coverageStore struct {
	*fakeSettlementStore
	result *ledger.CloseCoverage
	err    error
	calls  int
}

func (s *coverageStore) ReviewCloseCoverage(_ context.Context, route ledger.BrokerCloseRoute, day string) (*ledger.CloseCoverage, error) {
	s.calls++
	if route.AccountID != "sample" || route.ReplyStream != "relay:prod:v1:huaxin:gw:reply" || day != "2026-12-16" {
		return nil, errors.New("wrong route")
	}
	return s.result, s.err
}

func TestDailyReviewCloseCoverage(t *testing.T) {
	ok := &ledger.CloseCoverage{CaptureRunID: "batch", FillReply: &ledger.FillReplyReview{}, Fees: &ledger.FeeReview{}}
	late := &ledger.CloseCoverage{CaptureRunID: "batch", Cash: ledger.CloseCutoff{LaterFills: 14, LaterOrders: 1},
		FillReply: &ledger.FillReplyReview{CloseCutoff: ledger.CloseCutoff{LaterFills: 14}, LedgerOnly: 14},
		Fees:      &ledger.FeeReview{CloseCutoff: ledger.CloseCutoff{LaterFills: 14}, OrdersWithoutCompleteFee: 2}}
	for _, tc := range []struct {
		name string
		data *ledger.CloseCoverage
		err  error
		want []string
	}{
		{"no gap", ok, nil, nil},
		{"late", late, nil, []string{"fills_after_cash", "fills_after_fill_reply", "fill_identity_gap", "fills_after_fees", "order_fee_gap"}},
		{"unknown observations", &ledger.CloseCoverage{CaptureRunID: "batch", UnverifiedRows: 1}, nil, []string{"fill_reply_unverified", "fee_observation_unverified", "fill_time_unverified"}},
		{"unlinked", nil, nil, []string{"capture_unverified"}},
		{"other run", &ledger.CloseCoverage{CaptureRunID: "another"}, nil, []string{"capture_run_mismatch"}},
		{"store failure", nil, errors.New("unavailable"), []string{"coverage_read_failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Service.Environment = config.EnvironmentProduction
			cfg.Accounts = []config.AccountRouteConfig{{AccountID: "sample", BrokerID: "huaxin", GatewayID: "gw", StreamPrefix: "relay:prod:v1:huaxin:gw"}}
			store := &coverageStore{fakeSettlementStore: &fakeSettlementStore{}, result: tc.data, err: tc.err}
			server := Server{cfg: cfg, settles: store, logger: slog.Default()}
			run := &ledger.JobRun{Report: map[string]any{"broker_close_snapshot": map[string]any{"result": map[string]any{"run_id": "batch"}}}}
			account := DailyReviewAccount{AccountID: "sample", Close: &DailyReviewSnapshot{Persisted: true}}
			server.reviewCloseCoverage(t.Context(), "2026-12-16", run, &account)
			var codes []string
			for _, issue := range account.Issues {
				if issue.Source != "close_coverage" || issue.Severity != "warning" {
					t.Fatal(issue)
				}
				codes = append(codes, issue.Code)
			}
			if !reflect.DeepEqual(codes, tc.want) || store.calls != 1 {
				t.Fatalf("codes=%v calls=%d", codes, store.calls)
			}
			if (account.CloseCoverage != nil) != (tc.data != nil && tc.data.CaptureRunID == "batch") {
				t.Fatal("wrong batch attached")
			}
			if len(codes) > 0 && dailyReviewAccountStatus(account, true) != "attention" {
				t.Fatal("missing review warning")
			}
			account.Issues = append(account.Issues, DailyReviewIssue{Severity: "critical"})
			if dailyReviewAccountStatus(account, true) != "blocked" || dailyReviewAccountStatus(account, false) != "pending" {
				t.Fatal("overwrote prior status")
			}
			server.cfg.Accounts[0].Simulated = true
			server.reviewCloseCoverage(t.Context(), "2026-12-16", run, &account)
			if store.calls != 1 {
				t.Fatal("queried simulation")
			}
		})
	}
}
