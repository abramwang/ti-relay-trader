package redisstream

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestBaselineHistoryRechecksEveryRetainedBody(t *testing.T) {
	ctx := t.Context()
	c := localReceiptRedis(t)
	conn := c.Conn()
	defer conn.Close()
	const key = "fixture:reply"
	const n = 260
	digest := sha256.New()
	for i := 1; i <= n; i++ {
		fmt.Fprintf(digest, "%d-0:%s\n", i, profileDigest("original"))
	}
	p := streamHistoryProof{
		boundary: ProfileHistory{Stream: key, RetainedFrom: "1-0", Tail: "260-0", Rows: n},
		digest:   "full-archive", retained: hex.EncodeToString(digest.Sum(nil)),
	}
	for _, tc := range []struct {
		body         string
		extra, valid bool
	}{{"original", false, true}, {"modified", false, false}, {"original", true, false}} {
		pipe := c.Pipeline()
		pipe.Del(ctx, key)
		for i := 1; i <= n; i++ {
			fields := map[string]any{"body": "original"}
			if i == 257 {
				fields["body"] = tc.body
				if tc.extra {
					fields["unexpected"] = "field"
				}
			}
			pipe.XAdd(ctx, &redis.XAddArgs{Stream: key, ID: fmt.Sprintf("%d-0", i), Values: fields})
		}
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if p.recheck(ctx, conn) != tc.valid {
			t.Fatalf("unexpected verification for %+v", tc)
		}
	}
}
