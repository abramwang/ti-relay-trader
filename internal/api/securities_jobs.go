package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
)

// A job owns one exact set of logical accounts in one ledger.
// Reordering the selection must not change its history; a subset must.
type securitiesJob struct {
	server        *Server
	name          string
	ids           []string
	performance   bool
	digest        string
	openDigest    string
	captureDigest string
}

func resolveSecuritiesJob(accounts map[string]*Server, name, selected string) (securitiesJob, bool) {
	job := securitiesJob{name: name, ids: strings.Split(selected, ",")}
	switch name {
	case "pre_open_init", "post_close_capture", "post_close_settlement":
	case "performance_daily", "performance_canonical":
		job.performance = true
	default:
		return securitiesJob{}, false
	}
	slices.Sort(job.ids)
	var bindings [][4]string
	for i, id := range job.ids {
		s := accounts[id]
		if s == nil || (i > 0 && id == job.ids[i-1]) || (job.server != nil && job.server != s) {
			return securitiesJob{}, false
		}
		a, ok := s.cfg.ProfileJobAccount(id, job.performance)
		if !ok {
			return securitiesJob{}, false
		}
		job.server = s
		bindings = append(bindings, [4]string{id, a.BrokerID, a.GatewayID, a.NativeAccountID})
	}
	cfg := job.server.cfg
	domain, profile := "securities.job.v1", cfg.AccountProfile()
	if cfg.Service.Environment == config.EnvironmentTest {
		// One ordinary session per capture. The read-only portal uses the
		// source identity projected from the receiver, never a client hint.
		if len(job.ids) != 1 {
			return securitiesJob{}, false
		}
		a, _ := cfg.AccountRoute(job.ids[0])
		domain, profile = "securities.job.v1/test", a.ProfileDailySnapshotSource
	}
	digestFor := func(operation string) string {
		raw, _ := json.Marshal([]any{domain, profile, cfg.Database.ExpectedName, cfg.Redis.ProfileSourceID, operation, bindings})
		digest := sha256.Sum256(raw)
		return hex.EncodeToString(digest[:])
	}
	job.digest = digestFor(name)
	if name == "post_close_settlement" {
		job.openDigest = digestFor("pre_open_init")
		job.captureDigest = digestFor("post_close_capture")
	}
	return job, true
}

func (job securitiesJob) route(id string) ledger.BrokerCloseRoute {
	a, _ := job.server.cfg.AccountRoute(id)
	return ledger.BrokerCloseRoute{Environment: string(job.server.cfg.Service.Environment), AccountID: id, NativeAccountID: a.NativeAccountID,
		BrokerID: a.BrokerID, GatewayID: a.GatewayID, ReplyStream: a.StreamPrefix + ":reply"}
}

func (job securitiesJob) routes() []ledger.BrokerCloseRoute {
	routes := make([]ledger.BrokerCloseRoute, len(job.ids))
	for i, id := range job.ids {
		routes[i] = job.route(id)
	}
	return routes
}

func bindSecuritiesJobs(mux *http.ServeMux, accounts map[string]*Server) {
	mux.HandleFunc("GET /v1/jobs/performance_daily/plan", func(w http.ResponseWriter, r *http.Request) {
		performancePlan(w, r, accounts)
	})
	bindJobHistory(mux, accounts, false)
}

// The mixed portal may inspect simulation capture and valuation history only.
// It does not own a snapshot publisher or a performance job in that ledger.
func bindJobHistory(mux *http.ServeMux, accounts map[string]*Server, portal bool) {
	bind := func(pattern string, status bool) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if portal && (r.Method != http.MethodGet || !slices.Contains([]string{
				"pre_open_init", "post_close_capture", "post_close_settlement",
			}, r.PathValue("job"))) {
				httpx.WriteNotFound(w, r)
				return
			}
			q, err := url.ParseQuery(r.URL.RawQuery)
			bad := func() {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid securities job selection or filters", nil)
			}
			if err != nil || !q.Has("account_ids") {
				bad()
				return
			}
			for k, v := range q {
				listFilter := !status && r.Method == http.MethodGet && (k == "limit" || k == "trade_date")
				if len(v) != 1 || strings.TrimSpace(v[0]) == "" || (k != "account_ids" && !listFilter) {
					bad()
					return
				}
			}
			job, ok := resolveSecuritiesJob(accounts, r.PathValue("job"), q.Get("account_ids"))
			if !ok {
				bad()
				return
			}
			if job.server.jobs == nil {
				httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "job ledger unavailable", nil)
				return
			}
			if r.Method == http.MethodPost {
				if job.name == "post_close_settlement" && strings.HasSuffix(r.URL.Path, "/snapshots") {
					job.publishClose(w, r)
					return
				}
				job.record(w, r)
				return
			}
			query := ledger.JobRunQuery{ScopeDigest: job.digest, JobNames: []string{job.name}, TradeDate: q.Get("trade_date"), Limit: 1}
			if q.Has("limit") {
				query.Limit, err = strconv.Atoi(q.Get("limit"))
				if err != nil || query.Limit < 1 || query.Limit > 500 {
					bad()
					return
				}
			} else if query.TradeDate != "" {
				query.Limit = 100
			}
			job.read(w, r, query, status)
		})
	}
	bind("GET /v1/jobs/{job}/runs", false)
	if portal {
		return
	}
	bind("GET /v1/jobs/{job}/status", true)
	bind("POST /v1/jobs/{job}/runs", false)
	bind("POST /v1/jobs/{job}/snapshots", false)
}

func (job securitiesJob) scope() map[string]any {
	return map[string]any{
		"environment": job.server.cfg.Service.Environment, "asset_class": config.AssetSecurities,
		"job_name": job.name, "account_ids": job.ids, "performance_only": job.performance,
	}
}

func (job securitiesJob) read(w http.ResponseWriter, r *http.Request, query ledger.JobRunQuery, status bool) {
	runs, err := job.server.jobs.ListJobRuns(r.Context(), query)
	if err != nil && !errors.Is(err, ledger.ErrJobRunNotFound) {
		writeJobLedgerError(w, r, err)
		return
	}
	if runs == nil {
		runs = []ledger.JobRun{}
	}
	for _, run := range runs {
		if run.ScopeDigest != job.digest || run.JobName != job.name || !job.matchesReport(run) {
			writeJobLedgerError(w, r, errors.New("inconsistent job history"))
			return
		}
	}
	if !status {
		result := map[string]any{"scope": job.scope(), "runs": runs, "count": len(runs)}
		if len(runs) == 0 && job.server.archivedPair != nil && query.TradeDate != "" {
			if evidence := job.dailyCollection(r.Context(), query.TradeDate); evidence != nil {
				result["collection"] = evidence
			}
		}
		httpx.WriteOK(w, r, http.StatusOK, result)
		return
	}
	// Check only the selected group's infrastructure. Do not call the
	// site-wide status handler (calendar, all jobs and runtime snapshot).
	deps := job.server.dependencyStatus(r.Context())
	deps["event_stream"] = deps["event_bridge"]
	summary := map[string]JobRunStatusView{}
	if len(runs) > 0 {
		summary[job.name] = jobRunStatusView(runs[0])
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"scope": job.scope(), "environment": job.server.cfg.Service.Environment, "status": statusFromDependencies(deps),
		"dependencies": deps, "job_runs": summary, "execution_enabled": false,
	})
}

// Collection can complete before (or without) snapshot publication. Only
// inspect the scheduled pair for this account and day, never synthesize a run.
func (job securitiesJob) dailyCollection(ctx context.Context, day string) map[string]any {
	date, err := time.Parse(time.DateOnly, day)
	kind := map[string]string{"pre_open_init": "open", "post_close_capture": "broker_close"}[job.name]
	if err != nil || kind == "" || len(job.ids) != 1 {
		return nil
	}
	batch := "daily-" + date.Format("20060102") + "-" + kind
	pair, start, err := job.server.archivedPair(ctx, batch)
	if err != nil && !errors.Is(err, ledger.ErrLedgerCaptureConflict) {
		return map[string]any{"state": "unavailable"}
	}
	if pair.Asset.State == "" {
		return nil
	}
	if pair.Batch != batch || pair.Asset.Account != job.ids[0] || pair.Positions == nil ||
		(pair.Positions.Account != "" && pair.Positions.Account != job.ids[0]) {
		return map[string]any{"state": "unavailable"}
	}
	result := map[string]any{"state": "incomplete", "batch": batch, "trade_date": day}
	if !start.IsZero() {
		result["started_at"] = start
	}
	if err == nil && pair.State == "completed" && pair.Asset.Rows != nil && pair.Positions.Rows != nil {
		result["state"] = "collected"
		result["asset_rows"] = *pair.Asset.Rows
		result["position_rows"] = *pair.Positions.Rows
	}
	return result
}

type brokerClosePublisher interface {
	PublishBrokerClose(context.Context, ledger.JobRun, []ledger.BrokerCloseRoute) (ledger.JobRun, error)
}

type securitiesOpenPublisher interface {
	PublishSecuritiesOpen(context.Context, ledger.JobRun, []ledger.BrokerCloseRoute, ledger.OpeningPricing) (ledger.JobRun, error)
}

func (job securitiesJob) record(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	var req JobRunRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err != nil || ledger.ValidateCurrentBaselineSourceJSON(raw) != nil || decoder.Decode(&req) != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid job report", nil)
		return
	}
	run, err := jobRunFromRequest(req)
	publish := strings.HasSuffix(r.URL.Path, "/snapshots")
	_, supplied := run.Report["broker_close_snapshot"]
	_, valued := run.Report["settlement_snapshot"]
	_, opening := run.Report["open_snapshot"]
	if err != nil || run.JobName != job.name || !job.matchesReport(run) || supplied || valued || opening ||
		(publish && ((job.name != "post_close_capture" && job.name != "pre_open_init") || !job.matchesSelection(run.Report["accounts"], true))) {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "report does not match job scope", nil)
		return
	}
	run.ScopeDigest = job.digest
	var saved ledger.JobRun
	switch {
	case publish && job.name == "pre_open_init":
		store, ok := job.server.jobs.(securitiesOpenPublisher)
		if !ok {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "opening snapshot publisher unavailable", nil)
			return
		}
		saved, err = store.PublishSecuritiesOpen(r.Context(), run, job.routes(), job.server.openingValuation)
	case publish:
		store, ok := job.server.jobs.(brokerClosePublisher)
		if !ok {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "broker close publisher unavailable", nil)
			return
		}
		saved, err = store.PublishBrokerClose(r.Context(), run, job.routes())
	default:
		saved, err = job.server.jobs.UpsertJobRun(r.Context(), run)
	}
	if err != nil {
		writeJobLedgerError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, map[string]any{"scope": job.scope(), "run": saved})
}

func writeJobLedgerError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errNotTradingDay):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "opening date is not a trading day", nil)
	case errors.Is(err, errUnverifiedCalendar):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "opening valuation calendar unavailable; no snapshots written", nil)
	case errors.Is(err, ledger.ErrBrokerCloseConflict):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "snapshot or run already exists", nil)
	case errors.Is(err, ledger.ErrClosePriceUnavailable):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "verified historical closing prices unavailable; no snapshots written", nil)
	case errors.Is(err, ledger.ErrJobRunScopeConflict):
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "job run identity conflict", nil)
	case errors.Is(err, ledger.ErrInvalidLedgerInput):
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid job ledger request", nil)
	default:
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "job ledger unavailable", nil)
	}
}

func (job securitiesJob) matchesReport(run ledger.JobRun) bool {
	report := run.Report
	scope, _ := report["account_scope"].(map[string]any)
	day, _ := report["trading_day"].(map[string]any)
	target, _ := day["target_trade_date"].(string)
	date, err := normalizeAPIDate(run.TargetTradeDate)
	reportDate, reportErr := normalizeAPIDate(target)
	if err != nil || reportErr != nil || date != reportDate || report["job"] != job.name ||
		scope["environment"] != string(job.server.cfg.Service.Environment) || scope["asset_class"] != "securities" || scope["performance_only"] != job.performance {
		return false
	}
	if id, exists := report["run_id"]; exists && (id != run.RunID || run.RunID == "" || strings.TrimSpace(run.RunID) != run.RunID) {
		return false
	}
	if ok, known := report["ok"].(bool); !known || (!ok && run.Status != "failed") || (run.Skipped && run.Status != "skipped" && run.Status != "failed") {
		return false
	}
	if !job.matchesSelection(report["selected_account_ids"], false) {
		return false
	}
	if rows, exists := report["accounts"]; exists && !job.matchesSelection(rows, true) {
		return false
	}
	return job.validReferences(report)
}

func (job securitiesJob) matchesSelection(value any, rows bool) bool {
	items, ok := value.([]any)
	if !ok || len(items) != len(job.ids) {
		return false
	}
	ids := make([]string, len(items))
	for i, item := range items {
		if rows {
			row, _ := item.(map[string]any)
			item = row["account_id"]
		}
		ids[i], _ = item.(string)
	}
	slices.Sort(ids)
	return slices.Equal(ids, job.ids)
}

// Snapshots and performance summaries can cover subsets of the selection.
// Never allow a foreign logical ID in one of those nested results.
func (job securitiesJob) validReferences(value any) bool {
	switch doc := value.(type) {
	case map[string]any:
		for key, v := range doc {
			k := strings.ToLower(key)
			switch {
			case k == "account_id":
				id, _ := v.(string)
				if _, ok := slices.BinarySearch(job.ids, id); !ok {
					return false
				}
			case k == "accounts":
				// Summary objects use a count; result objects carry account rows.
				switch rows := v.(type) {
				case []any:
					for _, item := range rows {
						row, _ := item.(map[string]any)
						if _, ok := row["account_id"].(string); !ok {
							return false
						}
					}
				case json.Number:
				default:
					return false
				}
			case k == "compared_accounts" || k == "changed_accounts":
				// Canonical comparison totals are counts, not account lists.
				if _, ok := v.(json.Number); !ok {
					return false
				}
			case k == "account_ids" || strings.HasSuffix(k, "_account_ids") || strings.HasSuffix(k, "_accounts"):
				items, ok := v.([]any)
				if !ok {
					return false
				}
				for _, item := range items {
					id, _ := item.(string)
					if _, ok := slices.BinarySearch(job.ids, id); !ok {
						return false
					}
				}
			case k == "environment" && v != string(job.server.cfg.Service.Environment), k == "asset_class" && v != "securities", k == "relay_job_scope":
				return false
			}
			if !job.validReferences(v) {
				return false
			}
		}
	case []any:
		for _, item := range doc {
			if !job.validReferences(item) {
				return false
			}
		}
	}
	return true
}
