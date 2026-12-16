package redisstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// Provisioned once by the Redis operator, outside the command/receipt path.
// Neither API nor worker may initialize a missing or replaced database.
const ProfileSourceKey = "relay:securities:source:v1"

func profileDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Use only stable, non-secret identity fields. The worker and API project
// different permissions; these are not part of transport identity.
func profileBinding(cfg config.Config, db int, prefix string) string {
	var accounts [][3]string
	for _, a := range cfg.Accounts {
		if prefix == "" || a.StreamPrefix == prefix {
			accounts = append(accounts, [3]string{a.StreamPrefix, a.AccountID, a.NativeAccountID})
		}
	}
	raw, _ := json.Marshal([]any{cfg.AccountProfile(), cfg.Redis.Env, cfg.Redis.ProfileSourceID, db, cfg.Database.ExpectedName, accounts})
	// A receipt-only import must never satisfy an execution-capable reader.
	if cfg.TestReceiveOnly() {
		return profileDigest("test-receive-only.v1:" + string(raw))
	}
	return profileDigest(string(raw))
}

func readProfileProof(ctx context.Context, conn *redis.Conn, cfg config.Config, binding string) (string, error) {
	run, marker, err := readProfileInstance(ctx, conn)
	if err != nil {
		return "", err
	}
	if cfg.Redis.ProfileSourceID == "" || marker != cfg.Redis.Env+":"+cfg.Redis.ProfileSourceID {
		return "", ledger.ErrLedgerCaptureBinding
	}
	// A legacy intake worker can consume the same checkpoints, but does not
	// yet preserve the account flags or notify on empty final position pages.
	// Version only the live proof, never the durable cursor identity.
	if cfg.TestReceiveOnly() {
		binding = "test-receipt-query.v1:" + binding
	}
	return profileDigest(binding + ":" + run), nil
}

// A missing operator marker is diagnosable during a read-only preflight,
// but is never sufficient to run a receiver or publisher.
func readProfileInstance(ctx context.Context, conn *redis.Conn) (string, string, error) {
	pipe := conn.Pipeline()
	id := pipe.Get(ctx, ProfileSourceKey)
	ttl := pipe.PTTL(ctx, ProfileSourceKey)
	server := pipe.Info(ctx, "server")
	role := pipe.Info(ctx, "replication")
	_, err := pipe.Exec(ctx)
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", "", err
	}
	missing := errors.Is(id.Err(), redis.Nil) && ttl.Val() == -2
	if ttl.Err() != nil || server.Err() != nil || role.Err() != nil ||
		(!missing && (id.Err() != nil || ttl.Val() != -1 || id.Val() == "")) || !strings.Contains(role.Val(), "\r\nrole:master\r\n") {
		return "", "", ledger.ErrLedgerCaptureBinding
	}
	for _, line := range strings.Split(server.Val(), "\r\n") {
		run, ok := strings.CutPrefix(line, "run_id:")
		if !ok {
			continue
		}
		if _, err := hex.DecodeString(run); err != nil || len(run) != 40 || run == strings.Repeat("0", 40) {
			break
		}
		return run, id.Val(), nil
	}
	return "", "", ledger.ErrLedgerCaptureBinding
}

type ConnectionGuard func(context.Context, *redis.Conn) error

// The journal and receiver use the same stable identity. A restart changes
// the live connection proof, not the account's durable publishing route.
func (p *RedisCommandPublisher) ProductionPublicationRoutes(cfg config.Config) (map[string]ledger.SecuritiesProductionRoute, error) {
	if p == nil || p.guard == nil || p.onceClient == nil || cfg.Service.Environment != config.EnvironmentProduction || !cfg.ValidSecuritiesRegistrationScope() {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	opt, err := redis.ParseURL(cfg.Redis.URL)
	actual := p.onceClient.Options()
	if err != nil || actual.Addr != opt.Addr || actual.DB != opt.DB || (actual.TLSConfig == nil) != (opt.TLSConfig == nil) || actual.MaxRetries != 0 {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	routes := make(map[string]ledger.SecuritiesProductionRoute, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		routes[a.AccountID] = ledger.SecuritiesProductionRoute{StreamKey: a.StreamPrefix + ":" + SuffixCmdTrade, BindingSHA256: profileBinding(cfg, actual.DB, a.StreamPrefix)}
	}
	return routes, nil
}

// ProfileGuard verifies the actual connection, not a second Redis lookup
// through the same hostname. The worker exposes only a digest of its binding.
func ProfileGuard(cfg config.Config, verify func(context.Context, string) error) (ConnectionGuard, error) {
	opt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil || cfg.AccountProfile() == "" || cfg.TestReceiveOnly() || cfg.Redis.ProfileSourceID == "" || verify == nil {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	binding := profileBinding(cfg, opt.DB, "")
	return func(ctx context.Context, conn *redis.Conn) error {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		proof, err := readProfileProof(ctx, conn, cfg, binding)
		if err != nil {
			return err
		}
		return verify(ctx, proof)
	}, nil
}

// Revalidate the exact last committed bytes before resuming an old cursor.
// A Redis restart changes the process identity but not the stable binding.
func checkProfileAnchors(ctx context.Context, conn *redis.Conn, cursors []ledgerStreamCursor) error {
	for _, c := range cursors {
		if c.lastID == "0" || c.lastID == "0-0" {
			continue
		}
		rows, err := conn.XRangeN(ctx, c.name, c.lastID, c.lastID, 1).Result()
		if err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].ID != c.lastID || len(rows[0].Values) != 1 {
			return ledger.ErrLedgerCaptureBinding
		}
		body, ok := bodyString(rows[0].Values["body"])
		if !ok || profileDigest(body) != c.anchor {
			return ledger.ErrLedgerCaptureBinding
		}
	}
	return nil
}

func readProfileStreams(ctx context.Context, client *redis.Client, cfg config.Config, binding, previous string, cursors []ledgerStreamCursor, count int64, block time.Duration) ([]redis.XStream, string, error) {
	conn := client.Conn()
	defer conn.Close()
	proof, err := readProfileProof(ctx, conn, cfg, binding)
	if err != nil {
		return nil, "", err
	}
	if proof != previous {
		if cfg.TestReceiveOnly() {
			for _, c := range cursors {
				if c.lastID == "0" && historyBoundary(ctx, conn, c.name, false).Problem != "" {
					return nil, "", ledger.ErrLedgerCaptureBinding
				}
			}
		}
		if err := checkProfileAnchors(ctx, conn, cursors); err != nil {
			return nil, "", err
		}
	}
	rows, err := readLedgerStreams(ctx, conn, cursors, count, block)
	return rows, proof, err
}
