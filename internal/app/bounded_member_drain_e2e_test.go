// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/respwriter"
	"jul/internal/upstream"
)

func TestBoundedMemberDrainRealHTTPStreams(t *testing.T) {
	for _, proto := range []int{1, 2} {
		name := "h1"
		if proto == 2 {
			name = "h2"
		}
		t.Run(name, func(t *testing.T) {
			testBoundedMemberDrainHTTPStreams(t, proto, func(h http.Handler) (*http.Client, string, func()) {
				front := httptest.NewUnstartedServer(h)
				front.EnableHTTP2 = proto == 2
				if proto == 2 {
					front.StartTLS()
				} else {
					front.Start()
				}
				return front.Client(), front.URL, front.Close
			})
		})
	}
}

func testBoundedMemberDrainHTTPStreams(t *testing.T, proto int, start func(http.Handler) (*http.Client, string, func())) {
	t.Helper()
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	reg := upstream.NewRegistry(upstream.RegistryOptions{Logger: factory.Log, DialContext: (&net.Dialer{}).DialContext})
	defer reg.CloseAll()
	factory.PoolReg = reg
	factory.GenRes = NewGenerationResources(reg)
	entered := make(chan string, 2)
	ended := make(chan string, 2)
	release := make(chan struct{})
	defer close(release)
	origin := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/stream" {
				_, _ = io.WriteString(w, id)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, id+"\n")
			w.(http.Flusher).Flush()
			entered <- id
			select {
			case <-r.Context().Done():
			case <-release:
			}
			ended <- id
		}))
	}
	a, b := origin("a"), origin("b")
	defer a.Close()
	defer b.Close()
	address := map[string]string{"a": strings.TrimPrefix(a.URL, "http://"), "b": strings.TrimPrefix(b.URL, "http://")}
	type generation struct {
		h     http.Handler
		snaps upstream.SnapshotMap
	}
	var serving atomic.Pointer[generation]
	publish := func(drained string) {
		t.Helper()
		cfg := &config.Config{Upstreams: []config.UpstreamConfig{{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address["a"], Weight: 1, Maintenance: drained == "a"}, {Address: address["b"], Weight: 1, Maintenance: drained == "b"}}}}, Servers: []config.ServerConfig{{Listen: "127.0.0.1:18877", Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://api"}}}}}
		handlers, _, commit, abort, err := factory.Prepare(t.Context(), cfg)
		if err != nil {
			abort()
			t.Fatal(err)
		}
		snaps, retire := commit()
		t.Cleanup(retire)
		reg.Activate()
		serving.Store(&generation{handlers["127.0.0.1:18877"], snaps})
	}
	publish("")
	exchanges := respwriter.NewExchangeRegistry()
	client, base, closeFront := start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g := serving.Load()
		r = r.WithContext(upstream.WithSnapshot(r.Context(), g.snaps))
		w, r, ex, done := exchanges.Admit(w, r, respwriter.EntryCoord{})
		defer done()
		g.h.ServeHTTP(w, r)
		if ex.ShouldAbortStream() {
			panic(http.ErrAbortHandler)
		}
	}))
	defer closeFront()
	request := func(path string) *http.Response {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first, second := request("/stream"), request("/stream")
	defer first.Body.Close()
	defer second.Body.Close()
	if first.ProtoMajor != proto || second.ProtoMajor != proto {
		t.Fatalf("wrong frontend protocols %s %s", first.Proto, second.Proto)
	}
	drained, peer := <-entered, <-entered
	if drained == peer {
		t.Fatal("both admissions selected same member")
	}
	// Prove the first stream has received its actual backend bytes.
	one := make([]byte, 2)
	if _, err := io.ReadFull(first.Body, one); err != nil || string(one) != drained+"\n" {
		t.Fatalf("first %q %v", one, err)
	}
	publish(drained)
	readStatus := func() upstream.MemberDrainStatus {
		t.Helper()
		s, err := reg.MemberDrain("api", address[drained])
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	initial := readStatus()
	if initial.SafeToStop || initial.Inflight != 1 {
		t.Fatalf("initial: %+v", initial)
	}
	if _, err := reg.StartMemberDrain("api", address[drained], initial.Generation, upstream.MemberDrainObserve, 10*time.Millisecond, ""); err != nil {
		t.Fatal(err)
	}
	await := func(want string) upstream.MemberDrainStatus {
		t.Helper()
		deadline := time.NewTimer(4 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			s := readStatus()
			if s.State == want {
				return s
			}
			select {
			case <-deadline.C:
				t.Fatalf("waiting %s: %+v", want, s)
			case <-ticker.C:
			}
		}
	}
	if s := await("incomplete"); s.SafeToStop || s.Inflight != 1 {
		t.Fatalf("observation killed traffic: %+v", s)
	}
	select {
	case id := <-ended:
		t.Fatalf("observation ended %s", id)
	default:
	}
	initial = readStatus()
	if _, err := reg.StartMemberDrain("api", address[drained], initial.Generation, upstream.MemberDrainForce, 20*time.Millisecond, initial.Operation); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-ended:
		if id != drained {
			t.Fatalf("collateral: %s", id)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("forced drain did not cancel origin")
	}
	if s := await("complete"); !s.SafeToStop || s.Forced != 1 || s.Inflight != 0 {
		t.Fatalf("completion: %+v", s)
	}
	select {
	case id := <-ended:
		t.Fatalf("collateral: %s", id)
	default:
	}
	response := request("/ordinary")
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || string(body) != peer {
		t.Fatalf("new dispatch: %q %v", body, err)
	}
	second.Body.Close()
}
