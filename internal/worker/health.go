package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"ti-relay-trader/internal/timeutil"
)

type HealthState struct {
	environment string
	profile     string
	proof       atomic.Pointer[string]
	started     time.Time
	status      atomic.Uint32
}

const (
	starting uint32 = iota
	ready
	unavailable
)

func NewHealthState(environment string) *HealthState {
	return NewProfileHealthState(environment, "")
}

func NewProfileHealthState(environment, profile string) *HealthState {
	return &HealthState{environment: environment, profile: profile, started: timeutil.Now()}
}

func (state *HealthState) MarkUnavailable() {
	state.status.Store(unavailable)
}

func (state *HealthState) SetProfileProof(proof string) {
	state.proof.Store(&proof)
}

func (state *HealthState) MarkReady() {
	if state != nil {
		state.status.Store(ready)
	}
}

func (state *HealthState) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", state.handleHealth)
	mux.HandleFunc("/readyz", state.handleReady)
	return mux
}

func (state *HealthState) handleHealth(w http.ResponseWriter, _ *http.Request) {
	state.write(w, http.StatusOK, "running")
}

func (state *HealthState) handleReady(w http.ResponseWriter, _ *http.Request) {
	switch state.status.Load() {
	case starting:
		state.write(w, http.StatusServiceUnavailable, "starting")
	case ready:
		state.write(w, http.StatusOK, "ready")
	default:
		state.write(w, http.StatusServiceUnavailable, "unavailable")
	}
}

func (state *HealthState) write(w http.ResponseWriter, status int, value string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	body := map[string]any{
		"ok":          status < http.StatusBadRequest,
		"service":     "relay-worker",
		"environment": state.environment,
		"status":      value,
		"started_at":  state.started,
		"time":        timeutil.Now(),
	}
	if state.profile != "" {
		body["account_profile"] = state.profile
		if proof := state.proof.Load(); value == "ready" && proof != nil {
			body["profile_proof"] = *proof
		}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func ListenHealth(addr string, handler http.Handler) (net.Listener, *http.Server, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 2 * time.Second,
	}
	return listener, server, nil
}

func HealthCheckURL(rawURL string, expectedEnvironment ...string) func(context.Context) error {
	var env string
	if len(expectedEnvironment) > 0 {
		env = expectedEnvironment[0]
	}
	return ProfileHealthCheckURL(rawURL, env, "")
}

func ProfileHealthCheckURL(rawURL, environment, profile string) func(context.Context) error {
	check := ProfileBindingCheckURL(rawURL, environment, profile)
	return func(ctx context.Context) error { return check(ctx, "") }
}

func ProfileBindingCheckURL(rawURL, environment, profile string) func(context.Context, string) error {
	transport := &http.Transport{Proxy: nil}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return func(ctx context.Context, proof string) error {
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("worker health URL is invalid")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return errors.New("worker is not ready")
		}
		var body struct {
			Service     string `json:"service"`
			Environment string `json:"environment"`
			Profile     string `json:"account_profile"`
			Proof       string `json:"profile_proof"`
			Status      string `json:"status"`
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			return fmt.Errorf("decode worker health response: %w", err)
		}
		if body.Service != "relay-worker" || body.Status != "ready" {
			return errors.New("worker health response has unexpected identity or status")
		}
		if environment != "" && body.Environment != environment {
			return errors.New("worker environment does not match API environment")
		}
		if body.Profile != profile {
			return errors.New("worker account profile does not match API profile")
		}
		if proof != "" && body.Proof != proof {
			return errors.New("worker transport binding does not match API profile")
		}
		return nil
	}
}
