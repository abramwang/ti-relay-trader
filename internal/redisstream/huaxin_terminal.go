package redisstream

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// HuaxinTerminalState is an observation, not an execution credential. The
// actual publishing connection has to repeat these checks inside WATCH.
type HuaxinTerminalState struct {
	Session                        string    `json:"session"`
	Generation                     int64     `json:"connection_generation,omitempty"`
	TradeDate                      string    `json:"trade_date,omitempty"`
	CredentialVersion              int64     `json:"credential_version,omitempty"`
	At                             time.Time `json:"at"`
	Heartbeat                      string    `json:"heartbeat,omitempty"`
	OrderSnapshotReady             *bool     `json:"order_snapshot_ready,omitempty"`
	Broker                         bool      `json:"broker"`
	Submit                         bool      `json:"submit"`
	Cancel                         bool      `json:"cancel"`
	hbKey, hbID, hbDigest, binding string
}

// MatchesHeartbeatCheckpoint compares only this observation. A different
// entry may simply be newer; this does not attest the reply/event streams.
func (s HuaxinTerminalState) MatchesHeartbeatCheckpoint(cp ledger.StreamCheckpoint) bool {
	return s.hbKey != "" && s.hbID != "" && s.binding != "" && s.hbDigest != "" &&
		cp.Role == SuffixHB && cp.StreamKey == s.hbKey && cp.LastStreamID == s.hbID &&
		cp.Metadata["profile_binding_sha256"] == s.binding && cp.Metadata["profile_body_sha256"] == s.hbDigest
}

// Both Huaxin simulators publish the login TradingDay in R3. It can be
// the previous trading day or years away from the heartbeat timestamp.
func huaxinCounterDate(body string) string {
	var msg struct {
		Date    string `json:"trade_date"`
		Payload struct {
			Date string `json:"trade_date"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(body), &msg) != nil || msg.Date == "" || msg.Date != msg.Payload.Date {
		return ""
	}
	d, err := time.Parse("20060102", msg.Date)
	if err != nil || d.Year() == 0 {
		return ""
	}
	return d.Format(time.DateOnly)
}

// CheckHuaxinReceiver proves the receiver is attached to this source even
// when the broker is scheduled offline. It does not require a live heartbeat.
func CheckHuaxinReceiver(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) error {
	_, err := checkHuaxinSource(ctx, conn, cfg, account, verify)
	return err
}

func checkHuaxinSource(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) (int, error) {
	a, ok := testReceiptAccount(cfg, account)
	opts, err := redis.ParseURL(cfg.Redis.URL)
	if !ok || a.GatewayID != account || conn == nil || verify == nil || err != nil {
		return 0, ledger.ErrLedgerCaptureBinding
	}
	proof, err := readProfileProof(ctx, conn, cfg, profileBinding(cfg, opts.DB, ""))
	if err != nil || verify(ctx, proof) != nil {
		return 0, errors.New("仿真收件器与 Redis 来源未核实")
	}
	return opts.DB, nil
}

func InspectHuaxinTerminal(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) (HuaxinTerminalState, error) {
	state, _, err := inspectHuaxinHeartbeat(ctx, conn, cfg, account, verify, false)
	return state, err
}

// InspectHuaxinGateway exposes the OC facts, not the operator's effective
// submit/cancel permissions. Use the same heartbeat and identity checks as
// the terminal and the same readiness evaluation as other securities profiles.
func InspectHuaxinGateway(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) (GatewayRuntimeStatus, error) {
	_, g, err := inspectHuaxinGateway(ctx, conn, cfg, account, verify, false)
	return g, err
}

// The sender and the receipt worker have separate configurations. Only
// evaluate the trading account after the caller verified its sender binding.
func InspectHuaxinOrderGateway(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) (HuaxinTerminalState, GatewayRuntimeStatus, error) {
	return inspectHuaxinGateway(ctx, conn, cfg, account, verify, true)
}

func inspectHuaxinGateway(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error, trading bool) (HuaxinTerminalState, GatewayRuntimeStatus, error) {
	state, hb, err := inspectHuaxinHeartbeat(ctx, conn, cfg, account, verify, false)
	return evaluateHuaxinGateway(cfg, trading, state, hb, err)
}

// InspectHuaxinPublication runs both before registration and inside WATCH.
// Only the heartbeat and stream reads share a round trip, never the result.
func InspectHuaxinPublication(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error, unified bool) (HuaxinTerminalState, error) {
	state, hb, err := inspectHuaxinHeartbeat(ctx, conn, cfg, account, verify, true)
	if unified {
		state, _, err = evaluateHuaxinGateway(cfg, true, state, hb, err)
	}
	return state, err
}

func evaluateHuaxinGateway(cfg config.Config, trading bool, state HuaxinTerminalState, hb heartbeatPayload, err error) (HuaxinTerminalState, GatewayRuntimeStatus, error) {
	if err != nil && state.Heartbeat != "stale" {
		return state, GatewayRuntimeStatus{}, err
	}
	service := RuntimeObservability{cfg: cfg}
	a := cfg.Accounts[0]
	a.TradingEnabled = trading
	g := service.evaluateGateway(time.Now(), true, heartbeatProbeCommand{account: a}, ledger.GatewayIssue{}, hb, state.At)
	if state.Heartbeat == "stale" {
		g.Status, g.BrokerSessionState, g.OrderEntryBlockReason = "stale", "disconnected", "HEARTBEAT_STALE"
		g.OrderEntryReady = false
	}
	if trading {
		if g.OrderEntryReady && (!state.Submit || state.TradeDate == "" || !a.CounterTradeDate && state.TradeDate != timeutil.Now().Format(time.DateOnly)) {
			g.OrderEntryReady, g.BrokerSessionState, g.OrderEntryBlockReason = false, "blocked", "OC_SESSION_NOT_READY"
		}
		state.Submit = g.OrderEntryReady
	}
	return state, g, nil
}

func inspectHuaxinHeartbeat(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error, publishing bool) (HuaxinTerminalState, heartbeatPayload, error) {
	var state HuaxinTerminalState
	db, err := checkHuaxinSource(ctx, conn, cfg, account, verify)
	if err != nil {
		return state, heartbeatPayload{}, err
	}
	a := cfg.Accounts[0]
	s := NewStreams(a.StreamPrefix)
	pipe := conn.Pipeline()
	heartbeat := pipe.XRevRangeN(ctx, s.HB, "+", "-", 1)
	if publishing {
		info := pipe.XInfoStream(ctx, s.CmdTrade)
		ttl := pipe.PTTL(ctx, s.CmdTrade)
		groups := pipe.XInfoGroups(ctx, s.CmdTrade)
		if _, err := pipe.Exec(ctx); err != nil || !intactHistory(info.Val()) || ttl.Val() != -1 || len(groups.Val()) != 1 {
			return state, heartbeatPayload{}, ledger.ErrLedgerCaptureBinding
		}
	} else if _, err := pipe.Exec(ctx); err != nil {
		return state, heartbeatPayload{}, errors.New("未收到华鑫仿真心跳")
	}
	rows, err := heartbeat.Result()
	if err != nil || len(rows) != 1 {
		return state, heartbeatPayload{}, errors.New("未收到华鑫仿真心跳")
	}
	now := time.Now()
	hb, at, err := profileHeartbeat(cfg, a, rows, now)
	if err != nil || at.IsZero() || hb.ManagedAccountID != account {
		return state, heartbeatPayload{}, errors.New("华鑫仿真心跳格式或账户不匹配")
	}
	body, _ := bodyString(rows[0].Values["body"])
	state = HuaxinTerminalState{
		At: at, Heartbeat: "fresh", hbKey: s.HB, hbID: rows[0].ID,
		hbDigest: profileDigest(body), binding: profileBinding(cfg, db, a.StreamPrefix),
	}
	if now.Sub(at) > time.Duration(cfg.Operations.HeartbeatStaleSeconds)*time.Second {
		state.Heartbeat = "stale"
		return state, heartbeatPayload{}, errors.New("华鑫仿真心跳已过期，最后时间 " + timeutil.InBusinessLocation(at).Format("01-02 15:04:05"))
	}
	if strings.TrimSpace(hb.CounterSessionID) == "" {
		return state, heartbeatPayload{}, errors.New("等待柜台登录会话")
	}
	state.Session = hb.CounterSessionID
	state.OrderSnapshotReady = hb.OrderSnapshotReady
	state.Broker = hb.State == "UP" && boolIsTrue(hb.RedisReady) && boolIsTrue(hb.BrokerReady)
	ready := state.Broker && boolIsTrue(hb.OrderSnapshotReady) && hb.CredentialStatus == "loaded" && hb.CredentialVersion > 0 && hb.CredentialKeyID != "" && hb.CredentialSource == "relay_redis_encrypted"
	if hb.CredentialStatus == "loaded" {
		state.CredentialVersion = hb.CredentialVersion
	}
	if state.Broker {
		state.TradeDate = hb.tradeDate
		state.Generation = hb.loginGeneration
	}
	ready = ready && state.TradeDate != ""
	// Huaxin can stop order entry after a global rejection but still
	// explicitly accept cancellations for the active session.
	state.Submit = ready && hb.StateText == "running" && boolIsTrue(hb.AcceptingTradeCommands)
	state.Cancel = ready && boolIsTrue(hb.AcceptingCancelCommands)
	return state, hb, nil
}

// A live OC alone does not establish that this terminal's TEST receipt worker
// is attached to the same ledger. Check that separately before registration.
func CheckHuaxinTerminalIntake(ctx context.Context, db *sql.DB, conn *redis.Conn, cfg config.Config, account string) error {
	a, ok := testReceiptAccount(cfg, account)
	opts, err := redis.ParseURL(cfg.Redis.URL)
	if !ok || err != nil || a.GatewayID != account {
		return ledger.ErrLedgerCaptureBinding
	}
	binding := profileBinding(cfg, opts.DB, a.StreamPrefix)
	q, err := ledger.BeginTestReceiptQuery(ctx, db, cfg.Database.ExpectedName, a.StreamPrefix, account, binding, false)
	if err != nil {
		return ledger.ErrLedgerCaptureBinding
	}
	defer q.Close()
	return checkTerminalIntake(ctx, q, conn, a, binding, nil, nil)
}

var errOutputTailMismatch = fmt.Errorf("%w: output tail differs from archive", ledger.ErrLedgerCaptureBinding)

func checkTerminalIntake(ctx context.Context, q *ledger.TestReceiptQuery, conn *redis.Conn, a config.AccountRouteConfig, binding string, observed *HuaxinTerminalState, tail *ledger.ProfileBoundary) error {
	s := NewStreams(a.StreamPrefix)
	keys := []string{s.HB, s.Reply, s.Event}
	read := keys
	if tail != nil {
		read = append(read, s.CmdTrade)
	}
	bounds, err := q.Boundaries(ctx, read)
	if err != nil {
		return ledger.ErrLedgerCaptureBinding
	}
	pipe := conn.Pipeline()
	if tail != nil {
		*tail = bounds[s.CmdTrade]
	}
	anchors := make(map[string]*redis.XMessageSliceCmd, len(keys))
	for _, key := range keys {
		b := bounds[key]
		if !b.WriterActive || b.Dedicated || b.ParseFailed {
			return ledger.ErrLedgerCaptureBinding
		}
		if key == s.Event && b.Checkpoint == nil && b.ArchiveID == "" {
			anchors[key] = pipe.XRevRangeN(ctx, key, "+", "-", 1)
			continue
		}
		if b.AccountID != a.AccountID || b.Role != strings.TrimPrefix(key, a.StreamPrefix+":") || b.Direction != "out" || b.Checkpoint == nil || b.ArchiveID == "" || b.ArchiveID != b.Checkpoint.LastStreamID ||
			b.Checkpoint.Metadata["profile_binding_sha256"] != binding || b.Checkpoint.Metadata["profile_body_sha256"] != profileDigest(b.Body) {
			return ledger.ErrLedgerCaptureBinding
		}
		if observed != nil && key == s.HB && !observed.MatchesHeartbeatCheckpoint(*b.Checkpoint) {
			return ledger.ErrLedgerCaptureBinding
		}
		// For the order traffic proof check both the ID and the body of the
		// latest reply/event, not two separate observations of that stream.
		if observed != nil && key != s.HB {
			anchors[key] = pipe.XRevRangeN(ctx, key, "+", "-", 1)
		} else {
			anchors[key] = pipe.XRangeN(ctx, key, b.ArchiveID, b.ArchiveID, 1)
		}
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return ledger.ErrLedgerCaptureBinding
	}
	for key, cmd := range anchors {
		b, rows := bounds[key], cmd.Val()
		if key == s.Event && b.ArchiveID == "" && len(rows) == 0 {
			continue
		}
		if err := checkIntakeAnchor(b, rows, observed != nil && key != s.HB); err != nil {
			return err
		}
	}
	return nil
}

func checkIntakeAnchor(b ledger.ProfileBoundary, rows []redis.XMessage, latestOutput bool) error {
	if latestOutput && len(rows) == 1 && rows[0].ID != b.ArchiveID {
		return errOutputTailMismatch
	}
	if len(rows) != 1 || rows[0].ID != b.ArchiveID || len(rows[0].Values) != 1 {
		return ledger.ErrLedgerCaptureBinding
	}
	if body, ok := bodyString(rows[0].Values["body"]); !ok || body != b.Body {
		return ledger.ErrLedgerCaptureBinding
	}
	return nil
}

type HuaxinOrderTraffic struct {
	ledger.OrderTraffic
	// Only populated on error. Do not expose Redis or database errors to callers.
	FailureStage string             `json:"-"`
	AssetClass   config.AssetClass  `json:"asset_class"`
	AccountID    string             `json:"account_id"`
	BrokerID     string             `json:"broker_id"`
	GatewayID    string             `json:"gateway_id"`
	Environment  config.Environment `json:"environment"`
	TradeDate    string             `json:"trade_date"`
	Session      string             `json:"counter_session_id"`
	Generation   int64              `json:"connection_generation"`
	ValidUntil   time.Time          `json:"valid_until"`
}

// ReadHuaxinOrderTraffic pins the receipt binding, policy, counts and ledger
// revision to one read-only transaction. It never reserves or sends anything.
func ReadHuaxinOrderTraffic(ctx context.Context, db *sql.DB, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) (HuaxinOrderTraffic, error) {
	return ReadHuaxinSubmissionTraffic(ctx, db, conn, cfg, account, verify, nil)
}

func ReadHuaxinSubmissionTraffic(ctx context.Context, db *sql.DB, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error, registration *ledger.ConditionalRegistration) (HuaxinOrderTraffic, error) {
	return readHuaxinTraffic(ctx, db, conn, cfg, account, verify, registration, nil)
}

func ReadHuaxinTrafficView(ctx context.Context, db *sql.DB, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error, view *ledger.TrafficView) (HuaxinOrderTraffic, error) {
	return readHuaxinTraffic(ctx, db, conn, cfg, account, verify, nil, view)
}

func readHuaxinTraffic(ctx context.Context, db *sql.DB, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error, registration *ledger.ConditionalRegistration, view *ledger.TrafficView) (HuaxinOrderTraffic, error) {
	result := HuaxinOrderTraffic{FailureStage: "account_route"}
	a, ok := cfg.ProfileJobAccount(account, false)
	if !ok || a.CounterTradeDate || db == nil {
		return result, ledger.ErrLedgerCaptureBinding
	}
	var first HuaxinTerminalState
	var err error
	result.FailureStage = "login_or_trade_date"
	managed := registration != nil && registration.AccountBasis != nil
	if managed {
		first, _, err = InspectHuaxinOrderGateway(ctx, conn, cfg, account, verify)
		if err != nil || !first.Submit || first.Session != registration.Session || first.Generation != registration.Generation || first.TradeDate != registration.Day {
			return result, ledger.ErrLedgerCaptureBinding
		}
	} else {
		first, err = InspectHuaxinTerminal(ctx, conn, cfg, account, verify)
	}
	if err != nil || !first.Broker || first.Generation <= 0 || first.TradeDate != timeutil.Now().Format(time.DateOnly) {
		return result, ledger.ErrLedgerCaptureBinding
	}
	result.FailureStage = "receipt_snapshot"
	q, err := ledger.BeginTestReceiptQuery(ctx, db, cfg.Database.ExpectedName, a.StreamPrefix, account, first.binding, false)
	if err != nil {
		return result, err
	}
	defer q.Close()
	var tail ledger.ProfileBoundary
	if err := checkTerminalIntake(ctx, q, conn, a, first.binding, &first, &tail); err != nil {
		result.FailureStage = "receipt_checkpoint"
		if errors.Is(err, errOutputTailMismatch) {
			result.FailureStage = "reply_or_event_tail_mismatch"
		}
		return result, err
	}
	result.FailureStage = "traffic_snapshot"
	var stats ledger.OrderTraffic
	if view != nil {
		stats, err = q.ViewTraffic(ctx, first.TradeDate, first.Session, first.Generation, view)
	} else {
		stats, err = q.SubmissionTraffic(ctx, first.TradeDate, registration)
	}
	if err != nil {
		return result, err
	}
	// Detect an XADD ahead of the archive, including a legacy publisher
	// without a command intent. A consumer ACK is not publication evidence.
	key := a.StreamPrefix + ":cmd.trade"
	result.FailureStage = "command_stream"
	info, err := conn.XInfoStream(ctx, key).Result()
	if err != nil {
		return result, ledger.ErrLedgerCaptureBinding
	}
	body, hasBody := bodyString(info.LastEntry.Values["body"])
	empty := info.LastGeneratedID == "0-0" && tail.ArchiveID == ""
	if !empty && !stats.PublicationUnknown &&
		(info.LastGeneratedID != tail.ArchiveID || info.LastEntry.ID != tail.ArchiveID ||
			len(info.LastEntry.Values) != 1 || !hasBody || body != tail.Body) {
		stats.PublicationUnknown, stats.Complete, stats.Counts, stats.Remaining = true, false, nil, nil
		stats.Reasons = append(stats.Reasons, "publication_unknown")
	}
	// Managed sends are bracketed by the publisher's Ready and WATCH
	// guards against this same login. Standalone reads have no such guard.
	if !managed {
		result.FailureStage = "login_recheck"
		last, err := InspectHuaxinTerminal(ctx, conn, cfg, account, verify)
		if err != nil || !last.Broker || first.binding != last.binding || first.Session != last.Session ||
			first.Generation != last.Generation || first.TradeDate != last.TradeDate {
			return result, ledger.ErrLedgerCaptureBinding
		}
	}
	deadline := stats.SampledAt.Add(time.Second)
	if stale := first.At.Add(time.Duration(cfg.Operations.HeartbeatStaleSeconds) * time.Second); stale.Before(deadline) {
		deadline = stale
	}
	now := timeutil.Now()
	if stats.SampledAt.After(now) || !now.Before(deadline) || timeutil.InBusinessLocation(deadline).Format(time.DateOnly) != first.TradeDate {
		result.FailureStage = "traffic_clock_or_expiry"
		return result, ledger.ErrLedgerCaptureBinding
	}
	return HuaxinOrderTraffic{OrderTraffic: stats, AssetClass: config.AssetSecurities, AccountID: account, BrokerID: a.BrokerID, GatewayID: a.GatewayID,
		Environment: cfg.Service.Environment, TradeDate: first.TradeDate, Session: first.Session,
		Generation: first.Generation, ValidUntil: deadline}, nil
}
