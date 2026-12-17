//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Use the installed script layout with local process and HTTP fixtures. No
// service binary, credentials, network or actual PID files are involved.
func TestGuardedWatchdog(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"relay-runtime-service.sh", "relay-docs-service.sh", "relay-worker-service.sh", "relay-service-exec.py"} {
		b, err := os.ReadFile("../../scripts/" + name)
		if err != nil {
			t.Fatal(err)
		}
		write("scripts/"+name, string(b))
	}
	cfg := "service:\n  environment: production\n  embedded_ledger_sync: false\naccounts:\n  - account_id: sample\n    trading_enabled: true\n"
	write(".runtime/expected-environment", "production\n")
	write(".runtime/run/relay-api.pid", "90000001\n")
	write(".runtime/run/relay-worker.pid", "90000002\n")
	write("bin/ps", `#!/bin/sh
case " $* " in
  *" 90000001 "*) echo "$PWD/.runtime/bin/relay-api -config $PWD/.runtime/active-config.yaml -root $PWD -addr 0.0.0.0:9092" ;;
  *" 90000002 "*) echo "$PWD/.runtime/bin/relay-worker -config $PWD/.runtime/active-config.yaml -health-addr 127.0.0.1:19092" ;;
  *) exit 1 ;;
esac
`)
	write("bin/curl", `#!/bin/sh
case "$*" in
  *"--max-time 3 http://127.0.0.1:9092/healthz")
    echo api >> "$TRACE"
    case "$FAIL" in
      api) exit 28 ;;
      malformed) echo "not json" ;;
      wrongservice) echo '{"service":"other","status":"ok"}' ;;
      *) echo '{"service":"relay-docs","status":"ok"}' ;;
    esac ;;
  *"--max-time 3 http://127.0.0.1:19092/readyz")
    echo worker >> "$TRACE"
    case "$FAIL" in
      worker) echo '{"service":"relay-worker","environment":"test","status":"ready","ok":true}' ;;
      unavailable) echo '{"service":"relay-worker","environment":"production","status":"unavailable","ok":false}' ;;
      *) echo '{"service":"relay-worker","environment":"production","status":"ready","ok":true}' ;;
    esac ;;
  *) echo unexpected-request >> "$TRACE"; exit 1 ;;
esac
`)
	for _, tool := range []string{"go", "setsid", "pgrep", "crontab"} {
		write("bin/"+tool, "#!/bin/sh\necho forbidden >> \"$TRACE\"\nexit 1\n")
	}
	run := func(service, action, failure string, success bool, calls string, extra ...string) string {
		t.Helper()
		write("trace", "")
		cmd := exec.CommandContext(t.Context(), "bash", "scripts/relay-"+service+"-service.sh", action)
		cmd.Dir = root
		cmd.Env = append([]string{
			"PATH=" + root + "/bin:" + os.Getenv("PATH"), "TRACE=" + root + "/trace", "FAIL=" + failure,
			"RELAY_RUNTIME_CRON_LOG_FILE=" + root + "/cron.log", "RELAY_DOCS_CRON_LOG_FILE=" + root + "/cron.log",
			"RELAY_DOCS_LOG_FILE=" + root + "/api.log", "RELAY_WORKER_LOG_FILE=" + root + "/worker.log",
		}, extra...)
		out, err := cmd.CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%s %s %s: %v %s", service, action, failure, err, out)
		}
		trace, err := os.ReadFile(filepath.Join(root, "trace"))
		if err != nil || strings.Join(strings.Fields(string(trace)), ",") != calls {
			t.Fatalf("%s %s %s: calls %q, expected %q: %v %s", service, action, failure, trace, calls, err, out)
		}
		return string(out)
	}
	write(".runtime/active-config.yaml", cfg)
	out := run("runtime", "start", "", true, "api,worker")
	if !strings.Contains(out, "relay-api probe-only live") || !strings.Contains(out, "relay-worker probe-only ready") {
		t.Fatalf("missing read-only evidence: %s", out)
	}
	for _, failure := range []string{"api", "malformed", "wrongservice", "worker", "unavailable"} {
		if out := run("runtime", "start", failure, false, "api,worker"); !strings.Contains(out, "probe-only failed") || strings.Contains(out, "Traceback") {
			t.Fatalf("unexpected probe error: %s", out)
		}
	}
	run("runtime", "probe", "", true, "api,worker")
	run("runtime", "start", "", false, "", "RELAY_EXPECTED_ENV=test")
	write(".runtime/active-config.yaml", strings.Replace(cfg, "account_id: sample\n    trading_enabled: true", "trading_enabled: true # first", 1))
	run("runtime", "start", "", true, "api,worker")
	run("docs", "start", "", false, "")
	run("worker", "start", "", false, "")
	if policy := run("docs", "start-policy", "", true, "", "RELAY_ALLOW_PRODUCTION_TRADING=true"); strings.TrimSpace(policy) != "start" {
		t.Fatalf("approved policy: %s", policy)
	}
	write(".runtime/active-config.yaml", strings.Replace(cfg, "trading_enabled: true", "trading_enabled: false", 1))
	if policy := run("docs", "start-policy", "", true, ""); strings.TrimSpace(policy) != "start" {
		t.Fatalf("read-only production policy: %s", policy)
	}
	run("runtime", "probe", "", true, "api,worker")
	write(".runtime/active-config.yaml", strings.Replace(cfg, "embedded_ledger_sync: false", "embedded_ledger_sync: true", 1))
	run("runtime", "start", "", true, "api")
	write(".runtime/active-config.yaml", cfg)
	write(".runtime/run/relay-api.pid", "99999999\n")
	run("runtime", "start", "", false, "worker")
	if b, err := os.ReadFile(filepath.Join(root, ".runtime/run/relay-api.pid")); err != nil || string(b) != "99999999\n" {
		t.Fatalf("probe altered PID file: %v %q", err, b)
	}
	write(".runtime/active-config.yaml", strings.Replace(cfg, "environment: production", "environment: test", 1))
	run("runtime", "start", "", false, "")
	if policy := run("docs", "start-policy", "", true, "", "RELAY_EXPECTED_ENV=test"); strings.TrimSpace(policy) != "start" {
		t.Fatalf("test policy: %s", policy)
	}
}
