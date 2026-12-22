package redisstream

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	state, _, err := inspectHuaxinHeartbeat(ctx, conn, cfg, account, verify)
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
	state, hb, err := inspectHuaxinHeartbeat(ctx, conn, cfg, account, verify)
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

func inspectHuaxinHeartbeat(ctx context.Context, conn *redis.Conn, cfg config.Config, account string, verify func(context.Context, string) error) (HuaxinTerminalState, heartbeatPayload, error) {
	var state HuaxinTerminalState
	db, err := checkHuaxinSource(ctx, conn, cfg, account, verify)
	if err != nil {
		return state, heartbeatPayload{}, err
	}
	a := cfg.Accounts[0]
	s := NewStreams(a.StreamPrefix)
	rows, err := conn.XRevRangeN(ctx, s.HB, "+", "-", 1).Result()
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
	for _, role := range []string{SuffixHB, SuffixReply, SuffixEvent} {
		key := a.StreamPrefix + ":" + role
		b, err := q.Boundary(ctx, key)
		if err != nil || !b.WriterActive || b.Dedicated || b.ParseFailed {
			return ledger.ErrLedgerCaptureBinding
		}
		if role == SuffixEvent && b.Checkpoint == nil && b.ArchiveID == "" {
			if n, err := conn.XLen(ctx, key).Result(); err == nil && n == 0 {
				continue
			}
			return ledger.ErrLedgerCaptureBinding
		}
		if b.AccountID != account || b.Role != role || b.Direction != "out" || b.Checkpoint == nil || b.ArchiveID == "" || b.ArchiveID != b.Checkpoint.LastStreamID ||
			b.Checkpoint.Metadata["profile_binding_sha256"] != binding || b.Checkpoint.Metadata["profile_body_sha256"] != profileDigest(b.Body) {
			return ledger.ErrLedgerCaptureBinding
		}
		if checkProfileAnchors(ctx, conn, []ledgerStreamCursor{{name: key, lastID: b.ArchiveID, anchor: profileDigest(b.Body)}}) != nil {
			return ledger.ErrLedgerCaptureBinding
		}
	}
	return nil
}

func CheckHuaxinTerminalStream(ctx context.Context, conn *redis.Conn, cfg config.Config, account string) error {
	a, ok := testReceiptAccount(cfg, account)
	if !ok {
		return ledger.ErrLedgerCaptureBinding
	}
	key := NewStreams(a.StreamPrefix).CmdTrade
	h := historyBoundary(ctx, conn, key, false)
	ttl, err := conn.PTTL(ctx, key).Result()
	groups, gerr := conn.XInfoGroups(ctx, key).Result()
	if h.Problem != "" || err != nil || ttl != -1 || gerr != nil || len(groups) != 1 {
		return ledger.ErrLedgerCaptureBinding
	}
	return nil
}
