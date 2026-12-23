package redisstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// Zero is the original history-only review. Never fill missing IDs with
// the most recent successful page, even for the same account and action.
type TestBaselineSampleIDs struct {
	Asset, Positions, Orders, Fills string
}

func (ids TestBaselineSampleIDs) Valid() bool {
	if ids == (TestBaselineSampleIDs{}) {
		return true
	}
	if ids.Asset == "" || ids.Positions == "" || (ids.Orders == "") != (ids.Fills == "") {
		return false
	}
	seen := map[string]bool{}
	for _, id := range []string{ids.Asset, ids.Positions, ids.Orders, ids.Fills} {
		if id == "" {
			continue
		}
		if !refreshID.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type TestBaselineSample struct {
	Queries                   []TestSampleQuery `json:"queries"`
	Window                    *TestSampleWindow `json:"window"`
	PageCoverageVerified      bool              `json:"page_coverage_verified"`
	EconomicInclusionVerified bool              `json:"economic_inclusion_verified"`
}

type TestSampleWindow struct {
	FirstSentAt    time.Time                 `json:"first_sent_at"`
	LastReceivedAt time.Time                 `json:"last_received_at"`
	AsOf           time.Time                 `json:"ledger_as_of"`
	During         ledger.TestSampleActivity `json:"during"`
	After          ledger.TestSampleActivity `json:"after"`
}

type TestSampleQuery struct {
	Resource        string     `json:"resource"`
	MessageID       string     `json:"message_id"`
	CommandID       string     `json:"command_entry_id,omitempty"`
	FirstID         string     `json:"first_reply_entry_id,omitempty"`
	LastID          string     `json:"last_reply_entry_id,omitempty"`
	Pages           int        `json:"archive_pages"`
	ReplayedPages   int        `json:"replayed_pages,omitempty"`
	Rows            *int       `json:"completed_rows"`
	SentAt          *time.Time `json:"sent_at,omitempty"`
	FirstReceived   *time.Time `json:"first_received_at,omitempty"`
	LastReceived    *time.Time `json:"last_received_at,omitempty"`
	PagesSHA256     string     `json:"pages_sha256,omitempty"`
	PageIndices     string     `json:"page_indices,omitempty"`
	SessionMatch    bool       `json:"all_pages_match_heartbeat_session"`
	DayMatch        bool       `json:"all_pages_match_heartbeat_day"`
	GenerationMatch bool       `json:"all_pages_match_heartbeat_generation"`
	Retained        bool       `json:"retained_bytes_matched"`
	Problem         string     `json:"problem,omitempty"`
	source          sampleContext
	sequence        ledger.BaselinePageSequence
	LogicalPages    []EntryEnvelope `json:"-"`
	Received        []time.Time     `json:"-"`
}

func readBaselineSample(ctx context.Context, q *ledger.TestReceiptQuery, cfg config.Config, ids TestBaselineSampleIDs, asOf time.Time, summaries sampleSummaries) (*TestBaselineSample, error) {
	sample := &TestBaselineSample{}
	w := TestSampleWindow{AsOf: asOf}
	complete := true
	var bytes int64
	for _, key := range []struct{ resource, id string }{
		{"asset", ids.Asset}, {"positions", ids.Positions}, {"orders", ids.Orders}, {"fills", ids.Fills},
	} {
		if key.id == "" {
			continue
		}
		x := TestSampleQuery{Resource: key.resource, MessageID: key.id}
		a, found, err := summaries.lookup(ctx, q, key.id)
		if err != nil {
			return nil, err
		}
		bytes += a.Bytes
		switch {
		case !found:
			x.Problem = "sample_command_unverified"
		case bytes > 64<<20 || a.Pages > 100000:
			return nil, ledger.ErrCurrentBaselineLimit
		default:
			x.inspect(ctx, q, cfg, a, asOf)
		}
		sample.Queries = append(sample.Queries, x)
		if x.Problem != "" {
			complete = false
			continue
		}
		if w.FirstSentAt.IsZero() || x.SentAt.Before(w.FirstSentAt) {
			w.FirstSentAt = *x.SentAt
		}
		if x.LastReceived.After(w.LastReceivedAt) {
			w.LastReceivedAt = *x.LastReceived
		}
	}
	if complete {
		var err error
		w.During, w.After, err = q.SampleActivity(ctx, w.FirstSentAt, w.LastReceivedAt)
		if err != nil {
			return nil, err
		}
		sample.Window = &w
	}
	return sample, nil
}

func (x *TestSampleQuery) inspect(ctx context.Context, q *ledger.TestReceiptQuery, cfg config.Config, a ledger.TestSampleArchive, asOf time.Time) {
	day := timeutil.InBusinessLocation(asOf).Format(time.DateOnly)
	guard := querySessionGuard{requestID: a.RequestID, tradeDate: a.TradeDate}
	x.Pages = a.Pages
	if a.TradeDate != "" && a.TradeDate != strings.ReplaceAll(day, "-", "") {
		x.Problem = "sample_request_day_mismatch"
		return
	}
	h := sha256.New()
	observe := func(sent time.Time, e EntryEnvelope) bool {
		if timeutil.InBusinessLocation(sent).Format(time.DateOnly) != day ||
			timeutil.InBusinessLocation(e.ProducedAt).Format(time.DateOnly) != day ||
			e.ProducedAt.After(asOf) || !x.observePage(e) {
			return false
		}
		if x.FirstID == "" {
			x.FirstID = e.StreamID
		}
		x.LogicalPages = append(x.LogicalPages, e)
		fmt.Fprintf(h, "%s:%s\n", e.StreamID, profileDigest(e.BodyText))
		return true
	}
	var r TestQueryReport
	if !inspectArchivedQuery(ctx, q, cfg, NewStreams(cfg.Accounts[0].StreamPrefix), "", x.Resource, guard, &r, observe) ||
		r.Receipt == nil || r.MessageID != x.MessageID {
		x.Problem = "sample_command_unverified"
		return
	}
	x.CommandID = r.CommandID
	x.Received = r.received
	x.ReplayedPages = r.replays
	x.PageIndices = x.sequence.State()
	sent := parseTime(r.Receipt.Command.SentAt)
	switch {
	case x.PageIndices == "conflict":
		x.Problem = "sample_page_index_conflict"
	case r.Pages+r.replays != a.Pages:
		x.Problem = "sample_reply_index_mismatch"
	case r.State != "completed" || r.Rows == nil || x.FirstID == "":
		x.Problem = "sample_query_" + r.State
		if r.Problem != "" {
			x.Problem = "sample_" + r.Problem
		}
	case a.CommandArchivedAt.Before(sent) || a.CommandArchivedAt.After(asOf) || a.FirstReceivedAt.Before(sent) ||
		a.LastReceivedAt.After(asOf):
		x.Problem = "sample_clock_inconsistent"
	default:
		x.Rows, x.LastID = r.Rows, r.ReplyID
		x.SentAt, x.FirstReceived, x.LastReceived = &sent, &a.FirstReceivedAt, &a.LastReceivedAt
		x.PagesSHA256 = hex.EncodeToString(h.Sum(nil))
	}
}

type sampleContext struct {
	Session    string `json:"counter_session_id"`
	Day        string `json:"trade_date"`
	Generation int64  `json:"connection_generation"`
}

// These are optional on Huaxin replies. A later heartbeat cannot supply
// missing page identity. Conflicting identities are not a usable sample.
func sampleIdentity(raw []byte) (sampleContext, *int64, bool) {
	var body struct {
		sampleContext
		Payload sampleContext `json:"payload"`
		Adapter sampleContext `json:"adapter_context"`
		Chunk   struct {
			Index *int64 `json:"index"`
		} `json:"chunk"`
	}
	if ledger.ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &body) != nil {
		return sampleContext{}, nil, false
	}
	var page sampleContext
	for _, f := range []sampleContext{body.sampleContext, body.Payload, body.Adapter} {
		if f.Session != "" {
			if page.Session != "" && page.Session != f.Session {
				return sampleContext{}, nil, false
			}
			page.Session = f.Session
		}
		if f.Day != "" {
			d, err := parseCompactTradeDate(f.Day)
			if err != nil || page.Day != "" && page.Day != d.Format(time.DateOnly) {
				return sampleContext{}, nil, false
			}
			page.Day = d.Format(time.DateOnly)
		}
		if f.Generation != 0 {
			if f.Generation < 0 || page.Generation != 0 && page.Generation != f.Generation {
				return sampleContext{}, nil, false
			}
			page.Generation = f.Generation
		}
	}
	return page, body.Chunk.Index, true
}

func (x *TestSampleQuery) observePage(e EntryEnvelope) bool {
	page, index, ok := sampleIdentity([]byte(e.BodyText))
	if !ok || !x.sequence.Observe(index) {
		return false
	}
	if x.FirstID == "" {
		x.source = page
	} else if x.source != page {
		return false
	}
	return true
}

func (r *TestBaselineSources) checkSample() {
	retained := func(role, id string) bool {
		for _, h := range r.History {
			if !strings.HasSuffix(h.Stream, ":"+role) || h.Rows == 0 || h.Digest == "" ||
				(h.Problem != "" && h.Problem != "earlier_archive_not_in_redis" && h.Problem != "checkpoint_has_errors") {
				continue
			}
			from, e1 := ledger.CompareCurrentBaselineStreamIDs(id, h.RetainedFrom)
			to, e2 := ledger.CompareCurrentBaselineStreamIDs(id, h.Tail)
			return e1 == nil && e2 == nil && from >= 0 && to <= 0
		}
		return false
	}
	for i := range r.Sample.Queries {
		x := &r.Sample.Queries[i]
		if x.Problem == "" {
			x.Retained = retained(SuffixCmdQuery, x.CommandID) && retained(SuffixReply, x.FirstID) && retained(SuffixReply, x.LastID)
			x.SessionMatch = x.source.Session != "" && x.source.Session == r.CounterSessionID
			x.DayMatch = x.source.Day != "" && x.source.Day == r.TradeDate
			x.GenerationMatch = x.source.Generation > 0 && x.source.Generation == r.ConnectionGeneration
			switch {
			case !x.Retained:
				x.Problem = "sample_history_unverified"
			case x.source.Session != "" && r.CounterSessionID != "" && !x.SessionMatch,
				x.source.Day != "" && r.TradeDate != "" && !x.DayMatch,
				x.source.Generation > 0 && r.ConnectionGeneration > 0 && !x.GenerationMatch:
				x.Problem = "sample_reply_context_conflict"
			case !x.SessionMatch || !x.DayMatch || !x.GenerationMatch:
				x.Problem = "sample_reply_context_unverified"
			case x.PageIndices != "contiguous":
				x.Problem = "sample_page_indices_unverified"
			}
		}
		if x.Problem != "" {
			r.Problems = append(r.Problems, x.Resource+":"+x.Problem)
		}
	}
	if w := r.Sample.Window; w != nil {
		if w.During != (ledger.TestSampleActivity{}) {
			r.Problems = append(r.Problems, "activity_during_sample")
		}
		if w.After != (ledger.TestSampleActivity{}) {
			r.Problems = append(r.Problems, "activity_after_sample")
		}
	}
}
