package redisstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// One reader owns one bounded proof, not pages, account balances or a
// validity verdict. CLI evidence collection deliberately always starts cold.
func NewSimulationDayReader(cfg config.Config, account string, verify func(context.Context, string) error) func(context.Context) (TestBaselineSources, error) {
	var mu sync.Mutex
	var proof baselineHistoryProof
	return func(ctx context.Context) (TestBaselineSources, error) {
		mu.Lock()
		defer mu.Unlock()
		return reviewBaselineSources(ctx, cfg, account, TestBaselineSampleIDs{}, true, verify, &proof)
	}
}

type baselineHistoryProof struct {
	source  string
	ids     TestBaselineSampleIDs
	archive ledger.TestArchiveProof
	streams map[string]streamHistoryProof
	samples sampleSummaries
}

// Only aggregate counts and timestamps. Look up the original request,
// global reply identity conflicts, individual pages and checkpoint every time.
type sampleSummaries map[string]ledger.TestSampleArchive

func (m sampleSummaries) lookup(ctx context.Context, q *ledger.TestReceiptQuery, id string) (ledger.TestSampleArchive, bool, error) {
	if a, ok := m[id]; ok {
		return a, true, nil
	}
	a, found, err := q.SampleArchive(ctx, id)
	if err == nil && found && len(m) < 5 {
		m[id] = a
	}
	return a, found, err
}

type streamHistoryProof struct {
	boundary         ProfileHistory
	digest, retained string
	earlier          int64
}

func (p baselineHistoryProof) recheck(ctx context.Context, conn *redis.Conn, cfg config.Config) bool {
	for key, stream := range p.streams {
		command := strings.HasSuffix(key, ":"+SuffixCmdTrade) || strings.HasSuffix(key, ":"+SuffixCmdQuery)
		h := baselineHistoryBoundary(ctx, conn, cfg, key, command)
		if h != stream.boundary || !stream.recheck(ctx, conn) {
			return false
		}
	}
	return len(p.streams) == 5
}

// Replaying the exact Redis bytes is essential: even identical head, length
// and tail do not rule out a rebuilt stream with a changed middle entry.
func (p streamHistoryProof) recheck(ctx context.Context, conn *redis.Conn) bool {
	h := p.boundary
	if h.Problem != "" || p.digest == "" || p.retained == "" {
		return false
	}
	const batch = 256
	digest := sha256.New()
	cursor := "0-0"
	for left := h.Rows; left > 0; {
		response, err := conn.Do(ctx, "XREAD", "COUNT", batch, "STREAMS", h.Stream, cursor).Result()
		if err != nil {
			return false
		}
		page, err := decodeLedgerRead(h.Stream, cursor, batch, response)
		if err != nil || len(page) == 0 || int64(len(page)) > left {
			return false
		}
		for _, row := range page {
			fmt.Fprintf(digest, "%s:%x\n", row.EntryID, sha256.Sum256(row.Body))
			cursor = row.EntryID
		}
		left -= int64(len(page))
	}
	return (h.Rows == 0 || cursor == h.Tail) && hex.EncodeToString(digest.Sum(nil)) == p.retained
}
