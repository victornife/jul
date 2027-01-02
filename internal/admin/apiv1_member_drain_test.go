// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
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
}
