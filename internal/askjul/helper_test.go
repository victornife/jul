// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCanonicalEndpointRejectsUnsafeVariants(t *testing.T) {
	tests := []struct {
		name string
		url  string
		host string
	}{
		{name: "http", url: "http://api.example.test/v1/chat/completions", host: "api.example.test"},
		{name: "userinfo", url: "https://user:pass@api.example.test/v1/chat/completions", host: "api.example.test"},
		{name: "query", url: "https://api.example.test/v1/chat/completions?redirect=https://other.test", host: "api.example.test"},
		{name: "fragment", url: "https://api.example.test/v1/chat/completions#fragment", host: "api.example.test"},
		{name: "wrong-path", url: "https://api.example.test/v1/other", host: "api.example.test"},
		{name: "wrong-host", url: "https://other.example.test/v1/chat/completions", host: "api.example.test"},
		{name: "nonstandard-port", url: "https://api.example.test:8443/v1/chat/completions", host: "api.example.test"},
		{name: "ip-literal", url: "https://127.0.0.1/v1/chat/completions", host: "127.0.0.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := canonicalEndpoint(tt.url, tt.host); err == nil {
				t.Fatalf("unsafe destination accepted as %q", got)
			}
		})
	}
	got, err := canonicalEndpoint("https://API.example.test:443/v1/chat/completions", "api.example.test")
	if err != nil || got != "https://api.example.test/v1/chat/completions" {
		t.Fatalf("canonical endpoint = %q, %v", got, err)
	}
}

func TestPublicAddressRejectsPrivateAndReservedRanges(t *testing.T) {
	blocked := []string{
		"0.0.0.0",
		"10.0.0.1",
		"100.64.0.1",
		"127.0.0.1",
		"169.254.169.254",
		"192.0.2.1",
		"192.168.1.1",
		"198.18.0.1",
		"203.0.113.1",
		"224.0.0.1",
		"::",
		"::1",
		"fc00::1",
		"fe80::1",
		"2001:db8::1",
		"64:ff9b::a00:1",
	}
	for _, raw := range blocked {
		ip := netip.MustParseAddr(raw)
		if publicAddress(ip) {
			t.Errorf("non-public address %s accepted", ip)
		}
	}
	for _, raw := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if ip := netip.MustParseAddr(raw); !publicAddress(ip) {
			t.Errorf("public address %s rejected", ip)
		}
	}
}

func TestSafeTransportRejectsPrivateDNSAndDialsOnlyResolvedIPs(t *testing.T) {
	privateLookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	dialCalled := false
	client := safeHTTPClientWithDependencies(
		"https://api.openai.com/v1/chat/completions",
		"api.openai.com",
		privateLookup,
		func(context.Context, string, string) (net.Conn, error) {
			dialCalled = true
			return nil, errors.New("must not dial private address")
		},
		publicAddress,
	)
	req, err := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req); !errors.Is(err, errDestinationRefused) || dialCalled {
		t.Fatalf("private DNS result was not rejected before dial: err=%v dial=%t", err, dialCalled)
	}
}

func TestSafeTransportRejectsDNSFailuresHostMismatchAndDialFailures(t *testing.T) {
	tests := []struct {
		name   string
		lookup func(context.Context, string) ([]net.IPAddr, error)
		host   string
		url    string
	}{
		{name: "dns-error", host: "api.openai.com", url: "https://api.openai.com/v1/chat/completions",
			lookup: func(context.Context, string) ([]net.IPAddr, error) { return nil, errors.New("dns failed") }},
		{name: "empty-dns", host: "api.openai.com", url: "https://api.openai.com/v1/chat/completions",
			lookup: func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }},
		{name: "wrong-allowed-host", host: "other.example", url: "https://api.openai.com/v1/chat/completions",
			lookup: func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }},
		{name: "wrong-request-host", host: "api.openai.com", url: "https://other.example/v1/chat/completions",
			lookup: func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := safeHTTPClientWithDependencies(
				"https://api.openai.com/v1/chat/completions", tt.host, tt.lookup,
				func(context.Context, string, string) (net.Conn, error) {
					return nil, errors.New("unexpected dial")
				}, publicAddress,
			)
			req, err := http.NewRequest(http.MethodPost, tt.url, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Do(req); !errors.Is(err, errDestinationRefused) {
				t.Fatalf("unsafe destination error = %v", err)
			}
		})
	}

	dials := 0
	client := safeHTTPClientWithDependencies(
		"https://api.openai.com/v1/chat/completions", "api.openai.com",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("8.8.8.8")}}, nil
		},
		func(_ context.Context, _, address string) (net.Conn, error) {
			dials++
			if address != "1.1.1.1:443" && address != "8.8.8.8:443" {
				t.Errorf("dialed unvalidated address %q", address)
			}
			return nil, fmt.Errorf("dial failed: %s", address)
		}, publicAddress,
	)
	req, err := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.Do(req)
	if dials != 2 {
		t.Fatalf("dial attempts = %d, want both validated addresses", dials)
	}
}

func TestCompleteRequestValidatesProviderRequestAndResponse(t *testing.T) {
	tests := []struct {
		name   string
		change func(*helperRequest)
		reason string
	}{
		{name: "missing-credential", change: func(r *helperRequest) { r.Credential = nil }, reason: "request_invalid"},
		{name: "whitespace-credential", change: func(r *helperRequest) { r.Credential = []byte("sk-token\t") }, reason: "request_invalid"},
		{name: "oversized-credential", change: func(r *helperRequest) { r.Credential = []byte(strings.Repeat("x", 8<<10+1)) }, reason: "request_invalid"},
		{name: "missing-model", change: func(r *helperRequest) { r.Model = "" }, reason: "request_invalid"},
		{name: "oversized-model", change: func(r *helperRequest) { r.Model = strings.Repeat("m", 129) }, reason: "request_invalid"},
		{name: "noncanonical-endpoint", change: func(r *helperRequest) { r.Endpoint = "https://API.openai.com/v1/chat/completions" }, reason: "destination_refused"},
		{name: "missing-payload", change: func(r *helperRequest) { r.Payload = nil }, reason: "request_invalid"},
		{name: "oversized-payload", change: func(r *helperRequest) { r.Payload = json.RawMessage(`"` + strings.Repeat("x", maxRequestBytes) + `"`) }, reason: "request_invalid"},
		{name: "unknown-payload-field", change: func(r *helperRequest) {
			r.Payload = json.RawMessage(`{"model":"qualification-model","messages":[],"stream":false,"max_tokens":1024,"extra":true}`)
		}, reason: "request_invalid"},
		{name: "trailing-payload", change: func(r *helperRequest) { r.Payload = append(r.Payload, []byte(` {}`)...) }, reason: "request_invalid"},
		{name: "model-mismatch", change: func(r *helperRequest) {
			r.Payload = json.RawMessage(`{"model":"other","messages":[{"role":"system"},{"role":"user"}],"stream":false,"max_tokens":1024}`)
		}, reason: "request_invalid"},
		{name: "streaming", change: func(r *helperRequest) {
			r.Payload = json.RawMessage(`{"model":"qualification-model","messages":[{"role":"system"},{"role":"user"}],"stream":true,"max_tokens":1024}`)
		}, reason: "request_invalid"},
		{name: "wrong-message-count", change: func(r *helperRequest) {
			r.Payload = json.RawMessage(`{"model":"qualification-model","messages":[{"role":"system"}],"stream":false,"max_tokens":1024}`)
		}, reason: "request_invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := validHelperRequest()
			tt.change(&request)
			response := completeRequestWithClient(context.Background(), request, nil)
			if response.Reason != tt.reason || response.Egress != egressNotSent {
				t.Fatalf("invalid request response = %+v", response)
			}
		})
	}

	testsResponse := []struct {
		name string
		body io.ReadCloser
		want string
	}{
		{name: "body-read-failure", body: failingReadCloser{}, want: "provider_unavailable"},
		{name: "oversized", body: io.NopCloser(strings.NewReader(strings.Repeat("x", maxResponseBytes+1))), want: "provider_response_oversize"},
		{name: "invalid-json", body: io.NopCloser(strings.NewReader("not-json")), want: "provider_response_invalid"},
		{name: "valid", body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"answer"}}]}`)), want: ""},
	}
	for _, tt := range testsResponse {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: tt.body, Header: make(http.Header)}, nil
			})}
			response := completeRequestWithClient(context.Background(), validHelperRequest(), client)
			if response.Reason != tt.want || response.Egress != egressSent {
				t.Fatalf("provider response = %+v", response)
			}
			if tt.name == "valid" && response.Content != "answer" {
				t.Fatalf("content = %q", response.Content)
			}
		})
	}
}

func TestCompleteRequestClassifiesTransportFailures(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		reason string
	}{
		{name: "destination", err: errDestinationRefused, reason: "destination_refused"},
		{name: "deadline", err: context.DeadlineExceeded, reason: "request_timeout"},
		{name: "provider", err: errors.New("private transport detail"), reason: "provider_unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, tt.err
			})}
			response := completeRequestWithClient(context.Background(), validHelperRequest(), client)
			want := egressUnknown
			if tt.reason == "destination_refused" {
				want = egressNotSent
			}
			if response.Reason != tt.reason || response.Egress != want {
				t.Fatalf("transport response = %+v", response)
			}
		})
	}
}

func TestHelperEntryPointsRejectMalformedFramesWithoutNetwork(t *testing.T) {
	for _, input := range []string{
		"short", string([]byte{0, 0, 0, 1, '{'}),
	} {
		var output bytes.Buffer
		if err := RunHelper(strings.NewReader(input), &output); err == nil {
			t.Fatalf("malformed helper frame %q accepted", input)
		}
	}
	for _, body := range []string{
		"not-json",
		`{"endpoint":"https://api.openai.com/v1/chat/completions","allowed_host":"api.openai.com","model":"m","credential":"x","payload":"{}"} {}`,
	} {
		var input, output bytes.Buffer
		if err := writeFrame(&input, []byte(body), maxHelperRequestBytes); err != nil {
			t.Fatal(err)
		}
		if err := runHelper(&input, &output); err == nil {
			t.Fatalf("invalid helper body %q accepted", body)
		}
	}
	var input, output bytes.Buffer
	if err := writeFrame(&input, []byte(`{"endpoint":"https://api.openai.com/v1/chat/completions","allowed_host":"api.openai.com","model":"m","credential":"","payload":"{}"}`), maxHelperRequestBytes); err != nil {
		t.Fatal(err)
	}
	if err := runHelper(&input, &output); err != nil {
		t.Fatal(err)
	}
	frame, err := readFrame(&output, maxHelperResponseBytes)
	if err != nil {
		t.Fatal(err)
	}
	var helperResp helperResponse
	if err := json.Unmarshal(frame, &helperResp); err != nil || helperResp.Reason != "request_invalid" {
		t.Fatalf("invalid request helper response = %+v, err=%v", helperResp, err)
	}
	input.Reset()
	if err := writeFrame(&input, []byte(`{"endpoint":"https://api.openai.com/v1/chat/completions","allowed_host":"api.openai.com","model":"m","credential":"","payload":"{}"}`), maxHelperRequestBytes); err != nil {
		t.Fatal(err)
	}
	if err := runHelper(&input, errorWriter{}); err == nil {
		t.Fatal("helper output write failure ignored")
	}
	response := completeRequest(context.Background(), helperRequest{})
	if response.Reason != "request_invalid" {
		t.Fatalf("completeRequest invalid input = %+v", response)
	}
	client := safeHTTPClient("https://api.openai.com/v1/chat/completions", "api.openai.com")
	if client.Timeout != requestDeadline || client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("safeHTTPClient did not apply bounded transport policy")
	}
}

func TestSafeTransportDialsOnlyResolvedIPs(t *testing.T) {
	var dialAddress string
	publicLookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
	}
	client := safeHTTPClientWithDependencies(
		"https://api.openai.com/v1/chat/completions",
		"api.openai.com",
		publicLookup,
		func(_ context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" {
				t.Errorf("dial network = %q", network)
			}
			dialAddress = address
			return nil, errors.New("test dial stopped before network")
		},
		publicAddress,
	)
	req, err := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.Do(req)
	if dialAddress != "1.1.1.1:443" {
		t.Fatalf("transport did not dial the validated address: %q", dialAddress)
	}
	if client.CheckRedirect == nil || client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirects are not disabled")
	}
	if transport, ok := client.Transport.(*http.Transport); !ok || transport.Proxy != nil || !transport.DisableKeepAlives {
		t.Fatal("transport inherited a proxy or can reuse a stale DNS connection")
	}
}

func TestCompletionParserAllowsProtocolMetadataButRejectsTools(t *testing.T) {
	valid := `{"id":"completion-id","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"{\"answer\":\"ok\"}"},"finish_reason":"stop"}],"usage":{"total_tokens":1}}`
	if content, err := parseCompletionResponse([]byte(valid)); err != nil || content != `{"answer":"ok"}` {
		t.Fatalf("valid completion = %q, %v", content, err)
	}
	withTools := `{"choices":[{"message":{"role":"assistant","content":"use a tool","tool_calls":[{"id":"call"}]}}]}`
	if _, err := parseCompletionResponse([]byte(withTools)); err == nil {
		t.Fatal("tool call was accepted")
	}
	for _, functionCall := range []string{`{"name":"run","arguments":"{}"}`, `{}`, `"run"`} {
		legacy := `{"choices":[{"message":{"role":"assistant","content":"use a function","function_call":` + functionCall + `}}]}`
		if _, err := parseCompletionResponse([]byte(legacy)); err == nil {
			t.Fatalf("legacy function_call %s was accepted", functionCall)
		}
	}
	nullCalls := `{"choices":[{"message":{"role":"assistant","content":"ok","tool_calls":null,"function_call":null}}]}`
	if content, err := parseCompletionResponse([]byte(nullCalls)); err != nil || content != "ok" {
		t.Fatalf("explicit null tool fields = %q, %v", content, err)
	}
	if _, err := parseCompletionResponse([]byte(`{"choices":[]}`)); err == nil {
		t.Fatal("empty completion was accepted")
	}
}

func TestProviderStatusErrorsAreClassifiedWithoutRawBodies(t *testing.T) {
	tests := []struct {
		status int
		reason string
	}{
		{status: http.StatusUnauthorized, reason: "credential_rejected"},
		{status: http.StatusForbidden, reason: "credential_rejected"},
		{status: http.StatusTooManyRequests, reason: "provider_rate_limited"},
		{status: http.StatusBadRequest, reason: "provider_rejected"},
		{status: http.StatusServiceUnavailable, reason: "provider_unavailable"},
		{status: http.StatusFound, reason: "provider_rejected"},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tt.status,
					Body:       io.NopCloser(strings.NewReader("private provider error")),
					Header:     make(http.Header),
				}, nil
			})}
			response := completeRequestWithClient(context.Background(), validHelperRequest(), client)
			if response.Reason != tt.reason || strings.Contains(response.Content, "private provider error") {
				t.Fatalf("status %d response = %+v", tt.status, response)
			}
		})
	}
}

func TestFrameBoundsAndTrailingData(t *testing.T) {
	var frame bytes.Buffer
	if err := writeFrame(&frame, []byte("safe"), 4); err != nil {
		t.Fatal(err)
	}

	body, err := readFrame(&frame, 4)
	if err != nil || string(body) != "safe" {
		t.Fatalf("frame = %q, %v", body, err)
	}
	if err := writeFrame(&frame, []byte("too large"), 4); err == nil {
		t.Fatal("oversized outgoing frame accepted")
	}
	if err := writeFrame(errorWriter{}, []byte("x"), 4); err == nil {
		t.Fatal("header write failure ignored")
	}
	if err := writeFrame(&failSecondWrite{}, []byte("x"), 4); err == nil {
		t.Fatal("body write failure ignored")
	}
	bad := bytes.NewBuffer([]byte{0, 0, 0, 1, 'x', 'y'})
	if _, err := readFrame(bad, 4); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing frame data not rejected: %v", err)
	}
	oversized := bytes.NewBuffer([]byte{0, 0, 0, 5})
	if _, err := readFrame(oversized, 4); err == nil {
		t.Fatal("oversized incoming frame accepted")
	}
	if _, err := readFrame(bytes.NewReader([]byte{0, 0}), 4); err == nil {
		t.Fatal("truncated frame header accepted")
	}
	if _, err := readFrame(bytes.NewReader([]byte{0, 0, 0, 2, 'x'}), 4); err == nil {
		t.Fatal("truncated frame body accepted")
	}
	var bounded boundedBuffer
	bounded.max = 2
	if n, err := bounded.Write([]byte("abc")); n != 3 || err != nil || !bounded.oversize || bounded.String() != "ab" {
		t.Fatalf("bounded buffer = %q, n=%d, err=%v, oversize=%t", bounded.String(), n, err, bounded.oversize)
	}
	var copied boundedBuffer
	copied.max = 4
	if n, err := io.Copy(&copied, strings.NewReader("abcdef")); n != 6 || err != nil || !copied.oversize || copied.String() != "abcd" {
		t.Fatalf("io.Copy bypassed the bound: %q, n=%d, err=%v, oversize=%t", copied.String(), n, err, copied.oversize)
	}
}

func TestParseHelperOutputRejectsInvalidAndOversizedFrames(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "malformed-json", body: "not-json"},
		{name: "unknown-field", body: `{"unexpected":true}`},
		{name: "trailing-json", body: `{"content":"answer"} {}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := &boundedBuffer{max: maxHelperResponseBytes}
			if err := writeFrame(output, []byte(tt.body), maxHelperResponseBytes); err != nil {
				t.Fatal(err)
			}
			if response := parseHelperOutput(output); response.Reason != "helper_response_invalid" || response.Egress != egressUnknown {
				t.Fatalf("helper output = %+v", response)
			}
		})
	}
	oversized := &boundedBuffer{max: maxHelperResponseBytes}
	if _, err := oversized.Write(bytes.Repeat([]byte("x"), maxHelperResponseBytes+1)); err != nil {
		t.Fatal(err)
	}
	if response := parseHelperOutput(oversized); response.Reason != "helper_response_oversize" || response.Egress != egressUnknown {
		t.Fatalf("oversized helper output = %+v", response)
	}
	for body, want := range map[string]providerEgress{
		`{"reason":"destination_refused","egress":"not_sent"}`: egressNotSent,
		`{"content":"answer","egress":"sent"}`:                 egressSent,
		`{"content":"answer","egress":"elsewhere"}`:            egressUnknown,
		`{"content":"answer"}`:                                 egressUnknown,
	} {
		output := &boundedBuffer{max: maxHelperResponseBytes}
		if err := writeFrame(output, []byte(body), maxHelperResponseBytes); err != nil {
			t.Fatal(err)
		}
		if response := parseHelperOutput(output); response.Egress != want {
			t.Fatalf("helper output %s egress = %q, want %q", body, response.Egress, want)
		}
	}
}

func validHelperRequest() helperRequest {
	return helperRequest{
		Endpoint:    "https://api.openai.com/v1/chat/completions",
		AllowedHost: "api.openai.com",
		Model:       "qualification-model",
		Credential:  []byte("fake-token"),
		Payload:     json.RawMessage(`{"model":"qualification-model","messages":[{"role":"system","content":"fixed"},{"role":"user","content":"curated"}],"stream":false,"max_tokens":1024}`),
	}
}

func TestProcessRunnerUsesSameExecutableAndFramedFakeProvider(t *testing.T) {
	t.Setenv("ASKJUL_PARENT_SECRET", "must-not-be-inherited")
	runner := processRunner{
		executable: os.Args[0],
		args:       []string{"-test.run=^TestAskJulHelperSubprocess$"},
		env:        []string{"ASKJUL_HELPER_TEST_CHILD=1"},
	}
	request := helperRequest{
		Endpoint:    "https://api.openai.com/v1/chat/completions",
		AllowedHost: "api.openai.com",
		Model:       "qualification-model",
		Credential:  []byte("fake-provider-token"),
		Payload:     json.RawMessage(`{"model":"qualification-model","messages":[{"role":"system","content":"fixed"},{"role":"user","content":"curated"}],"stream":false,"max_tokens":1024}`),
	}
	response := runner.Run(context.Background(), request)
	if response.Reason != "" || response.Content != `{"answer":"ok","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}` {
		t.Fatalf("same-executable helper response = %+v", response)
	}
}

func TestProcessRunnerClearsWholeStdinFrameAfterHelperExits(t *testing.T) {
	request := helperRequest{
		Endpoint:    "https://api.openai.com/v1/chat/completions",
		AllowedHost: "api.openai.com",
		Model:       "qualification-model",
		Credential:  []byte("fake-provider-token"),
		Payload:     json.RawMessage(`{"model":"qualification-model","messages":[{"role":"system","content":"fixed"},{"role":"user","content":"curated"}],"stream":false,"max_tokens":1024}`),
	}
	encodedCredential := base64.StdEncoding.EncodeToString(request.Credential)
	var frame []byte
	sawCredential := false
	runner := processRunner{
		executable: os.Args[0],
		args:       []string{"-test.run=^TestAskJulHelperSubprocess$"},
		env:        []string{"ASKJUL_HELPER_TEST_CHILD=1"},
		inspectFrame: func(b []byte) {
			frame = b
			sawCredential = bytes.Contains(b, []byte(encodedCredential))
		},
	}
	if got := runner.Run(context.Background(), request); got.Reason != "" || got.Egress != egressSent {
		t.Fatalf("helper result = %+v", got)
	}
	if !sawCredential || len(frame) < 5 {
		t.Fatalf("frame hook did not observe the credential-bearing frame (len=%d)", len(frame))
	}
	if !bytes.Equal(frame, make([]byte, len(frame))) {
		t.Fatal("consumed stdin frame still holds request bytes after the helper exited")
	}
}

func TestProcessRunnerClassifiesFailuresAndBoundsFrames(t *testing.T) {
	base := processRunner{
		executable: os.Args[0],
		args:       []string{"-test.run=^TestAskJulHelperSubprocess$"},
	}
	request := validHelperRequest()
	request.Credential = []byte(strings.Repeat("x", maxHelperRequestBytes))
	if got := base.Run(context.Background(), request); got.Reason != "request_too_large" || got.Egress != egressNotSent {
		t.Fatalf("oversized request = %+v", got)
	}
	defaultEnvRunner := processRunner{
		executable: os.Args[0],
		args:       []string{"-test.run=^TestAskJulHelperSubprocess$"},
	}
	if got := defaultEnvRunner.Run(context.Background(), validHelperRequest()); got.Reason != "helper_response_invalid" {
		t.Fatalf("default child environment = %+v", got)
	}

	for _, tt := range []struct {
		mode   string
		reason string
	}{
		{mode: "malformed", reason: "helper_response_invalid"},
		{mode: "exit", reason: "helper_failed"},
		{mode: "oversize-exit", reason: "helper_response_oversize"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			runner := base
			runner.env = []string{"ASKJUL_HELPER_TEST_CHILD=1", "ASKJUL_HELPER_TEST_MODE=" + tt.mode}
			if got := runner.Run(context.Background(), validHelperRequest()); got.Reason != tt.reason || got.Egress != egressUnknown {
				t.Fatalf("helper result = %+v, want %q", got, tt.reason)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := base.Run(ctx, validHelperRequest()); got.Reason != "request_cancelled" || got.Egress != egressNotSent {
		t.Fatalf("cancelled helper = %+v", got)
	}

	expired, expiredCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expiredCancel()
	if got := base.Run(expired, validHelperRequest()); got.Reason != "request_timeout" || got.Egress != egressNotSent {
		t.Fatalf("helper with expired deadline = %+v", got)
	}
	missing := processRunner{executable: filepath.Join(t.TempDir(), "missing-helper"), args: []string{}}
	if got := missing.Run(context.Background(), validHelperRequest()); got.Reason != "helper_unavailable" || got.Egress != egressNotSent {
		t.Fatalf("unstartable helper = %+v", got)
	}

	for _, tt := range []struct {
		reason string
		err    error
	}{
		{reason: "request_timeout", err: context.DeadlineExceeded},
		{reason: "request_cancelled", err: context.Canceled},
	} {
		t.Run(tt.reason, func(t *testing.T) {
			ready, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer ready.Close()
			if err := ready.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			runner := base
			runner.env = []string{
				"ASKJUL_HELPER_TEST_CHILD=1",
				"ASKJUL_HELPER_TEST_MODE=interrupt-wait",
				"ASKJUL_HELPER_TEST_READY=" + ready.Addr().String(),
			}
			ctx, end := context.WithCancelCause(context.Background())
			result := make(chan helperResponse, 1)
			go func() {
				result <- runner.Run(helperTestContext{ctx}, validHelperRequest())
			}()
			conn, err := ready.AcceptTCP()
			start := time.Now()
			end(tt.err)
			got := <-result
			if err != nil {
				t.Fatalf("helper did not signal readiness: %v (result: %+v)", err, got)
			}
			_ = conn.Close()
			if got.Reason != tt.reason || got.Egress != egressUnknown {
				t.Fatalf("stopped helper = %+v, want %s with unknown egress", got, tt.reason)
			}
			if elapsed := time.Since(start); elapsed < 750*time.Millisecond || elapsed > 3*time.Second {
				t.Fatalf("helper termination grace = %s, want about one second", elapsed)
			}
		})
	}
}

// Expose the test-triggered deadline or cancellation once the child is ready.
type helperTestContext struct{ context.Context }

func (c helperTestContext) Err() error {
	return context.Cause(c.Context)
}

func TestAskJulHelperSubprocess(t *testing.T) {
	if os.Getenv("ASKJUL_HELPER_TEST_CHILD") != "1" {
		return
	}
	if _, inherited := os.LookupEnv("ASKJUL_PARENT_SECRET"); inherited {
		os.Exit(3)
	}
	switch os.Getenv("ASKJUL_HELPER_TEST_MODE") {
	case "malformed":
		_, _ = os.Stdout.Write([]byte("malformed"))
		os.Exit(0)
	case "exit":
		os.Exit(7)
	case "oversize-exit":
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), maxHelperResponseBytes+1))
		os.Exit(7)
	case "interrupt-wait":
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt)
		conn, err := net.DialTimeout("tcp4", os.Getenv("ASKJUL_HELPER_TEST_READY"), 5*time.Second)
		if err != nil {
			os.Exit(8)
		}
		_ = conn.Close()
		<-interrupt
		time.Sleep(2 * time.Second)
		os.Exit(0)
	}
	frame, err := readFrame(os.Stdin, maxHelperRequestBytes)
	if err != nil {
		os.Exit(4)
	}
	var request helperRequest
	if err := json.Unmarshal(frame, &request); err != nil {
		os.Exit(5)
	}
	fakeClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil || req.URL.String() != request.Endpoint ||
			req.Header.Get("Authorization") != "Bearer fake-provider-token" ||
			req.Header.Get("Content-Type") != "application/json" ||
			!bytes.Equal(body, request.Payload) {
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
		}
		responseBody := `{"choices":[{"message":{"role":"assistant","content":"{\"answer\":\"ok\",\"citation_topic_ids\":[\"first-proxy\"],\"insufficient_evidence\":false}"}}]}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(responseBody)),
			Header:     make(http.Header),
		}, nil
	})}
	response := completeRequestWithClient(context.Background(), request, fakeClient)
	body, err := json.Marshal(response)
	if err != nil || writeFrame(os.Stdout, body, maxHelperResponseBytes) != nil {
		os.Exit(6)
	}
	os.Exit(0)
}

type failingReadCloser struct{}

func (failingReadCloser) Read([]byte) (int, error) { return 0, errors.New("private body read error") }
func (failingReadCloser) Close() error             { return nil }

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

type failSecondWrite struct{ writes int }

func (w *failSecondWrite) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == 2 {
		return 0, errors.New("write failed")
	}
	return len(p), nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
