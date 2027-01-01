// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package config defines the configuration schema for the edge server and the
// machinery to load, validate, and hot-reload it.
//
// The schema mirrors common NGINX concepts (listen, server_name, location,
// proxy_pass, upstream, ...) but deliberately uses TOML rather than NGINX
// syntax. The [[stream]] table configures L4 (TCP/UDP) proxying and is active
// in builds with the "stream" tag. The [plugins] table configures WASM plugins
// and is active in builds with the "wasmplugins" tag.
package config

import (
	"strings"
	"time"

	"jul/internal/backendtls"
	"jul/internal/resilience"
)

// Config is the root configuration document.
type Config struct {
	// MIME is the optional static-file MIME policy inherited by servers and locations.
	MIME        *MIMEConfig       `toml:"mime,omitempty"`
	Global      GlobalConfig      `toml:"global"`
	Servers     []ServerConfig    `toml:"servers"`
	Upstreams   []UpstreamConfig  `toml:"upstreams,omitempty"`
	Cache       CacheConfig       `toml:"cache"`
	Admin       AdminConfig       `toml:"admin"`
	MCP         *MCPConfig        `toml:"mcp,omitempty"`
	Compression CompressionConfig `toml:"compression"`
	RateLimit   RateLimitConfig   `toml:"rate_limit"`
	// DownloadPacing configures the optional node-wide HTTP response-body budget.
	DownloadPacing *DownloadPacingConfig `toml:"download_pacing,omitempty"`
	// UploadPacing configures the optional node-wide HTTP request-body budget.
	UploadPacing *UploadPacingConfig `toml:"upload_pacing,omitempty"`
	// QuotaPolicies declares named process-local request budgets. Routes opt in
	// explicitly; omission leaves the existing rate-limit behavior unchanged.
	QuotaPolicies map[string]QuotaPolicyConfig `toml:"quota_policies,omitempty"`
	// AdmissionPolicies declares named early-attempt and in-flight budgets.
	// Routes opt in explicitly; omission leaves the existing request pipeline
	// unchanged.
	AdmissionPolicies map[string]AdmissionPolicyConfig `toml:"admission_policies,omitempty"`
	// AgentTraffic declares named policies for signed and suspected browser automation.
	AgentTraffic  map[string]AgentTrafficPolicy `toml:"agent_traffic,omitempty"`
	Observability ObservabilityConfig           `toml:"observability"`

	// Egress is the optional outbound-destination allow-list ([egress]). When
	// enabled it constrains the server's config-driven auxiliary fetches (JWKS,
	// forward-auth, service discovery) to an approved set of hosts/CIDRs,
	// reducing the blast radius of a misconfigured or compromised config. It is
	// disabled by default and core (no build tag). See internal/egress.
	Egress EgressConfig `toml:"egress"`

	// WAF is the global web-application-firewall policy ([waf]). It applies to
	// every location unless a location sets its own [servers.locations.waf]
	// override. It is enforced only in builds with the "waf" tag; a lean build
	// refuses any configuration that enables it (see internal/waf.Check).
	WAF WAFConfig `toml:"waf"`

	// Plugins declares WASM plugins by name ([plugins.NAME]). Locations and
	// servers reference them by name. Plugins are loaded only in builds with the
	// "wasmplugins" tag; a lean build refuses any config that declares them.
	Plugins map[string]PluginConfig `toml:"plugins,omitempty"`

	// Streams declares L4 (TCP/UDP) reverse-proxy listeners ([[stream]]). They
	// are served only in builds with the "stream" tag; a lean build refuses any
	// config that declares them (see internal/stream.Check).
	Streams []StreamServer `toml:"stream,omitempty"`

	// secretsResolved records that ResolveContext has already expanded secret
	// references on this Config, preventing second-order expansion when a
	// resolved secret value itself contains "${...}". redaction retains the
	// corresponding secret mask set across Clones and subsequent preflight calls.
	secretsResolved bool
	redaction       StateAlias
	sourceSHA256    string
}

// AgentTrafficPolicy applies only to locations that name it. An omitted mode
// observes signatures, signals and policy decisions without enforcing actions.
type AgentTrafficPolicy struct {
	// Mode controls whether class actions are applied or only counted.
	Mode string `toml:"mode,omitempty"`
	// Signers declares trusted Web Bot Auth directories and associated keys.
	Signers []AgentTrafficSigner `toml:"signers,omitempty"`
	// Networks declares local network prefixes.
	Networks []AgentTrafficNetwork `toml:"networks,omitempty"`
	// Feeds declares bounded HTTPS network snapshots.
	Feeds []AgentTrafficFeed `toml:"feeds,omitempty"`
	// Probe enables the opt-in browser probe for eligible HTML.
	Probe bool `toml:"probe,omitempty"`
	// Decoy enables hidden navigation links on eligible HTML.
	Decoy bool `toml:"decoy,omitempty"`
	// ForwardClass sends the gateway-owned classification to the proxy upstream in enforce mode.
	ForwardClass bool `toml:"forward_class,omitempty"`
	// Actions declares per-class limits and alternate upstreams.
	Actions []AgentTrafficAction `toml:"actions,omitempty"`
}

// AgentTrafficSigner binds an exact Web Bot Auth directory URL to locally
// provisioned Ed25519 public keys or a periodically refreshed JWKS.
type AgentTrafficSigner struct {
	// Directory is the exact HTTPS URL asserted in Signature-Agent.
	Directory string `toml:"directory"`
	// PublicKeys supplies base64url Ed25519 public keys.
	PublicKeys []string `toml:"public_keys,omitempty"`
	// Refresh enables scheduled guarded JWKS retrieval.
	Refresh bool `toml:"refresh,omitempty"`
}

// AgentTrafficNetwork describes an explicitly identified IPv4 or IPv6 range.
// The network identifier is informational and supplies one weak signal.
type AgentTrafficNetwork struct {
	// CIDR is the canonical IPv4 or IPv6 prefix.
	CIDR string `toml:"cidr"`
	// ASN is the optional origin autonomous system number.
	ASN uint32 `toml:"asn,omitempty"`
}

// AgentTrafficFeed is an HTTPS snapshot of line-oriented CIDR or CIDR/ASN records.
type AgentTrafficFeed struct {
	// URL is the operator-approved HTTPS source of the network snapshot.
	URL string `toml:"url"`
	// Format is cidr_asn (default), aws or google.
	Format string `toml:"format,omitempty"`
	// ASNs filters a CIDR/ASN feed to the specified origin ASNs.
	ASNs []uint32 `toml:"asns,omitempty"`
}

// AgentTrafficAction tightens the existing rate policy and optionally selects
// a named HTTP(S) upstream for safe requests.
type AgentTrafficAction struct {
	// Class is the gateway class to which this action applies.
	Class string `toml:"class"`
	// Rate is the per-client sustained request limit in requests per second.
	Rate int `toml:"rate,omitempty"`
	// Burst is the per-client request burst limit.
	Burst int `toml:"burst,omitempty"`
	// Alternate is a named HTTP(S) upstream for safe requests.
	Alternate string `toml:"alternate,omitempty"`
}

// StreamServer is one L4 (TCP or UDP) reverse-proxy listener ([[stream]]). It
// forwards raw connections/datagrams to a backend without parsing the
// application protocol. For TLS it can route by SNI and offered ALPN without terminating
// (TLS passthrough) and preserve the client address via the PROXY protocol.
type StreamServer struct {
	// Listen is the bind address (host:port), e.g. "0.0.0.0:5432".
	Listen string `toml:"listen"`
	// Protocol is "tcp" (default) or "udp".
	Protocol string `toml:"protocol"`
	// ProxyPass is the default backend: a named upstream or a literal host:port.
	// It is used when no TLS route matches (or for non-TLS / UDP streams).
	ProxyPass string `toml:"proxy_pass"`
	// SNIRoutes maps a TLS server name (SNI host) to a backend (named upstream
	// or host:port). Setting it enables ClientHello SNI inspection on a TCP
	// listener and routes by host without terminating TLS. A "*" key is a
	// catch-all that takes precedence over ProxyPass.
	SNIRoutes map[string]string `toml:"sni_routes"`
	// ALPNRoutes matches client-offered ALPN identifiers on TCP TLS passthrough.
	// Exact server names precede "*"; within each tier declaration order wins.
	// Empty means the existing SNI-only inspection and routing contract applies.
	ALPNRoutes []StreamALPNRoute `toml:"alpn_routes,omitempty"`
	// TLSPassthrough documents that the listener forwards TLS unmodified. It is
	// implied whenever SNI or ALPN routes are set and is informational otherwise. JUL
	// never terminates TLS on a stream listener in v1.
	TLSPassthrough bool `toml:"tls_passthrough"`
	// ProxyProtocol controls HAProxy PROXY-protocol handling (TCP only):
	// "" (off), "in" (parse a header from the client), "out" (emit a v2 header
	// to the backend), or "both". It preserves the real client address across
	// the proxy hop.
	ProxyProtocol string `toml:"proxy_protocol"`
	// TrustedProxies lists the CIDR prefixes, or bare addresses meaning a single
	// host, permitted to assert a client address with an inbound PROXY header.
	// It is required whenever ProxyProtocol ingests one ("in" or "both"): a
	// PROXY header is an assertion, not a kernel fact, so believing it from any
	// peer would let a direct connection choose the address the backend sees.
	// A connection from an address outside this set is refused.
	TrustedProxies []string `toml:"trusted_proxies"`
	// ConnectTimeout bounds dialing the backend. Zero applies a 10s default.
	ConnectTimeout Duration `toml:"connect_timeout"`
	// IdleTimeout closes a relayed connection/UDP session after this period with
	// no traffic in either direction. Zero applies a 5m default.
	IdleTimeout Duration `toml:"idle_timeout"`
	// MaxUDPSessions caps the number of concurrent UDP sessions (one per client
	// source address) a UDP listener tracks, bounding memory and backend sockets
	// on the public internet where source addresses are cheap to spoof. When the
	// cap is reached, an idle session is reclaimed to admit a new client; if none
	// is reclaimable the new client's datagram is dropped. Zero applies a 10000
	// default. Ignored for tcp listeners.
	MaxUDPSessions int `toml:"max_udp_sessions"`
}

// StreamALPNRoute selects a backend using client offers, not TLS negotiation.
type StreamALPNRoute struct {
	// ServerName is an exact, case-insensitive SNI name, or "*" for any/absent SNI.
	ServerName string `toml:"server_name" json:"server_name"`
	// Protocols are complete, case-sensitive UTF-8 identifiers encoded verbatim,
	// each 1–255 bytes. Any offered identifier can match; client order is ignored.
	Protocols []string `toml:"protocols" json:"protocols"`
	// ProxyPass is a named upstream or literal host:port selected by this rule.
	ProxyPass string `toml:"proxy_pass" json:"proxy_pass"`
}

// PluginConfig declares a single WASM plugin. Exactly one of Path or Inline
// supplies the module bytes. Capabilities (KV, Fetch) default off and must be
// granted explicitly; Fetch additionally requires AllowedHosts.
type PluginConfig struct {
	// Path is the filesystem path to the .wasm module.
	Path string `toml:"path"`
	// Inline is the module bytes encoded as standard base64, an alternative to
	// Path for self-contained configs.
	Inline string `toml:"inline"`
	// Type is "middleware" (wraps a handler, may pass through) or "handler"
	// (a terminal location action). Defaults to "middleware".
	Type string `toml:"type"`
	// ABI selects the host contract the module is built against:
	// "jul-abi/v1" (the default when empty) or "jul-abi/v2". The module must
	// declare the same ABI; a mismatch fails the build before Publish.
	ABI string `toml:"abi"`
	// Config is an arbitrary string map handed to the guest as a JSON object via
	// the get_config host function.
	Config map[string]string `toml:"config"`
	// MemoryLimit caps the guest's linear memory, rounded down to whole 64 KiB
	// pages. Positive values must be at least one page, with a maximum
	// effective ceiling of 4 GiB. Zero applies a 16 MiB default.
	MemoryLimit Size `toml:"memory_limit"`
	// Timeout bounds a single guest invocation. Zero applies a 100ms default.
	Timeout Duration `toml:"timeout"`
	// KV grants access to the plugin key/value store host functions.
	KV bool `toml:"kv"`
	// Fetch grants the guarded outbound HTTP fetch host function. Requires
	// AllowedHosts.
	Fetch bool `toml:"fetch"`
	// AllowedHosts is the allowlist of hosts the guest may fetch from when Fetch
	// is granted.
	AllowedHosts []string `toml:"allowed_hosts"`
	// MaxRequestBody caps the request body the host buffers for a guest. Zero
	// applies a 1 MiB default; a larger body fails the call rather than truncating.
	MaxRequestBody Size `toml:"max_request_body"`
	// MaxResponseBody caps the response body a guest may accumulate. Zero applies
	// an 8 MiB default; an overflow fails the call rather than dropping bytes.
	MaxResponseBody Size `toml:"max_response_body"`
	// FetchTimeout bounds a single outbound fetch. Zero applies a 5s default.
	FetchTimeout Duration `toml:"fetch_timeout"`
	// MaxFetchResponse caps a fetch response body. Zero applies a 1 MiB default.
	MaxFetchResponse Size `toml:"max_fetch_response"`
	// KVMaxEntries caps distinct keys per plugin. Zero applies a 1024 default.
	KVMaxEntries int `toml:"kv_max_entries"`
	// KVMaxBytes caps total stored bytes per plugin. Zero applies a 1 MiB default.
	KVMaxBytes Size `toml:"kv_max_bytes"`
	// MaxInvocations retires a pooled module instance after this many guest
	// calls (WASM linear memory only grows, so an indefinitely reused instance
	// accumulates unbounded heap). Zero applies a 1000 default.
	MaxInvocations int `toml:"max_invocations"`
	// MaxInstances caps the plugin's live module instances, idle and in use.
	// A call that finds them all busy waits up to one timeout, then the
	// request fails with 503. Zero applies a 64 default.
	MaxInstances int `toml:"max_instances"`
	// SHA256 optionally pins the exact module bytes: 64 hexadecimal digits of
	// their SHA-256. A mismatch fails the build before Publish. Empty means no
	// pin; the observed digest is still computed and exposed.
	SHA256 string `toml:"sha256"`
}

// WAFConfig configures the Coraza-based web application firewall, either
// globally ([waf]) or as a per-location override ([servers.locations.waf]). It
// is enforced only in builds with the "waf" tag; a lean build refuses any
// configuration that enables it (see internal/waf.Check).
type WAFConfig struct {
	// Enabled turns the firewall on for the scope it appears in.
	Enabled bool `toml:"enabled"`
	// Mode is "block" (default) — a rule interruption returns BlockStatus — or
	// "detect", which records and logs the event but lets the request proceed.
	Mode string `toml:"mode"`
	// BlockStatus is the HTTP status returned when a request is blocked in
	// "block" mode. Zero applies 403. A rule may override it via its own status.
	BlockStatus int `toml:"block_status"`
	// DirectivesFiles lists SecLang rule files to load, in order, after the
	// CRS (when crs_enabled) and before InlineRules. They are post-CRS tuning
	// files, so a rule exclusion can reference a CRS rule that already loaded.
	DirectivesFiles []string `toml:"directives_files"`
	// InlineRules is a SecLang snippet appended last (after files and the CRS).
	// It is handy for small allow-list or tuning rules without a separate file.
	InlineRules string `toml:"inline_rules"`
	// CRSEnabled loads the embedded OWASP Core Rule Set with zero external
	// setup (the rules ship inside the binary in builds with the "waf" tag).
	CRSEnabled bool `toml:"crs_enabled"`
	// Paranoia sets the CRS blocking paranoia level (1–4) when CRSEnabled is
	// set. Zero leaves the CRS default (1). Higher levels catch more attacks at
	// the cost of more false positives.
	Paranoia int `toml:"paranoia"`
	// BlockingParanoia sets the CRS blocking paranoia level (1–4) independently
	// of DetectionParanoia when CRSEnabled is set. Zero falls back to Paranoia
	// or the CRS default (1).
	BlockingParanoia int `toml:"blocking_paranoia,omitempty"`
	// DetectionParanoia sets the CRS detection paranoia level (1–4) when
	// CRSEnabled is set, allowing higher-paranoia rules to execute and log
	// without contributing to the blocking anomaly threshold. Zero defaults to
	// the effective BlockingParanoia.
	DetectionParanoia int `toml:"detection_paranoia,omitempty"`
	// Exceptions declares narrow, reviewable rule-tuning exceptions compiled
	// before the CRS in phase 1 (IDs 890001–890064).
	Exceptions []WAFException `toml:"exceptions,omitempty"`
	// RequestBodyLimit caps how many request-body bytes are buffered for
	// inspection. Zero applies a 128 KiB default.
	RequestBodyLimit Size `toml:"request_body_limit"`
	// ResponseBodyCheck enables inspection of text/plain, text/html and
	// text/xml response bodies (phase 4) with or without CRS; false disables it.
	// Operators can override access and add or clear MIME types with directives.
	// It buffers in-scope responses up to Coraza's response-body limit and so
	// adds latency and memory; leave it off unless outbound rules are needed.
	ResponseBodyCheck bool `toml:"response_body_check"`
}

// EffectiveBlockingParanoia returns the configured blocking paranoia level
// (1–4), or 0 when neither BlockingParanoia nor Paranoia is set (leaving the
// CRS default of 1).
func (w WAFConfig) EffectiveBlockingParanoia() int {
	if w.BlockingParanoia > 0 {
		return w.BlockingParanoia
	}
	if w.Paranoia > 0 {
		return w.Paranoia
	}
	return 0
}

// EffectiveDetectionParanoia returns the configured detection paranoia level
// (1–4), or 0 when none of DetectionParanoia, BlockingParanoia, or Paranoia is
// set. When DetectionParanoia is set and BlockingParanoia/Paranoia are 0,
// EffectiveBlockingParanoia defaults to 1 at compile time.
func (w WAFConfig) EffectiveDetectionParanoia() int {
	if w.DetectionParanoia > 0 {
		return w.DetectionParanoia
	}
	return w.EffectiveBlockingParanoia()
}

// WAFException declares a narrow, reviewable WAF rule tuning exception (#631,
// ADR 0031 §6). Exceptions are compiled into deterministic pre-CRS phase:1
// SecAction/SecRule ctl: directives (IDs 890001..890064) so they apply to
// phase-1 rules, phase-2 rules, and chain children without weakening
// neighboring fields, methods, or routes.
type WAFException struct {
	// ID is an optional stable operator identifier for this exception.
	ID string `toml:"id,omitempty" json:"id,omitempty"`
	// RuleID is the target CRS or custom rule identifier (e.g. 942100).
	RuleID int `toml:"rule_id" json:"rule_id"`
	// Scope selects the exception breadth: "narrow_target" (default when target
	// is set; removes only target from rule_id) or "rule_remove" (whole-rule
	// removal on the selected policy scope).
	Scope string `toml:"scope,omitempty" json:"scope,omitempty"`
	// Target names the bounded variable and field excluded when scope is
	// "narrow_target", e.g. ARGS:profile_bio or REQUEST_HEADERS:User-Agent.
	Target string `toml:"target,omitempty" json:"target,omitempty"`
	// Methods restricts the exception to specific HTTP methods, e.g. POST or PUT.
	Methods []string `toml:"methods,omitempty" json:"methods,omitempty"`
	// Rationale records the bounded non-secret operator reason for the exception.
	Rationale string `toml:"rationale,omitempty" json:"rationale,omitempty"`
	// Owner records the responsible team or operator handle for review.
	Owner string `toml:"owner,omitempty" json:"owner,omitempty"`
	// Reference records an issue, pull request, or change-management identifier.
	Reference string `toml:"reference,omitempty" json:"reference,omitempty"`
	// CreatedAt records the ISO-8601 date (YYYY-MM-DD) when the exception was created.
	CreatedAt string `toml:"created_at,omitempty" json:"created_at,omitempty"`
	// ReviewAt records the ISO-8601 date (YYYY-MM-DD) when the exception is due
	// for review; past-due dates emit a waf_exception_review_due lint warning.
	ReviewAt string `toml:"review_at,omitempty" json:"review_at,omitempty"`
	// Fixtures lists synthetic regression fixture IDs associated with this exception.
	Fixtures []string `toml:"fixtures,omitempty" json:"fixtures,omitempty"`
}

// GlobalConfig holds process-wide settings.
type GlobalConfig struct {
	// WorkerThreads accepts "auto" or a positive integer as a string.
	// "auto" (or empty) maps to GOMAXPROCS defaults.
	WorkerThreads string `toml:"worker_threads"`
	AccessLog     string `toml:"access_log"`
	ErrorLog      string `toml:"error_log"`
	// LogLevel is one of debug, info, warn, error.
	LogLevel string `toml:"log_level"`
	// LogFormat is "text" (human readable, default in dev) or "json".
	LogFormat string `toml:"log_format"`
	// ShutdownTimeout is how long to wait for in-flight requests to drain.
	ShutdownTimeout Duration `toml:"shutdown_timeout"`
	// RedactMinSecretLength is the shortest resolved secret value that is masked
	// from logs. Zero uses the default (4). Lower it (down to 1) when secrets are
	// shorter than the default, accepting that short values may also mask
	// incidental log text.
	RedactMinSecretLength int `toml:"redact_min_secret_length"`
	// ReloadTimeout is how long a hot reload may run before it is reported as
	// timed out. The previous config keeps serving. Zero or omitted defaults to
	// 10s. Set a larger value for very large configs or slow DNS; operators who
	// want to be warned about slow reloads without disabling the threshold should
	// use a very large duration (e.g. "1h").
	ReloadTimeout Duration `toml:"reload_timeout"`
	// ConfigAuthority declares who owns configuration persistence, managed
	// history, and drift detection: "managed" (Jul owns the file; Console/API
	// writes are subject to RBAC and CAS, and external edits become drift that
	// must be explicitly adopted) or "file_owned" (an external file or GitOps
	// pipeline owns the file; every mutating admin endpoint is refused and the
	// file watcher/SIGHUP behave exactly as they do without this field).
	// "controller_owned" is a reserved value rejected by validation until a
	// real external controller exists. Omitted resolves to "file_owned" — a
	// fixed default, never derived from any other field (ADR 0019 §9.1). It is
	// restart-required: changing it moves ownership of the configuration file
	// and can only be staged through stage_restart (ADR 0019 §9.2).
	ConfigAuthority string `toml:"config_authority"`
	// Inspection configures process-wide admission accounting for WAF and
	// plugin inspection.
	Inspection InspectionConfig `toml:"inspection"`
}

// InspectionConfig holds process-wide inspection-governor limits. It is
// intentionally global rather than listener- or route-scoped.
type InspectionConfig struct {
	// Mode is "enforce" (default) or "observe" for governor accounting on
	// supported WAF and plugin paths.
	Mode string `toml:"mode"`
	// MaxBufferedBytes is the shared governor ceiling for base, buffer and
	// estimated WAF state and audit; plugin and WAF paths consume it. It must
	// be positive, and in enforce mode at least the largest inspected route's
	// worst-case single-request charge (observe only warns).
	MaxBufferedBytes *Size `toml:"max_buffered_bytes,omitempty"`
	// MaxGuestCapacityBytes is the process-wide ceiling for page-rounded
	// logical reservations for Jul-managed plugin instances across names and
	// generations. Omission defaults to 1 GiB. It excludes engine-internal
	// memory references that may outlive managed teardown.
	MaxGuestCapacityBytes *Size `toml:"max_guest_capacity_bytes,omitempty"`
	// MaxResponseHeaderBytes is the positive R3 ceiling (decoded field names and
	// values plus 64 bytes per occurrence) checked before WAF response-header
	// inspection; it is not a wire-size or actual-memory bound.
	MaxResponseHeaderBytes *Size `toml:"max_response_header_bytes,omitempty"`
	// MaxConcurrentEvaluations is the governor slot limit for live WAF
	// evaluations; zero resolves to the candidate worker_threads/GOMAXPROCS
	// setting.
	MaxConcurrentEvaluations int `toml:"max_concurrent_evaluations"`
	// EvaluationQueueTimeout bounds WAF evaluation slot waiting; explicit zero
	// disables queueing.
	EvaluationQueueTimeout *Duration `toml:"evaluation_queue_timeout,omitempty"`
	// BodyTimeout bounds inspected plugin and WAF request-body arrival in
	// enforce mode. Explicit zero disables that deadline.
	BodyTimeout *Duration `toml:"body_timeout,omitempty"`
}

const InspectionBaseChargeBytes int64 = 16 << 10

const (
	InspectionResponseHeaderFieldOverheadBytes int64 = 64
	InspectionResponseHeaderEstimateFactor     int64 = 48
	InspectionDefaultMaxResponseHeaderBytes    int64 = 64 << 10
	InspectionDefaultMaxGuestCapacityBytes     int64 = 1 << 30
)

// ServerConfig is a virtual host bound to one listen address.
type ServerConfig struct {
	// MIME overrides the global static-file MIME policy for this server.
	MIME        *MIMEConfig      `toml:"mime,omitempty"`
	Name        string           `toml:"name"`
	Listen      string           `toml:"listen"`
	ServerNames []string         `toml:"server_names"`
	Locations   []LocationConfig `toml:"locations"`
	TLS         *TLSConfig       `toml:"tls"`
	// HTTP3, when enabled, starts a parallel HTTP/3 (QUIC) listener on the same
	// address over UDP and advertises it via Alt-Svc. It requires TLS on this
	// server block and is compiled only into builds with the "http3" tag.
	HTTP3 *HTTP3Config `toml:"http3"`
	// ProxyProtocol enables ingesting a HAProxy PROXY-protocol header from a TCP
	// load balancer: "" (off) or "in". The advertised address becomes this
	// listener's transport peer, so the ordinary client_address derivation runs
	// on top of it unchanged. It requires client_address.trusted_proxies, which
	// names the balancers permitted to assert an address, and cannot be combined
	// with HTTP/3 on the same listener because QUIC carries no such framing.
	// Emitting a header outbound is a backend concern and is not offered here.
	ProxyProtocol string `toml:"proxy_protocol"`

	// H2C enables cleartext HTTP/2 (h2c) on this listener so native gRPC and
	// other HTTP/2 clients can connect without TLS, in addition to HTTP/1.1. It
	// only takes effect on a plaintext (non-TLS) listener — TLS listeners already
	// negotiate HTTP/2 via ALPN. Typically paired with a grpc = true proxy
	// location (which itself requires the "grpc" build tag).
	H2C bool `toml:"h2c"`

	// Limits and timeouts (per-server defaults; locations may override).
	ClientMaxBodySize Size     `toml:"client_max_body_size"`
	ReadHeaderTimeout Duration `toml:"read_header_timeout"`
	ReadTimeout       Duration `toml:"read_timeout"`
	WriteTimeout      Duration `toml:"write_timeout"`
	SendTimeout       Duration `toml:"send_timeout,omitempty"`
	IdleTimeout       Duration `toml:"idle_timeout"`
	// MaxHeaderBytes caps the size of request headers (default 1 MiB).
	MaxHeaderBytes Size `toml:"max_header_bytes"`

	AccessLog string `toml:"access_log"`
	ErrorLog  string `toml:"error_log"`

	// ErrorPages maps a status code to a file path or redirect URL.
	ErrorPages map[string]string `toml:"error_pages"`

	// RedirectHTTPS, when set on an HTTP server block, issues a redirect to
	// the equivalent HTTPS URL. Value is the status code (301 or 308).
	RedirectHTTPS int `toml:"redirect_https"`

	// Plugins lists middleware plugin names applied to every location in this
	// server, outermost first. Each name must appear in [plugins]. Requires the
	// "wasmplugins" build tag.
	Plugins []string `toml:"plugins"`

	// ClientAddress is the trusted-proxy policy that decides how the canonical
	// client address is derived for requests on this listener. It is a listener
	// scoped policy: every server block sharing a listen address must declare
	// the same one, because identity is derived before the Host header selects
	// a block.
	ClientAddress *ClientAddressConfig `toml:"client_address"`
}

// ClientAddressConfig is the per-listener policy for deriving the canonical
// client address from forwarding headers. Omitting the block trusts no proxy,
// so the canonical client is always the direct transport peer.
//
// TrustedProxies is a security boundary and should be as narrow as the
// deployment allows: every address it covers may assert any client address.
type ClientAddressConfig struct {
	// TrustedProxies lists the CIDR prefixes (or bare addresses, meaning a
	// single host) whose forwarding headers are believed. Prefixes must be in
	// canonical form with host bits clear. Empty means no proxy is trusted and
	// forwarding headers are never read.
	TrustedProxies []string `toml:"trusted_proxies"`
	// ForwardedHeaders is the ordered preference of forwarding headers:
	// "forwarded" (RFC 7239) and "x-forwarded-for". Omitted defaults to
	// ["forwarded", "x-forwarded-for"]; an explicitly empty list disables both,
	// keeping peer-only identity even for a trusted peer. The first header
	// present on the request is the only one used; chains are never merged.
	ForwardedHeaders []string `toml:"forwarded_headers"`
	// MaxHops bounds how many asserted hops a chain may carry. A longer chain
	// fails closed to the direct peer. Zero or omitted defaults to 16.
	MaxHops int `toml:"max_hops"`
}

// MatchConfig selects requests for a location. Type and Path decide which
// candidates a request produces; the predicate fields filter within that
// candidate set without ever promoting a route across it (ADR 0018 §1-§6).
//
// A list inside one field is an OR-set; separate fields and separate table
// entries are ANDed. That is the whole Boolean model: no negation, no grouping,
// no OR across fields.
type MatchConfig struct {
	// Type is one of "exact", "prefix", or "regex".
	Type string `toml:"type"`
	Path string `toml:"path"`

	// Methods is the OR-set of request methods the location accepts, compared
	// byte-exactly against r.Method. Omitted means the route does not constrain
	// the method; an explicitly empty list is a validation error, because a
	// route that can never match is a mistake rather than a way to disable one.
	// A route listing GET also matches HEAD (RFC 9110 §9.3.2).
	Methods []string `toml:"methods,omitempty"`

	// Headers are request-header predicates. An array of tables rather than a
	// map, because declaration order is part of the contract, one field name may
	// carry more than one predicate, and a Go map has no iteration order.
	Headers []HeaderMatch `toml:"headers,omitempty"`

	// Query are query-parameter predicates, in the same shape and for the same
	// reasons as Headers.
	Query []QueryMatch `toml:"query,omitempty"`
}

// HeaderMatch is one request-header predicate. Value is a pointer so an omitted
// value stays distinguishable from an explicitly empty one: `op = "exact"` with
// an empty value matches only a present-but-empty field, which is a different
// configuration from omitting the key altogether.
type HeaderMatch struct {
	// Name is the field name, canonicalized with textproto.CanonicalMIMEHeaderKey
	// when the router compiles it, so lookup is case-insensitive as HTTP requires.
	Name string `toml:"name"`
	// Op is "present", "exact" or "regex".
	Op string `toml:"op"`
	// Value is required for "exact" and "regex" and forbidden for "present".
	Value *string `toml:"value,omitempty"`
}

// QueryMatch is one query-parameter predicate. Value is a pointer for the same
// reason as HeaderMatch.Value.
type QueryMatch struct {
	// Name is the parameter name, compared after percent-decoding.
	Name string `toml:"name"`
	// Op is "present" or "exact". There is no regex operator for query
	// parameters in this tranche.
	Op string `toml:"op"`
	// Value is required for "exact" and forbidden for "present".
	Value *string `toml:"value,omitempty"`
}

// ResponseHeaderOp is one response-header operation
// ([[servers.locations.response_headers]], ADR 0018 §8). Operations apply top
// to bottom in declaration order, and a later one observes the earlier ones'
// effect on the response header map — this is what makes an ordered list, not
// a map, the schema: a "set" followed by two "add"s is the canonical
// deterministic way to express a multi-value header.
type ResponseHeaderOp struct {
	// Op is "add" (Header.Add), "set" (Header.Set) or "remove" (Header.Del).
	Op   string `toml:"op"`
	Name string `toml:"name"`
	// Value is required for "add"/"set" and forbidden for "remove". A pointer so
	// an omitted value (an error) stays distinguishable from an explicitly empty
	// one (legal: it emits an empty field value).
	Value *string `toml:"value,omitempty"`
}

// CORSConfig is a location's CORS policy ([servers.locations.cors], ADR 0018
// §9). A nil pointer means the location has no CORS policy at all, which is
// distinct from Enabled = false: both are inert at runtime, but a populated,
// disabled block still has every field validated (§9's "flipping enabled later
// must not surface a value that was never valid").
type CORSConfig struct {
	Enabled bool `toml:"enabled"`

	// AllowedOrigins is required when Enabled. Exact, normalized origins
	// ("scheme://host[:port]", lowercase, no path, no default port) — no
	// wildcard subdomains, no regex — or exactly ["*"], which is unconditional:
	// it forbids AllowCredentials and forbids any other entry, and matches
	// every request including one with no Origin or Origin: null.
	AllowedOrigins []string `toml:"allowed_origins,omitempty"`

	// AllowedMethods governs preflight approval only, never ordinary requests
	// (that is match.methods). Omitted defaults to the CORS-safelisted set
	// ["GET", "HEAD", "POST"]; an explicit empty list is a validation error.
	// No "*".
	AllowedMethods []string `toml:"allowed_methods,omitempty"`

	// AllowedHeaders governs preflight approval only. Omitted or empty means no
	// header is approved beyond the safelist Access-Control-Request-Headers
	// never lists; the response omits Access-Control-Allow-Headers rather than
	// emitting it empty. No "*" — under Fetch a wildcard does not cover
	// Authorization, the header an operator writing "*" usually wants.
	AllowedHeaders []string `toml:"allowed_headers,omitempty"`

	// ExposedHeaders is emitted as Access-Control-Expose-Headers on a granted
	// response. Omitted or empty omits the header. No "*".
	ExposedHeaders []string `toml:"exposed_headers,omitempty"`

	// AllowCredentials emits Access-Control-Allow-Credentials: true on a granted
	// response. Forbidden together with AllowedOrigins = ["*"].
	AllowCredentials bool `toml:"allow_credentials"`

	// MaxAge is Access-Control-Max-Age, in whole seconds, 0 to 24h. Omitted
	// means the header is not emitted at all; "0s" is legal and emits 0. A
	// pointer so omitted and zero stay distinguishable.
	MaxAge *Duration `toml:"max_age,omitempty"`
}

// LocationConfig describes how to handle requests matching Match. Exactly one
// action (root/proxy_pass/fastcgi_pass/redirect/return) should be set.
type LocationConfig struct {
	// AgentTraffic optionally attaches a named browser-agent traffic policy.
	AgentTraffic string      `toml:"agent_traffic,omitempty"`
	Match        MatchConfig `toml:"match"`

	// RouteID is an optional, durable identifier for this location (ADR 0019
	// §4). It survives edits to Match, the action, and reordering, and is
	// globally unique across the whole configuration document. Jul mints one
	// (r-<26 lowercase base32 characters over 128 CSPRNG bits>) only when a
	// managed structured-API create operation omits it; every other path —
	// edit, raw apply, adoption, parse, validate, lint, fmt, schema
	// generation, a projection or diff read, reload, or startup — preserves
	// exactly what is present and never adds one. A route without a RouteID
	// remains fully addressable through ADR 0018's revision-scoped selector
	// (listen, server_names, match_type, path, match_ordinal) plus
	// base_version; neither form is degraded relative to the other.
	RouteID *string `toml:"route_id,omitempty"`

	// Sharing is the optional operator-declared sharing posture for this
	// location ([servers.locations.sharing], ADR 0026 Decision 2, spec §4.5).
	// It requires a non-empty route_id on the same location and has no effect
	// on routing, matching, enforcement, caching, or metrics.
	Sharing *SharingConfig `toml:"sharing,omitempty"`

	// ResponseHeaders is the ordered list of add/set/remove operations applied
	// to the response this location produces, outside the cache and outside
	// compression's own headers (ADR 0018 §8). CORS's own Access-Control-*
	// fields are governed separately by CORS below and run after these.
	ResponseHeaders []ResponseHeaderOp `toml:"response_headers,omitempty"`

	// CORS is this location's Cross-Origin Resource Sharing policy (ADR 0018
	// §9). A nil pointer means no policy; CORS is authoritative over any
	// Access-Control-* field ResponseHeaders might otherwise have set, which is
	// why configuring one when the other targets the same fields is a
	// validation error (§8b) rather than an ordering rule.
	CORS *CORSConfig `toml:"cors,omitempty"`

	// Static file serving.
	Root             string   `toml:"root"`
	Index            []string `toml:"index"`
	TryFiles         []string `toml:"try_files"`
	DirectoryListing bool     `toml:"directory_listing"`
	AllowHidden      bool     `toml:"allow_hidden"`
	CacheControl     string   `toml:"cache_control"`
	// Expires applies a response-time expiration policy to NGINX-compatible successful
	// statuses. Nil disables it, zero revalidates immediately, negative means no-cache.
	// Whole seconds only. Ordered response_headers operations run after this policy.
	Expires *Duration `toml:"expires,omitempty"`
	// MIME overrides the inherited static-file MIME policy for this location.
	MIME *MIMEConfig `toml:"mime,omitempty"`

	// DownloadPacingPost opts POST responses into the process-wide download
	// budget. It does not change the methods accepted by this location.
	DownloadPacingPost bool `toml:"download_pacing_post,omitempty"`
	// DownloadPacingSubpool binds opted-in response bodies to a named child budget.
	DownloadPacingSubpool string `toml:"download_pacing_subpool,omitempty"`
	// UploadPacingMethods opts request bodies of the listed methods (POST,
	// PUT, PATCH) on this non-gRPC HTTP proxy route into the process-wide
	// upload budget. It does not change the methods accepted by this location.
	UploadPacingMethods []string `toml:"upload_pacing_methods,omitempty"`
	// UploadPacingSubpool binds opted-in request bodies to a named child budget.
	UploadPacingSubpool string `toml:"upload_pacing_subpool,omitempty"`
	// UploadAdmissionTimeout, UploadReadStallTimeout and UploadMaxDuration
	// replace the [upload_pacing] timers for this route's paced uploads,
	// raising or lowering them within the same limits. Zero inherits.
	UploadAdmissionTimeout Duration `toml:"upload_admission_timeout,omitempty"`
	UploadReadStallTimeout Duration `toml:"upload_read_stall_timeout,omitempty"`
	UploadMaxDuration      Duration `toml:"upload_max_duration,omitempty"`

	// Reverse proxy. ProxyPass is either an upstream reference
	// ("http://name") or a concrete URL ("http://127.0.0.1:3000").
	// ProxyBuffering accepts explicit false to flush every proxy write immediately.
	// Nil retains native automatic streaming; true is not supported.
	ProxyBuffering *bool `toml:"proxy_buffering,omitempty"`
	// ProxyPass names an upstream or a concrete HTTP(S) backend URL.
	ProxyPass           string   `toml:"proxy_pass"`
	ProxyConnectTimeout Duration `toml:"proxy_connect_timeout"`
	ProxyReadTimeout    Duration `toml:"proxy_read_timeout"`
	ProxySendTimeout    Duration `toml:"proxy_send_timeout"`
	// ProxyRetries caps the number of retry attempts for idempotent requests
	// against other backends on connection failure. 0 (default) means try every
	// distinct backend at most once. A positive value limits attempts to the
	// configured count.
	//
	// Deprecated: use [servers.locations.resilience] retry_attempts, which is
	// the same control under the name the pool-level block already uses, so the
	// override rule reads as one word overriding the same word. This spelling
	// stays valid and is scheduled for removal in the next major; setting both
	// is a validation error rather than a silent precedence rule.
	ProxyRetries int `toml:"proxy_retries"`

	// BackendTLS is the outbound TLS policy for this location's backend,
	// whether the target is an https:// literal, a named upstream reached over
	// TLS, native gRPC over TLS, or a TLS transcoding target. It is the same
	// block, with the same meaning, as under [[upstreams]]; a location block
	// overrides the pool's for this route.
	BackendTLS *BackendTLSConfig `toml:"backend_tls"`

	// Resilience carries the stateless resilience controls this route may
	// override. The stateful admission controls are not part of this type: they
	// belong under [[upstreams]], where the pool owns their state.
	Resilience *LocationResilienceConfig `toml:"resilience"`

	// GRPC turns the proxy_pass into a native gRPC / HTTP-2 passthrough: the
	// request is forwarded end-to-end over HTTP/2 (preserving trailers such as
	// grpc-status) with response buffering disabled so streaming frames flush
	// immediately. A proxy_pass scheme of http:// dials the backend over
	// cleartext HTTP/2 (h2c); https:// dials over HTTP/2 with TLS. It requires a
	// build with the "grpc" tag. Distinct from grpc_transcode, which converts
	// REST/JSON to gRPC; this proxies native gRPC unchanged.
	GRPC bool `toml:"grpc"`

	// FastCGI / uWSGI.
	FastCGIPass   string            `toml:"fastcgi_pass"`
	FastCGIParams map[string]string `toml:"fastcgi_params"`
	UWSGIPass     string            `toml:"uwsgi_pass"`

	// Redirect / return.
	Redirect string `toml:"redirect"` // target URL; uses Return code or 302
	Return   int    `toml:"return"`   // status code for redirect or bare return

	// Deny rejects matching requests with 403.
	Deny bool `toml:"deny"`

	// Withdrawn enables the outermost per-location withdrawal gate (ADR 0026
	// #642 amendment, spec §8.4/§9.3). When true, requests selecting this
	// location are answered immediately with 403 Forbidden and
	// Cache-Control: no-store before location rewrites, request plugins, CORS
	// preflight, client-certificate handling, authentication, WAF, rate
	// limiting, caching, and the location's action, while preserving the
	// route's target and modifiers in place for single-edit recovery.
	Withdrawn bool `toml:"withdrawn,omitempty"`

	// Headers added/overridden on the upstream request. Values may use
	// variables such as $host, $remote_addr, $proxy_add_x_forwarded_for.
	Headers map[string]string `toml:"headers"`

	// Rewrite rules applied before dispatch.
	Rewrites []RewriteConfig `toml:"rewrites"`

	// Caching toggle for this location (requires [cache].enabled).
	Cache bool `toml:"cache"`

	// CachePolicy configures optional route-scoped cache freshness overrides,
	// conservative freshness caps, and literal request-cookie bypass rules
	// ([servers.locations.cache_policy], #623). Omitted fields inherit from
	// [cache]; explicit zero durations disable the corresponding fallback or
	// stale window on this route.
	CachePolicy *LocationCachePolicy `toml:"cache_policy,omitempty"`

	// ClientMaxBodySize overrides the server default for this location.
	ClientMaxBodySize Size      `toml:"client_max_body_size"`
	SendTimeout       *Duration `toml:"send_timeout,omitempty"`

	// RateLimit, when set, overrides the global [rate_limit] policy for this
	// location (rate/burst/key). MaxConns is ignored here, since connection
	// caps are listener-global. A nil pointer inherits the global policy.
	RateLimit *RateLimitConfig `toml:"rate_limit"`

	// QuotaPolicy opts this location into a process-local named application
	// quota policy. Omission preserves legacy behavior.
	QuotaPolicy string `toml:"quota_policy,omitempty"`
	// QuotaOperation adds the named operation's shared and per-caller ceilings.
	QuotaOperation string `toml:"quota_operation,omitempty"`
	// AdmissionPolicy opts this location into an early attempt and in-flight
	// policy. Routes naming the same policy share its process-local state.
	AdmissionPolicy string `toml:"admission_policy,omitempty"`

	// Auth, when set, applies per-location access control (CIDR allow/deny,
	// HTTP Basic, JWT, forward-auth) as a modifier composed around the
	// location's action. A nil pointer leaves the location unauthenticated.
	Auth *AuthConfig `toml:"auth"`

	// WAF, when set, overrides the global [waf] policy for this location: the
	// pointer fully replaces the global policy (it is not merged). A nil pointer
	// inherits the global [waf] policy. It is enforced only in builds with the
	// "waf" tag.
	WAF *WAFConfig `toml:"waf"`

	// RequireClientCert rejects a request that arrives without a verified mTLS
	// client certificate with 403, even when the server's tls.client_auth mode
	// is "request" (which admits the connection at the handshake). It requires
	// the enclosing server block to enable tls.client_auth. The verified
	// identity is exposed to proxy headers as $ssl_client_* variables.
	RequireClientCert bool `toml:"require_client_cert"`

	// GRPCTranscode, when set, turns this location into a gRPC-JSON transcoder:
	// it accepts REST/JSON requests, maps them to a gRPC method (unary or, when
	// streaming is enabled, server/client/bidi streaming) via google.api.http
	// annotations, calls the gRPC backend, and returns the reply as JSON. It is
	// an action (mutually exclusive with root/proxy_pass/etc.) and requires a
	// build with the "grpc" tag.
	GRPCTranscode *GRPCTranscodeConfig `toml:"grpc_transcode"`

	// Plugins lists middleware plugin names applied to this location, composed
	// around the action (after any server-level plugins, outermost first). Each
	// name must appear in [plugins]. Requires the "wasmplugins" build tag.
	Plugins []string `toml:"plugins"`

	// Plugin names a handler plugin that serves this location as its action
	// (mutually exclusive with root/proxy_pass/etc.). The name must appear in
	// [plugins] with type = "handler". Requires the "wasmplugins" build tag.
	Plugin string `toml:"plugin"`
}

// SharingConfig declares the operator's intended sharing posture for a
// location ([servers.locations.sharing], ADR 0026 Decision 2, spec §4.5).
// It has no effect on routing, matching, enforcement, caching, or metrics;
// it is consumed by config.Lint, plan/preview findings, and projections.
type SharingConfig struct {
	// Mode is the declared sharing posture: "preview", "private_network",
	// "restricted", or "public". Required when [servers.locations.sharing] is present.
	Mode string `toml:"mode"`
	// AudienceLabel is an optional short printable UTF-8 description of the
	// intended audience (1..64 bytes, no control characters; never a user list).
	AudienceLabel *string `toml:"audience_label,omitempty"`
	// ExternalEnforcer names an external gate declared by the operator (1..64
	// bytes of printable UTF-8, no control characters, SD-12). Rendered only as
	// "declared by the operator, not verified by Jul".
	ExternalEnforcer *string `toml:"external_enforcer,omitempty"`
}

// AudienceLabelValue returns the configured audience_label or "".
func (s *SharingConfig) AudienceLabelValue() string {
	if s == nil || s.AudienceLabel == nil {
		return ""
	}
	return *s.AudienceLabel
}

// ExternalEnforcerValue returns the configured external_enforcer or "".
func (s *SharingConfig) ExternalEnforcerValue() string {
	if s == nil || s.ExternalEnforcer == nil {
		return ""
	}
	return *s.ExternalEnforcer
}

// GRPCTranscodeConfig configures gRPC<->REST/JSON transcoding for a location.
// The method routing table is built from google.api.http annotations carried in
// the service's protobuf descriptors, supplied either as a compiled
// FileDescriptorSet (DescriptorSet) or fetched from the backend via server
// reflection (UseReflection). Exactly one descriptor source must be set.
type GRPCTranscodeConfig struct {
	// Target is the gRPC backend: an upstream name or a concrete "host:port".
	Target string `toml:"target"`
	// DescriptorSet is the path to a protoc-generated FileDescriptorSet
	// (protoc --descriptor_set_out with --include_imports).
	DescriptorSet string `toml:"descriptor_set"`
	// UseReflection fetches descriptors from the backend via gRPC server
	// reflection instead of reading a DescriptorSet file.
	UseReflection bool `toml:"use_reflection"`
	// TLS dials the backend over TLS; otherwise plaintext HTTP/2 (h2c).
	TLS bool `toml:"tls"`
	// PreserveNames keeps original proto field names in JSON output instead of
	// the default lowerCamelCase.
	PreserveNames bool `toml:"preserve_proto_field_names"`
	// Streaming enables transcoding of streaming methods (server-streaming,
	// client-streaming, and bidirectional). When false, a request to a
	// streaming method returns 501 Not Implemented (unary methods are always
	// transcoded).
	Streaming bool `toml:"streaming"`
	// StreamMode selects the wire framing for streamed responses: "ndjson"
	// (newline-delimited JSON objects, the default) or "sse" (Server-Sent
	// Events). It has no effect on unary methods.
	StreamMode string `toml:"stream_mode"`
	// MaxMessageSize caps a single encoded message (a JSON request frame or a
	// gRPC reply). Zero applies the 4 MiB default; the maximum is 16 MiB.
	MaxMessageSize Size `toml:"max_message_size"`
	// UnaryMapping replaces one existing literal HTTP binding's RPC without
	// changing its path, request body mapping or descriptor set.
	UnaryMapping *GRPCUnaryMapping `toml:"unary_mapping"`
}

type GRPCUnaryMapping struct {
	// DescriptorSHA256 is the deterministic identity of the file-backed descriptors.
	DescriptorSHA256 string `toml:"descriptor_sha256"`
	// Method is the existing binding's exact HTTP verb.
	Method string `toml:"method"`
	// Path is the existing binding's literal HTTP path.
	Path string `toml:"path"`
	// FromRPC is the reviewed original fully qualified protobuf method name.
	FromRPC string `toml:"from_rpc"`
	// ToRPC is a compatible unary method name in the same descriptor set.
	ToRPC string `toml:"to_rpc"`
}

// RewriteConfig is a regex rewrite rule.
type RewriteConfig struct {
	Pattern     string `toml:"pattern"`
	Replacement string `toml:"replacement"`
	// Flag is one of "", "last", "break", "redirect", "permanent".
	Flag string `toml:"flag"`
}

// UpstreamConfig is a named pool of backend servers.
type UpstreamConfig struct {
	Name string `toml:"name"`
	// WebSocketUpstreamProtocol selects this pool's WebSocket handshake only.
	// Empty or "http1" keeps HTTP/1.1; "http3" requires HTTPS proxy consumers
	// and the http3 build tag. Ordinary HTTP keeps its existing transport.
	WebSocketUpstreamProtocol string `toml:"websocket_upstream_protocol,omitempty"`
	// Strategy is one of "round_robin", "weighted_round_robin", "least_conn",
	// "consistent_hash".
	Strategy string           `toml:"strategy"`
	Servers  []UpstreamServer `toml:"servers"`

	// Hash configures strategy = "consistent_hash": which request attribute is
	// the affinity key and what happens to a request that has none. It is
	// required by that strategy and rejected with any other.
	Hash *HashConfig `toml:"hash"`

	// MaxFails and FailTimeout are the circuit breaker's failure threshold and
	// open duration.
	//
	// Deprecated: use [upstreams.resilience] max_fails and fail_timeout, so the
	// block is the whole resilience surface rather than most of it. Same names,
	// same defaults, same meanings. This spelling stays valid and is scheduled
	// for removal in the next major; setting both is a validation error rather
	// than a silent precedence rule.
	MaxFails    int      `toml:"max_fails"`
	FailTimeout Duration `toml:"fail_timeout"`

	// HealthCheck, when set and enabled, runs active probes against each backend
	// so failures are detected (and recoveries observed) without waiting for live
	// traffic. nil leaves only passive health checking in effect.
	HealthCheck *HealthCheckConfig `toml:"health_check"`

	// Discovery, when set to a non-static type, resolves the pool's backend set
	// from an external source (DNS, Consul, Kubernetes) and refreshes it live
	// without a reload. nil (or type "static"/"") uses the static Servers list.
	// When discovery is enabled the Servers list is optional and acts only as a
	// seed/fallback until the first successful resolution.
	Discovery *DiscoveryConfig `toml:"discovery"`

	// FallbackUpstream names one exclusive static HTTP pool to use when this
	// discovery-owned HTTP primary has no eligible member. Empty disables
	// cross-pool fallback. Both pools use the route's transport scheme.
	FallbackUpstream string `toml:"fallback_upstream,omitempty"`

	// BackendTLS is the outbound TLS policy used when this pool is reached over
	// https (or TLS gRPC): trust roots, client certificate, verified name,
	// minimum version and explicit peer identities. It is the same block, with
	// the same meaning, as under [[servers.locations]].
	BackendTLS *BackendTLSConfig `toml:"backend_tls"`

	// Resilience is the pool's admission and overload policy. It is pool-scoped
	// because the state it governs has exactly one owner; setting any of its
	// fields in a location that targets a named upstream is a validation error
	// rather than a silent ignore.
	Resilience *ResilienceConfig `toml:"resilience"`
}

// Affinity key sources, fallbacks and algorithms for strategy = "consistent_hash"
// (ADR 0021). The sets are closed on purpose: an expression language would make
// the key unbounded and its privacy properties unknowable.
const (
	HashKeyClientIP = "client_ip"
	HashKeyHeader   = "header"
	HashKeyCookie   = "cookie"

	HashAlgorithmRendezvousV1 = "rendezvous_v1"
)

// HashConfig is the public [upstreams.hash] block.
type HashConfig struct {
	// Key is the affinity key source: "client_ip" (the canonical client
	// address), "header" or "cookie". Only "client_ip" applies to stream
	// routes.
	Key string `toml:"key"`
	// Name is the request header or cookie name. It is required for "header"
	// and "cookie" and rejected for "client_ip".
	Name string `toml:"name"`
	// Fallback is the strategy used for a request without a usable key
	// (absent, empty, oversized or unattributed): "round_robin" (default),
	// "weighted_round_robin" or "least_conn".
	Fallback string `toml:"fallback"`
	// Algorithm pins the key-to-backend mapping. "rendezvous_v1" (weighted
	// rendezvous hashing) is the only value and the default; a future mapping
	// would be a new value, never a silent change to this one.
	Algorithm string `toml:"algorithm"`
}

// ResilienceConfig is the public [upstreams.resilience] block: admission and
// overload control for one pool (ADR 0017).
//
// Every zero value means "behave exactly as Jul does today", so an upstream
// without this block is unchanged. The one field whose zero is not "unlimited"
// is MaxPendingRequests: an unbounded pending queue is the memory failure this
// block exists to prevent, so it is deliberately unrepresentable.
type ResilienceConfig struct {
	// MaxFails is how many consecutive failures take a backend out of rotation.
	// 0 means the default of 1.
	//
	// It is the circuit breaker's failure threshold, not a second mechanism
	// beside it: two spellings for one threshold, plus a precedence rule, would
	// buy an operator nothing and cost them a way to be wrong.
	MaxFails int `toml:"max_fails"`
	// FailTimeout is how long a backend stays out of rotation before it is
	// probed. 0 means the default of 10s.
	FailTimeout Duration `toml:"fail_timeout"`

	// MaxActiveRequests bounds admitted logical requests, streams and
	// connections for the pool. 0 is unlimited.
	MaxActiveRequests int `toml:"max_active_requests"`
	// MaxActivePerBackend bounds admitted logical requests per backend. It is
	// applied as a selection filter, never as a second queue, so it can neither
	// deadlock nor block one backend's traffic behind another's. 0 is unlimited.
	MaxActivePerBackend int `toml:"max_active_per_backend"`
	// MaxPendingRequests bounds the queue of requests waiting for a slot. 0
	// means no queue: reject immediately.
	MaxPendingRequests int `toml:"max_pending_requests"`
	// PendingTimeout bounds how long a request may wait for a slot. 0 leaves the
	// request context as the only bound.
	PendingTimeout Duration `toml:"pending_timeout"`
	// MaxConnectionsPerBackend bounds physical sockets to one backend host on
	// one transport. It is stateless — transports are built per location — so a
	// location may override it. 0 is unlimited.
	MaxConnectionsPerBackend int `toml:"max_connections_per_backend"`
	// RetryAttempts caps total attempts for one retryable request. 0 means try
	// every distinct backend once, which is what Jul does today.
	RetryAttempts int `toml:"retry_attempts"`
	// RetryDeadline bounds the whole retry sequence, attempts and backoff sleeps
	// alike. 0 leaves the request context as the only bound.
	RetryDeadline Duration `toml:"retry_deadline"`
	// RetryBackoffInitial is the first backoff interval, doubling per attempt
	// with full jitter. 0 means immediate failover, which is today's behaviour.
	RetryBackoffInitial Duration `toml:"retry_backoff_initial"`
	// RetryBackoffMax clamps the doubling. It requires retry_backoff_initial.
	RetryBackoffMax Duration `toml:"retry_backoff_max"`
	// RetryBudgetPercent bounds retries as a percentage of primary attempts over
	// a trailing window. 0 is unbudgeted. It owns a window, so unlike the other
	// retry controls it is pool-scoped and no location may override it.
	RetryBudgetPercent int `toml:"retry_budget_percent"`
	// RetryOn lists opt-in application outcome tokens eligible for bounded
	// retry ("http_500", "http_502", "http_503", "http_504", "http_429").
	// Omission or [] disables application-status retries.
	RetryOn []string `toml:"retry_on,omitempty"`
	// CircuitOn lists opt-in application outcome tokens counted against passive
	// backend circuit health ("http_500", "http_502", "http_503", "http_504",
	// "http_429"). Pool-scoped only; omission or [] disables application-status
	// circuit accounting.
	CircuitOn []string `toml:"circuit_on,omitempty"`

	// CircuitHalfOpenProbes bounds how many requests may test a recovering
	// backend at once. It defaults to 1; an explicit 0 means unbounded, which
	// is the pre-#294 behaviour: when a cooldown elapsed every concurrent
	// request saw the backend as available simultaneously and a backend that
	// had just come back took the full production load.
	//
	// It is a pointer because those two cases are different answers to the same
	// question and a plain int cannot tell them apart — an absent key would
	// read as 0 and silently restore the behaviour this setting exists to fix.
	//
	// Pool-scoped only. A per-location override would let two locations
	// disagree about how many probes one shared backend may take, and the
	// backend is what is recovering.
	CircuitHalfOpenProbes *int `toml:"circuit_half_open_probes"`
}

// LocationResilienceConfig is the public [servers.locations.resilience] block.
//
// It is a different, smaller type from ResilienceConfig on purpose. A control is
// location-overridable if and only if it owns no shared state, and the admission
// counters and the pending queue have exactly one owner — the pool. Encoding
// that in the type means a stateful key written under a location is rejected by
// strict decoding, instead of needing a validation rule that could drift from
// the scope rule it implements.
type LocationResilienceConfig struct {
	// MaxConnectionsPerBackend overrides the pool's socket bound for this
	// route's transport. 0 inherits the pool's value.
	MaxConnectionsPerBackend int `toml:"max_connections_per_backend"`
	// RetryAttempts overrides the pool's attempt cap for this route. 0 inherits.
	// It is the canonical spelling of the older proxy_retries; setting both is a
	// validation error.
	RetryAttempts int `toml:"retry_attempts"`
	// RetryDeadline overrides the pool's bound on the whole retry sequence.
	// 0 inherits.
	RetryDeadline Duration `toml:"retry_deadline"`
	// RetryBackoffInitial overrides the pool's first backoff interval.
	// 0 inherits.
	RetryBackoffInitial Duration `toml:"retry_backoff_initial"`
	// RetryBackoffMax overrides the pool's clamp on backoff growth. 0 inherits.
	RetryBackoffMax Duration `toml:"retry_backoff_max"`
	// RetryOn overrides the pool's application-status retry list for this
	// location. Omission inherits the pool's retry_on list; an explicit []
	// disables application-status retries for this location; a non-empty list
	// replaces the pool's list.
	RetryOn *[]string `toml:"retry_on"`
}

// Options converts the location block into the shape internal/resilience
// consumes for the stateless controls it owns.
func (r *LocationResilienceConfig) Options() resilience.Options {
	if r == nil {
		return resilience.Options{}
	}
	var retryOn []string
	if r.RetryOn != nil {
		retryOn = *r.RetryOn
	}
	return resilience.Options{
		MaxConnectionsPerBackend: r.MaxConnectionsPerBackend,
		RetryAttempts:            r.RetryAttempts,
		RetryDeadline:            r.RetryDeadline.Std(),
		RetryBackoffInitial:      r.RetryBackoffInitial.Std(),
		RetryBackoffMax:          r.RetryBackoffMax.Std(),
		RetryOn:                  retryOn,
	}
}

// Options converts the public block into the shape internal/resilience
// consumes, so that package never imports config.
func (r *ResilienceConfig) Options() resilience.Options {
	if r == nil {
		return resilience.Options{}
	}
	return resilience.Options{
		MaxActiveRequests:   r.MaxActiveRequests,
		MaxActivePerBackend: r.MaxActivePerBackend,
		MaxPendingRequests:  r.MaxPendingRequests,
		PendingTimeout:      r.PendingTimeout.Std(),

		MaxConnectionsPerBackend: r.MaxConnectionsPerBackend,

		RetryAttempts:       r.RetryAttempts,
		RetryDeadline:       r.RetryDeadline.Std(),
		RetryBackoffInitial: r.RetryBackoffInitial.Std(),
		RetryBackoffMax:     r.RetryBackoffMax.Std(),
		RetryBudgetPercent:  r.RetryBudgetPercent,
		RetryOn:             r.RetryOn,
		CircuitOn:           r.CircuitOn,
	}
}

// DefaultCircuitHalfOpenProbes is the bound applied when the key is absent.
const DefaultCircuitHalfOpenProbes = 1

// DefaultMaxFails and DefaultFailTimeout are the breaker's thresholds when
// neither spelling sets them.
const (
	DefaultMaxFails    = 3
	DefaultFailTimeout = 10 * time.Second
)

// HalfOpenProbes resolves the half-open probe bound, distinguishing an absent
// key (default) from an explicit 0 (unbounded).
func (r *ResilienceConfig) HalfOpenProbes() int {
	if r == nil || r.CircuitHalfOpenProbes == nil {
		return DefaultCircuitHalfOpenProbes
	}
	return *r.CircuitHalfOpenProbes
}

// CircuitMaxFails resolves the failure threshold from either spelling. The
// deprecated top-level key is only consulted when the block does not set it,
// and both being set is a validation error, so this can never silently pick a
// winner between two values an operator wrote.
func (u UpstreamConfig) CircuitMaxFails() int {
	if u.Resilience != nil && u.Resilience.MaxFails > 0 {
		return u.Resilience.MaxFails
	}
	if u.MaxFails > 0 {
		return u.MaxFails
	}
	return DefaultMaxFails
}

// CircuitFailTimeout resolves the open duration from either spelling.
func (u UpstreamConfig) CircuitFailTimeout() time.Duration {
	if u.Resilience != nil && u.Resilience.FailTimeout.Std() > 0 {
		return u.Resilience.FailTimeout.Std()
	}
	if d := u.FailTimeout.Std(); d > 0 {
		return d
	}
	return DefaultFailTimeout
}

// BackendTLSConfig is the outbound (backend) TLS policy. It is deliberately a
// different key from the inbound [servers.tls] block: `tls` already means
// *inbound* termination under [[servers]], so reusing it would give one key
// opposite directions in two places.
//
// The same block appears under [[upstreams]] and [[servers.locations]] and is
// resolved by internal/backendtls into one immutable policy shared by the HTTP
// proxy, native gRPC, transcoding and active health checks. Transports never
// read these fields directly.
type BackendTLSConfig struct {
	// CAFile is a PEM bundle of trust roots. It is consulted only when CAMode
	// selects it — never inferred from its presence.
	CAFile string `toml:"ca_file"`
	// CAMode is "system" (default), "system_and_file" or "file_only". It is an
	// explicit enum because inferring augment-versus-replace from the presence
	// of ca_file cannot be changed later without silently altering which
	// backends verify.
	CAMode string `toml:"ca_mode"`
	// ClientCert and ClientKey are the client certificate presented to the
	// backend (mutual TLS). Both are required together.
	ClientCert string `toml:"client_cert"`
	ClientKey  string `toml:"client_key"`
	// ServerName overrides the verified identity and the SNI value. It matters
	// for a discovery-backed pool: the selected address is a dial destination,
	// while the configured logical name stays the verified identity.
	ServerName string `toml:"server_name"`
	// MinVersion is "1.2" (default) or "1.3".
	MinVersion string `toml:"min_version"`
	// PeerIdentities are prefixed identities ("dns:name", "uri:spiffe://...")
	// matched against the backend certificate after standard verification.
	// They are ORed and are never matched by regex or substring.
	PeerIdentities []string `toml:"peer_identities"`
	// InsecureSkipVerify disables backend certificate verification. It is
	// accepted by validation so an emergency path exists, but `jul lint`
	// reports it as an error and it cannot be combined with peer_identities or
	// a non-system ca_mode.
	InsecureSkipVerify bool `toml:"insecure_skip_verify"`
}

// Options converts the public block into the resolver's input. It exists so
// internal/backendtls never imports this package.
func (c *BackendTLSConfig) Options() backendtls.Options {
	if c == nil {
		return backendtls.Options{}
	}
	return backendtls.Options{
		CAFile:             c.CAFile,
		CAMode:             c.CAMode,
		ClientCert:         c.ClientCert,
		ClientKey:          c.ClientKey,
		ServerName:         c.ServerName,
		MinVersion:         c.MinVersion,
		PeerIdentities:     c.PeerIdentities,
		InsecureSkipVerify: c.InsecureSkipVerify,
	}
}

// DiscoveryConfig configures dynamic backend discovery for an upstream pool. A
// per-pool refresher goroutine polls the selected source on an interval and
// applies changes via the pool's state-preserving UpdateBackends, so backends
// come and go without a restart while passive/active health and load balancing
// continue to apply.
type DiscoveryConfig struct {
	// Type selects the resolver: "dns" (A/AAAA records), "dns_srv" (SRV
	// records), "consul", or "kubernetes". "static" (or empty) disables
	// discovery and uses the upstream's Servers list. The "consul" and
	// "kubernetes" providers require builds with the matching build tag.
	Type string `toml:"type"`
	// Target is the resolver query. For "dns" it is "host:port" (the port is
	// applied to every resolved address, since A/AAAA records carry no port).
	// For "dns_srv" it is the SRV name (e.g. "_grpc._tcp.svc.example.com"),
	// which carries port and weight. Unused for consul/kubernetes.
	Target string `toml:"target"`
	// Refresh is the polling interval (default 30s).
	Refresh Duration `toml:"refresh"`
	// Consul holds Consul-specific settings (Type "consul").
	Consul *ConsulDiscovery `toml:"consul"`
	// Kubernetes holds Kubernetes-specific settings (Type "kubernetes").
	Kubernetes *KubernetesDiscovery `toml:"kubernetes"`
}

// ConsulDiscovery configures discovery from a Consul service catalog (queried
// over Consul's HTTP API; no Consul client library is linked in).
type ConsulDiscovery struct {
	// Address is the Consul HTTP API base URL (default "http://127.0.0.1:8500").
	Address string `toml:"address"`
	// Service is the Consul service name to resolve (required).
	Service string `toml:"service"`
	// Tag, when set, restricts results to instances carrying this tag.
	Tag string `toml:"tag"`
	// Datacenter, when set, queries a specific datacenter.
	Datacenter string `toml:"datacenter"`
	// Token is an optional ACL token sent as X-Consul-Token.
	Token string `toml:"token"`
	// TLS configures the trust used to authenticate the Consul agent when
	// Address is https. It is the same block as [upstreams.backend_tls]: a
	// control-plane peer is authenticated by the same proof as a data-plane one
	// (ADR 0016 §14), and one normalized type keeps them from drifting apart.
	// Without it an https address verifies against the platform roots.
	TLS *BackendTLSConfig `toml:"tls"`
	// PassingOnly restricts results to instances whose health checks are passing
	// (default true).
	PassingOnly *bool `toml:"passing_only"`
}

// KubernetesDiscovery configures discovery from Kubernetes EndpointSlices
// (queried over the API server's REST API; client-go is not linked in). In a
// pod the API server URL and service-account credentials are read from the
// standard in-cluster locations; the fields below override them when running
// outside a cluster.
type KubernetesDiscovery struct {
	// Namespace of the target Service (required).
	Namespace string `toml:"namespace"`
	// Service is the Kubernetes Service name whose endpoints are resolved
	// (required).
	Service string `toml:"service"`
	// Port selects the endpoint port by name or number. When empty the first
	// port of each EndpointSlice is used, or a single unambiguous TCP port
	// is required when AuthoritativeEmpty is enabled.
	Port string `toml:"port"`
	// AuthoritativeEmpty withdraws serving membership and any configured seed
	// when a complete, validated Kubernetes snapshot has no ready targets.
	// Failed snapshots retain the last installed membership. Default false.
	AuthoritativeEmpty bool `toml:"authoritative_empty"`
	// APIServer overrides the API server base URL (default from the in-cluster
	// KUBERNETES_SERVICE_HOST/PORT environment).
	APIServer string `toml:"api_server"`
	// Token overrides the bearer token (default: the mounted service-account
	// token).
	Token string `toml:"token"`
	// CAFile overrides the API server CA bundle (default: the mounted
	// service-account CA). Set InsecureSkipTLSVerify only for local testing.
	CAFile string `toml:"ca_file"`
	// InsecureSkipTLSVerify disables API server certificate verification. For
	// local/testing use only.
	InsecureSkipTLSVerify bool `toml:"insecure_skip_tls_verify"`
}

// HealthCheckConfig configures active health checking for an upstream pool.
// Probes run on a per-pool goroutine started when the pool is built and stopped
// on reload/shutdown. A backend is taken out of rotation after
// UnhealthyThreshold consecutive failed probes and returned after
// HealthyThreshold consecutive successful probes; this active signal combines
// with passive (live-traffic) health.
type HealthCheckConfig struct {
	Enabled bool `toml:"enabled"`
	// Type is the probe protocol: "http" (default), "tcp", or "grpc". "grpc"
	// issues a standard grpc.health.v1.Health/Check RPC and requires a build
	// with the "grpc" tag.
	Type string `toml:"type"`
	// Path is the request path for HTTP probes (required for type "http").
	Path string `toml:"path"`
	// Host overrides HTTP Host or gRPC :authority. It never changes the dial
	// target or backend_tls server_name. Unset uses the backend authority.
	Host string `toml:"host"`
	// Headers sets HTTP-only probe headers. Values support secret references;
	// at most 32 entries, 128-byte names and 4096-byte values (16 KiB total).
	// Host, Content-Length and hop-by-hop headers are forbidden.
	Headers map[string]string `toml:"headers"`
	// Interval is the delay between probe rounds (default 5s).
	Interval Duration `toml:"interval"`
	// Timeout bounds a single probe (default 2s); must be less than Interval.
	Timeout Duration `toml:"timeout"`
	// HealthyThreshold is the number of consecutive successes to mark a backend
	// healthy again (default 2).
	HealthyThreshold int `toml:"healthy_threshold"`
	// UnhealthyThreshold is the number of consecutive failures to take a backend
	// out of rotation (default 3).
	UnhealthyThreshold int `toml:"unhealthy_threshold"`
	// ExpectStatus lists acceptable HTTP status codes for a passing probe
	// (default [200]). Ignored for tcp/grpc probes.
	ExpectStatus []int `toml:"expect_status"`
	// ExpectBody, when set, requires the HTTP probe response body to contain this
	// substring. Ignored for tcp/grpc probes.
	ExpectBody string `toml:"expect_body"`
	// Service is the grpc.health.v1.HealthCheckRequest service name sent by a
	// "grpc" probe. Empty means whole-server health. Required for type "grpc";
	// ignored for http/tcp probes.
	Service string `toml:"service"`
}

// UpstreamServer is one backend in a pool. It accepts either a bare address
// string ("127.0.0.1:3000") via UnmarshalTOML or a table with weight.
type UpstreamServer struct {
	Address string `toml:"address"`
	Weight  int    `toml:"weight"`
	// Maintenance withdraws the member from new selections while its admitted
	// exchanges finish. It is operator intent, independent of health.
	Maintenance bool `toml:"maintenance"`
	// Backup makes the member a standby: it is selected only when no primary
	// (non-backup) member is eligible.
	Backup bool `toml:"backup"`
}

// TLSConfig configures TLS for a server block.
type TLSConfig struct {
	Enabled bool   `toml:"enabled"`
	Cert    string `toml:"cert"`
	Key     string `toml:"key"`
	// MinVersion is one of "1.2" or "1.3".
	MinVersion string `toml:"min_version"`
	// ACME, when enabled, obtains and renews certificates automatically from an
	// ACME certificate authority (e.g. Let's Encrypt) instead of loading a
	// static cert/key. It is mutually exclusive with cert/key in the same block.
	ACME *ACMEConfig `toml:"acme"`
	// ClientAuth, when set to a mode other than "none", enables mutual TLS:
	// client certificates are requested and verified against a CA bundle, and
	// the verified identity is exposed to proxy headers as $ssl_client_*
	// variables. A nil pointer (or "none" mode) leaves client authentication
	// off. Client-auth settings are applied when the listener binds, so changes
	// take effect on restart rather than hot reload.
	ClientAuth *ClientAuthConfig `toml:"client_auth"`
}

// ClientAuthConfig configures mutual TLS (client-certificate authentication)
// for a server block.
type ClientAuthConfig struct {
	// Mode selects enforcement at the TLS handshake:
	//   "none"    — off (the default).
	//   "request" — request a client certificate and verify it against ca_file
	//               if one is presented, but still admit connections without a
	//               certificate. Pair with a per-location require_client_cert to
	//               require certificates only on specific locations.
	//   "require" — reject the handshake unless the client presents a
	//               certificate that verifies against ca_file.
	Mode string `toml:"mode"`
	// CAFile is the PEM bundle of certificate authorities that client
	// certificates are verified against. Required unless Mode is "none".
	CAFile string `toml:"ca_file"`
	// VerifySAN, when non-empty, is an allow-list of subject alternative names
	// (DNS name, URI, email, or IP). A client certificate is rejected unless at
	// least one of its SANs matches an entry.
	VerifySAN []string `toml:"verify_san"`
	// CRLFile, when set, is a PEM- or DER-encoded certificate revocation list.
	// A client certificate whose serial number appears in it is rejected. The
	// CRL's signature is verified against ca_file.
	CRLFile string `toml:"crl_file"`
	// ForwardCertificate conveys the verified client certificate to backends
	// with the RFC 9440 Client-Cert header: "none" (default), "leaf", or
	// "chain" (which adds Client-Cert-Chain). Those headers are stripped from
	// every inbound request regardless of this setting, so a client can never
	// assert one; this only controls whether Jul emits its own.
	ForwardCertificate string `toml:"forward_certificate"`
}

// Active reports whether client-certificate authentication is enabled (a
// non-nil config with a mode other than "" or "none"). It is nil-safe and
// trims whitespace, matching validateClientAuth's and clientAuthMode's own
// trimming so a stray space in mode can never disagree with validation about
// whether client_auth is active.
func (c *ClientAuthConfig) Active() bool {
	if c == nil {
		return false
	}
	mode := strings.TrimSpace(c.Mode)
	return mode != "" && mode != "none"
}

// ACMEConfig configures automatic certificate management via the ACME protocol.
// The feature is compiled only into builds with the "acme" build tag.
type ACMEConfig struct {
	Enabled bool `toml:"enabled"`
	// Email is the ACME account contact address (required when enabled).
	Email string `toml:"email"`
	// CA selects the directory: "letsencrypt", "letsencrypt-staging", or a
	// full ACME directory URL. Defaults to "letsencrypt-staging" so accidental
	// production rate-limit consumption is avoided until explicitly opted in.
	CA string `toml:"ca"`
	// Domains is the allow-list of hostnames to obtain certificates for.
	// Defaults to the server block's server_names.
	Domains []string `toml:"domains"`
	// Challenge selects "http-01" (default), "tls-alpn-01", or "dns-01".
	Challenge string `toml:"challenge"`
	// DNSProvider must be "rfc2136" for DNS-01 and empty for other challenges.
	DNSProvider string `toml:"dns_provider"`
	// RFC2136 configures the authenticated dynamic DNS update endpoint.
	RFC2136 *RFC2136Config `toml:"rfc2136,omitempty"`
	// CacheDir is where issued certificates and account keys are stored.
	// Defaults to "./jul-data/certs".
	CacheDir string `toml:"cache_dir"`
	// OCSPStapling enables OCSP stapling for ACME-issued certificates so clients
	// can verify revocation without a separate round-trip. It defaults to true;
	// set it to false to disable. Stapling degrades gracefully — a failed OCSP
	// fetch serves the certificate unstapled rather than breaking the handshake.
	OCSPStapling *bool `toml:"ocsp_stapling"`
}

// MaxRFC2136Observers bounds the number of CA-facing DNS propagation checks.
const MaxRFC2136Observers = 8

// RFC2136Config configures DNS-01 updates and authoritative observation.
type RFC2136Config struct {
	// Server is the authoritative DNS update endpoint, as host:port.
	Server string `toml:"server"`
	// Observers are CA-facing authoritative DNS endpoints, each as host:port.
	Observers []string `toml:"observers"`
	// CNAMEDelegations maps challenge owners to one-hop targets and their authoritative observers.
	CNAMEDelegations map[string]RFC2136CNAMEDelegation `toml:"cname_delegations,omitempty"`
	// Zone is the DNS zone containing the ACME challenge records.
	Zone string `toml:"zone"`
	// TSIGKeyName identifies the TSIG key authorized to update the zone.
	TSIGKeyName string `toml:"tsig_key_name"`
	// TSIGSecret is a single environment or file reference to the base64 TSIG key.
	TSIGSecret string `toml:"tsig_secret"`
	// PropagationTimeout bounds polling after the first authoritative DNS observation.
	PropagationTimeout Duration `toml:"propagation_timeout"`
	// PollInterval controls how often the authoritative server is queried.
	PollInterval Duration `toml:"poll_interval"`

	// secretResolved records that TSIGSecret came from a validated reference,
	// not from a literal in the operator's configuration.
	secretResolved bool
}

// RFC2136CNAMEDelegation describes one explicit challenge alias.
type RFC2136CNAMEDelegation struct {
	// Target is the exact one-hop TXT owner inside the update zone.
	Target string `toml:"target"`
	// Observers are authoritative DNS endpoints for this challenge alias.
	Observers []string `toml:"observers"`
}

// OCSPStaplingEnabled reports whether OCSP stapling should be active. It is on
// by default (a nil receiver or unset pointer), matching applyACMEDefaults,
// which materializes the pointer for an enabled block.
func (a *ACMEConfig) OCSPStaplingEnabled() bool {
	return a == nil || a.OCSPStapling == nil || *a.OCSPStapling
}

// HTTP3Config enables HTTP/3 over QUIC on a server block's listen address. The
// HTTP/3 listener runs on UDP at the same address as the TCP (HTTP/1.1 + HTTP/2)
// listener, shares its TLS certificates (including ACME), and is advertised to
// clients with an Alt-Svc response header so they upgrade on a later request.
// HTTP/3 requires TLS, so it may only be enabled on a TLS-enabled server block.
// The feature is compiled only into builds with the "http3" build tag; other
// builds reject an enabled block at startup with a clear error.
type HTTP3Config struct {
	Enabled bool `toml:"enabled"`
	// AltSvcMaxAge is the Alt-Svc advertisement lifetime in seconds (the "ma"
	// field), i.e. how long a client may keep using HTTP/3 before re-checking.
	// Defaults to 86400 (24h).
	AltSvcMaxAge int `toml:"alt_svc_max_age"`
}

// CompressionConfig configures negotiated response compression. The compression
// middleware selects the best encoder from the request's Accept-Encoding header.
// gzip is always available; brotli ("br") and zstd require their build tags and
// are reported as "not compiled in this build" at startup otherwise.
//
// Enabled semantics (auto-detect):
//   - nil (key absent): enabled when any other setting is non-zero; an empty
//     [compression] block or an absent block resolves to disabled.
//   - explicit true: always enabled regardless of other settings.
//   - explicit false: always disabled regardless of other settings.
//
// After config.Parse Enabled is always non-nil; callers should prefer
// IsEnabled() over dereferencing the pointer directly.
type CompressionConfig struct {
	Enabled *bool `toml:"enabled"`
	// Encoders lists allowed content codings in server-preference order, each
	// one of "gzip", "br", or "zstd". Defaults to ["gzip"] when enabled.
	Encoders []string `toml:"encoders"`
	// Level is the encoder compression level; 0 selects each encoder's default.
	// Values outside the public 0..11 contract are rejected during validation;
	// individual encoders may still defensively clamp internally.
	Level int `toml:"level"`
	// MinSize is the smallest response body that is compressed. Default 1k.
	MinSize Size `toml:"min_size"`
	// Types is the MIME allow-list matched against the response Content-Type.
	// A "type/*" entry matches a whole family. Defaults to a set covering text,
	// JSON, JavaScript, XML, SVG, and WASM.
	Types []string `toml:"types"`
	// Precompressed serves sidecar .gz/.br files for static responses when the
	// matching encoding is acceptable, avoiding on-the-fly recompression.
	Precompressed bool `toml:"precompressed"`
}

// IsEnabled reports whether compression is active. It honours explicit true/false
// values and returns false for a nil pointer (the zero value before Parse).
// Prefer this over dereferencing Enabled directly.
func (c CompressionConfig) IsEnabled() bool { return c.Enabled != nil && *c.Enabled }

// Bool returns a pointer to b. It is a convenience helper for constructing
// *bool config fields in struct literals and tests.
func Bool(b bool) *bool { return &b }

// String returns a pointer to s. It is a convenience helper for constructing
// *string config fields in struct literals and tests.
func String(s string) *string { return &s }

// Int returns a pointer to i, for the config fields where an absent key and an
// explicit zero are different answers.
func Int(i int) *int { return &i }

// DurationPtr returns a pointer to d, for config fields where an absent key
// (inherit/none) and an explicit zero ("0s") are different answers.
func DurationPtr(d Duration) *Duration { return &d }

// Bounds for [servers.locations.cache_policy] request-cookie bypass controls.
const (
	MaxBypassCookies         = 32
	MaxBypassCookieNameBytes = 128
)

// LocationCachePolicy configures route-scoped response-cache freshness
// overrides, conservative freshness caps, and literal request-cookie bypass
// controls ([servers.locations.cache_policy], #623 / CACHE-OPS-03).
type LocationCachePolicy struct {
	// DefaultTTL overrides [cache].default_ttl for this route when origin
	// freshness (CDN-Cache-Control / Cache-Control s-maxage or max-age, or
	// Expires) is absent; omitted inherits [cache].default_ttl and explicit
	// "0s" disables gateway fallback freshness on this route.
	DefaultTTL *Duration `toml:"default_ttl,omitempty"`
	// MaxTTL caps the computed freshness lifetime (from origin directives or
	// gateway default_ttl) on this route; omitted applies no route cap and
	// explicit "0s" caps fresh lifetime to zero.
	MaxTTL *Duration `toml:"max_ttl,omitempty"`
	// StaleWhileRevalidate overrides [cache].stale_while_revalidate for this
	// route when the origin response omits stale-while-revalidate; omitted
	// inherits [cache].stale_while_revalidate and explicit "0s" disables
	// gateway fallback stale-while-revalidate on this route.
	StaleWhileRevalidate *Duration `toml:"stale_while_revalidate,omitempty"`
	// StaleIfError overrides [cache].stale_if_error for this route when the
	// origin response omits stale-if-error; omitted inherits
	// [cache].stale_if_error and explicit "0s" disables gateway fallback
	// stale-if-error on this route.
	StaleIfError *Duration `toml:"stale_if_error,omitempty"`
	// BypassCookies lists literal request cookie names (1..32 names, each a
	// 1..128-byte HTTP token matched case-insensitively) that cause a request
	// to bypass both cache lookup and cache storage.
	BypassCookies []string `toml:"bypass_cookies,omitempty"`
	// BypassAnyCookie causes any request carrying a Cookie header to bypass
	// both cache lookup and cache storage; cannot be combined with
	// bypass_cookies.
	BypassAnyCookie bool `toml:"bypass_any_cookie,omitempty"`
	// ReloadPolicy overrides [cache].reload_policy ("retain" or "invalidate")
	// for this route when its target, action, upstream, or route definition
	// changes across a reload or restart (#624 / CACHE-OPS-04). Omitted
	// inherits [cache].reload_policy.
	ReloadPolicy string `toml:"reload_policy,omitempty"`
}

// RateLimitConfig configures request rate limiting (token bucket) plus a
// per-listener concurrent-connection cap. It applies globally and can be
// overridden per location (rate/burst/key only). Disabled by default.
type RateLimitConfig struct {
	Enabled bool `toml:"enabled"`
	// Key selects the bucket identity: "ip" (client address, the default),
	// "header:<Name>" (a request header value), or "jwt:<claim>" (a validated
	// JWT claim once auth is configured). Untrusted X-Forwarded-For is never
	// used implicitly; key on a header only behind a trusted proxy.
	Key string `toml:"key"`
	// Rate is the sustained requests/second allowed per key.
	Rate int `toml:"rate"`
	// Burst is the maximum momentary burst above Rate. Defaults to Rate.
	Burst int `toml:"burst"`
	// MaxConns caps concurrent connections per listener (0 = unlimited). Only
	// meaningful at global scope; ignored on a per-location override.
	MaxConns int `toml:"max_conns"`
}

// DownloadPacingAvailable indicates that the shared body-byte budget can be enabled.
const DownloadPacingAvailable = true

// DownloadPacingConfig describes a shared, process-wide response-body budget.
// The policy is disabled by default.
type DownloadPacingConfig struct {
	// Enabled requests node-wide download pacing.
	Enabled bool `toml:"enabled"`
	// RateBytesPerSecond is the sustained aggregate body-byte rate.
	RateBytesPerSecond int64 `toml:"rate_bytes_per_second"`
	// BurstBytes is the aggregate bucket capacity in body bytes.
	BurstBytes int64 `toml:"burst_bytes"`
	// Subpools declares named child budgets for routes that opt in.
	Subpools map[string]PacingSubpoolConfig `toml:"subpools,omitempty"`
	// LendUnusedCapacity configures lending of unused child capacity in this direction.
	LendUnusedCapacity bool `toml:"lend_unused_capacity,omitempty"`
}

// UploadPacingConfig describes a shared, process-wide request-body budget.
// The policy is disabled by default. Omitted timeouts use finite defaults.
type UploadPacingConfig struct {
	// Enabled requests node-wide upload pacing.
	Enabled bool `toml:"enabled"`
	// RateBytesPerSecond is the sustained aggregate request-body byte rate.
	RateBytesPerSecond int64 `toml:"rate_bytes_per_second"`
	// BurstBytes is the aggregate bucket capacity in request-body bytes.
	BurstBytes int64 `toml:"burst_bytes"`
	// Subpools declares named child budgets for routes that opt in.
	Subpools map[string]PacingSubpoolConfig `toml:"subpools,omitempty"`
	// LendUnusedCapacity configures lending of unused child capacity in this direction.
	LendUnusedCapacity bool `toml:"lend_unused_capacity,omitempty"`
	// AdmissionTimeout bounds the initial budget wait before any body read,
	// automatic 100 Continue, or upstream payload forwarding.
	AdmissionTimeout Duration `toml:"admission_timeout,omitempty"`
	// ReadStallTimeout bounds each wait for client bytes while a grant is held.
	// Token waits are excluded.
	ReadStallTimeout Duration `toml:"read_stall_timeout,omitempty"`
	// MaxUploadDuration bounds the whole paced upload, including token waits,
	// body reads and stalled upstream forwarding.
	MaxUploadDuration Duration `toml:"max_upload_duration,omitempty"`
}

// PacingSubpoolConfig describes a named child budget under a directional pacing
// policy.
type PacingSubpoolConfig struct {
	RateBytesPerSecond         int64 `toml:"rate_bytes_per_second"`
	BurstBytes                 int64 `toml:"burst_bytes"`
	ReservedRateBytesPerSecond int64 `toml:"reserved_rate_bytes_per_second,omitempty"`
}

// Upload pacing timeout defaults and limits.
const (
	DefaultUploadAdmissionTimeout  = 250 * time.Millisecond
	MaxUploadAdmissionTimeout      = 5 * time.Second
	DefaultUploadReadStallTimeout  = 60 * time.Second
	MaxUploadReadStallTimeout      = time.Hour
	DefaultUploadMaxUploadDuration = time.Hour
	MaxUploadMaxUploadDuration     = 7 * 24 * time.Hour
)

// EffectiveAdmissionTimeout returns the configured or default admission wait.
func (c *UploadPacingConfig) EffectiveAdmissionTimeout() time.Duration {
	if c == nil || c.AdmissionTimeout == 0 {
		return DefaultUploadAdmissionTimeout
	}
	return c.AdmissionTimeout.Std()
}

// EffectiveReadStallTimeout returns the configured or default read-stall bound.
func (c *UploadPacingConfig) EffectiveReadStallTimeout() time.Duration {
	if c == nil || c.ReadStallTimeout == 0 {
		return DefaultUploadReadStallTimeout
	}
	return c.ReadStallTimeout.Std()
}

// RouteAdmissionTimeout returns loc's override or the effective global value.
func (c *UploadPacingConfig) RouteAdmissionTimeout(loc LocationConfig) time.Duration {
	if loc.UploadAdmissionTimeout > 0 {
		return loc.UploadAdmissionTimeout.Std()
	}
	return c.EffectiveAdmissionTimeout()
}

// RouteReadStallTimeout returns loc's override or the effective global value.
func (c *UploadPacingConfig) RouteReadStallTimeout(loc LocationConfig) time.Duration {
	if loc.UploadReadStallTimeout > 0 {
		return loc.UploadReadStallTimeout.Std()
	}
	return c.EffectiveReadStallTimeout()
}

// RouteMaxUploadDuration returns loc's override or the effective global value.
func (c *UploadPacingConfig) RouteMaxUploadDuration(loc LocationConfig) time.Duration {
	if loc.UploadMaxDuration > 0 {
		return loc.UploadMaxDuration.Std()
	}
	return c.EffectiveMaxUploadDuration()
}

// EffectiveMaxUploadDuration returns the configured or default absolute bound.
func (c *UploadPacingConfig) EffectiveMaxUploadDuration() time.Duration {
	if c == nil || c.MaxUploadDuration == 0 {
		return DefaultUploadMaxUploadDuration
	}
	return c.MaxUploadDuration.Std()
}

// QuotaPolicyConfig defines one fixed process-local request budget. Class
// shared allocations reserve capacity from the application ceiling. Operation
// limits are additional ceilings and do not reserve extra capacity.
type QuotaPolicyConfig struct {
	// Mode is "enforce" (reject over-budget requests) or "observe" (measure
	// counterfactual denials while allowing requests).
	Mode string `toml:"mode"`
	// Rate is the aggregate sustained request rate across attached routes.
	Rate int `toml:"rate"`
	// Burst is the aggregate token capacity across attached routes.
	Burst int `toml:"burst"`
	// MaxCallers bounds each per-class and per-operation caller store. Depleted
	// state for removed scopes is retained until every bucket refills; the
	// process rejects a candidate update rather than exceeding its bounded
	// state registry.
	MaxCallers int `toml:"max_callers"`
	// Classes reserves the application ceiling among fixed traffic classes.
	Classes map[string]QuotaClassConfig `toml:"classes"`
	// Pools maps attributed canonical client-address prefixes to non-public,
	// non-identity-reserved classes.
	Pools map[string]QuotaPoolConfig `toml:"pools,omitempty"`
	// Operations adds named shared and per-caller ceilings to attached routes.
	Operations map[string]QuotaOperationConfig `toml:"operations,omitempty"`
}

// QuotaClassConfig defines one named traffic class. The public class is the
// fallback and cannot be selected by an identity or CIDR mapping. A class with
// principal mappings is identity-reserved and cannot be selected by CIDR.
type QuotaClassConfig struct {
	// Shared is the class-wide sustained rate and burst allocation.
	Shared QuotaLimitConfig `toml:"shared"`
	// PerCaller is the sustained rate and burst for one authenticated principal
	// or canonical client address in this class.
	PerCaller QuotaLimitConfig `toml:"per_caller"`
	// Principals maps exact verified identities to this class.
	Principals []QuotaPrincipalMatch `toml:"principals,omitempty"`
}

// QuotaLimitConfig is a sustained request rate and burst.
type QuotaLimitConfig struct {
	// Rate is the sustained number of requests allowed per second.
	Rate int `toml:"rate"`
	// Burst is the maximum accumulated request-token count.
	Burst int `toml:"burst"`
}

// QuotaPoolConfig maps attributed canonical client addresses in CIDRs to a
// non-public class without principal mappings. Among overlapping pools, the
// longest prefix wins.
type QuotaPoolConfig struct {
	// Class is the non-public class assigned to matching addresses.
	Class string `toml:"class"`
	// CIDRs are canonical IPv4 or IPv6 prefixes; longest prefix wins.
	CIDRs []string `toml:"cidrs"`
}

// QuotaPrincipalMatch authorizes one exact, independently verified principal
// for a class. JWT matches require both issuer and subject.
type QuotaPrincipalMatch struct {
	// Method is "basic", "jwt", or "forward".
	Method string `toml:"method"`
	// Domain scopes a principal authority independently of its display realm.
	Domain string `toml:"domain"`
	// Issuer distinguishes JWT subjects from different trusted issuers.
	Issuer string `toml:"issuer,omitempty"`
	// Subject is the exact verified account or service identifier.
	Subject string `toml:"subject"`
}

// QuotaOperationConfig adds a shared and per-caller ceiling for a named
// operation. It is charged atomically with the enclosing policy and class.
type QuotaOperationConfig struct {
	// Shared is the operation-wide sustained rate and burst.
	Shared QuotaLimitConfig `toml:"shared"`
	// PerCaller is the operation's additional per-caller ceiling.
	PerCaller QuotaLimitConfig `toml:"per_caller"`
	// MaxInFlight is an optional hard cap on concurrent requests admitted to
	// this operation. Zero leaves concurrency to the upstream/app controls.
	MaxInFlight int `toml:"max_in_flight,omitempty"`
	// MaxInFlightPerCaller optionally bounds concurrent operation work for one
	// verified principal or canonical client address. It requires MaxInFlight.
	MaxInFlightPerCaller int `toml:"max_in_flight_per_caller,omitempty"`
}

// AdmissionPolicyConfig defines early attempt limits and reserved in-flight
// capacity shared by every route that attaches the policy.
type AdmissionPolicyConfig struct {
	// MaxCallers bounds each class's early-attempt caller store.
	MaxCallers int `toml:"max_callers"`
	// Classes allocates independent attempt budgets and hard active slots.
	Classes map[string]AdmissionClassConfig `toml:"classes"`
	// Certificates maps exact lowercase SHA-256 certificate fingerprints to
	// explicitly authorized non-public classes.
	Certificates []AdmissionCertificateMatch `toml:"certificates,omitempty"`
}

// AdmissionClassConfig defines one early-attempt and in-flight allocation.
type AdmissionClassConfig struct {
	// Attempts is the shared sustained attempt rate and burst for this class.
	Attempts QuotaLimitConfig `toml:"attempts"`
	// PerCallerAttempts optionally limits attempts by canonical address or
	// verified certificate fingerprint.
	PerCallerAttempts *QuotaLimitConfig `toml:"per_caller_attempts,omitempty"`
	// MaxActive is the hard in-flight slot allocation reserved for this class.
	MaxActive int `toml:"max_active"`
	// MaxActivePerCaller optionally limits a single address or certificate
	// identity's simultaneous requests.
	MaxActivePerCaller int `toml:"max_active_per_caller,omitempty"`
}

// AdmissionCertificateMatch authorizes one exact verified client certificate
// fingerprint for an admission class.
type AdmissionCertificateMatch struct {
	// SHA256 is the lowercase hexadecimal SHA-256 fingerprint of the leaf DER.
	SHA256 string `toml:"sha256"`
	// Class is the non-public class selected for this verified certificate.
	Class string `toml:"class"`
}

// AuthConfig configures per-location access control. The configured methods are
// applied in a fixed order: CIDR allow/deny first (a network-level gate), then
// exactly one credential method (Basic, JWT, or forward-auth) if set. Auth is a
// modifier, not an action, so it composes with any location action. All fields
// are optional; an empty block authorizes every request.
type AuthConfig struct {
	// Allow and Deny are CIDR allow/deny lists evaluated before any credential
	// check. Deny wins over Allow. When Allow is non-empty, a client outside
	// every Allow range is rejected; Deny rejects matching clients outright.
	Allow []string `toml:"allow"`
	Deny  []string `toml:"deny"`

	// Basic enables HTTP Basic authentication against an htpasswd file.
	Basic *BasicAuthConfig `toml:"basic"`
	// JWT enables bearer-token validation against a JWKS endpoint.
	JWT *JWTAuthConfig `toml:"jwt"`
	// ForwardAuth delegates the decision to an external HTTP endpoint.
	ForwardAuth *ForwardAuthConfig `toml:"forward_auth"`
	// QuotaPrincipal opts a verified credential method into publishing a
	// bounded principal for explicit quota authorization. It grants no class.
	QuotaPrincipal *AuthQuotaPrincipalConfig `toml:"quota_principal,omitempty"`
}

// AuthQuotaPrincipalConfig binds an authenticated method to an explicit
// authority domain. Forward-auth identity is read only from ResponseHeader on
// the successful auth-service response.
type AuthQuotaPrincipalConfig struct {
	// Domain identifies the independently configured authentication authority.
	Domain string `toml:"domain"`
	// ResponseHeader selects the identity field in an allowed forward-auth
	// response; it is ignored for Basic and JWT.
	ResponseHeader string `toml:"response_header,omitempty"`
}

// BasicAuthConfig configures HTTP Basic authentication. Passwords are checked
// against an htpasswd file (bcrypt entries).
type BasicAuthConfig struct {
	// File is the path to an htpasswd file with bcrypt-hashed passwords.
	File string `toml:"file"`
	// Realm is the authentication realm presented in the challenge. Defaults to
	// "Restricted".
	Realm string `toml:"realm"`
}

// JWTAuthConfig configures JWT bearer-token validation. Signing keys are fetched
// from a JWKS endpoint and cached with periodic refresh.
type JWTAuthConfig struct {
	// JWKSURL is the JSON Web Key Set endpoint serving the issuer's public keys.
	JWKSURL string `toml:"jwks_url"`
	// Issuer, when set, must equal the token's "iss" claim.
	Issuer string `toml:"issuer"`
	// Audience, when set, must be present in the token's "aud" claim.
	Audience string `toml:"audience"`
	// Algorithms is the allow-list of accepted signing algorithms. It defaults
	// to the asymmetric set (RS256/384/512, ES256/384/512, PS256/384/512); the
	// insecure "none" algorithm is always rejected. Pinning algorithms prevents
	// algorithm-confusion attacks.
	Algorithms []string `toml:"algorithms"`
	// Timeout bounds one JWKS fetch. 0 keeps the 10s default this was hardcoded
	// to before it was configurable.
	Timeout Duration `toml:"timeout"`
}

// ForwardAuthConfig delegates the authentication decision to an external HTTP
// endpoint (like NGINX auth_request / Traefik ForwardAuth).
type ForwardAuthConfig struct {
	// URL receives a subrequest carrying the original request's method, path,
	// and headers. A 2xx response authorizes the request; any other status is
	// propagated to the client.
	URL string `toml:"url"`
	// AuthResponseHeaders lists response headers copied from the auth endpoint
	// onto the upstream request when the decision is allow.
	AuthResponseHeaders []string `toml:"auth_response_headers"`
	// Timeout bounds one forward-auth subrequest. 0 keeps the 10s default this
	// was hardcoded to before it was configurable.
	//
	// It is a ceiling on how long an unreachable auth service can hold a client
	// request open before it is denied — never a window in which the request is
	// let through.
	Timeout Duration `toml:"timeout"`
}

// CacheConfig configures the two-tier response cache.
type CacheConfig struct {
	// DecisionSamples opts into a memory-only, 256-record, 60-second cache decision buffer. Disabled by default.
	DecisionSamples bool `toml:"decision_samples,omitempty"`
	Enabled         bool `toml:"enabled"`
	// MemoryMaxSize is the in-memory tier cap.
	MemoryMaxSize Size `toml:"memory_max_size"`
	// DiskPath enables the disk overflow tier when non-empty.
	DiskPath string `toml:"disk_path"`
	// DiskMaxSize is the disk tier cap.
	DiskMaxSize Size `toml:"disk_max_size"`
	// MaxEntrySize is the maximum cacheable response body size across both
	// tiers. Responses up to MemoryMaxSize are captured in memory; responses
	// larger than MemoryMaxSize up to MaxEntrySize stream to a temporary file
	// in DiskPath and remain disk-backed (#525 Part 2, ADR 0023). Omitted or
	// zero defaults to MemoryMaxSize.
	MaxEntrySize Size `toml:"max_entry_size,omitempty"`
	// DefaultTTL is applied when upstream gives no explicit freshness.
	DefaultTTL Duration `toml:"default_ttl"`
	// StaleWhileRevalidate serves stale entries for this grace period after
	// expiry while an async revalidation refreshes them.
	StaleWhileRevalidate Duration `toml:"stale_while_revalidate"`
	// StaleIfError extends the stale-serving window when a background
	// revalidation encounters an upstream error (5xx or timeout). The entry
	// remains servable for this additional duration from the point of failure,
	// shielding clients from backend outages.
	StaleIfError Duration `toml:"stale_if_error"`
	// Lock coalesces concurrent cold misses for the same cache key so one
	// leader request fetches and captures from the origin while compatible
	// waiters block up to LockTimeout. Disabled by default.
	Lock bool `toml:"lock,omitempty"`
	// LockTimeout bounds how long a concurrent cold miss waits for an active
	// fill leader before falling through to an uncached origin fetch. Zero or
	// omitted defaults to 5s when lock is enabled.
	LockTimeout Duration `toml:"lock_timeout,omitempty"`
	// RangeEnabled opts the cache into Option A range-aware caching (#442, ADR 0024):
	// single byte-range GET requests are satisfied from complete stored
	// representations, and eligible cold range misses coordinate a complete-object
	// origin fill. Disabled by default (preserving decision D05 bypass).
	RangeEnabled bool `toml:"range_enabled,omitempty"`
	// MaxRanges bounds the number of comma-separated byte-range specs accepted
	// when range_enabled is true. Omitted or zero defaults to 1 (single byte
	// range); maximum 16.
	MaxRanges int `toml:"max_ranges,omitempty"`
	// TagHeaders lists trusted origin response header names from which Jul
	// ingests grouping tags for scoped tag invalidation (#621, ADR 0027; for
	// example ["Cache-Tag"] or ["Cache-Tag", "Surrogate-Key"]). Omitted or
	// empty disables origin tag ingestion. Maximum 8 header names.
	TagHeaders []string `toml:"tag_headers,omitempty"`
	// StripTagHeaders removes the configured tag_headers from downstream client
	// responses and stored response headers so internal grouping metadata is not
	// exposed to clients. Omitted defaults to true when tag_headers is non-empty.
	StripTagHeaders *bool `toml:"strip_tag_headers,omitempty"`
	// ReloadPolicy selects whether route/backend changes retain existing cached
	// entries ("retain", the default when omitted) or invalidate affected
	// route/upstream cache scopes at the configuration Publish boundary
	// ("invalidate", #624 / CACHE-OPS-04).
	ReloadPolicy string `toml:"reload_policy,omitempty"`
}

// EffectiveReloadPolicy returns the effective route/backend cutover policy
// ("retain" or "invalidate") for loc under c (#624 / CACHE-OPS-04).
func (c *Config) EffectiveReloadPolicy(loc LocationConfig) string {
	if loc.CachePolicy != nil {
		switch strings.ToLower(strings.TrimSpace(loc.CachePolicy.ReloadPolicy)) {
		case "invalidate":
			return "invalidate"
		case "retain":
			return "retain"
		}
	}
	if c != nil && strings.EqualFold(strings.TrimSpace(c.Cache.ReloadPolicy), "invalidate") {
		return "invalidate"
	}
	return "retain"
}

// StripTagHeadersEnabled reports whether configured TagHeaders should be
// stripped from downstream responses. When TagHeaders is non-empty, omitting
// StripTagHeaders defaults to true.
func (c CacheConfig) StripTagHeadersEnabled() bool {
	if len(c.TagHeaders) == 0 {
		if c.StripTagHeaders != nil {
			return *c.StripTagHeaders
		}
		return false
	}
	if c.StripTagHeaders == nil {
		return true
	}
	return *c.StripTagHeaders
}

// AdminConfig configures the separate admin/observability listener. It binds
// to loopback by default and must never be attached to the main listeners.
type AdminConfig struct {
	Enabled bool   `toml:"enabled"`
	Listen  string `toml:"listen"`
	// Token, when set, requires `Authorization: Bearer <token>`.
	Token string `toml:"token"`
	// RBAC, when enabled, replaces the single shared token with named principals,
	// predefined/custom roles, and per-route permission gates (Phase 3).
	RBAC AdminRBACConfig `toml:"rbac"`
	// OIDC configures external interactive Console authentication, retaining RBAC.
	OIDC AdminOIDCConfig `toml:"oidc"`
	// Console toggles the web console dashboard at the admin root. It is a
	// pointer so an omitted value defaults to enabled (when admin is enabled)
	// while an explicit `console = false` serves only the basic config page.
	// The console UI is additionally gated by the `console` build tag.
	Console *bool `toml:"console"`
	// HistoryDir is the directory where the console snapshots the previous
	// configuration before each successful edit, enabling one-click rollback.
	// It defaults to "./jul-data/config-history" when admin is enabled.
	HistoryDir string `toml:"history_dir"`
	// HistoryKeep bounds how many configuration snapshots are retained; older
	// snapshots are pruned. It defaults to 50.
	HistoryKeep int `toml:"history_keep"`

	// RateLimitReadPerMin caps read (GET) admin/API requests per client per
	// minute. It defaults to 240 when admin is enabled; a non-positive value
	// disables read rate limiting. (Console v2 Milestone 1.6.)
	RateLimitReadPerMin int `toml:"rate_limit_read_per_min"`
	// RateLimitWritePerMin caps mutating (POST/PUT/DELETE) admin requests per
	// client per minute. It defaults to 60 when admin is enabled; a non-positive
	// value disables write rate limiting.
	RateLimitWritePerMin int `toml:"rate_limit_write_per_min"`
	// RateLimitApplyPerMin caps the high-impact config validate/diff/apply
	// endpoints per client per minute, separately and more strictly than other
	// mutations. It defaults to 30 when admin is enabled; a non-positive value
	// disables it.
	RateLimitApplyPerMin int `toml:"rate_limit_apply_per_min"`
	// MaxEventConns bounds concurrent /api/events SSE streams per client to
	// prevent resource exhaustion. It defaults to 4 when admin is enabled; a
	// non-positive value disables the connection cap.
	MaxEventConns int `toml:"max_event_conns"`

	// AuditLogFile, when set, enables a durable append-only audit sink: every
	// audit event is also written as one JSON object per line (JSONL) to this
	// file, in addition to the bounded in-memory ring buffer. This makes the
	// audit trail survive restarts and ring-buffer overwrite, for compliance and
	// incident review (P2-12). Empty disables the durable sink. The directory is
	// created if missing; a sink that cannot be opened or written is surfaced as
	// a degraded audit_sink in the runtime overview rather than silently dropped,
	// and never blocks request handling (P3-08 fail-loud).
	AuditLogFile string `toml:"audit_log_file"`
	// AuditLogRotateMaxMB is the size in megabytes at which the durable audit
	// sink rotates to a timestamped backup. Defaults to 100 when a durable sink
	// is configured. Only applies when AuditLogFile is set.
	AuditLogRotateMaxMB int `toml:"audit_log_rotate_max_mb"`
	// AuditLogRotateKeep bounds how many rotated audit backups are retained;
	// older backups are pruned. Defaults to 14 when a durable sink is configured.
	// Audit logs are intentionally not deleted by age (no MaxAge): retention is
	// governed only by size and backup count so a quiet system keeps its trail.
	AuditLogRotateKeep int `toml:"audit_log_rotate_keep"`

	// PluginUploadDir is the directory where uploaded .wasm files are stored
	// when operators use the Console Plugins panel upload feature. Defaults to
	// "./jul-data/plugins" when admin is enabled. The directory is created if
	// missing. Uploads are written atomically and set to owner-only (0o600).
	PluginUploadDir string `toml:"plugin_upload_dir"`
	// PluginUploadMaxSize caps the size of an uploaded .wasm file in megabytes.
	// Defaults to 32 when admin is enabled and upload is enabled.
	PluginUploadMaxSize int `toml:"plugin_upload_max_size"`
	// PluginUploadEnabled controls whether the admin console allows uploading
	// .wasm plugin modules. The parser always sets this to an explicit false when
	// the admin block is enabled and the key is absent, so upload is disabled by
	// default. An explicit true is required to allow uploads.
	PluginUploadEnabled *bool `toml:"plugin_upload_enabled"`

	// TLS terminates the admin listener with an operator-supplied certificate
	// and, optionally, requires or requests a client certificate (#336). Nil
	// means plaintext, the existing default.
	TLS *AdminTLSConfig `toml:"tls"`

	// PprofEnabled controls whether the runtime profiler (/debug/pprof/,
	// already gated behind the admin:manage permission and the secure-transport
	// gate) is reachable at all. It is a pointer so an omitted value defaults to
	// enabled, preserving existing behavior; an explicit `pprof = false` removes
	// the surface entirely for a production deployment that does not want it
	// present regardless of credential compromise.
	PprofEnabled *bool `toml:"pprof"`
}

// AdminTLSConfig configures TLS for the admin listener (#336). It reuses the
// data plane's CertProvider/DynamicCertProvider rotation seam (#100) rather
// than a second one: Cert/Key content and same-path rotation hot-apply,
// while Enabled is a structural transition that stays restart-required,
// matching servers.*.tls's own split. There is no ACME option here: an
// operator-supplied certificate is the bounded starting point.
type AdminTLSConfig struct {
	// Enabled terminates the admin listener with TLS instead of plaintext.
	// Turning it on or off changes the socket's protocol, a structural
	// transition applied only on restart.
	Enabled bool `toml:"enabled"`
	// Cert is the path to the PEM certificate file the admin listener
	// presents. Content and same-path rotation hot-apply.
	Cert string `toml:"cert"`
	// Key is the path to the PEM private key matching Cert. Content and
	// same-path rotation hot-apply.
	Key string `toml:"key"`
	// MinVersion is one of "1.2" or "1.3", defaulting like servers.*.tls.
	MinVersion string `toml:"min_version"`
	// ClientAuth optionally requires or requests a client certificate,
	// composing with — not replacing — the existing bearer-token/RBAC layer:
	// the handshake itself gates the connection, and every request that
	// reaches the handler still goes through the normal auth chokepoint. It
	// reuses servers.*.tls.client_auth's exact vocabulary and validation.
	// ForwardCertificate must stay "none": the admin API has no backend to
	// forward a client certificate to. Applied only on restart, like the
	// data plane's mutual TLS.
	ClientAuth *ClientAuthConfig `toml:"client_auth"`
}

// ConsoleEnabled reports whether the web console should be served: it defaults
// to true when unset and honors an explicit false. The `console` build tag
// still governs whether the console UI is compiled in.
func (a AdminConfig) ConsoleEnabled() bool { return a.Console == nil || *a.Console }

// AdminRBACConfig holds the opt-in named-principal, role-based access-control
// layer. When Enabled is false the server operates in legacy single-token mode.
type AdminRBACConfig struct {
	// Enabled activates named-principal RBAC. When false (default) the server
	// uses the legacy shared-token path and ignores Roles/Principals.
	Enabled bool `toml:"enabled"`
	// DefaultRole is the role assigned to the synthetic "shared" legacy principal
	// when RBAC is enabled alongside a legacy admin.token. Defaults to "admin".
	DefaultRole string `toml:"default_role"`
	// Roles defines custom roles available to principals. Predefined role names
	// (viewer/operator/admin/auditor) may not be redefined here.
	Roles []AdminRole `toml:"roles"`
	// Principals lists the named credentials. Each has exactly one token in
	// this phase; rotation is a future additive extension.
	Principals []AdminPrincipal `toml:"principals"`
}

// AdminRole defines a custom role and its permission set. Predefined role names
// are reserved; attempting to define them here is a validation error.
type AdminRole struct {
	// Name is the role identifier referenced by principals.
	Name string `toml:"name"`
	// Permissions is the list of permission strings. Wildcard "*" and
	// resource-scoped "<resource>:*" patterns are supported.
	Permissions []string `toml:"permissions"`
}

// AdminPrincipal defines a named identity with one bearer-token credential.
type AdminPrincipal struct {
	// Name is the human-readable identifier used in audit records.
	Name string `toml:"name"`
	// Role is the predefined or custom role name that governs this principal's
	// permission set.
	Role string `toml:"role"`
	// Token is the raw bearer token. ${env:}, ${file:}, and ${secret:}
	// references are resolved at startup/apply time. The plaintext value is
	// never logged, metricked, or returned by API projections.
	Token string `toml:"token"`
	// Disabled, when true, prevents this principal from authenticating even if
	// the correct token is supplied. Useful for emergency access revocation
	// without removing the config entry.
	Disabled bool `toml:"disabled"`
	// ExpiresAt, when non-zero, sets a hard expiry for this credential. After
	// this time the principal is treated as disabled.
	ExpiresAt time.Time `toml:"expires_at"`
}

// EgressConfig is the optional outbound-destination allow-list ([egress]). When
// Enabled, the server's config-driven auxiliary fetches (JWKS, forward-auth,
// service discovery) may only connect to destinations matching an Allow entry;
// every other destination is refused at dial time. When disabled (the default)
// no restriction is applied, so the block is fully backward-compatible.
type EgressConfig struct {
	// Enabled turns the allow-list on. Off by default.
	Enabled bool `toml:"enabled"`
	// Allow lists the permitted destinations. Each entry is one of:
	//   - a CIDR, e.g. "10.0.0.0/8" or "2001:db8::/32" (matches an IP)
	//   - a bare IP, e.g. "203.0.113.10" (treated as /32 or /128)
	//   - an exact hostname, e.g. "idp.example.com"
	//   - a leading-dot suffix, e.g. ".internal.corp" (matches any subdomain)
	// A hostname listed by name is trusted and resolved normally; a hostname not
	// listed by name is permitted only when every resolved IP is inside an
	// allowed CIDR.
	Allow []string `toml:"allow"`
}

// ObservabilityConfig groups distributed-tracing, metrics, and access-log sink
// settings under the [observability] table.
type ObservabilityConfig struct {
	Tracing   TracingConfig   `toml:"tracing"`
	Metrics   MetricsConfig   `toml:"metrics"`
	AccessLog AccessLogConfig `toml:"access_log"`
}

// MetricsConfig tunes the Prometheus metrics exposed at the admin /metrics
// endpoint, under the [observability.metrics] table.
type MetricsConfig struct {
	// HostLabel enables the configuration-bounded "host" label on HTTP metrics.
	// The router supplies a primary configured server name or _other; request
	// Host strings never become metric labels. Disabled values remain empty.
	HostLabel  bool `toml:"host_label"`
	RouteLabel bool `toml:"route_label,omitempty"`
}

// TracingConfig configures OpenTelemetry distributed tracing. Tracing is
// disabled by default and is only active in binaries built with the `otel`
// build tag; a binary without that tag rejects an enabled block at startup.
type TracingConfig struct {
	Enabled bool `toml:"enabled"`
	// Exporter selects the OTLP transport: "otlp-grpc" (default) or "otlp-http".
	Exporter string `toml:"exporter"`
	// Endpoint is the collector address: "host:port" for gRPC or a URL/host for
	// HTTP. Required when tracing is enabled.
	Endpoint string `toml:"endpoint"`
	// SampleRatio is the head-based sampling probability for root spans, in the
	// range [0,1]. An omitted TOML value defaults to 1.0 (sample everything); an
	// explicit 0 disables sampling of new root traces.
	SampleRatio float64 `toml:"sample_ratio"`
	// ServiceName sets the OpenTelemetry resource service.name. Defaults to
	// "jul" when unset.
	ServiceName string `toml:"service_name"`
	// Insecure sends spans over plaintext instead of TLS. The exporter uses TLS
	// with the host's root CAs by default; set this for a local collector that
	// listens without TLS (for example localhost:4317).
	Insecure bool `toml:"insecure"`
}

// AccessLogConfig configures where the access log is written. By default the
// access log is emitted through the server's structured logger (the "stdout"
// sink, honoring [global].log_format). Additional sinks write a dedicated copy
// to a rotating file and/or the system log. Every field here hot-applies (#98):
// a candidate sink generation is built and validated before Publish, and the
// previous generation's file/syslog resources close only after its in-flight
// requests drain.
type AccessLogConfig struct {
	// Enabled controls whether Jul emits request access records. It is a pointer
	// so an omitted key preserves the v1 default (enabled), while an explicit
	// false disables stdout/file/syslog and the Console access-record tail.
	// Process, security, audit, health, metric, and trace output are independent.
	Enabled *bool `toml:"enabled"`
	// Sinks selects the active access-log destinations: any of "stdout" (the
	// server's structured logger), "file", and "syslog". Defaults to ["stdout"],
	// preserving the standard access line in the server log.
	Sinks []string `toml:"sinks"`
	// File is the path of the access-log file. Required when "file" is listed;
	// its parent directory is created if missing.
	File string `toml:"file"`
	// Format selects the encoding of the file and syslog sinks: "text" (logfmt,
	// the default) or "json". The stdout sink always follows [global].log_format.
	Format string `toml:"format"`
	// RotateMaxMB is the file size in megabytes at which the log is rotated.
	// Defaults to 100. Only affects the file sink.
	RotateMaxMB int `toml:"rotate_max_mb"`
	// RotateKeep is the maximum number of rotated files to retain. Defaults to 7.
	// Only affects the file sink.
	RotateKeep int `toml:"rotate_keep"`
}

// IsEnabled reports the effective access-record state. Access logging remains
// enabled when the key is omitted for backward compatibility; an explicit
// false is the only supported disable mechanism.
func (a AccessLogConfig) IsEnabled() bool { return a.Enabled == nil || *a.Enabled }

// MIMEConfig is a static-file extension table and fallback content type. Each
// explicitly supplied Types table replaces the inherited table, including an
// empty table; omitted Types inherits. Keys are lowercase dotted extensions.
// Without an explicit policy Jul retains its built-in, host and sniffing behavior.
type MIMEConfig struct {
	// Types replaces the inherited extension table. An empty table clears it.
	Types *map[string]string `toml:"types,omitempty"`
	// DefaultType is the media type for unmapped files; empty inherits.
	DefaultType string `toml:"default_type,omitempty"`
}

// AdminOIDCConfig configures one external Console identity provider.
type AdminOIDCConfig struct {
	// Enabled activates Code + PKCE login; RBAC and local recovery remain required.
	Enabled bool `toml:"enabled"`
	// ProviderName is the bounded human-readable login label.
	ProviderName string `toml:"provider_name"`
	// Issuer is the exact discovery and ID-token issuer, without query or fragment.
	Issuer string `toml:"issuer"`
	// ClientID is the registered OIDC relying-party client identifier.
	ClientID string `toml:"client_id"`
	// ClientSecret is optional; use an env/file/secret reference for confidential clients.
	ClientSecret string `toml:"client_secret"`
	// CallbackURL is the exact registered absolute /auth/oidc/callback URL.
	CallbackURL string `toml:"callback_url"`
	// Scopes is a bounded set containing openid; offline_access is forbidden.
	Scopes []string `toml:"scopes"`
	// Subjects maps exact provider subjects to server-owned principal names and roles.
	Subjects []AdminOIDCSubject `toml:"subjects"`
	// GroupClaim names one flat string-array ID-token claim, including namespaced names.
	GroupClaim string `toml:"group_claim"`
	// Groups maps exact group values to existing Jul roles; conflicting matches deny.
	Groups []AdminOIDCGroup `toml:"groups"`
	// SessionIdle is the maximum session inactivity interval (default 15m).
	SessionIdle Duration `toml:"session_idle"`
	// SessionAbsolute is the absolute session lifetime (default 8h, maximum 24h).
	SessionAbsolute Duration `toml:"session_absolute"`
	// MaxSessions bounds live in-memory sessions; exhaustion denies new login.
	MaxSessions int `toml:"max_sessions"`
	// MaxTransactions bounds simultaneous five-minute login transactions.
	MaxTransactions int `toml:"max_transactions"`
	// ClockSkew is time-claim leeway (default 60s, maximum 120s).
	ClockSkew Duration `toml:"clock_skew"`
}

// AdminOIDCSubject grants one exact (configured issuer, subject) a Jul role.
type AdminOIDCSubject struct {
	// Subject is the exact, case-sensitive, non-empty OIDC sub claim.
	Subject string `toml:"subject"`
	// Principal is a stable configured audit name, never taken from email/display claims.
	Principal string `toml:"principal"`
	// Role names an existing predefined or custom Jul RBAC role.
	Role string `toml:"role"`
}

// AdminOIDCGroup grants a Jul role through an exact flat group claim value.
type AdminOIDCGroup struct {
	// Group is the exact, case-sensitive group value.
	Group string `toml:"group"`
	// Role names an existing predefined or custom Jul RBAC role.
	Role string `toml:"role"`
}
