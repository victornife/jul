// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/respwriter"
)

// staticHandler serves files from a directory, confined by os.Root so that no
// request path can escape the configured root (path traversal protection).
type staticHandler struct {
	root         *os.Root
	rootPath     string
	index        []string
	tryFiles     []string
	dirListing   bool
	allowHidden  bool
	mimePolicy   *config.MIMEConfig
	cacheControl string
	errPages     *ErrorPages

	// precompressed serves sidecar .br/.gz files when present and acceptable;
	// precompressEncoders is the subset of {br,gzip} to consider.
	precompressed       bool
	precompressEncoders []string
}

// StaticOptions carries cross-cutting settings (derived from global config)
// that are not part of a single location block.
type StaticOptions struct {
	// Precompressed enables sidecar .br/.gz lookups for static files.
	Precompressed bool
	// Encoders limits which sidecar codings are served (subset of br, gzip).
	Encoders []string
}

// NewStatic builds a static file handler for a location with default options.
// Its signature matches router.Builder so it can be registered for the "static"
// action without the handler package importing the router (avoiding an import
// cycle).
func NewStatic(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
	return NewStaticWithOptions(srv, loc, StaticOptions{})
}

// NewStaticWithOptions builds a static file handler, applying cross-cutting
// options such as precompressed sidecar serving.
func NewStaticWithOptions(srv config.ServerConfig, loc config.LocationConfig, opts StaticOptions) (http.Handler, error) {
	root, err := os.OpenRoot(loc.Root)
	if err != nil {
		return nil, fmt.Errorf("static root %q: %w", loc.Root, err)
	}
	index := loc.Index
	if len(index) == 0 {
		index = []string{"index.html"}
	}
	ep, err := NewErrorPages(srv.ErrorPages)
	if err != nil {
		return nil, err
	}
	return &staticHandler{
		root:                root,
		rootPath:            loc.Root,
		index:               index,
		tryFiles:            loc.TryFiles,
		dirListing:          loc.DirectoryListing,
		allowHidden:         loc.AllowHidden,
		cacheControl:        loc.CacheControl,
		mimePolicy:          config.ResolveMIME(srv.MIME, loc.MIME),
		errPages:            ep,
		precompressed:       opts.Precompressed,
		precompressEncoders: opts.Encoders,
	}, nil
}

// Close releases the underlying os.Root directory handle. The server holds it
// open for its lifetime; reload (P9) closes superseded handlers.
func (h *staticHandler) Close() error {
	return h.root.Close()
}

// RootIdentity identifies the directory actually opened for this generation.
func (h *staticHandler) RootIdentity() (os.FileInfo, error) {
	return h.root.Stat(".")
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		h.errPages.Render(w, r, http.StatusMethodNotAllowed)
		return
	}

	upath := path.Clean("/" + r.URL.Path)

	if len(h.tryFiles) > 0 {
		for _, tf := range h.tryFiles {
			if h.tryServe(w, r, expandURI(tf, upath)) {
				return
			}
		}
		h.errPages.Render(w, r, http.StatusNotFound)
		return
	}

	if h.tryServe(w, r, upath) {
		return
	}
	h.errPages.Render(w, r, http.StatusNotFound)
}

// tryServe attempts to serve candidate. It returns true if a response was
// written, false if the candidate did not resolve to something servable.
func (h *staticHandler) tryServe(w http.ResponseWriter, r *http.Request, candidate string) bool {
	clean := path.Clean("/" + candidate)
	rel := strings.TrimPrefix(clean, "/")
	if rel == "" {
		rel = "."
	}
	// On Windows os.Root also splits on '\', which would reintroduce dot
	// segments the router never saw (as http.Dir refuses them).
	if h.isHidden(rel) || hasOSSeparator(rel, filepath.Separator) {
		return false
	}

	info, err := h.root.Stat(rel)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return h.serveDir(w, r, rel)
	}
	return h.serveFile(w, r, rel)
}

func (h *staticHandler) serveDir(w http.ResponseWriter, r *http.Request, rel string) bool {
	for _, idx := range h.index {
		ip := path.Join(rel, idx)
		if h.isHidden(ip) {
			continue
		}
		if info, err := h.root.Stat(ip); err == nil && !info.IsDir() {
			return h.serveFile(w, r, ip)
		}
	}
	if h.dirListing {
		h.listDir(w, r, rel)
		return true
	}
	return false
}

func (h *staticHandler) serveFile(w http.ResponseWriter, r *http.Request, rel string) bool {
	f, err := h.root.Open(rel)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if h.precompressed {
		w.Header().Add("Vary", "Accept-Encoding")
	}
	if h.servePrecompressed(w, r, rel, info) {
		return true
	}

	// Strong validators derived from size and mtime. http.ServeContent honors
	// If-None-Match / If-Range against the ETag and If-Modified-Since against
	// the modtime, and implements Range requests. On-the-fly compression
	// weakens this tag for its coded representation (middleware.weakenETag).
	etag := fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size())
	w.Header().Set("ETag", etag)
	if h.cacheControl != "" {
		w.Header().Set("Cache-Control", h.cacheControl)
	}
	// ServeContent consults only Go's and the system's tables; set streaming
	// media types explicitly so they do not depend on the host (#510).
	if _, set := w.Header()["Content-Type"]; !set {
		if ctype := h.contentType(path.Ext(rel), false); ctype != "" {
			w.Header().Set("Content-Type", ctype)
		}
	}
	http.ServeContent(w, r, rel, info.ModTime(), f)
	return true
}

// servePrecompressed serves a sidecar .br/.gz file for rel when precompressed
// serving is enabled, the client accepts the coding, and the sidecar exists.
// It returns true if it wrote a response. Range requests fall back to the
// uncompressed file to avoid byte-range/encoding mismatches.
func (h *staticHandler) servePrecompressed(w http.ResponseWriter, r *http.Request, rel string, source os.FileInfo) bool {
	if !h.precompressed || len(r.Header.Values("Range")) != 0 {
		return false
	}
	enc, ext := h.precompressedPick(r)
	if enc == "" {
		return false
	}
	sidecar := rel + ext
	if h.isHidden(sidecar) {
		return false
	}
	si, err := h.root.Stat(sidecar)
	if err != nil || !si.Mode().IsRegular() || si.ModTime().Before(source.ModTime()) {
		// A sidecar built for an older source is a different representation.
		// Serving it after the source changes would return stale bytes as fresh.
		return false
	}
	sf, err := h.root.Open(sidecar)
	if err != nil {
		return false
	}
	defer sf.Close()
	si, err = sf.Stat()
	if err != nil || !si.Mode().IsRegular() || si.ModTime().Before(source.ModTime()) {
		return false
	}

	hdr := w.Header()
	// Set Content-Type from the original resource so the compressed bytes are
	// not content-sniffed. Fall back to octet-stream for unknown extensions.
	ctype := h.contentType(path.Ext(rel), true)
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if _, set := hdr["Content-Type"]; !set {
		hdr.Set("Content-Type", ctype)
	}
	hdr.Set("Content-Encoding", enc)
	hdr.Set("ETag", fmt.Sprintf(`"%x-%x"`, si.ModTime().UnixNano(), si.Size()))
	if h.cacheControl != "" {
		hdr.Set("Cache-Control", h.cacheControl)
	}
	http.ServeContent(w, r, rel, si.ModTime(), sf)
	return true
}

// precompressedPick returns the preferred sidecar coding (br before gzip) that
// is both enabled and accepted by the client, with its file extension.
func (h *staticHandler) precompressedPick(r *http.Request) (enc, ext string) {
	ae := strings.Join(r.Header.Values("Accept-Encoding"), ",")
	if ae == "" {
		return "", ""
	}
	if h.encoderEnabled("br") && middleware.AcceptsEncoding(ae, "br") {
		return "br", ".br"
	}
	if h.encoderEnabled("gzip") && middleware.AcceptsEncoding(ae, "gzip") {
		return "gzip", ".gz"
	}
	return "", ""
}

func (h *staticHandler) encoderEnabled(name string) bool {
	for _, e := range h.precompressEncoders {
		if e == name {
			return true
		}
	}
	return false
}

func (h *staticHandler) listDir(w http.ResponseWriter, r *http.Request, rel string) {
	f, err := h.root.Open(rel)
	if err != nil {
		h.errPages.Render(w, r, http.StatusNotFound)
		return
	}
	defer f.Close()

	// Directory listings are reachable by clients. Reading an unbounded
	// directory into a slice and then rendering every name can exhaust memory.
	const maxDirectoryEntries = 4096
	entries, err := f.ReadDir(maxDirectoryEntries + 1)
	if err != nil {
		h.errPages.Render(w, r, http.StatusInternalServerError)
		return
	}
	if len(entries) > maxDirectoryEntries {
		h.errPages.Render(w, r, http.StatusServiceUnavailable)
		return
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !h.allowHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)

	base := path.Clean("/" + r.URL.Path)
	if base != "/" {
		base += "/"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	fmt.Fprintf(&b, "<!DOCTYPE html>\n<html><head><title>Index of %s</title></head><body>\n", html.EscapeString(base))
	fmt.Fprintf(&b, "<h1>Index of %s</h1>\n<ul>\n", html.EscapeString(base))
	for _, name := range names {
		href := (&url.URL{Path: base + name}).EscapedPath()
		fmt.Fprintf(&b, "<li><a href=\"%s\">%s</a></li>\n", html.EscapeString(href), html.EscapeString(name))
	}
	b.WriteString("</ul>\n</body></html>\n")
	_, _ = respwriter.WriteBufferedBody(w, r, []byte(b.String()))
}

// isHidden reports whether any path segment is a dotfile, unless hidden files
// are explicitly allowed.
func (h *staticHandler) isHidden(rel string) bool {
	if h.allowHidden {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if len(seg) > 1 && seg[0] == '.' && seg != ".." {
			return true
		}
	}
	return false
}

// expandURI substitutes the $uri variable in a try_files template.
func expandURI(tmpl, uri string) string {
	tmpl = strings.ReplaceAll(tmpl, "$uri/", uri+"/")
	tmpl = strings.ReplaceAll(tmpl, "$uri", uri)
	return tmpl
}

func hasOSSeparator(rel string, sep rune) bool {
	return sep != '/' && strings.ContainsRune(rel, sep)
}
