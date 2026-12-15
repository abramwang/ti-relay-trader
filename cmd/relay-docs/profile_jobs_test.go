package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ti-relay-trader/internal/ledger"
)

func verifyProfileJobs(t *testing.T, call profileCall, liveDB, paperDB *sql.DB) {
	t.Helper()
	ctx := t.Context()
	repo := ledger.NewRepository(liveDB)
	legacy := ledger.JobRun{RunID: "old", JobName: "post_close_capture", TargetTradeDate: "20261215", Report: map[string]any{"note": "legacy"}}
	if _, err := repo.UpsertJobRun(ctx, legacy); err != nil {
		t.Fatal(err)
	}

	const path = "/v1/jobs/post_close_capture/runs?account_ids="
	const selection = "900001,900004"
	const single = "900001"
	request := func(id, date string, ids ...string) string {
		report := map[string]any{
			"job": "post_close_capture", "ok": true, "selected_account_ids": ids,
			"trading_day":   map[string]string{"target_trade_date": date},
			"account_scope": map[string]any{"environment": "production", "asset_class": "securities", "performance_only": false},
		}
		var rows []map[string]string
		for _, id := range ids {
			rows = append(rows, map[string]string{"account_id": id})
		}
		report["accounts"] = rows
		raw, err := json.Marshal(map[string]any{"run_id": id, "report": report})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	body := strings.Replace(request("batch", "20261215", "900004", "900001"), `"ok":true`, `"ok":true,"source_sequence":9007199254740993`, 1)
	for _, invalid := range []string{"", "900001,900002", "900003", "900001,900001", "900001&account_ids=900004", "900001&environment=test", "070001A"} {
		call("POST", path+invalid, body, "", 400)
	}
	call("GET", "/v1/jobs/performance_daily/status?account_ids="+selection, "", "", 400)
	call("GET", "/v1/jobs/performance_daily/status?account_ids=900001", "", "", 200)
	call("GET", path+selection+"&limit=501", "", "", 400)
	call("POST", path+single, body, "", 400)
	call("POST", path+selection, strings.Replace(body, `"environment":"production"`, `"environment":"test"`, 1), "", 400)
	call("POST", path+selection, strings.Replace(body, `"ok":true`, `"ok":true,"snapshot_account_ids":["900002"]`, 1), "", 400)
	call("POST", path+selection, strings.Replace(body, `"ok":true`, `"ok":true,"ok":false`, 1), "", 400)
	call("POST", path+selection, strings.Replace(body, `"batch"`, `"old"`, 1), "", 409)
	call("POST", path+selection, body, "", 202)
	// Alert delivery is a legitimate update to this run, not a second run.
	updated := strings.Replace(body, `"ok":true`, `"ok":true,"alert_delivery":{"sent":true}`, 1)
	call("POST", path+"900004,900001", updated, "", 202)
	call("POST", path+single, request("batch", "20261215", single), "", 409)
	call("POST", path+selection, strings.ReplaceAll(body, "20261215", "20261216"), "", 409)
	legacy.RunID = "batch"
	if _, err := repo.UpsertJobRun(ctx, legacy); !errors.Is(err, ledger.ErrJobRunScopeConflict) {
		t.Fatal("legacy overwrite", err)
	}
	if got := call("GET", path+single, "", "", 200); !strings.Contains(got, `"runs":[]`) {
		t.Fatal("batch leaked to subset", got)
	}
	call("POST", path+single, request("subset", "20261215", single), "", 202)
	got := call("GET", path+selection+"&trade_date=20261215&limit=1", "", "", 200)
	if !strings.Contains(got, `"run_id":"batch"`) || !strings.Contains(got, `"sent":true`) || !strings.Contains(got, `"source_sequence":9007199254740993`) || strings.Contains(got, "relay_job_scope") {
		t.Fatal("wrong filtered report", got)
	}
	status := call("GET", "/v1/jobs/post_close_capture/status?account_ids="+selection, "", "", 200)
	var result struct {
		Data struct {
			Status string
			Jobs   map[string]ledger.JobRun `json:"job_runs"`
		}
	}
	if json.Unmarshal([]byte(status), &result) != nil || result.Data.Status != "ok" || result.Data.Jobs["post_close_capture"].RunID != "batch" || strings.Contains(status, "900002") {
		t.Fatal("paper outage or subset affected production job", status)
	}
	for _, latest := range []bool{true, false} {
		var rows []ledger.JobRun
		var err error
		if latest {
			rows, err = repo.LatestJobRuns(ctx, []string{"post_close_capture"})
		} else {
			rows, err = repo.ListJobRuns(ctx, ledger.JobRunQuery{})
		}
		if err != nil || len(rows) != 1 || rows[0].RunID != "old" {
			t.Fatal("legacy history mixed", rows, err)
		}
	}
	for db, want := range map[*sql.DB]int{liveDB: 3, paperDB: 0} {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM job_runs").Scan(&n); err != nil || n != want {
			t.Fatal("wrong job ledger", n, err)
		}
	}
}
