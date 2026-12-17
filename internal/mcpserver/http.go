// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"jul/internal/admin"
	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/auth"
	"jul/internal/config"
	"jul/internal/rbac"
)

const (
	httpTimeout      = 10 * time.Second
	httpRequestLimit = 16 << 10
	httpReplyLimit   = 256 << 10
	httpConcurrency  = 16
	httpBaseScope    = "mcp:read"
	metadataPath     = "/.well-known/oauth-protected-resource/mcp"
)

type nativeTarget struct{ *admin.Server }

func (n nativeTarget) Status(ctx context.Context) (adminapi.StatusResponse, adminclient.RawResponse, error) {
	value, err := n.MCPStatus(ctx)
	return value, adminclient.RawResponse{}, nativeReadError(err)
}

func (n nativeTarget) Capabilities(ctx context.Context) (adminapi.CapabilitiesResponse, adminclient.RawResponse, error) {
	value, err := n.MCPCapabilities(ctx)
	return value, adminclient.RawResponse{}, nativeReadError(err)
}

func (n nativeTarget) Diagnose(ctx context.Context, req adminapi.DiagnoseRequest) (adminapi.Diagnosis, adminclient.RawResponse, error) {
	value, err := n.MCPDiagnose(ctx, req)
	return value, adminclient.RawResponse{}, nativeReadError(err)
}

func nativeReadError(err error) error {
	if errors.Is(err, rbac.ErrForbidden) {
		return &adminclient.APIError{Status: http.StatusForbidden}
	}
	return err
}

type requestContextKey struct{}

type httpCaller struct {
	native    context.Context
	challenge chan []rbac.Permission
}

// ListenHTTPS binds the dedicated MCP socket before it is advertised or served.
func ListenHTTPS(cfg config.MCPConfig, target *admin.Server, jwksClient *http.Client) (*http.Server, net.Listener, error) {
	handler, err := newHTTPHandler(cfg, target, jwksClient)
	if err != nil {
		return nil, nil, err
	}
	cert, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("load MCP TLS key pair: %w", err)
	}
	listener, err := net.Listen("tcp", cfg.ListenAddress())
	if err != nil {
		return nil, nil, fmt.Errorf("bind MCP listener: %w", err)
	}
	srv := &http.Server{
		Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: httpTimeout,
		WriteTimeout: 2 * httpTimeout, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
	}
	return srv, listener, nil
}

func newHTTPHandler(cfg config.MCPConfig, target *admin.Server, jwksClient *http.Client) (http.Handler, error) {
	resource, err := url.Parse(cfg.Resource)
	if err != nil || resource.Scheme != "https" || resource.Host == "" || resource.Path != "/mcp" ||
		target == nil || jwksClient == nil {
		return nil, errors.New("MCP requires an HTTPS /mcp resource, native RBAC and a JWKS client")
	}
	for subject, role := range cfg.SubjectRoles {
		if _, err := target.BindMCPRead(context.Background(), mcpPrincipal(cfg.Issuer, subject), role, nil); err != nil {
			return nil, errors.New("MCP subject mapping refers to an unavailable native role")
		}
	}
	server, err := newConnectedServer(nativeTarget{target}, httpTimeout, cfg.AllowDiagnose)
	if err != nil {
		return nil, err
	}
	server.AddReceivingMiddleware(nativeMiddleware(target, cfg.AllowDiagnose))
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: httpRequestLimit, PropagateRequestCancellation: true,
		// Exact authority validation below also covers configured DNS names on loopback.
		DisableLocalhostProtection: true,
	})
	metadataURL := resource.Scheme + "://" + resource.Host + metadataPath
	scopes := []string{httpBaseScope, string(rbac.StatusRead)}
	if cfg.AllowDiagnose {
		scopes = append(scopes, string(rbac.ObservabilityRead), string(rbac.CacheInspect))
	}
	metadata := oauthex.ProtectedResourceMetadata{
		Resource: cfg.Resource, AuthorizationServers: []string{cfg.Issuer}, ScopesSupported: scopes,
		BearerMethodsSupported: []string{"header"},
	}
	verifier := auth.NewIDTokenVerifier(cfg.JWKSURL, cfg.Issuer, cfg.Resource, jwksClient, 0)
	verify := func(ctx context.Context, token string, _ *http.Request) (*sdkauth.TokenInfo, error) {
		claims, err := verifier.VerifyAccessToken(ctx, token)
		if err != nil {
			return nil, sdkauth.ErrInvalidToken
		}
		sub, err := claims.GetSubject()
		if err != nil {
			return nil, sdkauth.ErrInvalidToken
		}
		role, ok := cfg.SubjectRoles[sub]
		if !ok {
			return nil, sdkauth.ErrInvalidToken
		}
		exp, err := claims.GetExpirationTime()
		if err != nil || exp == nil {
			return nil, sdkauth.ErrInvalidToken
		}
		scope, _ := claims["scope"].(string)
		principal := mcpPrincipal(cfg.Issuer, sub)
		bound, err := target.BindMCPRead(ctx, principal, role, strings.Split(scope, " "))
		if err != nil {
			return nil, sdkauth.ErrInvalidToken
		}
		return &sdkauth.TokenInfo{UserID: principal, Expiration: exp.Time, Scopes: strings.Split(scope, " "),
			Extra: map[string]any{"native": bound}}, nil
	}
	authenticated := sdkauth.RequireBearerToken(verify, &sdkauth.RequireBearerTokenOptions{
		ResourceMetadataURL: metadataURL, Scopes: []string{httpBaseScope},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound, ok := sdkauth.TokenInfoFromContext(r.Context()).Extra["native"].(context.Context)
		if !ok {
			http.Error(w, "identity unavailable", http.StatusUnauthorized)
			return
		}
		caller := httpCaller{native: bound, challenge: make(chan []rbac.Permission, 1)}
		ctx := context.WithValue(r.Context(), requestContextKey{}, caller)
		r = r.Clone(ctx)
		r.Header.Del("Authorization")
		reply := &boundedHTTPReply{header: make(http.Header)}
		transport.ServeHTTP(reply, r)
		select {
		case permissions := <-caller.challenge:
			scopes := []string{httpBaseScope}
			for _, permission := range permissions {
				scopes = append(scopes, string(permission))
			}
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="insufficient_scope", scope=%q, resource_metadata=%q`,
				strings.Join(scopes, " "), metadataURL))
			http.Error(w, "additional MCP scope required", http.StatusForbidden)
		default:
			reply.send(w)
		}
	}))
	discovery := sdkauth.ProtectedResourceMetadataHandler(&metadata)
	active := make(chan struct{}, httpConcurrency)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || !strings.EqualFold(r.Host, resource.Host) {
			http.Error(w, "invalid MCP authority", http.StatusForbidden)
			return
		}
		origins := r.Header.Values("Origin")
		if len(origins) > 1 || (len(origins) == 1 && !slices.Contains(cfg.AllowedOrigins, origins[0])) {
			http.Error(w, "invalid MCP origin", http.StatusForbidden)
			return
		}
		switch r.URL.EscapedPath() {
		case metadataPath:
			discovery.ServeHTTP(w, r)
		case "/mcp":
			if len(r.Header.Values("Authorization")) > 1 {
				http.Error(w, "ambiguous bearer credential", http.StatusBadRequest)
				return
			}
			select {
			case active <- struct{}{}:
				defer func() { <-active }()
			default:
				http.Error(w, "MCP request limit reached", http.StatusTooManyRequests)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), httpTimeout)
			defer cancel()
			authenticated.ServeHTTP(w, r.WithContext(ctx))
		default:
			http.NotFound(w, r)
		}
	}), nil
}

func mcpPrincipal(issuer, subject string) string {
	digest := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return "mcp:" + hex.EncodeToString(digest[:16])
}

func nativeMiddleware(target *admin.Server, allowDiagnose bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			caller, ok := ctx.Value(requestContextKey{}).(httpCaller)
			if !ok {
				return nil, errors.New("MCP caller identity unavailable")
			}
			// Older stateless SDK revisions detach RPC cancellation from HTTP.
			// Use the original bounded request context and honor RPC cancellation too.
			native, cancel := context.WithCancel(caller.native)
			defer cancel()
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			if err := native.Err(); err != nil {
				return nil, err
			}
			if need := operationPermissions(req, allowDiagnose); len(need) != 0 &&
				!target.MCPAllows(native, need...) && target.MCPRoleAllows(native, need...) {
				select {
				case caller.challenge <- need:
				default:
				}
				target.AuditMCP(native, "mcp."+strings.ReplaceAll(method, "/", "."), "denied")
				return nil, errors.New("additional MCP scope required")
			}
			live := target.MCPRoleAllows(native, rbac.StatusRead)
			diagnosis := allowDiagnose && target.MCPRoleAllows(native, rbac.StatusRead, rbac.ObservabilityRead)
			cache := allowDiagnose && target.MCPRoleAllows(native, rbac.StatusRead, rbac.CacheInspect)
			if prompt, ok := req.(*mcp.GetPromptRequest); ok && !visiblePrompt(prompt.Params.Name, live, diagnosis, cache) {
				target.AuditMCP(native, "mcp.prompts.get", "denied")
				return nil, errors.New("access to this Jul operation was denied")
			}
			result, err := next(native, method, req)
			switch list := result.(type) {
			case *mcp.ListToolsResult:
				list.CacheScope = "private"
				list.Tools = slices.DeleteFunc(list.Tools, func(t *mcp.Tool) bool {
					return (t.Name == "get_status" || t.Name == "get_capabilities") && !live ||
						t.Name == "diagnose_request" && !diagnosis && !cache
				})
			case *mcp.ListResourcesResult:
				list.CacheScope = "private"
				list.Resources = slices.DeleteFunc(list.Resources, func(r *mcp.Resource) bool {
					return (r.URI == "jul://status" || r.URI == "jul://capabilities") && !live
				})
			case *mcp.ListPromptsResult:
				list.CacheScope = "private"
				list.Prompts = slices.DeleteFunc(list.Prompts, func(p *mcp.Prompt) bool {
					return !visiblePrompt(p.Name, live, diagnosis, cache)
				})
			}
			switch method {
			case "tools/call", "resources/read", "prompts/get":
				outcome := "success"
				tool, _ := result.(*mcp.CallToolResult)
				if err != nil || tool != nil && tool.IsError {
					outcome = "failure"
				}
				target.AuditMCP(native, "mcp."+strings.ReplaceAll(method, "/", "."), outcome)
			}
			return result, err
		}
	}
}

func operationPermissions(req mcp.Request, allowDiagnose bool) []rbac.Permission {
	switch request := req.(type) {
	case *mcp.CallToolRequest:
		switch request.Params.Name {
		case "get_status", "get_capabilities":
			return []rbac.Permission{rbac.StatusRead}
		case "diagnose_request":
			if allowDiagnose {
				var input diagnoseInput
				if json.Unmarshal(request.Params.Arguments, &input) == nil && validateDiagnoseInput(input) == nil {
					if input.Question == adminapi.DiagnosisQuestionCache {
						return []rbac.Permission{rbac.StatusRead, rbac.CacheInspect}
					}
					return []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead}
				}
			}
		}
	case *mcp.ReadResourceRequest:
		if request.Params.URI == "jul://status" || request.Params.URI == "jul://capabilities" {
			return []rbac.Permission{rbac.StatusRead}
		}
	case *mcp.GetPromptRequest:
		switch request.Params.Name {
		case "check_build_compatibility":
			return []rbac.Permission{rbac.StatusRead}
		case "diagnose_failing_route":
			if allowDiagnose {
				return []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead}
			}
		case "diagnose_cache_outcome":
			if allowDiagnose {
				return []rbac.Permission{rbac.StatusRead, rbac.CacheInspect}
			}
		}
	}
	return nil
}

func visiblePrompt(name string, live, diagnosis, cache bool) bool {
	switch name {
	case "check_build_compatibility":
		return live
	case "diagnose_failing_route":
		return diagnosis
	case "diagnose_cache_outcome":
		return cache
	default:
		return true
	}
}

type boundedHTTPReply struct {
	header   http.Header
	body     bytes.Buffer
	status   int
	overflow bool
}

func (b *boundedHTTPReply) Header() http.Header { return b.header }

func (b *boundedHTTPReply) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *boundedHTTPReply) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	if b.overflow || len(p) > httpReplyLimit-b.body.Len() {
		b.overflow = true
		return 0, errors.New("MCP response exceeds its byte limit")
	}
	return b.body.Write(p)
}

func (b *boundedHTTPReply) send(w http.ResponseWriter) {
	if b.overflow {
		http.Error(w, "MCP response exceeds its byte limit", http.StatusInternalServerError)
		return
	}
	for name, values := range b.header {
		w.Header()[name] = values
	}
	w.Header().Set("Cache-Control", "no-store")
	if b.status != 0 {
		w.WriteHeader(b.status)
	}
	_, _ = w.Write(b.body.Bytes())
}
