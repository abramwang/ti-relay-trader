package redisstream

import (
	"context"
	"encoding/json"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// PerformanceScope is a public comparison key, not a token granting access.
type PerformanceScope struct {
	Environment config.Environment `json:"environment"`
	AssetClass  config.AssetClass  `json:"asset_class"`
	AccountID   string             `json:"account_id"`
	BrokerID    string             `json:"broker_id"`
	GatewayID   string             `json:"gateway_id"`
	ScopeSHA256 string             `json:"scope_sha256"`
}

type PerformanceRead struct {
	Scope PerformanceScope
	Store *ledger.Repository
	view  *ledger.ProfileReview
}

func (r *PerformanceRead) Close() { r.view.Close() }

// Use the worker's durable reply binding, not its current run ID. Verify the
// moving archive anchor but exclude it from the stable API/CLI comparison.
func BeginPerformanceRead(ctx context.Context, cfg config.Config, repo *ledger.Repository, id string) (*PerformanceRead, error) {
	a, ok := cfg.ProfileJobAccount(id, true)
	opt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil || !ok || repo == nil || cfg.AccountProfile() == "" || cfg.Redis.ProfileSourceID == "" {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	binding := profileBinding(cfg, opt.DB, a.StreamPrefix)
	view, store, err := repo.BeginProfileRead(ctx, cfg.Database.ExpectedName, a.StreamPrefix+":"+SuffixReply, binding)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal([]string{"securities.performance.v1", view.IdentityDigest(), binding, a.AccountID, a.BrokerID, a.GatewayID})
	return &PerformanceRead{
		view: view, Store: store,
		Scope: PerformanceScope{Environment: cfg.Service.Environment, AssetClass: config.AssetSecurities,
			AccountID: id, BrokerID: a.BrokerID, GatewayID: a.GatewayID, ScopeSHA256: profileDigest(string(raw))},
	}, nil
}
