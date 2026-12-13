// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul && console

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"jul/internal/askjul"
	"jul/internal/rbac"
)

func askJulRouteSpecs() []RouteSpec {
	return []RouteSpec{
		{
			Pattern:      "/api/ask-jul",
			Methods:      []string{http.MethodGet},
			Permission:   rbac.AskUse,
			LimitClasses: map[string]limitKind{http.MethodGet: limitRead},
			Handler:      func(s *Server) http.Handler { return http.HandlerFunc(s.handleAskJulOverview) },
		},
		{
			Pattern:      "/api/ask-jul/prepare",
			Methods:      []string{http.MethodPost},
			Permission:   rbac.AskUse,
			LimitClasses: map[string]limitKind{http.MethodPost: limitWrite},
			Handler:      func(s *Server) http.Handler { return http.HandlerFunc(s.handleAskJulPrepare) },
		},
		{
			Pattern:      "/api/ask-jul/confirm",
			Methods:      []string{http.MethodPost},
			Permission:   rbac.AskUse,
			LimitClasses: map[string]limitKind{http.MethodPost: limitWrite},
			Handler:      func(s *Server) http.Handler { return http.HandlerFunc(s.handleAskJulConfirm) },
		},
	}
}

func initializeAskJul(s *Server) {
	runtime, err := askjul.NewRuntimeFromEnvironment()
	if err != nil {
		if s.log != nil {
			s.log.Error("Ask Jul runtime initialization failed", "reason", "corpus_unavailable")
		}
		return
	}
	s.askJulRuntime = runtime
}

func init() {
	internalRouteReasons["/api/ask-jul"] = "Secret-free Ask Jul entry metadata for the optional Console help surface."
	internalRouteReasons["/api/ask-jul/prepare"] = "Curated, deployment-owned documentation context; request is internal to the optional Console help surface."
	internalRouteReasons["/api/ask-jul/confirm"] = "Explicitly confirmed provider call; private server-owned settings and credentials never enter the deployment API."
}

func (s *Server) handleAskJulOverview(w http.ResponseWriter, r *http.Request) {
	if !s.requireExplicitAskUse(w, r) {
		return
	}
	runtime, ok := s.askJulRuntime.(*askjul.Runtime)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ask_jul_unavailable"})
		return
	}
	ctx, cancel := s.askJulContext(r)
	defer cancel()
	writeJSON(w, http.StatusOK, runtime.Overview(ctx))
}

func (s *Server) handleAskJulPrepare(w http.ResponseWriter, r *http.Request) {
	if !s.requireExplicitAskUse(w, r) {
		return
	}
	var req askjul.Request
	if err := decodeAskJulRequest(w, r, 16<<10, &req); err != nil ||
		(req.QuestionID == "" && req.Question == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	runtime, ok := s.askJulRuntime.(*askjul.Runtime)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ask_jul_unavailable"})
		return
	}
	identity, _ := rbac.IdentityFromContext(r.Context())
	ctx, cancel := s.askJulContext(r)
	defer cancel()
	preview, result := runtime.PrepareRequest(ctx, req, identity.Principal)
	s.recordAskJulOutcome(r, "askjul.prepare", result)
	writeJSON(w, http.StatusOK, struct {
		Preview *askjul.Preview `json:"preview,omitempty"`
		Result  askjul.Result   `json:"result"`
	}{Preview: optionalAskJulPreview(preview), Result: result})
}

func (s *Server) handleAskJulConfirm(w http.ResponseWriter, r *http.Request) {
	if !s.requireExplicitAskUse(w, r) {
		return
	}
	var req struct {
		Token     string `json:"token"`
		Confirmed bool   `json:"confirmed"`
	}
	if err := decodeAskJulRequest(w, r, 2<<10, &req); err != nil || req.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	runtime, ok := s.askJulRuntime.(*askjul.Runtime)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ask_jul_unavailable"})
		return
	}
	identity, _ := rbac.IdentityFromContext(r.Context())
	ctx, cancel := s.askJulContext(r)
	defer cancel()
	result := runtime.Confirm(ctx, req.Token, identity.Principal, req.Confirmed,
		func(ctx context.Context, principal string) bool {
			return s.currentAskJulPrincipal(r.WithContext(ctx), principal)
		})
	s.recordAskJulOutcome(r, "askjul.confirm", result)
	writeJSON(w, http.StatusOK, result)
}

// askJulContext ends Ask Jul work when the client request ends or the admin
// listener starts shutting down. Graceful HTTP shutdown keeps a connected
// client's request context alive, so without this a slow provider call could
// consume the whole admin drain window.
func (s *Server) askJulContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (s *Server) requireExplicitAskUse(w http.ResponseWriter, r *http.Request) bool {
	snap := s.requestAdminSnapshot(r)
	identity, ok := rbac.IdentityFromContext(r.Context())
	if snap.mode != authModeRBAC || !ok || identity.Legacy ||
		identity.Principal == "" || !hasExplicitAskUse(identity) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "ask_use_required"})
		return false
	}
	return true
}

func (s *Server) currentAskJulPrincipal(r *http.Request, principal string) bool {
	snap := s.currentAuth()
	if snap.mode != authModeRBAC || snap.policy == nil {
		return false
	}
	identity, err := authenticateAdminRBAC(r, snap, adminAuthorization(r), time.Now())
	return err == nil && identity.Principal == principal && hasExplicitAskUse(identity)
}

func hasExplicitAskUse(identity rbac.Identity) bool {
	for _, permission := range identity.Permissions {
		if permission == rbac.AskUse {
			return true
		}
	}
	return false
}

func decodeAskJulRequest(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("request has trailing data")
	}
	return nil
}

func optionalAskJulPreview(p askjul.Preview) *askjul.Preview {
	if p.Token == "" {
		return nil
	}
	return &p
}

func (s *Server) recordAskJulOutcome(r *http.Request, operation string, result askjul.Result) {
	resultLabel := "failure"
	if result.Status == "available" {
		resultLabel = "success"
	}
	detail := "status=" + string(result.Status)
	if result.Reason != "" {
		detail += " reason=" + result.Reason
	}
	s.recordAudit(r, operation, "ask_jul", resultLabel, detail)
}
