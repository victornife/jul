// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/upstream"
)

func TestMemberDrainAPI(t *testing.T) {
	reg := upstream.NewRegistry(upstream.RegistryOptions{})
	defer reg.CloseAll()
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: "127.0.0.1:8080", Weight: 1}}}
	reg.Begin()
	pool, err := reg.For(t.Context(), cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg.Commit()
	at, err := pool.Pick()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Release(at.Backend)
	cfg.Servers[0].Maintenance = true
	reg.Begin()
	_, err = reg.For(t.Context(), cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg.Commit()
	pin := true
	deps := Deps{MemberDrain: reg.MemberDrain, StartMemberDrain: reg.StartMemberDrain, CancelMemberDrain: reg.CancelMemberDrain, TryPinServingPublication: func() func() {
		if !pin {
			return nil
		}
		return func() {}
	}}
	s := newTestServer(t, config.AdminConfig{Token: "secret"}, deps)
	const path = "/api/v1/upstreams/api/member-drain"
	get := func(query string, code int) *httptest.ResponseRecorder {
		t.Helper()
		r := getV1(t, s, path+query, "secret")
		if r.Code != code {
			t.Fatalf("GET %s: %d %s", query, r.Code, r.Body.String())
		}
		return r
	}
	get("", 400)
	get("?address=127.0.0.1:8080&address=other", 400)
	get("?address=127.0.0.1:8080&bad=%xx", 400)
	pin = false
	get("?address=127.0.0.1:8080", 409)
	pin = true
	get("?address=not-configured", 404)
	read := decodeInto[adminapi.MemberDrainStatus](t, get("?address=127.0.0.1:8080", 200))
	if read.SafeToStop || read.Inflight != 1 {
		t.Fatalf("status: %+v", read)
	}
	postRaw := func(body string, code int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer secret")
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, r)
		if rr.Code != code {
			t.Fatalf("POST %s: %d %s", body, rr.Code, rr.Body.String())
		}
	}
	prefix := `{"address":"127.0.0.1:8080","generation":"` + read.Generation + `",`
	for _, suffix := range []string{`"mode":"observe","mode":"force","confirm_force":true,"drain_timeout":"1s"}`, `"mode":"force","confirm_force":false,"confirm_force":true,"drain_timeout":"1s"}`, `"Mode":"force","confirm_force":true,"drain_timeout":"1s"}`, `"mode":"force","drain_timeout":"1s"}`, `"mode":"observe","confirm_force":true,"drain_timeout":"1s"}`, `"mode":"force","confirm_force":true,"drain_timeout":"999999999999999h"}`, `"mode":"cancel"}`} {
		postRaw(prefix+suffix, 400)
	}
	if st, err := reg.MemberDrain("api", cfg.Servers[0].Address); err != nil || st.Operation != "" {
		t.Fatalf("invalid operation armed: %+v %v", st, err)
	}
	input := adminapi.MemberDrainRequest{Address: cfg.Servers[0].Address, Generation: read.Generation, Mode: "force", ConfirmForce: true, DrainTimeout: "1h"}
	open := newTestServer(t, config.AdminConfig{}, deps)
	if rr := postV1JSON(t, open, path, "", "", input); rr.Code != 401 {
		t.Fatalf("open force: %d %s", rr.Code, rr.Body.String())
	}
	if rr := postV1JSON(t, s, path, "bad", "", input); rr.Code != 401 {
		t.Fatalf("bad token: %d %s", rr.Code, rr.Body.String())
	}
	input.Mode = "observe"
	input.ConfirmForce = false
	rr := postV1JSON(t, s, path, "secret", "", input)
	if rr.Code != 200 {
		t.Fatalf("observe: %d %s", rr.Code, rr.Body.String())
	}
	operation := decodeInto[adminapi.MemberDrainStatus](t, rr)
	if operation.Operation == "" || operation.State != "waiting" || operation.RemainingMS == nil || *operation.RemainingMS > time.Hour.Milliseconds() {
		t.Fatalf("observe: %+v", operation)
	}
	input.Mode = "cancel"
	input.DrainTimeout = ""
	input.Operation = operation.Operation
	rr = postV1JSON(t, s, path, "secret", "", input)
	if rr.Code != 200 {
		t.Fatalf("cancel: %d %s", rr.Code, rr.Body.String())
	}
	if result := decodeInto[adminapi.MemberDrainStatus](t, rr); result.State != "cancelled" || result.SafeToStop {
		t.Fatalf("cancel: %+v", result)
	}
	// Publication of an unqualified consumer must remove even previously
	// valid evidence and reject an authenticated request with the old token.
	reg.Begin()
	staged, err := reg.For(t.Context(), cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg.MarkMemberDrainUnsupported(staged)
	reg.Commit()
	unavailable := get("?address=127.0.0.1:8080", 404)
	if strings.Contains(unavailable.Body.String(), "safe_to_stop") {
		t.Fatalf("excluded pool returned safety evidence: %s", unavailable.Body.String())
	}
	postRaw(prefix+`"mode":"force","confirm_force":true,"drain_timeout":"1s"}`, 404)
	postRaw(prefix+`"mode":"observe","drain_timeout":"1s"}`, 404)
	postRaw(prefix+`"mode":"cancel","operation":"`+operation.Operation+`"}`, 404)
}

func TestMemberDrainNamedAuthorityAndAudit(t *testing.T) {
	const (
		path          = "/api/v1/upstreams/api/member-drain"
		operatorToken = "member-drain-operator-32-char-token"
		forceToken    = "member-drain-force-32-char-token"
		address       = "127.0.0.1:8080"
	)
	reg := upstream.NewRegistry(upstream.RegistryOptions{})
	defer reg.CloseAll()
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1}}}
	reg.Begin()
	pool, err := reg.For(t.Context(), cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg.Commit()
	at, err := pool.Pick()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Release(at.Backend)
	cfg.Servers[0].Maintenance = true
	reg.Begin()
	if _, err := reg.For(t.Context(), cfg, "http"); err != nil {
		t.Fatal(err)
	}
	reg.Commit()
	st, err := reg.MemberDrain("api", address)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rbac.Build(true, rbac.RoleAdmin, map[string][]string{
		"drainer": {"status:read", "config:apply", "upstream:force-drain"},
	}, []rbac.PrincipalDef{{Name: "operator", Role: rbac.RoleOperator, Token: operatorToken}, {Name: "drainer", Role: "drainer", Token: forceToken}, {Name: "admin", Role: rbac.RoleAdmin, Token: "member-drain-admin-32-char-token"}}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var s *Server
	allowPin, revoke := true, false
	pinCalls := 0
	deps := Deps{MemberDrain: reg.MemberDrain, StartMemberDrain: reg.StartMemberDrain, CancelMemberDrain: reg.CancelMemberDrain,
		Authority: func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned", Source: "explicit"} },
		TryPinServingPublication: func() func() {
			pinCalls++
			if !allowPin {
				return nil
			}
			if revoke {
				s.UpdatePolicy(policy)
			}
			return func() {}
		},
		Metrics: http.NewServeMux(), LoadConfig: func() (*config.Config, error) { return &config.Config{Upstreams: []config.UpstreamConfig{cfg}}, nil },
	}
	s = newTestServer(t, config.AdminConfig{}, deps)
	s.UpdatePolicy(policy)
	input := adminapi.MemberDrainRequest{Address: address, Generation: st.Generation, Mode: "force", ConfirmForce: true, DrainTimeout: "1h"}
	if rr := postV1JSON(t, s, path, operatorToken, "", input); rr.Code != http.StatusForbidden {
		t.Fatalf("operator force: %d %s", rr.Code, rr.Body.String())
	}
	if pinCalls != 0 {
		t.Fatal("denied force pinned publication")
	}
	input.Mode, input.ConfirmForce = "observe", false
	allowPin = false
	if rr := postV1JSON(t, s, path, operatorToken, "", input); rr.Code != 409 {
		t.Fatalf("pin: %d %s", rr.Code, rr.Body.String())
	}
	allowPin, revoke = true, true
	if rr := postV1JSON(t, s, path, operatorToken, "", input); rr.Code != 409 {
		t.Fatalf("changed auth: %d %s", rr.Code, rr.Body.String())
	}
	revoke = false
	input.Generation = "stale"
	if rr := postV1JSON(t, s, path, operatorToken, "", input); rr.Code != 409 {
		t.Fatalf("stale: %d %s", rr.Code, rr.Body.String())
	}
	input.Generation = st.Generation
	input.Mode = "invalid"
	if rr := postV1JSON(t, s, path, operatorToken, "", input); rr.Code != 400 {
		t.Fatalf("invalid mode: %d %s", rr.Code, rr.Body.String())
	}
	input.Mode = "observe"
	rr := postV1JSON(t, s, path, operatorToken, "", input)
	if rr.Code != 200 {
		t.Fatalf("observe: %d %s", rr.Code, rr.Body.String())
	}
	observe := decodeInto[adminapi.MemberDrainStatus](t, rr)
	input.Mode, input.DrainTimeout, input.Operation = "cancel", "", observe.Operation
	if rr := postV1JSON(t, s, path, operatorToken, "", input); rr.Code != 200 {
		t.Fatalf("cancel: %d %s", rr.Code, rr.Body.String())
	}
	input.Mode, input.DrainTimeout, input.ConfirmForce = "force", "1h", true
	rr = postV1JSON(t, s, path, forceToken, "", input)
	if rr.Code != 200 {
		t.Fatalf("force: %d %s", rr.Code, rr.Body.String())
	}
	force := decodeInto[adminapi.MemberDrainStatus](t, rr)
	if force.Operation == observe.Operation || force.Mode != "force" {
		t.Fatalf("force: %+v", force)
	}
	events := s.audit.snapshot("upstream.member_drain", "", 100)
	encoded, _ := json.Marshal(events)
	for _, secret := range []string{address, operatorToken, forceToken} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("audit leaked %q", secret)
		}
	}
	if !strings.Contains(string(encoded), "escalate:waiting") || !strings.Contains(string(encoded), force.Operation) {
		t.Fatalf("audit did not correlate force: %s", encoded)
	}
	status := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	request.Header.Set("Authorization", "Bearer "+operatorToken)
	s.routes().ServeHTTP(status, request)
	if status.Code != 200 {
		t.Fatalf("feature status %d %s", status.Code, status.Body.String())
	}
	rows := decodeInto[[]FeatureStatus](t, status)
	for _, row := range rows {
		if row.Name == "Bounded member drain" {
			if !row.Active {
				t.Fatal("inactive feature row")
			}
			return
		}
	}
	t.Fatal("bounded member drain feature status row absent")
}

func TestMemberDrainAPIErrors(t *testing.T) {
	for _, raw := range []string{"[]", "false", "{", "{\"a\"", "{\"a\":", "{\"a\":1", "{\"a\":1,\"a\":2}"} {
		if uniqueMemberDrainJSON([]byte(raw)) {
			t.Fatalf("accepted malformed JSON %q", raw)
		}
	}
	const path = "/api/v1/upstreams/api/member-drain"
	noPin := newTestServer(t, config.AdminConfig{}, Deps{
		MemberDrain: func(string, string) (upstream.MemberDrainStatus, error) {
			return upstream.MemberDrainStatus{}, errors.New("private upstream error")
		},
		StartMemberDrain: func(string, string, string, string, time.Duration, string) (upstream.MemberDrainStatus, error) {
			return upstream.MemberDrainStatus{}, upstream.ErrDrainGeneration
		},
		CancelMemberDrain: func(string, string, string, string) (upstream.MemberDrainStatus, error) {
			return upstream.MemberDrainStatus{}, upstream.ErrDrainConflict
		},
	})
	if rr := getV1(t, noPin, path+"?address=private", ""); rr.Code != 500 || strings.Contains(rr.Body.String(), "private upstream error") {
		t.Fatalf("internal error leaked %d %s", rr.Code, rr.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	noPin.routes().ServeHTTP(rr, req)
	if rr.Code != 400 {
		t.Fatalf("malformed: %d %s", rr.Code, rr.Body.String())
	}
}
