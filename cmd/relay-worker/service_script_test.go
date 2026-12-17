//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Use the services' real argv layouts without opening any port or database.
func TestMain(m *testing.M) {
	if os.Getenv("RELAY_SERVICE_START_FIXTURE") == "1" && len(os.Args) > 1 && os.Args[1] == "-config" {
		fmt.Println(`{"environment":"test","data":{"environment":"test"}}`)
		time.Sleep(25 * time.Second)
		os.Exit(0)
	}
	if os.Getenv("RELAY_WORKER_STOP_FIXTURE") == "1" && len(os.Args) == 5 && os.Args[1] == "-config" {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM)
		ready := os.NewFile(3, "ready")
		_, _ = ready.Write([]byte("1"))
		_ = ready.Close()
		<-stop
		time.Sleep(450 * time.Millisecond)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestServiceStartDoesNotRetainJobLocks(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"docs", "worker"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile, logFile := filepath.Join(dir, "daemon.pid"), filepath.Join(dir, "daemon.log")
			cfg := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(cfg, []byte("environment: test\n"), 0600); err != nil {
				t.Fatal(err)
			}
			// Return only the child fixture's readiness line. No real HTTP or credentials.
			curl := `#!/bin/sh
test -s "$FIXTURE_LOG" || exit 1
if flock -n "$FIXTURE_LOCK" true; then
  echo "released before ready" > "$FIXTURE_LOG.early"
fi
cat "$FIXTURE_LOG"
`
			if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0700); err != nil {
				t.Fatal(err)
			}
			locks := []string{filepath.Join(dir, "morning.lock"), filepath.Join(dir, "close.lock")}
			cmd := exec.CommandContext(t.Context(), "flock", "-n", "-F", locks[0],
				"flock", "-n", "-F", locks[1], "bash", "../../scripts/relay-"+name+"-service.sh", "start")
			prefix := "RELAY_" + strings.ToUpper(name)
			cmd.Env = []string{
				"PATH=" + dir + ":" + os.Getenv("PATH"), "FIXTURE_LOG=" + logFile, "FIXTURE_LOCK=" + locks[0],
				"RELAY_SERVICE_START_FIXTURE=1", "RELAY_SKIP_BUILD=true", "RELAY_EXPECTED_ENV=test",
				"RELAY_CONFIG_PATH=" + cfg, "RELAY_CREDENTIAL_ENV_FILE=" + filepath.Join(dir, "absent"),
				"RELAY_DOCS_CRON_LOG_FILE=" + logFile, prefix + "_BIN=" + exe,
				prefix + "_PREVIOUS_BIN=" + filepath.Join(dir, "previous"),
				prefix + "_PID_FILE=" + pidFile, prefix + "_LOG_FILE=" + logFile,
			}
			out, startErr := cmd.CombinedOutput()
			raw, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatalf("read pid: %v; startup: %v %s", err, startErr, out)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || pid <= 1 {
				t.Fatalf("bad pid: %q", raw)
			}
			proc := fmt.Sprintf("/proc/%d", pid)
			if target, err := os.Readlink(proc + "/exe"); err != nil || target != exe {
				t.Fatalf("wrong fixture pid: %v %q; startup: %v %s", err, target, startErr, out)
			}
			defer syscall.Kill(pid, syscall.SIGTERM)
			if startErr != nil || !strings.Contains(string(out), "started pid=") {
				t.Fatalf("startup: %v %s", startErr, out)
			}
			if _, err := os.Stat(logFile + ".early"); !os.IsNotExist(err) {
				t.Fatalf("startup lock was not held through readiness: %v", err)
			}
			if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid {
				t.Fatalf("daemon did not detach: pgid %d, pid %d: %v", pgid, pid, err)
			}
			for _, lock := range locks {
				if err := exec.Command("flock", "-n", lock, "true").Run(); err != nil {
					t.Errorf("running %s retained %s: %v", name, filepath.Base(lock), err)
				}
			}
		})
	}
}

func TestWorkerStopWaitsOnlyForMatchingInstance(t *testing.T) {
	dir := t.TempDir()
	bin, config, pidFile := filepath.Join(dir, "worker.fixture"), filepath.Join(dir, "active-config.yaml"), filepath.Join(dir, "worker.pid")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := func(addr string) *exec.Cmd {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		c := exec.CommandContext(t.Context(), exe, "-config", config, "-health-addr", addr)
		c.Args[0] = bin
		c.Env = append(os.Environ(), "RELAY_WORKER_STOP_FIXTURE=1")
		c.ExtraFiles = []*os.File{w}
		if err = c.Start(); err != nil {
			t.Fatal(err)
		}
		w.Close()
		t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
		if _, err := r.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		return c
	}
	target := start("127.0.0.1:19345")
	other := start("127.0.0.1:19346")
	// A stale pid file is not authority to signal a different instance.
	if err := os.WriteFile(pidFile, []byte(fmt.Sprint(other.Process.Pid)), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "../../scripts/relay-worker-service.sh", "stop")
	cmd.Env = append(os.Environ(), "RELAY_WORKER_BIN="+bin, "RELAY_CONFIG_PATH="+config, "RELAY_WORKER_PID_FILE="+pidFile, "RELAY_WORKER_HEALTH_ADDR=127.0.0.1:19345")
	before := time.Now()
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "relay-worker stopped") || time.Since(before) < 450*time.Millisecond {
		t.Fatalf("did not wait for graceful shutdown: %v %s", err, out)
	}
	for proc, wantRunning := range map[*exec.Cmd]bool{target: false, other: true} {
		args, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", proc.Process.Pid))
		if err != nil || (len(args) > 0) != wantRunning {
			t.Fatalf("unexpected process state pid=%d: %v", proc.Process.Pid, err)
		}
	}
	if err := target.Wait(); err != nil {
		t.Fatal(err)
	}
}
