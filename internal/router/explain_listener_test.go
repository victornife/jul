// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"jul/internal/config"
)

// TestExplainListenerScopesServerSelection proves the listener-scoped dry run
// selects the block the connection's own address would, while Explain keeps
// considering every block, and that ListenersForHost reports every address a
// host could arrive on.
func TestExplainListenerScopesServerSelection(t *testing.T) {
	static := func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return http.NotFoundHandler(), nil
	}
	cfg := &config.Config{Servers: []config.ServerConfig{
		{Listen: "127.0.0.1:81", ServerNames: []string{"api.example"}, Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "exact", Path: "/api/"}, Root: "/a"},
		}},
		{Listen: "127.0.0.1:82", Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "/b"},
		}},
	}}
	r, err := New(cfg, map[string]Builder{ActionStatic: static}, static, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://api.example/api/", nil)

	if ex := r.Explain("api.example", req); ex.ServerIndex != 0 {
		t.Fatalf("Explain picked server %d, want the named block 0", ex.ServerIndex)
	}
	ex := r.ExplainListener("127.0.0.1:82", "api.example", req)
	if !ex.ServerMatched || ex.ServerIndex != 1 {
		t.Fatalf("ExplainListener on :82 = %+v, want the :82 default block", ex)
	}
	if sel, ok := ex.SelectedCandidate(); !ok || sel.Path != "/" {
		t.Fatalf("ExplainListener on :82 selected %+v, want prefix /", sel)
	}
	if ex := r.ExplainListener("127.0.0.1:99", "api.example", req); ex.ServerMatched || ex.Selected != -1 {
		t.Fatalf("an unbound address matched: %+v", ex)
	}
	if got, want := r.ListenersForHost("api.example"), []string{"127.0.0.1:81", "127.0.0.1:82"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ListenersForHost = %v, want %v", got, want)
	}
}

func TestSelectListenerCanonicalizesWithoutDispatch(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{
		{Listen: "127.0.0.1:81", Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "exact", Path: "/api/"}, Return: 204},
		}},
		{Listen: "127.0.0.1:82", RedirectHTTPS: 308},
	}}
	rt, err := New(cfg, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.test/other/%2e%2e/api/", nil)
	wantURL := *req.URL
	for _, tc := range []struct {
		addr     string
		server   int
		location int
	}{
		{"127.0.0.1:81", 0, 0},
		{"127.0.0.1:82", 1, -1},
		{"127.0.0.1:83", -1, -1},
	} {
		server, location, policy := rt.SelectListener(tc.addr, req)
		if server != tc.server || location != tc.location || policy || *req.URL != wantURL {
			t.Errorf("%s: selected (%d, %d, %t), request URL %v; want (%d, %d, false), URL %v", tc.addr, server, location, policy, req.URL, tc.server, tc.location, wantURL)
		}
	}
}
