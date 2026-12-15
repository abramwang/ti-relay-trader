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
func performanceBinding(cfg config.Config, id string) (config.AccountRouteConfig, string, error) {
	a, ok := cfg.ProfileJobAccount(id, true)
	opt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil || !ok || cfg.AccountProfile() == "" || cfg.Redis.ProfileSourceID == "" {
		return a, "", ledger.ErrLedgerCaptureBinding
	}
	return a, profileBinding(cfg, opt.DB, a.StreamPrefix), nil
}

func performanceScope(cfg config.Config, a config.AccountRouteConfig, identity, binding string) PerformanceScope {
	raw, _ := json.Marshal([]string{"securities.performance.v1", identity, binding, a.AccountID, a.BrokerID, a.GatewayID})
	return PerformanceScope{Environment: cfg.Service.Environment, AssetClass: config.AssetSecurities,
		AccountID: a.AccountID, BrokerID: a.BrokerID, GatewayID: a.GatewayID, ScopeSHA256: profileDigest(string(raw))}
}

func BeginPerformanceRead(ctx context.Context, cfg config.Config, repo *ledger.Repository, id string) (*PerformanceRead, error) {
	view, store, scopes, err := BeginPerformanceGroupRead(ctx, cfg, repo, []string{id})
	if err != nil {
		return nil, err
	}
	return &PerformanceRead{view: view, Store: store, Scope: scopes[0]}, nil
}

// Shared gateways share a reply checkpoint, but never an account fingerprint.
func BeginPerformanceGroupRead(ctx context.Context, cfg config.Config, repo *ledger.Repository, ids []string) (*ledger.ProfileReview, *ledger.Repository, []PerformanceScope, error) {
	if repo == nil || len(ids) == 0 {
		return nil, nil, nil, ledger.ErrLedgerCaptureBinding
	}
	bindings := make(map[string]string)
	routes := make([]config.AccountRouteConfig, len(ids))
	for i, id := range ids {
		a, binding, err := performanceBinding(cfg, id)
		stream := a.StreamPrefix + ":" + SuffixReply
		if prior, seen := bindings[stream]; err != nil || (seen && prior != binding) {
			return nil, nil, nil, ledger.ErrLedgerCaptureBinding
		}
		routes[i], bindings[stream] = a, binding
	}
	view, store, err := repo.BeginProfileGroupRead(ctx, cfg.Database.ExpectedName, bindings)
	if err != nil {
		return nil, nil, nil, err
	}
	scopes := make([]PerformanceScope, len(ids))
	for i, a := range routes {
		scopes[i] = performanceScope(cfg, a, view.IdentityDigest(), bindings[a.StreamPrefix+":"+SuffixReply])
	}
	return view, store, scopes, nil
}

func BeginPerformancePublication(ctx context.Context, cfg config.Config, repo *ledger.Repository, id string) (*ledger.ProfilePublication, PerformanceScope, error) {
	a, binding, err := performanceBinding(cfg, id)
	if err != nil || repo == nil || cfg.Service.Mode != config.ModeAPI || !cfg.Performance.ProfilePublishEnabled {
		return nil, PerformanceScope{}, ledger.ErrLedgerCaptureBinding
	}
	pub, err := repo.BeginProfilePublication(ctx, cfg.Database.ExpectedName, a.StreamPrefix+":"+SuffixReply, binding, id)
	if err != nil {
		return nil, PerformanceScope{}, err
	}
	return pub, performanceScope(cfg, a, pub.IdentityDigest(), binding), nil
}
