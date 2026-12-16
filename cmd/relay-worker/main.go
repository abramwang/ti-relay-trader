package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	relayconfig "ti-relay-trader/internal/config"
	"ti-relay-trader/internal/logging"
	"ti-relay-trader/internal/worker"
)

func main() {
	configPath := flag.String("config", "", "relay config file path (defaults to RELAY_CONFIG_PATH)")
	routesPath := flag.String("account-routes", "", "account routing catalog; requires -profile and -health-addr")
	profile := flag.String("profile", "", "one securities profile for isolated receipt only")
	healthAddr := flag.String("health-addr", "", "worker health listen address")
	requireTestReceipts := flag.Bool("require-test-receive-only", false, "refuse any configuration except a TEST receipt-only profile")
	flag.Parse()
	// Empty shell variables must not send a scoped worker down the legacy
	// RELAY_CONFIG_PATH path.
	flag.Visit(func(f *flag.Flag) {
		if f.Name != "health-addr" && strings.TrimSpace(f.Value.String()) == "" {
			exitError("-%s cannot be empty", f.Name)
		}
	})
	if flag.NArg() != 0 {
		exitError("unexpected positional arguments")
	}
	cfg, err := loadWorkerConfig(*configPath, *routesPath, *profile, *healthAddr)
	if err != nil {
		exitError("load config: %v", err)
	}
	if *requireTestReceipts && !cfg.TestReceiveOnly() {
		exitError("explicit TEST receipt-only profile required")
	}
	cfg.Service.Mode = relayconfig.ModeWorker
	if strings.TrimSpace(*healthAddr) == "" {
		*healthAddr = cfg.Worker.HealthAddr
	}

	logger, err := logging.New(os.Stdout, cfg.Service.LogLevel, cfg.Service.LogFormat)
	if err != nil {
		exitError("create logger: %v", err)
	}
	if err := run(*cfg, *healthAddr, logger); err != nil {
		logger.Error("relay_worker_process_stopped", "error", err)
		os.Exit(1)
	}
}

func loadWorkerConfig(path, routesPath, profile, healthAddr string) (*relayconfig.Config, error) {
	if routesPath == "" && profile == "" {
		if path == "" {
			path = os.Getenv(relayconfig.EnvPath)
		}
		if strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("config path is required")
		}
		return relayconfig.Load(path)
	}
	if path != "" || routesPath == "" || profile == "" {
		return nil, fmt.Errorf("use -account-routes with -profile, without -config")
	}
	f, err := os.Open(routesPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	routes, err := relayconfig.DecodeAccountRoutes(f)
	if err != nil {
		return nil, err
	}
	cfg, err := routes.SecuritiesWorkerConfig(profile, healthAddr)
	if err != nil {
		return nil, err
	}
	return &cfg, nil
}

func run(cfg relayconfig.Config, healthAddr string, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	health := worker.NewProfileHealthState(string(cfg.Service.Environment), cfg.AccountProfile())
	listener, healthServer, err := worker.ListenHealth(healthAddr, health.Handler())
	if err != nil {
		return fmt.Errorf("listen worker health: %w", err)
	}
	healthDone := make(chan error, 1)
	go func() {
		err := healthServer.Serve(listener)
		if err != nil && err != http.ErrServerClosed {
			healthDone <- err
			return
		}
		healthDone <- nil
	}()
	logger.Info("relay_worker_health_listening", "addr", healthAddr)

	workerDone := make(chan error, 1)
	go func() {
		workerDone <- worker.RunWithOptions(ctx, cfg, logger, worker.RunOptions{
			OnReady:        health.MarkReady,
			OnProfileProof: health.SetProfileProof,
			OnUnavailable:  health.MarkUnavailable,
			PublishEvents:  true,
		})
	}()

	select {
	case err := <-workerDone:
		stop()
		shutdownHealth(healthServer)
		<-healthDone
		return err
	case err := <-healthDone:
		stop()
		workerErr := <-workerDone
		if err != nil {
			return fmt.Errorf("worker health server: %w", err)
		}
		return workerErr
	case <-ctx.Done():
		shutdownHealth(healthServer)
		workerErr := <-workerDone
		<-healthDone
		return workerErr
	}
}

func shutdownHealth(server *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}

func exitError(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "relay-worker: "+format+"\n", args...)
	os.Exit(1)
}
