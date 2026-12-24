package orderflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

type SecuritiesCommandJournal interface {
	Get(context.Context, string, string, string) (ledger.SecuritiesCommandRecord, error)
	GetByMessage(context.Context, string, string) (ledger.SecuritiesCommandRecord, error)
	Register(context.Context, ledger.SecuritiesCommandIntent) (ledger.SecuritiesCommandRecord, bool, error)
	Claim(context.Context, ledger.SecuritiesCommandRecord) error
	Complete(context.Context, ledger.SecuritiesCommandRecord, string) error
}

type singleAttemptPublisher interface {
	PublishCommandBodyOnce(context.Context, string, []byte) (redisstream.CommandPublishResult, error)
}

func (s *Service) registeredProduction() bool {
	return s.commandJournal != nil && s.cfg.Service.Environment == config.EnvironmentProduction
}

func explicitCommandIDs(key, id string) bool {
	return key != "" && key == strings.TrimSpace(key) && id != "" && id == strings.TrimSpace(id)
}

func configuredCommandJournal(opts Options) (SecuritiesCommandJournal, error) {
	if !opts.Config.Service.SecuritiesCommandRegistration {
		if opts.CommandJournal != nil {
			return nil, errors.New("command journal supplied without explicit enablement")
		}
		return nil, nil
	}
	if !opts.Config.ValidSecuritiesRegistrationScope() {
		return nil, errors.New("invalid registered securities publication scope")
	}
	if _, ok := opts.Publisher.(singleAttemptPublisher); !ok {
		return nil, errors.New("single-attempt original-body publisher required")
	}
	if opts.Config.Service.Environment == config.EnvironmentProduction {
		if err := opts.Config.Validate(); err != nil {
			return nil, err
		}
		publisher, guarded := opts.Publisher.(interface {
			ProductionPublicationRoutes(config.Config) (map[string]ledger.SecuritiesProductionRoute, error)
		})
		repo, durable := opts.Ledger.(*ledger.Repository)
		if !guarded || !durable || opts.CommandJournal != nil {
			return nil, errors.New("production registration requires the bound publisher and ledger")
		}
		routes, err := publisher.ProductionPublicationRoutes(opts.Config)
		if err != nil {
			return nil, err
		}
		return repo.ProductionSecuritiesCommandStore(opts.Config.Database.ExpectedName, routes)
	}
	if opts.CommandJournal != nil {
		return opts.CommandJournal, nil
	}
	provider, ok := opts.Ledger.(interface {
		SecuritiesCommandStore(string) (*ledger.SecuritiesCommandStore, error)
	})
	if !ok {
		return nil, errors.New("durable securities command store required")
	}
	return provider.SecuritiesCommandStore(opts.Config.Database.ExpectedName)
}

func (s *Service) checkLegacyGateway(ctx context.Context, prefix string) error {
	if repo, ok := s.ledger.(interface {
		CheckLegacyGateway(context.Context, string) error
	}); ok && s.cfg.AccountProfile() == "" {
		return repo.CheckLegacyGateway(ctx, prefix)
	}
	return nil
}

func (s *Service) publishAndArchive(ctx context.Context, stream string, envelope redisstream.CommandEnvelope, role, account, gatewayOrder string) (redisstream.CommandPublishResult, error) {
	var p redisstream.CommandPublishResult
	send := func(writer LedgerWriter) error {
		var err error
		p, err = s.publisher.PublishCommand(ctx, stream, envelope)
		if err != nil {
			return err
		}
		return s.archiveCommand(ctx, writer, p, envelope, role, account, gatewayOrder)
	}
	if repo, ok := s.ledger.(interface {
		WithLegacySecuritiesPublication(context.Context, string, string, func(*ledger.Repository) error) error
	}); ok && s.cfg.AccountProfile() == "" {
		err := repo.WithLegacySecuritiesPublication(ctx, account, stream, func(tx *ledger.Repository) error {
			return send(tx)
		})
		return p, err
	}
	err := send(s.ledger)
	return p, err
}

func (s *Service) publishTradeCommand(ctx context.Context, stream string, envelope redisstream.CommandEnvelope, account, gatewayOrder string) (redisstream.CommandPublishResult, error) {
	return s.publishWithRegistration(ctx, stream, envelope, account, gatewayOrder, nil)
}

func (s *Service) publishWithRegistration(ctx context.Context, stream string, envelope redisstream.CommandEnvelope, account, gatewayOrder string, reservation *ledger.ConditionalRegistration) (redisstream.CommandPublishResult, error) {
	if reservation != nil && s.commandJournal == nil {
		return redisstream.CommandPublishResult{}, ErrTradingDisabled
	}
	if s.commandJournal == nil {
		return s.publishAndArchive(ctx, stream, envelope, redisstream.SuffixCmdTrade, account, gatewayOrder)
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return redisstream.CommandPublishResult{}, err
	}
	in := ledger.SecuritiesCommandIntent{Environment: string(s.cfg.Service.Environment), AccountID: account, StreamKey: stream, Action: envelope.Action, MessageID: envelope.MessageID, IdempotencyKey: envelope.IdempotencyKey, Body: string(body)}
	register := s.commandJournal.Register
	claimAtRegistration := reservation != nil && reservation.AccountBasis != nil
	if reservation != nil {
		store, ok := s.commandJournal.(*ledger.SecuritiesCommandStore)
		if !ok {
			return redisstream.CommandPublishResult{}, ErrTradingDisabled
		}
		register = func(ctx context.Context, i ledger.SecuritiesCommandIntent) (ledger.SecuritiesCommandRecord, bool, error) {
			if claimAtRegistration {
				return store.RegisterAndClaim(ctx, i, reservation)
			}
			return store.RegisterConditional(ctx, i, reservation)
		}
	} else if store, ok := s.commandJournal.(*ledger.SecuritiesCommandStore); ok && s.cfg.AccountProfile() == "" {
		register = store.RegisterLegacy
	}
	r, created, err := register(ctx, in)
	if errors.Is(err, ledger.ErrSecuritiesCommandConflict) {
		return redisstream.CommandPublishResult{}, fmt.Errorf("%w: registered command differs", ErrIdempotencyConflict)
	}
	if err != nil {
		return redisstream.CommandPublishResult{}, err
	}
	if !created {
		return redisstream.CommandPublishResult{}, fmt.Errorf("%w: original message_id=%s", ledger.ErrSecuritiesCommandUncertain, r.MessageID)
	}
	if claimAtRegistration {
		if r.DispatchedAt == nil {
			return redisstream.CommandPublishResult{}, ledger.ErrSecuritiesCommandUncertain
		}
	} else if err = s.commandJournal.Claim(ctx, r); err != nil {
		return redisstream.CommandPublishResult{}, fmt.Errorf("%w: dispatch claim not confirmed for message_id=%s: %v", ledger.ErrSecuritiesCommandUncertain, r.MessageID, err)
	}
	p, err := s.publisher.(singleAttemptPublisher).PublishCommandBodyOnce(ctx, stream, []byte(r.Body))
	if err != nil {
		return p, fmt.Errorf("%w: message_id=%s", ledger.ErrSecuritiesCommandUncertain, r.MessageID)
	}
	if p.StreamKey != stream || p.BodyBytes != len(r.Body) {
		return p, ledger.ErrSecuritiesCommandUncertain
	}
	if err = s.commandJournal.Complete(ctx, r, p.StreamID); err != nil {
		return p, fmt.Errorf("%w: publication receipt not committed for message_id=%s: %v", ledger.ErrSecuritiesCommandUncertain, r.MessageID, err)
	}
	return p, nil
}

func registeredRaw(r ledger.SecuritiesCommandRecord) ledger.RawStreamMessage {
	var w redisstream.CommandEnvelope
	_ = json.Unmarshal([]byte(r.Body), &w)
	id := ""
	if r.StreamID != nil {
		id = *r.StreamID
	}
	return ledger.RawStreamMessage{StreamRef: ledger.StreamRef{Key: r.StreamKey, ID: id}, SourceRef: ledger.SourceRef{OriginMessageID: r.MessageID, RequestID: w.RequestID, CorrelationID: w.CorrelationID, IdempotencyKey: r.IdempotencyKey}, Action: r.Action, AccountID: r.AccountID, BodyText: r.Body, Body: json.RawMessage(r.Body)}
}

func registeredCommandMetadata(r ledger.SecuritiesCommandRecord) (commandReceiptMetadata, error) {
	if r.State != "published" || r.StreamID == nil {
		return commandReceiptMetadata{}, fmt.Errorf("%w: message_id=%s state=%s", ledger.ErrSecuritiesCommandUncertain, r.MessageID, r.State)
	}
	return metadataFromArchivedCommand(registeredRaw(r), r.IdempotencyKey, ""), nil
}

func (s *Service) registeredCancelReplay(ctx context.Context, req trading.CancelOrderRequest) (CancelOrderResult, bool, error) {
	if s.commandJournal == nil {
		return CancelOrderResult{}, false, nil
	}
	r, err := s.commandJournal.Get(ctx, req.AccountID, redisstream.ActionOrderCancel, req.IdempotencyKey)
	if errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
		return CancelOrderResult{}, false, nil
	}
	if err != nil {
		return CancelOrderResult{}, true, err
	}
	old, err := archivedCancelRequest(registeredRaw(r))
	if err != nil {
		return CancelOrderResult{}, true, err
	}
	if !sameCancelOrder(old, req) {
		return CancelOrderResult{}, true, ErrIdempotencyConflict
	}
	m, err := registeredCommandMetadata(r)
	if err != nil {
		return CancelOrderResult{}, true, err
	}
	order, err := s.ledger.GetOrder(ctx, req.AccountID, req.GatewayOrderID)
	if err != nil {
		return CancelOrderResult{}, true, err
	}
	return CancelOrderResult{AccountID: req.AccountID, Action: redisstream.ActionOrderCancel, Order: order, CancelID: old.CancelID, MessageID: m.MessageID, StreamKey: m.StreamKey, StreamID: m.StreamID, IdempotencyKey: m.IdempotencyKey, RequestID: m.RequestID, Published: m.Published, Replayed: true}, true, nil
}

func (s *Service) checkRegisteredBatch(ctx context.Context, req trading.BatchSubmitOrderRequest) error {
	if s.commandJournal == nil {
		return nil
	}
	r, err := s.commandJournal.Get(ctx, req.AccountID, redisstream.ActionOrderBatchSubmit, req.IdempotencyKey)
	if errors.Is(err, ledger.ErrSecuritiesCommandNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	payload, err := archivedCommandPayload(registeredRaw(r))
	if err != nil {
		return err
	}
	var old trading.BatchSubmitOrderRequest
	if json.Unmarshal(payload, &old) != nil || len(old.Orders) != len(req.Orders) {
		return ErrIdempotencyConflict
	}
	for i := range old.Orders {
		if !sameSubmitOrderRequests(old.Orders[i], req.Orders[i]) {
			return ErrIdempotencyConflict
		}
	}
	return nil
}
