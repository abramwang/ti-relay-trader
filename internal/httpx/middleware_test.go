package httpx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNestedAccessLoggerUsesOneRequestID(t *testing.T) {
	for _, header := range []string{"", "client-request"} {
		var out bytes.Buffer
		log := RequestLogger(slog.New(slog.NewJSONHandler(&out, nil)))
		var id string
		h := log(log(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id = RequestID(r)
			w.WriteHeader(http.StatusConflict)
		})))
		req := httptest.NewRequest("GET", "/nested", nil)
		req.Header.Set("X-Request-ID", header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var event map[string]any
		if json.Unmarshal(out.Bytes(), &event) != nil || id == "" || header != "" && header != id ||
			event["request_id"] != id || rec.Header().Get("X-Request-ID") != id || event["status"] != float64(http.StatusConflict) {
			t.Fatalf("inconsistent access log: %s", out.String())
		}
	}
}
