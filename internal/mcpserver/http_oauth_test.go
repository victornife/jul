// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"jul/internal/admin"
)

func TestHTTPSMCPOAuthPKCEStepUp(t *testing.T) {
	const clientID, clientSecret, redirect = "jul-mcp-test", "disposable-fixture", "http://127.0.0.1:8412/callback"
	issuer := http.NewServeMux()
	f := newMCPHTTPFixtureWithIssuer(t, true, admin.Deps{}, issuer)
	var codes sync.Map
	issued := make(chan string, 2)
	issuer.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.issuer, "authorization_endpoint": f.issuer + "/authorize", "token_endpoint": f.issuer + "/token",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_post"}, "authorization_response_iss_parameter_supported": true,
		})
	})
	issuer.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != clientID || q.Get("redirect_uri") != redirect || q.Get("resource") != f.endpoint ||
			q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
			q.Get("code_challenge") == "" || q.Get("state") == "" {
			http.Error(w, "unexpected authorization request", http.StatusBadRequest)
			return
		}
		code := rand.Text()
		codes.Store(code, q)
		callback := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {f.issuer}}
		http.Redirect(w, r, redirect+"?"+callback.Encode(), http.StatusFound)
	})
	issuer.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		raw, ok := codes.LoadAndDelete(r.Form.Get("code"))
		q, _ := raw.(url.Values)
		hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(hash[:]) ||
			r.Form.Get("client_id") != clientID || r.Form.Get("client_secret") != clientSecret || r.Form.Get("redirect_uri") != redirect ||
			r.Form.Get("resource") != f.endpoint || r.Form.Get("grant_type") != "authorization_code" {
			http.Error(w, "invalid code exchange", http.StatusBadRequest)
			return
		}
		scopes := q.Get("scope")
		select {
		case issued <- scopes:
		default:
			http.Error(w, "unexpected additional authorization", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": f.sign("operator", f.endpoint, "at+jwt", scopes),
			"token_type":   "Bearer", "expires_in": 60, "scope": scopes,
		})
	})
	browser := &http.Client{Transport: f.client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	oauth, err := sdkauth.NewAuthorizationCodeHandler(&sdkauth.AuthorizationCodeHandlerConfig{
		PreregisteredClient: &oauthex.ClientCredentials{
			ClientID: clientID, Issuer: f.issuer, ClientSecretAuth: &oauthex.ClientSecretAuth{ClientSecret: clientSecret},
		},
		RedirectURL: redirect, Client: f.client,
		AuthorizationCodeFetcher: func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, args.URL, nil)
			if err != nil {
				return nil, err
			}
			resp, err := browser.Do(req)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusFound {
				return nil, fmt.Errorf("authorization endpoint returned %d", resp.StatusCode)
			}
			u, err := resp.Location()
			if err != nil {
				return nil, err
			}
			q := u.Query()
			return &sdkauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "Jul OAuth acceptance", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: f.endpoint, HTTPClient: f.client, OAuthHandler: oauth}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if result := callTool(t, session, "search_docs", map[string]string{"query": "first reverse proxy"}); result.IsError {
		t.Fatal("initial authorization could not search")
	}
	if result := callTool(t, session, "get_status", nil); result.IsError {
		t.Fatal("live status failed after the SDK retried with upgraded scope")
	}
	if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://status"}); err != nil {
		t.Fatalf("scope upgrade did not allow live status attachment: %v", err)
	}
	if len(issued) != 2 {
		t.Fatalf("got %d grants, want one initial grant and one scope upgrade", len(issued))
	}
	base, upgrade := <-issued, strings.Fields(<-issued)
	slices.Sort(upgrade)
	if base != "mcp:read" || !slices.Equal(upgrade, []string{"mcp:read", "status:read"}) {
		t.Fatalf("got initial grant %q and scope upgrade %q", base, upgrade)
	}
}
