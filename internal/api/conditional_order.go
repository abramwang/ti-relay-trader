package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/trading"
)

var conditionalID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.:-]{0,127}$`)

const conditionalEnvironmentHeader = "X-Relay-Expected-Environment"

// Check the selected account's route. The caller's assertion never selects a
// Redis source or grants a trading capability. Legacy callers are TEST only.
func (s *Server) conditionalStream(account string, headers http.Header) (string, bool) {
	values := headers.Values(conditionalEnvironmentHeader)
	expected := config.EnvironmentTest
	if len(values) == 1 {
		expected = config.Environment(values[0])
	} else if len(values) != 0 {
		return "", false
	}
	route, ok := s.cfg.AccountRoute(account)
	if !ok || expected != s.cfg.Service.Environment || route.BrokerID != "huaxin" || route.GatewayID != account {
		return "", false
	}
	redisEnv := s.cfg.Redis.Env
	if !(expected == config.EnvironmentTest && redisEnv == "test" ||
		expected == config.EnvironmentProduction && redisEnv == "prod" && !route.Simulated) ||
		route.StreamPrefix != "relay:"+redisEnv+":v1:huaxin:"+account {
		return "", false
	}
	return route.StreamPrefix + ":cmd.trade", true
}

func matchesConditionalScope(v ledger.ConditionalReceipt, account, key, stream string) bool {
	return v.StreamKey == stream && v.AccountID == account && v.Order.AccountID == account &&
		v.IdempotencyKey == key && v.Order.IdempotencyKey == key
}

func (s *Server) conditionalEnabled(id string) bool {
	return s.readOnlyProfile && s.cfg.Service.Environment == config.EnvironmentTest && s.simulationBaseline != nil &&
		s.singleTrades != nil && s.singleTrades.Account == id && s.singleTrades.Traffic != nil && s.singleTrades.Lookup != nil && s.feeReader() != nil
}

func (s *Server) accountSubmitEnabled(id string) bool {
	return s.conditionalEnabled(id) && s.singleTrades.Window != nil && s.singleTrades.LookupCancel != nil
}

func (s *Server) handleOrderIntent(w http.ResponseWriter, r *http.Request) {
	account := r.PathValue("account")
	if !s.conditionalEnabled(account) {
		httpx.WriteNotFound(w, r)
		return
	}
	stream, ok := s.conditionalStream(account, r.Header)
	if !ok {
		httpx.WriteError(w, r, http.StatusConflict, "ACCOUNT_SCOPE_MISMATCH", "conditional account route mismatch", nil)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if len(r.Header.Values("Idempotency-Key")) != 1 || !conditionalID.MatchString(key) {
		httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "one original Idempotency-Key header required", nil)
		return
	}
	if r.URL.RawQuery != "" && r.URL.RawQuery != "action=order.cancel" {
		httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "only action=order.cancel is supported", nil)
		return
	}
	if r.URL.RawQuery == "action=order.cancel" {
		if s.singleTrades.LookupCancel == nil {
			httpx.WriteNotFound(w, r)
			return
		}
		c, err := s.singleTrades.LookupCancel(r.Context(), account, key)
		if errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
			httpx.WriteNotFound(w, r)
			return
		}
		if err != nil {
			s.writeOrderError(w, r, err)
			return
		}
		if c.Action != "order.cancel" || c.AccountID != account || c.Order.AccountID != account ||
			c.IdempotencyKey != key || c.StreamKey != stream || c.Publication != "published" || c.StreamID == "" {
			s.writeOrderError(w, r, ledger.ErrSecuritiesCommandUncertain)
			return
		}
		httpx.WriteOK(w, r, 200, c)
		return
	}
	receipt, err := s.singleTrades.Lookup(r.Context(), account, key)
	if errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
		httpx.WriteNotFound(w, r)
		return
	}
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	if !matchesConditionalScope(receipt, account, key, stream) {
		s.writeOrderError(w, r, ledger.ErrSecuritiesCommandUncertain)
		return
	}
	httpx.WriteOK(w, r, 200, receipt)
}

func (s *Server) submitConditional(w http.ResponseWriter, r *http.Request, req trading.SubmitOrderRequest, raw json.RawMessage) {
	if !s.conditionalEnabled(req.AccountID) || raw == nil && !s.accountSubmitEnabled(req.AccountID) {
		s.writeOrderError(w, r, orderflow.ErrTradingDisabled)
		return
	}
	stream, ok := s.conditionalStream(req.AccountID, r.Header)
	if !ok {
		httpx.WriteError(w, r, http.StatusConflict, "ACCOUNT_SCOPE_MISMATCH", "conditional account route mismatch", nil)
		return
	}
	var c ledger.OrderCondition
	managed := raw == nil
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !conditionalID.MatchString(req.IdempotencyKey) || !conditionalID.MatchString(req.GatewayOrderID) ||
		(!managed || req.BasketID != "") && !conditionalID.MatchString(req.BasketID) ||
		managed && len(r.Header.Values(conditionalEnvironmentHeader)) != 1 ||
		!managed && (dec.Decode(&c) != nil || !conditionalID.MatchString(c.BaselineID) ||
			c.LedgerRevision == "" || c.PolicyRevision < 1 || c.FeeRuleID == "" || c.FeeRuleVersion < 1) || req.TradeDate == "" {
		httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "invalid order condition or missing explicit order, date or idempotency key", nil)
		return
	}
	if req.ClientOrderID == "" {
		req.ClientOrderID = req.GatewayOrderID
	}
	day, err := time.Parse(time.DateOnly, req.TradeDate)
	if err != nil {
		s.writeOrderError(w, r, trading.ErrInvalidSchema)
		return
	}
	lookup := s.singleTrades.Lookup
	existing, err := lookup(r.Context(), req.AccountID, req.IdempotencyKey)
	if err == nil {
		if !matchesConditionalScope(existing, req.AccountID, req.IdempotencyKey, stream) {
			s.writeOrderError(w, r, ledger.ErrSecuritiesCommandUncertain)
			return
		}
		if existing.Order != req || existing.AccountManaged != managed || !managed && existing.Condition != c {
			s.writeOrderError(w, r, orderflow.ErrIdempotencyConflict)
			return
		}
		existing.Replayed = true
		httpx.WriteOK(w, r, 200, existing)
		return
	}
	if !errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
		s.writeOrderError(w, r, err)
		return
	}

	reader := s.simulationBaseline
	reader.mu.Lock()
	fixed := reader.fixed
	if managed {
		fixed = s.singleTrades.Window.Load()
	}
	if fixed == nil || !managed && fixed.Manifest.BaselineID != c.BaselineID || fixed.Manifest.Scope.TradeDate != day.Format("20060102") {
		reader.mu.Unlock()
		httpx.WriteError(w, r, http.StatusConflict, "ORDER_CONDITION_FAILED", ledger.ErrOrderCondition.Error(),
			map[string]any{"reasons": []string{"fixed_baseline_unavailable"}})
		return
	}
	var proof *ledger.ConditionalRegistration
	if managed {
		reader.mu.Unlock()
		proof, err = fixed.AccountReservation(string(s.cfg.Service.Environment), req, time.Now())
	} else {
		latest, readErr := s.simulationWindow(r.Context(), req.AccountID)
		reader.mu.Unlock()
		if readErr != nil || !fixed.Matches(latest) {
			reason := "baseline_changed"
			if readErr != nil {
				reason = baselineReason(readErr)
			}
			httpx.WriteError(w, r, http.StatusConflict, "ORDER_CONDITION_FAILED", ledger.ErrCurrentBaselineStale.Error(),
				map[string]any{"reasons": []string{reason}})
			return
		}
		proof, err = fixed.Reservation(string(s.cfg.Service.Environment), c, req, time.Now())
	}
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	// The sender checks session and the store locks and compares the revision
	// again inside the draft/registration transaction, after the market lookup.
	result, err := s.singleTrades.Orders.SubmitOrder(r.Context(), req, orderflow.SubmitOptions{RequestID: httpx.RequestID(r), Reservation: proof})
	if err != nil {
		s.writeOrderError(w, r, err)
		return
	}
	accepted, err := lookup(r.Context(), req.AccountID, req.IdempotencyKey)
	if err != nil || !matchesConditionalScope(accepted, req.AccountID, req.IdempotencyKey, stream) ||
		accepted.MessageID != result.MessageID || accepted.Order != req || accepted.AccountManaged != managed || !managed && accepted.Condition != c {
		s.writeOrderError(w, r, ledger.ErrSecuritiesCommandUncertain)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, accepted)
}
