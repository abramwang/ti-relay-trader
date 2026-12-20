package futures

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ti-relay-trader/internal/traffic"
)

func (s *CommandStore) publishServiceTrade(ctx context.Context, reg CommandRegistration, target TestQueryTarget, approval TestTradeApproval, transport queryPublicationTransport) (QueryPublication, error) {
	pub, err := s.publishTestTrade(ctx, reg.Scope, reg.CommandID, reg.Original.MessageID, target, approval, transport)
	blocked := errors.Is(err, traffic.ErrBlocked) || errors.Is(err, traffic.ErrUnavailable)
	if pub.CommandID != 0 || (!blocked && !errors.Is(err, ErrQueryPublishGate)) {
		return pub, err
	}
	failed, e := s.recordServicePreflightFailure(ctx, reg, target, approval)
	if blocked && failed.State == "not_published" {
		failed.TrafficWarning = err.Error()
	}
	return failed, e
}

// Called only after this service's publication returned before committing an
// attempt. An attempted/unknown publication can never take this path.
func (s *CommandStore) recordServicePreflightFailure(ctx context.Context, reg CommandRegistration, target TestQueryTarget, a TestTradeApproval) (QueryPublication, error) {
	if !a.relayExecution() || a.AssessmentID != "relay-order-service-v1" {
		return QueryPublication{}, ErrStreamIdentity
	}
	tx, err := beginFuturesTransaction(ctx, s.db)
	if err != nil {
		return QueryPublication{}, err
	}
	defer tx.Rollback()
	var id int64
	if err = tx.QueryRowContext(ctx, `SELECT command_id FROM futures_commands WHERE command_id=$1 AND route_key=$2 FOR UPDATE`, reg.CommandID, string(commandRouteBytes(reg.Scope.Route))).Scan(&id); err != nil {
		return QueryPublication{}, err
	}
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM futures_test_trade_publications WHERE command_id=$1`, id).Scan(&state)
	if err == nil {
		return QueryPublication{}, ErrQueryPublishUnknown
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return QueryPublication{}, err
	}
	binding, _ := json.Marshal(struct {
		Target   TestQueryTarget   `json:"target"`
		Approval TestTradeApproval `json:"approval"`
	}{target, a})
	key := serviceTradeAssessmentKey(reg, a)
	_, err = tx.ExecContext(ctx, `INSERT INTO futures_test_trade_publications(command_id,assessment_key,action,target_json,proof_json,state,reason,finished_at) VALUES($1,$2,$3,$4,'{"failure_stage":"prepublication","append_invoked":false}','not_published','prepublication_gate_closed',clock_timestamp())`, id, key, reg.Original.Action, binding)
	if err != nil {
		return QueryPublication{}, err
	}
	if err = setCommandPending(ctx, tx, id, false); err != nil {
		return QueryPublication{}, err
	}
	if err = tx.Commit(); err != nil {
		return QueryPublication{}, err
	}
	return publicationResult(id, "not_published", "", "prepublication_gate_closed", false), ErrQueryPublishGate
}

func serviceTradeAssessmentKey(c CommandRegistration, a TestTradeApproval) string {
	gateway, day := "", ""
	if c.Original.Cancel != nil {
		gateway, day = c.Original.Cancel.GatewayOrderID, c.Original.Cancel.TradeDate
	} else {
		gateway, day = c.Original.Orders[0].GatewayOrderID, c.Original.Orders[0].TradeDate
	}
	return string(framed("ctp.test.day-order.v1/", string(commandRouteBytes(c.Scope.Route)), a.AssessmentID, day, gateway))
}
