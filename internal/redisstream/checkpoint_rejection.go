package redisstream

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

// ArchivedRejection describes one past report, not the current order or fill ledger.
type ArchivedRejection struct {
	TradeDate            string `json:"trade_date"`
	CheckCode            string `json:"check_code"`
	NoPositiveOrderQty   bool   `json:"no_positive_order_qty"`
	NoPositiveLimitPrice bool   `json:"no_positive_limit_price"`
}

// WithArchivedRejections runs only for the operations view, outside the
// cached health snapshot. Archive failures must not hide the original alert.
func (service *RuntimeObservability) WithArchivedRejections(ctx context.Context, snapshot RuntimeSnapshot) RuntimeSnapshot {
	store, ok := service.store.(interface {
		ReadCheckpointOrderEvents(context.Context, []ledger.StreamRef) (map[ledger.StreamRef]string, error)
	})
	env, err := config.Environment(snapshot.Environment).ProtocolEnv()
	if !ok || err != nil || service.cfg.Service.Environment != config.Environment(snapshot.Environment) {
		return snapshot
	}
	var refs []ledger.StreamRef
	for _, s := range snapshot.Streams {
		id, _ := s.ActiveError["stream_id"].(string)
		if s.Role == SuffixEvent && s.BrokerID == "huaxin" && s.AccountID != "" && s.GatewayID != "" &&
			(s.CheckpointErrorState == "historical_pending" || s.CheckpointErrorState == "observed_today") &&
			s.ActiveError["code"] == "CHECKPOINT_ERROR" && validCheckpointStreamID(id) &&
			strings.HasPrefix(s.LastError, id+": "+ledger.ErrOrderNotFound.Error()+": ") {
			refs = append(refs, ledger.StreamRef{Key: s.StreamKey, ID: id})
		}
	}
	if len(refs) == 0 {
		return snapshot
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	events, err := store.ReadCheckpointOrderEvents(ctx, refs)
	if err != nil || len(events) == 0 {
		return snapshot
	}
	snapshot.Streams = slices.Clone(snapshot.Streams)
	for i, s := range snapshot.Streams {
		id, _ := s.ActiveError["stream_id"].(string)
		if body, ok := events[ledger.StreamRef{Key: s.StreamKey, ID: id}]; ok {
			snapshot.Streams[i].ArchivedRejection = s.archivedRejection(env, id, body)
		}
	}
	return snapshot
}

func (s StreamRuntimeStatus) archivedRejection(env, id, body string) *ArchivedRejection {
	var msg genericMessage
	if ledger.ValidateCurrentBaselineSourceJSON([]byte(body)) != nil || json.Unmarshal([]byte(body), &msg) != nil ||
		msg.Protocol != Protocol || msg.MessageType != "event" || msg.MessageID == "" ||
		firstNonEmpty(msg.EventType, msg.EventName) != "order.event" ||
		(msg.Status != "" && msg.Status != string(trading.OrderStatusRejected)) ||
		msg.Routing != (routingMessage{Env: env, BrokerID: s.BrokerID, AccountID: s.AccountID, GatewayID: s.GatewayID}) ||
		s.StreamKey != "relay:"+env+":v1:"+s.BrokerID+":"+s.GatewayID+":"+SuffixEvent ||
		!strings.HasPrefix(msg.GatewayOrderID, "external-huaxin-") {
		return nil
	}
	// A missing cumulative quantity must not be inferred to mean zero.
	var p struct {
		orderPayload
		Cumulative *int64 `json:"cum_filled_qty"`
	}
	if json.Unmarshal(msg.Payload, &p) != nil || p.GatewayOrderID != msg.GatewayOrderID ||
		(p.AccountID != "" && p.AccountID != s.AccountID) || !p.IsTerminal ||
		p.GatewayStatus != string(trading.GatewayStatusRejected) ||
		(p.Status != "" && p.Status != string(trading.OrderStatusRejected)) ||
		p.Cumulative == nil || *p.Cumulative != 0 || p.LeavesQty != 0 || p.AvgFillPrice != 0 {
		return nil
	}
	day, err := parseCompactTradeDate(p.TradeDate)
	if err != nil {
		return nil
	}
	date := day.Format("2006-01-02")
	expected := fmt.Sprintf("%s: %s: %s/%s/%s", id, ledger.ErrOrderNotFound, s.AccountID, date, p.GatewayOrderID)
	if expected != s.LastError {
		return nil
	}
	gap := ArchivedRejection{
		TradeDate:            date,
		CheckCode:            ledger.OrderCheckCode(p.GatewayOrderID),
		NoPositiveOrderQty:   firstPositiveInt(p.OrderQty, p.Qty) <= 0,
		NoPositiveLimitPrice: firstPositive(p.LimitPrice, p.Price) <= 0,
	}
	if !gap.NoPositiveOrderQty && !gap.NoPositiveLimitPrice {
		return nil
	}
	return &gap
}
