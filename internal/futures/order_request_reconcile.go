package futures

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const closedOrderRequestReason = "unregistered_request_closed"

// ReconcileOrder never publishes. Under the registration route lock, an
// existing command keeps its actual state; an absent request is durably closed
// so a delayed submit cannot acquire permission to execute after this answer.
func (s *TestOrderService) ReconcileOrder(ctx context.Context, request OrderExecutionRequest) (OrderExecutionResult, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return OrderExecutionResult{}, err
	}
	r, err := DecodeOrderExecutionRequest(raw)
	if err != nil {
		return OrderExecutionResult{}, err
	}
	a, ok := s.accounts[r.Order.AccountID]
	if !ok {
		return OrderExecutionResult{}, ErrOrderRequestMissing
	}
	scope := a.Source.Scope
	tx, err := beginFuturesTransaction(ctx, s.store.db)
	if err != nil {
		return OrderExecutionResult{}, err
	}
	defer tx.Rollback()
	key := string(commandRouteBytes(scope.Route))
	if _, err = tx.ExecContext(ctx, `INSERT INTO futures_command_routes(route_key) VALUES($1) ON CONFLICT DO NOTHING`, key); err != nil {
		return OrderExecutionResult{}, err
	}
	var locked string
	if err = tx.QueryRowContext(ctx, `SELECT route_key FROM futures_command_routes WHERE route_key=$1 FOR UPDATE`, key).Scan(&locked); err != nil {
		return OrderExecutionResult{}, err
	}
	reg, err := serviceOrderRegistration(ctx, tx, scope, r.IdempotencyKey, &r.Order)
	if err != nil {
		return OrderExecutionResult{}, err
	}
	if reg != nil {
		result := serviceOrderResult(*reg, r.IdempotencyKey)
		result.Publication, err = readServicePublication(ctx, tx, *reg)
		return result, err
	}
	if result, err := readClosedOrderRequest(ctx, tx, scope, r.IdempotencyKey, &r.Order); result != nil || err != nil {
		if result != nil {
			return *result, err
		}
		return OrderExecutionResult{}, err
	}
	scopeRaw, _ := json.Marshal(scope)
	if _, err = tx.ExecContext(ctx, `INSERT INTO futures_closed_order_requests(route_key,request_key,scope_json,request_body,request_sha256) VALUES($1,$2,$3,$4,$5)`, key, r.IdempotencyKey, scopeRaw, raw, commandDigest(raw)); err != nil {
		return OrderExecutionResult{}, err
	}
	result := closedOrderResult(r)
	return result, tx.Commit()
}

func closedOrderResult(r OrderExecutionRequest) OrderExecutionResult {
	return OrderExecutionResult{IdempotencyKey: r.IdempotencyKey, Order: r.Order, RequestClosed: true,
		Publication: publicationResult(0, "not_published", "", closedOrderRequestReason, true)}
}

func readClosedOrderRequest(ctx context.Context, tx *sql.Tx, scope CommandScope, key string, expected *OrderPreviewRequest) (*OrderExecutionResult, error) {
	var raw, scopeRaw []byte
	var digest string
	err := tx.QueryRowContext(ctx, `SELECT request_body,request_sha256,scope_json FROM futures_closed_order_requests WHERE route_key=$1 AND request_key=$2`, string(commandRouteBytes(scope.Route)), key).Scan(&raw, &digest, &scopeRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := DecodeOrderExecutionRequest(raw)
	var storedScope CommandScope
	if err != nil || commandDigest(raw) != digest || json.Unmarshal(scopeRaw, &storedScope) != nil || storedScope != scope || r.IdempotencyKey != key || r.Order.AccountID != scope.Route.AccountID {
		return nil, ErrOrderRequestConflict
	}
	if expected != nil {
		original := r.Order
		price := original.Price
		original.Price = expected.Price
		if original != *expected || !equalDecimal(string(price), string(expected.Price)) {
			return nil, ErrOrderRequestConflict
		}
	}
	out := closedOrderResult(r)
	return &out, nil
}
