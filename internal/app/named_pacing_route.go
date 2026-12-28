// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/websocketx"
)

func bodylessNamedRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength > 0 || len(r.TransferEncoding) != 0 {
		return false
	}
	if values := r.Header.Values("Content-Length"); len(values) != 0 {
		if len(values) != 1 || values[0] == "" || strings.Trim(values[0], "0") != "" {
			return false
		}
	}
	// HTTP/2 hides Expect: 100-continue from handlers but sends 100 on the
	// first Body.Read, even for a zero-length buffer. Do not probe its body.
	if r.ProtoMajor != 3 || r.Body == nil || r.Body == http.NoBody {
		return r.ContentLength == 0
	}
	// quic-go exposes neither FIN nor absent DATA in the decoded headers.
	// A zero-length read parses framing but cannot consume any DATA bytes.
	if len(r.Header.Values("Expect")) != 0 {
		return false
	}
	deadline := time.Now().Add(50 * time.Millisecond)
	if end, ok := r.Context().Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if err := http.NewResponseController(w).SetReadDeadline(deadline); err != nil {
		return false
	}
	_, err := r.Body.Read(nil)
	return err == io.EOF
}

type namedPacingPolicy struct {
	uploadPool      string
	uploadMethods   []string
	downloadPool    string
	download        bool
	downloadPost    bool
	methods         []string
	allow           string
	onUploadRefusal func(string)
}

func namedPacingRoute(c *config.Config, loc config.LocationConfig) *namedPacingPolicy {
	methods := config.NamedPacingMethods(c, loc)
	if methods == nil {
		return nil
	}
	policy := &namedPacingPolicy{
		download:     c.DownloadPacing != nil && c.DownloadPacing.Enabled,
		downloadPost: loc.DownloadPacingPost,
		methods:      methods,
		allow:        strings.Join(methods, ", "),
	}
	if c.UploadPacing != nil && c.UploadPacing.Enabled {
		policy.uploadPool = loc.UploadPacingSubpool
		policy.uploadMethods = loc.UploadPacingMethods
	}
	if policy.download {
		policy.downloadPool = loc.DownloadPacingSubpool
	}
	return policy
}

func namedPacingWireMethod(r *http.Request) string {
	if websocketx.IsExtendedRequest(r) {
		return http.MethodConnect
	}
	return r.Method
}

func (p *namedPacingPolicy) refusal(r *http.Request) int {
	switch {
	case !slices.Contains(p.methods, namedPacingWireMethod(r)):
		return http.StatusMethodNotAllowed
	case middleware.NamedPacingModeUnsupported(r), p.downloadFramingUnsupported(r):
		return http.StatusServiceUnavailable
	}
	return 0
}

func (p *namedPacingPolicy) downloadFramingUnsupported(r *http.Request) bool {
	return p.download && (r.Method == http.MethodGet || (r.Method == http.MethodPost && p.downloadPost) ||
		(r.Method == http.MethodHead && p.downloadPool != "")) &&
		middleware.NamedDownloadFramingUnsupported(r)
}

func (p *namedPacingPolicy) guard(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := middleware.PacingPreBodyAdmission(w, r); !ok {
			return
		}
		status := p.refusal(r)
		if status != 0 {
			p.refuse(w, r, status, log)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (p *namedPacingPolicy) pluginGuard(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := p.refusal(r)
		if status == 0 || middleware.HasPacingPreBodyRefusal(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		ctx := middleware.WithPacingPreBodyRefusal(r.Context(), func(w http.ResponseWriter, r *http.Request) int {
			p.refuse(w, r, status, log)
			return status
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (p *namedPacingPolicy) beforeBody(inspection, paced http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if middleware.HasPacingPreBodyRefusal(r.Context()) {
			inspection.ServeHTTP(w, r)
			return
		}
		status := p.refusal(r)
		if status == 0 && p.downloadPool != "" && r.Method == http.MethodHead && r.ProtoMajor == 3 &&
			!bodylessNamedRequest(w, r) {
			status = http.StatusServiceUnavailable
		}
		if status == 0 {
			paced.ServeHTTP(w, r)
			return
		}
		ctx := middleware.WithPacingPreBodyRefusal(r.Context(), func(w http.ResponseWriter, r *http.Request) int {
			p.refuse(w, r, status, log)
			return status
		})
		inspection.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (p *namedPacingPolicy) refuse(w http.ResponseWriter, r *http.Request, status int, log *slog.Logger) {
	direction, pool := "download", p.downloadPool
	var observe func(string)
	if p.uploadPool != "" && ((status == http.StatusMethodNotAllowed && !slices.Contains(p.uploadMethods, namedPacingWireMethod(r))) ||
		(status != http.StatusMethodNotAllowed && !p.downloadFramingUnsupported(r))) {
		direction, pool = "upload", p.uploadPool
		observe = p.onUploadRefusal
	}
	middleware.RefuseNamedPacingRequest(w, r, log, status, direction, pool, p.allow, observe)
}
