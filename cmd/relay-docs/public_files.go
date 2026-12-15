package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

//go:embed public-sdk.sha256
var sdkManifest string

func (s *portalServer) bindPublicFiles(mux *http.ServeMux) {
	s.publicFiles = loadPublicFiles(s.root, sdkManifest)
	mux.HandleFunc("GET /docs", s.handleDocsIndex)
	mux.HandleFunc("GET /docs/", s.handleDoc)
	mux.HandleFunc("GET /tests", s.handleDoc)
	for _, prefix := range []string{"/raw/", "/sdk/", "/assets/"} {
		mux.HandleFunc("GET "+prefix, s.servePublicFile)
	}
}

// Resolve only registered names, once at startup. No request is allowed to
// open a path in the checkout, even if files change while the service runs.
func loadPublicFiles(dir, manifest string) map[string][]byte {
	files := make(map[string][]byte)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return files
	}
	defer root.Close()
	for _, doc := range docs {
		if data, ok := readPublicFile(root, doc.Path); ok {
			files["/raw/"+doc.Path] = data
		}
	}
	for _, line := range strings.Split(manifest, "\n") {
		digest, name, ok := strings.Cut(line, "  ")
		if !ok || len(digest) != 64 || path.Base(name) != name ||
			!strings.HasPrefix(name, "relay-sdk-") || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		data, ok := readPublicFile(root, "public/sdk/"+name)
		if !ok || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
			continue
		}
		files["/sdk/"+name] = data
		files["/sdk/"+name+".sha256"] = []byte(line + "\n")
	}
	return files
}

func readPublicFile(root *os.Root, name string) ([]byte, bool) {
	if !fs.ValidPath(name) || strings.Contains(name, "\\") {
		return nil, false
	}
	// Reject links to *other* files in the same root as well as escapes.
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() {
			return nil, false
		}
	}
	const limit = 8 << 20
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, false
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !os.SameFile(info, current) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	return data, err == nil && int64(len(data)) == info.Size()
}

func (s *portalServer) servePublicFile(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Path
	name := path.Base(key)
	data, ok := s.publicFiles[key]
	if key == "/assets/"+name {
		var err error
		data, err = portalAssets.ReadFile("web/static/" + name)
		ok = err == nil
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case strings.HasPrefix(key, "/raw/"), strings.HasSuffix(key, ".sha256"):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	case strings.HasPrefix(key, "/sdk/"):
		w.Header().Set("Content-Type", "application/gzip")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
