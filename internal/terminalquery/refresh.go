// Package terminalquery is the private stdin/stdout contract between the
// portal and the pinned TEST receipts tool. It has no publishing capability.
package terminalquery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"ti-relay-trader/internal/config"
)

var WebBatch = regexp.MustCompile("^web-[0-9a-f]{32}$")

type Request struct {
	Account string `json:"account"`
	Scope   string `json:"scope"`
	Mode    string `json:"mode"`
	Batch   string `json:"batch"`
}

type Step struct {
	State     string `json:"state"`
	Problem   string `json:"problem,omitempty"`
	Published bool   `json:"published"`
	Rows      *int   `json:"rows,omitempty"`
}

type Result struct {
	Account   string `json:"account_id"`
	Batch     string `json:"batch"`
	State     string `json:"state"`
	Asset     Step   `json:"asset"`
	Positions *Step  `json:"positions,omitempty"`
}

// Scope compares the portal's original TEST configuration with the worker
// projection on every call. It is not an authorization token or a public ID.
func Scope(cfg config.Config, id string) string {
	a, ok := cfg.AccountRoute(id)
	if !ok || !a.Enabled || a.AccountID != id || a.BrokerID != "huaxin" ||
		a.StreamPrefix != "relay:test:v1:huaxin:"+a.GatewayID ||
		cfg.Service.Environment != config.EnvironmentTest || cfg.Redis.Env != "test" ||
		cfg.Redis.URL == "" || cfg.Database.DSN == "" || !strings.HasSuffix(cfg.Database.ExpectedName, "_test") {
		return ""
	}
	data, _ := json.Marshal([]string{"terminal-test-refresh.v1", id, a.BrokerID, a.GatewayID, a.StreamPrefix,
		cfg.Database.ExpectedName, cfg.Database.DSN, cfg.Redis.URL})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
