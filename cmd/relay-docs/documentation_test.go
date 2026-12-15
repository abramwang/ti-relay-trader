package main

import (
	"crypto/sha256"
	"fmt"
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
	mux := http.NewServeMux()
	server.bindPublicFiles(mux)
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
			doc, ok := server.findDoc(test.slug)
			if !ok || doc.Path != test.path {
				t.Fatalf("unexpected document registration: %+v, found=%v", doc, ok)
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/docs/"+test.slug, nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.expected) {
				t.Fatalf("document not rendered: status=%d, missing=%q", response.Code, test.expected)
			}
		})
	}

	index := httptest.NewRecorder()
	mux.ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/docs", nil))
	for _, slug := range []string{"readme-history-20261209", "roadmap-history-20261209"} {
		if !strings.Contains(index.Body.String(), `href="/docs/`+slug+`"`) {
			t.Fatalf("history document missing from index: %s", slug)
		}
	}
}

func TestPortalOnlyServesRegisteredResources(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "public fixture")
	write("tests/README.md", "test guide")
	write("tests/internal.txt", "private fixture")
	write("private.md", "private fixture")
	write("docs/private.md", "private fixture")
	write("public/sdk/relay-sdk-9.9.9.tar.gz", "private fixture")
	if err := os.Symlink("../private.md", filepath.Join(root, "docs/ROADMAP.md")); err != nil {
		t.Fatal(err)
	}
	server := &portalServer{root: root, logger: slog.Default()}
	mux := http.NewServeMux()
	mux.HandleFunc("/", server.handleHome)
	server.bindPublicFiles(mux)
	write("README.md", "private fixture")
	check := func(method, url string, code int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, url, nil))
		body := w.Body.String()
		if w.Code != code || !strings.Contains(body, want) || strings.Contains(body, root) ||
			strings.Contains(body, "private fixture") || strings.Contains(body, "internal.txt") {
			t.Fatalf("%s %s: status=%d, expected %d and public content only", method, url, w.Code, code)
		}
	}
	check("GET", "/docs/readme", 200, "public fixture")
	check("GET", "/raw/README.md", 200, "public fixture")
	check("GET", "/tests", 200, "test guide")
	check("GET", "/assets/trade-terminal.css?v=fixture", 200, "{")
	check("GET", "/docs", 200, "/docs/readme")
	check("POST", "/raw/README.md", 404, "")
	for _, url := range []string{"/tree", "/docs/roadmap", "/raw/docs/ROADMAP.md", "/raw/private.md",
		"/raw/docs/private.md", "/raw/tests/internal.txt", "/raw/docs%2fprivate.md", "/raw/", "/assets/",
		"/assets/portal.html", "/sdk/", "/sdk/relay-sdk-9.9.9.tar.gz", "/raw/public/sdk/relay-sdk-9.9.9.tar.gz"} {
		check("GET", url, 404, "")
	}

	const name = "relay-sdk-0.0.0.tar.gz"
	const archive = "fixture archive"
	manifest := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(archive)), name)
	write("public/sdk/"+name, archive)
	write("public/sdk/"+name+".sha256", "private fixture")
	server.publicFiles = server.loadPublicFiles(manifest)
	check("GET", "/sdk/"+name, 200, archive)
	check("GET", "/sdk/"+name+".sha256", 200, manifest)
	check("HEAD", "/sdk/"+name, 200, "")
	write("public/sdk/"+name, "different archive")
	server.publicFiles = server.loadPublicFiles(manifest)
	check("GET", "/sdk/"+name, 404, "")
	check("GET", "/sdk/"+name+".sha256", 404, "")
}

func TestPublicFilesRejectLinkedDirectories(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "ROADMAP.md"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	if len((&portalServer{root: root}).loadPublicFiles("")) != 0 {
		t.Fatal("linked directory included in public files")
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
