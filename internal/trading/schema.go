package trading

import "time"

type Exchange string

const (
	ExchangeSH Exchange = "SH"
	ExchangeSZ Exchange = "SZ"
	ExchangeBJ Exchange = "BJ"
)

type TradeSide string

const (
	TradeSideBuy        TradeSide = "B"
	TradeSideSell       TradeSide = "S"
	TradeSidePurchase   TradeSide = "P"
	TradeSideRedemption TradeSide = "R"
)

type BusinessType string

const (
	BusinessTypeStock BusinessType = "S"
	BusinessTypeETF   BusinessType = "E"
)

type OffsetType string

const (
	OffsetTypeOpen  OffsetType = "O"
	OffsetTypeClose OffsetType = "C"
)

type AccountStatus string

const (
	AccountStatusEnabled  AccountStatus = "enabled"
	AccountStatusDisabled AccountStatus = "disabled"
	AccountStatusReadonly AccountStatus = "readonly"
)

type OrderStatus string

const (
	OrderStatusCreated         OrderStatus = "created"
	OrderStatusAccepted        OrderStatus = "accepted"
	OrderStatusWorking         OrderStatus = "working"
	OrderStatusPartiallyFilled OrderStatus = "partially_filled"
	OrderStatusFilled          OrderStatus = "filled"
	OrderStatusCancelled       OrderStatus = "cancelled"
	OrderStatusRejected        OrderStatus = "rejected"
)

type GatewayStatus string

const (
	GatewayStatusAccepted  GatewayStatus = "accepted"
	GatewayStatusWorking   GatewayStatus = "working"
	GatewayStatusFilled    GatewayStatus = "filled"
	GatewayStatusCancelled GatewayStatus = "cancelled"
	GatewayStatusRejected  GatewayStatus = "rejected"
)

type ReplyStatus string

const (
	ReplyStatusAccepted  ReplyStatus = "accepted"
	ReplyStatusPartial   ReplyStatus = "partial"
	ReplyStatusCompleted ReplyStatus = "completed"
	ReplyStatusRejected  ReplyStatus = "rejected"
	ReplyStatusFailed    ReplyStatus = "failed"
)

type EventType string

const (
	EventTypeOrder       EventType = "order.event"
	EventTypeFill        EventType = "fill.event"
	EventTypeOrderCancel EventType = "order.cancel.event"
)

type ErrorCode string

const (
	ErrorOK                         ErrorCode = "OK"
	ErrorBadCommandBody             ErrorCode = "BAD_COMMAND_BODY"
	ErrorMissingMessageID           ErrorCode = "MISSING_MESSAGE_ID"
	ErrorUnknownAction              ErrorCode = "UNKNOWN_ACTION"
	ErrorInvalidArgument            ErrorCode = "INVALID_ARGUMENT"
	ErrorInvalidBatch               ErrorCode = "INVALID_BATCH"
	ErrorBatchRejected              ErrorCode = "BATCH_REJECTED"
	ErrorOrderSubmitRejected        ErrorCode = "ORDER_SUBMIT_REJECTED"
	ErrorOrderNotFound              ErrorCode = "ORDER_NOT_FOUND"
	ErrorOrderTerminalNotCancelable ErrorCode = "ORDER_TERMINAL_NOT_CANCELABLE"
	ErrorOrderNotReadyForCancel     ErrorCode = "ORDER_NOT_READY_FOR_CANCEL"
	ErrorCancelSubmitFailed         ErrorCode = "CANCEL_SUBMIT_FAILED"
	ErrorQuerySubmitFailed          ErrorCode = "QUERY_SUBMIT_FAILED"
	ErrorQueryFailed                ErrorCode = "QUERY_FAILED"
	ErrorIdempotencyConflict        ErrorCode = "IDEMPOTENCY_CONFLICT"
	ErrorBrokerNotReady             ErrorCode = "BROKER_NOT_READY"
	ErrorBrokerRejected             ErrorCode = "BROKER_REJECTED"
	ErrorActionStreamMismatch       ErrorCode = "ACTION_STREAM_MISMATCH"
	ErrorMessageIDConflict          ErrorCode = "MESSAGE_ID_CONFLICT"
	ErrorAccountMismatch            ErrorCode = "ACCOUNT_MISMATCH"
	ErrorBrokerCancelRejected       ErrorCode = "BROKER_CANCEL_REJECTED"
	ErrorCancelResponseTimeout      ErrorCode = "CANCEL_RESPONSE_TIMEOUT"
	ErrorCommandOutcomeUnknown      ErrorCode = "COMMAND_OUTCOME_UNKNOWN"
	ErrorQueryInterrupted           ErrorCode = "QUERY_INTERRUPTED"
	ErrorInvalidOrdinaryFill        ErrorCode = "INVALID_ORDINARY_FILL"
	ErrorFillOrderContextMismatch   ErrorCode = "FILL_ORDER_CONTEXT_MISMATCH"
)

type Account struct {
	AccountID      string            `json:"account_id"`
	BrokerID       string            `json:"broker_id"`
	GatewayID      string            `json:"gateway_id"`
	StreamPrefix   string            `json:"stream_prefix,omitempty"`
	Status         AccountStatus     `json:"status"`
	Enabled        bool              `json:"enabled"`
	TradingEnabled bool              `json:"trading_enabled"`
	Simulated      bool              `json:"simulated"`
	Tags           map[string]string `json:"tags,omitempty"`
	UpdatedAt      time.Time         `json:"updated_at,omitempty"`
}

type Asset struct {
	AccountID              string    `json:"account_id"`
	CashAvailable          float64   `json:"cash_available"`
	CashTotal              float64   `json:"cash_total"`
	NetAsset               float64   `json:"net_asset"`
	MarketValue            float64   `json:"market_value"`
	StockValue             float64   `json:"stock_value,omitempty"`
	FundValue              float64   `json:"fund_value,omitempty"`
	ReverseRepoReceivable  float64   `json:"reverse_repo_receivable"`
	Commission             float64   `json:"commission,omitempty"`
	DayProfit              float64   `json:"day_profit,omitempty"`
	AccountDayPnL          *float64  `json:"account_day_pnl,omitempty"`
	AccountDayPnLSource    string    `json:"account_day_pnl_source,omitempty"`
	AccountDayPnLTradeDate string    `json:"account_day_pnl_trade_date,omitempty"`
	AccountDayPnLStatus    string    `json:"account_day_pnl_status,omitempty"`
	AccountDayPnLReason    string    `json:"account_day_pnl_reason,omitempty"`
	PositionProfit         float64   `json:"position_profit,omitempty"`
	CloseProfit            float64   `json:"close_profit,omitempty"`
	Credit                 float64   `json:"credit,omitempty"`
	UpdatedAt              time.Time `json:"updated_at,omitempty"`
}

type Position struct {
	AccountID        string    `json:"account_id"`
	TradeDate        string    `json:"trade_date,omitempty"`
	SnapshotType     string    `json:"snapshot_type,omitempty"`
	Symbol           string    `json:"symbol"`
	Name             string    `json:"name,omitempty"`
	Exchange         Exchange  `json:"exchange"`
	Quantity         int64     `json:"quantity"`
	SellableQty      int64     `json:"sellable_qty"`
	InitialQty       int64     `json:"initial_qty,omitempty"`
	TodayQty         int64     `json:"today_qty,omitempty"`
	AvgCost          float64   `json:"avg_cost"`
	TotalCost        float64   `json:"total_cost,omitempty"`
	AvgCostSource    string    `json:"avg_cost_source,omitempty"`
	CostComplete     bool      `json:"cost_complete"`
	LastPrice        float64   `json:"last_price,omitempty"`
	MarketValue      float64   `json:"market_value"`
	UnrealizedPnL    float64   `json:"unrealized_pnl,omitempty"`
	DayUnrealizedPnL float64   `json:"day_unrealized_pnl,omitempty"`
	SettledProfit    float64   `json:"settled_profit,omitempty"`
	ShareholderID    string    `json:"shareholder_id,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

type SubmitOrderRequest struct {
	AccountID      string       `json:"account_id"`
	ClientOrderID  string       `json:"client_order_id,omitempty"`
	GatewayOrderID string       `json:"gateway_order_id,omitempty"`
	TradeDate      string       `json:"trade_date,omitempty"`
	Symbol         string       `json:"symbol"`
	Exchange       Exchange     `json:"exchange"`
	TradeSide      TradeSide    `json:"trade_side"`
	BusinessType   BusinessType `json:"business_type"`
	OffsetType     OffsetType   `json:"offset_type,omitempty"`
	Price          float64      `json:"price"`
	Qty            int64        `json:"qty"`
	IdempotencyKey string       `json:"idempotency_key,omitempty"`
	StrategyType   string       `json:"strategy_type,omitempty"`
	StrategyID     string       `json:"strategy_id,omitempty"`
	BasketID       string       `json:"basket_id,omitempty"`
	ParentOrderID  string       `json:"parent_order_id,omitempty"`
	T0OrderGroupID string       `json:"t0_order_group_id,omitempty"`
}

type BatchSubmitOrderRequest struct {
	AccountID      string               `json:"account_id"`
	Orders         []SubmitOrderRequest `json:"orders"`
	IdempotencyKey string               `json:"idempotency_key,omitempty"`
}

type CancelOrderRequest struct {
	AccountID      string `json:"account_id"`
	GatewayOrderID string `json:"gateway_order_id"`
	CancelID       string `json:"cancel_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type Order struct {
	DayEnd            *OrderDayEnd   `json:"day_end,omitempty"`
	AccountID         string         `json:"account_id"`
	ClientOrderID     string         `json:"client_order_id,omitempty"`
	GatewayOrderID    string         `json:"gateway_order_id"`
	OrderID           int64          `json:"order_id,omitempty"`
	OrderStreamID     string         `json:"order_stream_id,omitempty"`
	CounterSessionID  string         `json:"counter_session_id,omitempty"`
	TradeDate         string         `json:"trade_date,omitempty"`
	Symbol            string         `json:"symbol"`
	Name              string         `json:"name,omitempty"`
	Exchange          Exchange       `json:"exchange"`
	TradeSide         TradeSide      `json:"trade_side"`
	BusinessType      BusinessType   `json:"business_type"`
	OffsetType        OffsetType     `json:"offset_type,omitempty"`
	LimitPrice        float64        `json:"limit_price"`
	OrderQty          int64          `json:"order_qty"`
	SubmittedQty      int64          `json:"submitted_qty,omitempty"`
	CumFilledQty      int64          `json:"cum_filled_qty"`
	LeavesQty         int64          `json:"leaves_qty"`
	CancelledQty      int64          `json:"cancelled_qty,omitempty"`
	InvalidQty        int64          `json:"invalid_qty,omitempty"`
	AvgFillPrice      float64        `json:"avg_fill_price,omitempty"`
	Fee               float64        `json:"fee,omitempty"`
	Status            OrderStatus    `json:"status"`
	GatewayStatus     GatewayStatus  `json:"gateway_status"`
	AdapterStatusCode int            `json:"adapter_status_code,omitempty"`
	AdapterStatusName string         `json:"adapter_status_name,omitempty"`
	IsTerminal        bool           `json:"is_terminal"`
	RejectCode        ErrorCode      `json:"reject_code,omitempty"`
	RejectMessage     string         `json:"reject_message,omitempty"`
	OriginMessageID   string         `json:"origin_message_id,omitempty"`
	RequestID         string         `json:"request_id,omitempty"`
	IdempotencyKey    string         `json:"idempotency_key,omitempty"`
	ShareholderID     string         `json:"shareholder_id,omitempty"`
	StrategyType      string         `json:"strategy_type,omitempty"`
	StrategyID        string         `json:"strategy_id,omitempty"`
	BasketID          string         `json:"basket_id,omitempty"`
	ParentOrderID     string         `json:"parent_order_id,omitempty"`
	T0OrderGroupID    string         `json:"t0_order_group_id,omitempty"`
	CreatedAt         time.Time      `json:"created_at,omitempty"`
	AcceptedAt        time.Time      `json:"accepted_at,omitempty"`
	InsertedAt        time.Time      `json:"inserted_at,omitempty"`
	LastUpdatedAt     time.Time      `json:"last_updated_at,omitempty"`
	TerminalAt        time.Time      `json:"terminal_at,omitempty"`
	AdapterContext    map[string]any `json:"adapter_context,omitempty"`
}

// OrderDayEnd is a read-side decision, never an OC event or a cancel attempt.
type OrderDayEnd struct {
	Reason          string      `json:"reason"`
	Basis           string      `json:"basis,omitempty"`
	OrderEventID    string      `json:"order_event_id,omitempty"`
	CaptureRunID    string      `json:"capture_run_id,omitempty"`
	OrderQueryID    string      `json:"order_query_message_id,omitempty"`
	FillQueryID     string      `json:"fill_query_message_id,omitempty"`
	RawStatus       OrderStatus `json:"raw_status"`
	RawLeavesQty    int64       `json:"raw_leaves_qty"`
	RawCancelledQty int64       `json:"raw_cancelled_qty"`
}

type Fill struct {
	FillID         string         `json:"fill_id"`
	AccountID      string         `json:"account_id"`
	GatewayOrderID string         `json:"gateway_order_id"`
	OrderID        int64          `json:"order_id,omitempty"`
	OrderStreamID  string         `json:"order_stream_id,omitempty"`
	Symbol         string         `json:"symbol"`
	Name           string         `json:"name,omitempty"`
	Exchange       Exchange       `json:"exchange"`
	TradeSide      TradeSide      `json:"trade_side"`
	BusinessType   BusinessType   `json:"business_type,omitempty"`
	Price          float64        `json:"price"`
	Qty            int64          `json:"qty"`
	Fee            float64        `json:"fee,omitempty"`
	TradeDate      string         `json:"trade_date,omitempty"`
	MatchTimestamp int64          `json:"match_timestamp,omitempty"`
	MatchedAt      time.Time      `json:"matched_at,omitempty"`
	ShareholderID  string         `json:"shareholder_id,omitempty"`
	StrategyType   string         `json:"strategy_type,omitempty"`
	StrategyID     string         `json:"strategy_id,omitempty"`
	BasketID       string         `json:"basket_id,omitempty"`
	ParentOrderID  string         `json:"parent_order_id,omitempty"`
	T0OrderGroupID string         `json:"t0_order_group_id,omitempty"`
	AdapterContext map[string]any `json:"adapter_context,omitempty"`
}

type ComponentTransfer struct {
	FillID             string         `json:"fill_id,omitempty"`
	AccountID          string         `json:"account_id"`
	GatewayOrderID     string         `json:"gateway_order_id"`
	OrderID            int64          `json:"order_id,omitempty"`
	OrderStreamID      string         `json:"order_stream_id,omitempty"`
	Symbol             string         `json:"symbol"`
	Name               string         `json:"name,omitempty"`
	Exchange           Exchange       `json:"exchange"`
	Price              float64        `json:"price"`
	Qty                int64          `json:"qty"`
	TradeSide          TradeSide      `json:"trade_side"`
	BusinessType       BusinessType   `json:"business_type"`
	RecordType         string         `json:"record_type"`
	TransferType       string         `json:"transfer_type,omitempty"`
	IsTransfer         bool           `json:"is_transfer"`
	ComponentSymbol    string         `json:"component_symbol"`
	ComponentName      string         `json:"component_name,omitempty"`
	ComponentExchange  Exchange       `json:"component_exchange"`
	ComponentQty       int64          `json:"component_qty"`
	ComponentValue     *float64       `json:"component_value"`
	CashSubstitution   bool           `json:"cash_substitution"`
	BrokerTradeSide    string         `json:"broker_trade_side,omitempty"`
	BrokerBusinessType string         `json:"broker_business_type,omitempty"`
	TradeDate          string         `json:"trade_date,omitempty"`
	MatchTimestamp     int64          `json:"match_timestamp,omitempty"`
	MatchedAt          time.Time      `json:"matched_at,omitempty"`
	ShareholderID      string         `json:"shareholder_id,omitempty"`
	StrategyType       string         `json:"strategy_type,omitempty"`
	StrategyID         string         `json:"strategy_id,omitempty"`
	BasketID           string         `json:"basket_id,omitempty"`
	ParentOrderID      string         `json:"parent_order_id,omitempty"`
	T0OrderGroupID     string         `json:"t0_order_group_id,omitempty"`
	AdapterContext     map[string]any `json:"adapter_context,omitempty"`
}

type OrderEvent struct {
	EventID        string         `json:"event_id"`
	EventType      EventType      `json:"event_type"`
	AccountID      string         `json:"account_id"`
	GatewayOrderID string         `json:"gateway_order_id"`
	Status         OrderStatus    `json:"status"`
	GatewayStatus  GatewayStatus  `json:"gateway_status"`
	IsTerminal     bool           `json:"is_terminal"`
	Order          Order          `json:"order"`
	ProducedAt     time.Time      `json:"produced_at,omitempty"`
	AdapterContext map[string]any `json:"adapter_context,omitempty"`
}

type FillEvent struct {
	EventID        string         `json:"event_id"`
	EventType      EventType      `json:"event_type"`
	AccountID      string         `json:"account_id"`
	GatewayOrderID string         `json:"gateway_order_id"`
	Fill           Fill           `json:"fill"`
	ProducedAt     time.Time      `json:"produced_at,omitempty"`
	AdapterContext map[string]any `json:"adapter_context,omitempty"`
}

type OrderQuery struct {
	// HTTP reads opt in; settlement and historical evidence use broker rows.
	ApplyDayEnd     bool        `json:"-"`
	AccountID       string      `json:"account_id,omitempty"`
	GatewayOrderID  string      `json:"gateway_order_id,omitempty"`
	ClientOrderID   string      `json:"client_order_id,omitempty"`
	OriginMessageID string      `json:"origin_message_id,omitempty"`
	Symbol          string      `json:"symbol,omitempty"`
	Exchange        Exchange    `json:"exchange,omitempty"`
	Status          OrderStatus `json:"status,omitempty"`
	TradeDate       string      `json:"trade_date,omitempty"`
	DateFrom        string      `json:"date_from,omitempty"`
	DateTo          string      `json:"date_to,omitempty"`
	History         bool        `json:"history,omitempty"`
	StrategyType    string      `json:"strategy_type,omitempty"`
	StrategyID      string      `json:"strategy_id,omitempty"`
	BasketID        string      `json:"basket_id,omitempty"`
	ParentOrderID   string      `json:"parent_order_id,omitempty"`
	T0OrderGroupID  string      `json:"t0_order_group_id,omitempty"`
	Limit           int         `json:"limit,omitempty"`
	Cursor          string      `json:"cursor,omitempty"`
}

type FillQuery struct {
	AccountID      string   `json:"account_id,omitempty"`
	GatewayOrderID string   `json:"gateway_order_id,omitempty"`
	Symbol         string   `json:"symbol,omitempty"`
	Exchange       Exchange `json:"exchange,omitempty"`
	TradeDate      string   `json:"trade_date,omitempty"`
	DateFrom       string   `json:"date_from,omitempty"`
	DateTo         string   `json:"date_to,omitempty"`
	History        bool     `json:"history,omitempty"`
	StrategyType   string   `json:"strategy_type,omitempty"`
	StrategyID     string   `json:"strategy_id,omitempty"`
	BasketID       string   `json:"basket_id,omitempty"`
	ParentOrderID  string   `json:"parent_order_id,omitempty"`
	T0OrderGroupID string   `json:"t0_order_group_id,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
}

type ComponentTransferQuery struct {
	AccountID      string   `json:"account_id,omitempty"`
	GatewayOrderID string   `json:"gateway_order_id,omitempty"`
	Symbol         string   `json:"symbol,omitempty"`
	Exchange       Exchange `json:"exchange,omitempty"`
	TradeDate      string   `json:"trade_date,omitempty"`
	DateFrom       string   `json:"date_from,omitempty"`
	DateTo         string   `json:"date_to,omitempty"`
	History        bool     `json:"history,omitempty"`
	BasketID       string   `json:"basket_id,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
}

type PositionQuery struct {
	AccountID    string   `json:"account_id"`
	Symbol       string   `json:"symbol,omitempty"`
	Exchange     Exchange `json:"exchange,omitempty"`
	TradeDate    string   `json:"trade_date,omitempty"`
	DateFrom     string   `json:"date_from,omitempty"`
	DateTo       string   `json:"date_to,omitempty"`
	SnapshotType string   `json:"snapshot_type,omitempty"`
	History      bool     `json:"history,omitempty"`
	Limit        int      `json:"limit,omitempty"`
	Cursor       string   `json:"cursor,omitempty"`
}
