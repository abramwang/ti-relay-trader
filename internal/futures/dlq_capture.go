package futures

import "context"

// DLQ ingress preserves evidence only. Neither a valid envelope nor a standard
// trade event inside its body may grant permission or complete a business result.
func (s *StreamStore) DLQCheckpoint(ctx context.Context, c StreamConfig) (HeartbeatCheckpoint, error) {
	if err := validateRawCapture(c, "dlq"); err != nil {
		return HeartbeatCheckpoint{}, err
	}
	return s.captureCheckpoint(ctx, c)
}

func (s *StreamStore) OpenDLQCapture(ctx context.Context, c StreamConfig, expected HeartbeatCheckpoint, target TestQueryTarget) (StreamHandle, error) {
	if err := validateRawCapture(c, "dlq"); err != nil {
		return StreamHandle{}, err
	}
	if target.Validate() != nil || target.SourceID != c.SourceID {
		return StreamHandle{}, ErrStreamIdentity
	}
	if err := validateCaptureCheckpoint(expected); err != nil {
		return StreamHandle{}, err
	}
	return s.openBound(ctx, c, &expected, &target)
}

func verifyRawCaptureTransport(ctx context.Context, p *TestQueryPublisher, role string) error {
	switch role {
	case "reply":
		return p.verifyTransportStream(ctx, "cmd.query")
	case "event":
		return p.verifyTransportStream(ctx, "cmd.trade")
	case "dlq":
		// Either input lane can produce diagnostics. Verify both existing groups
		// without consuming, acknowledging or recreating either one.
		if err := p.verifyTransportStream(ctx, "cmd.query"); err != nil {
			return err
		}
		return p.verifyTransportStream(ctx, "cmd.trade")
	default:
		return ErrStreamIdentity
	}
}
