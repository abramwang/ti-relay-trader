package testfixture

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
)

func Profile(t *testing.T, dsn string) (config.Config, string) {
	t.Helper()
	raw := fmt.Sprintf(`redis_profiles:
  paper: {source_id: fixture, worker_health_addr: "127.0.0.1:19522", test_receive_only: true, environment: test, asset_class: securities, url: "redis://127.0.0.1:1/0", database: {dsn: %q, expected_name: hx_trial_test}}
accounts:
  - {account_id: demo, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: demo, redis_profile: paper, enabled: true, trading_enabled: false}
`, dsn)
	catalog, err := config.DecodeAccountRoutes(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := catalog.SecuritiesReviewConfig("paper")
	if err != nil {
		t.Fatal(err)
	}
	return cfg, strings.NewReplacer("test_receive_only: true", "test_receive_only: false", "trading_enabled: false", "trading_enabled: true").Replace(raw)
}

func PrivateFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private.yaml")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
