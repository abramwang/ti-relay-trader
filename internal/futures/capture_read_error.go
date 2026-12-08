package futures

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"
)

// Only errors at an actual read-only Redis call qualify. A database commit
// error or an unknown command publication must never enter this retry path.
type captureReadError struct {
	stage, reason string
	retry         bool
	cause         error
}

func (e *captureReadError) Error() string { return e.stage + ": " + e.reason }
func (e *captureReadError) Unwrap() error { return e.cause }

func redisCaptureReadError(stage string, err error) error {
	if err == nil {
		return nil
	}
	e := &captureReadError{stage: stage, reason: "redis_read_failed", cause: err}
	var network net.Error
	var dial *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		e.reason = "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		e.reason, e.retry = "redis_read_timeout", true
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.EPIPE):
		e.reason, e.retry = "redis_connection_interrupted", true
	case errors.As(err, &dial) && dial.Op == "dial" && dial.Net == "unix" && errors.Is(err, syscall.ENOENT):
		e.reason, e.retry = "redis_connection_interrupted", true
	}
	return e
}
