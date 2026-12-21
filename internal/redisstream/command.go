package redisstream

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/timeutil"
)

const (
	ActionOrderSubmit      = "order.submit"
	ActionOrderBatchSubmit = "order.batch.submit"
	ActionOrderCancel      = "order.cancel"
	ActionAccountAsset     = "account.asset.query"
	ActionAccountPositions = "account.positions.query"
	ActionOrderList        = "order.list.query"
	ActionFillList         = "fill.list.query"
	ActionFeeList          = "fee.list.query"
)

type CommandEnvelope struct {
	Protocol       string `json:"protocol,omitempty"`
	MessageType    string `json:"message_type"`
	MessageID      string `json:"message_id"`
	RequestID      string `json:"request_id,omitempty"`
	CorrelationID  string `json:"correlation_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	Action         string `json:"action"`
	Payload        any    `json:"payload"`
	SentAt         string `json:"sent_at,omitempty"`
}

type CommandPublishResult struct {
	StreamKey string `json:"stream_key"`
	StreamID  string `json:"stream_id"`
	BodyBytes int    `json:"body_bytes"`
}

type RedisCommandPublisher struct {
	client     *redis.Client
	onceClient *redis.Client
	guard      ConnectionGuard
}

func NewRedisCommandPublisher(client *redis.Client) *RedisCommandPublisher {
	p := &RedisCommandPublisher{client: client}
	if client != nil {
		opts := *client.Options()
		opts.MaxRetries = -1
		// The source client's processor already owns its connection-pool handlers.
		opts.PushNotificationProcessor = nil
		p.onceClient = redis.NewClient(&opts)
	}
	return p
}

// PublishCommandBodyOnce sends the registered original bytes. A lost response
// is unknown: neither the Redis client nor this method retries XADD.
func (publisher *RedisCommandPublisher) PublishCommandBodyOnce(ctx context.Context, streamKey string, body []byte) (CommandPublishResult, error) {
	if publisher == nil || publisher.onceClient == nil {
		return CommandPublishResult{}, fmt.Errorf("single-attempt publisher unavailable")
	}
	return publisher.publishBody(ctx, publisher.onceClient, streamKey, body)
}

func (publisher *RedisCommandPublisher) publishBody(ctx context.Context, client *redis.Client, streamKey string, body []byte) (CommandPublishResult, error) {
	var dest redis.Cmdable = client
	if publisher.guard != nil {
		conn := client.Conn()
		defer conn.Close()
		if err := publisher.guard(ctx, conn); err != nil {
			return CommandPublishResult{}, err
		}
		dest = conn
	}
	id, err := dest.XAdd(ctx, &redis.XAddArgs{Stream: streamKey, Values: map[string]any{"body": string(body)}}).Result()
	if err != nil {
		return CommandPublishResult{}, err
	}
	return CommandPublishResult{StreamKey: streamKey, StreamID: id, BodyBytes: len(body)}, nil
}

func OpenRedisCommandPublisher(cfg config.RedisConfig) (*RedisCommandPublisher, error) {
	return openRedisCommandPublisher(cfg, false)
}

// Profile queries, like registered trades, must not retry an ambiguous XADD.
func OpenProfileCommandPublisher(cfg config.RedisConfig, guard ConnectionGuard) (*RedisCommandPublisher, error) {
	if guard == nil {
		return nil, fmt.Errorf("profile connection guard required")
	}
	p, err := openRedisCommandPublisher(cfg, true)
	if err != nil {
		return nil, err
	}
	p.guard = guard
	return p, nil
}

func openRedisCommandPublisher(cfg config.RedisConfig, singleAttempt bool) (*RedisCommandPublisher, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, fmt.Errorf("redis.url is required")
	}
	options, err := redis.ParseURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	if singleAttempt {
		options.MaxRetries = -1
	}
	return NewRedisCommandPublisher(redis.NewClient(options)), nil
}

// NewAccountQuery keeps the action, payload and request identity identical
// across the general publisher and the single-account receipt worker.
func NewAccountQuery(kind, account, messageID, request, tradeDate string, at time.Time) CommandEnvelope {
	var action string
	switch kind {
	case "asset":
		action = ActionAccountAsset
	case "positions":
		action = ActionAccountPositions
	case "orders":
		action = ActionOrderList
	case "fills":
		action = ActionFillList
	case "fees":
		action = ActionFeeList
	default:
		return CommandEnvelope{}
	}
	payload := map[string]string{"account_id": account}
	if tradeDate != "" {
		payload["trade_date"] = tradeDate
	}
	key := kind + ":query:" + account + ":" + request
	return NewCommandEnvelope(action, messageID, request, request, key, payload, at)
}

func NewCommandEnvelope(action, messageID, requestID, correlationID, idempotencyKey string, payload any, sentAt time.Time) CommandEnvelope {
	if sentAt.IsZero() {
		sentAt = timeutil.Now()
	}
	sentAt = timeutil.InBusinessLocation(sentAt)
	return CommandEnvelope{
		Protocol:       Protocol,
		MessageType:    "command",
		MessageID:      messageID,
		RequestID:      requestID,
		CorrelationID:  correlationID,
		IdempotencyKey: idempotencyKey,
		Action:         action,
		Payload:        payload,
		SentAt:         timeutil.FormatRFC3339Nano(sentAt),
	}
}

func (publisher *RedisCommandPublisher) PublishCommand(ctx context.Context, streamKey string, envelope CommandEnvelope) (CommandPublishResult, error) {
	if publisher == nil || publisher.client == nil {
		return CommandPublishResult{}, fmt.Errorf("redis command publisher is nil")
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return CommandPublishResult{}, fmt.Errorf("marshal redis command: %w", err)
	}
	return publisher.publishBody(ctx, publisher.client, streamKey, body)
}

func (publisher *RedisCommandPublisher) Close() error {
	if publisher == nil || publisher.client == nil {
		return nil
	}
	var onceErr error
	if publisher.onceClient != nil {
		onceErr = publisher.onceClient.Close()
	}
	err := publisher.client.Close()
	if err != nil {
		return err
	}
	return onceErr
}

func (publisher *RedisCommandPublisher) Ping(ctx context.Context) error {
	if publisher == nil || publisher.client == nil {
		return fmt.Errorf("redis command publisher is nil")
	}
	if publisher.guard != nil {
		conn := publisher.client.Conn()
		defer conn.Close()
		return publisher.guard(ctx, conn)
	}
	return publisher.client.Ping(ctx).Err()
}

func CommandStreamForAction(streams Streams, action string) (string, error) {
	switch action {
	case ActionOrderSubmit, ActionOrderBatchSubmit, ActionOrderCancel:
		return streams.CmdTrade, nil
	case ActionAccountAsset, ActionAccountPositions, ActionOrderList, ActionFillList, ActionFeeList:
		return streams.CmdQuery, nil
	default:
		return "", fmt.Errorf("unsupported redis command action %q", action)
	}
}
