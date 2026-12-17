package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"gopkg.in/yaml.v3"

	"ti-relay-trader/internal/config"
)

// Access is a local file capability, not a change to the receiver, the
// account ledger, a running API, or the ability of the broker to take orders.
func runHuaxinTrialAccess(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl test-order-access -config RECEIPTS -profile NAME -account ID -sender PRIVATE_TEST_ROUTES [-enable]")
	fs := flag.NewFlagSet("test-order-access", flag.ContinueOnError)
	v := receiptFlags(fs, usage, "sender")
	var enable bool
	fs.BoolFunc("enable", "", func(s string) error {
		if enable || s != "true" {
			return usage
		}
		enable = true
		return nil
	})
	if fs.Parse(args) != nil || fs.NArg() != 0 || len(v) != 4 {
		return usage
	}
	target := v["sender"]
	if !privateTrialPath(v["config"], false) || !privateTrialPath(filepath.Dir(target), true) || filepath.Clean(target) != target {
		return errTrialSender
	}
	routes, err := loadRouteCatalog(v["config"])
	if err != nil || len(routes.AccountIDs()) != 1 {
		return errTrialSender
	}
	a, p, ok := routes.Resolve(v["account"])
	if !ok || a.RedisProfile != v["profile"] || !p.TestReceiveOnly || p.Environment != config.EnvironmentTest ||
		a.BrokerID != "huaxin" || a.GatewayID != a.AccountID || !a.Enabled || a.TradingEnabled {
		return errTrialSender
	}
	receiver, err := routes.SecuritiesReviewConfig(a.RedisProfile)
	if err != nil {
		return errTrialSender
	}
	_, err = os.Lstat(target)
	absent := os.IsNotExist(err)
	created := false
	if absent && enable {
		if err := createTrialSender(target, receiver, a, p); err != nil {
			return errTrialSender
		}
		created = true
	}
	enabled := !absent || created
	if enabled {
		if !privateTrialPath(target, false) {
			return errTrialSender
		}
		if _, err := trialSender(target, receiver); err != nil {
			return errTrialSender
		}
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"account_id": a.AccountID, "environment": a.Environment, "profile": a.RedisProfile,
		"scope": "local_test_order_trial", "sender_enabled": enabled, "created": created,
		"broker_ready": nil, "command_published": false,
	})
}

func privateTrialPath(path string, dir bool) bool {
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || info.Mode().Perm()&0077 != 0 ||
		(dir && !info.IsDir()) || (!dir && !info.Mode().IsRegular()) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func createTrialSender(path string, receiver config.Config, account config.AccountBinding, profile config.RouteProfile) error {
	account.TradingEnabled = true
	profile.TestReceiveOnly = false
	raw, err := yaml.Marshal(map[string]any{
		"accounts":       []config.AccountBinding{account},
		"redis_profiles": map[string]config.RouteProfile{account.RedisProfile: profile},
	})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".trial-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	// Reuse the execution path's full comparison before exposing the file.
	// A concurrent grant or a symlink at the target must never be replaced.
	if _, err := trialSender(f.Name(), receiver); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}
