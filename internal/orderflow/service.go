package orderflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

var (
	ErrRouteNotFound                   = errors.New("account route not found")
	ErrAccountDisabled                 = errors.New("account is disabled")
	ErrTradingDisabled                 = errors.New("account trading is disabled")
	ErrOrderTerminalNotCancelable      = errors.New("order is terminal and cannot be cancelled")
	ErrOrderWithoutLeavesNotCancelable = errors.New("order has no leaves quantity and cannot be cancelled")
	ErrDuplicateGatewayOrder           = errors.New("gateway_order_id already exists")
	ErrIdempotencyConflict             = errors.New("idempotency key conflicts with an existing order")
	ErrUnsupportedBusinessType         = errors.New("business_type is not supported by relay order API")
	ErrMissingLedger                   = errors.New("ledger writer is required")
	ErrMissingPublisher                = errors.New("command publisher is required")
)

const (
	maxOrderQueryLimit    = 500
	maxFillQueryLimit     = 500
	maxTransferQueryLimit = 500
	maxFeeQueryLimit      = 500
	maxPositionQueryLimit = 2000
)

type LedgerWriter interface {
	UpsertAccount(ctx context.Context, account trading.Account) error
	CreateOrder(ctx context.Context, order trading.Order) error
	UpsertOrder(ctx context.Context, order trading.Order) error
	GetOrder(ctx context.Context, accountID string, gatewayOrderID string) (trading.Order, error)
	GetOrderByIdempotencyKey(ctx context.Context, accountID string, idempotencyKey string) (trading.Order, error)
	ListOrders(ctx context.Context, query trading.OrderQuery) ([]trading.Order, error)
	ListFills(ctx context.Context, query trading.FillQuery) ([]trading.Fill, error)
	ListOrderFeeRecords(ctx context.Context, query ledger.OrderFeeRecordQuery) ([]ledger.OrderFeeRecord, error)
	GetLatestAsset(ctx context.Context, accountID string) (trading.Asset, error)
	ListPositions(ctx context.Context, query trading.PositionQuery) ([]trading.Position, error)
	ListPositionSnapshots(ctx context.Context, query trading.PositionQuery) ([]trading.Position, error)
	ArchiveRawStreamMessage(ctx context.Context, message ledger.RawStreamMessage) error
	GetArchivedCommand(ctx context.Context, accountID string, action string, idempotencyKey string) (ledger.RawStreamMessage, error)
	GetArchivedCommandByMessageID(ctx context.Context, messageID string) (ledger.RawStreamMessage, error)
}

type CommandPublisher interface {
	PublishCommand(ctx context.Context, streamKey string, envelope redisstream.CommandEnvelope) (redisstream.CommandPublishResult, error)
}

type IDGenerator interface {
	NewID(prefix string) string
}

type Clock interface {
	Now() time.Time
}

type Service struct {
	cfg                config.Config
	ledger             LedgerWriter
	publisher          CommandPublisher
	ids                IDGenerator
	clock              Clock
	cancelMu           sync.Mutex
	commandJournal     SecuritiesCommandJournal
	verifiedCounterDay string
}

type Options struct {
	Config         config.Config
	Ledger         LedgerWriter
	Publisher      CommandPublisher
	IDs            IDGenerator
	Clock          Clock
	CommandJournal SecuritiesCommandJournal
	// Set by the account-bound sender after authenticating the live OC session,
	// never from an API client's proposed trade date.
	VerifiedCounterDay string
}

type SubmitOptions struct {
	RequestID   string
	Reservation *ledger.ConditionalRegistration
}

type BatchSubmitOptions struct {
	RequestID string
}

type CancelOptions struct {
	RequestID string
	// Supplied by the account publisher, never by the request payload.
	ReservationScope *ledger.CurrentBaselineScope
}

type RefreshOptions struct {
	RequestID string
	TradeDate string
}

type SubmitOrderResult struct {
	TrafficWarning string                           `json:"traffic_warning,omitempty"`
	AccountID      string                           `json:"account_id"`
	Action         string                           `json:"action"`
	Order          trading.Order                    `json:"order"`
	MessageID      string                           `json:"message_id"`
	StreamKey      string                           `json:"stream_key"`
	StreamID       string                           `json:"stream_id"`
	IdempotencyKey string                           `json:"idempotency_key"`
	RequestID      string                           `json:"request_id,omitempty"`
	Published      redisstream.CommandPublishResult `json:"published"`
	Replayed       bool                             `json:"replayed,omitempty"`
}

type CancelOrderResult struct {
	TrafficWarning string                           `json:"traffic_warning,omitempty"`
	AccountID      string                           `json:"account_id"`
	Action         string                           `json:"action"`
	Order          trading.Order                    `json:"order"`
	CancelID       string                           `json:"cancel_id"`
	MessageID      string                           `json:"message_id"`
	StreamKey      string                           `json:"stream_key"`
	StreamID       string                           `json:"stream_id"`
	IdempotencyKey string                           `json:"idempotency_key"`
	RequestID      string                           `json:"request_id,omitempty"`
	Published      redisstream.CommandPublishResult `json:"published"`
	Replayed       bool                             `json:"replayed,omitempty"`
}

type BatchSubmitOrderResult struct {
	TrafficWarning string                           `json:"traffic_warning,omitempty"`
	AccountID      string                           `json:"account_id"`
	Action         string                           `json:"action"`
	Orders         []trading.Order                  `json:"orders"`
	MessageID      string                           `json:"message_id"`
	StreamKey      string                           `json:"stream_key"`
	StreamID       string                           `json:"stream_id"`
	IdempotencyKey string                           `json:"idempotency_key"`
	RequestID      string                           `json:"request_id,omitempty"`
	Published      redisstream.CommandPublishResult `json:"published"`
	Replayed       bool                             `json:"replayed,omitempty"`
}

type RefreshQueryResult struct {
	Replayed       bool                             `json:"replayed,omitempty"`
	AccountID      string                           `json:"account_id"`
	Action         string                           `json:"action"`
	MessageID      string                           `json:"message_id"`
	StreamKey      string                           `json:"stream_key"`
	StreamID       string                           `json:"stream_id"`
	IdempotencyKey string                           `json:"idempotency_key"`
	RequestID      string                           `json:"request_id,omitempty"`
	Published      redisstream.CommandPublishResult `json:"published"`
}

type ListOrdersResult struct {
	Orders     []trading.Order    `json:"orders"`
	Query      trading.OrderQuery `json:"query"`
	Count      int                `json:"count"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

type ListFillsResult struct {
	Fills      []trading.Fill    `json:"fills"`
	Query      trading.FillQuery `json:"query"`
	Count      int               `json:"count"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

type ListOrderFeesResult struct {
	Fees       []ledger.OrderFeeRecord    `json:"fees"`
	Query      ledger.OrderFeeRecordQuery `json:"query"`
	Count      int                        `json:"count"`
	NextCursor string                     `json:"next_cursor,omitempty"`
}

type ListComponentTransfersResult struct {
	Transfers  []trading.ComponentTransfer    `json:"transfers"`
	Query      trading.ComponentTransferQuery `json:"query"`
	Count      int                            `json:"count"`
	NextCursor string                         `json:"next_cursor,omitempty"`
}

type GetAssetResult struct {
	Asset trading.Asset `json:"asset"`
}

type ListPositionsResult struct {
	Positions  []trading.Position    `json:"positions"`
	Query      trading.PositionQuery `json:"query"`
	Count      int                   `json:"count"`
	NextCursor string                `json:"next_cursor,omitempty"`
}

func New(opts Options) (*Service, error) {
	if opts.Ledger == nil {
		return nil, ErrMissingLedger
	}
	if opts.IDs == nil {
		opts.IDs = defaultIDGenerator{}
	}
	if opts.Clock == nil {
		opts.Clock = systemClock{}
	}
	journal, err := configuredCommandJournal(opts)
	if err != nil {
		return nil, err
	}
	return &Service{
		cfg:                opts.Config,
		ledger:             opts.Ledger,
		publisher:          opts.Publisher,
		ids:                opts.IDs,
		clock:              opts.Clock,
		commandJournal:     journal,
		verifiedCounterDay: opts.VerifiedCounterDay,
	}, nil
}

func (service *Service) SubmitOrder(ctx context.Context, req trading.SubmitOrderRequest, opts SubmitOptions) (SubmitOrderResult, error) {
	if opts.Reservation != nil {
		if _, ok := service.commandJournal.(*ledger.SecuritiesCommandStore); !ok || service.registeredProduction() ||
			service.cfg.AccountProfile() == "" || service.verifiedCounterDay == "" || !explicitCommandIDs(req.IdempotencyKey, req.GatewayOrderID) {
			return SubmitOrderResult{}, ErrTradingDisabled
		}
	}
	if err := req.Validate(); err != nil {
		return SubmitOrderResult{}, err
	}
	if service.registeredProduction() && !explicitCommandIDs(req.IdempotencyKey, req.GatewayOrderID) {
		return SubmitOrderResult{}, fmt.Errorf("%w: explicit idempotency_key and gateway_order_id required", trading.ErrInvalidSchema)
	}
	if err := validateSupportedSubmitOrder(req); err != nil {
		return SubmitOrderResult{}, err
	}
	route, err := service.routeForAccount(ctx, req.AccountID)
	if err != nil {
		return SubmitOrderResult{}, err
	}
	if service.publisher == nil {
		return SubmitOrderResult{}, ErrMissingPublisher
	}

	normalized := req
	if strings.TrimSpace(normalized.GatewayOrderID) == "" {
		normalized.GatewayOrderID = service.ids.NewID("gw")
	}
	if strings.TrimSpace(normalized.IdempotencyKey) == "" {
		normalized.IdempotencyKey = "order:" + normalized.AccountID + ":" + normalized.GatewayOrderID
	}
	if strings.TrimSpace(normalized.ClientOrderID) == "" {
		normalized.ClientOrderID = normalized.GatewayOrderID
	}

	now := service.clock.Now().UTC()
	if err := service.checkCounterDay(route, normalized.TradeDate); err != nil {
		return SubmitOrderResult{}, err
	}
	normalized.TradeDate = submitTradeDate(normalized.TradeDate, now)
	requestID := strings.TrimSpace(opts.RequestID)
	if existing, replayed, err := service.preflightSubmitOrder(ctx, normalized); err != nil {
		return SubmitOrderResult{}, err
	} else if replayed {
		if opts.Reservation != nil {
			return SubmitOrderResult{}, ErrIdempotencyConflict
		}
		return service.replayedSubmitResult(ctx, existing, normalized.IdempotencyKey, requestID)
	}

	managed := opts.Reservation != nil && opts.Reservation.AccountBasis != nil
	var warning string
	if managed {
		// Registration is mandatory for this path. It checks both limits
		// before creating anything, under this account's publication lock.
		scope, db := service.Traffic(normalized.AccountID)
		guard, err := scope.LockPublisher(ctx, db)
		if err != nil {
			return SubmitOrderResult{}, err
		}
		defer guard.Rollback()
	} else {
		release, warn, err := service.admit(ctx, normalized.AccountID, false, 1)
		if err != nil {
			return SubmitOrderResult{}, err
		}
		defer release()
		warning = warn
	}
	messageID := service.ids.NewID("msg-order-submit")
	if requestID == "" {
		requestID = service.ids.NewID("req-order-submit")
	}
	order := draftOrderFromRequest(normalized, now)
	order.OriginMessageID = messageID
	order.RequestID = requestID

	account := trading.Account{
		AccountID:      route.AccountID,
		BrokerID:       route.BrokerID,
		GatewayID:      route.GatewayID,
		StreamPrefix:   route.StreamPrefix,
		Status:         trading.AccountStatusEnabled,
		Enabled:        route.Enabled,
		TradingEnabled: route.TradingEnabled,
		Simulated:      route.Simulated,
		Tags: map[string]string{
			"source": "config",
		},
		UpdatedAt: now,
	}
	if err := service.ledger.UpsertAccount(ctx, account); err != nil {
		return SubmitOrderResult{}, err
	}
	if opts.Reservation != nil {
		opts.Reservation.Order = order
	} else if err := service.ledger.CreateOrder(ctx, order); err != nil {
		if errors.Is(err, ledger.ErrOrderConflict) {
			existing, replayed, preflightErr := service.preflightSubmitOrder(ctx, normalized)
			if preflightErr != nil {
				return SubmitOrderResult{}, preflightErr
			}
			if replayed {
				return service.replayedSubmitResult(ctx, existing, normalized.IdempotencyKey, requestID)
			}
		}
		return SubmitOrderResult{}, err
	}

	streamKey, err := redisstream.CommandStreamForAction(redisstream.NewStreams(route.StreamPrefix), redisstream.ActionOrderSubmit)
	if err != nil {
		return SubmitOrderResult{}, err
	}
	envelope := redisstream.NewCommandEnvelope(
		redisstream.ActionOrderSubmit,
		messageID,
		requestID,
		requestID,
		normalized.IdempotencyKey,
		normalized,
		now,
	)
	published, err := service.publishWithRegistration(ctx, streamKey, envelope, normalized.AccountID, normalized.GatewayOrderID, opts.Reservation)
	if err != nil {
		return SubmitOrderResult{}, err
	}
	if managed {
		warning = opts.Reservation.TrafficWarning()
	}

	return SubmitOrderResult{
		AccountID:      normalized.AccountID,
		Action:         redisstream.ActionOrderSubmit,
		Order:          order,
		MessageID:      messageID,
		StreamKey:      published.StreamKey,
		StreamID:       published.StreamID,
		IdempotencyKey: normalized.IdempotencyKey,
		RequestID:      requestID,
		Published:      published,
		TrafficWarning: warning,
	}, nil
}

func (service *Service) BatchSubmitOrders(ctx context.Context, req trading.BatchSubmitOrderRequest, opts BatchSubmitOptions) (BatchSubmitOrderResult, error) {
	if err := req.Validate(); err != nil {
		return BatchSubmitOrderResult{}, err
	}
	if service.registeredProduction() {
		for _, order := range req.Orders {
			if !explicitCommandIDs(req.IdempotencyKey, order.GatewayOrderID) {
				return BatchSubmitOrderResult{}, fmt.Errorf("%w: explicit batch idempotency_key and child gateway_order_id required", trading.ErrInvalidSchema)
			}
		}
	}
	route, err := service.routeForAccount(ctx, req.AccountID)
	if err != nil {
		return BatchSubmitOrderResult{}, err
	}
	if service.publisher == nil {
		return BatchSubmitOrderResult{}, ErrMissingPublisher
	}

	normalized := req
	now := service.clock.Now().UTC()
	requestID := strings.TrimSpace(opts.RequestID)
	if strings.TrimSpace(normalized.IdempotencyKey) == "" {
		normalized.IdempotencyKey = "batch:" + normalized.AccountID + ":" + service.ids.NewID("batch")
	}

	account := trading.Account{
		AccountID:      route.AccountID,
		BrokerID:       route.BrokerID,
		GatewayID:      route.GatewayID,
		StreamPrefix:   route.StreamPrefix,
		Status:         trading.AccountStatusEnabled,
		Enabled:        route.Enabled,
		TradingEnabled: route.TradingEnabled,
		Simulated:      route.Simulated,
		Tags: map[string]string{
			"source": "config",
		},
		UpdatedAt: now,
	}
	if err := service.ledger.UpsertAccount(ctx, account); err != nil {
		return BatchSubmitOrderResult{}, err
	}

	orders := make([]trading.Order, 0, len(normalized.Orders))
	replayedOrders := make([]trading.Order, 0, len(normalized.Orders))
	seenIdempotencyKeys := make(map[string]string, len(normalized.Orders))
	for i := range normalized.Orders {
		orderReq := normalized.Orders[i]
		if strings.TrimSpace(orderReq.AccountID) == "" {
			orderReq.AccountID = normalized.AccountID
		}
		if err := validateSupportedSubmitOrder(orderReq); err != nil {
			return BatchSubmitOrderResult{}, fmt.Errorf("orders[%d]: %w", i, err)
		}
		if strings.TrimSpace(orderReq.GatewayOrderID) == "" {
			orderReq.GatewayOrderID = service.ids.NewID("gw")
		}
		if strings.TrimSpace(orderReq.ClientOrderID) == "" {
			orderReq.ClientOrderID = orderReq.GatewayOrderID
		}
		if strings.TrimSpace(orderReq.IdempotencyKey) == "" {
			orderReq.IdempotencyKey = normalized.IdempotencyKey + ":" + orderReq.GatewayOrderID
		}
		if err := service.checkCounterDay(route, orderReq.TradeDate); err != nil {
			return BatchSubmitOrderResult{}, err
		}
		orderReq.TradeDate = submitTradeDate(orderReq.TradeDate, now)
		if previousGatewayOrderID, ok := seenIdempotencyKeys[orderReq.IdempotencyKey]; ok && previousGatewayOrderID != orderReq.GatewayOrderID {
			return BatchSubmitOrderResult{}, fmt.Errorf("%w: orders[%d].idempotency_key=%s already used by gateway_order_id=%s", ErrIdempotencyConflict, i, orderReq.IdempotencyKey, previousGatewayOrderID)
		}
		seenIdempotencyKeys[orderReq.IdempotencyKey] = orderReq.GatewayOrderID
		normalized.Orders[i] = orderReq

		if existing, replayed, err := service.preflightSubmitOrder(ctx, orderReq); err != nil {
			return BatchSubmitOrderResult{}, err
		} else if replayed {
			replayedOrders = append(replayedOrders, existing)
			continue
		}

		order := draftOrderFromRequest(orderReq, now)
		order.AdapterContext["batch_source"] = "relay-api"
		order.AdapterContext["batch_index"] = i
		orders = append(orders, order)
	}
	// A reused batch key with entirely different children must fail before
	// reserving any of their local IDs.
	if err := service.checkRegisteredBatch(ctx, normalized); err != nil {
		return BatchSubmitOrderResult{}, err
	}
	if len(replayedOrders) > 0 {
		if len(orders) == 0 {
			return service.replayedBatchSubmitResult(ctx, normalized.AccountID, replayedOrders, normalized.IdempotencyKey, requestID)
		}
		return BatchSubmitOrderResult{}, fmt.Errorf("%w: batch contains both replayed and new gateway_order_id values", ErrDuplicateGatewayOrder)
	}

	release, warning, err := service.admit(ctx, normalized.AccountID, false, int64(len(orders)))
	if err != nil {
		return BatchSubmitOrderResult{}, err
	}
	defer release()
	messageID := service.ids.NewID("msg-order-batch-submit")
	if requestID == "" {
		requestID = service.ids.NewID("req-order-batch-submit")
	}
	for i := range orders {
		orders[i].OriginMessageID = messageID
		orders[i].RequestID = requestID
		if err := service.ledger.CreateOrder(ctx, orders[i]); err != nil {
			if errors.Is(err, ledger.ErrOrderConflict) {
				existing, replayed, preflightErr := service.preflightSubmitOrder(ctx, normalized.Orders[i])
				if preflightErr != nil {
					return BatchSubmitOrderResult{}, preflightErr
				}
				if replayed {
					return BatchSubmitOrderResult{}, fmt.Errorf(
						"%w: batch order %s was reserved concurrently",
						ErrDuplicateGatewayOrder,
						existing.GatewayOrderID,
					)
				}
			}
			return BatchSubmitOrderResult{}, err
		}
	}

	streamKey, err := redisstream.CommandStreamForAction(redisstream.NewStreams(route.StreamPrefix), redisstream.ActionOrderBatchSubmit)
	if err != nil {
		return BatchSubmitOrderResult{}, err
	}
	envelope := redisstream.NewCommandEnvelope(
		redisstream.ActionOrderBatchSubmit,
		messageID,
		requestID,
		requestID,
		normalized.IdempotencyKey,
		normalized,
		now,
	)
	published, err := service.publishTradeCommand(ctx, streamKey, envelope, normalized.AccountID, "")
	if err != nil {
		return BatchSubmitOrderResult{}, err
	}

	return BatchSubmitOrderResult{
		AccountID:      normalized.AccountID,
		Action:         redisstream.ActionOrderBatchSubmit,
		Orders:         orders,
		MessageID:      messageID,
		StreamKey:      published.StreamKey,
		StreamID:       published.StreamID,
		IdempotencyKey: normalized.IdempotencyKey,
		RequestID:      requestID,
		Published:      published,
		TrafficWarning: warning,
	}, nil
}

func (service *Service) CancelOrder(ctx context.Context, req trading.CancelOrderRequest, opts CancelOptions) (CancelOrderResult, error) {
	if err := req.Validate(); err != nil {
		return CancelOrderResult{}, err
	}
	if service.registeredProduction() && !explicitCommandIDs(req.IdempotencyKey, req.CancelID) {
		return CancelOrderResult{}, fmt.Errorf("%w: explicit idempotency_key and cancel_id required", trading.ErrInvalidSchema)
	}
	route, err := service.routeForAccount(ctx, req.AccountID)
	if err != nil {
		return CancelOrderResult{}, err
	}
	if service.publisher == nil {
		return CancelOrderResult{}, ErrMissingPublisher
	}

	normalized := req
	if strings.TrimSpace(normalized.CancelID) == "" {
		normalized.CancelID = service.ids.NewID("cancel")
	}
	if strings.TrimSpace(normalized.IdempotencyKey) == "" {
		normalized.IdempotencyKey = "cancel:" + normalized.AccountID + ":" + normalized.GatewayOrderID + ":" + normalized.CancelID
	}

	service.cancelMu.Lock()
	defer service.cancelMu.Unlock()
	if replay, found, err := service.registeredCancelReplay(ctx, normalized); err != nil || found {
		return replay, err
	}

	archived, err := service.ledger.GetArchivedCommand(ctx, normalized.AccountID, redisstream.ActionOrderCancel, normalized.IdempotencyKey)
	if err == nil {
		previous, decodeErr := archivedCancelRequest(archived)
		if decodeErr != nil {
			return CancelOrderResult{}, decodeErr
		}
		if !sameCancelOrder(previous, normalized) {
			return CancelOrderResult{}, fmt.Errorf("%w: cancel idempotency_key=%s is already used by %s/%s", ErrIdempotencyConflict, normalized.IdempotencyKey, previous.GatewayOrderID, previous.CancelID)
		}
		order, getErr := service.ledger.GetOrder(ctx, normalized.AccountID, normalized.GatewayOrderID)
		if getErr != nil {
			return CancelOrderResult{}, getErr
		}
		metadata := metadataFromArchivedCommand(archived, normalized.IdempotencyKey, strings.TrimSpace(opts.RequestID))
		return CancelOrderResult{
			AccountID:      normalized.AccountID,
			Action:         redisstream.ActionOrderCancel,
			Order:          order,
			CancelID:       previous.CancelID,
			MessageID:      metadata.MessageID,
			StreamKey:      metadata.StreamKey,
			StreamID:       metadata.StreamID,
			IdempotencyKey: metadata.IdempotencyKey,
			RequestID:      metadata.RequestID,
			Published:      metadata.Published,
			Replayed:       true,
		}, nil
	}
	if !errors.Is(err, ledger.ErrArchivedCommandNotFound) {
		return CancelOrderResult{}, err
	}

	order, err := service.ledger.GetOrder(ctx, normalized.AccountID, normalized.GatewayOrderID)
	if err != nil {
		return CancelOrderResult{}, err
	}
	// Resolve only a new cancellation. Replaying its original idempotency
	// key above must still return the archived publication unchanged.
	target := []trading.Order{order}
	if err := service.applyDayEnd(ctx, target); err != nil {
		return CancelOrderResult{}, err
	}
	order = target[0]
	if order.IsTerminal || order.Status.Terminal() {
		return CancelOrderResult{}, fmt.Errorf("%w: %s/%s status=%s", ErrOrderTerminalNotCancelable, normalized.AccountID, normalized.GatewayOrderID, order.Status)
	}
	if order.OrderQty > 0 && order.LeavesQty <= 0 {
		return CancelOrderResult{}, fmt.Errorf("%w: %s/%s", ErrOrderWithoutLeavesNotCancelable, normalized.AccountID, normalized.GatewayOrderID)
	}

	now := service.clock.Now().UTC()
	if err := service.checkCounterDay(route, order.TradeDate); err != nil {
		return CancelOrderResult{}, err
	}
	release, warning, err := service.admit(ctx, normalized.AccountID, true, 1)
	if err != nil {
		return CancelOrderResult{}, err
	}
	defer release()
	if opts.ReservationScope != nil {
		store, ok := service.commandJournal.(*ledger.SecuritiesCommandStore)
		if !ok {
			return CancelOrderResult{}, ErrTradingDisabled
		}
		if err := store.CheckReservedCancel(ctx, *opts.ReservationScope, order); err != nil {
			return CancelOrderResult{}, err
		}
	}
	messageID := service.ids.NewID("msg-order-cancel")
	requestID := strings.TrimSpace(opts.RequestID)
	if requestID == "" {
		requestID = service.ids.NewID("req-order-cancel")
	}
	streamKey, err := redisstream.CommandStreamForAction(redisstream.NewStreams(route.StreamPrefix), redisstream.ActionOrderCancel)
	if err != nil {
		return CancelOrderResult{}, err
	}
	envelope := redisstream.NewCommandEnvelope(
		redisstream.ActionOrderCancel,
		messageID,
		requestID,
		requestID,
		normalized.IdempotencyKey,
		normalized,
		now,
	)
	published, err := service.publishTradeCommand(ctx, streamKey, envelope, normalized.AccountID, normalized.GatewayOrderID)
	if err != nil {
		return CancelOrderResult{}, err
	}

	return CancelOrderResult{
		AccountID:      normalized.AccountID,
		Action:         redisstream.ActionOrderCancel,
		Order:          order,
		CancelID:       normalized.CancelID,
		MessageID:      messageID,
		StreamKey:      published.StreamKey,
		StreamID:       published.StreamID,
		IdempotencyKey: normalized.IdempotencyKey,
		RequestID:      requestID,
		Published:      published,
		TrafficWarning: warning,
	}, nil
}

func (service *Service) ListOrders(ctx context.Context, query trading.OrderQuery) (ListOrdersResult, error) {
	normalized, err := normalizeOrderQuery(query)
	if err != nil {
		return ListOrdersResult{}, err
	}
	offset, err := cursorOffset(normalized.Cursor)
	if err != nil {
		return ListOrdersResult{}, err
	}
	if normalized.ApplyDayEnd && service.dayOrderReader() != nil {
		switch normalized.Status {
		case trading.OrderStatusCancelled, trading.OrderStatusWorking, trading.OrderStatusAccepted, trading.OrderStatusPartiallyFilled:
			return service.listWithDayStatus(ctx, normalized, offset)
		}
	}
	fetchQuery := normalized
	fetchQuery.ApplyDayEnd = false
	if normalized.Limit < maxOrderQueryLimit {
		fetchQuery.Limit = normalized.Limit + 1
	}
	orders, err := service.ledger.ListOrders(ctx, fetchQuery)
	if err != nil {
		return ListOrdersResult{}, err
	}
	nextCursor := ""
	if len(orders) > normalized.Limit {
		orders = orders[:normalized.Limit]
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	} else if normalized.Limit == maxOrderQueryLimit && len(orders) == normalized.Limit {
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	}
	if normalized.ApplyDayEnd {
		if err := service.applyDayEnd(ctx, orders); err != nil {
			return ListOrdersResult{}, err
		}
	}
	return ListOrdersResult{
		Orders:     orders,
		Query:      normalized,
		Count:      len(orders),
		NextCursor: nextCursor,
	}, nil
}

func (service *Service) ListFills(ctx context.Context, query trading.FillQuery) (ListFillsResult, error) {
	normalized, err := normalizeFillQuery(query)
	if err != nil {
		return ListFillsResult{}, err
	}
	offset, err := cursorOffset(normalized.Cursor)
	if err != nil {
		return ListFillsResult{}, err
	}
	fetchQuery := normalized
	if normalized.Limit < maxFillQueryLimit {
		fetchQuery.Limit = normalized.Limit + 1
	}
	fills, err := service.ledger.ListFills(ctx, fetchQuery)
	if err != nil {
		return ListFillsResult{}, err
	}
	nextCursor := ""
	if len(fills) > normalized.Limit {
		fills = fills[:normalized.Limit]
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	} else if normalized.Limit == maxFillQueryLimit && len(fills) == normalized.Limit {
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	}
	return ListFillsResult{
		Fills:      fills,
		Query:      normalized,
		Count:      len(fills),
		NextCursor: nextCursor,
	}, nil
}

func (service *Service) ListComponentTransfers(ctx context.Context, query trading.ComponentTransferQuery) (ListComponentTransfersResult, error) {
	normalized, err := normalizeComponentTransferQuery(query)
	if err != nil {
		return ListComponentTransfersResult{}, err
	}
	offset, err := cursorOffset(normalized.Cursor)
	if err != nil {
		return ListComponentTransfersResult{}, err
	}
	store, ok := service.ledger.(interface {
		ListComponentTransfers(context.Context, trading.ComponentTransferQuery) ([]trading.ComponentTransfer, error)
	})
	if !ok {
		return ListComponentTransfersResult{}, fmt.Errorf("%w: component transfer ledger is unavailable", ErrMissingLedger)
	}
	fetchQuery := normalized
	if normalized.Limit < maxTransferQueryLimit {
		fetchQuery.Limit = normalized.Limit + 1
	}
	transfers, err := store.ListComponentTransfers(ctx, fetchQuery)
	if err != nil {
		return ListComponentTransfersResult{}, err
	}
	nextCursor := ""
	if len(transfers) > normalized.Limit {
		transfers = transfers[:normalized.Limit]
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	} else if normalized.Limit == maxTransferQueryLimit && len(transfers) == normalized.Limit {
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	}
	return ListComponentTransfersResult{
		Transfers:  transfers,
		Query:      normalized,
		Count:      len(transfers),
		NextCursor: nextCursor,
	}, nil
}

func (service *Service) RefreshAsset(ctx context.Context, accountID string, opts RefreshOptions) (RefreshQueryResult, error) {
	return service.publishAccountQuery(ctx, accountID, "asset", opts)
}

func (service *Service) RefreshPositions(ctx context.Context, accountID string, opts RefreshOptions) (RefreshQueryResult, error) {
	return service.publishAccountQuery(ctx, accountID, "positions", opts)
}

func (service *Service) RefreshOrders(ctx context.Context, accountID string, opts RefreshOptions) (RefreshQueryResult, error) {
	return service.publishAccountQuery(ctx, accountID, "orders", opts)
}

func (service *Service) RefreshFills(ctx context.Context, accountID string, opts RefreshOptions) (RefreshQueryResult, error) {
	return service.publishAccountQuery(ctx, accountID, "fills", opts)
}

func (service *Service) RefreshFees(ctx context.Context, accountID string, opts RefreshOptions) (RefreshQueryResult, error) {
	return service.publishAccountQuery(ctx, accountID, "fees", opts)
}

func (service *Service) ListOrderFees(ctx context.Context, query ledger.OrderFeeRecordQuery) (ListOrderFeesResult, error) {
	normalized := query
	normalized.AccountID = strings.TrimSpace(normalized.AccountID)
	normalized.TradeDate = strings.TrimSpace(normalized.TradeDate)
	normalized.DateFrom = strings.TrimSpace(normalized.DateFrom)
	normalized.DateTo = strings.TrimSpace(normalized.DateTo)
	normalized.GatewayOrderID = strings.TrimSpace(normalized.GatewayOrderID)
	normalized.Cursor = strings.TrimSpace(normalized.Cursor)
	if _, err := service.routeForConfiguredAccount(normalized.AccountID); err != nil {
		return ListOrderFeesResult{}, err
	}
	if normalized.Limit <= 0 {
		normalized.Limit = 100
	}
	if normalized.Limit > maxFeeQueryLimit {
		normalized.Limit = maxFeeQueryLimit
	}
	offset, err := cursorOffset(normalized.Cursor)
	if err != nil {
		return ListOrderFeesResult{}, err
	}
	fetchQuery := normalized
	if normalized.Limit < maxFeeQueryLimit {
		fetchQuery.Limit = normalized.Limit + 1
	}
	fees, err := service.ledger.ListOrderFeeRecords(ctx, fetchQuery)
	if err != nil {
		return ListOrderFeesResult{}, err
	}
	nextCursor := ""
	if len(fees) > normalized.Limit {
		fees = fees[:normalized.Limit]
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	} else if normalized.Limit == maxFeeQueryLimit && len(fees) == normalized.Limit {
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	}
	return ListOrderFeesResult{
		Fees:       fees,
		Query:      normalized,
		Count:      len(fees),
		NextCursor: nextCursor,
	}, nil
}

func (service *Service) preflightSubmitOrder(ctx context.Context, req trading.SubmitOrderRequest) (trading.Order, bool, error) {
	existing, err := service.ledger.GetOrder(ctx, req.AccountID, req.GatewayOrderID)
	if err == nil {
		if existing.IdempotencyKey != req.IdempotencyKey {
			return trading.Order{}, false, fmt.Errorf("%w: %s/%s already uses idempotency_key=%s", ErrDuplicateGatewayOrder, req.AccountID, req.GatewayOrderID, existing.IdempotencyKey)
		}
		same, compareErr := service.sameOriginalSubmitOrder(ctx, existing, req)
		if compareErr != nil {
			return trading.Order{}, false, compareErr
		}
		if !same {
			return trading.Order{}, false, fmt.Errorf("%w: %s/%s payload differs from original request", ErrIdempotencyConflict, req.AccountID, req.GatewayOrderID)
		}
		return existing, true, nil
	}
	if !errors.Is(err, ledger.ErrOrderNotFound) {
		return trading.Order{}, false, err
	}

	existing, err = service.ledger.GetOrderByIdempotencyKey(ctx, req.AccountID, req.IdempotencyKey)
	if err == nil {
		same, compareErr := service.sameOriginalSubmitOrder(ctx, existing, req)
		if compareErr != nil {
			return trading.Order{}, false, compareErr
		}
		if existing.GatewayOrderID != req.GatewayOrderID || !same {
			return trading.Order{}, false, fmt.Errorf("%w: idempotency_key=%s already used by gateway_order_id=%s", ErrIdempotencyConflict, req.IdempotencyKey, existing.GatewayOrderID)
		}
		return existing, true, nil
	}
	if !errors.Is(err, ledger.ErrOrderNotFound) {
		return trading.Order{}, false, err
	}
	return trading.Order{}, false, nil
}

func (service *Service) sameOriginalSubmitOrder(ctx context.Context, order trading.Order, requested trading.SubmitOrderRequest) (bool, error) {
	if service.commandJournal != nil && order.OriginMessageID != "" {
		r, err := service.commandJournal.GetByMessage(ctx, order.AccountID, order.OriginMessageID)
		if err == nil {
			original, e := archivedSubmitOrderRequest(registeredRaw(r), requested.GatewayOrderID)
			if e != nil {
				return false, e
			}
			return sameSubmitOrderRequests(original, requested), nil
		}
		if !errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
			return false, err
		}
	}
	var archived ledger.RawStreamMessage
	var err error
	if strings.TrimSpace(order.OriginMessageID) != "" {
		archived, err = service.ledger.GetArchivedCommandByMessageID(ctx, order.OriginMessageID)
	} else {
		archived, err = service.ledger.GetArchivedCommand(ctx, order.AccountID, redisstream.ActionOrderSubmit, order.IdempotencyKey)
	}
	if errors.Is(err, ledger.ErrArchivedCommandNotFound) {
		return sameSubmitOrder(order, requested), nil
	}
	if err != nil {
		return false, err
	}
	original, err := archivedSubmitOrderRequest(archived, requested.GatewayOrderID)
	if err != nil {
		return false, err
	}
	return sameSubmitOrderRequests(original, requested), nil
}

func (service *Service) GetAsset(ctx context.Context, accountID string) (GetAssetResult, error) {
	accountID = strings.TrimSpace(accountID)
	if _, err := service.routeForConfiguredAccount(accountID); err != nil {
		return GetAssetResult{}, err
	}
	asset, err := service.ledger.GetLatestAsset(ctx, accountID)
	if err != nil {
		return GetAssetResult{}, err
	}
	return GetAssetResult{Asset: asset}, nil
}

func (service *Service) ListPositions(ctx context.Context, query trading.PositionQuery) (ListPositionsResult, error) {
	normalized, err := normalizePositionQuery(query)
	if err != nil {
		return ListPositionsResult{}, err
	}
	if _, err := service.routeForConfiguredAccount(normalized.AccountID); err != nil {
		return ListPositionsResult{}, err
	}
	offset, err := cursorOffset(normalized.Cursor)
	if err != nil {
		return ListPositionsResult{}, err
	}
	var positions []trading.Position
	fetchQuery := normalized
	if normalized.Limit < maxPositionQueryLimit {
		fetchQuery.Limit = normalized.Limit + 1
	}
	if normalized.History || normalized.TradeDate != "" || normalized.DateFrom != "" || normalized.DateTo != "" {
		positions, err = service.ledger.ListPositionSnapshots(ctx, fetchQuery)
	} else {
		positions, err = service.ledger.ListPositions(ctx, fetchQuery)
	}
	if err != nil {
		return ListPositionsResult{}, err
	}
	nextCursor := ""
	if len(positions) > normalized.Limit {
		positions = positions[:normalized.Limit]
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	} else if normalized.Limit == maxPositionQueryLimit && len(positions) == normalized.Limit {
		nextCursor = strconv.Itoa(offset + normalized.Limit)
	}
	return ListPositionsResult{
		Positions:  positions,
		Query:      normalized,
		Count:      len(positions),
		NextCursor: nextCursor,
	}, nil
}

func (service *Service) publishAccountQuery(ctx context.Context, accountID, kind string, opts RefreshOptions) (RefreshQueryResult, error) {
	accountID = strings.TrimSpace(accountID)
	route, err := service.routeForEnabledAccount(accountID)
	if err != nil {
		return RefreshQueryResult{}, err
	}
	if service.publisher == nil {
		return RefreshQueryResult{}, ErrMissingPublisher
	}
	if err := service.checkLegacyGateway(ctx, route.StreamPrefix); err != nil {
		return RefreshQueryResult{}, err
	}

	now := service.clock.Now().UTC()
	messageID := service.ids.NewID("msg-" + kind + "-query")
	requestID := strings.TrimSpace(opts.RequestID)
	if requestID == "" {
		requestID = service.ids.NewID("req-" + kind + "-query")
	}
	envelope := redisstream.NewAccountQuery(kind, accountID, messageID, requestID, strings.TrimSpace(opts.TradeDate), now)

	account := trading.Account{
		AccountID:      route.AccountID,
		BrokerID:       route.BrokerID,
		GatewayID:      route.GatewayID,
		StreamPrefix:   route.StreamPrefix,
		Status:         trading.AccountStatusEnabled,
		Enabled:        route.Enabled,
		TradingEnabled: route.TradingEnabled,
		Simulated:      route.Simulated,
		Tags: map[string]string{
			"source": "config",
		},
		UpdatedAt: now,
	}
	if err := service.ledger.UpsertAccount(ctx, account); err != nil {
		return RefreshQueryResult{}, err
	}

	streamKey, err := redisstream.CommandStreamForAction(redisstream.NewStreams(route.StreamPrefix), envelope.Action)
	if err != nil {
		return RefreshQueryResult{}, err
	}
	published, err := service.publishAndArchive(ctx, streamKey, envelope, redisstream.SuffixCmdQuery, accountID, "")
	if err != nil {
		return RefreshQueryResult{}, err
	}

	return NewRefreshQueryResult(accountID, envelope, published), nil
}

func NewRefreshQueryResult(accountID string, envelope redisstream.CommandEnvelope, published redisstream.CommandPublishResult) RefreshQueryResult {
	return RefreshQueryResult{
		AccountID:      accountID,
		Action:         envelope.Action,
		MessageID:      envelope.MessageID,
		StreamKey:      published.StreamKey,
		StreamID:       published.StreamID,
		IdempotencyKey: envelope.IdempotencyKey,
		RequestID:      envelope.RequestID,
		Published:      published,
	}
}

func (service *Service) routeForConfiguredAccount(accountID string) (config.AccountRouteConfig, error) {
	route, ok := service.cfg.AccountRoute(strings.TrimSpace(accountID))
	if !ok {
		return config.AccountRouteConfig{}, fmt.Errorf("%w: %s", ErrRouteNotFound, accountID)
	}
	return route, nil
}

func (service *Service) routeForEnabledAccount(accountID string) (config.AccountRouteConfig, error) {
	route, err := service.routeForConfiguredAccount(accountID)
	if err != nil {
		return config.AccountRouteConfig{}, err
	}
	if !route.Enabled {
		return config.AccountRouteConfig{}, fmt.Errorf("%w: %s", ErrAccountDisabled, accountID)
	}
	return route, nil
}

func (service *Service) routeForAccount(ctx context.Context, accountID string) (config.AccountRouteConfig, error) {
	route, ok := service.cfg.AccountRoute(accountID)
	if !ok {
		return config.AccountRouteConfig{}, fmt.Errorf("%w: %s", ErrRouteNotFound, accountID)
	}
	if !route.Enabled {
		return config.AccountRouteConfig{}, fmt.Errorf("%w: %s", ErrAccountDisabled, accountID)
	}
	if !route.TradingEnabled {
		return config.AccountRouteConfig{}, fmt.Errorf("%w: %s", ErrTradingDisabled, accountID)
	}
	if err := service.checkLegacyGateway(ctx, route.StreamPrefix); err != nil {
		return config.AccountRouteConfig{}, err
	}
	if service.commandJournal == nil {
		if service.cfg.AccountProfile() != "" {
			return config.AccountRouteConfig{}, ErrTradingDisabled
		}
		if guard, ok := service.ledger.(interface {
			CheckLegacySecuritiesPublication(context.Context, string) error
		}); ok {
			if err := guard.CheckLegacySecuritiesPublication(ctx, accountID); err != nil {
				return config.AccountRouteConfig{}, err
			}
		}
	} else if service.cfg.Service.Environment == config.EnvironmentProduction {
		store, ok := service.commandJournal.(*ledger.SecuritiesCommandStore)
		if !ok {
			return config.AccountRouteConfig{}, ErrTradingDisabled
		}
		if err := store.CheckProductionRoute(ctx, accountID, route.StreamPrefix+":"+redisstream.SuffixCmdTrade); err != nil {
			return config.AccountRouteConfig{}, err
		}
	}
	return route, nil
}

func (service *Service) archiveCommand(ctx context.Context, writer LedgerWriter, published redisstream.CommandPublishResult, envelope redisstream.CommandEnvelope, role string, accountID string, gatewayOrderID string) error {
	body, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	return writer.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{
			Key: published.StreamKey,
			ID:  published.StreamID,
		},
		SourceRef: ledger.SourceRef{
			OriginMessageID: envelope.MessageID,
			RequestID:       envelope.RequestID,
			CorrelationID:   envelope.CorrelationID,
			IdempotencyKey:  envelope.IdempotencyKey,
		},
		Direction:      "in",
		Role:           role,
		MessageType:    envelope.MessageType,
		Action:         envelope.Action,
		AccountID:      accountID,
		GatewayOrderID: gatewayOrderID,
		Body:           json.RawMessage(body),
		BodyText:       string(body),
		ReceivedAt:     service.clock.Now().UTC(),
	})
}

type commandReceiptMetadata struct {
	MessageID      string
	StreamKey      string
	StreamID       string
	IdempotencyKey string
	RequestID      string
	Published      redisstream.CommandPublishResult
}

func (service *Service) replayedSubmitResult(ctx context.Context, order trading.Order, idempotencyKey string, fallbackRequestID string) (SubmitOrderResult, error) {
	originalRequestID := strings.TrimSpace(order.RequestID)
	if originalRequestID == "" {
		originalRequestID = fallbackRequestID
	}
	metadata, err := service.replayedCommandMetadata(ctx, order.AccountID, redisstream.ActionOrderSubmit, idempotencyKey, originalRequestID)
	if err != nil {
		return SubmitOrderResult{}, err
	}
	if metadata.MessageID == "" {
		metadata.MessageID = order.OriginMessageID
	}
	return SubmitOrderResult{
		AccountID:      order.AccountID,
		Action:         redisstream.ActionOrderSubmit,
		Order:          order,
		MessageID:      metadata.MessageID,
		StreamKey:      metadata.StreamKey,
		StreamID:       metadata.StreamID,
		IdempotencyKey: metadata.IdempotencyKey,
		RequestID:      metadata.RequestID,
		Published:      metadata.Published,
		Replayed:       true,
	}, nil
}

func (service *Service) replayedBatchSubmitResult(ctx context.Context, accountID string, orders []trading.Order, idempotencyKey string, fallbackRequestID string) (BatchSubmitOrderResult, error) {
	originalRequestID := fallbackRequestID
	if len(orders) > 0 && strings.TrimSpace(orders[0].RequestID) != "" {
		originalRequestID = orders[0].RequestID
	}
	metadata, err := service.replayedCommandMetadata(ctx, accountID, redisstream.ActionOrderBatchSubmit, idempotencyKey, originalRequestID)
	if err != nil {
		return BatchSubmitOrderResult{}, err
	}
	if len(orders) > 0 {
		if metadata.MessageID == "" {
			metadata.MessageID = orders[0].OriginMessageID
		}
	}
	return BatchSubmitOrderResult{
		AccountID:      accountID,
		Action:         redisstream.ActionOrderBatchSubmit,
		Orders:         orders,
		MessageID:      metadata.MessageID,
		StreamKey:      metadata.StreamKey,
		StreamID:       metadata.StreamID,
		IdempotencyKey: metadata.IdempotencyKey,
		RequestID:      metadata.RequestID,
		Published:      metadata.Published,
		Replayed:       true,
	}, nil
}

func (service *Service) replayedCommandMetadata(ctx context.Context, accountID string, action string, idempotencyKey string, fallbackRequestID string) (commandReceiptMetadata, error) {
	if service.commandJournal != nil {
		r, err := service.commandJournal.Get(ctx, accountID, action, idempotencyKey)
		if err == nil {
			return registeredCommandMetadata(r)
		}
		if !errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
			return commandReceiptMetadata{}, err
		}
	}
	archived, err := service.ledger.GetArchivedCommand(ctx, accountID, action, idempotencyKey)
	if errors.Is(err, ledger.ErrArchivedCommandNotFound) {
		if service.commandJournal != nil {
			return commandReceiptMetadata{}, ledger.ErrSecuritiesCommandUncertain
		}
		return commandReceiptMetadata{IdempotencyKey: idempotencyKey, RequestID: fallbackRequestID}, nil
	}
	if err != nil {
		return commandReceiptMetadata{}, err
	}
	return metadataFromArchivedCommand(archived, idempotencyKey, fallbackRequestID), nil
}

func metadataFromArchivedCommand(raw ledger.RawStreamMessage, idempotencyKey string, fallbackRequestID string) commandReceiptMetadata {
	requestID := strings.TrimSpace(raw.RequestID)
	if requestID == "" {
		requestID = strings.TrimSpace(fallbackRequestID)
	}
	archivedKey := strings.TrimSpace(raw.IdempotencyKey)
	if archivedKey == "" {
		archivedKey = strings.TrimSpace(idempotencyKey)
	}
	bodyBytes := len([]byte(raw.BodyText))
	if bodyBytes == 0 {
		if body, err := json.Marshal(raw.Body); err == nil && string(body) != "null" {
			bodyBytes = len(body)
		}
	}
	return commandReceiptMetadata{
		MessageID:      strings.TrimSpace(raw.OriginMessageID),
		StreamKey:      strings.TrimSpace(raw.StreamRef.Key),
		StreamID:       strings.TrimSpace(raw.StreamRef.ID),
		IdempotencyKey: archivedKey,
		RequestID:      requestID,
		Published: redisstream.CommandPublishResult{
			StreamKey: strings.TrimSpace(raw.StreamRef.Key),
			StreamID:  strings.TrimSpace(raw.StreamRef.ID),
			BodyBytes: bodyBytes,
		},
	}
}

func archivedSubmitOrderRequest(raw ledger.RawStreamMessage, gatewayOrderID string) (trading.SubmitOrderRequest, error) {
	payload, err := archivedCommandPayload(raw)
	if err != nil {
		return trading.SubmitOrderRequest{}, err
	}
	switch strings.TrimSpace(raw.Action) {
	case redisstream.ActionOrderSubmit:
		var request trading.SubmitOrderRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			return trading.SubmitOrderRequest{}, fmt.Errorf("decode archived submit command %s/%s: %w", raw.StreamRef.Key, raw.StreamRef.ID, err)
		}
		return request, nil
	case redisstream.ActionOrderBatchSubmit:
		var request trading.BatchSubmitOrderRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			return trading.SubmitOrderRequest{}, fmt.Errorf("decode archived batch command %s/%s: %w", raw.StreamRef.Key, raw.StreamRef.ID, err)
		}
		for _, order := range request.Orders {
			if strings.TrimSpace(order.GatewayOrderID) != strings.TrimSpace(gatewayOrderID) {
				continue
			}
			if strings.TrimSpace(order.AccountID) == "" {
				order.AccountID = request.AccountID
			}
			return order, nil
		}
		return trading.SubmitOrderRequest{}, fmt.Errorf("archived batch command %s/%s has no child gateway_order_id=%s", raw.StreamRef.Key, raw.StreamRef.ID, gatewayOrderID)
	default:
		return trading.SubmitOrderRequest{}, fmt.Errorf("archived command %s/%s has unexpected action=%s", raw.StreamRef.Key, raw.StreamRef.ID, raw.Action)
	}
}

func archivedCommandPayload(raw ledger.RawStreamMessage) (json.RawMessage, error) {
	body := []byte(strings.TrimSpace(raw.BodyText))
	if len(body) == 0 && raw.Body != nil {
		var err error
		body, err = json.Marshal(raw.Body)
		if err != nil {
			return nil, fmt.Errorf("marshal archived command: %w", err)
		}
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("archived command %s/%s has an invalid envelope", raw.StreamRef.Key, raw.StreamRef.ID)
	}
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode archived command envelope %s/%s: %w", raw.StreamRef.Key, raw.StreamRef.ID, err)
	}
	if len(envelope.Payload) == 0 {
		return nil, fmt.Errorf("archived command %s/%s has no payload", raw.StreamRef.Key, raw.StreamRef.ID)
	}
	return envelope.Payload, nil
}

func archivedCancelRequest(raw ledger.RawStreamMessage) (trading.CancelOrderRequest, error) {
	payload, err := archivedCommandPayload(raw)
	if err != nil {
		return trading.CancelOrderRequest{}, err
	}
	var request trading.CancelOrderRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		return trading.CancelOrderRequest{}, fmt.Errorf("decode archived cancel command %s/%s: %w", raw.StreamRef.Key, raw.StreamRef.ID, err)
	}
	return request, nil
}

func sameCancelOrder(left trading.CancelOrderRequest, right trading.CancelOrderRequest) bool {
	return strings.TrimSpace(left.AccountID) == strings.TrimSpace(right.AccountID) &&
		strings.TrimSpace(left.GatewayOrderID) == strings.TrimSpace(right.GatewayOrderID) &&
		strings.TrimSpace(left.CancelID) == strings.TrimSpace(right.CancelID) &&
		strings.TrimSpace(left.IdempotencyKey) == strings.TrimSpace(right.IdempotencyKey)
}

func sameSubmitOrderRequests(left trading.SubmitOrderRequest, right trading.SubmitOrderRequest) bool {
	return strings.TrimSpace(left.AccountID) == strings.TrimSpace(right.AccountID) &&
		strings.TrimSpace(left.ClientOrderID) == strings.TrimSpace(right.ClientOrderID) &&
		strings.TrimSpace(left.GatewayOrderID) == strings.TrimSpace(right.GatewayOrderID) &&
		strings.TrimSpace(left.Symbol) == strings.TrimSpace(right.Symbol) &&
		left.Exchange == right.Exchange &&
		left.TradeSide == right.TradeSide &&
		left.BusinessType == right.BusinessType &&
		left.OffsetType == right.OffsetType &&
		left.Price == right.Price &&
		left.Qty == right.Qty &&
		sameOptionalTradeDate(left.TradeDate, right.TradeDate) &&
		strings.TrimSpace(left.IdempotencyKey) == strings.TrimSpace(right.IdempotencyKey) &&
		strings.TrimSpace(left.StrategyType) == strings.TrimSpace(right.StrategyType) &&
		strings.TrimSpace(left.StrategyID) == strings.TrimSpace(right.StrategyID) &&
		strings.TrimSpace(left.BasketID) == strings.TrimSpace(right.BasketID) &&
		strings.TrimSpace(left.ParentOrderID) == strings.TrimSpace(right.ParentOrderID) &&
		strings.TrimSpace(left.T0OrderGroupID) == strings.TrimSpace(right.T0OrderGroupID)
}

func normalizeOrderQuery(query trading.OrderQuery) (trading.OrderQuery, error) {
	normalized := query
	normalized.AccountID = strings.TrimSpace(normalized.AccountID)
	normalized.GatewayOrderID = strings.TrimSpace(normalized.GatewayOrderID)
	normalized.ClientOrderID = strings.TrimSpace(normalized.ClientOrderID)
	normalized.OriginMessageID = strings.TrimSpace(normalized.OriginMessageID)
	normalized.Symbol = strings.TrimSpace(normalized.Symbol)
	normalized.Cursor = strings.TrimSpace(normalized.Cursor)
	normalized.TradeDate = strings.TrimSpace(normalized.TradeDate)
	normalized.DateFrom = strings.TrimSpace(normalized.DateFrom)
	normalized.DateTo = strings.TrimSpace(normalized.DateTo)
	normalized.StrategyType = strings.TrimSpace(normalized.StrategyType)
	normalized.StrategyID = strings.TrimSpace(normalized.StrategyID)
	normalized.BasketID = strings.TrimSpace(normalized.BasketID)
	normalized.ParentOrderID = strings.TrimSpace(normalized.ParentOrderID)
	normalized.T0OrderGroupID = strings.TrimSpace(normalized.T0OrderGroupID)
	if normalized.Exchange != "" && !normalized.Exchange.Valid() {
		return normalized, fmt.Errorf("%w: exchange must be SH, SZ, or BJ", trading.ErrInvalidSchema)
	}
	if normalized.Status != "" && !normalized.Status.Valid() {
		return normalized, fmt.Errorf("%w: status is invalid", trading.ErrInvalidSchema)
	}
	if normalized.Limit <= 0 {
		normalized.Limit = 100
	}
	if normalized.Limit > maxOrderQueryLimit {
		normalized.Limit = maxOrderQueryLimit
	}
	return normalized, nil
}

func normalizeFillQuery(query trading.FillQuery) (trading.FillQuery, error) {
	normalized := query
	normalized.AccountID = strings.TrimSpace(normalized.AccountID)
	normalized.GatewayOrderID = strings.TrimSpace(normalized.GatewayOrderID)
	normalized.Symbol = strings.TrimSpace(normalized.Symbol)
	normalized.Cursor = strings.TrimSpace(normalized.Cursor)
	normalized.TradeDate = strings.TrimSpace(normalized.TradeDate)
	normalized.DateFrom = strings.TrimSpace(normalized.DateFrom)
	normalized.DateTo = strings.TrimSpace(normalized.DateTo)
	normalized.StrategyType = strings.TrimSpace(normalized.StrategyType)
	normalized.StrategyID = strings.TrimSpace(normalized.StrategyID)
	normalized.BasketID = strings.TrimSpace(normalized.BasketID)
	normalized.ParentOrderID = strings.TrimSpace(normalized.ParentOrderID)
	normalized.T0OrderGroupID = strings.TrimSpace(normalized.T0OrderGroupID)
	if normalized.Exchange != "" && !normalized.Exchange.Valid() {
		return normalized, fmt.Errorf("%w: exchange must be SH, SZ, or BJ", trading.ErrInvalidSchema)
	}
	if normalized.Limit <= 0 {
		normalized.Limit = 100
	}
	if normalized.Limit > maxFillQueryLimit {
		normalized.Limit = maxFillQueryLimit
	}
	return normalized, nil
}

func normalizeComponentTransferQuery(query trading.ComponentTransferQuery) (trading.ComponentTransferQuery, error) {
	normalized := query
	normalized.AccountID = strings.TrimSpace(normalized.AccountID)
	normalized.GatewayOrderID = strings.TrimSpace(normalized.GatewayOrderID)
	normalized.Symbol = strings.TrimSpace(normalized.Symbol)
	normalized.Cursor = strings.TrimSpace(normalized.Cursor)
	normalized.TradeDate = strings.TrimSpace(normalized.TradeDate)
	normalized.DateFrom = strings.TrimSpace(normalized.DateFrom)
	normalized.DateTo = strings.TrimSpace(normalized.DateTo)
	normalized.BasketID = strings.TrimSpace(normalized.BasketID)
	if normalized.Exchange != "" && !normalized.Exchange.Valid() {
		return normalized, fmt.Errorf("%w: exchange must be SH, SZ, or BJ", trading.ErrInvalidSchema)
	}
	if normalized.Limit <= 0 {
		normalized.Limit = 100
	}
	if normalized.Limit > maxTransferQueryLimit {
		normalized.Limit = maxTransferQueryLimit
	}
	return normalized, nil
}

func normalizePositionQuery(query trading.PositionQuery) (trading.PositionQuery, error) {
	normalized := query
	normalized.AccountID = strings.TrimSpace(normalized.AccountID)
	normalized.Symbol = strings.TrimSpace(normalized.Symbol)
	normalized.Cursor = strings.TrimSpace(normalized.Cursor)
	normalized.TradeDate = strings.TrimSpace(normalized.TradeDate)
	normalized.DateFrom = strings.TrimSpace(normalized.DateFrom)
	normalized.DateTo = strings.TrimSpace(normalized.DateTo)
	normalized.SnapshotType = strings.TrimSpace(normalized.SnapshotType)
	if normalized.AccountID == "" {
		return normalized, fmt.Errorf("%w: account_id is required", trading.ErrInvalidSchema)
	}
	if normalized.Exchange != "" && !normalized.Exchange.Valid() {
		return normalized, fmt.Errorf("%w: exchange must be SH, SZ, or BJ", trading.ErrInvalidSchema)
	}
	if normalized.History || normalized.TradeDate != "" || normalized.DateFrom != "" || normalized.DateTo != "" {
		if normalized.SnapshotType == "" {
			normalized.SnapshotType = "close"
		}
	}
	if normalized.SnapshotType != "" {
		switch normalized.SnapshotType {
		case "intraday", "open", "broker_close", "close", "reconcile":
		default:
			return normalized, fmt.Errorf("%w: snapshot_type must be intraday, open, broker_close, close, or reconcile", trading.ErrInvalidSchema)
		}
	}
	if normalized.Limit <= 0 {
		normalized.Limit = 500
	}
	if normalized.Limit > maxPositionQueryLimit {
		normalized.Limit = maxPositionQueryLimit
	}
	return normalized, nil
}

func cursorOffset(cursor string) (int, error) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return 0, nil
	}
	offset, err := strconv.Atoi(cursor)
	if err != nil || offset < 0 {
		return 0, fmt.Errorf("%w: cursor must be a non-negative offset", trading.ErrInvalidSchema)
	}
	return offset, nil
}

func draftOrderFromRequest(req trading.SubmitOrderRequest, now time.Time) trading.Order {
	return trading.Order{
		AccountID:       req.AccountID,
		ClientOrderID:   req.ClientOrderID,
		GatewayOrderID:  req.GatewayOrderID,
		TradeDate:       submitTradeDate(req.TradeDate, now),
		Symbol:          req.Symbol,
		Exchange:        req.Exchange,
		TradeSide:       req.TradeSide,
		BusinessType:    req.BusinessType,
		OffsetType:      req.OffsetType,
		LimitPrice:      req.Price,
		OrderQty:        req.Qty,
		LeavesQty:       req.Qty,
		Status:          trading.OrderStatusCreated,
		GatewayStatus:   trading.GatewayStatusAccepted,
		IsTerminal:      false,
		OriginMessageID: "",
		RequestID:       "",
		IdempotencyKey:  req.IdempotencyKey,
		StrategyType:    strings.TrimSpace(req.StrategyType),
		StrategyID:      strings.TrimSpace(req.StrategyID),
		BasketID:        strings.TrimSpace(req.BasketID),
		ParentOrderID:   strings.TrimSpace(req.ParentOrderID),
		T0OrderGroupID:  strings.TrimSpace(req.T0OrderGroupID),
		CreatedAt:       now,
		LastUpdatedAt:   now,
		AdapterContext: map[string]any{
			"draft_source": "relay-api",
		},
	}
}

func sameSubmitOrder(order trading.Order, req trading.SubmitOrderRequest) bool {
	return order.AccountID == req.AccountID &&
		order.ClientOrderID == req.ClientOrderID &&
		order.GatewayOrderID == req.GatewayOrderID &&
		order.Symbol == req.Symbol &&
		order.Exchange == req.Exchange &&
		order.TradeSide == req.TradeSide &&
		order.BusinessType == req.BusinessType &&
		order.OffsetType == req.OffsetType &&
		order.LimitPrice == req.Price &&
		order.OrderQty == req.Qty &&
		sameOptionalTradeDate(order.TradeDate, req.TradeDate) &&
		order.StrategyType == strings.TrimSpace(req.StrategyType) &&
		order.StrategyID == strings.TrimSpace(req.StrategyID) &&
		order.BasketID == strings.TrimSpace(req.BasketID) &&
		order.ParentOrderID == strings.TrimSpace(req.ParentOrderID) &&
		order.T0OrderGroupID == strings.TrimSpace(req.T0OrderGroupID)
}

func sameOptionalTradeDate(existing string, requested string) bool {
	existing = submitTradeDate(existing, time.Time{})
	requested = submitTradeDate(requested, time.Time{})
	return existing == "" || requested == "" || existing == requested
}

func submitTradeDate(value string, now time.Time) string {
	value = strings.TrimSpace(value)
	if value != "" {
		if len(value) == 8 {
			return value[:4] + "-" + value[4:6] + "-" + value[6:8]
		}
		return value
	}
	if now.IsZero() {
		return ""
	}
	return now.In(timeutil.Location()).Format("2006-01-02")
}

func validateSupportedSubmitOrder(req trading.SubmitOrderRequest) error {
	if req.BusinessType == trading.BusinessTypeETF {
		return fmt.Errorf("%w: business_type=E ETF creation/redemption is planned; use business_type=S for secondary-market stock and ETF orders", ErrUnsupportedBusinessType)
	}
	return nil
}

type defaultIDGenerator struct{}

var defaultCounter atomic.Uint64

func (defaultIDGenerator) NewID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UTC().UnixNano(), defaultCounter.Add(1))
}

type systemClock struct{}

func (systemClock) Now() time.Time {
	return time.Now()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
