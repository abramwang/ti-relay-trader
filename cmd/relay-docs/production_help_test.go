package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	relayconfig "ti-relay-trader/internal/config"
)

func TestProductionHelpDoesNotReadProjectNotes(t *testing.T) {
	server := &portalServer{root: t.TempDir()}
	server.cfg.Service.Environment = relayconfig.EnvironmentProduction
	for _, name := range []string{"README.md", "docs/PYTHON_SDK.md", "docs/TRADING_API_SCHEMA.md", "tests/README.md", "docs/OPERATIONS.md"} {
		target := filepath.Join(server.root, name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("internal-only-fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	server.bindPublicFiles(mux)
	check := func(target string, status int) string {
		t.Helper()
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest("GET", target, nil))
		body := resp.Body.String()
		if resp.Code != status || strings.Contains(body, "internal-only-fixture") || strings.Contains(body, server.root) {
			t.Fatalf("unexpected %s response (status %d)", target, resp.Code)
		}
		return body
	}
	index := check("/docs", 200)
	if strings.Contains(index, "/docs/operations") || len(publicGuides) != 4 {
		t.Fatal("unexpected public catalog")
	}
	for _, guide := range publicGuides {
		page := check("/docs/"+guide.Slug, 200)
		raw := check("/raw/"+guide.Path, 200)
		if !strings.Contains(index, "/docs/"+guide.Slug) || !strings.Contains(page, "/raw/"+guide.Path) || !strings.HasPrefix(raw, "# ") {
			t.Fatalf("incomplete published guide: %s", guide.Slug)
		}
	}
	check("/tests", 200)
	for _, path := range []string{"/tree", "/docs/operations", "/raw/docs/OPERATIONS.md", "/raw/docs/ROADMAP.md", "/assets/readme.md"} {
		check(path, 404)
	}
}
