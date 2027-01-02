// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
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

func TestBoundedMemberDrainFullDuplexUploadHTTP2(t *testing.T) {
	testBoundedMemberDrainHTTPStreams(t, 2, func(h http.Handler) (*http.Client, string, func()) {
		front := httptest.NewUnstartedServer(h)
		front.EnableHTTP2 = true
		front.StartTLS()
		return front.Client(), front.URL, front.Close
	}, true)
}

func testBoundedMemberDrainHTTPStreams(t *testing.T, proto int, start func(http.Handler) (*http.Client, string, func()), duplex ...bool) {
	upload := len(duplex) != 0 && duplex[0]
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
			if upload {
				if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
					t.Error(err)
					return
				}
				var start [1]byte
				if _, err := io.ReadFull(r.Body, start[:]); err != nil || start[0] != 'u' {
					t.Errorf("initial upload: %q %v", start, err)
					return
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, id+"\n")
			w.(http.Flusher).Flush()
			entered <- id
			if upload {
				// Keep the request-body owner alive after response headers and
				// a response chunk are sent. Force must close both directions.
				_, _ = io.Copy(io.Discard, r.Body)
			} else {
				select {
				case <-r.Context().Done():
				case <-release:
				}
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
	var uploads []*io.PipeWriter
	defer func() {
		for _, pw := range uploads {
			_ = pw.Close()
		}
	}()
	request := func(path string) *http.Response {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)
		method := http.MethodGet
		var body io.Reader
		if upload && path == "/stream" {
			pr, pw := io.Pipe()
			uploads = append(uploads, pw)
			t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
			method, body = http.MethodPost, pr
			go func() { _, _ = pw.Write([]byte("u")) }()
		}
		req, _ := http.NewRequestWithContext(ctx, method, base+path, body)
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
	// Backend notifications can arrive in either order: a Flush may deliver
	// bytes to the client before the origin goroutine records its admission.
	// Identify the streams by their actual response bytes, not channel order.
	readOrigin := func(r *http.Response) string {
		t.Helper()
		var marker [2]byte
		if _, err := io.ReadFull(r.Body, marker[:]); err != nil || (marker[0] != 'a' && marker[0] != 'b') || marker[1] != '\n' {
			t.Fatalf("origin marker %q: %v", marker, err)
		}
		return string(marker[0])
	}
	drained, peer := readOrigin(first), readOrigin(second)
	if drained == peer {
		t.Fatal("both admissions selected same member")
	}
	seen := map[string]bool{}
	for range 2 {
		select {
		case id := <-entered:
			seen[id] = true
		case <-time.After(4 * time.Second):
			t.Fatal("origin admission notification missing")
		}
	}
	if !seen[drained] || !seen[peer] {
		t.Fatalf("unexpected origin admissions: %v", seen)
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

// A non-cooperating upgraded peer receives the protocol close and then the
// bounded transport fallback. The selected member is not safe to stop until
// the real tunnel and both copy directions have released admission.
func TestBoundedMemberDrainHTTP1Upgrade(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	reg := upstream.NewRegistry(upstream.RegistryOptions{Logger: factory.Log, DialContext: (&net.Dialer{}).DialContext})
	defer reg.CloseAll()
	factory.PoolReg, factory.GenRes = reg, NewGenerationResources(reg)
	ended := make(chan string, 2)
	origin := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ws" {
				_, _ = io.WriteString(w, id)
				return
			}
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			defer func() { ended <- id }()
			sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: %s\r\nX-Backend: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]), id)
			if err := rw.Flush(); err != nil {
				t.Error(err)
				return
			}
			// Deliberately do not acknowledge the close frame.
			_, _ = io.Copy(io.Discard, rw)
		}))
	}
	a, b := origin("a"), origin("b")
	defer a.Close()
	defer b.Close()
	addresses := map[string]string{"a": a.Listener.Addr().String(), "b": b.Listener.Addr().String()}
	type generation struct {
		h http.Handler
		s upstream.SnapshotMap
	}
	var serving atomic.Pointer[generation]
	publish := func(drained string) {
		t.Helper()
		cfg := config.ProxyTarget("http://api", "127.0.0.1:18877")
		cfg.Upstreams = []config.UpstreamConfig{{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{
			{Address: addresses["a"], Weight: 1, Maintenance: drained == "a"},
			{Address: addresses["b"], Weight: 1, Maintenance: drained == "b"},
		}}}
		handlers, _, commit, abort, err := factory.Prepare(t.Context(), cfg)
		if err != nil {
			abort()
			t.Fatal(err)
		}
		snaps, retire := commit()
		t.Cleanup(retire)
		reg.Activate()
		serving.Store(&generation{handlers[cfg.Servers[0].Listen], snaps})
	}
	publish("")
	exchanges := respwriter.NewExchangeRegistry()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g := serving.Load()
		r = r.WithContext(upstream.WithSnapshot(r.Context(), g.s))
		w, r, ex, done := exchanges.Admit(w, r, respwriter.EntryCoord{})
		defer done()
		g.h.ServeHTTP(w, r)
		if ex.ShouldAbortStream() {
			panic(http.ErrAbortHandler)
		}
	}))
	defer front.Close()
	conn, err := net.DialTimeout("tcp", front.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	_, _ = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", front.Listener.Addr())
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	id := resp.Header.Get("X-Backend")
	if addresses[id] == "" {
		t.Fatalf("missing backend identity: %q", id)
	}
	publish(id)
	st, err := reg.MemberDrain("api", addresses[id])
	if err != nil || st.Inflight != 1 || st.SafeToStop {
		t.Fatalf("before closure: %+v %v", st, err)
	}
	if _, err := reg.StartMemberDrain("api", addresses[id], st.Generation, upstream.MemberDrainForce, 10*time.Millisecond, ""); err != nil {
		t.Fatal(err)
	}
	// The close code is 1001 Going Away. The optional reason is not contractual.
	header := make([]byte, 2)
	if _, err := io.ReadFull(br, header); err != nil || header[0] != 0x88 || header[1] < 2 || header[1] > 125 {
		t.Fatalf("close frame: %x %v", header, err)
	}
	payload := make([]byte, int(header[1]))
	if _, err := io.ReadFull(br, payload); err != nil || payload[0] != 3 || payload[1] != 233 {
		t.Fatalf("close status: %x %v", payload, err)
	}
	select {
	case got := <-ended:
		if got != id {
			t.Fatalf("unrelated tunnel terminated: %s", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("non-cooperative origin was not closed")
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		st, err = reg.MemberDrain("api", addresses[id])
		if err != nil {
			t.Fatal(err)
		}
		if st.State == "complete" {
			if !st.SafeToStop || st.Inflight != 0 || st.Forced != 1 {
				t.Fatalf("terminal evidence: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("close did not complete: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	ordinary, err := front.Client().Get(front.URL + "/ordinary")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(ordinary.Body)
	ordinary.Body.Close()
	if err != nil || string(body) == id || addresses[string(body)] == "" {
		t.Fatalf("peer unavailable: %q %v", body, err)
	}
}
