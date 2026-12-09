package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoffDocumentsRemainAccessible(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	server := &portalServer{root: root, logger: slog.Default()}
	for _, test := range []struct {
		slug     string
		path     string
		expected string
	}{
		{"readme", "README.md", "新进程接手"},
		{"roadmap", "docs/ROADMAP.md", "优先级总览"},
		{"readme-history-20261209", "docs/README_HISTORY_20261209.md", "不是启动或交易指令"},
		{"roadmap-history-20261209", "docs/ROADMAP_HISTORY_20261209.md", "不作为部署、迁移或交易授权"},
	} {
		t.Run(test.slug, func(t *testing.T) {
			doc, ok := findDoc(test.slug)
			if !ok || doc.Path != test.path {
				t.Fatalf("unexpected document registration: %+v, found=%v", doc, ok)
			}
			response := httptest.NewRecorder()
			server.handleDoc(response, httptest.NewRequest(http.MethodGet, "/docs/"+test.slug, nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.expected) {
				t.Fatalf("document not rendered: status=%d, missing=%q", response.Code, test.expected)
			}
		})
	}

	index := httptest.NewRecorder()
	server.handleDocsIndex(index, httptest.NewRequest(http.MethodGet, "/docs", nil))
	for _, slug := range []string{"readme-history-20261209", "roadmap-history-20261209"} {
		if !strings.Contains(index.Body.String(), `href="/docs/`+slug+`"`) {
			t.Fatalf("history document missing from index: %s", slug)
		}
	}
}

func TestHandoffEntryPointsStayConcise(t *testing.T) {
	for _, test := range []struct {
		path     string
		maxLines int
	}{
		{"README.md", 120},
		{"docs/ROADMAP.md", 220},
	} {
		body, err := os.ReadFile(filepath.Join("../..", test.path))
		if err != nil {
			t.Fatal(err)
		}
		lines := len(strings.Split(strings.TrimSpace(string(body)), "\n"))
		if lines > test.maxLines {
			t.Errorf("%s has %d lines (budget %d); move detailed history to a topic document", test.path, lines, test.maxLines)
		}
	}
}
