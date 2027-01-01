// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build kubernetes

package upstream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"jul/internal/config"
)

const (
	k8sTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	k8sCAFile    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

const maxK8sDiscoveryPages = 100
const maxK8sContinueBytes = 4096
const maxK8sAuthoritativeTargets = 100_000

// k8sDiscoverer resolves a Service's endpoints from the Kubernetes API server's
// EndpointSlice REST endpoint over HTTPS. client-go is not linked in; only the
// documented discovery.k8s.io/v1 list endpoint is queried, keeping the binary
// lean. In a pod the API server URL and service-account credentials are read
// from the standard in-cluster locations; config fields override them.
type k8sDiscoverer struct {
	client             *http.Client
	url                string
	token              string
	tokenFile          string
	port               string // selected port name or number ("" = first port)
	authoritativeEmpty bool
	describe           string
	log                *slog.Logger
}

// SetLogger attaches a logger for detailed resolve diagnostics.
func (d *k8sDiscoverer) SetLogger(log *slog.Logger) {
	d.log = log
}

func newKubernetesDiscoverer(cfg config.DiscoveryConfig, dial DialFunc) (Discoverer, error) {
	k := cfg.Kubernetes
	if k == nil || strings.TrimSpace(k.Service) == "" || strings.TrimSpace(k.Namespace) == "" {
		return nil, fmt.Errorf("kubernetes discovery requires kubernetes.namespace and kubernetes.service")
	}

	base := strings.TrimSpace(k.APIServer)
	if base == "" {
		host := os.Getenv("KUBERNETES_SERVICE_HOST")
		port := os.Getenv("KUBERNETES_SERVICE_PORT")
		if host == "" || port == "" {
			return nil, fmt.Errorf("kubernetes discovery: no api_server set and not running in-cluster (KUBERNETES_SERVICE_HOST/PORT unset)")
		}
		base = "https://" + net.JoinHostPort(host, port)
	}
	base = strings.TrimRight(base, "/")
	apiURL, err := url.Parse(base)
	if err != nil || (apiURL.Scheme != "http" && apiURL.Scheme != "https") || apiURL.Hostname() == "" || apiURL.User != nil || apiURL.RawQuery != "" || apiURL.ForceQuery || apiURL.Fragment != "" {
		return nil, fmt.Errorf("kubernetes discovery: api_server must be an HTTP(S) base URL without credentials, query, or fragment")
	}

	token := strings.TrimSpace(k.Token)
	var tokenFile string
	if token == "" {
		if loaded, err := readK8sMountedToken(k8sTokenFile); err == nil {
			token = loaded
			tokenFile = k8sTokenFile
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}

	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12}
	if k.InsecureSkipTLSVerify {
		tlsConf.InsecureSkipVerify = true
	} else {
		caFile := strings.TrimSpace(k.CAFile)
		explicitCA := caFile != ""
		if caFile == "" {
			caFile = k8sCAFile
		}
		pool, err := loadK8sCABundle(caFile, explicitCA)
		if err != nil {
			return nil, err
		}
		tlsConf.RootCAs = pool
	}

	endpoint := fmt.Sprintf("%s/apis/discovery.k8s.io/v1/namespaces/%s/endpointslices?labelSelector=%s",
		base, url.PathEscape(k.Namespace), url.QueryEscape("kubernetes.io/service-name="+k.Service))

	transport := &http.Transport{TLSClientConfig: tlsConf}
	if dial != nil {
		transport.DialContext = dial
	}

	return &k8sDiscoverer{
		client: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
			// A discovery redirect can change the API server trust boundary.
			// Preserve last-good backends instead of following it with a bearer token.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		url:                endpoint,
		token:              token,
		tokenFile:          tokenFile,
		port:               strings.TrimSpace(k.Port),
		authoritativeEmpty: k.AuthoritativeEmpty,
		describe:           "kubernetes:" + k.Namespace + "/" + k.Service,
	}, nil
}

// k8sPort is one port entry of an EndpointSlice.
type k8sPort struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
}

// k8sEndpoint is one endpoint (set of addresses with a readiness condition).
type k8sEndpoint struct {
	Addresses  []string `json:"addresses"`
	Conditions struct {
		Ready *bool `json:"ready"`
	} `json:"conditions"`
	// TargetRef names the object behind the endpoint. Its UID is the only
	// identity Kubernetes offers that survives a pod IP being recycled, which
	// it does within seconds.
	TargetRef *struct {
		UID string `json:"uid"`
	} `json:"targetRef"`
}

// k8sEndpointSliceList is the subset of the EndpointSlice list response read.
type k8sEndpointSliceList struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
	Metadata   struct {
		Continue           json.RawMessage `json:"continue"`
		ResourceVersion    string          `json:"resourceVersion"`
		RemainingItemCount *int64          `json:"remainingItemCount"`
	} `json:"metadata"`
	Items []k8sEndpointSlice `json:"items"`
}

type k8sEndpointSlice struct {
	AddressType string       `json:"addressType"`
	Ports       []k8sPort    `json:"ports"`
	Endpoints   k8sEndpoints `json:"endpoints"`
}

type k8sEndpoints struct {
	items   []k8sEndpoint
	present bool
}

func (e *k8sEndpoints) UnmarshalJSON(data []byte) error {
	e.present = true
	return json.Unmarshal(data, &e.items)
}

type k8sSnapshotValidation struct {
	identities map[string]string
	portName   *string
}

// In this mode Resolve validates the list envelope and all pages and rejects
// invalid or ambiguous slices before a successful empty result can withdraw
// membership. The legacy resolver does not claim that guarantee.
func (d *k8sDiscoverer) acceptsEmptySnapshot() bool { return d.authoritativeEmpty }

func (d *k8sDiscoverer) Resolve(ctx context.Context) ([]Target, error) {
	endpoint, err := url.Parse(d.url)
	if err != nil {
		return nil, fmt.Errorf("kubernetes: parse API URL: %w", err)
	}
	seen := make(map[string]bool)
	var out []Target
	var strict *k8sSnapshotValidation
	if d.authoritativeEmpty {
		strict = &k8sSnapshotValidation{identities: make(map[string]string)}
	}
	var version string
	remaining := int64(-1)
	for {
		list, err := d.resolvePage(ctx, endpoint.String())
		if err != nil {
			return nil, err
		}
		var next string
		if token := list.Metadata.Continue; len(token) != 0 {
			if err := json.Unmarshal(token, &next); err != nil {
				return nil, fmt.Errorf("kubernetes: malformed EndpointSlice continue token: %w", err)
			}
			if d.authoritativeEmpty && string(token) == "null" {
				return nil, errors.New("kubernetes: null EndpointSlice continue token")
			}
		}
		if d.authoritativeEmpty {
			if list.Kind != "EndpointSliceList" || list.APIVersion != "discovery.k8s.io/v1" ||
				list.Items == nil || list.Metadata.ResourceVersion == "" {
				return nil, errors.New("kubernetes: missing EndpointSlice list envelope, items or resourceVersion")
			}
			if version != "" && version != list.Metadata.ResourceVersion {
				return nil, errors.New("kubernetes: EndpointSlice resourceVersion changed during pagination")
			}
			version = list.Metadata.ResourceVersion
			if remaining >= 0 {
				remaining -= int64(len(list.Items))
				if remaining < 0 {
					return nil, errors.New("kubernetes: inconsistent EndpointSlice remainingItemCount")
				}
			}
			if count := list.Metadata.RemainingItemCount; count != nil {
				if *count < 0 || (remaining >= 0 && *count != remaining) {
					return nil, errors.New("kubernetes: inconsistent EndpointSlice remainingItemCount")
				}
				remaining = *count
			}
			if next == "" && remaining > 0 {
				return nil, errors.New("kubernetes: inconsistent EndpointSlice remainingItemCount")
			}
		}
		out, err = d.appendTargets(out, list, strict)
		if err != nil {
			return nil, err
		}
		if next == "" {
			break
		}
		if len(next) > maxK8sContinueBytes {
			return nil, fmt.Errorf("kubernetes: EndpointSlice continue token exceeds %d bytes", maxK8sContinueBytes)
		}
		if len(seen)+1 >= maxK8sDiscoveryPages {
			return nil, fmt.Errorf("kubernetes: EndpointSlice list exceeds %d pages", maxK8sDiscoveryPages)
		}
		if seen[next] {
			return nil, fmt.Errorf("kubernetes: repeated EndpointSlice continue token")
		}
		seen[next] = true
		query := endpoint.Query()
		query.Set("continue", next)
		endpoint.RawQuery = query.Encode()
	}
	if d.log != nil {
		d.log.Warn("kubernetes resolve result", "url", d.url, "targets", len(out))
	}
	return out, nil
}

func (d *k8sDiscoverer) resolvePage(ctx context.Context, endpoint string) (k8sEndpointSliceList, error) {
	var list k8sEndpointSliceList
	if d.log != nil {
		d.log.Warn("kubernetes resolve request", "url", endpoint)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return list, err
	}
	req.Header.Set("Accept", "application/json")
	token := d.token
	if d.tokenFile != "" {
		// Mounted service-account tokens rotate independently of config reload.
		token, err = readK8sMountedToken(d.tokenFile)
		if err != nil {
			return list, err
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		if d.log != nil {
			d.log.Warn("kubernetes resolve request failed", "url", d.url, "error", err)
		}
		return list, err
	}
	defer func() { _ = resp.Body.Close() }()
	if d.log != nil {
		d.log.Warn("kubernetes resolve response", "url", d.url, "status", resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		if d.authoritativeEmpty && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return list, fmt.Errorf("%w (HTTP %d)", errKubernetesDiscoveryPermission, resp.StatusCode)
		}
		return list, fmt.Errorf("kubernetes: unexpected status %s", resp.Status)
	}
	if err := decodeDiscoveryResponse(resp.Body, &list); err != nil {
		return list, fmt.Errorf("kubernetes: decode response: %w", err)
	}
	return list, nil
}

func readK8sMountedToken(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("kubernetes: read service-account token: %w", err)
	}
	b, readErr := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	closeErr := file.Close()
	if readErr != nil {
		return "", fmt.Errorf("kubernetes: read service-account token: %w", readErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("kubernetes: close service-account token: %w", closeErr)
	}
	if len(b) > 64<<10 {
		return "", fmt.Errorf("kubernetes: service-account token exceeds 64 KiB")
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", fmt.Errorf("kubernetes: service-account token is empty")
	}
	return token, nil
}

func loadK8sCABundle(path string, explicit bool) (*x509.CertPool, error) {
	file, err := os.Open(path)
	if err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return nil, nil // no projected CA: use platform trust roots
		}
		return nil, fmt.Errorf("kubernetes discovery: read ca_file %q: %w", path, err)
	}
	b, readErr := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("kubernetes discovery: read ca_file %q: %w", path, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("kubernetes discovery: close ca_file %q: %w", path, closeErr)
	}
	if len(b) > 1<<20 {
		return nil, fmt.Errorf("kubernetes discovery: ca_file %q exceeds 1 MiB", path)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("kubernetes discovery: ca_file %q contains no PEM certificates", path)
	}
	return pool, nil
}

func (d *k8sDiscoverer) appendTargets(out []Target, list k8sEndpointSliceList, strict *k8sSnapshotValidation) ([]Target, error) {
	for i, slice := range list.Items {
		var port int
		if strict != nil {
			selected, err := d.validatedSlicePort(slice)
			if err != nil {
				return nil, fmt.Errorf("kubernetes: EndpointSlice %d: %w", i, err)
			}
			port = selected.Port
			if port != 0 && d.port == "" {
				if strict.portName == nil {
					strict.portName = &selected.Name
				} else if *strict.portName != selected.Name {
					return nil, errors.New("kubernetes: EndpointSlices select different port names; configure a port")
				}
			}
		} else {
			port = d.selectPort(slice.Ports)
		}
		if d.log != nil {
			d.log.Warn("kubernetes resolve slice", "index", i, "ports", len(slice.Ports), "selected_port", port, "endpoints", len(slice.Endpoints.items))
		}
		if port == 0 {
			continue
		}
		portText := strconv.Itoa(port)
		for _, ep := range slice.Endpoints.items {
			if strict != nil && len(ep.Addresses) == 0 {
				return nil, fmt.Errorf("kubernetes: EndpointSlice %d: endpoint has no addresses", i)
			}
			// Kubernetes treats unspecified readiness as ready.
			ready := ep.Conditions.Ready == nil || *ep.Conditions.Ready
			var id string
			if ep.TargetRef != nil {
				id = strings.TrimSpace(ep.TargetRef.UID)
			}
			for _, addr := range ep.Addresses {
				if strict != nil {
					ip, err := netip.ParseAddr(addr)
					if err != nil || ip.Zone() != "" ||
						(slice.AddressType == "IPv4" && !ip.Is4()) || (slice.AddressType == "IPv6" && (!ip.Is6() || ip.Is4In6())) {
						return nil, fmt.Errorf("kubernetes: EndpointSlice %d: malformed endpoint IP for its addressType", i)
					}
					addr = ip.String()
				}
				if !ready || strings.TrimSpace(addr) == "" {
					continue
				}
				address := net.JoinHostPort(addr, portText)
				if strict != nil {
					// Duplicate endpoints across slices are valid, but Jul
					// cannot safely choose between conflicting identities.
					if previous, ok := strict.identities[address]; ok {
						if previous != id {
							return nil, errors.New("kubernetes: conflicting endpoint identities at the same address")
						}
						continue
					}
					if len(strict.identities) == maxK8sAuthoritativeTargets {
						return nil, fmt.Errorf("kubernetes: authoritative list exceeds %d ready targets", maxK8sAuthoritativeTargets)
					}
					strict.identities[address] = id
				}
				out = append(out, Target{Address: address, ID: id})
			}
		}
	}
	return out, nil
}

func (d *k8sDiscoverer) validatedSlicePort(slice k8sEndpointSlice) (k8sPort, error) {
	if !slice.Endpoints.present || (slice.AddressType != "IPv4" && slice.AddressType != "IPv6") {
		return k8sPort{}, errors.New("missing endpoints field or unsupported addressType (want IPv4 or IPv6)")
	}
	if len(slice.Endpoints.items) == 0 && len(slice.Ports) == 0 {
		// Kubernetes serializes a placeholder slice's endpoints and ports as [] or null.
		return k8sPort{}, nil
	}
	var selected k8sPort
	number, numberErr := strconv.Atoi(d.port)
	for _, p := range slice.Ports {
		if p.Protocol != "" && p.Protocol != "TCP" {
			continue
		}
		if d.port != "" && (numberErr == nil && p.Port != number || numberErr != nil && p.Name != d.port) {
			continue
		}
		if p.Port < 1 || p.Port > 65535 || selected.Port != 0 {
			return k8sPort{}, errors.New("ambiguous or invalid TCP port selection")
		}
		selected = p
	}
	if selected.Port == 0 {
		return k8sPort{}, errors.New("no matching TCP port")
	}
	return selected, nil
}

// selectPort picks the configured port (by name or number) from a slice's port
// list, or the first port when none is configured. It returns 0 when no port
// matches, in which case the slice is skipped.
func (d *k8sDiscoverer) selectPort(ports []k8sPort) int {
	if len(ports) == 0 {
		return 0
	}
	if d.port == "" {
		return ports[0].Port
	}
	if n, err := strconv.Atoi(d.port); err == nil {
		for _, p := range ports {
			if p.Port == n {
				return n
			}
		}
		return 0
	}
	for _, p := range ports {
		if p.Name == d.port {
			return p.Port
		}
	}
	return 0
}

func (d *k8sDiscoverer) Describe() string { return d.describe }

// Close retires the discoverer's idle HTTP/1.1 and HTTP/2 connections.
func (d *k8sDiscoverer) Close() error {
	if d != nil && d.client != nil {
		d.client.CloseIdleConnections()
	}
	return nil
}
