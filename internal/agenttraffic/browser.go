// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package agenttraffic

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	maxHTML         = 64 << 10
	signalParameter = "__jul_agent"
)

const (
	probeAutomated = 1 << iota
	probeGraphics
	probeInteraction
	decoyVisited
)

const probeScript = `<script>(function(){
var automation=navigator.webdriver===true, graphics=false, active=false;
try { graphics=!!document.createElement("canvas").getContext("webgl"); } catch (_) {}
function seen(e){ if(e.isTrusted) active=true; }
window.addEventListener("pointerdown",seen,{once:true,passive:true});
window.addEventListener("keydown",seen,{once:true,passive:true});
setTimeout(function(){
  fetch(window.location.pathname+"?__jul_agent=__JUL_TOKEN__",{
    method:"POST",body:String((automation?1:0)|(graphics?2:0)|(active?4:0)),
    credentials:"same-origin",referrerPolicy:"no-referrer",redirect:"error",keepalive:true
  }).catch(function(){});
},2200);
})();</script>`

type signalKind byte

const (
	probeSignal signalKind = 1
	decoySignal signalKind = 2
)

type signalKey struct{}

// browserSignal recognizes only requests that the local callback will consume.
// An unrelated request carrying a token still needs the ordinary policy path.
func (p *Policy) browserSignal(r *http.Request, now time.Time) signalKind {
	if r.TLS == nil || !p.cfg.Probe && !p.cfg.Decoy ||
		!strings.Contains(r.URL.RawQuery, signalParameter+"=") {
		return 0
	}
	query := r.URL.Query()
	tokens := query[signalParameter]
	if len(query) != 1 || len(tokens) != 1 {
		return 0
	}
	flags, valid := p.open(r, "signal", tokens[0], now)
	if !valid {
		return 0
	}
	kind := signalKind(flags)
	switch {
	case kind == probeSignal && p.cfg.Probe && r.Method == http.MethodPost &&
		r.ContentLength == 1 && len(r.TransferEncoding) == 0 &&
		r.Header.Get("Sec-Fetch-Site") == "same-origin" && sameBrowserOrigin(r):
		return probeSignal
	case kind == decoySignal && p.cfg.Decoy && r.Method == http.MethodGet &&
		r.ContentLength == 0 && len(r.TransferEncoding) == 0:
		return decoySignal
	default:
		return 0
	}
}

func sameBrowserOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.Scheme != "https" || origin.User != nil ||
		origin.Path != "" || origin.Fragment != "" || origin.RawQuery != "" || origin.ForceQuery {
		return false
	}
	return normalizedAuthority(origin.Host, "https") == normalizedAuthority(r.Host, "https")
}

// handleBrowserSignal is terminal after route authentication, quotas and WAF.
// It never dispatches an accepted callback to the application, including on an
// invalid body or if a middleware altered the request after recognition.
func (p *Policy) handleBrowserSignal(w http.ResponseWriter, r *http.Request, kind signalKind) {
	now := time.Now()
	update := p.browserFlags(r, now)
	w.Header().Set("Cache-Control", "no-store")
	if kind == probeSignal {
		// The body is a three-boolean bit mask. No input values or device
		// fingerprints are collected.
		var data [1]byte
		if r.Body == nil {
			http.Error(w, "Invalid probe signal", http.StatusBadRequest)
			return
		}
		if _, err := io.ReadFull(r.Body, data[:]); err != nil || data[0] < '0' || data[0] > '7' {
			http.Error(w, "Invalid probe signal", http.StatusBadRequest)
			return
		}
		update = data[0] - '0' | update&decoyVisited
	} else {
		// Browser speculative navigation is not a traversal by the user or
		// agent. Consume the callback without adding browser evidence.
		if strings.Contains(strings.ToLower(r.Header.Get("Sec-Purpose")), "prefetch") ||
			strings.EqualFold(strings.TrimSpace(r.Header.Get("Purpose")), "prefetch") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		update |= decoyVisited
	}
	http.SetCookie(w, &http.Cookie{
		Name: p.cookieName(r), Value: p.seal(r, "cookie", update, now.Add(15*time.Minute)),
		Path: "/", MaxAge: 15 * 60, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (p *Policy) browserFlags(r *http.Request, now time.Time) byte {
	cookie, err := r.Cookie(p.cookieName(r))
	if err != nil {
		return 0
	}
	flags, _ := p.open(r, "cookie", cookie.Value, now)
	return flags
}

func (p *Policy) cookieName(r *http.Request) string {
	mac := p.cookieMAC(r, "name", nil)
	return "__Host-Jul-Agent-" + hex.EncodeToString(mac[:6])
}

func (p *Policy) cookieMAC(r *http.Request, purpose string, data []byte) []byte {
	mac := hmac.New(sha256.New, p.secret[:])
	mac.Write([]byte(purpose + "\x00" + strings.ToLower(r.Host) + "\x00"))
	if purpose == "signal" {
		mac.Write([]byte(r.URL.EscapedPath() + "\x00"))
	}
	mac.Write(data)
	return mac.Sum(nil)
}

func (p *Policy) seal(r *http.Request, purpose string, flags byte, expires time.Time) string {
	var payload [9]byte
	payload[0] = flags
	binary.BigEndian.PutUint64(payload[1:], uint64(expires.Unix()))
	return base64.RawURLEncoding.EncodeToString(append(payload[:], p.cookieMAC(r, purpose, payload[:])...))
}

func (p *Policy) open(r *http.Request, purpose, token string, now time.Time) (byte, bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(9+sha256.Size) {
		return 0, false
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(payload) != 9+sha256.Size {
		return 0, false
	}
	expires := binary.BigEndian.Uint64(payload[1:9])
	if expires <= uint64(now.Unix()) || !hmac.Equal(payload[9:], p.cookieMAC(r, purpose, payload[:9])) {
		return 0, false
	}
	return payload[0], true
}

func (p *Policy) serveHTML(next http.Handler, w http.ResponseWriter, r *http.Request) {
	if !p.cfg.Probe && !p.cfg.Decoy || r.Method != http.MethodGet || r.TLS == nil ||
		r.Header.Get("Range") != "" || r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
		next.ServeHTTP(w, r)
		return
	}

	// Bound collection by an explicit Content-Length and preserve the ordinary
	// streaming path for everything else. The cache retains the origin body,
	// and existing response inspection sees the instrumented output. Only
	// modify responses the origin marked no-store.
	writer := &htmlWriter{ResponseWriter: w}
	next.ServeHTTP(writer, r)
	if !writer.buffering {
		return
	}
	body := writer.body.Bytes()
	pos := insertionPoint(body)
	if pos >= 0 && strconv.Itoa(len(body)) == w.Header().Get("Content-Length") && eligibleHTML(w.Header()) {
		now := time.Now()
		var additions strings.Builder
		if p.cfg.Probe {
			token := p.seal(r, "signal", byte(probeSignal), now.Add(5*time.Minute))
			additions.WriteString(strings.Replace(probeScript, "__JUL_TOKEN__", token, 1))
		}
		if p.cfg.Decoy {
			token := p.seal(r, "signal", byte(decoySignal), now.Add(5*time.Minute))
			additions.WriteString(`<a hidden inert aria-hidden="true" tabindex="-1" rel="nofollow noreferrer" href="?` + signalParameter + "=" + token + `">Additional navigation</a>`)
		}
		modified := make([]byte, 0, len(body)+additions.Len())
		modified = append(modified, body[:pos]...)
		modified = append(modified, additions.String()...)
		modified = append(modified, body[pos:]...)
		body = modified
		for _, name := range []string{"ETag", "Last-Modified", "Digest", "Content-Digest", "Repr-Digest", "Accept-Ranges"} {
			w.Header().Del(name)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(writer.status)
	_, _ = w.Write(body)
}

type htmlWriter struct {
	http.ResponseWriter
	body      bytes.Buffer
	status    int
	buffering bool
}

func (w *htmlWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *htmlWriter) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	if code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.status = code
	w.buffering = code == http.StatusOK && eligibleHTML(w.Header())
	if !w.buffering {
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *htmlWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.buffering && len(data) <= maxHTML-w.body.Len() {
		return w.body.Write(data)
	}
	if err := w.passBuffered(); err != nil {
		return 0, err
	}
	return w.ResponseWriter.Write(data)
}

func (w *htmlWriter) FlushError() error {
	if err := w.passBuffered(); err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *htmlWriter) passBuffered() error {
	if !w.buffering {
		return nil
	}
	w.buffering = false
	w.ResponseWriter.WriteHeader(w.status)
	_, err := w.ResponseWriter.Write(w.body.Bytes())
	w.body.Reset()
	return err
}

func eligibleHTML(h http.Header) bool {
	contentType, params, typeErr := mime.ParseMediaType(h.Get("Content-Type"))
	length, lengthErr := strconv.Atoi(h.Get("Content-Length"))
	charset := strings.ToLower(params["charset"])
	if typeErr != nil || contentType != "text/html" || lengthErr != nil || length <= 0 || length > maxHTML ||
		charset != "" && charset != "utf-8" && charset != "us-ascii" ||
		h.Get("Content-Encoding") != "" || h.Get("Content-Security-Policy") != "" ||
		h.Get("Content-Security-Policy-Report-Only") != "" || h.Get("Signature") != "" || h.Get("Trailer") != "" {
		return false
	}
	for _, field := range h.Values("Cache-Control") {
		if strings.ContainsRune(field, '"') {
			return false
		}
	}
	for _, field := range h.Values("Cache-Control") {
		for _, part := range strings.Split(field, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "no-store") {
				return true
			}
		}
	}
	return false
}

func insertionPoint(body []byte) int {
	tokens := html.NewTokenizer(bytes.NewReader(body))
	offset, position := 0, -1
	for {
		current := tokens.Next()
		switch current {
		case html.ErrorToken:
			if tokens.Err() != io.EOF {
				return -1
			}
			return position
		case html.StartTagToken, html.SelfClosingTagToken:
			t := tokens.Token()
			if t.Data == "base" {
				return -1
			}
			if t.Data == "meta" {
				for _, item := range t.Attr {
					if item.Key == "http-equiv" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(item.Val)), "content-security-policy") {
						return -1
					}
				}
			}
		case html.EndTagToken:
			if name, _ := tokens.TagName(); string(name) == "body" {
				position = offset
			}
		}
		offset += len(tokens.Raw())
	}
}
