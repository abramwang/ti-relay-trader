//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Use the service's real argv layout with a delayed graceful exit. The
// subprocess never opens a port, a configuration file or a database.
func TestMain(m *testing.M) {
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
