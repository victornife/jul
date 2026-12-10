// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	maxHelperRequestBytes  = 64 << 10
	maxHelperResponseBytes = 256 << 10
)

var errDestinationRefused = errors.New("provider destination refused")

type helperRequest struct {
	Endpoint    string          `json:"endpoint"`
	AllowedHost string          `json:"allowed_host"`
	Model       string          `json:"model"`
	Credential  []byte          `json:"credential"`
	Payload     json.RawMessage `json:"payload"`
}

type helperResponse struct {
	Content string         `json:"content,omitempty"`
	Reason  string         `json:"reason,omitempty"`
	Egress  providerEgress `json:"egress"`
}

type processRunner struct {
	executable   string
	args         []string
	env          []string
	inspectFrame func([]byte) // test hook: observes the framed stdin buffer
}

func (p processRunner) Run(ctx context.Context, request helperRequest) helperResponse {
	executable := p.executable
	if executable == "" {
		var err error
		executable, err = os.Executable()
		if err != nil {
			return helperResponse{Reason: "helper_unavailable", Egress: egressNotSent}
		}
	}
	body, err := json.Marshal(request)
	if err != nil {
		return helperResponse{Reason: "request_too_large", Egress: egressNotSent}
	}
	defer wipe(body)
	if len(body) > maxHelperRequestBytes {
		return helperResponse{Reason: "request_too_large", Egress: egressNotSent}
	}
	// Keep the whole frame so the credential copy can be cleared after the
	// child exits; a bytes.Buffer would expose only its unread tail.
	frame := bytes.NewBuffer(make([]byte, 0, 4+len(body)))
	if err := writeFrame(frame, body, maxHelperRequestBytes); err != nil {
		return helperResponse{Reason: "helper_unavailable", Egress: egressNotSent}
	}
	input := frame.Bytes()
	defer wipe(input)
	if p.inspectFrame != nil {
		p.inspectFrame(input)
	}
	cmd := exec.CommandContext(ctx, executable, p.args...)
	if p.args == nil {
		cmd.Args = []string{executable, "__askjul-helper"}
	}
	cmd.Env = p.env
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	cmd.Dir = os.TempDir()
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := cmd.Process.Signal(os.Interrupt)
		if err != nil && !errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
	output := &boundedBuffer{max: maxHelperResponseBytes}
	cmd.Stdout = output
	if err := cmd.Start(); err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return helperResponse{Reason: "request_timeout", Egress: egressNotSent}
		case errors.Is(ctx.Err(), context.Canceled):
			return helperResponse{Reason: "request_cancelled", Egress: egressNotSent}
		}
		return helperResponse{Reason: "helper_unavailable", Egress: egressNotSent}
	}
	// Once the helper runs it may have sent the request, so any failure to
	// receive its own report leaves egress unknown.
	if err := cmd.Wait(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return helperResponse{Reason: "request_timeout", Egress: egressUnknown}
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return helperResponse{Reason: "request_cancelled", Egress: egressUnknown}
		}
		if output.oversize {
			return helperResponse{Reason: "helper_response_oversize", Egress: egressUnknown}
		}
		return helperResponse{Reason: "helper_failed", Egress: egressUnknown}
	}
	return parseHelperOutput(output)
}

func parseHelperOutput(output *boundedBuffer) helperResponse {
	invalid := helperResponse{Reason: "helper_response_invalid", Egress: egressUnknown}
	if output.oversize {
		return helperResponse{Reason: "helper_response_oversize", Egress: egressUnknown}
	}
	frame, err := readFrame(bytes.NewReader(output.Bytes()), maxHelperResponseBytes)
	if err != nil {
		return invalid
	}
	var response helperResponse
	decoder := json.NewDecoder(bytes.NewReader(frame))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil {
		return invalid
	}
	if decoder.Decode(new(any)) != io.EOF {
		return invalid
	}
	response.Egress = normalizeEgress(response.Egress)
	return response
}

func runHelper(input io.Reader, output io.Writer) error {
	frame, err := readFrame(input, maxHelperRequestBytes)
	if err != nil {
		return err
	}
	defer wipe(frame)
	var request helperRequest
	decoder := json.NewDecoder(bytes.NewReader(frame))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("trailing helper request data")
	}
	response := completeRequest(context.Background(), request)
	body, err := json.Marshal(response)
	if err != nil {
		return err
	}
	return writeFrame(output, body, maxHelperResponseBytes)
}

func RunHelper(input io.Reader, output io.Writer) error {
	return runHelper(input, output)
}

func completeRequest(ctx context.Context, request helperRequest) helperResponse {
	return completeRequestWithClient(ctx, request, nil)
}

func completeRequestWithClient(ctx context.Context, request helperRequest, client *http.Client) helperResponse {
	defer wipe(request.Credential)
	if len(request.Credential) == 0 || len(request.Credential) > 8<<10 ||
		request.Model == "" || len(request.Model) > 128 ||
		len(request.Payload) == 0 || len(request.Payload) > maxRequestBytes {
		return helperResponse{Reason: "request_invalid", Egress: egressNotSent}
	}
	endpoint, err := canonicalEndpoint(request.Endpoint, request.AllowedHost)
	if err != nil || endpoint != request.Endpoint {
		return helperResponse{Reason: "destination_refused", Egress: egressNotSent}
	}
	var payload providerPayload
	decoder := json.NewDecoder(bytes.NewReader(request.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil || decoder.Decode(new(any)) != io.EOF ||
		payload.Model != request.Model || payload.Stream || payload.MaxTokens != 1024 ||
		len(payload.Messages) != 2 || payload.Messages[0].Role != "system" ||
		payload.Messages[1].Role != "user" {
		return helperResponse{Reason: "request_invalid", Egress: egressNotSent}
	}
	if client == nil {
		client = safeHTTPClient(endpoint, request.AllowedHost)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(request.Payload))
	if err != nil {
		return helperResponse{Reason: "request_invalid", Egress: egressNotSent}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+string(request.Credential))
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errDestinationRefused) {
			return helperResponse{Reason: "destination_refused", Egress: egressNotSent}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return helperResponse{Reason: "request_timeout", Egress: egressUnknown}
		}
		return helperResponse{Reason: "provider_unavailable", Egress: egressUnknown}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			return helperResponse{Reason: "provider_rate_limited", Egress: egressSent}
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return helperResponse{Reason: "credential_rejected", Egress: egressSent}
		case resp.StatusCode >= http.StatusInternalServerError:
			return helperResponse{Reason: "provider_unavailable", Egress: egressSent}
		default:
			return helperResponse{Reason: "provider_rejected", Egress: egressSent}
		}
	}
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return helperResponse{Reason: "provider_unavailable", Egress: egressSent}
	}
	if len(responseBody) > maxResponseBytes {
		return helperResponse{Reason: "provider_response_oversize", Egress: egressSent}
	}
	content, err := parseCompletionResponse(responseBody)
	if err != nil {
		return helperResponse{Reason: "provider_response_invalid", Egress: egressSent}
	}
	return helperResponse{Content: content, Egress: egressSent}
}

func safeHTTPClient(endpoint, allowedHost string) *http.Client {
	dialer := net.Dialer{Timeout: 3 * time.Second}
	return safeHTTPClientWithDependencies(endpoint, allowedHost,
		net.DefaultResolver.LookupIPAddr, dialer.DialContext, publicAddress)
}

func safeHTTPClientWithDependencies(
	endpoint, allowedHost string,
	lookup func(context.Context, string) ([]net.IPAddr, error),
	dial func(context.Context, string, string) (net.Conn, error),
	isPublic func(netip.Addr) bool,
) *http.Client {
	u, _ := url.Parse(endpoint)
	host := strings.ToLower(u.Hostname())
	allowedHost = strings.ToLower(strings.TrimSuffix(allowedHost, "."))
	transport := &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			requestHost, port, err := net.SplitHostPort(address)
			if err != nil || !strings.EqualFold(requestHost, host) || port != "443" ||
				!strings.EqualFold(host, allowedHost) {
				return nil, errDestinationRefused
			}
			ips, err := lookup(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("%w: DNS resolution failed", errDestinationRefused)
			}
			for _, entry := range ips {
				ip, ok := netip.AddrFromSlice(entry.IP)
				if !ok || !isPublic(ip.Unmap()) {
					return nil, errDestinationRefused
				}
			}
			var lastErr error
			for _, entry := range ips {
				conn, err := dial(ctx, network, net.JoinHostPort(entry.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   requestDeadline,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func publicAddress(ip netip.Addr) bool {
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() ||
		ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() ||
		ip.IsUnspecified() {
		return false
	}
	blocked := []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
	}
	for _, prefix := range blocked {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func parseCompletionResponse(body []byte) (string, error) {
	var response struct {
		Choices []struct {
			Message struct {
				Role         string            `json:"role"`
				Content      string            `json:"content"`
				ToolCalls    []json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage   `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&response); err != nil || decoder.Decode(new(any)) != io.EOF {
		return "", fmt.Errorf("invalid provider response")
	}
	if len(response.Choices) != 1 || response.Choices[0].Message.Role != "assistant" ||
		len(response.Choices[0].Message.ToolCalls) != 0 ||
		presentJSON(response.Choices[0].Message.FunctionCall) ||
		len([]byte(response.Choices[0].Message.Content)) == 0 ||
		len([]byte(response.Choices[0].Message.Content)) > maxResponseBytes {
		return "", fmt.Errorf("unsupported provider response")
	}
	return response.Choices[0].Message.Content, nil
}

// presentJSON reports whether an optional field carries a non-null value.
func presentJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null"))
}

// boundedBuffer must not embed bytes.Buffer: a promoted ReadFrom would let
// io.Copy bypass the Write bound.
type boundedBuffer struct {
	buf      bytes.Buffer
	max      int
	oversize bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	remaining := b.max - b.buf.Len()
	if len(p) > remaining {
		b.oversize = true
		if remaining > 0 {
			_, _ = b.buf.Write(p[:remaining])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *boundedBuffer) String() string { return b.buf.String() }

func writeFrame(w io.Writer, body []byte, max int) error {
	if len(body) > max {
		return fmt.Errorf("frame exceeds maximum")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(body)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(body)
	return err
}

func readFrame(r io.Reader, max int) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if uint64(size) > uint64(max) {
		return nil, fmt.Errorf("frame exceeds maximum")
	}
	body := make([]byte, int(size))
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	var extra [1]byte
	if n, err := io.ReadFull(r, extra[:]); n != 0 || err != io.EOF {
		return nil, fmt.Errorf("trailing frame data")
	}
	return body, nil
}
