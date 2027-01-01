// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build kubernetes

package upstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/egress"
)

func TestK8sAuthoritativeEmptyRequiresCompleteSnapshot(t *testing.T) {
	const ready = `{"addressType":"IPv4","ports":[{"name":"http","port":8080}],"endpoints":[{"addresses":["10.1.0.1"]}]}`
	const unready = `{"addressType":"IPv4","ports":[{"name":"http","port":8080}],"endpoints":[{"addresses":["10.1.0.1"],"conditions":{"ready":false}}]}`
	const placeholder = `{"addressType":"IPv4","endpoints":null}`
	page := func(version, token, items string) string {
		return fmt.Sprintf(`{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":%q,"continue":%q},"items":%s}`, version, token, items)
	}
	countedPage := strings.Replace(page("1", "next", "["+unready+"]"), `"continue":"next"`, `"continue":"next","remainingItemCount":1`, 1)
	for _, tt := range []struct {
		name, first, second string
		status, count       int
		legacy, permission  bool
		wantErr, empty      bool
		implicitPort        bool
	}{
		{name: "complete paginated zero", first: page("1", "next", "["+unready+"]"), second: page("1", "", "["+placeholder+"]"), empty: true},
		{name: "complete counted zero", first: countedPage, second: page("1", "", "["+placeholder+"]"), empty: true},
		{name: "truncated counted zero", first: countedPage, second: page("1", "", "[]"), wantErr: true},
		{name: "counted zero with extra slices", first: countedPage, second: page("1", "", "["+placeholder+","+placeholder+"]"), wantErr: true},
		{name: "complete empty list", first: page("1", "", "[]"), empty: true},
		{name: "legacy unready still retains", first: `{"items":[` + unready + `]}`, legacy: true},
		{name: "unknown readiness remains eligible", first: page("1", "", "["+ready+"]"), count: 1},
		{name: "duplicate target", first: page("1", "next", "["+ready+"]"), second: page("1", "", "["+ready+"]"), count: 1},
		{name: "conflicting identity", first: page("1", "next", "["+ready+"]"), second: page("1", "", "["+strings.Replace(ready, `"addresses"`, `"targetRef":{"uid":"other"},"addresses"`, 1)+"]"), wantErr: true},
		{name: "later page expired", first: page("1", "next", "["+ready+"]"), status: http.StatusGone, wantErr: true},
		{name: "later page permission denied", first: page("1", "next", "[]"), status: http.StatusForbidden, permission: true, wantErr: true},
		{name: "later page version changed", first: page("1", "next", "[]"), second: page("2", "", "[]"), wantErr: true},
		{name: "later page repeated token", first: page("1", "next", "[]"), second: page("1", "next", "[]"), wantErr: true},
		{name: "malformed body", first: `{"items":[`, wantErr: true},
		{name: "no list envelope", first: `{"items":[]}`, wantErr: true},
		{name: "null items", first: page("1", "", "null"), wantErr: true},
		{name: "null continuation", first: strings.Replace(page("1", "", "[]"), `"continue":""`, `"continue":null`, 1), wantErr: true},
		{name: "unresolved page count", first: strings.Replace(page("1", "", "[]"), `"continue":""`, `"remainingItemCount":1`, 1), wantErr: true},
		{name: "empty slice with invalid port", first: page("1", "", `[{"addressType":"IPv4","ports":[{"name":"http","port":99999}],"endpoints":[]}]`), wantErr: true},
		{name: "missing endpoints", first: page("1", "", `[{"addressType":"IPv4"}]`), wantErr: true},
		{name: "unready endpoint without addresses", first: page("1", "", "["+strings.Replace(unready, `"10.1.0.1"`, ``, 1)+"]"), wantErr: true},
		{name: "unready endpoint with invalid address", first: page("1", "", "["+strings.Replace(unready, `"10.1.0.1"`, `"bad"`, 1)+"]"), wantErr: true},
		{name: "unready endpoint without selected port", first: page("1", "", "["+strings.Replace(unready, `"http"`, `"other"`, 1)+"]"), wantErr: true},
		{name: "ambiguous TCP port", first: page("1", "", "["+strings.Replace(unready, `"port":8080}`, `"port":8080},{"name":"http","port":9090}`, 1)+"]"), wantErr: true},
		{name: "implicit port across different names", first: page("1", "next", "["+unready+"]"), second: page("1", "", "["+strings.Replace(unready, `"http"`, `"metrics"`, 1)+"]"), implicitPort: true, wantErr: true},
		{name: "same name can select different port numbers", first: page("1", "next", "["+ready+"]"), second: page("1", "", "["+strings.Replace(ready, `"port":8080`, `"port":9090`, 1)+"]"), implicitPort: true, count: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reads := atomic.Int32{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.URL.Query().Get("labelSelector") != "kubernetes.io/service-name=web" ||
					r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("page lost selector or authorization")
				}
				if r.URL.Query().Get("continue") == "" {
					_, _ = fmt.Fprint(w, tt.first)
				} else if tt.status != 0 {
					w.WriteHeader(tt.status)
				} else {
					_, _ = fmt.Fprint(w, tt.second)
				}
			}))
			defer srv.Close()
			port := "http"
			if tt.implicitPort {
				port = ""
			}
			d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
				Namespace: "default", Service: "web", APIServer: srv.URL, Port: port, Token: "fixture",
				AuthoritativeEmpty: !tt.legacy,
			}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer closeDiscoverer(d)
			result, err := resolveDiscovery(t.Context(), d)
			if (err != nil) != tt.wantErr || errors.Is(err, errKubernetesDiscoveryPermission) != tt.permission ||
				result.authoritativeEmpty != tt.empty || len(result.targets) != tt.count {
				t.Fatalf("snapshot = %+v, error = %v", result, err)
			}
			if (tt.second != "" || tt.status != 0) && reads.Load() != 2 {
				t.Fatalf("read %d pages, want exactly two", reads.Load())
			}
		})
	}
}

func TestK8sAuthoritativeEmptyDuringPreflightAndWorkerReplacement(t *testing.T) {
	const empty = `{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":"1"},"items":[]}`
	const ready = `{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":"2"},"items":[{"addressType":"IPv4","ports":[{"port":8081}],"endpoints":[{"addresses":["127.0.0.1"]}]}]}`
	const (
		failedMode = iota
		emptyMode
		readyMode
	)
	mode := atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch mode.Load() {
		case emptyMode:
			_, _ = fmt.Fprint(w, empty)
		case readyMode:
			_, _ = fmt.Fprint(w, ready)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	up := discoveryCfg("kubernetes", "")
	up.MaxFails = 1
	up.Discovery.Refresh = config.Duration(time.Hour)
	up.Discovery.Kubernetes = &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: srv.URL, Token: "fixture",
		AuthoritativeEmpty: true,
	}
	up.Servers = []config.UpstreamServer{{Address: "127.0.0.1:8080"}}
	var healthyCount, healthyWrites atomic.Int64
	r := NewRegistry(RegistryOptions{OnBackendsHealthy: func(_ string, count int) {
		healthyCount.Store(int64(count))
		healthyWrites.Add(1)
	}})
	defer r.CloseAll()
	build := func(id uint64) *Pool {
		t.Helper()
		r.Begin()
		r.SetEgressGeneration(id, nil)
		p, err := r.For(t.Context(), up, "http")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	unresolved := build(1)
	if len(unresolved.Backends()) != 1 || unresolved.Backends()[0].Address != "127.0.0.1:8080" {
		t.Fatal("failed initial resolve did not retain the configured seed")
	}
	r.Abort()
	mode.Store(emptyMode)
	p := build(1)
	if len(p.Backends()) != 0 {
		t.Fatal("configured seed survived a successful empty preflight")
	}
	r.Commit()
	mode.Store(failedMode)
	r.Activate()
	view := p.Snapshot()
	eventually(t, func() bool {
		h, _ := view.ReadDiscoveryHealth(4)
		return h.Total == 0 && h.Discovery.Outcome == DiscoveryFailed &&
			h.Discovery.MemberSource == "preflight" && !h.Discovery.EmptyInstalledAt.IsZero()
	})
	mode.Store(readyMode)
	if build(2) != p || len(p.Backends()) != 0 {
		t.Fatal("egress replacement changed serving membership during staging")
	}
	r.Commit()
	r.Activate()
	eventually(t, func() bool {
		h, _ := view.ReadDiscoveryHealth(4)
		return h.Total == 1 && h.Discovery.Outcome == DiscoveryAccepted &&
			h.Discovery.EgressGeneration == 2 && h.Discovery.EmptyInstalledAt.IsZero()
	})
	mode.Store(emptyMode)
	if build(3) != p || len(p.Backends()) != 1 {
		t.Fatal("empty preflight withdrew live targets before commit")
	}
	r.Abort()
	if len(p.Backends()) != 1 {
		t.Fatal("aborting staged empty preflight changed membership")
	}
	build(3)
	r.Commit()
	if len(p.Backends()) != 0 {
		t.Fatal("accepted empty worker replacement left a backend selectable")
	}
	r.Activate()
	eventually(t, func() bool {
		h, _ := view.ReadDiscoveryHealth(4)
		return h.Total == 0 && h.Discovery.EgressGeneration == 3 && h.Discovery.Outcome == DiscoveryAcceptedEmpty
	})
	freshness := r.DiscoveryFreshness()
	if len(freshness) != 1 || !freshness[0].InstalledEmpty || freshness[0].LastSuccess.IsZero() {
		t.Fatalf("wrong authoritative empty freshness: %+v", freshness)
	}

	mode.Store(readyMode)
	build(4)
	r.Commit()
	r.Activate()
	attempt, err := p.Pick()
	if err != nil {
		t.Fatalf("select before pool rebuild: %v", err)
	}
	defer p.Release(attempt.Backend)
	up.Discovery.Refresh = config.Duration(2 * time.Hour)
	mode.Store(emptyMode)
	replacement := build(4)
	if replacement == p {
		t.Fatal("changed discovery block did not build a replacement pool")
	}
	r.Commit()
	r.Activate()
	replacementView := replacement.Snapshot()
	eventually(t, func() bool {
		h, _ := replacementView.ReadDiscoveryHealth(4)
		return h.Discovery.Outcome == DiscoveryAcceptedEmpty
	})
	writes := healthyWrites.Load()
	if !p.MarkFailure(attempt) {
		t.Fatal("negative control: the draining attempt did not trip the retired member's circuit")
	}
	if count, published := healthyCount.Load(), healthyWrites.Load(); count != 0 || published != writes {
		t.Fatalf("retired pool published to the live gauge: count=%d, writes=%d (was %d)", count, published, writes)
	}
}

func TestK8sDiscovererResolve(t *testing.T) {
	const payload = `{
	  "items": [
	    {
	      "ports": [{"name":"http","port":8080},{"name":"metrics","port":9090}],
	      "endpoints": [
	        {"addresses":["10.1.0.1"],"conditions":{"ready":true}},
	        {"addresses":["10.1.0.2"],"conditions":{"ready":false}},
	        {"addresses":["10.1.0.3"],"conditions":{}}
	      ]
	    }
	  ]
	}`

	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{
		Type: "kubernetes",
		Kubernetes: &config.KubernetesDiscovery{
			Namespace:             "default",
			Service:               "web",
			Port:                  "http",
			APIServer:             srv.URL,
			Token:                 "tok",
			InsecureSkipTLSVerify: true,
		},
	}, nil)
	if err != nil {
		t.Fatalf("newKubernetesDiscoverer: %v", err)
	}

	targets, err := d.Resolve(context.Background())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// Ready endpoint + the nil-condition endpoint (treated as ready); the
	// explicitly not-ready one is skipped. Port "http" -> 8080.
	if len(targets) != 2 {
		t.Fatalf("got %d targets, want 2", len(targets))
	}
	want := map[string]bool{"10.1.0.1:8080": true, "10.1.0.3:8080": true}
	for _, tg := range targets {
		if !want[tg.Address] {
			t.Errorf("unexpected target %q", tg.Address)
		}
	}

	if gotPath != "/apis/discovery.k8s.io/v1/namespaces/default/endpointslices" {
		t.Errorf("path = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "kubernetes.io%2Fservice-name") || !strings.Contains(gotQuery, "web") {
		t.Errorf("query = %q, want service-name label selector for web", gotQuery)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("auth = %q, want Bearer tok", gotAuth)
	}
	if d.Describe() != "kubernetes:default/web" {
		t.Errorf("Describe = %q", d.Describe())
	}
}

func TestK8sDiscovererFollowsAllEndpointSlicePages(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Query().Get("labelSelector") != "kubernetes.io/service-name=web" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("page %d lost service selector or authorization", requests)
		}
		switch r.URL.Query().Get("continue") {
		case "":
			_, _ = w.Write([]byte(`{"metadata":{"continue":"next/page"},"items":[{"ports":[{"port":8080}],"endpoints":[{"addresses":["10.1.0.1"]}]}]}`))
		case "next/page":
			_, _ = w.Write([]byte(`{"items":[{"ports":[{"port":8080}],"endpoints":[{"addresses":["10.1.0.2"]}]}]}`))
		default:
			t.Errorf("unexpected continue token %q", r.URL.Query().Get("continue"))
		}
	}))
	defer srv.Close()
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: srv.URL, Token: "tok",
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := d.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 || len(targets) != 2 || targets[0].Address != "10.1.0.1:8080" || targets[1].Address != "10.1.0.2:8080" {
		t.Fatalf("requests=%d targets=%+v, want both pages", requests, targets)
	}
}

func TestK8sDiscovererDiscardsIncompleteList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("continue") == "" {
			_, _ = w.Write([]byte(`{"metadata":{"continue":"next"},"items":[{"ports":[{"port":8080}],"endpoints":[{"addresses":["10.1.0.1"]}]}]}`))
			return
		}
		http.Error(w, "expired", http.StatusGone)
	}))
	defer srv.Close()
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: srv.URL,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if targets, err := d.Resolve(context.Background()); err == nil || len(targets) != 0 {
		t.Fatalf("incomplete list targets=%+v err=%v, want error without partial targets", targets, err)
	}
}

func TestK8sDiscovererRejectsUnboundedPagination(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte(`{"metadata":{"continue":"page-` + strconv.Itoa(requests) + `"},"items":[]}`))
	}))
	defer srv.Close()
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: srv.URL,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if targets, err := d.Resolve(context.Background()); err == nil || len(targets) != 0 || requests != maxK8sDiscoveryPages {
		t.Fatalf("targets=%+v err=%v requests=%d, want bounded failure", targets, err, requests)
	}
}

func TestK8sDiscovererRejectsOversizedContinueToken(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte(`{"metadata":{"continue":"` + strings.Repeat("x", maxK8sContinueBytes+1) + `"},"items":[]}`))
	}))
	defer srv.Close()
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: srv.URL,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if targets, err := d.Resolve(context.Background()); err == nil || len(targets) != 0 || requests != 1 {
		t.Fatalf("targets=%+v err=%v requests=%d, want local rejection", targets, err, requests)
	}
}

func TestK8sDiscovererReloadsMountedToken(t *testing.T) {
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"items":[{"ports":[{"port":8080}],"endpoints":[{"addresses":["10.1.0.1"]}]}]}`))
	}))
	defer srv.Close()
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: srv.URL,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mounted := filepath.Join(t.TempDir(), "token")
	k := d.(*k8sDiscoverer)
	k.tokenFile = mounted
	for _, token := range []string{"first", "rotated"} {
		if err := os.WriteFile(mounted, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := k.Resolve(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(tokens) != 2 || tokens[0] != "Bearer first" || tokens[1] != "Bearer rotated" {
		t.Fatalf("observed tokens = %v, want old then rotated", tokens)
	}
	if err := os.Remove(mounted); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Resolve(context.Background()); err == nil {
		t.Fatal("missing mounted token must fail the refresh")
	}
	if len(tokens) != 2 {
		t.Fatal("missing mounted token caused an unauthenticated API request")
	}
	if err := os.WriteFile(mounted, []byte("token"+strings.Repeat(" ", 64<<10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Resolve(context.Background()); err == nil || len(tokens) != 2 {
		t.Fatalf("oversized mounted token: err=%v requests=%d, want local rejection", err, len(tokens))
	}
}

func TestK8sMountedTokenReadFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	for _, contents := range []string{"", strings.Repeat("x", (64<<10)+1)} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if token, err := readK8sMountedToken(path); err == nil || token != "" {
			t.Fatalf("size=%d token=%q err=%v, want rejection", len(contents), token, err)
		}
	}
}

func TestK8sDiscovererRejectsAPIRedirect(t *testing.T) {
	var forwarded bool
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded = true
	}))
	defer destination.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", destination.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
		Namespace: "default", Service: "web", APIServer: redirect.URL, Token: "secret",
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resolve(context.Background()); err == nil {
		t.Fatal("redirected discovery response must fail")
	}
	if forwarded {
		t.Fatal("redirect target received a discovery request")
	}
}

func TestK8sSelectPort(t *testing.T) {
	d := &k8sDiscoverer{}
	ports := []k8sPort{{Name: "http", Port: 8080}, {Name: "grpc", Port: 9090}}

	d.port = ""
	if got := d.selectPort(ports); got != 8080 {
		t.Errorf("empty port -> %d, want first 8080", got)
	}
	d.port = "grpc"
	if got := d.selectPort(ports); got != 9090 {
		t.Errorf("named grpc -> %d, want 9090", got)
	}
	d.port = "9090"
	if got := d.selectPort(ports); got != 9090 {
		t.Errorf("numeric 9090 -> %d, want 9090", got)
	}
	d.port = "nope"
	if got := d.selectPort(ports); got != 0 {
		t.Errorf("unmatched -> %d, want 0", got)
	}
}

func TestK8sRequiresNamespaceAndService(t *testing.T) {
	if _, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{Service: "web", APIServer: "https://x"}}, nil); err == nil {
		t.Fatal("expected error: kubernetes without namespace")
	}
}

func TestK8sRejectsMalformedAPIServerAtConstruction(t *testing.T) {
	for _, apiServer := range []string{"ftp://api.example.test", "https://user:secret@api.example.test", "https://api.example.test?token=secret", "https://api.example.test?", "https://api.example.test/#fragment", "not-a-url"} {
		t.Run(apiServer, func(t *testing.T) {
			_, err := newKubernetesDiscoverer(config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
				Namespace: "default", Service: "web", APIServer: apiServer,
			}}, nil)
			if err == nil || !strings.Contains(err.Error(), "api_server") {
				t.Fatalf("invalid API URL %q: %v", apiServer, err)
			}
		})
	}
}

func TestK8sExplicitCAFailsClosed(t *testing.T) {
	malformed := filepath.Join(t.TempDir(), "malformed.pem")
	if err := os.WriteFile(malformed, []byte("not a PEM certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, caFile := range []string{filepath.Join(t.TempDir(), "missing.pem"), malformed} {
		t.Run(filepath.Base(caFile), func(t *testing.T) {
			_, err := newKubernetesDiscoverer(config.DiscoveryConfig{
				Type: "kubernetes",
				Kubernetes: &config.KubernetesDiscovery{
					Namespace: "default", Service: "web", APIServer: "https://api.example.test", CAFile: caFile,
				},
			}, nil)
			if err == nil || !strings.Contains(err.Error(), "ca_file") {
				t.Fatalf("explicit CA %q: got %v, want a ca_file error", caFile, err)
			}
		})
	}
}

func TestK8sMountedCARejectsMalformedAndOversizedBundles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mounted.pem")
	if pool, err := loadK8sCABundle(path, false); err != nil || pool != nil {
		t.Fatalf("absent mounted CA: pool=%v err=%v", pool, err)
	}
	for _, data := range []string{"not PEM", strings.Repeat("x", (1<<20)+1)} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if pool, err := loadK8sCABundle(path, false); err == nil || pool != nil {
			t.Fatalf("mounted CA size %d silently fell back to system roots", len(data))
		}
	}
}

// k8sDiscoverer builds a discoverer against srv guarded by an egress policy that
// allows the given entry. It shares the payload/setup of TestK8sDiscovererResolve.
func newK8sEgressDiscoverer(t *testing.T, apiServer string, allow ...string) Discoverer {
	t.Helper()
	pol, err := egress.New(config.EgressConfig{Enabled: true, Allow: allow})
	if err != nil {
		t.Fatalf("egress.New: %v", err)
	}
	dial := pol.For(egress.SubsystemDiscovery).DialContext(&net.Dialer{Timeout: 2 * time.Second})
	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{
		Type: "kubernetes",
		Kubernetes: &config.KubernetesDiscovery{
			Namespace:             "default",
			Service:               "web",
			Port:                  "http",
			APIServer:             apiServer,
			Token:                 "tok",
			InsecureSkipTLSVerify: true,
		},
	}, dial)
	if err != nil {
		t.Fatalf("newKubernetesDiscoverer: %v", err)
	}
	return d
}

// TestK8sDiscovererEgressAllowed proves the Kubernetes API client honours an
// allowing egress guard: the endpointslice fetch to a permitted API server
// resolves normally.
func TestK8sDiscovererEgressAllowed(t *testing.T) {
	const payload = `{"items":[{"ports":[{"name":"http","port":8080}],"endpoints":[{"addresses":["10.1.0.1"],"conditions":{"ready":true}}]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	// srv listens on 127.0.0.1, inside the allow-list.
	d := newK8sEgressDiscoverer(t, srv.URL, "127.0.0.0/8")
	targets, err := d.Resolve(context.Background())
	if err != nil {
		t.Fatalf("Resolve through an allowing egress guard: %v", err)
	}
	if len(targets) != 1 || targets[0].Address != "10.1.0.1:8080" {
		t.Errorf("targets = %+v, want one 10.1.0.1:8080", targets)
	}
}

// TestK8sDiscovererEgressBlocked proves a disallowed API server address fails
// the resolve rather than reaching an unapproved Kubernetes endpoint.
func TestK8sDiscovererEgressBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	// srv is on 127.0.0.1 but the allow-list only permits 10.0.0.0/8.
	d := newK8sEgressDiscoverer(t, srv.URL, "10.0.0.0/8")
	if _, err := d.Resolve(context.Background()); err == nil {
		t.Error("expected Resolve to fail when the API server is outside the egress allow-list")
	}
}

// TestK8sDiscovererReadsTargetRefUID pins that the pod UID reaches the Target.
// It is the only identity Kubernetes offers that survives a pod IP being
// recycled, which it does within seconds, so without it a replacement pod
// inherits the failure history of the one it replaced.
func TestK8sDiscovererReadsTargetRefUID(t *testing.T) {
	const payload = `{
	  "items": [
	    {
	      "ports": [{"name":"http","port":8080}],
	      "endpoints": [
	        {"addresses":["10.1.0.1"],"conditions":{"ready":true},"targetRef":{"kind":"Pod","name":"web-0","uid":"uid-aaa"}},
	        {"addresses":["10.1.0.2"],"conditions":{"ready":true}}
	      ]
	    }
	  ]
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	d, err := newKubernetesDiscoverer(config.DiscoveryConfig{
		Type: "kubernetes",
		Kubernetes: &config.KubernetesDiscovery{
			Namespace: "default", Service: "web", Port: "http",
			APIServer: srv.URL, Token: "tok", InsecureSkipTLSVerify: true,
		},
	}, nil)
	if err != nil {
		t.Fatalf("newKubernetesDiscoverer: %v", err)
	}

	targets, err := d.Resolve(context.Background())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	got := map[string]string{}
	for _, tg := range targets {
		got[tg.Address] = tg.ID
	}
	if got["10.1.0.1:8080"] != "uid-aaa" {
		t.Fatalf("targetRef UID = %q, want uid-aaa", got["10.1.0.1:8080"])
	}
	// An endpoint without a targetRef is still a usable backend; it simply has
	// no identity beyond its address.
	if got["10.1.0.2:8080"] != "" {
		t.Fatalf("an endpoint with no targetRef reported ID %q, want empty", got["10.1.0.2:8080"])
	}
}
