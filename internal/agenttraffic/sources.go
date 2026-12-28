// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package agenttraffic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/config"
)

const (
	refreshInterval   = 5 * time.Minute
	maxSourceAge      = 30 * time.Minute
	maxFeedBytes      = 4 << 20
	maxDirectoryBytes = 64 << 10
	maxNetworkEntries = 32768
)

type Counter func(class, verdict, reason, action, network string)
type HealthCounter func(source, state string)

type Manager struct {
	policies      map[string]*Policy
	client        *http.Client
	credentials   [32]byte
	sources       []source
	cancel        context.CancelFunc
	done          chan struct{}
	start         sync.Once
	observeHealth HealthCounter
}

// SourceHealth reports the active generation's freshness without publishing source URLs.
type SourceHealth struct {
	Policy      string    `json:"policy"`
	Kind        string    `json:"kind"`
	Ordinal     int       `json:"ordinal"`
	State       string    `json:"state"`
	LastSuccess time.Time `json:"lastSuccess,omitzero"`
}

type refreshObservation struct {
	state       string
	lastSuccess time.Time
}

type source struct {
	keyDirectory *signer
	networkFeed  *networkSource
	feedFormat   string
	feedASNs     []uint32
	policy       string
	ordinal      int
	last         *atomic.Pointer[refreshObservation]
	url          string
	kind         string
	limit        int64
	publish      func([]byte, time.Time) error
	status       func(time.Time) string
}

type signerSnapshot struct {
	keys    publicKeys
	expires time.Time
}

type signer struct {
	current atomic.Pointer[signerSnapshot]
}

type networkSnapshot struct {
	v4        map[int]map[netip.Addr]uint32
	v6        map[int]map[netip.Addr]uint32
	v4Lengths []int
	v6Lengths []int
	expires   time.Time
}

type networkSource struct {
	current atomic.Pointer[networkSnapshot]
}

func New(policies map[string]config.AgentTrafficPolicy, client *http.Client, observeHealth HealthCounter) (*Manager, error) {
	if len(policies) == 0 {
		return nil, nil
	}
	m := &Manager{policies: make(map[string]*Policy), client: client, observeHealth: observeHealth}
	if _, err := rand.Read(m.credentials[:]); err != nil {
		return nil, fmt.Errorf("agent traffic: create cookie signing key: %w", err)
	}
	names := make([]string, 0, len(policies))
	for name := range policies {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		cfg := policies[name]
		p := &Policy{cfg: cfg, signers: make(map[string]*signer), slots: make(chan struct{}, 16)}
		mac := hmac.New(sha256.New, m.credentials[:])
		mac.Write([]byte(name))
		copy(p.secret[:], mac.Sum(nil))
		networks := newNetworkSnapshot()
		for _, item := range cfg.Networks {
			prefix, err := netip.ParsePrefix(item.CIDR)
			if err != nil {
				return nil, err
			}
			networks.add(prefix, item.ASN)
		}
		networks.prepare()
		p.networks = networks
		for i, cfgSigner := range cfg.Signers {
			entry := &signer{}
			if cfgSigner.Refresh {
				m.addSource(name, i+1, signerSource(cfgSigner.Directory, entry))
			} else {
				keys := make(publicKeys, len(cfgSigner.PublicKeys))
				for _, encoded := range cfgSigner.PublicKeys {
					public, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
					if err != nil || len(public) != ed25519.PublicKeySize {
						return nil, errors.New("agent traffic: invalid local Ed25519 key")
					}
					keys[thumbprint(public)] = public
				}
				entry.current.Store(&signerSnapshot{keys: keys})
			}
			p.signers[cfgSigner.Directory] = entry
		}
		for i, cfgFeed := range cfg.Feeds {
			entry := &networkSource{}
			p.feeds = append(p.feeds, entry)
			m.addSource(name, i+1, feedSource(cfgFeed, entry))
		}
		m.policies[name] = p
	}
	if len(m.sources) > 0 && m.client == nil {
		return nil, errors.New("agent traffic: remote sources require guarded HTTPS")
	}
	return m, nil
}

func (m *Manager) addSource(policy string, ordinal int, src source) {
	src.policy, src.ordinal = policy, ordinal
	src.last = &atomic.Pointer[refreshObservation]{}
	m.sources = append(m.sources, src)
}

// CarryForward seeds an unpublished manager from the immediately preceding
// generation. Call it only when their guarded egress policy is identical.
// Reusing immutable snapshots preserves expiry and cannot restore a remote
// source that was removed from the live configuration.
func (m *Manager) CarryForward(previous *Manager) {
	if m == nil || previous == nil {
		return
	}
	for name, next := range m.policies {
		if old := previous.policies[name]; old != nil &&
			old.cfg.Probe == next.cfg.Probe && old.cfg.Decoy == next.cfg.Decoy {
			next.secret = old.secret
		}
	}
	for _, next := range m.sources {
		for _, old := range previous.sources {
			if next.policy != old.policy || next.url != old.url || next.kind != old.kind ||
				next.feedFormat != old.feedFormat || !slices.Equal(next.feedASNs, old.feedASNs) {
				continue
			}
			if next.keyDirectory != nil {
				next.keyDirectory.current.Store(old.keyDirectory.current.Load())
			} else {
				next.networkFeed.current.Store(old.networkFeed.current.Load())
			}
			next.last.Store(old.last.Load())
			break
		}
	}
}

// SourceHealth is safe while a refresh or reload is in progress.
func (m *Manager) SourceHealth() []SourceHealth {
	if m == nil || len(m.sources) == 0 {
		return nil
	}
	now := time.Now()
	out := make([]SourceHealth, 0, len(m.sources))
	for _, src := range m.sources {
		health := SourceHealth{Policy: src.policy, Kind: src.kind, Ordinal: src.ordinal, State: "pending"}
		if last := src.last.Load(); last != nil {
			health.LastSuccess, health.State = last.lastSuccess, last.state
			if !last.lastSuccess.IsZero() && now.Sub(last.lastSuccess) >= maxSourceAge {
				health.State = "unavailable"
			}
		}
		out = append(out, health)
	}
	return out
}

func (m *Manager) Policy(name string) *Policy {
	if m == nil {
		return nil
	}
	return m.policies[name]
}

// Start begins remote refresh after the route generation commits.
func (m *Manager) Start() {
	if m == nil || len(m.sources) == 0 {
		return
	}
	m.start.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		m.cancel, m.done = cancel, make(chan struct{})
		go m.refreshLoop(ctx)
	})
}

// Stop stops future refreshes at the generation swap without invalidating
// immutable snapshots used by requests already draining on this generation.
func (m *Manager) Stop() {
	if m != nil && m.cancel != nil {
		m.cancel()
	}
}

func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.Stop()
	if m.done != nil {
		<-m.done
	}
	if m.client != nil {
		m.client.CloseIdleConnections()
	}
	return nil
}

func (m *Manager) refreshLoop(ctx context.Context) {
	defer close(m.done)
	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()
	for {
		for _, src := range m.sources {
			if ctx.Err() != nil {
				return
			}
			m.refresh(ctx, src)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Manager) refresh(ctx context.Context, src source) {
	client := *m.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.url, nil)
	if err != nil {
		return
	}
	if src.kind == "directory" {
		req.Header.Set("Accept", "application/http-message-signatures-directory+json, application/jwk-set+json")
	}
	resp, err := client.Do(req)
	now := time.Now()
	state := "ready"
	if err != nil {
		state = src.status(now)
	} else {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			state = src.status(now)
		} else if data, readErr := io.ReadAll(io.LimitReader(resp.Body, src.limit+1)); readErr != nil ||
			int64(len(data)) > src.limit || src.publish(data, now) != nil {
			state = src.status(now)
		}
	}
	lastSuccess := time.Time{}
	if state == "ready" {
		lastSuccess = now
	} else if previous := src.last.Load(); previous != nil {
		lastSuccess = previous.lastSuccess
	}
	src.last.Store(&refreshObservation{state: state, lastSuccess: lastSuccess})
	if m.observeHealth != nil {
		m.observeHealth(src.kind, state)
	}
}

func signerSource(directory string, store *signer) source {
	return source{url: directory, kind: "directory", limit: maxDirectoryBytes, keyDirectory: store,
		publish: func(payload []byte, now time.Time) error {
			keys, err := parseDirectory(payload)
			if err != nil {
				return err
			}
			store.current.Store(&signerSnapshot{keys: keys, expires: now.Add(maxSourceAge)})
			return nil
		},
		status: func(now time.Time) string {
			snapshot := store.current.Load()
			if snapshot != nil && now.Before(snapshot.expires) {
				return "last_known_good"
			}
			return "unavailable"
		},
	}
}

func parseDirectory(data []byte) (publicKeys, error) {
	var jwks struct {
		Keys *[]struct {
			Kty, Crv, X, Kid, Alg, Use string
			KeyOps                     []string `json:"key_ops"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(data, &jwks); err != nil || jwks.Keys == nil || len(*jwks.Keys) > 32 {
		return nil, errors.New("invalid or oversized agent key directory")
	}
	keys := make(publicKeys, len(*jwks.Keys))
	for _, key := range *jwks.Keys {
		if key.Kty != "OKP" || key.Crv != "Ed25519" {
			continue
		}
		if key.Use != "" && key.Use != "sig" || key.Alg != "" && key.Alg != "EdDSA" || key.KeyOps != nil && !slices.Contains(key.KeyOps, "verify") {
			continue
		}
		public, err := base64.RawURLEncoding.Strict().DecodeString(key.X)
		if err != nil || len(public) != ed25519.PublicKeySize || base64.RawURLEncoding.EncodeToString(public) != key.X {
			return nil, errors.New("invalid agent key")
		}
		id := thumbprint(public)
		// Deployed legacy directories may use padded base64url for the same
		// thumbprint. Store only the canonical thumbprint after validation.
		if key.Kid != "" && key.Kid != id && key.Kid != id+"=" {
			return nil, errors.New("incorrect agent key thumbprint")
		}
		keys[id] = public
	}
	return keys, nil
}

func feedSource(cfg config.AgentTrafficFeed, store *networkSource) source {
	return source{url: cfg.URL, kind: "network_feed", limit: maxFeedBytes,
		networkFeed: store, feedFormat: cfg.Format, feedASNs: slices.Clone(cfg.ASNs),
		publish: func(payload []byte, now time.Time) error {
			networks, err := parseNetworkSource(payload, cfg)
			if err != nil {
				return err
			}
			networks.expires = now.Add(maxSourceAge)
			store.current.Store(networks)
			return nil
		},
		status: func(now time.Time) string {
			snapshot := store.current.Load()
			if snapshot != nil && now.Before(snapshot.expires) {
				return "last_known_good"
			}
			return "unavailable"
		},
	}
}

func parseNetworkSource(data []byte, cfg config.AgentTrafficFeed) (*networkSnapshot, error) {
	if cfg.Format == "" || cfg.Format == "cidr_asn" {
		return parseFeed(data, cfg.ASNs)
	}
	type prefixEntry struct {
		AWS4    string `json:"ip_prefix"`
		AWS6    string `json:"ipv6_prefix"`
		Google4 string `json:"ipv4Prefix"`
		Google6 string `json:"ipv6Prefix"`
	}
	var document struct {
		Prefixes     *[]prefixEntry `json:"prefixes"`
		IPv6Prefixes []prefixEntry  `json:"ipv6_prefixes"`
	}
	if err := json.Unmarshal(data, &document); err != nil || document.Prefixes == nil ||
		len(*document.Prefixes)+len(document.IPv6Prefixes) > maxNetworkEntries {
		return nil, errors.New("invalid or oversized provider network feed")
	}
	snapshot := newNetworkSnapshot()
	for _, entries := range [][]prefixEntry{*document.Prefixes, document.IPv6Prefixes} {
		for _, entry := range entries {
			ipv4, ipv6 := entry.AWS4, entry.AWS6
			if cfg.Format == "google" {
				ipv4, ipv6 = entry.Google4, entry.Google6
			}
			if (ipv4 == "") == (ipv6 == "") {
				return nil, errors.New("provider network feed needs one prefix per entry")
			}
			prefix, err := netip.ParsePrefix(ipv4 + ipv6)
			if err != nil || prefix.Addr().Is4In6() || prefix != prefix.Masked() || prefix.Addr().Is4() != (ipv4 != "") {
				return nil, errors.New("invalid provider network feed CIDR")
			}
			snapshot.add(prefix, 0)
		}
	}
	snapshot.prepare()
	return snapshot, nil
}

func parseFeed(data []byte, asns []uint32) (*networkSnapshot, error) {
	snapshot := newNetworkSnapshot()
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 256), 4096)
	count := 0
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")
		fields := strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\r' })
		if len(fields) == 0 {
			continue
		}
		count++
		if count > maxNetworkEntries || len(fields) > 2 {
			return nil, errors.New("invalid or oversized network feed")
		}
		prefix, err := netip.ParsePrefix(fields[0])
		if err != nil || prefix.Addr().Is4In6() || prefix != prefix.Masked() {
			return nil, errors.New("invalid network feed CIDR")
		}
		var asn uint32
		if len(fields) == 2 {
			number, err := strconv.ParseUint(strings.TrimPrefix(fields[1], "AS"), 10, 32)
			if err != nil || number == 0 {
				return nil, errors.New("invalid network feed ASN")
			}
			asn = uint32(number)
		}
		if len(asns) == 0 || slices.Contains(asns, asn) {
			snapshot.add(prefix, asn)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	snapshot.prepare()
	return snapshot, nil
}

func newNetworkSnapshot() *networkSnapshot {
	return &networkSnapshot{v4: make(map[int]map[netip.Addr]uint32), v6: make(map[int]map[netip.Addr]uint32)}
}

func (n *networkSnapshot) add(prefix netip.Prefix, asn uint32) {
	family := n.v6
	if prefix.Addr().Is4() {
		family = n.v4
	}
	addresses := family[prefix.Bits()]
	if addresses == nil {
		addresses = make(map[netip.Addr]uint32)
		family[prefix.Bits()] = addresses
	}
	if _, exists := addresses[prefix.Addr()]; !exists {
		addresses[prefix.Addr()] = asn
	}
}

func (n *networkSnapshot) prepare() {
	for length := range n.v4 {
		n.v4Lengths = append(n.v4Lengths, length)
	}
	for length := range n.v6 {
		n.v6Lengths = append(n.v6Lengths, length)
	}
	slices.SortFunc(n.v4Lengths, func(a, b int) int { return b - a })
	slices.SortFunc(n.v6Lengths, func(a, b int) int { return b - a })
}

func (n *networkSnapshot) match(ip netip.Addr) (int, uint32) {
	if n == nil || !ip.IsValid() {
		return -1, 0
	}
	family, lengths := n.v6, n.v6Lengths
	if ip.Is4() {
		family, lengths = n.v4, n.v4Lengths
	}
	for _, length := range lengths {
		key := netip.PrefixFrom(ip, length).Masked().Addr()
		if asn, exists := family[length][key]; exists {
			return length, asn
		}
	}
	return -1, 0
}
