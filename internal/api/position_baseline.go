package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
)

type positionBaselineStore interface {
	GetPositionBaseline(context.Context, ledger.PositionBaselineQuery) (ledger.PositionBaselinePage, error)
}

func (s *Server) dayBaselineEnabled(id string) bool {
	_, allowed := s.cfg.ProfileJobAccount(id, false)
	_, readable := s.settles.(positionBaselineStore)
	return s.cfg.Service.Environment == config.EnvironmentTest && allowed && readable
}

func (s *Server) snapshotGroup(accountID, selected string) (securitiesJob, *ledger.PositionBaselineGroup) {
	accounts := make(map[string]*Server, len(s.cfg.Accounts))
	for _, a := range s.cfg.Accounts {
		accounts[a.AccountID] = s
	}
	job, valid := resolveSecuritiesJob(accounts, "post_close_settlement", selected)
	if !valid || !slices.Contains(job.ids, accountID) {
		return securitiesJob{}, nil
	}
	return job, &ledger.PositionBaselineGroup{OpenScope: job.openDigest, CaptureScope: job.captureDigest, CloseScope: job.digest, Route: job.route(accountID)}
}

func (s *Server) handlePositionBaseline(w http.ResponseWriter, r *http.Request, accountID string) {
	w.Header().Set("Cache-Control", "no-store")
	route, exists := s.cfg.AccountRoute(accountID)
	dayAccount := s.cfg.Service.Environment == config.EnvironmentTest && (s.readOnlyProfile || s.cfg.AccountProfile() != "")
	if !exists || (dayAccount && !s.dayBaselineEnabled(accountID)) {
		httpx.WriteNotFound(w, r)
		return
	}
	store, ok := s.settles.(positionBaselineStore)
	if !ok {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "position baseline store unavailable", nil)
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid position baseline query", nil)
		return
	}
	var group *ledger.PositionBaselineGroup
	var ids []string
	if dayAccount {
		_, group = s.snapshotGroup(accountID, accountID)
		if group == nil {
			httpx.WriteNotFound(w, r)
			return
		}
	} else if s.cfg.AccountProfile() != "" {
		var job securitiesJob
		job, group = s.snapshotGroup(accountID, values.Get("account_ids"))
		if group == nil || len(values["account_ids"]) != 1 {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "exact baseline account group required", nil)
			return
		}
		ids = job.ids
		delete(values, "account_ids")
	}
	for key := range values {
		switch key {
		case "trade_date", "snapshot_type", "baseline_id", "cursor", "limit":
		default:
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "unsupported position baseline query field", key)
			return
		}
		if len(values[key]) != 1 {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "duplicate query field", key)
			return
		}
	}
	dateValue := strings.TrimSpace(values.Get("trade_date"))
	date, err := normalizeAPIDate(dateValue)
	if dateValue == "" || err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "explicit trade_date required", nil)
		return
	}
	kind := strings.TrimSpace(values.Get("snapshot_type"))
	if !values.Has("snapshot_type") {
		kind = "close"
	}
	if kind != "close" && kind != "open" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "snapshot_type must be open or close", nil)
		return
	}
	limit := 500
	if values.Has("limit") {
		limit, err = strconv.Atoi(values.Get("limit"))
	}
	if err != nil || limit < 1 || limit > 500 {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "limit must be 1..500", nil)
		return
	}
	page, err := store.GetPositionBaseline(r.Context(), ledger.PositionBaselineQuery{
		Group:       group,
		Environment: string(s.cfg.Service.Environment), AccountID: accountID, BrokerID: route.BrokerID, GatewayID: route.GatewayID, TradeDate: date, SnapshotType: kind, Limit: limit, BaselineID: strings.TrimSpace(values.Get("baseline_id")), Cursor: strings.TrimSpace(values.Get("cursor")),
	})
	if err != nil {
		switch {
		case errors.Is(err, ledger.ErrJobRunScopeConflict):
			writeJobLedgerError(w, r, err)
		case errors.Is(err, ledger.ErrPositionBaselineChanged):
			httpx.WriteError(w, r, http.StatusConflict, "POSITION_BASELINE_CHANGED", err.Error(), nil)
		case errors.Is(err, ledger.ErrPositionBaselineTooLarge):
			httpx.WriteError(w, r, http.StatusUnprocessableEntity, "POSITION_BASELINE_TOO_LARGE", err.Error(), map[string]int{"max_rows": ledger.PositionBaselineMaxRows})
		case errors.Is(err, ledger.ErrInvalidLedgerInput):
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, err.Error(), nil)
		default:
			httpx.WriteError(w, r, http.StatusInternalServerError, httpx.CodeInternal, "position baseline read failed", nil)
		}
		return
	}
	if len(ids) > 0 {
		page.Query["account_ids"] = ids
	}
	httpx.WriteOK(w, r, http.StatusOK, page)
}
