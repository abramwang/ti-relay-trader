package api

import (
	"context"
	"net/http"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
)

type accountLifecycleReader interface {
	ListAccountLifecycleEvents(context.Context, string, string) ([]ledger.AccountLifecycleEvent, error)
}

func (s *Server) handleAccountLifecycle(w http.ResponseWriter, r *http.Request, accountID string) {
	if _, ok := s.cfg.AccountRoute(accountID); !ok {
		httpx.WriteNotFound(w, r)
		return
	}
	store, ok := s.aliases.(accountLifecycleReader)
	if !ok {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account operating history unavailable", nil)
		return
	}
	items, err := store.ListAccountLifecycleEvents(r.Context(), string(s.cfg.Service.Environment), accountID)
	if err != nil {
		s.logger.Warn("account_lifecycle_read_failed", "account_id", accountID, "error", err)
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account operating history unavailable", nil)
		return
	}
	if items == nil {
		items = []ledger.AccountLifecycleEvent{}
	}
	for _, item := range items {
		if item.AccountID != accountID || item.Environment != string(s.cfg.Service.Environment) {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account operating history unavailable", nil)
			return
		}
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{"account_id": accountID, "environment": s.cfg.Service.Environment, "timezone": "Asia/Shanghai", "events": items, "history_complete": false, "changes_permissions": false, "changes_performance": false})
}
