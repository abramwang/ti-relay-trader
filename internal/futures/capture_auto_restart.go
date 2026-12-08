package futures

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Only the receiver's committed continuity proof can advance a configured
// transport. This is not discovery from an arbitrary Redis or heartbeat.
func registeredCaptureTarget(ctx context.Context, db *sql.DB, scope CommandScope, target TestQueryTarget, serviceID string) (TestQueryTarget, error) {
	if db == nil || scope.validate() != nil || scope.Route.Env != "test" {
		return target, ErrStreamIdentity
	}
	for _, v := range []string{target.SourceID, target.Epoch, target.Group} {
		if !validID(v) || len(v) > 128 {
			return target, ErrStreamIdentity
		}
	}
	if len(target.ServerRunID) != 40 || strings.Trim(target.ServerRunID, "0123456789abcdef") != "" {
		return target, ErrStreamIdentity
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return target, err
	}
	defer tx.Rollback()
	var id, run string
	var same bool
	err = tx.QueryRowContext(ctx, `SELECT service_id,binding_json->>'server_run_id',
        binding_json-'server_run_id'=($2::jsonb-'server_run_id')
        FROM futures_capture_services WHERE route_key=$1`, string(commandRouteBytes(scope.Route)), captureBinding(scope, target)).Scan(&id, &run, &same)
	if err == sql.ErrNoRows {
		return target, nil // First adoption still uses the explicit bootstrap.
	}
	if err != nil {
		return target, err
	}
	if !same || (serviceID != "" && serviceID != id) || len(run) != 40 || strings.Trim(run, "0123456789abcdef") != "" {
		return target, ErrStreamIdentity
	}
	next := target
	next.ServerRunID = run
	proven, err := registeredCaptureRunTransition(ctx, tx, scope, next, target.ServerRunID)
	if err != nil {
		return target, err
	}
	if !proven {
		return target, ErrStreamIdentity
	}
	return next, tx.Commit()
}

// A joined storage/ownership/projection failure must not be hidden by a
// simultaneous transport change. Cancellation of the peer lane is expected.
func onlyCaptureBindingFailure(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		if len(joined.Unwrap()) == 0 {
			return false
		}
		for _, e := range joined.Unwrap() {
			if !onlyCaptureBindingFailure(e) {
				return false
			}
		}
		return true
	}
	return err == ErrQueryPublishGate || err == context.Canceled
}

func runRestartAwareCapture(ctx context.Context, source *TestStreamSource, store *StreamStore, verifier *TestQueryPublisher, c CaptureServiceConfig, emit func(ResidentCaptureProgress) error) error {
	if store == nil || emit == nil {
		return ErrStreamIdentity
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	target, err := registeredCaptureTarget(readCtx, store.db, c.Scope, c.Target, c.ServiceID)
	cancel()
	if err != nil {
		return err
	}
	c.Target = target
	for {
		// Copy the verifier, not its live shared target. Each run's projectors
		// retain the binding under which that run acquired ownership.
		p := *verifier
		p.target = c.Target
		err = followTestPairMode(ctx, source, store, &p, DefaultResidentCaptureOptions(), c.InitialCheckpoints, emit, c.ProjectLocalEvents, &c)
		if ctx.Err() != nil || !errors.Is(err, ErrQueryPublishGate) || !onlyCaptureBindingFailure(err) {
			return err
		}
		// Both lanes and the health lease are stopped before this transaction.
		// Reconcile rejects unchanged run_id, changed epoch/group, lost bytes,
		// unknown publication or an active receiver; it never writes Redis.
		reviewCtx, done := context.WithTimeout(ctx, time.Minute)
		next, review, reviewErr := ReconcileTestCaptureRestart(reviewCtx, store, source, c)
		done()
		if reviewErr != nil {
			return errors.Join(err, reviewErr)
		}
		if err := emit(ResidentCaptureProgress{Mode: "test_capture_service", Phase: "redis_restart_reconciled", At: time.Now().UTC(), SourceID: source.String(), RestartReview: &review}); err != nil {
			return err
		}
		c = next
	}
}
