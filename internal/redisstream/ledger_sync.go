package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

type LedgerWriter interface {
	TestFillOrderDays(context.Context, string, []string) (map[ledger.HuaxinFillOrderKey]string, error)
	TestSubmissionDays(ctx context.Context, account, stream, origin string) (map[string]string, error)
	UpsertAccount(ctx context.Context, account trading.Account) error
	UpsertOrder(ctx context.Context, order trading.Order) error
	ListOrders(ctx context.Context, query trading.OrderQuery) ([]trading.Order, error)
	UpsertOrderCancelAttempt(ctx context.Context, attempt ledger.OrderCancelAttempt) error
	UpdateOrderStatus(ctx context.Context, event trading.OrderEvent) error
	AppendOrderEvent(ctx context.Context, event trading.OrderEvent, stream ledger.StreamRef, source ledger.SourceRef) error
	InsertFill(ctx context.Context, fill trading.Fill, stream ledger.StreamRef, source ledger.SourceRef) error
	InsertComponentTransfer(ctx context.Context, transfer trading.ComponentTransfer, stream ledger.StreamRef, source ledger.SourceRef) error
	UpsertOrderFeeRecord(ctx context.Context, record ledger.OrderFeeRecord) error
	ListFills(ctx context.Context, query trading.FillQuery) ([]trading.Fill, error)
	UpsertAssetSnapshot(ctx context.Context, asset trading.Asset, snapshotType string, source string, rawPayload any, capturedAt time.Time) error
	UpsertPosition(ctx context.Context, position trading.Position, source string, rawPayload any, updatedAt time.Time) error
	DeleteStalePositions(ctx context.Context, accountID string, cutoff time.Time) (int64, error)
	ArchiveRawStreamMessage(ctx context.Context, message ledger.RawStreamMessage) error
}

type LedgerSyncOptions struct {
	Prefixes []string
	StartID  string
	Count    int64
	Block    time.Duration
	Roles    []string
}

type LedgerSyncReport struct {
	GeneratedAt time.Time            `json:"generated_at"`
	Protocol    string               `json:"protocol"`
	RedisAddr   string               `json:"redis_addr"`
	Prefixes    []string             `json:"prefixes"`
	StartID     string               `json:"start_id"`
	Count       int64                `json:"count"`
	Block       string               `json:"block,omitempty"`
	Totals      LedgerProcessResult  `json:"totals"`
	Streams     []LedgerStreamReport `json:"streams"`
}

type LedgerStreamReport struct {
	Name               string              `json:"name"`
	Role               string              `json:"role"`
	StartID            string              `json:"start_id"`
	Count              int                 `json:"count"`
	ProcessingDuration time.Duration       `json:"-"`
	Totals             LedgerProcessResult `json:"totals"`
	Errors             []LedgerEntryError  `json:"errors,omitempty"`
}

type LedgerEntryError struct {
	StreamID string `json:"stream_id"`
	Error    string `json:"error"`
	Code     string `json:"code,omitempty"`
	Action   string `json:"action,omitempty"`
}

type LedgerProcessResult struct {
	positionRefresh         bool
	Seen                    int                         `json:"seen"`
	Archived                int                         `json:"archived"`
	Accounts                int                         `json:"accounts"`
	Orders                  int                         `json:"orders"`
	OrderEvents             int                         `json:"order_events"`
	CancelAttempts          int                         `json:"cancel_attempts"`
	CancelFailures          int                         `json:"cancel_failures"`
	Fills                   int                         `json:"fills"`
	Transfers               int                         `json:"transfers"`
	Fees                    int                         `json:"fees"`
	Assets                  int                         `json:"assets"`
	Positions               int                         `json:"positions"`
	StalePositions          int64                       `json:"stale_positions,omitempty"`
	Replies                 int                         `json:"replies"`
	Skipped                 int                         `json:"skipped"`
	SkipReasons             []string                    `json:"skip_reasons,omitempty"`
	ParseErrors             int                         `json:"parse_errors"`
	LedgerErrors            int                         `json:"ledger_errors"`
	Unsupported             int                         `json:"unsupported"`
	DeadLetters             int                         `json:"dead_letters"`
	DataQualityDLQ          int                         `json:"data_quality_dead_letters"`
	GatewayStatusNormalized int                         `json:"gateway_status_normalized"`
	LastStreamID            string                      `json:"last_stream_id,omitempty"`
	LastMessageID           string                      `json:"last_message_id,omitempty"`
	LastEventType           string                      `json:"last_event_type,omitempty"`
	LastAction              string                      `json:"last_action,omitempty"`
	LastAccountID           string                      `json:"last_account_id,omitempty"`
	AccountIDs              []string                    `json:"account_ids,omitempty"`
	LastGatewayOID          string                      `json:"last_gateway_order_id,omitempty"`
	LastCancelAttempt       *ledger.OrderCancelAttempt  `json:"last_cancel_attempt,omitempty"`
	CancelFailureItems      []ledger.OrderCancelAttempt `json:"cancel_failure_items,omitempty"`
}

const maxLedgerSkipReasons = 200

func SyncLedger(ctx context.Context, cfg config.Config, writer LedgerWriter, opts LedgerSyncOptions) (LedgerSyncReport, error) {
	if cfg.Worker.LedgerReceiptManifest != "" {
		return LedgerSyncReport{}, errors.New("manual legacy sync refused while durable ledger receipts are configured")
	}
	if strings.TrimSpace(cfg.Redis.URL) == "" {
		return LedgerSyncReport{}, errors.New("redis.url is required for ledger sync")
	}
	if writer == nil {
		return LedgerSyncReport{}, errors.New("ledger writer is required")
	}

	redisOptions, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return LedgerSyncReport{}, err
	}
	client := redis.NewClient(redisOptions)
	defer client.Close()

	prefixes := opts.Prefixes
	if len(prefixes) == 0 {
		prefixes = PrefixesFromConfig(cfg)
	}
	if len(prefixes) == 0 {
		return LedgerSyncReport{}, errors.New("no stream prefixes configured")
	}
	lease, err := acquireLegacyLedgerWriter(ctx, writer, prefixes, opts.Roles, false)
	if err != nil {
		return LedgerSyncReport{}, err
	}
	defer lease.Close()
	writer = lease.Repository()
	if err := client.Ping(ctx).Err(); err != nil {
		return LedgerSyncReport{}, err
	}

	startID := strings.TrimSpace(opts.StartID)
	if startID == "" {
		startID = "0"
	}
	count := opts.Count
	if count <= 0 {
		count = 100
	}
	roles := outputRoles(opts.Roles)

	report := LedgerSyncReport{
		GeneratedAt: timeutil.Now(),
		Protocol:    Protocol,
		RedisAddr:   maskRedisAddr(cfg.Redis.URL),
		Prefixes:    prefixes,
		StartID:     startID,
		Count:       count,
	}
	if opts.Block > 0 {
		report.Block = opts.Block.String()
	}

	for _, prefix := range prefixes {
		streams := NewStreams(prefix)
		for _, role := range roles {
			streamName := streamNameForRole(streams, role)
			if streamName == "" {
				continue
			}
			streamReport := readAndProcessStream(ctx, client, writer, streamName, role, startID, count, opts.Block)
			report.Streams = append(report.Streams, streamReport)
			report.Totals.add(streamReport.Totals)
		}
	}

	return report, nil
}

func ProcessLedgerEntry(ctx context.Context, writer LedgerWriter, stream, streamID string, values map[string]any) LedgerProcessResult {
	return processLedgerEntry(ctx, writer, stream, streamID, values, "")
}

func processLedgerEntry(ctx context.Context, writer LedgerWriter, stream, streamID string, values map[string]any, nativeAccountID string) LedgerProcessResult {
	result := LedgerProcessResult{
		Seen:         1,
		LastStreamID: streamID,
	}

	envelope, err := DecodeEntry(stream, streamID, values)
	if err != nil {
		result.ParseErrors++
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		if archiveErr := archiveParseError(ctx, writer, stream, streamID, values, err); archiveErr != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, archiveErr.Error())
		} else {
			result.Archived++
		}
		return result
	}

	envelope.nativeAccountID = nativeAccountID
	result.LastMessageID = envelope.MessageID
	result.LastEventType = envelope.EventType
	result.LastAction = envelope.Action
	result.LastAccountID = envelope.Routing.AccountID
	result.noteAccount(envelope.Routing.AccountID)
	result.LastGatewayOID = firstNonEmpty(envelope.GatewayOrderID, gatewayOrderIDFromPayload(envelope.Payload))

	if err := writer.ArchiveRawStreamMessage(ctx, rawMessageFromEnvelope(envelope)); err != nil {
		result.LedgerErrors++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		return result
	}
	result.Archived++

	if roleFromStream(envelope.Stream) == SuffixDLQ || envelope.MessageType == "deadletter" {
		result.DeadLetters++
		if envelope.Action == "adapter.data_quality" {
			result.DataQualityDLQ++
		}
		code, _ := orderErrorInfo(envelope)
		if envelope.Action == ActionOrderCancel {
			switch trading.ErrorCode(strings.TrimSpace(code)) {
			case trading.ErrorCancelResponseTimeout:
				return processCancelAttemptEnvelope(ctx, writer, envelope, "timeout", result)
			case trading.ErrorCommandOutcomeUnknown:
				return processCancelAttemptEnvelope(ctx, writer, envelope, "outcome_unknown", result)
			}
		}
		return result
	}

	if err := envelope.loadSubmissionDays(ctx, writer); err != nil {
		result.LedgerErrors++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		return result
	}
	switch envelope.MessageType {
	case "reply":
		result.Replies++
		// Only the transactional readers can apply a full numbered query once.
		if w, ok := writer.(queryReceiptWriter); ok && envelope.Routing.BrokerID == "huaxin" &&
			(envelope.Status == "partial" || envelope.Status == "completed") {
			switch envelope.Action {
			case ActionAccountAsset, ActionAccountPositions, ActionOrderList, ActionFillList:
				return w.queryReply(ctx, envelope, result)
			}
		}
		return processReplyEnvelope(ctx, writer, envelope, result)
	case "event":
		return processEventEnvelope(ctx, writer, envelope, result)
	case "heartbeat":
		// Heartbeats are archived and checkpointed for observability, but do not
		// produce ledger records.
		return result
	default:
		if envelope.EventType == "order.event" ||
			envelope.EventType == "fill.event" ||
			envelope.EventType == "transfer.event" ||
			envelope.EventType == "etf_component_transfer.event" {
			return processEventEnvelope(ctx, writer, envelope, result)
		}
		result.Unsupported++
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, "unsupported message_type "+envelope.MessageType)
		return result
	}
}

func processReplyEnvelope(ctx context.Context, writer LedgerWriter, envelope EntryEnvelope, result LedgerProcessResult) LedgerProcessResult {
	if envelope.Action == ActionOrderCancel {
		status := strings.ToLower(strings.TrimSpace(envelope.Status))
		switch trading.ErrorCode(strings.TrimSpace(envelope.Code)) {
		case trading.ErrorBrokerNotReady:
			status = "not_ready"
		case trading.ErrorCancelResponseTimeout:
			status = "timeout"
		case trading.ErrorCommandOutcomeUnknown:
			status = "outcome_unknown"
		}
		if status == string(trading.ReplyStatusCompleted) || status == string(trading.ReplyStatusPartial) {
			status = string(trading.ReplyStatusAccepted)
		}
		return processCancelAttemptEnvelope(ctx, writer, envelope, status, result)
	}
	// OC local validation/admission failures are command outcomes, not broker
	// order events. Preserve their raw reply without inventing a terminal order.
	if envelope.Routing.Env == "test" && (envelope.Routing.BrokerID == "ctp" || strings.HasPrefix(envelope.Routing.BrokerID, "ctp_")) &&
		(envelope.Status == string(trading.ReplyStatusFailed) || envelope.Status == string(trading.ReplyStatusRejected)) {
		var payload struct {
			ProductType       string `json:"product_type"`
			SchemaVersion     string `json:"schema_version"`
			OrderStateChanged *bool  `json:"order_state_changed"`
		}
		if json.Unmarshal(envelope.Payload, &payload) == nil && payload.ProductType == "futures" && payload.SchemaVersion == "ctp.f0.draft.2" && payload.OrderStateChanged != nil && !*payload.OrderStateChanged {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, "CTP command failure does not establish an order terminal state")
			return result
		}
	}

	if envelope.Action == ActionOrderBatchSubmit {
		var processed int
		result, processed = processBatchFailedOrders(ctx, writer, envelope, result)
		if result.LedgerErrors > 0 {
			return result
		}
		if processed > 0 && (envelope.Status == string(trading.ReplyStatusRejected) || envelope.Status == string(trading.ReplyStatusFailed)) {
			return result
		}
	}

	if envelope.Status == string(trading.ReplyStatusRejected) || envelope.Status == string(trading.ReplyStatusFailed) {
		if isIndeterminateCommandError(envelope) {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, indeterminateCommandSkipReason(envelope))
			return result
		}
		return processRejectedOrderReply(ctx, writer, envelope, result)
	}

	switch {
	case envelope.Action == ActionAccountAsset || envelope.ResultType == "asset_page":
		asset, raw, err := assetFromReplyEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.noteAccount(asset.AccountID)
		if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, asset.AccountID)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.Accounts++
		capturedAt := envelope.ProducedAt
		if err := writer.UpsertAssetSnapshot(ctx, asset, "intraday", "query", raw, capturedAt); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.Assets++
		return result
	case envelope.Action == ActionAccountPositions || envelope.ResultType == "position_page":
		positions, raws, err := positionsFromReplyEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		accountID := envelope.Routing.AccountID
		if len(positions) > 0 {
			accountID = positions[0].AccountID
		}
		if accountID != "" {
			if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, accountID)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Accounts++
		}
		updatedAt := positionQueryUpdatedAt(envelope)
		for i, position := range positions {
			result.noteAccount(position.AccountID)
			if err := writer.UpsertPosition(ctx, position, "query", raws[i], updatedAt); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Positions++
		}
		if isCompletedPositionPage(envelope) && accountID != "" {
			cutoff := positionQueryStaleCutoff(envelope)
			if !cutoff.IsZero() {
				deleted, err := writer.DeleteStalePositions(ctx, accountID, cutoff)
				if err != nil {
					result.LedgerErrors++
					result.SkipReasons = append(result.SkipReasons, err.Error())
					return result
				}
				result.StalePositions += deleted
			}
		}
		return result
	case envelope.Action == ActionOrderList || envelope.ResultType == "order_page":
		orders, err := ordersFromReplyEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		accountID := envelope.Routing.AccountID
		if len(orders) > 0 {
			accountID = orders[0].AccountID
		}
		if accountID != "" {
			if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, accountID)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Accounts++
		}
		for _, order := range orders {
			if hasGatewayStatusNormalization(order.AdapterContext) {
				result.GatewayStatusNormalized++
			}
			result.noteAccount(order.AccountID)
			if err := writer.UpsertOrder(ctx, order); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Orders++
			if err := synthesizeOrderSummaryFill(ctx, writer, envelope, order, "order_page", &result); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
		}
		return result
	case envelope.Action == ActionFillList || envelope.ResultType == "fill_page":
		fills, transfers, items, err := decodeFillPage(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		if err := envelope.bindTestFillDays(ctx, writer, fills, items); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		accountID := envelope.Routing.AccountID
		if len(fills) > 0 {
			accountID = fills[0].AccountID
		} else if len(transfers) > 0 {
			accountID = transfers[0].AccountID
		}
		if accountID != "" {
			if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, accountID)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Accounts++
		}
		for _, fill := range fills {
			result.noteAccount(fill.AccountID)
			if err := writer.InsertFill(ctx, fill, fillPageStreamRef(envelope, fill), sourceRef(envelope)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Fills++
		}
		for _, transfer := range transfers {
			result.noteAccount(transfer.AccountID)
			if err := writer.InsertComponentTransfer(ctx, transfer, componentTransferPageStreamRef(envelope, transfer), sourceRef(envelope)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Transfers++
		}
		return result
	case envelope.Action == ActionFeeList || envelope.ResultType == "fee_page":
		fees, accountID, err := feeRecordsFromReplyEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		if accountID != "" {
			if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, accountID)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Accounts++
		}
		for _, fee := range fees {
			result.noteAccount(fee.AccountID)
			if err := writer.UpsertOrderFeeRecord(ctx, fee); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Fees++
		}
		return result
	default:
		return result
	}
}

func isIndeterminateCommandError(envelope EntryEnvelope) bool {
	code, _ := orderErrorInfo(envelope)
	switch trading.ErrorCode(strings.TrimSpace(code)) {
	case trading.ErrorBrokerNotReady, trading.ErrorCommandOutcomeUnknown:
		return true
	default:
		return false
	}
}

func indeterminateCommandSkipReason(envelope EntryEnvelope) string {
	code, message := orderErrorInfo(envelope)
	if strings.TrimSpace(message) == "" {
		message = "command outcome is not safe to infer"
	}
	return fmt.Sprintf("indeterminate command failure %s: %s", strings.TrimSpace(code), strings.TrimSpace(message))
}

func processBatchFailedOrders(ctx context.Context, writer LedgerWriter, envelope EntryEnvelope, result LedgerProcessResult) (LedgerProcessResult, int) {
	var payload struct {
		Orders       []orderPayload `json:"orders"`
		FailedOrders []struct {
			Index          int    `json:"index"`
			GatewayOrderID string `json:"gateway_order_id"`
			Code           string `json:"code"`
			Message        string `json:"message"`
		} `json:"failed_orders"`
	}
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil || len(payload.FailedOrders) == 0 {
		return result, 0
	}
	for _, failed := range payload.FailedOrders {
		gatewayOrderID := strings.TrimSpace(failed.GatewayOrderID)
		if gatewayOrderID == "" && failed.Index >= 0 && failed.Index < len(payload.Orders) {
			gatewayOrderID = strings.TrimSpace(payload.Orders[failed.Index].GatewayOrderID)
		}
		if gatewayOrderID == "" || strings.TrimSpace(envelope.Routing.AccountID) == "" {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, fmt.Sprintf("batch failed order index %d missing account_id or gateway_order_id", failed.Index))
			continue
		}
		event, err := rejectedOrderEvent(
			envelope,
			gatewayOrderID,
			firstNonEmpty(failed.Code, envelope.Code),
			firstNonEmpty(failed.Message, envelope.Message),
			fmt.Sprintf("%s:batch:%d", envelope.MessageID, failed.Index),
		)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			continue
		}
		if err := writer.UpdateOrderStatus(ctx, event); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result, len(payload.FailedOrders)
		}
		result.Orders++
		batchStream := streamRef(envelope)
		batchStream.ID = fmt.Sprintf("%s#failed-%d", batchStream.ID, failed.Index)
		if err := writer.AppendOrderEvent(ctx, event, batchStream, sourceRef(envelope)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result, len(payload.FailedOrders)
		}
		result.OrderEvents++
	}
	return result, len(payload.FailedOrders)
}

func processRejectedOrderReply(ctx context.Context, writer LedgerWriter, envelope EntryEnvelope, result LedgerProcessResult) LedgerProcessResult {
	if envelope.Action != ActionOrderSubmit && envelope.Action != ActionOrderBatchSubmit {
		return result
	}
	accountID := envelope.Routing.AccountID
	gatewayOrderID := firstNonEmpty(envelope.GatewayOrderID, gatewayOrderIDFromPayload(envelope.Payload))
	if accountID == "" || gatewayOrderID == "" {
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, "rejected order reply missing account_id or gateway_order_id")
		return result
	}
	rejectCode, rejectMessage := orderErrorInfo(envelope)
	event, err := rejectedOrderEvent(envelope, gatewayOrderID, rejectCode, rejectMessage, envelope.MessageID)
	if err != nil {
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		return result
	}
	if err := writer.UpdateOrderStatus(ctx, event); err != nil {
		result.LedgerErrors++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		return result
	}
	result.Orders++
	if err := writer.AppendOrderEvent(ctx, event, streamRef(envelope), sourceRef(envelope)); err != nil {
		result.LedgerErrors++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		return result
	}
	result.OrderEvents++
	return result
}

func rejectedOrderEvent(envelope EntryEnvelope, gatewayOrderID, rejectCode, rejectMessage, eventID string) (trading.OrderEvent, error) {
	day, extra, err := envelope.huaxinTradeDate(envelope.Routing.AccountID, gatewayOrderID, "", nil)
	if err != nil {
		return trading.OrderEvent{}, err
	}
	metadata := mergeContextMaps(orderDebugContext(envelope, rejectCode, rejectMessage), extra)
	return trading.OrderEvent{
		EventID:        eventID,
		EventType:      trading.EventTypeOrder,
		AccountID:      envelope.Routing.AccountID,
		GatewayOrderID: gatewayOrderID,
		Status:         trading.OrderStatusRejected,
		GatewayStatus:  trading.GatewayStatusRejected,
		IsTerminal:     true,
		Order: trading.Order{
			TradeDate:       day,
			AccountID:       envelope.Routing.AccountID,
			GatewayOrderID:  gatewayOrderID,
			Status:          trading.OrderStatusRejected,
			GatewayStatus:   trading.GatewayStatusRejected,
			IsTerminal:      true,
			RejectCode:      trading.ErrorCode(rejectCode),
			RejectMessage:   rejectMessage,
			OriginMessageID: envelope.OriginMessageID,
			RequestID:       envelope.RequestID,
			IdempotencyKey:  envelope.IdempotencyKey,
			LastUpdatedAt:   envelope.ProducedAt,
			TerminalAt:      envelope.ProducedAt,
			AdapterContext:  metadata,
		},
		ProducedAt:     envelope.ProducedAt,
		AdapterContext: metadata,
	}, nil
}

func processEventEnvelope(ctx context.Context, writer LedgerWriter, envelope EntryEnvelope, result LedgerProcessResult) LedgerProcessResult {
	switch envelope.EventType {
	case "order.event":
		event, complete, err := orderEventFromEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		if complete {
			if hasGatewayStatusNormalization(event.Order.AdapterContext) {
				result.GatewayStatusNormalized++
			}
			result.noteAccount(event.AccountID)
			if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, event.AccountID)); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Accounts++
			if err := writer.UpsertOrder(ctx, event.Order); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Orders++
			if err := synthesizeOrderSummaryFill(ctx, writer, envelope, event.Order, "order.event", &result); err != nil {
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
		} else {
			if hasGatewayStatusNormalization(event.Order.AdapterContext) {
				result.GatewayStatusNormalized++
			}
			result.noteAccount(event.AccountID)
			if err := writer.UpdateOrderStatus(ctx, event); err != nil {
				if errors.Is(err, ledger.ErrOrderNotFound) {
					result.Skipped++
					result.SkipReasons = append(result.SkipReasons, err.Error())
					return result
				}
				result.LedgerErrors++
				result.SkipReasons = append(result.SkipReasons, err.Error())
				return result
			}
			result.Orders++
		}
		if err := writer.AppendOrderEvent(ctx, event, streamRef(envelope), sourceRef(envelope)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.OrderEvents++
		return result
	case "fill.event":
		fill, err := fillFromEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.noteAccount(fill.AccountID)
		if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, fill.AccountID)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.Accounts++
		if err := writer.InsertFill(ctx, fill, streamRef(envelope), sourceRef(envelope)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.Fills++
		return result
	case "transfer.event", "etf_component_transfer.event":
		transfer, err := componentTransferFromEnvelope(envelope)
		if err != nil {
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.noteAccount(transfer.AccountID)
		if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, transfer.AccountID)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.Accounts++
		if err := writer.InsertComponentTransfer(ctx, transfer, streamRef(envelope), sourceRef(envelope)); err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		result.Transfers++
		return result
	case "order.cancel.event":
		status := ""
		switch envelope.EventName {
		case "order.cancel.accepted":
			status = string(trading.ReplyStatusAccepted)
		case "order.cancel.rejected":
			status = string(trading.ReplyStatusRejected)
		default:
			result.Unsupported++
			result.Skipped++
			result.SkipReasons = append(result.SkipReasons, "unsupported order.cancel.event event_name "+envelope.EventName)
			return result
		}
		return processCancelAttemptEnvelope(ctx, writer, envelope, status, result)
	default:
		result.Unsupported++
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, "unsupported event_type "+envelope.EventType)
		return result
	}
}

type cancelAttemptPayload struct {
	AccountID              string `json:"account_id"`
	GatewayOrderID         string `json:"gateway_order_id"`
	OrderID                int64  `json:"order_id"`
	OrderStreamID          string `json:"order_stream_id"`
	CounterSessionID       string `json:"counter_session_id"`
	CancelStatus           string `json:"cancel_status"`
	Code                   string `json:"code"`
	Message                string `json:"message"`
	RetrySafe              *bool  `json:"retry_safe"`
	OrderStateChanged      *bool  `json:"order_state_changed"`
	ReconciliationRequired *bool  `json:"reconciliation_required"`
	OccurredAt             string `json:"occurred_at"`
}

// A simulator can run decades ahead of the wall clock. Do not relax the
// production timestamp guard based on an envelope's routing claim alone.
func (e EntryEnvelope) huaxinTestAccount(account string) bool {
	r := e.Routing
	return account != "" && r.Env == "test" && r.BrokerID == "huaxin" &&
		r.AccountID == account && r.GatewayID == account &&
		e.Stream == "relay:test:v1:huaxin:"+account+":"+roleFromStream(e.Stream)
}

func processCancelAttemptEnvelope(
	ctx context.Context,
	writer LedgerWriter,
	envelope EntryEnvelope,
	defaultStatus string,
	result LedgerProcessResult,
) LedgerProcessResult {
	var payload cancelAttemptPayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, fmt.Sprintf("decode order cancel outcome: %v", err))
		return result
	}
	accountID := firstNonEmpty(envelope.Routing.AccountID, payload.AccountID)
	gatewayOrderID := firstNonEmpty(payload.GatewayOrderID, envelope.GatewayOrderID)
	attemptID := firstNonEmpty(envelope.OriginMessageID, envelope.RequestID, envelope.MessageID, envelope.Stream+":"+envelope.StreamID)
	status := firstNonEmpty(payload.CancelStatus, defaultStatus)
	status = strings.ToLower(strings.TrimSpace(status))
	code := firstNonEmpty(payload.Code, envelope.Code)
	if envelope.Code == string(trading.ErrorCancelResponseTimeout) || envelope.Code == string(trading.ErrorCommandOutcomeUnknown) {
		code = envelope.Code
	}
	switch trading.ErrorCode(code) {
	case trading.ErrorCancelResponseTimeout:
		status = "timeout"
	case trading.ErrorCommandOutcomeUnknown:
		status = "outcome_unknown"
	}
	reconciliationRequired := status != string(trading.ReplyStatusAccepted)
	if payload.ReconciliationRequired != nil {
		reconciliationRequired = *payload.ReconciliationRequired
	}
	retrySafe := payload.RetrySafe
	if status == "timeout" || status == "outcome_unknown" {
		// Indeterminate outcomes must fail closed even if a callback claims retry safety.
		reconciliationRequired = true
		noRetry := false
		retrySafe = &noRetry
	}
	occurredAt := parseTime(payload.OccurredAt)
	if occurredAt.IsZero() {
		occurredAt = envelope.ProducedAt
	}
	if occurredAt.IsZero() {
		occurredAt = timeutil.Now()
	}
	if accountID == "" || gatewayOrderID == "" {
		result.Skipped++
		result.SkipReasons = append(result.SkipReasons, "order cancel outcome missing account_id or gateway_order_id")
		return result
	}
	result.noteAccount(accountID)
	if err := writer.UpsertAccount(ctx, accountFromEnvelope(envelope, accountID)); err != nil {
		result.LedgerErrors++
		result.SkipReasons = append(result.SkipReasons, err.Error())
		return result
	}
	result.Accounts++
	attempt := ledger.OrderCancelAttempt{
		AttemptID:              attemptID,
		AccountID:              accountID,
		TradeDate:              tradeDateFromTime(occurredAt),
		GatewayOrderID:         gatewayOrderID,
		OrderID:                payload.OrderID,
		OrderStreamID:          payload.OrderStreamID,
		CounterSessionID:       firstNonEmpty(payload.CounterSessionID, stringFromMap(envelope.AdapterContext, "counter_session_id")),
		OriginMessageID:        envelope.OriginMessageID,
		RequestID:              envelope.RequestID,
		CorrelationID:          firstNonEmpty(envelope.CorrelationID, envelope.RequestCorrelationID),
		Status:                 status,
		Code:                   code,
		Message:                firstNonEmpty(payload.Message, envelope.Message),
		RetrySafe:              retrySafe,
		OrderStateChanged:      payload.OrderStateChanged,
		ReconciliationRequired: reconciliationRequired,
		OccurredAt:             occurredAt,
		StreamKey:              envelope.Stream,
		StreamID:               envelope.StreamID,
		RawPayload:             json.RawMessage(envelope.Payload),
		AdapterContext:         mergeContextMaps(envelope.AdapterContext, stringContext("counter_session_id", firstNonEmpty(payload.CounterSessionID, stringFromMap(envelope.AdapterContext, "counter_session_id")))),
	}
	// Huaxin cancel receipts do not require TradingDay. The receipt can
	// precede its order: keep that observation, but only attribute it to a
	// simulated day with a unique, same-session target. Never use a new login.
	if attempt.CounterSessionID != "" && envelope.huaxinTestAccount(accountID) {
		rows, err := writer.ListOrders(ctx, trading.OrderQuery{AccountID: accountID, GatewayOrderID: gatewayOrderID, Limit: 2})
		if err != nil {
			result.LedgerErrors++
			result.SkipReasons = append(result.SkipReasons, err.Error())
			return result
		}
		if len(rows) == 1 && rows[0].TradeDate != "" && rows[0].CounterSessionID == attempt.CounterSessionID &&
			(attempt.OrderID == 0 || attempt.OrderID == rows[0].OrderID) &&
			(attempt.OrderStreamID == "" || attempt.OrderStreamID == rows[0].OrderStreamID) {
			attempt.TradeDate = rows[0].TradeDate
		} else {
			attempt.ReconciliationRequired = true
			noRetry := false
			attempt.RetrySafe = &noRetry
		}
	}
	var writeErr error
	changed := true
	if changeWriter, ok := writer.(interface {
		UpsertOrderCancelAttemptChanged(context.Context, ledger.OrderCancelAttempt) (bool, error)
	}); ok {
		changed, writeErr = changeWriter.UpsertOrderCancelAttemptChanged(ctx, attempt)
	} else {
		writeErr = writer.UpsertOrderCancelAttempt(ctx, attempt)
	}
	if writeErr != nil {
		result.LedgerErrors++
		result.SkipReasons = append(result.SkipReasons, writeErr.Error())
		return result
	}
	if !changed {
		return result
	}
	result.CancelAttempts++
	if status != string(trading.ReplyStatusAccepted) {
		result.CancelFailures++
		result.CancelFailureItems = append(result.CancelFailureItems, attempt)
	}
	result.LastCancelAttempt = &attempt
	return result
}

func readAndProcessStream(ctx context.Context, client *redis.Client, writer LedgerWriter, streamName, role, startID string, count int64, block time.Duration) LedgerStreamReport {
	result, err := client.XRead(ctx, &redis.XReadArgs{
		Streams: []string{streamName, startID},
		Count:   count,
		Block:   block,
	}).Result()
	if err != nil {
		report := LedgerStreamReport{
			Name:    streamName,
			Role:    role,
			StartID: startID,
		}
		if err == redis.Nil {
			return report
		}
		report.Errors = append(report.Errors, LedgerEntryError{Error: err.Error()})
		report.Totals.LedgerErrors++
		return report
	}

	for _, stream := range result {
		return processLedgerStreamMessages(ctx, writer, stream.Stream, role, startID, stream.Messages)
	}
	return LedgerStreamReport{Name: streamName, Role: role, StartID: startID}
}

func processLedgerStreamMessages(
	ctx context.Context,
	writer LedgerWriter,
	streamName string,
	role string,
	startID string,
	messages []redis.XMessage,
) LedgerStreamReport {
	startedAt := time.Now()
	report := LedgerStreamReport{
		Name:    streamName,
		Role:    role,
		StartID: startID,
	}

	for _, message := range messages {
		entryResult := ProcessLedgerEntry(ctx, writer, streamName, message.ID, message.Values)
		report.addResult(message, entryResult)
	}
	report.ProcessingDuration = time.Since(startedAt)
	return report
}

func (report *LedgerStreamReport) addResult(message redis.XMessage, entryResult LedgerProcessResult) {
	report.Count++
	report.Totals.add(entryResult)
	if len(entryResult.SkipReasons) > 0 {
		code := "CHECKPOINT_ERROR"
		action := ""
		if envelope, err := DecodeEntry(report.Name, message.ID, message.Values); err == nil && isIndeterminateCommandError(envelope) {
			code = envelope.Code
			action = envelope.Action
		}
		report.Errors = append(report.Errors, LedgerEntryError{
			StreamID: message.ID,
			Error:    strings.Join(entryResult.SkipReasons, "; "),
			Code:     code,
			Action:   action,
		})
	}
}

func archiveParseError(ctx context.Context, writer LedgerWriter, stream, streamID string, values map[string]any, parseErr error) error {
	body, _ := bodyString(values["body"])
	return writer.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef:  ledger.StreamRef{Key: stream, ID: streamID},
		Direction:  directionFromRole(roleFromStream(stream)),
		Role:       roleFromStream(stream),
		BodyText:   body,
		ParseError: parseErr.Error(),
		ReceivedAt: time.Now().UTC(),
	})
}

func rawMessageFromEnvelope(envelope EntryEnvelope) ledger.RawStreamMessage {
	return ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: envelope.Stream, ID: envelope.StreamID},
		SourceRef: ledger.SourceRef{
			OriginMessageID: firstNonEmpty(envelope.OriginMessageID, envelope.MessageID),
			RequestID:       envelope.RequestID,
			CorrelationID:   firstNonEmpty(envelope.CorrelationID, envelope.RequestCorrelationID),
			IdempotencyKey:  envelope.IdempotencyKey,
		},
		Direction:      directionFromRole(roleFromStream(envelope.Stream)),
		Role:           roleFromStream(envelope.Stream),
		MessageType:    envelope.MessageType,
		Action:         envelope.Action,
		EventType:      envelope.EventType,
		Status:         envelope.Status,
		Code:           envelope.Code,
		AccountID:      envelope.Routing.AccountID,
		GatewayOrderID: firstNonEmpty(envelope.GatewayOrderID, gatewayOrderIDFromPayload(envelope.Payload)),
		Body:           json.RawMessage(envelope.BodyText),
		BodyText:       envelope.BodyText,
		ReceivedAt:     time.Now().UTC(),
	}
}

func orderEventFromEnvelope(envelope EntryEnvelope) (trading.OrderEvent, bool, error) {
	var payload orderPayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return trading.OrderEvent{}, false, fmt.Errorf("decode order.event payload: %w", err)
	}
	mergeEnvelopeFields(&payload, envelope)
	rawAccountID := normalizeAccountIDFromRouting(&payload.AccountID, envelope)
	if err := payload.validateOrderEventFields(); err != nil {
		return trading.OrderEvent{}, false, err
	}

	order, err := payload.toOrder(envelope)
	if err != nil {
		return trading.OrderEvent{}, false, err
	}
	order.AdapterContext = withRawAccountID(order.AdapterContext, rawAccountID)
	if order.LastUpdatedAt.IsZero() && !envelope.ProducedAt.IsZero() {
		order.LastUpdatedAt = envelope.ProducedAt
	}
	if order.IsTerminal && order.TerminalAt.IsZero() {
		order.TerminalAt = firstNonZeroTime(order.LastUpdatedAt, envelope.ProducedAt)
	}
	complete := payload.completeOrderLedgerFields()
	event := trading.OrderEvent{
		EventID:        envelope.MessageID,
		EventType:      trading.EventTypeOrder,
		AccountID:      order.AccountID,
		GatewayOrderID: order.GatewayOrderID,
		Status:         order.Status,
		GatewayStatus:  order.GatewayStatus,
		IsTerminal:     order.IsTerminal,
		Order:          order,
		ProducedAt:     envelope.ProducedAt,
		AdapterContext: order.AdapterContext,
	}
	return event, complete, nil
}

func firstNonZeroTime(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value
		}
	}
	return time.Time{}
}

func fillFromEnvelope(envelope EntryEnvelope) (trading.Fill, error) {
	var payload fillPayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return trading.Fill{}, fmt.Errorf("decode fill.event payload: %w", err)
	}
	return fillFromPayload(payload, envelope, "fill.event")
}

func fillFromPayload(payload fillPayload, envelope EntryEnvelope, source string) (trading.Fill, error) {
	if payload.AccountID == "" {
		payload.AccountID = envelope.Routing.AccountID
	}
	rawAccountID := normalizeAccountIDFromRouting(&payload.AccountID, envelope)
	if payload.GatewayOrderID == "" {
		payload.GatewayOrderID = envelope.GatewayOrderID
	}
	rawGatewayOrderID := normalizeLegacyBasketGatewayOrderID(&payload.GatewayOrderID, payload.OrderStreamID)
	if payload.FillID == "" {
		payload.FillID = stringFromMap(envelope.AdapterContext, "match_stream_id")
	}
	if payload.Fee == 0 {
		payload.Fee = floatFromMap(envelope.AdapterContext, "fee")
	}
	if err := payload.validate(); err != nil {
		if source != "fill.event" {
			return trading.Fill{}, errors.New(strings.NewReplacer("fill.event", source).Replace(err.Error()))
		}
		return trading.Fill{}, err
	}
	matchedAt := parseTime(payload.MatchedAt)
	if matchedAt.IsZero() && payload.MatchTimestamp > 0 {
		matchedAt = time.UnixMilli(payload.MatchTimestamp).In(timeutil.Location())
	}
	if matchedAt.IsZero() {
		matchedAt = envelope.ProducedAt
	}
	tradeDate, dayContext, err := envelope.huaxinTradeDate(payload.AccountID, payload.GatewayOrderID, strings.TrimSpace(payload.TradeDate), payload.AdapterContext)
	if err != nil {
		return trading.Fill{}, err
	}
	if tradeDate == "" && !matchedAt.IsZero() {
		tradeDate = matchedAt.In(timeutil.Location()).Format("2006-01-02")
	}
	adapterContext := withFillPayloadContext(
		withRawGatewayOrderID(withRawAccountID(envelope.AdapterContext, rawAccountID), rawGatewayOrderID),
		payload,
	)
	return trading.Fill{
		FillID:         payload.FillID,
		AccountID:      payload.AccountID,
		GatewayOrderID: payload.GatewayOrderID,
		OrderID:        payload.OrderID,
		OrderStreamID:  payload.OrderStreamID,
		Symbol:         payload.Symbol,
		Name:           payload.Name,
		Exchange:       trading.Exchange(payload.Exchange),
		TradeSide:      trading.TradeSide(payload.TradeSide),
		BusinessType:   trading.BusinessType(payload.BusinessType),
		Price:          payload.Price,
		Qty:            payload.Qty,
		Fee:            payload.Fee,
		TradeDate:      tradeDate,
		MatchTimestamp: payload.MatchTimestamp,
		MatchedAt:      matchedAt,
		ShareholderID:  payload.ShareholderID,
		StrategyType:   payload.StrategyType,
		StrategyID:     payload.StrategyID,
		BasketID:       payload.BasketID,
		ParentOrderID:  payload.ParentOrderID,
		T0OrderGroupID: payload.T0OrderGroupID,
		AdapterContext: mergeContextMaps(adapterContext, dayContext),
	}, nil
}

func componentTransferFromEnvelope(envelope EntryEnvelope) (trading.ComponentTransfer, error) {
	var payload componentTransferPayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return trading.ComponentTransfer{}, fmt.Errorf("decode transfer.event payload: %w", err)
	}
	return componentTransferFromPayload(payload, envelope, "transfer.event")
}

func componentTransferFromPayload(payload componentTransferPayload, envelope EntryEnvelope, source string) (trading.ComponentTransfer, error) {
	if payload.AccountID == "" {
		payload.AccountID = envelope.Routing.AccountID
	}
	rawAccountID := normalizeAccountIDFromRouting(&payload.AccountID, envelope)
	if payload.GatewayOrderID == "" {
		payload.GatewayOrderID = envelope.GatewayOrderID
	}
	rawGatewayOrderID := normalizeLegacyBasketGatewayOrderID(&payload.GatewayOrderID, payload.OrderStreamID)
	if payload.FillID == "" {
		payload.FillID = stringFromMap(envelope.AdapterContext, "match_stream_id")
	}
	if err := payload.validate(); err != nil {
		return trading.ComponentTransfer{}, errors.New(strings.NewReplacer("transfer.event", source).Replace(err.Error()))
	}
	matchedAt := parseTime(payload.MatchedAt)
	if matchedAt.IsZero() && payload.MatchTimestamp > 0 {
		matchedAt = time.UnixMilli(payload.MatchTimestamp).In(timeutil.Location())
	}
	if matchedAt.IsZero() {
		matchedAt = envelope.ProducedAt
	}
	tradeDate := strings.TrimSpace(payload.TradeDate)
	if tradeDate == "" && !matchedAt.IsZero() {
		tradeDate = matchedAt.In(timeutil.Location()).Format("2006-01-02")
	}
	componentSymbol := firstNonEmpty(payload.ComponentSymbol, payload.Symbol)
	componentExchange := firstNonEmpty(payload.ComponentExchange, payload.Exchange)
	componentQty := payload.ComponentQty
	if componentQty <= 0 {
		componentQty = payload.Qty
	}
	adapterContext := withFillPayloadContext(
		withRawGatewayOrderID(withRawAccountID(envelope.AdapterContext, rawAccountID), rawGatewayOrderID),
		payload.fillPayload,
	)
	return trading.ComponentTransfer{
		FillID:             payload.FillID,
		AccountID:          payload.AccountID,
		GatewayOrderID:     payload.GatewayOrderID,
		OrderID:            payload.OrderID,
		OrderStreamID:      payload.OrderStreamID,
		Symbol:             payload.Symbol,
		Name:               payload.Name,
		Exchange:           trading.Exchange(payload.Exchange),
		Price:              payload.Price,
		Qty:                payload.Qty,
		TradeSide:          trading.TradeSide(payload.TradeSide),
		BusinessType:       trading.BusinessType(payload.BusinessType),
		RecordType:         payload.RecordType,
		TransferType:       payload.TransferType,
		IsTransfer:         true,
		ComponentSymbol:    componentSymbol,
		ComponentName:      payload.ComponentName,
		ComponentExchange:  trading.Exchange(componentExchange),
		ComponentQty:       componentQty,
		ComponentValue:     payload.ComponentValue,
		CashSubstitution:   payload.CashSubstitution,
		BrokerTradeSide:    payload.BrokerTradeSide,
		BrokerBusinessType: payload.BrokerBusinessType,
		TradeDate:          tradeDate,
		MatchTimestamp:     payload.MatchTimestamp,
		MatchedAt:          matchedAt,
		ShareholderID:      payload.ShareholderID,
		StrategyType:       payload.StrategyType,
		StrategyID:         payload.StrategyID,
		BasketID:           payload.BasketID,
		ParentOrderID:      payload.ParentOrderID,
		T0OrderGroupID:     payload.T0OrderGroupID,
		AdapterContext:     adapterContext,
	}, nil
}

func assetFromReplyEnvelope(envelope EntryEnvelope) (trading.Asset, any, error) {
	var payload assetPagePayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return trading.Asset{}, nil, fmt.Errorf("decode asset_page payload: %w", err)
	}
	if payload.Account.AccountID == "" {
		payload.Account.AccountID = envelope.Routing.AccountID
	}
	rawAccountID := normalizeAccountIDFromRouting(&payload.Account.AccountID, envelope)
	if strings.TrimSpace(payload.Account.AccountID) == "" {
		return trading.Asset{}, nil, fmt.Errorf("asset_page payload incomplete for ledger write: missing account_id")
	}
	asset := trading.Asset{
		AccountID:      payload.Account.AccountID,
		CashAvailable:  payload.Account.CashAvailable,
		CashTotal:      payload.Account.CashTotal,
		NetAsset:       payload.Account.NetAsset,
		MarketValue:    payload.Account.MarketValue,
		StockValue:     payload.Account.StockValue,
		FundValue:      payload.Account.FundValue,
		Commission:     payload.Account.Commission,
		DayProfit:      payload.Account.DayProfit,
		PositionProfit: payload.Account.PositionProfit,
		CloseProfit:    payload.Account.CloseProfit,
		Credit:         payload.Account.Credit,
		UpdatedAt:      envelope.ProducedAt,
	}
	if rawAccountID != "" {
		return asset, map[string]any{
			"account":        payload.Account,
			"raw_account_id": rawAccountID,
		}, nil
	}
	return asset, payload.Account, nil
}

func positionsFromReplyEnvelope(envelope EntryEnvelope) ([]trading.Position, []any, error) {
	var payload positionPagePayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return nil, nil, fmt.Errorf("decode position_page payload: %w", err)
	}
	positions := make([]trading.Position, 0, len(payload.Items))
	raws := make([]any, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.AccountID == "" {
			item.AccountID = envelope.Routing.AccountID
		}
		rawAccountID := normalizeAccountIDFromRouting(&item.AccountID, envelope)
		if strings.TrimSpace(item.AccountID) == "" {
			return nil, nil, fmt.Errorf("position_page payload incomplete for ledger write: missing account_id")
		}
		if strings.TrimSpace(item.Symbol) == "" {
			return nil, nil, fmt.Errorf("position_page payload incomplete for ledger write: missing symbol")
		}
		if strings.TrimSpace(item.Exchange) == "" {
			return nil, nil, fmt.Errorf("position_page payload incomplete for ledger write: missing exchange")
		}
		positions = append(positions, trading.Position{
			AccountID:        item.AccountID,
			Symbol:           item.Symbol,
			Name:             item.Name,
			Exchange:         trading.Exchange(item.Exchange),
			Quantity:         item.Quantity,
			SellableQty:      item.SellableQty,
			InitialQty:       item.InitialQty,
			TodayQty:         item.TodayQty,
			AvgCost:          item.AvgCost,
			TotalCost:        item.TotalCost,
			AvgCostSource:    item.AvgCostSource,
			CostComplete:     item.CostComplete,
			LastPrice:        item.LastPrice,
			MarketValue:      reliablePositionMarketValue(item),
			UnrealizedPnL:    item.UnrealizedPnL,
			DayUnrealizedPnL: item.DayUnrealizedPnL,
			SettledProfit:    item.SettledProfit,
			ShareholderID:    item.ShareholderID,
			UpdatedAt:        envelope.ProducedAt,
		})
		if rawAccountID != "" {
			raws = append(raws, map[string]any{
				"position":       item,
				"raw_account_id": rawAccountID,
			})
			continue
		}
		raws = append(raws, item)
	}
	return positions, raws, nil
}

func isCompletedPositionPage(envelope EntryEnvelope) bool {
	return (envelope.Action == ActionAccountPositions || envelope.ResultType == "position_page") &&
		envelope.Status == string(trading.ReplyStatusCompleted)
}

func positionQueryStaleCutoff(envelope EntryEnvelope) time.Time {
	if !envelope.positionCutoff.IsZero() {
		return envelope.positionCutoff
	}
	for _, value := range []string{
		envelope.OriginMessageID,
		envelope.CorrelationID,
		envelope.RequestCorrelationID,
		envelope.MessageID,
		envelope.RequestID,
	} {
		if parsed := timestampFromIdentifier(value); !parsed.IsZero() {
			return parsed
		}
	}
	if !envelope.ProducedAt.IsZero() {
		return envelope.ProducedAt.Add(-30 * time.Minute)
	}
	return time.Time{}
}

func positionQueryUpdatedAt(envelope EntryEnvelope) time.Time {
	updatedAt := envelope.ProducedAt
	cutoff := positionQueryStaleCutoff(envelope)
	if cutoff.IsZero() {
		return updatedAt
	}
	if updatedAt.IsZero() || updatedAt.Before(cutoff) {
		return cutoff.Add(time.Nanosecond)
	}
	return updatedAt
}

func timestampFromIdentifier(value string) time.Time {
	digits := strings.Builder{}
	for _, char := range value {
		if char >= '0' && char <= '9' {
			digits.WriteRune(char)
			continue
		}
		if parsed := timestampFromDigits(digits.String()); !parsed.IsZero() {
			return parsed
		}
		digits.Reset()
	}
	return timestampFromDigits(digits.String())
}

func timestampFromDigits(digits string) time.Time {
	if len(digits) < 13 {
		return time.Time{}
	}
	value, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return time.Time{}
	}
	switch {
	case len(digits) >= 18:
		return time.Unix(0, value).UTC()
	case len(digits) >= 16:
		return time.UnixMicro(value).UTC()
	default:
		return time.UnixMilli(value).UTC()
	}
}

func ordersFromReplyEnvelope(envelope EntryEnvelope) ([]trading.Order, error) {
	var payload orderPagePayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return nil, fmt.Errorf("decode order_page payload: %w", err)
	}
	orders := make([]trading.Order, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.AccountID == "" {
			item.AccountID = envelope.Routing.AccountID
		}
		mergeEnvelopeFields(&item, envelope)
		rawAccountID := normalizeAccountIDFromRouting(&item.AccountID, envelope)
		rawGatewayOrderID := normalizeLegacyBasketGatewayOrderID(&item.GatewayOrderID, item.OrderStreamID)
		if err := item.validateOrderPageFields(); err != nil {
			return nil, err
		}
		order, err := item.toOrder(envelope)
		if err != nil {
			return nil, err
		}
		order.AdapterContext = withRawGatewayOrderID(withRawAccountID(order.AdapterContext, rawAccountID), rawGatewayOrderID)
		if order.LastUpdatedAt.IsZero() && !envelope.ProducedAt.IsZero() {
			order.LastUpdatedAt = envelope.ProducedAt
		}
		orders = append(orders, order)
	}
	return orders, nil
}

func fillRecordsFromReplyEnvelope(envelope EntryEnvelope) ([]trading.Fill, []trading.ComponentTransfer, error) {
	fills, transfers, _, err := decodeFillPage(envelope)
	return fills, transfers, err
}

func decodeFillPage(envelope EntryEnvelope) ([]trading.Fill, []trading.ComponentTransfer, []fillPayload, error) {
	var payload fillPagePayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return nil, nil, nil, fmt.Errorf("decode fill_page payload: %w", err)
	}
	fills := make([]trading.Fill, 0, len(payload.Items))
	for _, item := range payload.Items {
		fill, err := fillFromPayload(item, envelope, "fill_page")
		if err != nil {
			return nil, nil, nil, err
		}
		fills = append(fills, fill)
	}
	transfers := make([]trading.ComponentTransfer, 0, len(payload.ComponentTransfers))
	for _, item := range payload.ComponentTransfers {
		transfer, err := componentTransferFromPayload(item, envelope, "fill_page component_transfers")
		if err != nil {
			return nil, nil, nil, err
		}
		transfers = append(transfers, transfer)
	}
	return fills, transfers, payload.Items, nil
}

func feeRecordsFromReplyEnvelope(envelope EntryEnvelope) ([]ledger.OrderFeeRecord, string, error) {
	var payload feePagePayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return nil, "", fmt.Errorf("decode fee_page payload: %w", err)
	}
	if payload.ItemCount != len(payload.Items) {
		return nil, firstNonEmpty(payload.AccountID, envelope.Routing.AccountID), fmt.Errorf(
			"fee_page item_count=%d does not match items=%d",
			payload.ItemCount,
			len(payload.Items),
		)
	}
	itemTotal := 0.0
	seenFeeRecordIDs := make(map[string]struct{}, len(payload.Items))
	for _, item := range payload.Items {
		feeRecordID := strings.TrimSpace(item.FeeRecordID)
		if feeRecordID == "" {
			return nil, firstNonEmpty(payload.AccountID, envelope.Routing.AccountID), fmt.Errorf("fee_page item missing fee_record_id")
		}
		if _, exists := seenFeeRecordIDs[feeRecordID]; exists {
			return nil, firstNonEmpty(payload.AccountID, envelope.Routing.AccountID), fmt.Errorf("fee_page duplicate fee_record_id %q", feeRecordID)
		}
		seenFeeRecordIDs[feeRecordID] = struct{}{}
		// A missing amount can balance the page total just like an explicit zero.
		if item.TotalFee == nil {
			return nil, firstNonEmpty(payload.AccountID, envelope.Routing.AccountID), fmt.Errorf("fee_page item %q missing total_fee", feeRecordID)
		}
		itemTotal += *item.TotalFee
	}
	if math.Abs(itemTotal-payload.AccountTotalFee) > 0.01 {
		return nil, firstNonEmpty(payload.AccountID, envelope.Routing.AccountID), fmt.Errorf(
			"fee_page account_total_fee %.6f does not match item total %.6f",
			payload.AccountTotalFee,
			itemTotal,
		)
	}
	accountID := firstNonEmpty(payload.AccountID, envelope.Routing.AccountID)
	rawAccountID := normalizeAccountIDFromRouting(&accountID, envelope)
	tradeDate := strings.TrimSpace(payload.TradeDate)
	items := make([]ledger.OrderFeeRecord, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.AccountID == "" {
			item.AccountID = accountID
		}
		itemRawAccountID := normalizeAccountIDFromRouting(&item.AccountID, envelope)
		if item.TradeDate == "" {
			item.TradeDate = tradeDate
		}
		feeAsOf := parseTime(item.FeeAsOf)
		if feeAsOf.IsZero() {
			return nil, accountID, fmt.Errorf("fee_page item %q missing valid fee_as_of", item.FeeRecordID)
		}
		adapterContext := mergeContextMaps(envelope.AdapterContext, item.AdapterContext)
		adapterContext = withRawAccountID(adapterContext, firstNonEmpty(itemRawAccountID, rawAccountID))
		items = append(items, ledger.OrderFeeRecord{
			AccountID:           item.AccountID,
			FeeRecordID:         item.FeeRecordID,
			TradeDate:           item.TradeDate,
			RecordScope:         item.RecordScope,
			GatewayOrderID:      item.GatewayOrderID,
			OrderID:             item.OrderID,
			OrderStreamID:       item.OrderStreamID,
			FillID:              item.FillID,
			Symbol:              item.Symbol,
			Exchange:            item.Exchange,
			TradeSide:           item.TradeSide,
			BusinessType:        item.BusinessType,
			OrderAmount:         item.OrderAmount,
			Turnover:            item.Turnover,
			Commission:          item.Commission,
			StampTax:            item.StampTax,
			TransferFee:         item.TransferFee,
			HandlingFee:         item.HandlingFee,
			RegulatoryFee:       item.RegulatoryFee,
			SettlementFee:       item.SettlementFee,
			OtherFee:            item.OtherFee,
			TotalFee:            *item.TotalFee,
			Currency:            item.Currency,
			FeeComplete:         item.FeeComplete,
			FeeSource:           item.FeeSource,
			FeeAsOf:             feeAsOf,
			SettledAt:           parseTime(item.SettledAt),
			AssociationComplete: item.AssociationComplete,
			AdapterContext:      adapterContext,
			OriginMessageID:     firstNonEmpty(envelope.OriginMessageID, envelope.MessageID),
			RequestID:           envelope.RequestID,
			CorrelationID:       firstNonEmpty(envelope.CorrelationID, envelope.RequestCorrelationID),
			IdempotencyKey:      envelope.IdempotencyKey,
			StreamKey:           envelope.Stream,
			StreamID:            envelope.StreamID,
			RawPayload:          structToMap(item),
		})
	}
	if accountID == "" && len(items) > 0 {
		accountID = items[0].AccountID
	}
	return items, accountID, nil
}

func synthesizeOrderSummaryFill(ctx context.Context, writer LedgerWriter, envelope EntryEnvelope, order trading.Order, source string, result *LedgerProcessResult) error {
	type summaryFillSynthesisControl interface {
		AllowSummaryFillSynthesis() bool
	}
	if control, ok := writer.(summaryFillSynthesisControl); ok && !control.AllowSummaryFillSynthesis() {
		return nil
	}
	if order.BusinessType == trading.BusinessTypeETF &&
		(order.TradeSide == trading.TradeSidePurchase || order.TradeSide == trading.TradeSideRedemption) {
		return nil
	}
	targetQty := orderSummaryFilledQty(order)
	if targetQty <= 0 {
		return nil
	}
	existingQty, err := existingOrderFillQty(ctx, writer, order.AccountID, order.TradeDate, order.GatewayOrderID)
	if err != nil {
		return err
	}
	missingQty := targetQty - existingQty
	if missingQty <= 0 {
		return nil
	}
	price, priceSource := orderSummaryFillPrice(order)
	if price <= 0 {
		return fmt.Errorf("synthesize fill %s/%s: missing executable price", order.AccountID, order.GatewayOrderID)
	}
	matchedAt, matchedAtSource := summaryFillMatchedAt(order, source, envelope)
	context := map[string]any{
		"relay_synthesized":             true,
		"relay_synthesis_source":        source,
		"relay_synthesis_reason":        "order_filled_without_complete_fill_ledger",
		"relay_synthesis_target_qty":    targetQty,
		"relay_synthesis_existing_qty":  existingQty,
		"relay_synthesis_missing_qty":   missingQty,
		"relay_synthesis_price_source":  priceSource,
		"relay_synthesis_gateway_order": order.GatewayOrderID,
		"relay_synthesis_time_source":   matchedAtSource,
	}
	for key, value := range order.AdapterContext {
		if _, exists := context[key]; !exists {
			context[key] = value
		}
	}
	tradeDay := tradeDateFromTime(matchedAt)
	if envelope.huaxinTestAccount(order.AccountID) && order.TradeDate != "" {
		tradeDay = order.TradeDate
	}
	fill := trading.Fill{
		FillID:         "relay-summary:" + order.GatewayOrderID,
		AccountID:      order.AccountID,
		GatewayOrderID: order.GatewayOrderID,
		OrderID:        order.OrderID,
		OrderStreamID:  order.OrderStreamID,
		Symbol:         order.Symbol,
		Name:           order.Name,
		Exchange:       order.Exchange,
		TradeSide:      order.TradeSide,
		BusinessType:   order.BusinessType,
		Price:          price,
		Qty:            missingQty,
		Fee:            0,
		TradeDate:      tradeDay,
		MatchTimestamp: unixMilliOrZero(matchedAt),
		MatchedAt:      matchedAt,
		ShareholderID:  order.ShareholderID,
		StrategyType:   order.StrategyType,
		StrategyID:     order.StrategyID,
		BasketID:       order.BasketID,
		ParentOrderID:  order.ParentOrderID,
		T0OrderGroupID: order.T0OrderGroupID,
		AdapterContext: context,
	}
	if err := writer.InsertFill(ctx, fill, summaryFillStreamRef(envelope, order.GatewayOrderID), sourceRef(envelope)); err != nil {
		return err
	}
	result.Fills++
	return nil
}

func summaryFillMatchedAt(order trading.Order, source string, envelope EntryEnvelope) (time.Time, string) {
	candidates := []struct {
		name  string
		value time.Time
	}{
		{name: "terminal_at", value: order.TerminalAt},
		{name: "last_updated_at", value: order.LastUpdatedAt},
		{name: "created_at", value: order.CreatedAt},
		{name: "inserted_at", value: order.InsertedAt},
		{name: "accepted_at", value: order.AcceptedAt},
		{name: "produced_at", value: envelope.ProducedAt},
	}
	if source == "order_page" {
		candidates = []struct {
			name  string
			value time.Time
		}{
			{name: "created_at", value: order.CreatedAt},
			{name: "inserted_at", value: order.InsertedAt},
			{name: "accepted_at", value: order.AcceptedAt},
			{name: "terminal_at", value: order.TerminalAt},
			{name: "last_updated_at", value: order.LastUpdatedAt},
			{name: "produced_at", value: envelope.ProducedAt},
		}
	}
	for _, candidate := range candidates {
		if !candidate.value.IsZero() {
			return candidate.value, candidate.name
		}
	}
	return time.Time{}, ""
}

func summaryFillStreamRef(envelope EntryEnvelope, gatewayOrderID string) ledger.StreamRef {
	stream := streamRef(envelope)
	if stream.ID != "" && gatewayOrderID != "" {
		stream.ID = stream.ID + ":summary:" + gatewayOrderID
	}
	return stream
}

func fillPageStreamRef(envelope EntryEnvelope, fill trading.Fill) ledger.StreamRef {
	stream := streamRef(envelope)
	if stream.ID == "" {
		return stream
	}
	suffix := firstNonEmpty(fill.FillID, fill.OrderStreamID, fill.GatewayOrderID)
	if suffix != "" {
		stream.ID = stream.ID + ":fill:" + suffix
	}
	return stream
}

func componentTransferPageStreamRef(envelope EntryEnvelope, transfer trading.ComponentTransfer) ledger.StreamRef {
	stream := streamRef(envelope)
	if stream.ID == "" {
		return stream
	}
	suffix := firstNonEmpty(transfer.FillID, transfer.OrderStreamID, transfer.ComponentSymbol, transfer.GatewayOrderID)
	if suffix != "" {
		stream.ID = stream.ID + ":transfer:" + suffix
	}
	return stream
}

func orderSummaryFilledQty(order trading.Order) int64 {
	isFilled := order.Status == trading.OrderStatusFilled || order.GatewayStatus == trading.GatewayStatusFilled
	if !isFilled {
		return 0
	}
	targetQty := firstPositiveInt(
		order.CumFilledQty,
		int64FromMap(order.AdapterContext, "dealt_vol"),
		int64FromMap(order.AdapterContext, "nDealtVol"),
	)
	if targetQty <= 0 && order.OrderQty > 0 {
		targetQty = order.OrderQty
	}
	if order.OrderQty > 0 && targetQty > order.OrderQty {
		targetQty = order.OrderQty
	}
	return targetQty
}

func existingOrderFillQty(ctx context.Context, writer LedgerWriter, accountID string, tradeDate string, gatewayOrderID string) (int64, error) {
	const limit = 500
	var total int64
	for page := 0; page < 20; page++ {
		query := trading.FillQuery{
			AccountID:      accountID,
			TradeDate:      tradeDate,
			GatewayOrderID: gatewayOrderID,
			Limit:          limit,
		}
		if page > 0 {
			query.Cursor = fmt.Sprintf("%d", page*limit)
		}
		fills, err := writer.ListFills(ctx, query)
		if err != nil {
			return 0, err
		}
		for _, fill := range fills {
			total += fill.Qty
		}
		if len(fills) < limit {
			break
		}
	}
	return total, nil
}

func orderSummaryFillPrice(order trading.Order) (float64, string) {
	if order.AvgFillPrice > 0 {
		return order.AvgFillPrice, "avg_fill_price"
	}
	if value := floatFromMap(order.AdapterContext, "avg_fill_price"); value > 0 {
		return value, "adapter_context.avg_fill_price"
	}
	if value := floatFromMap(order.AdapterContext, "avg_price"); value > 0 {
		return value, "adapter_context.avg_price"
	}
	if order.LimitPrice > 0 {
		return order.LimitPrice, "limit_price"
	}
	return 0, ""
}

func firstTime(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value
		}
	}
	return time.Time{}
}

func tradeDateFromTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.In(timeutil.Location()).Format("2006-01-02")
}

func unixMilliOrZero(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UnixMilli()
}

type orderPayload struct {
	AccountID         string         `json:"account_id"`
	ClientOrderID     string         `json:"client_order_id"`
	GatewayOrderID    string         `json:"gateway_order_id"`
	OrderID           int64          `json:"order_id"`
	OrderStreamID     string         `json:"order_stream_id"`
	CounterSessionID  string         `json:"counter_session_id"`
	Symbol            string         `json:"symbol"`
	Name              string         `json:"name"`
	Exchange          string         `json:"exchange"`
	TradeSide         string         `json:"trade_side"`
	BusinessType      string         `json:"business_type"`
	OffsetType        string         `json:"offset_type"`
	LimitPrice        float64        `json:"limit_price"`
	Price             float64        `json:"price"`
	OrderQty          int64          `json:"order_qty"`
	Qty               int64          `json:"qty"`
	SubmittedQty      int64          `json:"submitted_qty"`
	CumFilledQty      int64          `json:"cum_filled_qty"`
	LeavesQty         int64          `json:"leaves_qty"`
	CancelledQty      *int64         `json:"cancelled_qty"`
	WithdrawnQty      *int64         `json:"withdrawn_qty"`
	InvalidQty        int64          `json:"invalid_qty"`
	AvgFillPrice      float64        `json:"avg_fill_price"`
	Fee               float64        `json:"fee"`
	FeeComplete       bool           `json:"fee_complete"`
	FeeSource         string         `json:"fee_source"`
	FeeAsOf           string         `json:"fee_as_of"`
	Status            string         `json:"status"`
	GatewayStatus     string         `json:"gateway_status"`
	AdapterStatusCode int            `json:"adapter_status_code"`
	AdapterStatusName string         `json:"adapter_status_name"`
	AdapterStatus     string         `json:"adapter_status"`
	IsTerminal        bool           `json:"is_terminal"`
	RejectCode        string         `json:"reject_code"`
	RejectMessage     string         `json:"reject_message"`
	StatusMessage     string         `json:"status_message"`
	CancelReason      string         `json:"cancel_reason"`
	ShareholderID     string         `json:"shareholder_id"`
	TradeDate         string         `json:"trade_date"`
	StrategyType      string         `json:"strategy_type"`
	StrategyID        string         `json:"strategy_id"`
	BasketID          string         `json:"basket_id"`
	ParentOrderID     string         `json:"parent_order_id"`
	T0OrderGroupID    string         `json:"t0_order_group_id"`
	CreatedAt         string         `json:"created_at"`
	AcceptedAt        string         `json:"accepted_at"`
	InsertedAt        string         `json:"inserted_at"`
	LastUpdatedAt     string         `json:"last_updated_at"`
	UpdateTime        string         `json:"update_time"`
	TerminalAt        string         `json:"terminal_at"`
	AdapterContext    map[string]any `json:"adapter_context"`
}

type fillPayload struct {
	AdapterContext map[string]any `json:"adapter_context"`
	FillID         string         `json:"fill_id"`
	AccountID      string         `json:"account_id"`
	GatewayOrderID string         `json:"gateway_order_id"`
	OrderID        int64          `json:"order_id"`
	OrderStreamID  string         `json:"order_stream_id"`
	Symbol         string         `json:"symbol"`
	Name           string         `json:"name"`
	Exchange       string         `json:"exchange"`
	TradeSide      string         `json:"trade_side"`
	BusinessType   string         `json:"business_type"`
	RecordType     string         `json:"record_type"`
	IsTransfer     *bool          `json:"is_transfer"`
	StrategyType   string         `json:"strategy_type"`
	StrategyID     string         `json:"strategy_id"`
	BasketID       string         `json:"basket_id"`
	ParentOrderID  string         `json:"parent_order_id"`
	T0OrderGroupID string         `json:"t0_order_group_id"`
	Price          float64        `json:"price"`
	Qty            int64          `json:"qty"`
	Fee            float64        `json:"fee"`
	FeeComplete    bool           `json:"fee_complete"`
	FeeSource      string         `json:"fee_source"`
	FeeAsOf        string         `json:"fee_as_of"`
	TradeDate      string         `json:"trade_date"`
	MatchTimestamp int64          `json:"match_timestamp"`
	MatchedAt      string         `json:"matched_at"`
	ShareholderID  string         `json:"shareholder_id"`
}

type componentTransferPayload struct {
	fillPayload
	TransferType       string   `json:"transfer_type"`
	ComponentSymbol    string   `json:"component_symbol"`
	ComponentName      string   `json:"component_name"`
	ComponentExchange  string   `json:"component_exchange"`
	ComponentQty       int64    `json:"component_qty"`
	ComponentValue     *float64 `json:"component_value"`
	CashSubstitution   bool     `json:"cash_substitution"`
	BrokerTradeSide    string   `json:"broker_trade_side"`
	BrokerBusinessType string   `json:"broker_business_type"`
}

type assetPagePayload struct {
	Account assetPayload `json:"account"`
}

type assetPayload struct {
	AccountID      string  `json:"account_id"`
	CashAvailable  float64 `json:"cash_available"`
	CashTotal      float64 `json:"cash_total"`
	NetAsset       float64 `json:"net_asset"`
	MarketValue    float64 `json:"market_value"`
	StockValue     float64 `json:"stock_value"`
	FundValue      float64 `json:"fund_value"`
	Commission     float64 `json:"commission"`
	DayProfit      float64 `json:"day_profit"`
	PositionProfit float64 `json:"position_profit"`
	CloseProfit    float64 `json:"close_profit"`
	Credit         float64 `json:"credit"`
}

type positionPagePayload struct {
	Items []positionPayload `json:"items"`
}

type orderPagePayload struct {
	Items []orderPayload `json:"items"`
}

type fillPagePayload struct {
	Items              []fillPayload              `json:"items"`
	ComponentTransfers []componentTransferPayload `json:"component_transfers"`
}

type feePagePayload struct {
	AccountID           string            `json:"account_id"`
	TradeDate           string            `json:"trade_date"`
	ItemCount           int               `json:"item_count"`
	AccountTotalFee     float64           `json:"account_total_fee"`
	Currency            string            `json:"currency"`
	FeeComplete         bool              `json:"fee_complete"`
	FeeSource           string            `json:"fee_source"`
	FeeAsOf             string            `json:"fee_as_of"`
	AssociationComplete bool              `json:"association_complete"`
	RecordScope         string            `json:"record_scope"`
	Items               []orderFeePayload `json:"items"`
}

type orderFeePayload struct {
	FeeRecordID         string         `json:"fee_record_id"`
	RecordScope         string         `json:"record_scope"`
	AccountID           string         `json:"account_id"`
	TradeDate           string         `json:"trade_date"`
	GatewayOrderID      string         `json:"gateway_order_id"`
	OrderID             int64          `json:"order_id"`
	OrderStreamID       string         `json:"order_stream_id"`
	FillID              string         `json:"fill_id"`
	Symbol              string         `json:"symbol"`
	Exchange            string         `json:"exchange"`
	TradeSide           string         `json:"trade_side"`
	BusinessType        string         `json:"business_type"`
	OrderAmount         float64        `json:"order_amount"`
	Turnover            float64        `json:"turnover"`
	Commission          float64        `json:"commission"`
	StampTax            float64        `json:"stamp_tax"`
	TransferFee         float64        `json:"transfer_fee"`
	HandlingFee         float64        `json:"handling_fee"`
	RegulatoryFee       float64        `json:"regulatory_fee"`
	SettlementFee       float64        `json:"settlement_fee"`
	OtherFee            float64        `json:"other_fee"`
	TotalFee            *float64       `json:"total_fee"`
	Currency            string         `json:"currency"`
	FeeComplete         bool           `json:"fee_complete"`
	FeeSource           string         `json:"fee_source"`
	FeeAsOf             string         `json:"fee_as_of"`
	SettledAt           string         `json:"settled_at"`
	AssociationComplete bool           `json:"association_complete"`
	AdapterContext      map[string]any `json:"adapter_context"`
}

type positionPayload struct {
	AccountID        string  `json:"account_id"`
	Symbol           string  `json:"symbol"`
	Name             string  `json:"name"`
	Exchange         string  `json:"exchange"`
	Quantity         int64   `json:"quantity"`
	SellableQty      int64   `json:"sellable_qty"`
	InitialQty       int64   `json:"initial_qty"`
	TodayQty         int64   `json:"today_qty"`
	AvgCost          float64 `json:"avg_cost"`
	TotalCost        float64 `json:"total_cost"`
	AvgCostSource    string  `json:"avg_cost_source"`
	CostComplete     bool    `json:"cost_complete"`
	LastPrice        float64 `json:"last_price"`
	MarketValue      float64 `json:"market_value"`
	UnrealizedPnL    float64 `json:"unrealized_pnl"`
	DayUnrealizedPnL float64 `json:"day_unrealized_pnl"`
	SettledProfit    float64 `json:"settled_profit"`
	ShareholderID    string  `json:"shareholder_id"`
}

func reliablePositionMarketValue(item positionPayload) float64 {
	if item.Quantity <= 0 || item.LastPrice <= 0 {
		return 0
	}
	return float64(item.Quantity) * item.LastPrice
}

func mergeEnvelopeFields(payload *orderPayload, envelope EntryEnvelope) {
	if payload.AccountID == "" {
		payload.AccountID = envelope.Routing.AccountID
	}
	if payload.GatewayOrderID == "" {
		payload.GatewayOrderID = envelope.GatewayOrderID
	}
	if payload.OrderID == 0 {
		payload.OrderID = int64FromMap(envelope.AdapterContext, "order_id")
	}
	if payload.OrderStreamID == "" {
		payload.OrderStreamID = stringFromMap(envelope.AdapterContext, "order_stream_id")
	}
	if payload.Fee == 0 {
		payload.Fee = floatFromMap(envelope.AdapterContext, "fee")
	}
	if payload.AdapterStatusCode == 0 {
		payload.AdapterStatusCode = int(int64FromMap(envelope.AdapterContext, "order_status_code"))
	}
	if payload.AdapterStatusName == "" {
		payload.AdapterStatusName = stringFromMap(envelope.AdapterContext, "order_status_name")
	}
}

func (payload orderPayload) validateOrderEventFields() error {
	missing := make([]string, 0)
	if strings.TrimSpace(payload.AccountID) == "" {
		missing = append(missing, "account_id")
	}
	if strings.TrimSpace(payload.GatewayOrderID) == "" {
		missing = append(missing, "gateway_order_id")
	}
	if len(missing) > 0 {
		return fmt.Errorf("order.event payload incomplete for ledger write: missing %s", strings.Join(missing, ", "))
	}
	return nil
}

func (payload orderPayload) validateOrderPageFields() error {
	if err := payload.validateOrderEventFields(); err != nil {
		return errors.New(strings.NewReplacer("order.event", "order_page").Replace(err.Error()))
	}
	missing := make([]string, 0)
	if strings.TrimSpace(payload.Symbol) == "" {
		missing = append(missing, "symbol")
	}
	if strings.TrimSpace(payload.Exchange) == "" {
		missing = append(missing, "exchange")
	}
	if strings.TrimSpace(payload.TradeSide) == "" {
		missing = append(missing, "trade_side")
	}
	if strings.TrimSpace(payload.BusinessType) == "" {
		missing = append(missing, "business_type")
	}
	if firstPositive(payload.LimitPrice, payload.Price) <= 0 {
		missing = append(missing, "limit_price")
	}
	if firstPositiveInt(payload.OrderQty, payload.Qty) <= 0 {
		missing = append(missing, "order_qty")
	}
	if len(missing) > 0 {
		return fmt.Errorf("order_page payload incomplete for ledger write: missing %s", strings.Join(missing, ", "))
	}
	return nil
}

func (payload orderPayload) completeOrderLedgerFields() bool {
	if strings.TrimSpace(payload.Symbol) == "" {
		return false
	}
	if strings.TrimSpace(payload.Exchange) == "" {
		return false
	}
	if strings.TrimSpace(payload.TradeSide) == "" {
		return false
	}
	if strings.TrimSpace(payload.BusinessType) == "" {
		return false
	}
	if firstPositive(payload.LimitPrice, payload.Price) <= 0 {
		return false
	}
	if firstPositiveInt(payload.OrderQty, payload.Qty) <= 0 {
		return false
	}
	return true
}

func (payload orderPayload) toOrder(envelope EntryEnvelope) (trading.Order, error) {
	limitPrice := firstPositive(payload.LimitPrice, payload.Price)
	orderQty := firstPositiveInt(payload.OrderQty, payload.Qty)
	var cancelled int64
	if payload.CancelledQty != nil {
		cancelled = *payload.CancelledQty
	}
	// Huaxin reports withdrawn_qty on both query rows and real-time
	// notifications. An explicit zero is not an absent field.
	if envelope.Routing.BrokerID == "huaxin" && payload.WithdrawnQty != nil {
		n := *payload.WithdrawnQty
		if n < 0 || orderQty > 0 && n > orderQty || payload.CancelledQty != nil && n != cancelled {
			return trading.Order{}, errors.New("invalid or conflicting Huaxin withdrawn_qty")
		}
		cancelled = n
	}
	gatewayStatus, gatewayStatusContext := normalizePartialFillGatewayStatus(payload, orderQty, cancelled)
	status, gatewayStatus, inferredTerminal := trading.NormalizeOrderExecutionState(
		trading.OrderStatus(strings.TrimSpace(payload.Status)),
		gatewayStatus,
		orderQty,
		payload.CumFilledQty,
		payload.LeavesQty,
	)
	cumFilledQty := payload.CumFilledQty
	leavesQty := payload.LeavesQty
	if status == trading.OrderStatusFilled {
		cumFilledQty = orderQty
		leavesQty = 0
	}
	isTerminal := inferredTerminal || status.Terminal() || gatewayStatus.Terminal()
	adapterStatusName := firstNonEmpty(payload.AdapterStatusName, payload.AdapterStatus)
	rejectCode, rejectMessage := orderPayloadRejectInfo(envelope, payload, status, gatewayStatus)
	adapterContext := withOrderPayloadContext(orderDebugContext(envelope, rejectCode, rejectMessage), payload)
	adapterContext = mergeContextMaps(adapterContext, gatewayStatusContext)
	counterSessionID := firstNonEmpty(payload.CounterSessionID, stringFromMap(payload.AdapterContext, "counter_session_id"), stringFromMap(envelope.AdapterContext, "counter_session_id"))
	adapterContext = mergeContextMaps(adapterContext, stringContext("counter_session_id", counterSessionID))
	tradeDate, tradeDateContext, err := guardedOrderTradeDate(payload, envelope)
	if err != nil {
		return trading.Order{}, err
	}
	adapterContext = mergeContextMaps(adapterContext, tradeDateContext)
	return trading.Order{
		AccountID:         payload.AccountID,
		ClientOrderID:     payload.ClientOrderID,
		GatewayOrderID:    payload.GatewayOrderID,
		OrderID:           payload.OrderID,
		OrderStreamID:     payload.OrderStreamID,
		CounterSessionID:  counterSessionID,
		Symbol:            payload.Symbol,
		Name:              payload.Name,
		Exchange:          trading.Exchange(payload.Exchange),
		TradeSide:         trading.TradeSide(payload.TradeSide),
		BusinessType:      trading.BusinessType(payload.BusinessType),
		OffsetType:        trading.OffsetType(payload.OffsetType),
		LimitPrice:        limitPrice,
		OrderQty:          orderQty,
		SubmittedQty:      payload.SubmittedQty,
		CumFilledQty:      cumFilledQty,
		LeavesQty:         leavesQty,
		CancelledQty:      cancelled,
		InvalidQty:        payload.InvalidQty,
		AvgFillPrice:      payload.AvgFillPrice,
		Fee:               payload.Fee,
		Status:            status,
		GatewayStatus:     gatewayStatus,
		AdapterStatusCode: payload.AdapterStatusCode,
		AdapterStatusName: adapterStatusName,
		IsTerminal:        isTerminal,
		RejectCode:        trading.ErrorCode(rejectCode),
		RejectMessage:     rejectMessage,
		OriginMessageID:   envelope.OriginMessageID,
		RequestID:         envelope.RequestID,
		IdempotencyKey:    orderIdempotencyKey(envelope),
		ShareholderID:     payload.ShareholderID,
		TradeDate:         tradeDate,
		StrategyType:      payload.StrategyType,
		StrategyID:        payload.StrategyID,
		BasketID:          payload.BasketID,
		ParentOrderID:     payload.ParentOrderID,
		T0OrderGroupID:    payload.T0OrderGroupID,
		CreatedAt:         parseTime(payload.CreatedAt),
		AcceptedAt:        parseTime(payload.AcceptedAt),
		InsertedAt:        parseTime(payload.InsertedAt),
		LastUpdatedAt:     parseTime(firstNonEmpty(payload.LastUpdatedAt, payload.UpdateTime)),
		TerminalAt:        parseTime(payload.TerminalAt),
		AdapterContext:    adapterContext,
	}, nil
}

func normalizePartialFillGatewayStatus(payload orderPayload, orderQty, cancelled int64) (trading.GatewayStatus, map[string]any) {
	reported := strings.ToLower(strings.TrimSpace(payload.GatewayStatus))
	reportedStatus := strings.ToLower(strings.TrimSpace(payload.Status))
	quantitiesClose := payload.CumFilledQty+payload.LeavesQty+cancelled+payload.InvalidQty == orderQty
	if reported != string(trading.OrderStatusPartiallyFilled) ||
		(reportedStatus != "" && reportedStatus != string(trading.OrderStatusPartiallyFilled) && reportedStatus != string(trading.OrderStatusWorking)) ||
		payload.IsTerminal ||
		orderQty <= 0 ||
		payload.CumFilledQty <= 0 ||
		payload.CumFilledQty >= orderQty ||
		payload.LeavesQty <= 0 ||
		cancelled < 0 ||
		payload.InvalidQty < 0 ||
		!quantitiesClose {
		return trading.GatewayStatus(strings.TrimSpace(payload.GatewayStatus)), nil
	}
	return trading.GatewayStatusWorking, map[string]any{
		"relay_gateway_status_normalized_from": reported,
		"relay_gateway_status_normalization":   "partial_fill_to_working",
	}
}

func hasGatewayStatusNormalization(context map[string]any) bool {
	return stringFromMap(context, "relay_gateway_status_normalization") == "partial_fill_to_working"
}

func guardedOrderTradeDate(payload orderPayload, envelope EntryEnvelope) (string, map[string]any, error) {
	reported := strings.TrimSpace(payload.TradeDate)
	if envelope.huaxinTestAccount(envelope.Routing.AccountID) {
		return envelope.huaxinTradeDate(payload.AccountID, payload.GatewayOrderID, reported, payload.AdapterContext)
	}
	if reported == "" {
		return reported, nil, nil
	}
	reportedDay, err := parseCompactTradeDate(reported)
	if err != nil {
		return reported, nil, nil
	}
	reference := firstNonZeroTime(
		parseTime(payload.CreatedAt),
		parseTime(payload.InsertedAt),
		parseTime(payload.AcceptedAt),
		parseTime(firstNonEmpty(payload.LastUpdatedAt, payload.UpdateTime)),
		parseTime(payload.TerminalAt),
		envelope.ProducedAt,
	)
	if reference.IsZero() {
		return reported, nil, nil
	}
	referenceDay, _ := time.ParseInLocation("2006-01-02", reference.In(timeutil.Location()).Format("2006-01-02"), timeutil.Location())
	if math.Abs(reportedDay.Sub(referenceDay).Hours()) <= 7*24 {
		return reported, nil, nil
	}
	return referenceDay.Format("2006-01-02"), map[string]any{
		"relay_reported_trade_date":     reported,
		"relay_trade_date_normalized":   true,
		"relay_trade_date_source":       "order_timestamp_guard",
		"relay_trade_date_reference_at": reference.In(timeutil.Location()).Format(time.RFC3339Nano),
	}, nil
}

func parseCompactTradeDate(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if parsed, err := time.ParseInLocation(layout, value, timeutil.Location()); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid trade date %q", value)
}

func (payload fillPayload) validate() error {
	missing := make([]string, 0)
	if strings.TrimSpace(payload.AccountID) == "" {
		missing = append(missing, "account_id")
	}
	if strings.TrimSpace(payload.GatewayOrderID) == "" {
		missing = append(missing, "gateway_order_id")
	}
	if strings.TrimSpace(payload.Symbol) == "" {
		missing = append(missing, "symbol")
	}
	if strings.TrimSpace(payload.Exchange) == "" {
		missing = append(missing, "exchange")
	}
	if strings.TrimSpace(payload.TradeSide) == "" {
		missing = append(missing, "trade_side")
	}
	if recordType := strings.TrimSpace(payload.RecordType); recordType != "" && recordType != "trade_fill" {
		missing = append(missing, "record_type=trade_fill")
	}
	if payload.IsTransfer != nil && *payload.IsTransfer {
		missing = append(missing, "is_transfer=false")
	}
	if strings.TrimSpace(payload.BusinessType) == string(trading.BusinessTypeETF) &&
		(strings.TrimSpace(payload.TradeSide) == string(trading.TradeSidePurchase) ||
			strings.TrimSpace(payload.TradeSide) == string(trading.TradeSideRedemption)) {
		missing = append(missing, "ordinary trade_side")
	}
	if payload.Price <= 0 {
		missing = append(missing, "price")
	}
	if payload.Qty <= 0 {
		missing = append(missing, "qty")
	}
	if len(missing) > 0 {
		return fmt.Errorf("fill.event payload incomplete for ledger write: missing %s", strings.Join(missing, ", "))
	}
	return nil
}

func (payload componentTransferPayload) validate() error {
	missing := make([]string, 0)
	if strings.TrimSpace(payload.AccountID) == "" {
		missing = append(missing, "account_id")
	}
	if strings.TrimSpace(payload.GatewayOrderID) == "" {
		missing = append(missing, "gateway_order_id")
	}
	if strings.TrimSpace(payload.Symbol) == "" {
		missing = append(missing, "symbol")
	}
	if strings.TrimSpace(payload.Exchange) == "" {
		missing = append(missing, "exchange")
	}
	if strings.TrimSpace(payload.TradeSide) == "" {
		missing = append(missing, "trade_side")
	}
	if payload.Qty <= 0 {
		missing = append(missing, "qty")
	}
	if strings.TrimSpace(payload.BusinessType) != string(trading.BusinessTypeETF) {
		missing = append(missing, "business_type=E")
	}
	if strings.TrimSpace(payload.RecordType) != "etf_component_transfer" {
		missing = append(missing, "record_type=etf_component_transfer")
	}
	if payload.IsTransfer == nil || !*payload.IsTransfer {
		missing = append(missing, "is_transfer=true")
	}
	isETFOrderTransfer := strings.TrimSpace(payload.BusinessType) == string(trading.BusinessTypeETF) &&
		(strings.TrimSpace(payload.TradeSide) == string(trading.TradeSidePurchase) ||
			strings.TrimSpace(payload.TradeSide) == string(trading.TradeSideRedemption))
	if payload.Price > 0 && !isETFOrderTransfer {
		missing = append(missing, "transfer classification")
	}
	if len(missing) > 0 {
		return fmt.Errorf("transfer.event payload incomplete for ledger write: missing %s", strings.Join(missing, ", "))
	}
	return nil
}

func accountFromEnvelope(envelope EntryEnvelope, accountID string) trading.Account {
	brokerID := firstNonEmpty(envelope.Routing.BrokerID, "unknown")
	return trading.Account{
		AccountID:      accountID,
		BrokerID:       brokerID,
		Status:         trading.AccountStatusEnabled,
		Enabled:        true,
		TradingEnabled: false,
		Simulated:      false,
		Tags: map[string]string{
			"source":     "redis-stream",
			"env":        envelope.Routing.Env,
			"gateway_id": envelope.Routing.GatewayID,
		},
		UpdatedAt: time.Now().UTC(),
	}
}

func streamRef(envelope EntryEnvelope) ledger.StreamRef {
	return ledger.StreamRef{Key: envelope.Stream, ID: envelope.StreamID}
}

func sourceRef(envelope EntryEnvelope) ledger.SourceRef {
	return ledger.SourceRef{
		OriginMessageID: envelope.OriginMessageID,
		RequestID:       envelope.RequestID,
		CorrelationID:   firstNonEmpty(envelope.CorrelationID, envelope.RequestCorrelationID),
		IdempotencyKey:  envelope.IdempotencyKey,
	}
}

func orderIdempotencyKey(envelope EntryEnvelope) string {
	action := strings.ToLower(strings.TrimSpace(envelope.Action))
	if strings.HasSuffix(action, ".query") {
		return ""
	}
	return strings.TrimSpace(envelope.IdempotencyKey)
}

func outputRoles(roles []string) []string {
	if len(roles) == 0 {
		return []string{SuffixReply, SuffixEvent}
	}
	normalized := make([]string, 0, len(roles))
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role != "" {
			normalized = append(normalized, role)
		}
	}
	return normalized
}

func streamNameForRole(streams Streams, role string) string {
	switch role {
	case SuffixReply:
		return streams.Reply
	case SuffixEvent:
		return streams.Event
	case SuffixHB:
		return streams.HB
	case SuffixDLQ:
		return streams.DLQ
	default:
		return ""
	}
}

func roleFromStream(stream string) string {
	if idx := strings.LastIndex(stream, ":"); idx >= 0 && idx+1 < len(stream) {
		return stream[idx+1:]
	}
	return ""
}

func directionFromRole(role string) string {
	switch role {
	case SuffixCmdTrade, SuffixCmdQuery:
		return "in"
	default:
		return "out"
	}
}

func gatewayOrderIDFromPayload(raw json.RawMessage) string {
	var payload struct {
		GatewayOrderID string `json:"gateway_order_id"`
	}
	_ = json.Unmarshal(raw, &payload)
	return payload.GatewayOrderID
}

func firstPositive(values ...float64) float64 {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func firstPositiveInt(values ...int64) int64 {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func orderPayloadRejectInfo(envelope EntryEnvelope, payload orderPayload, status trading.OrderStatus, gatewayStatus trading.GatewayStatus) (string, string) {
	code, message := orderErrorInfo(envelope)
	code = firstNonEmpty(payload.RejectCode, code)
	isRejected := status == trading.OrderStatusRejected ||
		gatewayStatus == trading.GatewayStatusRejected ||
		envelope.Status == string(trading.ReplyStatusRejected) ||
		envelope.Status == string(trading.ReplyStatusFailed) ||
		payload.RejectMessage != "" ||
		payload.RejectCode != "" ||
		stringFromMap(envelope.AdapterContext, "error_text") != ""
	if isRejected {
		message = firstNonEmpty(
			payload.RejectMessage,
			payload.StatusMessage,
			payload.CancelReason,
			stringFromMap(payload.AdapterContext, "error_text"),
			stringFromMap(payload.AdapterContext, "broker_status_text"),
			message,
		)
	}
	if message == "" {
		if isRejected {
			return code, ""
		}
		return "", ""
	}
	if isRejected {
		return code, message
	}
	return "", ""
}

func normalizeAccountIDFromRouting(accountID *string, envelope EntryEnvelope) string {
	if accountID == nil {
		return ""
	}
	payloadAccountID := strings.TrimSpace(*accountID)
	routingAccountID := strings.TrimSpace(envelope.Routing.AccountID)
	if payloadAccountID == "" {
		*accountID = routingAccountID
		return ""
	}
	if routingAccountID == "" || payloadAccountID == routingAccountID {
		*accountID = payloadAccountID
		return ""
	}
	if payloadAccountID == envelope.nativeAccountID || strings.HasPrefix(payloadAccountID, routingAccountID) || strings.HasPrefix(routingAccountID, payloadAccountID) {
		*accountID = routingAccountID
		return payloadAccountID
	}
	*accountID = payloadAccountID
	return ""
}

func withRawAccountID(context map[string]any, rawAccountID string) map[string]any {
	if rawAccountID == "" {
		return context
	}
	out := make(map[string]any, len(context)+1)
	for key, value := range context {
		out[key] = value
	}
	out["relay_raw_account_id"] = rawAccountID
	return out
}

func withRawGatewayOrderID(context map[string]any, rawGatewayOrderID string) map[string]any {
	if rawGatewayOrderID == "" {
		return context
	}
	out := make(map[string]any, len(context)+1)
	for key, value := range context {
		out[key] = value
	}
	out["relay_raw_gateway_order_id"] = rawGatewayOrderID
	return out
}

func withFillPayloadContext(context map[string]any, payload fillPayload) map[string]any {
	extra := make(map[string]any, 11)
	if businessType := strings.TrimSpace(payload.BusinessType); businessType != "" {
		extra["business_type"] = businessType
	}
	if recordType := strings.TrimSpace(payload.RecordType); recordType != "" {
		extra["record_type"] = recordType
	}
	if payload.IsTransfer != nil {
		extra["is_transfer"] = *payload.IsTransfer
	}
	if strategyType := strings.TrimSpace(payload.StrategyType); strategyType != "" {
		extra["strategy_type"] = strategyType
	}
	if strategyID := strings.TrimSpace(payload.StrategyID); strategyID != "" {
		extra["strategy_id"] = strategyID
	}
	if basketID := strings.TrimSpace(payload.BasketID); basketID != "" {
		extra["basket_id"] = basketID
	}
	if parentOrderID := strings.TrimSpace(payload.ParentOrderID); parentOrderID != "" {
		extra["parent_order_id"] = parentOrderID
	}
	if t0OrderGroupID := strings.TrimSpace(payload.T0OrderGroupID); t0OrderGroupID != "" {
		extra["t0_order_group_id"] = t0OrderGroupID
	}
	extra["fee_complete"] = payload.FeeComplete
	if feeSource := strings.TrimSpace(payload.FeeSource); feeSource != "" {
		extra["fee_source"] = feeSource
	}
	if feeAsOf := strings.TrimSpace(payload.FeeAsOf); feeAsOf != "" {
		extra["fee_as_of"] = feeAsOf
	}
	if len(extra) == 0 {
		return context
	}
	out := make(map[string]any, len(context)+len(extra))
	for key, value := range context {
		out[key] = value
	}
	for key, value := range extra {
		if _, exists := out[key]; !exists {
			out[key] = value
		}
	}
	return out
}

func withOrderPayloadContext(context map[string]any, payload orderPayload) map[string]any {
	context = mergeContextMaps(context, payload.AdapterContext)
	extra := map[string]any{"reported_fee_complete": payload.FeeComplete}
	if statusMessage := strings.TrimSpace(payload.StatusMessage); statusMessage != "" {
		extra["status_message"] = statusMessage
	}
	if cancelReason := strings.TrimSpace(payload.CancelReason); cancelReason != "" {
		extra["cancel_reason"] = cancelReason
	}
	if feeSource := strings.TrimSpace(payload.FeeSource); feeSource != "" {
		extra["reported_fee_source"] = feeSource
	}
	if feeAsOf := strings.TrimSpace(payload.FeeAsOf); feeAsOf != "" {
		extra["reported_fee_as_of"] = feeAsOf
	}
	return mergeContextMaps(context, extra)
}

func mergeContextMaps(base map[string]any, extra map[string]any) map[string]any {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make(map[string]any, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func stringContext(key, value string) map[string]any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return map[string]any{key: value}
}

func structToMap(value any) map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil
	}
	return result
}

// normalizeLegacyBasketGatewayOrderID preserves one-time repair behavior for
// archived pre-v1.1 etfarb IDs. OC v1.1 stable IDs are always treated as opaque.
func normalizeLegacyBasketGatewayOrderID(gatewayOrderID *string, orderStreamID string) string {
	if gatewayOrderID == nil {
		return ""
	}
	raw := strings.TrimSpace(*gatewayOrderID)
	orderStreamID = strings.TrimSpace(orderStreamID)
	if raw == "" || orderStreamID == "" {
		return ""
	}
	if !strings.HasPrefix(raw, "etfarb#") || strings.Contains(raw, orderStreamID) {
		return ""
	}
	*gatewayOrderID = raw + "#" + orderStreamID
	return raw
}

func orderErrorInfo(envelope EntryEnvelope) (string, string) {
	var payload map[string]any
	_ = json.Unmarshal(envelope.Payload, &payload)
	code := firstNonEmpty(
		stringFromMap(payload, "reject_code"),
		stringFromMap(payload, "error_code"),
		stringFromMap(payload, "err_code"),
		stringFromMap(payload, "code"),
		envelope.Code,
	)
	message := firstNonEmpty(
		stringFromMap(payload, "reject_message"),
		stringFromMap(payload, "error_message"),
		stringFromMap(payload, "error_msg"),
		stringFromMap(payload, "err_msg"),
		stringFromMap(payload, "error_text"),
		stringFromMap(payload, "status_msg"),
		stringFromMap(payload, "status_message"),
		stringFromMap(payload, "message"),
		stringFromMap(envelope.AdapterContext, "error_message"),
		stringFromMap(envelope.AdapterContext, "error_msg"),
		stringFromMap(envelope.AdapterContext, "err_msg"),
		stringFromMap(envelope.AdapterContext, "error_text"),
		stringFromMap(envelope.AdapterContext, "status_msg"),
		stringFromMap(envelope.AdapterContext, "status_message"),
		stringFromMap(envelope.AdapterContext, "broker_status_text"),
		envelope.Message,
	)
	return code, message
}

func orderDebugContext(envelope EntryEnvelope, rejectCode string, rejectMessage string) map[string]any {
	context := make(map[string]any, len(envelope.AdapterContext)+6)
	for key, value := range envelope.AdapterContext {
		context[key] = value
	}
	if envelope.Code != "" {
		context["relay_reply_code"] = envelope.Code
	}
	if envelope.Message != "" {
		context["relay_reply_message"] = envelope.Message
	}
	if envelope.Status != "" {
		context["relay_reply_status"] = envelope.Status
	}
	if rejectCode != "" {
		context["relay_error_code"] = rejectCode
	}
	if rejectMessage != "" {
		context["relay_error_message"] = rejectMessage
	}
	if len(context) == 0 {
		return nil
	}
	return context
}

func stringFromMap(values map[string]any, key string) string {
	if values == nil {
		return ""
	}
	switch value := values[key].(type) {
	case string:
		return value
	case json.Number:
		return value.String()
	default:
		return ""
	}
}

func floatFromMap(values map[string]any, key string) float64 {
	if values == nil {
		return 0
	}
	switch value := values[key].(type) {
	case float64:
		return value
	case float32:
		return float64(value)
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case json.Number:
		f, _ := value.Float64()
		return f
	default:
		return 0
	}
}

func int64FromMap(values map[string]any, key string) int64 {
	if values == nil {
		return 0
	}
	switch value := values[key].(type) {
	case float64:
		return int64(value)
	case int:
		return int64(value)
	case int64:
		return value
	case json.Number:
		i, _ := value.Int64()
		return i
	default:
		return 0
	}
}

func (result *LedgerProcessResult) add(other LedgerProcessResult) {
	result.Seen += other.Seen
	result.Archived += other.Archived
	result.Accounts += other.Accounts
	result.Orders += other.Orders
	result.OrderEvents += other.OrderEvents
	result.CancelAttempts += other.CancelAttempts
	result.CancelFailures += other.CancelFailures
	result.Fills += other.Fills
	result.Transfers += other.Transfers
	result.Fees += other.Fees
	result.Assets += other.Assets
	result.Positions += other.Positions
	result.StalePositions += other.StalePositions
	result.positionRefresh = result.positionRefresh || other.positionRefresh
	result.Replies += other.Replies
	result.Skipped += other.Skipped
	result.ParseErrors += other.ParseErrors
	result.LedgerErrors += other.LedgerErrors
	result.Unsupported += other.Unsupported
	result.DeadLetters += other.DeadLetters
	result.DataQualityDLQ += other.DataQualityDLQ
	result.GatewayStatusNormalized += other.GatewayStatusNormalized
	remainingReasons := maxLedgerSkipReasons - len(result.SkipReasons)
	if remainingReasons > len(other.SkipReasons) {
		remainingReasons = len(other.SkipReasons)
	}
	if remainingReasons > 0 {
		result.SkipReasons = append(result.SkipReasons, other.SkipReasons[:remainingReasons]...)
	}
	if other.LastStreamID != "" {
		result.LastStreamID = other.LastStreamID
	}
	if other.LastMessageID != "" {
		result.LastMessageID = other.LastMessageID
	}
	if other.LastEventType != "" {
		result.LastEventType = other.LastEventType
	}
	if other.LastAction != "" {
		result.LastAction = other.LastAction
	}
	if other.LastAccountID != "" {
		result.LastAccountID = other.LastAccountID
	}
	for _, accountID := range other.AccountIDs {
		result.noteAccount(accountID)
	}
	if other.LastGatewayOID != "" {
		result.LastGatewayOID = other.LastGatewayOID
	}
	if other.LastCancelAttempt != nil {
		attempt := *other.LastCancelAttempt
		result.LastCancelAttempt = &attempt
	}
	result.CancelFailureItems = append(result.CancelFailureItems, other.CancelFailureItems...)
}

func (result *LedgerProcessResult) noteAccount(accountID string) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	for _, existing := range result.AccountIDs {
		if existing == accountID {
			return
		}
	}
	result.AccountIDs = append(result.AccountIDs, accountID)
}

var _ LedgerWriter = (*ledger.Repository)(nil)
