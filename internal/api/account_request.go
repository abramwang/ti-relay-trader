package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"ti-relay-trader/internal/ledger"
)

func routingOverride(key string) bool {
	switch strings.ToLower(key) {
	case "environment", "env", "broker_id", "gateway_id", "redis_profile", "profile", "asset_class", "stream_prefix":
		return true
	}
	return false
}

func requestAccountID(w http.ResponseWriter, r *http.Request) (string, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", false
	}
	for key := range q {
		if routingOverride(key) || (strings.EqualFold(key, "account_id") && (key != "account_id" || len(q[key]) != 1)) {
			return "", false
		}
	}
	if id := r.PathValue("account"); id != "" {
		if q.Has("account_id") || strings.ContainsAny(id, "/%") {
			return "", false
		}
		// Refresh takes trade_date from the query only. An empty JSON object
		// is accepted for existing clients but cannot override the path.
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			if err != nil {
				return "", false
			}
			if len(bytes.TrimSpace(body)) != 0 {
				var empty map[string]json.RawMessage
				if json.Unmarshal(body, &empty) != nil || empty == nil || len(empty) != 0 {
					return "", false
				}
			}
		}
		return id, true
	}
	if r.Method != http.MethodPost {
		id := q.Get("account_id")
		return id, id != "" && strings.TrimSpace(id) == id
	}
	if q.Has("account_id") {
		return "", false
	}
	limit := int64(1 << 20)
	if strings.HasPrefix(r.URL.Path, "/v1/admin/") {
		limit = 16 << 10
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || ledger.ValidateCurrentBaselineSourceJSON(body) != nil {
		return "", false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return "", false
	}
	for key := range fields {
		if routingOverride(key) || (strings.EqualFold(key, "account_id") && key != "account_id") {
			return "", false
		}
	}
	var id string
	if json.Unmarshal(fields["account_id"], &id) != nil || id == "" || strings.TrimSpace(id) != id {
		return "", false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return id, true
}
