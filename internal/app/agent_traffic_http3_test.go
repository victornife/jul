// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
)

func TestAgentTrafficHTTP2AndHTTP3(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(public)
	jwk := sha256.Sum256([]byte(fmt.Sprintf("{\"crv\":\"Ed25519\",\"kty\":\"OKP\",\"x\":\"%s\"}", x)))
	id := base64.RawURLEncoding.EncodeToString(jwk[:])
	const directory = "https://agent.example/keys"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header.Get(config.AgentClassHeader))
	}))
	defer origin.Close()

	cfg := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
	cfg.AgentTraffic = map[string]config.AgentTrafficPolicy{"browser": {
		Mode: "enforce", ForwardClass: true,
		Signers: []config.AgentTrafficSigner{{Directory: directory, PublicKeys: []string{x}}},
	}}
	loc := &cfg.Servers[0].Locations[0]
	loc.AgentTraffic = "browser"
	loc.ProxyPass = origin.URL
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	handlers, _, err := factory.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	handler := handlers["127.0.0.1:8080"]

	tcp := httptest.NewUnstartedServer(handler)
	tcp.EnableHTTP2 = true
	tcp.StartTLS()
	defer tcp.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	h3 := &http3.Server{Handler: handler, TLSConfig: tcp.TLS.Clone()}
	go func() { _ = h3.Serve(udp) }()
	defer h3.Close()
	tr := &http3.Transport{TLSClientConfig: tcp.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer tr.Close()

	for _, tc := range []struct {
		name, base string
		client     *http.Client
		major      int
	}{
		{"h2", tcp.URL, tcp.Client(), 2},
		{"h3", "https://" + udp.LocalAddr().String(), &http.Client{Transport: tr, Timeout: 5 * time.Second}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), "GET", tc.base+"/public//browser?q=1", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "app.example"
			now := time.Now().Unix()
			proof := fmt.Sprintf("(\"@authority\" \"@request-target\" \"signature-agent\";key=\"j\");created=%d;expires=%d;keyid=\"%s\";tag=\"web-bot-auth\"", now, now+60, id)
			message := fmt.Sprintf("\"@authority\": app.example\n\"@request-target\": /public//browser?q=1\n\"signature-agent\";key=\"j\": \"%s\"\n\"@signature-params\": %s", directory, proof)
			sig := ed25519.Sign(private, []byte(message))
			req.Header.Set("Signature-Agent", "j=\""+directory+"\"")
			req.Header.Set("Signature-Input", "j="+proof)
			req.Header.Set("Signature", "j=:"+base64.StdEncoding.EncodeToString(sig)+":")
			res, err := tc.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 || res.ProtoMajor != tc.major || string(data) != "verified_agent" {
				t.Fatalf("status=%d proto=%s result=%q err=%v", res.StatusCode, res.Proto, data, err)
			}
		})
	}
}
