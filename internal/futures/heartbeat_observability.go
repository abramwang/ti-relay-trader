package futures

import "encoding/json"

// Optional OC diagnostic slots. They neither grant execution nor constitute
// a complete connection log or a daily/cross-process SDK execution ledger.
type ConnectionObservation struct {
	LastFrontDisconnected *FrontDisconnectedObservation `json:"last_front_disconnected"`
	LastLoginSuccess      *LoginSuccessObservation      `json:"last_login_success"`
}

type FrontDisconnectedObservation struct {
	ReasonCode           int64  `json:"reason_code"`
	ObservedAt           string `json:"observed_at"`
	ConnectionGeneration *int64 `json:"connection_generation"`
}

type LoginSuccessObservation struct {
	ObservedAt           string `json:"observed_at"`
	ConnectionGeneration int64  `json:"connection_generation"`
	SDKRequestID         int64  `json:"sdk_request_id"`
	TradeDate            string `json:"trade_date"`
}

type SDKCallCounts struct {
	Scope               string `json:"scope"`
	ReqOrderInsertTotal *int64 `json:"req_order_insert_total"`
	ReqOrderActionTotal *int64 `json:"req_order_action_total"`
}

func decodeHeartbeatObservability(adapter rawObject, h *Heartbeat) error {
	if raw, ok := adapter["connection_observation"]; ok {
		obj, err := shape(raw, []string{"last_front_disconnected", "last_login_success"}, nil)
		if err != nil {
			return err
		}
		v := &ConnectionObservation{}
		if !literal(obj["last_front_disconnected"], "null") {
			d, err := shape(obj["last_front_disconnected"], []string{"reason_code", "observed_at", "connection_generation"}, nil)
			if err != nil {
				return err
			}
			reason, e1 := nullableInteger(d["reason_code"])
			generation, e2 := nullableInteger(d["connection_generation"])
			if e1 != nil || reason == nil || *reason < -2147483648 || *reason > 2147483647 || e2 != nil || generation != nil && *generation < 1 || !validTime(textField(d, "observed_at")) {
				return ErrQueryPublishGate
			}
			v.LastFrontDisconnected = &FrontDisconnectedObservation{*reason, textField(d, "observed_at"), generation}
		}
		if !literal(obj["last_login_success"], "null") {
			l, err := shape(obj["last_login_success"], []string{"observed_at", "connection_generation", "sdk_request_id", "trade_date"}, nil)
			if err != nil {
				return err
			}
			generation, e1 := nullableInteger(l["connection_generation"])
			request, e2 := nullableInteger(l["sdk_request_id"])
			if e1 != nil || generation == nil || *generation < 1 || e2 != nil || request == nil || *request < 1 || !validTime(textField(l, "observed_at")) || !validDay(textField(l, "trade_date")) {
				return ErrQueryPublishGate
			}
			v.LastLoginSuccess = &LoginSuccessObservation{textField(l, "observed_at"), *generation, *request, textField(l, "trade_date")}
		}
		h.ConnectionObservation = v
	}
	if raw, ok := adapter["sdk_call_counts"]; ok {
		obj, err := shape(raw, []string{"scope", "req_order_insert_total", "req_order_action_total"}, nil)
		if err != nil || textField(obj, "scope") != "counter_session" {
			return ErrQueryPublishGate
		}
		for _, key := range []string{"req_order_insert_total", "req_order_action_total"} {
			value, err := nullableInteger(obj[key])
			if err != nil || value != nil && (*value < 0 || *value > 9007199254740991) {
				return ErrQueryPublishGate
			}
		}
		var v SDKCallCounts
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		h.SDKCallCounts = &v
	}
	return nil
}
