package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
)

func TestVerifiedClosingQuotes(t *testing.T) {
	ids := make([]string, 201)
	for i := range ids {
		ids[i] = fmt.Sprintf("%06d.SZ", i+1)
	}
	var calls atomic.Int32
	var scenario atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		group := strings.Split(r.URL.Query().Get("security_ids"), ",")
		if len(group) > 200 {
			t.Errorf("oversized chunk: %d", len(group))
		}
		rows := make([]map[string]any, len(group))
		for i, id := range group {
			rows[i] = map[string]any{"security_id": id, "trade_date": 20261012, "close": "10.25", "open": 10}
		}
		switch scenario.Load() {
		case "duplicate":
			rows[1] = rows[0]
		case "adjusted":
			rows[0]["adjustment"] = "forward"
		case "intraday":
			rows[0]["frequency"] = "1m"
		case "fraction":
			rows[0]["trade_date"] = 20261012.5
		case "nan":
			rows[0]["close"] = "NaN"
		case "missing":
			delete(rows[0], "close")
		case "later_chunk":
			if len(group) == 1 {
				rows[0]["trade_date"] = 20261009
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": rows}); err != nil {
			t.Error(err)
		}
	}))
	defer upstream.Close()
	client, err := market.NewMeridianClient(config.MarketConfig{BaseURL: upstream.URL, TimeoutSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	s := Server{market: client}
	const day = "2026-10-12"
	got, err := s.verifiedClosingQuotes(t.Context(), ids, day)
	if err != nil || len(got) != len(ids) || got[ids[200]].last != 10.25 || calls.Load() != 2 {
		t.Fatalf("daily quote batch: count=%d requests=%d err=%v", len(got), calls.Load(), err)
	}
	for _, test := range []string{"duplicate", "adjusted", "intraday", "fraction", "nan", "missing", "later_chunk"} {
		scenario.Store(test)
		if quotes, err := s.verifiedClosingQuotes(t.Context(), ids, day); !errors.Is(err, ledger.ErrClosePriceUnavailable) || quotes != nil {
			t.Errorf("%s returned partial or unverified marks: %d %v", test, len(quotes), err)
		}
	}
}
