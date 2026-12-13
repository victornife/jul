// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/server"
)

// The #806 S3 shape: serving shadows /api/ with an exact location to the
// portal, and the edited source drops it so /api/ reaches the API upstream.
const (
	provenanceServingTOML = `
[[servers]]
listen = "127.0.0.1:18081"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://127.0.0.1:18082"
  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://127.0.0.1:18083"
  [[servers.locations]]
  match = { type = "exact", path = "/api/" }
  proxy_pass = "http://127.0.0.1:18082"
`
	provenanceSourceTOML = `
[[servers]]
listen = "127.0.0.1:18081"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://127.0.0.1:18082"
  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://127.0.0.1:18083"
`
)

func provenanceServer(t *testing.T, authority func() ConfigAuthorityStatus, serving string) (*Server, string) {
	t.Helper()
	source, err := config.Parse([]byte(provenanceSourceTOML))
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{
		LoadConfig:    func() (*config.Config, error) { return source, nil },
		ReadConfigRaw: func() ([]byte, error) { return []byte(provenanceSourceTOML), nil },
		Authority:     authority,
	}
	if serving != "" {
		live, err := config.Parse([]byte(serving))
		if err != nil {
			t.Fatal(err)
		}
		deps.LiveSnapshot = func() server.LiveSnapshot {
			return server.LiveSnapshot{RawConfig: live, EffectiveConfig: live}
		}
	}
	return newTestServer(t, config.AdminConfig{}, deps), server.CanonicalVersion(source)
}

func provenanceOf(t *testing.T, s *Server, method, path string) (adminapi.ConfigProvenance, map[string]any) {
	t.Helper()
	var body []byte
	if method == http.MethodPost {
		body = []byte(`{"method":"GET","path":"/api/","host":"127.0.0.1"}`)
	}
	rr := v1Request(t, s, method, path, "application/json", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("%s %s = %d: %s", method, path, rr.Code, rr.Body.String())
	}
	var out struct {
		Provenance adminapi.ConfigProvenance `json:"provenance"`
	}
	var raw map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	return out.Provenance, raw
}

// TestSourceReadsNameTheirProvenance covers #807: Route Test and export read the
// configuration source, label it by authority, and report the serving
// generation's version in the same namespace as a distinct value.
func TestSourceReadsNameTheirProvenance(t *testing.T) {
	authorities := []struct {
		name      string
		authority func() ConfigAuthorityStatus
		mode      string
		source    string
	}{
		{"managed", func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "managed", Source: "explicit"} }, "managed", adminapi.ProvenanceSavedConfiguration},
		{"file_owned", func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned", Source: "explicit"} }, "file_owned", adminapi.ProvenanceConfigurationSource},
		{"unwired", nil, "managed", adminapi.ProvenanceSavedConfiguration},
		{"zero mode", func() ConfigAuthorityStatus { return ConfigAuthorityStatus{} }, "managed", adminapi.ProvenanceSavedConfiguration},
	}
	endpoints := []struct{ method, path string }{
		{http.MethodPost, "/api/routes/test"},
		{http.MethodPost, "/api/v1/routes/test"},
		{http.MethodGet, "/api/v1/config/export"},
	}
	for _, a := range authorities {
		for _, e := range endpoints {
			t.Run(a.name+" "+e.path, func(t *testing.T) {
				s, sourceVersion := provenanceServer(t, a.authority, provenanceServingTOML)
				p, raw := provenanceOf(t, s, e.method, e.path)
				if p.Source != a.source || p.ConfigAuthority != a.mode {
					t.Fatalf("provenance = %+v, want source %q authority %q", p, a.source, a.mode)
				}
				if p.SourceVersion != sourceVersion || raw["base_version"] != sourceVersion {
					t.Fatalf("source_version %q base_version %v, want %q", p.SourceVersion, raw["base_version"], sourceVersion)
				}
				serving, _ := config.Parse([]byte(provenanceServingTOML))
				if p.ServingBaseVersion != server.CanonicalVersion(serving) || p.ServingBaseVersion == p.SourceVersion {
					t.Fatalf("serving_base_version %q must be the serving generation's, distinct from %q", p.ServingBaseVersion, p.SourceVersion)
				}
				if e.path != "/api/v1/config/export" && raw["target"] != "http://127.0.0.1:18083" {
					t.Fatalf("tester target = %v, want the source's API upstream", raw["target"])
				}
			})
		}
	}
}

// The export document keeps every pre-#807 key and value shape; provenance is
// the only addition, so clients that ignore unknown fields (ADR 0019 §25) and
// `jul export`, which prints the body verbatim, see the same document as before.
func TestConfigExportProvenanceIsTheOnlyAddedKey(t *testing.T) {
	s, sourceVersion := provenanceServer(t, nil, provenanceServingTOML)
	_, raw := provenanceOf(t, s, http.MethodGet, "/api/v1/config/export")
	want := []string{"api_version", "base_version", "redacted", "secret_ref_count",
		"global", "listeners", "routes", "upstreams", "streams", "provenance"}
	if len(raw) != len(want) {
		t.Fatalf("export keys = %v, want exactly %v", raw, want)
	}
	for _, k := range want {
		if _, ok := raw[k]; !ok {
			t.Fatalf("export lost key %q: %v", k, raw)
		}
	}
	if raw["api_version"] != adminapi.APIVersion || raw["redacted"] != true || raw["base_version"] != sourceVersion {
		t.Fatalf("export header changed: api_version=%v redacted=%v base_version=%v", raw["api_version"], raw["redacted"], raw["base_version"])
	}
	routes, _ := raw["routes"].([]any)
	if len(routes) != 2 {
		t.Fatalf("export routes = %v, want the source's two locations", raw["routes"])
	}
}

func TestSourceProvenanceWithoutOrMatchingServing(t *testing.T) {
	s, sourceVersion := provenanceServer(t, nil, "")
	p, _ := provenanceOf(t, s, http.MethodPost, "/api/v1/routes/test")
	if p.ServingBaseVersion != "" || p.SourceVersion != sourceVersion {
		t.Fatalf("no serving generation: %+v", p)
	}
	s, sourceVersion = provenanceServer(t, nil, provenanceSourceTOML)
	p, _ = provenanceOf(t, s, http.MethodPost, "/api/routes/test")
	if p.ServingBaseVersion != sourceVersion || p.Source != adminapi.ProvenanceSavedConfiguration {
		t.Fatalf("reloaded source: %+v, want serving_base_version %q", p, sourceVersion)
	}
}

// A result with no selected server has no base_version, but it is still a
// reading of the source and says so.
func TestRouteTestUnmatchedResultKeepsProvenance(t *testing.T) {
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		Authority:  func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned"} },
	})
	out := postRouteTest(t, s, `{"path":"/","host":"other.example"}`)
	if out.Matched || out.BaseVersion != "" {
		t.Fatalf("expected an unmatched result without base_version; got %+v", out)
	}
	if out.Provenance.Source != adminapi.ProvenanceConfigurationSource || out.Provenance.SourceVersion != server.CanonicalVersion(cfg) {
		t.Fatalf("provenance = %+v", out.Provenance)
	}
}
