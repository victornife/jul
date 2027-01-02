<!--
GENERATED FILE — DO NOT EDIT.
Source of truth: internal/configcontract (config.SchemaPaths + lifecycle.BuildMetadata +
docs/config-value-contract.json + the capability/resource/description tables in this package).
Regenerate with: make config-contract-generate
CI runs `make generated-check`, which fails when this file is stale.
-->

# Configuration reference

Every public configurable TOML leaf. The normalized contract in
`internal/configcontract` is the source of truth; this page,
[`config.schema.json`](config.schema.json) and
[`config-metadata.json`](config-metadata.json) are deterministic renderings of
it. Conceptual explanations, operating guidance and examples stay in
[configuration.md](../configuration.md).

> Schema validity is necessary and not sufficient; Jul's runtime
> configuration validation (`jul check`) remains authoritative. A document may
> satisfy the generated JSON Schema and still fail `jul check`. A configuration
> may pass `jul check` while `jul lint` reports an error-severity finding —
> lint policy is never converted into structural invalidity.

Coverage: 506 configurable leaves.

## `admin.audit_log_file` {#admin-audit_log_file}

AuditLogFile, when set, enables a durable append-only audit sink: every audit event is also written as one JSON object per line (JSONL) to this file, in addition to the bounded in-memory ring buffer.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the durable audit writer is fully prepared before Publish and atomically selected for new audit events while the process-lifetime ring and event IDs remain unchanged |

## `admin.audit_log_rotate_keep` {#admin-audit_log_rotate_keep}

AuditLogRotateKeep bounds how many rotated audit backups are retained; older backups are pruned.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | path and rotation policy publish as one prepared durable-sink generation; existing audit events and files are not migrated |
| Default | 14 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 14 when audit_log_file is set |
| Active when | always |

## `admin.audit_log_rotate_max_mb` {#admin-audit_log_rotate_max_mb}

AuditLogRotateMaxMB is the size in megabytes at which the durable audit sink rotates to a timestamped backup.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | path and rotation policy publish as one prepared durable-sink generation; existing audit events and files are not migrated |
| Default | 100 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 100 when audit_log_file is set |
| Active when | always |

## `admin.console` {#admin-console}

Console toggles the web console dashboard at the admin root.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the live admin server dispatches Console mode from one immutable per-request runtime snapshot published atomically |
| Requires | `console` |
| Default (conditional) | true (when admin.enabled) |

## `admin.enabled` {#admin-enabled}

Enabled turns on the separate admin/observability listener.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the admin listener and its resources are created once at startup |
| Flags | startup-consumed |

## `admin.history_dir` {#admin-history_dir}

HistoryDir is the directory where the console snapshots the previous configuration before each successful edit, enabling one-click rollback.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the admin listener and its resources are created once at startup |
| Default | ./jul-data/config-history |
| Flags | startup-consumed |

## `admin.history_keep` {#admin-history_keep}

HistoryKeep bounds how many configuration snapshots are retained; older snapshots are pruned.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the existing history backend keeps an atomic retention policy published with the admin runtime; tightening prunes only after Publish and prune failure is advisory (#106/#159) |
| Default | 50 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 50 when admin is enabled |
| Active when | always |

## `admin.listen` {#admin-listen}

Listen is the bind address for the admin/observability listener, defaulting to loopback.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the admin listener and its resources are created once at startup |
| Flags | startup-consumed |

## `admin.max_event_conns` {#admin-max_event_conns}

MaxEventConns bounds concurrent /api/events SSE streams per client to prevent resource exhaustion.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | new SSE admissions use the captured per-client connection cap while existing leases and connection counts survive policy reload |
| Default | 4 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 4 |
| Active when | always |

## `admin.oidc.callback_url` {#admin-oidc-callback_url}

CallbackURL is the exact registered absolute /auth/oidc/callback URL.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.client_id` {#admin-oidc-client_id}

ClientID is the registered OIDC relying-party client identifier.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.client_secret` {#admin-oidc-client_secret}

ClientSecret is optional; use an env/file/secret reference for confidential clients.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the resolved client secret belongs to the immutable prepared OIDC authentication generation |
| Flags | secret |

## `admin.oidc.clock_skew` {#admin-oidc-clock_skew}

ClockSkew is time-claim leeway (default 60s, maximum 120s).

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | 60s (when admin.oidc.enabled) |
| Constraint | 0..120s |
| Zero/empty semantics | omitted/zero defaults to 60s |
| Active when | admin OIDC enabled |

## `admin.oidc.enabled` {#admin-oidc-enabled}

Enabled activates Code + PKCE login; RBAC and local recovery remain required.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.group_claim` {#admin-oidc-group_claim}

GroupClaim names one flat string-array ID-token claim, including namespaced names.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.groups.*.group` {#admin-oidc-groups-x-group}

Group is the exact, case-sensitive group value.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.groups.*.role` {#admin-oidc-groups-x-role}

Role names an existing predefined or custom Jul RBAC role.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.issuer` {#admin-oidc-issuer}

Issuer is the exact discovery and ID-token issuer, without query or fragment.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.max_sessions` {#admin-oidc-max_sessions}

MaxSessions bounds live in-memory sessions; exhaustion denies new login.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | 1024 (when admin.oidc.enabled) |
| Constraint | 1..65536 |
| Zero/empty semantics | omitted/zero defaults to 1024 |
| Active when | admin OIDC enabled |

## `admin.oidc.max_transactions` {#admin-oidc-max_transactions}

MaxTransactions bounds simultaneous five-minute login transactions.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | 128 (when admin.oidc.enabled) |
| Constraint | 1..1024 |
| Zero/empty semantics | omitted/zero defaults to 128 |
| Active when | admin OIDC enabled |

## `admin.oidc.provider_name` {#admin-oidc-provider_name}

ProviderName is the bounded human-readable login label.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | OpenID Connect (when admin.oidc.enabled) |

## `admin.oidc.scopes` {#admin-oidc-scopes}

Scopes is a bounded set containing openid; offline_access is forbidden.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | [openid] (when admin.oidc.enabled) |

## `admin.oidc.session_absolute` {#admin-oidc-session_absolute}

SessionAbsolute is the absolute session lifetime (default 8h, maximum 24h).

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | 8h (when admin.oidc.enabled) |
| Constraint | idle <= absolute <= 24h |
| Zero/empty semantics | omitted/zero defaults to 8h |
| Active when | admin OIDC enabled |

## `admin.oidc.session_idle` {#admin-oidc-session_idle}

SessionIdle is the maximum session inactivity interval (default 15m).

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| Default (conditional) | 15m (when admin.oidc.enabled) |
| Constraint | 1m <= idle <= absolute |
| Zero/empty semantics | omitted/zero defaults to 15m |
| Active when | admin OIDC enabled |

## `admin.oidc.subjects.*.principal` {#admin-oidc-subjects-x-principal}

Principal is a stable configured audit name, never taken from email/display claims.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.subjects.*.role` {#admin-oidc-subjects-x-role}

Role names an existing predefined or custom Jul RBAC role.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.oidc.subjects.*.subject` {#admin-oidc-subjects-x-subject}

Subject is the exact, case-sensitive, non-empty OIDC sub claim.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |

## `admin.plugin_upload_dir` {#admin-plugin_upload_dir}

PluginUploadDir is the directory where uploaded .wasm files are stored when operators use the Console Plugins panel upload feature.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | candidate storage is preflighted before Publish and each upload is confined to the directory captured at request start |

## `admin.plugin_upload_enabled` {#admin-plugin_upload_enabled}

PluginUploadEnabled controls whether the admin console allows uploading .wasm plugin modules.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | new upload requests read admission state from the immutable admin runtime snapshot captured at request start |
| Default | false |

## `admin.plugin_upload_max_size` {#admin-plugin_upload_max_size}

PluginUploadMaxSize caps the size of an uploaded .wasm file in megabytes.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | each upload captures its size limit from the immutable admin runtime snapshot before body processing |
| Default | 32 |
| Constraint | positive when upload is enabled; otherwise non-negative |
| Zero/empty semantics | omitted/zero defaults to 32 MiB when upload is enabled |
| Active when | always |

## `admin.pprof` {#admin-pprof}

PprofEnabled controls whether the runtime profiler (/debug/pprof/, already gated behind the admin:manage permission and the secure-transport gate) is reachable at all.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the pprof handler reads its enablement from the same immutable admin authentication snapshot admin.console/admin.token already publish atomically at Publish |

## `admin.rate_limit_apply_per_min` {#admin-rate_limit_apply_per_min}

RateLimitApplyPerMin caps the high-impact config validate/diff/apply endpoints per client per minute, separately and more strictly than other mutations.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload |
| Default | 30 |
| Constraint | any integer; negative disables the limiter |
| Zero/empty semantics | omitted/zero defaults to 30 |
| Active when | always |

## `admin.rate_limit_read_per_min` {#admin-rate_limit_read_per_min}

RateLimitReadPerMin caps read (GET) admin/API requests per client per minute.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload |
| Default | 240 |
| Constraint | any integer; negative disables the limiter |
| Zero/empty semantics | omitted/zero defaults to 240 |
| Active when | always |

## `admin.rate_limit_write_per_min` {#admin-rate_limit_write_per_min}

RateLimitWritePerMin caps mutating (POST/PUT/DELETE) admin requests per client per minute.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload |
| Default | 60 |
| Constraint | any integer; negative disables the limiter |
| Zero/empty semantics | omitted/zero defaults to 60 |
| Active when | always |

## `admin.rbac.default_role` {#admin-rbac-default_role}

DefaultRole is the role assigned to the synthetic "shared" legacy principal when RBAC is enabled alongside a legacy admin.token.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| Default | admin |

## `admin.rbac.enabled` {#admin-rbac-enabled}

Enabled activates named-principal RBAC.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| Default | false |

## `admin.rbac.principals.*.disabled` {#admin-rbac-principals-x-disabled}

Disabled, when true, prevents this principal from authenticating even if the correct token is supplied.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |

## `admin.rbac.principals.*.expires_at` {#admin-rbac-principals-x-expires_at}

ExpiresAt, when non-zero, sets a hard expiry for this credential.

| | |
| --- | --- |
| Type | `time` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |

## `admin.rbac.principals.*.name` {#admin-rbac-principals-x-name}

Name is the human-readable identifier used in audit records.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |

## `admin.rbac.principals.*.role` {#admin-rbac-principals-x-role}

Role is the predefined or custom role name that governs this principal's permission set.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |

## `admin.rbac.principals.*.token` {#admin-rbac-principals-x-token}

Token is the raw bearer token.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| Flags | secret |

## `admin.rbac.roles.*.name` {#admin-rbac-roles-x-name}

Name is the role identifier referenced by principals.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |

## `admin.rbac.roles.*.permissions` {#admin-rbac-roles-x-permissions}

Permissions is the list of permission strings.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rbac` |
| Why | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |

## `admin.tls.cert` {#admin-tls-cert}

Cert is the path to the PEM certificate file the admin listener presents.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `tls` |
| Why | a candidate certificate provider is built and validated during preflight, then swapped atomically into the admin listener's existing dynamic provider on the next successful reload, reusing #100's seam (#336) |
| Flags | secret |

## `admin.tls.client_auth.ca_file` {#admin-tls-client_auth-ca_file}

CAFile is the PEM bundle of certificate authorities that client certificates are verified against.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `mtls` |
| Why | the client CA pool is read and installed when the admin listener is created; the fingerprint digests the file contents so an in-place rotation is detected |
| Flags | startup-consumed, secret |

## `admin.tls.client_auth.crl_file` {#admin-tls-client_auth-crl_file}

CRLFile, when set, is a PEM- or DER-encoded certificate revocation list.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `mtls` |
| Why | the revocation list is read and installed when the admin listener is created; the fingerprint digests the file contents so an in-place rotation is detected |
| Flags | startup-consumed, secret |

## `admin.tls.client_auth.forward_certificate` {#admin-tls-client_auth-forward_certificate}

ForwardCertificate conveys the verified client certificate to backends with the RFC 9440 Client-Cert header: "none" (default), "leaf", or "chain" (which adds Client-Cert-Chain).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `validation_rejected_reserved` |
| Subsystem | `mtls` |
| Why | the admin API has no backend to forward a client certificate to; Validate rejects a non-none value, so no running process can have consumed it |
| Flags | reserved |

## `admin.tls.client_auth.mode` {#admin-tls-client_auth-mode}

Mode selects enforcement at the TLS handshake: "none" — off (the default).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `mtls` |
| Why | the client-certificate policy is written into the admin listener's tls.Config when it is created |
| Flags | startup-consumed |
| Allowed values | `none`, `request`, `require` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | client_auth configured |

## `admin.tls.client_auth.verify_san` {#admin-tls-client_auth-verify_san}

VerifySAN, when non-empty, is an allow-list of subject alternative names (DNS name, URI, email, or IP).

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `restart_required` |
| Subsystem | `mtls` |
| Why | the SAN allow-list is captured by the admin listener's verify callback when it is created |
| Flags | startup-consumed |

## `admin.tls.enabled` {#admin-tls-enabled}

Enabled terminates the admin listener with TLS instead of plaintext.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `tls` |
| Why | turning TLS on or off for the admin listener changes the socket's protocol, a structural transition |
| Flags | startup-consumed |

## `admin.tls.key` {#admin-tls-key}

Key is the path to the PEM private key matching Cert.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `tls` |
| Why | a candidate certificate provider is built and validated during preflight, then swapped atomically into the admin listener's existing dynamic provider on the next successful reload, reusing #100's seam (#336) |
| Flags | secret |

## `admin.tls.min_version` {#admin-tls-min_version}

MinVersion is one of "1.2" or "1.3", defaulting like servers.*.tls.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `tls` |
| Why | the minimum protocol version is written into the admin listener's tls.Config when it is created |
| Flags | startup-consumed |
| Allowed values | `1.2`, `1.3` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | admin.tls enabled |

## `admin.token` {#admin-token}

Token, when set, requires `Authorization: Bearer <token>`.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admin` |
| Why | the shared bearer token is resolved into the same immutable authentication snapshot the RBAC fields below install atomically at Publish; the prior token is rejected for every request after the swap |
| Flags | secret |

## `admission_policies.*.certificates.*.class` {#admission_policies-x-certificates-x-class}

Class is the non-public class selected for this verified certificate.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | must name a configured non-public admission class |
| Zero/empty semantics | required; public cannot be certificate-selected |
| Active when | a certificate mapping is configured |

## `admission_policies.*.certificates.*.sha256` {#admission_policies-x-certificates-x-sha256}

SHA256 is the lowercase hexadecimal SHA-256 fingerprint of the leaf DER.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | exactly 64 lowercase hexadecimal characters |
| Zero/empty semantics | required; no implicit certificate identity |
| Active when | a certificate mapping is configured |

## `admission_policies.*.classes.*.attempts.burst` {#admission_policies-x-classes-x-attempts-burst}

Burst is the maximum accumulated request-token count.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `admission_policies.*.classes.*.attempts.rate` {#admission_policies-x-classes-x-attempts-rate}

Rate is the sustained number of requests allowed per second.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `admission_policies.*.classes.*.max_active` {#admission_policies-x-classes-x-max_active}

MaxActive is the hard in-flight slot allocation reserved for this class.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 1..10000000 in-flight requests; sum across classes must not exceed 10000000 |
| Zero/empty semantics | required; zero is invalid |
| Active when | an admission class is configured |

## `admission_policies.*.classes.*.max_active_per_caller` {#admission_policies-x-classes-x-max_active_per_caller}

MaxActivePerCaller optionally limits a single address or certificate identity's simultaneous requests.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 0..max_active |
| Zero/empty semantics | omitted/zero disables the per-caller in-flight cap |
| Active when | an admission class is configured |

## `admission_policies.*.classes.*.per_caller_attempts.burst` {#admission_policies-x-classes-x-per_caller_attempts-burst}

Burst is the maximum accumulated request-token count.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `admission_policies.*.classes.*.per_caller_attempts.rate` {#admission_policies-x-classes-x-per_caller_attempts-rate}

Rate is the sustained number of requests allowed per second.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `admission_policies.*.max_callers` {#admission_policies-x-max_callers}

MaxCallers bounds each class's early-attempt caller store.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| Constraint | 1..4096 callers per class; combined class caller stores are capped at 16384 entries per policy |
| Zero/empty semantics | required; zero is invalid |
| Active when | admission policy is configured |

## `agent_traffic.*.actions.*.alternate` {#agent_traffic-x-actions-x-alternate}

Alternate is a named HTTP(S) upstream for safe requests.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.actions.*.burst` {#agent_traffic-x-actions-x-burst}

Burst is the per-client request burst limit.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | 1..1000000 requests when rate is configured |
| Zero/empty semantics | omit both rate and burst for an alternate-only action |
| Active when | an agent class uses an additional rate limit |

## `agent_traffic.*.actions.*.class` {#agent_traffic-x-actions-x-class}

Class is the gateway class to which this action applies.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `verified_agent`, `suspected_agent`, `bot`, `unknown` |
| Constraint | exact lowercase enum, at most one action per class |
| Zero/empty semantics | required for every configured action |
| Active when | an agent class action is configured |

## `agent_traffic.*.actions.*.rate` {#agent_traffic-x-actions-x-rate}

Rate is the per-client sustained request limit in requests per second.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | 1..1000000 requests per second when burst is configured |
| Zero/empty semantics | omit both rate and burst for an alternate-only action |
| Active when | an agent class uses an additional rate limit |

## `agent_traffic.*.decoy` {#agent_traffic-x-decoy}

Decoy enables hidden navigation links on eligible HTML.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.feeds.*.asns` {#agent_traffic-x-feeds-x-asns}

ASNs filters a CIDR/ASN feed to the specified origin ASNs.

| | |
| --- | --- |
| Type | list of `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.feeds.*.format` {#agent_traffic-x-feeds-x-format}

Format is cidr_asn (default), aws or google.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `cidr_asn`, `aws`, `google` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to cidr_asn |
| Active when | an agent network feed is configured |

## `agent_traffic.*.feeds.*.url` {#agent_traffic-x-feeds-x-url}

URL is the operator-approved HTTPS source of the network snapshot.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.forward_class` {#agent_traffic-x-forward_class}

ForwardClass sends the gateway-owned classification to the proxy upstream in enforce mode.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.mode` {#agent_traffic-x-mode}

Mode controls whether class actions are applied or only counted.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `observe`, `enforce` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to observe |
| Active when | an agent traffic policy is configured |

## `agent_traffic.*.networks.*.asn` {#agent_traffic-x-networks-x-asn}

ASN is the optional origin autonomous system number.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.networks.*.cidr` {#agent_traffic-x-networks-x-cidr}

CIDR is the canonical IPv4 or IPv6 prefix.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.probe` {#agent_traffic-x-probe}

Probe enables the opt-in browser probe for eligible HTML.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.signers.*.directory` {#agent_traffic-x-signers-x-directory}

Directory is the exact HTTPS URL asserted in Signature-Agent.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.signers.*.public_keys` {#agent_traffic-x-signers-x-public_keys}

PublicKeys supplies base64url Ed25519 public keys.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `agent_traffic.*.signers.*.refresh` {#agent_traffic-x-signers-x-refresh}

Refresh enables scheduled guarded JWKS retrieval.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `cache.decision_samples` {#cache-decision_samples}

DecisionSamples opts into a memory-only, 256-record, 60-second cache decision buffer.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |

## `cache.default_ttl` {#cache-default_ttl}

DefaultTTL is applied when upstream gives no explicit freshness.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Constraint | non-negative |
| Zero/empty semantics | 0 disables that optional window/default |
| Active when | always |

## `cache.disk_max_size` {#cache-disk_max_size}

DiskMaxSize is the disk tier cap.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 512 MiB when disk_path is set |
| Active when | always |

## `cache.disk_path` {#cache-disk_path}

DiskPath enables the disk overflow tier when non-empty.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `cache` |
| Why | the response cache backend is created once at startup and retains its counters and LRU state across reloads |
| Flags | startup-consumed |

## `cache.enabled` {#cache-enabled}

Enabled turns on the two-tier response cache.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `cache` |
| Why | the response cache backend is created once at startup and retains its counters and LRU state across reloads |
| Flags | startup-consumed |

## `cache.lock` {#cache-lock}

Lock coalesces concurrent cold misses for the same cache key so one leader request fetches and captures from the origin while compatible waiters block up to LockTimeout.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |

## `cache.lock_timeout` {#cache-lock_timeout}

LockTimeout bounds how long a concurrent cold miss waits for an active fill leader before falling through to an uncached origin fetch.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Default (conditional) | 5s (when cache.lock) |
| Constraint | non-negative; requires cache.lock = true when positive |
| Zero/empty semantics | omitted/zero defaults to 5s when lock is enabled |
| Active when | cache.enabled = true and cache.lock = true |

## `cache.max_entry_size` {#cache-max_entry_size}

MaxEntrySize is the maximum cacheable response body size across both tiers.

| | |
| --- | --- |
| Type | `size` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Default (conditional) | memory_max_size (when cache.enabled) |
| Constraint | non-negative; at most memory_max_size when disk_path is unset, or at most disk_max_size when disk_path is set |
| Zero/empty semantics | omitted/zero defaults to memory_max_size when enabled |
| Active when | always |

## `cache.max_ranges` {#cache-max_ranges}

MaxRanges bounds the number of comma-separated byte-range specs accepted when range_enabled is true.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Default (conditional) | 1 (when cache.range_enabled) |
| Constraint | 0..16; requires cache.range_enabled = true when positive |
| Zero/empty semantics | omitted/zero defaults to 1 when range_enabled is enabled |
| Active when | cache.enabled = true and cache.range_enabled = true |

## `cache.memory_max_size` {#cache-memory_max_size}

MemoryMaxSize is the in-memory tier cap.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 64 MiB when enabled |
| Active when | always |

## `cache.range_enabled` {#cache-range_enabled}

RangeEnabled opts the cache into Option A range-aware caching (#442, ADR 0024): single byte-range GET requests are satisfied from complete stored representations, and eligible cold range misses coordinate a complete-object origin fill.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |

## `cache.reload_policy` {#cache-reload_policy}

ReloadPolicy selects whether route/backend changes retain existing cached entries ("retain", the default when omitted) or invalidate affected route/upstream cache scopes at the configuration Publish boundary ("invalidate", #624 / CACHE-OPS-04).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Allowed values | `retain`, `invalidate` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to "retain" |
| Active when | cache.enabled = true |

## `cache.stale_if_error` {#cache-stale_if_error}

StaleIfError extends the stale-serving window when a background revalidation encounters an upstream error (5xx or timeout).

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Constraint | non-negative |
| Zero/empty semantics | 0 disables that optional window/default |
| Active when | always |

## `cache.stale_while_revalidate` {#cache-stale_while_revalidate}

StaleWhileRevalidate serves stale entries for this grace period after expiry while an async revalidation refreshes them.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Constraint | non-negative |
| Zero/empty semantics | 0 disables that optional window/default |
| Active when | always |

## `cache.strip_tag_headers` {#cache-strip_tag_headers}

StripTagHeaders removes the configured tag_headers from downstream client responses and stored response headers so internal grouping metadata is not exposed to clients.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Default (conditional) | true (when cache.tag_headers is set) |
| Constraint | must not be true when cache.tag_headers is empty |
| Zero/empty semantics | omitted defaults to true when cache.tag_headers is non-empty, false otherwise |
| Active when | cache.enabled = true and cache.tag_headers is non-empty |

## `cache.tag_headers` {#cache-tag_headers}

TagHeaders lists trusted origin response header names from which Jul ingests grouping tags for scoped tag invalidation (#621, ADR 0027; for example ["Cache-Tag"] or ["Cache-Tag", "Surrogate-Key"]).

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| Constraint | at most 8 unique 1..64-byte HTTP header token names; reserved protocol, framing, validator, and credential headers are rejected |
| Zero/empty semantics | omitted or empty disables origin grouping-tag ingestion |
| Active when | cache.enabled = true |

## `compression.enabled` {#compression-enabled}

Enabled turns on negotiated response compression.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `compression` |
| Why | the compression middleware is rebuilt with the handler tree on each successful reload |

## `compression.encoders` {#compression-encoders}

Encoders lists allowed content codings in server-preference order, each one of "gzip", "br", or "zstd".

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `compression` |
| Why | the compression middleware is rebuilt with the handler tree on each successful reload |
| Default | [gzip] |
| Allowed values | `gzip`, `br`, `zstd` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | compression enabled |

## `compression.level` {#compression-level}

Level is the encoder compression level; 0 selects each encoder's default.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `compression` |
| Why | the compression middleware is rebuilt with the handler tree on each successful reload |
| Constraint | 0..11 |
| Zero/empty semantics | 0 selects the encoder default |
| Active when | compression enabled |

## `compression.min_size` {#compression-min_size}

MinSize is the smallest response body that is compressed.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `compression` |
| Why | the compression middleware is rebuilt with the handler tree on each successful reload |
| Default | 1k |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 1 KiB when enabled |
| Active when | always |

## `compression.precompressed` {#compression-precompressed}

Precompressed serves sidecar .gz/.br files for static responses when the matching encoding is acceptable, avoiding on-the-fly recompression.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `compression` |
| Why | the compression middleware is rebuilt with the handler tree on each successful reload |

## `compression.types` {#compression-types}

Types is the MIME allow-list matched against the response Content-Type.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `compression` |
| Why | the compression middleware is rebuilt with the handler tree on each successful reload |

## `download_pacing.burst_bytes` {#download_pacing-burst_bytes}

BurstBytes is the aggregate bucket capacity in body bytes.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence selections and disabled values are stored |
| Constraint | 0 or 65536..16777216 |
| Zero/empty semantics | omitted/zero is allowed only while disabled |
| Active when | validated when set; used when pacing is enabled |

## `download_pacing.enabled` {#download_pacing-enabled}

Enabled requests node-wide download pacing.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | the process-owned budget is published with the handler generation; enable waits for existing unpaced requests to finish |
| Constraint | true requires a positive rate and a burst of at least 65536 bytes |
| Zero/empty semantics | omitted/false leaves pacing disabled |
| Active when | always |

## `download_pacing.lend_unused_capacity` {#download_pacing-lend_unused_capacity}

LendUnusedCapacity configures lending of unused child capacity in this direction.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | publishes the direction's scheduler mode; existing grants settle normally while new eligible work follows the selected lending policy |
| Constraint | true lends idle reserved download capacity to competing eligible traffic |
| Zero/empty semantics | omitted/false keeps child capacity isolated |
| Active when | download pacing enabled |

## `download_pacing.rate_bytes_per_second` {#download_pacing-rate_bytes_per_second}

RateBytesPerSecond is the sustained aggregate body-byte rate.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence selections and disabled values are stored |
| Constraint | 0..1073741824 |
| Zero/empty semantics | omitted/zero is allowed only while disabled |
| Active when | validated when set; used when pacing is enabled |

## `download_pacing.subpools.*.burst_bytes` {#download_pacing-subpools-x-burst_bytes}

Maximum accumulated response-byte credit for this named download subpool, bounded by the parent burst.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| Constraint | 65536..16777216 and no greater than the directional parent burst |
| Zero/empty semantics | required for every configured subpool |
| Active when | subpool configured |

## `download_pacing.subpools.*.rate_bytes_per_second` {#download_pacing-subpools-x-rate_bytes_per_second}

Sustained response-byte rate for this named download subpool, bounded by the parent rate.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| Constraint | 1..1073741824 and no greater than the directional parent rate |
| Zero/empty semantics | required for every configured subpool |
| Active when | subpool configured |

## `download_pacing.subpools.*.reserved_rate_bytes_per_second` {#download_pacing-subpools-x-reserved_rate_bytes_per_second}

Minimum scheduler entitlement for this named download subpool while lending is enabled, bounded by the pool maximum and parent rate.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | reservations publish with the parent scheduler and are active only when lending is enabled; retained tuning preserves pool identity |
| Constraint | 0..1073741824, no greater than the subpool or parent rate, and the sum must not exceed the parent rate |
| Zero/empty semantics | omitted/zero reserves no scheduler entitlement |
| Active when | subpool configured |

## `egress.allow` {#egress-allow}

Allow lists the permitted destinations.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `egress` |
| Why | the candidate egress policy is compiled during Prepare and published as an immutable generation; auth, plugin, Consul/Kubernetes discovery and process-lifetime PKI clients select that generation without reusing earlier H1/H2 pools, while retired transports/workers drain with their bounded owner generation (#94) |

## `egress.enabled` {#egress-enabled}

Enabled turns the allow-list on.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `egress` |
| Why | the candidate egress policy is compiled during Prepare and published as an immutable generation; auth, plugin, Consul/Kubernetes discovery and process-lifetime PKI clients select that generation without reusing earlier H1/H2 pools, while retired transports/workers drain with their bounded owner generation (#94) |

## `global.access_log` {#global-access_log}

AccessLog is the destination for access records (e.g. a file path or "stdout").

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `ignored_deprecated` |
| Subsystem | `access_log` |
| Why | superseded by observability.access_log; no runtime consumer reads it |
| Flags | deprecated, ignored |

## `global.config_authority` {#global-config_authority}

ConfigAuthority declares who owns configuration persistence, managed history, and drift detection: "managed" (Jul owns the file; Console/API writes are subject to RBAC and CAS, and external edits become drift that must be explicitly adopted) or "file_owned" (an external file or GitOps pipeline owns the file; every mutating admin endpoint is refused and the file watcher/SIGHUP behave exactly as they do without this field).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `config_authority` |
| Why | authority is resolved once at startup and wires the file watcher, SIGHUP, and the managed baseline before any writer exists; changing it moves ownership of the configuration file and cannot be hot-applied (ADR 0019 §9.2) |
| Default | file_owned |
| Flags | startup-consumed |
| Allowed values | `managed`, `file_owned` |
| Constraint | exact lowercase enum; controller_owned is reserved and rejected |
| Zero/empty semantics | omitted resolves to file_owned, a fixed default that is never derived from another field |
| Active when | always |

## `global.error_log` {#global-error_log}

ErrorLog is the legacy destination for error records, kept for v1 compatibility.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `ignored_deprecated` |
| Subsystem | `error_log` |
| Why | structured process logs are written to stderr; no runtime consumer reads it |
| Flags | deprecated, ignored |

## `global.inspection.body_timeout` {#global-inspection-body_timeout}

BodyTimeout bounds inspected plugin and WAF request-body arrival in enforce mode.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| Default | 60s |
| Constraint | non-negative |
| Zero/empty semantics | omitted defaults to 60s; explicit 0s disables the inspection body-arrival deadline |
| Active when | enforce mode bounds inspected plugin and WAF request-body arrival from its first read; observe counts would_timeout instead |

## `global.inspection.evaluation_queue_timeout` {#global-inspection-evaluation_queue_timeout}

EvaluationQueueTimeout bounds WAF evaluation slot waiting; explicit zero disables queueing.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| Default | 1s |
| Constraint | between 0s and 10s |
| Zero/empty semantics | omitted defaults to 1s; explicit 0s disables waiting |
| Active when | bounds waiting for live WAF evaluation slots; observe does not wait |

## `global.inspection.max_buffered_bytes` {#global-inspection-max_buffered_bytes}

MaxBufferedBytes is the shared governor ceiling for base, buffer and estimated WAF state and audit; plugin and WAF paths consume it.

| | |
| --- | --- |
| Type | `size` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| Default | 256m |
| Constraint | positive size |
| Zero/empty semantics | omitted defaults to 256 MiB; explicit zero is invalid |
| Active when | applied by governor accounting and configuration validation on supported plugin and WAF paths |

## `global.inspection.max_concurrent_evaluations` {#global-inspection-max_concurrent_evaluations}

MaxConcurrentEvaluations is the governor slot limit for live WAF evaluations; zero resolves to the candidate worker_threads/GOMAXPROCS setting.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| Constraint | 0 or between 1 and 1024 |
| Zero/empty semantics | 0 selects auto, resolved from the candidate worker_threads/GOMAXPROCS setting |
| Active when | limits live WAF evaluations in enforce mode; observe records would-refuse decisions |

## `global.inspection.max_guest_capacity_bytes` {#global-inspection-max_guest_capacity_bytes}

MaxGuestCapacityBytes is the process-wide ceiling for page-rounded logical reservations for Jul-managed plugin instances across names and generations.

| | |
| --- | --- |
| Type | `size` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The process-owned governor publishes the logical managed-instance capacity ceiling during the no-fail reload transaction; live reservations persist across reloads and candidates warm against the currently published ceiling. |
| Default | 1g |
| Constraint | positive size; process-wide ceiling for page-rounded Jul-managed starting/live plugin instances |
| Zero/empty semantics | omitted defaults to 1 GiB; explicit zero is invalid |
| Active when | enforce mode rejects excess managed guest reservations; observe records would-refuse decisions |

## `global.inspection.max_response_header_bytes` {#global-inspection-max_response_header_bytes}

MaxResponseHeaderBytes is the positive R3 ceiling (decoded field names and values plus 64 bytes per occurrence) checked before WAF response-header inspection; it is not a wire-size or actual-memory bound.

| | |
| --- | --- |
| Type | `size` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The response-header accounting ceiling publishes atomically with the other process-owned inspection limits. |
| Default | 64k |
| Constraint | positive size |
| Zero/empty semantics | omitted defaults to 64 KiB; explicit zero is invalid |
| Active when | used by configuration validation and before WAF response-header inspection |

## `global.inspection.mode` {#global-inspection-mode}

Mode is "enforce" (default) or "observe" for governor accounting on supported WAF and plugin paths.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `inspection` |
| Why | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| Default | enforce |
| Allowed values | `enforce`, `observe` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to enforce |
| Active when | controls governor accounting and configuration validation on supported plugin and WAF paths |

## `global.log_format` {#global-log_format}

LogFormat is "text" (human readable, default in dev) or "json".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `log_format` |
| Why | the slog handler encoding is a swappable delegate behind DynamicHandler; OnReloaded installs the new one atomically on each successful reload without rebuilding the logger (#91) |
| Default | text |
| Allowed values | `text`, `json` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to text |
| Active when | always |

## `global.log_level` {#global-log_level}

LogLevel is one of debug, info, warn, error.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `log_level` |
| Why | the level var is updated by OnReloaded on each successful reload |
| Default | info |
| Allowed values | `debug`, `info`, `warn`, `error` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to info |
| Active when | always |

## `global.redact_min_secret_length` {#global-redact_min_secret_length}

RedactMinSecretLength is the shortest resolved secret value that is masked from logs.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `redact` |
| Why | the redaction state is rebuilt and installed atomically on each successful reload |
| Default | 4 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero uses the default floor |
| Active when | always |

## `global.reload_timeout` {#global-reload_timeout}

ReloadTimeout is how long a hot reload may run before it is reported as timed out.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `reload_timeout` |
| Why | the threshold is read from the effective config at the start of each reload |
| Default | 10s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 10s |
| Active when | always |

## `global.shutdown_timeout` {#global-shutdown_timeout}

ShutdownTimeout is how long to wait for in-flight requests to drain.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `shutdown_timeout` |
| Why | the drain budget is read from the effective config on each graceful stop |
| Default | 30s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 30s |
| Active when | always |

## `global.worker_threads` {#global-worker_threads}

WorkerThreads accepts "auto" or a positive integer as a string.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `worker_threads` |
| Why | OnReloaded applies the cap with runtime.GOMAXPROCS, restoring the container-aware default for "auto" |
| Default | auto |
| Constraint | auto or a canonical positive base-10 integer |
| Zero/empty semantics | omitted/empty and auto use the Go runtime default |
| Active when | always |

## `mcp.allow_diagnose` {#mcp-allow_diagnose}

Enable read-only request diagnosis on the MCP listener.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.allowed_origins` {#mcp-allowed_origins}

Exact HTTPS origins allowed when an Origin header is supplied.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.cert` {#mcp-cert}

PEM certificate chain for the MCP listener.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.enabled` {#mcp-enabled}

Start the dedicated HTTPS MCP listener.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.issuer` {#mcp-issuer}

Exact trusted OAuth authorization-server issuer.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.jwks_url` {#mcp-jwks_url}

HTTPS URL of the trusted issuer's signing keys.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.key` {#mcp-key}

PEM private key for the MCP listener.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.listen` {#mcp-listen}

MCP bind address, defaulting to 127.0.0.1:9443.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.resource` {#mcp-resource}

Canonical HTTPS /mcp URL and token audience.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mcp.subject_roles.*` {#mcp-subject_roles-x}

Map an exact issuer subject to a native RBAC role.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `admin` |
| Why | the MCP listener and its identity mapping are installed at startup |
| Flags | startup-consumed |

## `mime.default_type` {#mime-default_type}

DefaultType is the media type for unmapped files; empty inherits.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | valid media type, at most 256 bytes, no CR/LF |
| Zero/empty semantics | empty inherits; no policy retains native MIME behavior |
| Active when | static serving |

## `mime.types.*` {#mime-types-x}

Types replaces the inherited extension table.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 4096 lowercase dotted extensions (2..64 bytes) mapped to valid media types (at most 256 bytes, no CR/LF) |
| Zero/empty semantics | omitted inherits; explicit empty map clears inherited extension table |
| Active when | static serving |

## `observability.access_log.enabled` {#observability-access_log-enabled}

Enabled controls whether Jul emits request access records.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `access_log` |
| Why | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| Default | true |
| Constraint | true or false |
| Zero/empty semantics | omitted preserves the v1 default-on behavior; explicit false disables request access records |
| Active when | always |

## `observability.access_log.file` {#observability-access_log-file}

File is the path of the access-log file.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `access_log` |
| Why | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |

## `observability.access_log.format` {#observability-access_log-format}

Format selects the encoding of the file and syslog sinks: "text" (logfmt, the default) or "json".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `access_log` |
| Why | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| Default | text |
| Allowed values | `text`, `json` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | access logging active |

## `observability.access_log.rotate_keep` {#observability-access_log-rotate_keep}

RotateKeep is the maximum number of rotated files to retain.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `access_log` |
| Why | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 7 |
| Active when | always |

## `observability.access_log.rotate_max_mb` {#observability-access_log-rotate_max_mb}

RotateMaxMB is the file size in megabytes at which the log is rotated.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `access_log` |
| Why | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 100 |
| Active when | always |

## `observability.access_log.sinks` {#observability-access_log-sinks}

Sinks selects the active access-log destinations: any of "stdout" (the server's structured logger), "file", and "syslog".

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `access_log` |
| Why | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| Allowed values | `stdout`, `file`, `syslog` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | access logging active |

## `observability.metrics.host_label` {#observability-metrics-host_label}

HostLabel enables the configuration-bounded "host" label on HTTP metrics.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `metrics` |
| Why | an atomic flag read by the metrics middleware on each request; OnReloaded flips it on every successful reload without rebuilding the registry or resetting any collector (#91) |

## `observability.metrics.route_label` {#observability-metrics-route_label}

RouteLabel opts into configuration-bounded route IDs on HTTP counters, latency and response bytes; requires restart.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `restart_required` |
| Subsystem | `metrics` |
| Why | route labels change collector dimensions; the process-owned registry is constructed once and remains unchanged across reloads |
| Flags | startup-consumed |

## `observability.tracing.enabled` {#observability-tracing-enabled}

Enabled turns on OpenTelemetry distributed tracing.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `tracing` |
| Why | the tracer provider and exporter are created once at startup |
| Requires | `otel` |
| Flags | startup-consumed |

## `observability.tracing.endpoint` {#observability-tracing-endpoint}

Endpoint is the collector address: "host:port" for gRPC or a URL/host for HTTP.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `tracing` |
| Why | the tracer provider and exporter are created once at startup |
| Requires | `otel` |
| Flags | startup-consumed |

## `observability.tracing.exporter` {#observability-tracing-exporter}

Exporter selects the OTLP transport: "otlp-grpc" (default) or "otlp-http".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `tracing` |
| Why | the tracer provider and exporter are created once at startup |
| Requires | `otel` |
| Default | otlp-grpc |
| Flags | startup-consumed |
| Allowed values | `otlp-grpc`, `otlp-http` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | tracing enabled |

## `observability.tracing.insecure` {#observability-tracing-insecure}

Insecure sends spans over plaintext instead of TLS.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `tracing` |
| Why | the tracer provider and exporter are created once at startup |
| Requires | `otel` |
| Flags | startup-consumed |

## `observability.tracing.sample_ratio` {#observability-tracing-sample_ratio}

SampleRatio is the head-based sampling probability for root spans, in the range [0,1].

| | |
| --- | --- |
| Type | `float` |
| Lifecycle | `hot_reload` |
| Subsystem | `tracing` |
| Why | the stable ParentBased sampler delegates root decisions to an atomic ratio sampler updated at successful Publish; existing traces and parent decisions remain unchanged (#99) |
| Requires | `otel` |
| Default | 1 |
| Constraint | 0..1 |
| Zero/empty semantics | omitted defaults to 1.0; explicit zero disables sampling of new root traces |
| Active when | tracing enabled |

## `observability.tracing.service_name` {#observability-tracing-service_name}

ServiceName sets the OpenTelemetry resource service.name.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `tracing` |
| Why | the tracer provider and exporter are created once at startup |
| Requires | `otel` |
| Default | jul |
| Flags | startup-consumed |

## `plugins.*.abi` {#plugins-x-abi}

ABI selects the host contract the module is built against: "jul-abi/v1" (the default when empty) or "jul-abi/v2".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Allowed values | `jul-abi/v1`, `jul-abi/v2` |
| Constraint | exact enum; the module must declare the same ABI |
| Zero/empty semantics | omitted selects jul-abi/v1 |
| Active when | plugin configured |

## `plugins.*.allowed_hosts` {#plugins-x-allowed_hosts}

AllowedHosts is the allowlist of hosts the guest may fetch from when Fetch is granted.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.config.*` {#plugins-x-config-x}

Config is an arbitrary string map handed to the guest as a JSON object via the get_config host function.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.fetch` {#plugins-x-fetch}

Fetch grants the guarded outbound HTTP fetch host function.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.fetch_timeout` {#plugins-x-fetch_timeout}

FetchTimeout bounds a single outbound fetch.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 5s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.inline` {#plugins-x-inline}

Inline is the module bytes encoded as standard base64, an alternative to Path for self-contained configs.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.kv` {#plugins-x-kv}

KV grants access to the plugin key/value store host functions.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.kv_max_bytes` {#plugins-x-kv_max_bytes}

KVMaxBytes caps total stored bytes per plugin.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 1m |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.kv_max_entries` {#plugins-x-kv_max_entries}

KVMaxEntries caps distinct keys per plugin.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 1024 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 1024 |
| Active when | always |

## `plugins.*.max_fetch_response` {#plugins-x-max_fetch_response}

MaxFetchResponse caps a fetch response body.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 1m |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.max_instances` {#plugins-x-max_instances}

MaxInstances caps the plugin's live module instances, idle and in use.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 64 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 64 |
| Active when | always |

## `plugins.*.max_invocations` {#plugins-x-max_invocations}

MaxInvocations retires a pooled module instance after this many guest calls (WASM linear memory only grows, so an indefinitely reused instance accumulates unbounded heap).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 1000 |
| Active when | always |

## `plugins.*.max_request_body` {#plugins-x-max_request_body}

MaxRequestBody caps the request body the host buffers for a guest.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 1m |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.max_response_body` {#plugins-x-max_response_body}

MaxResponseBody caps the response body a guest may accumulate.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 8m |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.memory_limit` {#plugins-x-memory_limit}

MemoryLimit caps the guest's linear memory, rounded down to whole 64 KiB pages.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 16m |
| Constraint | zero, or at least 64 KiB; rounded down to whole 64 KiB pages with a maximum effective ceiling of 4 GiB |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.path` {#plugins-x-path}

Path is the filesystem path to the .wasm module.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.sha256` {#plugins-x-sha256}

SHA256 optionally pins the exact module bytes: 64 hexadecimal digits of their SHA-256.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `plugins.*.timeout` {#plugins-x-timeout}

Timeout bounds a single guest invocation.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | 100ms |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero applies the documented plugin default |
| Active when | always |

## `plugins.*.type` {#plugins-x-type}

Type is "middleware" (wraps a handler, may pass through) or "handler" (a terminal location action).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |
| Default | middleware |
| Allowed values | `middleware`, `handler` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | plugin configured |

## `quota_policies.*.burst` {#quota_policies-x-burst}

Burst is the aggregate token capacity across attached routes.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | quota policy is configured |

## `quota_policies.*.classes.*.per_caller.burst` {#quota_policies-x-classes-x-per_caller-burst}

Burst is the maximum accumulated request-token count.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.classes.*.per_caller.rate` {#quota_policies-x-classes-x-per_caller-rate}

Rate is the sustained number of requests allowed per second.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.classes.*.principals.*.domain` {#quota_policies-x-classes-x-principals-x-domain}

Domain scopes a principal authority independently of its display realm.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `quota_policies.*.classes.*.principals.*.issuer` {#quota_policies-x-classes-x-principals-x-issuer}

Issuer distinguishes JWT subjects from different trusted issuers.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `quota_policies.*.classes.*.principals.*.method` {#quota_policies-x-classes-x-principals-x-method}

Method is "basic", "jwt", or "forward".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Allowed values | `basic`, `forward`, `jwt` |
| Constraint | exact lowercase authentication method |
| Zero/empty semantics | required; there is no default |
| Active when | a class principal mapping is configured |

## `quota_policies.*.classes.*.principals.*.subject` {#quota_policies-x-classes-x-principals-x-subject}

Subject is the exact verified account or service identifier.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `quota_policies.*.classes.*.shared.burst` {#quota_policies-x-classes-x-shared-burst}

Burst is the maximum accumulated request-token count.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.classes.*.shared.rate` {#quota_policies-x-classes-x-shared-rate}

Rate is the sustained number of requests allowed per second.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.max_callers` {#quota_policies-x-max_callers}

MaxCallers bounds each per-class and per-operation caller store.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..4096 callers per class and operation; combined enforcement and observation caller stores are capped at 32768 entries per policy |
| Zero/empty semantics | required; zero is invalid |
| Active when | quota policy is configured |

## `quota_policies.*.mode` {#quota_policies-x-mode}

Mode is "enforce" (reject over-budget requests) or "observe" (measure counterfactual denials while allowing requests).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Allowed values | `enforce`, `observe` |
| Constraint | exact lowercase enforce or observe |
| Zero/empty semantics | required; there is no default |
| Active when | quota policy is configured |

## `quota_policies.*.operations.*.max_in_flight` {#quota_policies-x-operations-x-max_in_flight}

MaxInFlight is an optional hard cap on concurrent requests admitted to this operation.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 0..1000000 concurrent HTTP operations; total configured operation capacity per policy must not exceed 10000000 |
| Zero/empty semantics | omitted/zero disables the operation in-flight cap |
| Active when | an operation is configured |

## `quota_policies.*.operations.*.max_in_flight_per_caller` {#quota_policies-x-operations-x-max_in_flight_per_caller}

MaxInFlightPerCaller optionally bounds concurrent operation work for one verified principal or canonical client address.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 0..max_in_flight |
| Zero/empty semantics | omitted/zero disables the per-caller operation in-flight cap |
| Active when | an operation is configured |

## `quota_policies.*.operations.*.per_caller.burst` {#quota_policies-x-operations-x-per_caller-burst}

Burst is the maximum accumulated request-token count.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.operations.*.per_caller.rate` {#quota_policies-x-operations-x-per_caller-rate}

Rate is the sustained number of requests allowed per second.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.operations.*.shared.burst` {#quota_policies-x-operations-x-shared-burst}

Burst is the maximum accumulated request-token count.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.operations.*.shared.rate` {#quota_policies-x-operations-x-shared-rate}

Rate is the sustained number of requests allowed per second.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | a quota class or operation is configured |

## `quota_policies.*.pools.*.cidrs` {#quota_policies-x-pools-x-cidrs}

CIDRs are canonical IPv4 or IPv6 prefixes; longest prefix wins.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `quota_policies.*.pools.*.class` {#quota_policies-x-pools-x-class}

Class is the non-public class assigned to matching addresses.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `quota_policies.*.rate` {#quota_policies-x-rate}

Rate is the aggregate sustained request rate across attached routes.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| Constraint | 1..1000000000 requests per second |
| Zero/empty semantics | required; zero is invalid |
| Active when | quota policy is configured |

## `rate_limit.burst` {#rate_limit-burst}

Burst is the maximum momentary burst above Rate.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |
| Constraint | at least rate |
| Zero/empty semantics | omitted/zero defaults to rate |
| Active when | rate limit enabled |

## `rate_limit.enabled` {#rate_limit-enabled}

Enabled turns on request rate limiting.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |

## `rate_limit.key` {#rate_limit-key}

Key selects the bucket identity: "ip" (client address, the default), "header:<Name>" (a request header value), or "jwt:<claim>" (a validated JWT claim once auth is configured).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |
| Default | ip |
| Constraint | ip, header:<Name>, or jwt:<claim> |
| Zero/empty semantics | omitted defaults to ip |
| Active when | rate limit enabled |

## `rate_limit.max_conns` {#rate_limit-max_conns}

MaxConns caps concurrent connections per listener (0 = unlimited).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the stable listener-owned connection admission limiter publishes the effective cap at reload Publish; admitted connections are never terminated (#106) |
| Constraint | non-negative |
| Zero/empty semantics | 0 means unlimited |
| Active when | global rate limit enabled |

## `rate_limit.rate` {#rate_limit-rate}

Rate is the sustained requests/second allowed per key.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |
| Constraint | positive |
| Zero/empty semantics | no valid zero while enabled |
| Active when | rate limit enabled |

## `servers.*.access_log` {#servers-x-access_log}

AccessLog overrides the global access-log destination for this server block.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `ignored_deprecated` |
| Subsystem | `access_log` |
| Why | superseded by observability.access_log; no runtime consumer reads it |
| Flags | deprecated, ignored |

## `servers.*.client_address.forwarded_headers` {#servers-x-client_address-forwarded_headers}

ForwardedHeaders is the ordered preference of forwarding headers: "forwarded" (RFC 7239) and "x-forwarded-for".

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `client_address` |
| Why | the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish |
| Default | [forwarded, x-forwarded-for] |
| Allowed values | `forwarded`, `x-forwarded-for` |
| Constraint | ordered list of exact lowercase enum values, each listed at most once |
| Zero/empty semantics | omitted defaults to [forwarded, x-forwarded-for]; an explicitly empty list disables every forwarding header |
| Active when | the listener trusts at least one proxy |

## `servers.*.client_address.max_hops` {#servers-x-client_address-max_hops}

MaxHops bounds how many asserted hops a chain may carry.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `client_address` |
| Why | the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish |
| Default | 16 |
| Constraint | non-negative, at most 255 |
| Zero/empty semantics | 0 selects the default of 16 |
| Active when | the listener trusts at least one proxy |

## `servers.*.client_address.trusted_proxies` {#servers-x-client_address-trusted_proxies}

TrustedProxies lists the CIDR prefixes (or bare addresses, meaning a single host) whose forwarding headers are believed.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `client_address` |
| Why | the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish |
| Constraint | IP addresses or canonical CIDR prefixes with host bits clear; no hostnames and no shorthands |
| Zero/empty semantics | omitted or empty trusts no proxy, so forwarding headers are never read |
| Active when | always |

## `servers.*.client_max_body_size` {#servers-x-client_max_body_size}

Limits and timeouts (per-server defaults; locations may override).

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `server_limits` |
| Why | the handler reads the effective limit per request |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 1 MiB |
| Active when | always |

## `servers.*.error_log` {#servers-x-error_log}

ErrorLog overrides the global legacy error-log destination for this server block.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `ignored_deprecated` |
| Subsystem | `error_log` |
| Why | structured process logs are written to stderr; no runtime consumer reads it |
| Flags | deprecated, ignored |

## `servers.*.error_pages.*` {#servers-x-error_pages-x}

ErrorPages maps a status code to a file path or redirect URL.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `error_pages` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.h2c` {#servers-x-h2c}

H2C enables cleartext HTTP/2 (h2c) on this listener so native gRPC and other HTTP/2 clients can connect without TLS, in addition to HTTP/1.1.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `h2c` |
| Why | h2c is negotiated by the plaintext listener created at bind time |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.http3.alt_svc_max_age` {#servers-x-http3-alt_svc_max_age}

AltSvcMaxAge is the Alt-Svc advertisement lifetime in seconds (the "ma" field), i.e. how long a client may keep using HTTP/3 before re-checking.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `http3` |
| Why | the Alt-Svc advertisement is a per-listener atomic state (DynamicAltSvc) updated in place on each successful reload, without rebinding the TCP or UDP listener (#161) |
| Requires | `http3` |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 86400 |
| Active when | HTTP/3 enabled |

## `servers.*.http3.enabled` {#servers-x-http3-enabled}

Enabled starts a parallel HTTP/3 (QUIC) listener for this server block.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `http3` |
| Why | the QUIC listener is created when the address binds |
| Requires | `http3` |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.idle_timeout` {#servers-x-idle_timeout}

IdleTimeout closes an idle keep-alive connection after this period.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `new_listener_only` |
| Subsystem | `listener_timeouts` |
| Why | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| Flags | conditional |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 60s |
| Active when | always |

## `servers.*.listen` {#servers-x-listen}

Listen is the bind address (host:port) this server block accepts connections on.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `new_listener_only` |
| Subsystem | `listener` |
| Why | moving to a different address binds a new socket; the old address is drained |
| Flags | conditional |

## `servers.*.locations.*.admission_policy` {#servers-x-locations-x-admission_policy}

AdmissionPolicy opts this location into an early attempt and in-flight policy.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `admission` |
| Why | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |

## `servers.*.locations.*.agent_traffic` {#servers-x-locations-x-agent_traffic}

AgentTraffic optionally attaches a named browser-agent traffic policy.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `agent_traffic` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.allow_hidden` {#servers-x-locations-x-allow_hidden}

AllowHidden permits serving dotfiles and other hidden paths from the document root.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.auth.allow` {#servers-x-locations-x-auth-allow}

Allow and Deny are CIDR allow/deny lists evaluated before any credential check.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.basic.file` {#servers-x-locations-x-auth-basic-file}

File is the path to an htpasswd file with bcrypt-hashed passwords.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.basic.realm` {#servers-x-locations-x-auth-basic-realm}

Realm is the authentication realm presented in the challenge.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |
| Default | Restricted |

## `servers.*.locations.*.auth.deny` {#servers-x-locations-x-auth-deny}

Deny is a CIDR list evaluated before any credential check; a matching client is rejected outright.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.forward_auth.auth_response_headers` {#servers-x-locations-x-auth-forward_auth-auth_response_headers}

AuthResponseHeaders lists response headers copied from the auth endpoint onto the upstream request when the decision is allow.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.forward_auth.timeout` {#servers-x-locations-x-auth-forward_auth-timeout}

Timeout bounds one forward-auth subrequest.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |
| Default | 10s |
| Constraint | 0s to 60s |
| Zero/empty semantics | omitted/zero means 10s |
| Active when | forward_auth configured |

## `servers.*.locations.*.auth.forward_auth.url` {#servers-x-locations-x-auth-forward_auth-url}

URL receives a subrequest carrying the original request's method, path, and headers.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.jwt.algorithms` {#servers-x-locations-x-auth-jwt-algorithms}

Algorithms is the allow-list of accepted signing algorithms.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.jwt.audience` {#servers-x-locations-x-auth-jwt-audience}

Audience, when set, must be present in the token's "aud" claim.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.jwt.issuer` {#servers-x-locations-x-auth-jwt-issuer}

Issuer, when set, must equal the token's "iss" claim.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.jwt.jwks_url` {#servers-x-locations-x-auth-jwt-jwks_url}

JWKSURL is the JSON Web Key Set endpoint serving the issuer's public keys.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.jwt.timeout` {#servers-x-locations-x-auth-jwt-timeout}

Timeout bounds one JWKS fetch.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |
| Default | 10s |
| Constraint | 0s to 60s |
| Zero/empty semantics | omitted/zero means 10s |
| Active when | jwt configured |

## `servers.*.locations.*.auth.quota_principal.domain` {#servers-x-locations-x-auth-quota_principal-domain}

Domain identifies the independently configured authentication authority.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.auth.quota_principal.response_header` {#servers-x-locations-x-auth-quota_principal-response_header}

ResponseHeader selects the identity field in an allowed forward-auth response; it is ignored for Basic and JWT.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `auth` |
| Why | auth modifiers are rebuilt around each location action on every successful reload |

## `servers.*.locations.*.backend_tls.ca_file` {#servers-x-locations-x-backend_tls-ca_file}

CAFile is a PEM bundle of trust roots.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| Flags | secret |

## `servers.*.locations.*.backend_tls.ca_mode` {#servers-x-locations-x-backend_tls-ca_mode}

CAMode is "system" (default), "system_and_file" or "file_only".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| Default | system |
| Allowed values | `system`, `system_and_file`, `file_only` |
| Constraint | exact lowercase enum; never inferred from the presence of ca_file |
| Zero/empty semantics | omitted means system roots only |
| Active when | the backend is reached over TLS |

## `servers.*.locations.*.backend_tls.client_cert` {#servers-x-locations-x-backend_tls-client_cert}

ClientCert and ClientKey are the client certificate presented to the backend (mutual TLS).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| Flags | secret |

## `servers.*.locations.*.backend_tls.client_key` {#servers-x-locations-x-backend_tls-client_key}

ClientKey is the private key paired with client_cert for backend mutual TLS; both are required together.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| Flags | secret |

## `servers.*.locations.*.backend_tls.insecure_skip_verify` {#servers-x-locations-x-backend_tls-insecure_skip_verify}

InsecureSkipVerify disables backend certificate verification.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |

## `servers.*.locations.*.backend_tls.min_version` {#servers-x-locations-x-backend_tls-min_version}

MinVersion is "1.2" (default) or "1.3".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| Default | 1.2 |
| Allowed values | `1.2`, `1.3` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to 1.2, matching Go's client default |
| Active when | the backend is reached over TLS |

## `servers.*.locations.*.backend_tls.peer_identities` {#servers-x-locations-x-backend_tls-peer_identities}

PeerIdentities are prefixed identities ("dns:name", "uri:spiffe://...") matched against the backend certificate after standard verification.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| Constraint | prefixed identities: dns:<name> or uri:<uri>; ORed, matched after standard verification, never by regex or substring |
| Zero/empty semantics | omitted or empty applies standard chain and name verification only |
| Active when | the backend is reached over TLS and insecure_skip_verify is false |

## `servers.*.locations.*.backend_tls.server_name` {#servers-x-locations-x-backend_tls-server_name}

ServerName overrides the verified identity and the SNI value.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |

## `servers.*.locations.*.cache` {#servers-x-locations-x-cache}

Caching toggle for this location (requires [cache].enabled).

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |

## `servers.*.locations.*.cache_control` {#servers-x-locations-x-cache_control}

CacheControl sets a fixed Cache-Control response header value for this location.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.cache_policy.bypass_any_cookie` {#servers-x-locations-x-cache_policy-bypass_any_cookie}

BypassAnyCookie causes any request carrying a Cookie header to bypass both cache lookup and cache storage; cannot be combined with bypass_cookies.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Constraint | must not be true when bypass_cookies is non-empty |
| Zero/empty semantics | omitted or false disables any-cookie bypass |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.cache_policy.bypass_cookies` {#servers-x-locations-x-cache_policy-bypass_cookies}

BypassCookies lists literal request cookie names (1..32 names, each a 1..128-byte HTTP token matched case-insensitively) that cause a request to bypass both cache lookup and cache storage.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Constraint | at most 32 unique (case-insensitive) 1..128-byte RFC 6265 / RFC 9110 cookie-name tokens; must not be combined with bypass_any_cookie = true |
| Zero/empty semantics | omitted or empty disables selected-cookie bypass |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.cache_policy.default_ttl` {#servers-x-locations-x-cache_policy-default_ttl}

DefaultTTL overrides [cache].default_ttl for this route when origin freshness (CDN-Cache-Control / Cache-Control s-maxage or max-age, or Expires) is absent; omitted inherits [cache].default_ttl and explicit "0s" disables gateway fallback freshness on this route.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Constraint | non-negative when present; must not exceed max_ttl when both are set on the same route |
| Zero/empty semantics | omitted inherits cache.default_ttl; explicit "0s" disables gateway fallback freshness on this route |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.cache_policy.max_ttl` {#servers-x-locations-x-cache_policy-max_ttl}

MaxTTL caps the computed freshness lifetime (from origin directives or gateway default_ttl) on this route; omitted applies no route cap and explicit "0s" caps fresh lifetime to zero.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Constraint | non-negative when present; must not be less than default_ttl when both are set on the same route |
| Zero/empty semantics | omitted applies no route freshness cap; explicit "0s" caps fresh lifetime to zero |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.cache_policy.reload_policy` {#servers-x-locations-x-cache_policy-reload_policy}

ReloadPolicy overrides [cache].reload_policy ("retain" or "invalidate") for this route when its target, action, upstream, or route definition changes across a reload or restart (#624 / CACHE-OPS-04).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Allowed values | `retain`, `invalidate` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted inherits cache.reload_policy |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.cache_policy.stale_if_error` {#servers-x-locations-x-cache_policy-stale_if_error}

StaleIfError overrides [cache].stale_if_error for this route when the origin response omits stale-if-error; omitted inherits [cache].stale_if_error and explicit "0s" disables gateway fallback stale-if-error on this route.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Constraint | non-negative when present |
| Zero/empty semantics | omitted inherits cache.stale_if_error; explicit "0s" disables gateway fallback stale-if-error on this route |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.cache_policy.stale_while_revalidate` {#servers-x-locations-x-cache_policy-stale_while_revalidate}

StaleWhileRevalidate overrides [cache].stale_while_revalidate for this route when the origin response omits stale-while-revalidate; omitted inherits [cache].stale_while_revalidate and explicit "0s" disables gateway fallback stale-while-revalidate on this route.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cache` |
| Why | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| Constraint | non-negative when present |
| Zero/empty semantics | omitted inherits cache.stale_while_revalidate; explicit "0s" disables gateway fallback stale-while-revalidate on this route |
| Active when | cache.enabled = true and servers[].locations[].cache = true |

## `servers.*.locations.*.client_max_body_size` {#servers-x-locations-x-client_max_body_size}

ClientMaxBodySize overrides the server default for this location.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `server_limits` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative |
| Zero/empty semantics | 0 inherits the server value |
| Active when | always |

## `servers.*.locations.*.cors.allow_credentials` {#servers-x-locations-x-cors-allow_credentials}

AllowCredentials emits Access-Control-Allow-Credentials: true on a granted response.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.cors.allowed_headers` {#servers-x-locations-x-cors-allowed_headers}

AllowedHeaders governs preflight approval only.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.cors.allowed_methods` {#servers-x-locations-x-cors-allowed_methods}

AllowedMethods governs preflight approval only, never ordinary requests (that is match.methods).

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Default | [GET, HEAD, POST] |

## `servers.*.locations.*.cors.allowed_origins` {#servers-x-locations-x-cors-allowed_origins}

AllowedOrigins is required when Enabled.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | exact scheme://host[:port] origins (no path, no explicitly-written default port), or exactly ["*"], which is unconditional and forbids any other entry or allow_credentials; at most 64 entries, 256 bytes each |
| Zero/empty semantics | required when enabled = true; there is no default |
| Active when | location configured |

## `servers.*.locations.*.cors.enabled` {#servers-x-locations-x-cors-enabled}

Enabled turns on this location's CORS policy.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.cors.exposed_headers` {#servers-x-locations-x-cors-exposed_headers}

ExposedHeaders is emitted as Access-Control-Expose-Headers on a granted response.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.cors.max_age` {#servers-x-locations-x-cors-max_age}

MaxAge is Access-Control-Max-Age, in whole seconds, 0 to 24h.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `cors` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | whole seconds only; 0 to 24h |
| Zero/empty semantics | omitted emits no Access-Control-Max-Age header; "0s" is legal and emits 0 |
| Active when | cors.enabled = true |

## `servers.*.locations.*.deny` {#servers-x-locations-x-deny}

Deny rejects matching requests with 403.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `access_control` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.directory_listing` {#servers-x-locations-x-directory_listing}

DirectoryListing serves an auto-generated index when a directory has no index file.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.download_pacing_post` {#servers-x-locations-x-download_pacing_post}

Opt POST responses on this static or non-gRPC proxy route into the shared download budget without changing route methods.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | POST eligibility is published with the handler generation under the download pacing selection fence |
| Constraint | true or false; true requires a static or non-gRPC proxy route without plugins |
| Zero/empty semantics | omitted defaults to false |
| Active when | download pacing enabled |

## `servers.*.locations.*.download_pacing_subpool` {#servers-x-locations-x-download_pacing_subpool}

Bind opted-in responses on this route to a configured named download pacing subpool.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `download_pacing` |
| Why | the route's child selection is published with the serving generation; affected route requests are fenced while bindings change |
| Constraint | empty or a canonical configured download subpool name |
| Zero/empty semantics | omitted/empty uses the shared parent budget |
| Active when | download pacing enabled |

## `servers.*.locations.*.expires` {#servers-x-locations-x-expires}

Expires applies a response-time expiration policy to NGINX-compatible successful statuses.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `headers` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | signed whole seconds; mutually exclusive with cache_control |
| Zero/empty semantics | omitted disables; explicit zero emits max-age=0; negative emits no-cache |
| Active when | configured, on NGINX-compatible expiration statuses |

## `servers.*.locations.*.fastcgi_params.*` {#servers-x-locations-x-fastcgi_params-x}

FastCGIParams are additional FastCGI protocol parameters passed to the backend.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `fastcgi` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.fastcgi_pass` {#servers-x-locations-x-fastcgi_pass}

FastCGI / uWSGI.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `fastcgi` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.grpc` {#servers-x-locations-x-grpc}

GRPC turns the proxy_pass into a native gRPC / HTTP-2 passthrough: the request is forwarded end-to-end over HTTP/2 (preserving trailers such as grpc-status) with response buffering disabled so streaming frames flush immediately.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.descriptor_set` {#servers-x-locations-x-grpc_transcode-descriptor_set}

DescriptorSet is the path to a protoc-generated FileDescriptorSet (protoc --descriptor_set_out with --include_imports).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.max_message_size` {#servers-x-locations-x-grpc_transcode-max_message_size}

MaxMessageSize caps a single encoded message (a JSON request frame or a gRPC reply).

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |
| Default | 4m |
| Constraint | non-negative |
| Zero/empty semantics | 0 applies the 4 MiB default |
| Active when | always |

## `servers.*.locations.*.grpc_transcode.preserve_proto_field_names` {#servers-x-locations-x-grpc_transcode-preserve_proto_field_names}

PreserveNames keeps original proto field names in JSON output instead of the default lowerCamelCase.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |
| Default | false |

## `servers.*.locations.*.grpc_transcode.stream_mode` {#servers-x-locations-x-grpc_transcode-stream_mode}

StreamMode selects the wire framing for streamed responses: "ndjson" (newline-delimited JSON objects, the default) or "sse" (Server-Sent Events).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |
| Default | ndjson |
| Allowed values | `ndjson`, `sse` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | transcoder configured |

## `servers.*.locations.*.grpc_transcode.streaming` {#servers-x-locations-x-grpc_transcode-streaming}

Streaming enables transcoding of streaming methods (server-streaming, client-streaming, and bidirectional).

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.target` {#servers-x-locations-x-grpc_transcode-target}

Target is the gRPC backend: an upstream name or a concrete "host:port".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.tls` {#servers-x-locations-x-grpc_transcode-tls}

TLS dials the backend over TLS; otherwise plaintext HTTP/2 (h2c).

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.unary_mapping.descriptor_sha256` {#servers-x-locations-x-grpc_transcode-unary_mapping-descriptor_sha256}

DescriptorSHA256 is the deterministic identity of the file-backed descriptors.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.unary_mapping.from_rpc` {#servers-x-locations-x-grpc_transcode-unary_mapping-from_rpc}

FromRPC is the reviewed original fully qualified protobuf method name.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.unary_mapping.method` {#servers-x-locations-x-grpc_transcode-unary_mapping-method}

Method is the existing binding's exact HTTP verb.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.unary_mapping.path` {#servers-x-locations-x-grpc_transcode-unary_mapping-path}

Path is the existing binding's literal HTTP path.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.unary_mapping.to_rpc` {#servers-x-locations-x-grpc_transcode-unary_mapping-to_rpc}

ToRPC is a compatible unary method name in the same descriptor set.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.grpc_transcode.use_reflection` {#servers-x-locations-x-grpc_transcode-use_reflection}

UseReflection fetches descriptors from the backend via gRPC server reflection instead of reading a DescriptorSet file.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `grpc_transcode` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Requires | `grpc` |

## `servers.*.locations.*.headers.*` {#servers-x-locations-x-headers-x}

Headers added/overridden on the upstream request.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `headers` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.index` {#servers-x-locations-x-index}

Index lists filenames tried, in order, when a request resolves to a directory.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.match.headers.*.name` {#servers-x-locations-x-match-headers-x-name}

Name is the field name, canonicalized with textproto.CanonicalMIMEHeaderKey when the router compiles it, so lookup is case-insensitive as HTTP requires.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | RFC 9110 field-name token, canonicalized for lookup; Host and :-prefixed pseudo-headers rejected; Forwarded/X-Forwarded-*/RFC 9440 names require client_address.trusted_proxies on the listener |
| Zero/empty semantics | required; there is no default |
| Active when | a match.headers entry is present |

## `servers.*.locations.*.match.headers.*.op` {#servers-x-locations-x-match-headers-x-op}

Op is "present", "exact" or "regex".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `exact`, `present`, `regex` |
| Constraint | exact lowercase enum; value is required for exact and regex and forbidden for present |
| Zero/empty semantics | required; there is no default |
| Active when | a match.headers entry is present |

## `servers.*.locations.*.match.headers.*.value` {#servers-x-locations-x-match-headers-x-value}

Value is required for "exact" and "regex" and forbidden for "present".

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 1 KiB; an unanchored RE2 pattern of at most 512 bytes when op = regex, with at most 8 regex predicates per location |
| Zero/empty semantics | omitted and explicitly empty are different: omitted is only legal for op = present, and an empty value matches only a present-but-empty field |
| Active when | op is exact or regex |

## `servers.*.locations.*.match.methods` {#servers-x-locations-x-match-methods}

Methods is the OR-set of request methods the location accepts, compared byte-exactly against r.Method.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 16 distinct RFC 9110 method tokens, compared byte-exactly; a lowercase spelling of an IANA-registered method and CONNECT are rejected; listing GET also matches HEAD |
| Zero/empty semantics | omitted leaves the method unconstrained; an explicitly empty list is an error, because it is a route that can never match |
| Active when | location configured |

## `servers.*.locations.*.match.path` {#servers-x-locations-x-match-path}

Path is the request path pattern compared according to match.type.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.match.query.*.name` {#servers-x-locations-x-match-query-x-name}

Name is the parameter name, compared after percent-decoding.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-empty, at most 1 KiB, compared after percent-decoding |
| Zero/empty semantics | required; there is no default |
| Active when | a match.query entry is present |

## `servers.*.locations.*.match.query.*.op` {#servers-x-locations-x-match-query-x-op}

Op is "present" or "exact".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `exact`, `present` |
| Constraint | exact lowercase enum; value is required for exact and forbidden for present. There is no regex operator for query parameters |
| Zero/empty semantics | required; there is no default |
| Active when | a match.query entry is present |

## `servers.*.locations.*.match.query.*.value` {#servers-x-locations-x-match-query-x-value}

Value is required for "exact" and forbidden for "present".

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 1 KiB, compared after percent-decoding |
| Zero/empty semantics | omitted and explicitly empty are different: omitted is only legal for op = present, and an empty value matches ?x and ?x= |
| Active when | op is exact |

## `servers.*.locations.*.match.type` {#servers-x-locations-x-match-type}

Type is one of "exact", "prefix", or "regex".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `exact`, `prefix`, `regex` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | location configured |

## `servers.*.locations.*.mime.default_type` {#servers-x-locations-x-mime-default_type}

DefaultType is the media type for unmapped files; empty inherits.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | valid media type, at most 256 bytes, no CR/LF |
| Zero/empty semantics | empty inherits; no policy retains native MIME behavior |
| Active when | static serving |

## `servers.*.locations.*.mime.types.*` {#servers-x-locations-x-mime-types-x}

Types replaces the inherited extension table.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 4096 lowercase dotted extensions (2..64 bytes) mapped to valid media types (at most 256 bytes, no CR/LF) |
| Zero/empty semantics | omitted inherits; explicit empty map clears inherited extension table |
| Active when | static serving |

## `servers.*.locations.*.plugin` {#servers-x-locations-x-plugin}

Plugin names a handler plugin that serves this location as its action (mutually exclusive with root/proxy_pass/etc.).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `servers.*.locations.*.plugins` {#servers-x-locations-x-plugins}

Plugins lists middleware plugin names applied to this location, composed around the action (after any server-level plugins, outermost first).

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `servers.*.locations.*.proxy_buffering` {#servers-x-locations-x-proxy_buffering}

Reverse proxy.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_pass` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | only explicit false on a proxy location |
| Zero/empty semantics | omitted retains native automatic flush policy; false flushes each write immediately |
| Active when | proxy location |

## `servers.*.locations.*.proxy_connect_timeout` {#servers-x-locations-x-proxy_connect_timeout}

ProxyConnectTimeout bounds dialing the backend for this location.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_timeouts` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative |
| Zero/empty semantics | zero uses the runtime/default transport behavior |
| Active when | always |

## `servers.*.locations.*.proxy_pass` {#servers-x-locations-x-proxy_pass}

ProxyPass names an upstream or a concrete HTTP(S) backend URL.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_pass` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.proxy_read_timeout` {#servers-x-locations-x-proxy_read_timeout}

ProxyReadTimeout bounds reading the backend's response for this location.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_timeouts` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative |
| Zero/empty semantics | zero uses the runtime/default transport behavior |
| Active when | always |

## `servers.*.locations.*.proxy_retries` {#servers-x-locations-x-proxy_retries}

ProxyRetries caps the number of retry attempts for idempotent requests against other backends on connection failure.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_retries` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative |
| Zero/empty semantics | 0 disables retry |
| Active when | always |

## `servers.*.locations.*.proxy_send_timeout` {#servers-x-locations-x-proxy_send_timeout}

ProxySendTimeout bounds writing the request to the backend for this location.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_timeouts` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative |
| Zero/empty semantics | zero uses the runtime/default transport behavior |
| Active when | always |

## `servers.*.locations.*.quota_operation` {#servers-x-locations-x-quota_operation}

QuotaOperation adds the named operation's shared and per-caller ceilings.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `servers.*.locations.*.quota_policy` {#servers-x-locations-x-quota_policy}

QuotaPolicy opts this location into a process-local named application quota policy.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `quota` |
| Why | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |

## `servers.*.locations.*.rate_limit.burst` {#servers-x-locations-x-rate_limit-burst}

Burst is the maximum momentary burst above Rate.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |
| Constraint | at least rate |
| Zero/empty semantics | omitted/zero defaults to rate |
| Active when | rate limit enabled |

## `servers.*.locations.*.rate_limit.enabled` {#servers-x-locations-x-rate_limit-enabled}

Enabled turns on this location's rate-limit override.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |

## `servers.*.locations.*.rate_limit.key` {#servers-x-locations-x-rate_limit-key}

Key selects the bucket identity: "ip" (client address, the default), "header:<Name>" (a request header value), or "jwt:<claim>" (a validated JWT claim once auth is configured).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |
| Constraint | ip, header:<Name>, or jwt:<claim> |
| Zero/empty semantics | omitted defaults to ip |
| Active when | rate limit enabled |

## `servers.*.locations.*.rate_limit.max_conns` {#servers-x-locations-x-rate_limit-max_conns}

MaxConns caps concurrent connections per listener (0 = unlimited).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `validation_rejected_reserved` |
| Subsystem | `rate_limit` |
| Why | connection caps are listener-global; Validate rejects max_conns on a location override, so no running process can have consumed it |
| Flags | reserved |

## `servers.*.locations.*.rate_limit.rate` {#servers-x-locations-x-rate_limit-rate}

Rate is the sustained requests/second allowed per key.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `rate_limit` |
| Why | the rate-limiter store accepts a new policy on each successful reload |
| Constraint | positive |
| Zero/empty semantics | no valid zero while enabled |
| Active when | rate limit enabled |

## `servers.*.locations.*.redirect` {#servers-x-locations-x-redirect}

Redirect / return.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `redirect` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.require_client_cert` {#servers-x-locations-x-require_client_cert}

RequireClientCert rejects a request that arrives without a verified mTLS client certificate with 403, even when the server's tls.client_auth mode is "request" (which admits the connection at the handshake).

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `mtls` |
| Why | the per-request certificate requirement is enforced by the rebuilt handler tree; the handshake policy itself is listener-bound |

## `servers.*.locations.*.resilience.max_connections_per_backend` {#servers-x-locations-x-resilience-max_connections_per_backend}

MaxConnectionsPerBackend overrides the pool's socket bound for this route's transport.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is a property of the outbound transport, which is already rebuilt with the handler generation that owns it, so a changed value takes effect on the next successful reload; connections established under the previous bound follow that generation's drain boundary |
| Constraint | 0 to 100000 |
| Zero/empty semantics | omitted/zero inherits the pool value |
| Active when | HTTP proxy routes; not applicable to native gRPC or transcoding |

## `servers.*.locations.*.resilience.retry_attempts` {#servers-x-locations-x-resilience-retry_attempts}

RetryAttempts overrides the pool's attempt cap for this route.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0 to 100; must not be set together with the deprecated proxy_retries |
| Zero/empty semantics | omitted/zero inherits the pool value |
| Active when | always |

## `servers.*.locations.*.resilience.retry_backoff_initial` {#servers-x-locations-x-resilience-retry_backoff_initial}

RetryBackoffInitial overrides the pool's first backoff interval.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0s to 60s; must not exceed retry_backoff_max or retry_deadline |
| Zero/empty semantics | omitted/zero inherits the pool value |
| Active when | always |

## `servers.*.locations.*.resilience.retry_backoff_max` {#servers-x-locations-x-resilience-retry_backoff_max}

RetryBackoffMax overrides the pool's clamp on backoff growth.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0s to 60s; requires retry_backoff_initial |
| Zero/empty semantics | omitted/zero inherits the pool value |
| Active when | retry_backoff_initial > 0 |

## `servers.*.locations.*.resilience.retry_deadline` {#servers-x-locations-x-resilience-retry_deadline}

RetryDeadline overrides the pool's bound on the whole retry sequence.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0s to 5m |
| Zero/empty semantics | omitted/zero inherits the pool value |
| Active when | always |

## `servers.*.locations.*.resilience.retry_on` {#servers-x-locations-x-resilience-retry_on}

RetryOn overrides the pool's application-status retry list for this location.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Allowed values | `http_500`, `http_502`, `http_503`, `http_504`, `http_429` |
| Constraint | exact lowercase enum; no duplicate values |
| Zero/empty semantics | omitted inherits the pool retry_on list; an explicit empty list [] disables application-status retries for this location |
| Active when | HTTP proxy routes |

## `servers.*.locations.*.response_headers.*.name` {#servers-x-locations-x-response_headers-x-name}

Name is the response header field name the operation applies to.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `headers` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | RFC 9110 field-name token; hop-by-hop/framing names, Content-Encoding, and Vary/Access-Control-* under their §8a/§8b conditions are rejected |
| Zero/empty semantics | required; there is no default |
| Active when | a response_headers entry is present |

## `servers.*.locations.*.response_headers.*.op` {#servers-x-locations-x-response_headers-x-op}

Op is "add" (Header.Add), "set" (Header.Set) or "remove" (Header.Del).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `headers` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `add`, `remove`, `set` |
| Constraint | exact lowercase enum; value is required for add/set and forbidden for remove |
| Zero/empty semantics | required; there is no default |
| Active when | a response_headers entry is present |

## `servers.*.locations.*.response_headers.*.value` {#servers-x-locations-x-response_headers-x-value}

Value is required for "add"/"set" and forbidden for "remove".

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `headers` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 4 KiB; every byte must be RFC 9110 §5.5 VCHAR / SP / HTAB / obs-text |
| Zero/empty semantics | omitted and explicitly empty are different: omitted is only legal for op = remove, and an empty value emits an empty field value on add/set |
| Active when | op is add or set |

## `servers.*.locations.*.return` {#servers-x-locations-x-return}

Return is the bare HTTP status code this location responds with.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `return` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | 100..599 when set |
| Zero/empty semantics | 0 means no return action |
| Active when | always |

## `servers.*.locations.*.rewrites.*.flag` {#servers-x-locations-x-rewrites-x-flag}

Flag is one of "", "last", "break", "redirect", "permanent".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rewrites` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `last`, `break`, `redirect`, `permanent` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | non-empty |

## `servers.*.locations.*.rewrites.*.pattern` {#servers-x-locations-x-rewrites-x-pattern}

Pattern is the regular expression matched against the request path.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rewrites` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.rewrites.*.replacement` {#servers-x-locations-x-rewrites-x-replacement}

Replacement is the substitution text applied to a matched path.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `rewrites` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.root` {#servers-x-locations-x-root}

Static file serving.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `root` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.route_id` {#servers-x-locations-x-route_id}

RouteID is an optional, durable identifier for this location (ADR 0019 §4).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | 1 to 64 bytes; lowercase ASCII [a-z0-9_-]; first byte alphanumeric; present-and-empty invalid; globally unique across the configuration |
| Zero/empty semantics | omitted means no durable identity; the revision-scoped selector (listen, server_names, match_type, path, match_ordinal) plus base_version remains fully functional |
| Active when | always |

## `servers.*.locations.*.send_timeout` {#servers-x-locations-x-send_timeout}

SendTimeout overrides the server downstream write-inactivity timeout; omitted inherits and zero disables.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `listener_timeouts` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative when present |
| Zero/empty semantics | omitted inherits the server value; explicit zero disables downstream write inactivity deadlines |
| Active when | always |

## `servers.*.locations.*.sharing.audience_label` {#servers-x-locations-x-sharing-audience_label}

AudienceLabel is an optional short printable UTF-8 description of the intended audience (1..64 bytes, no control characters; never a user list).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | 1 to 64 bytes of printable UTF-8 with no control characters; present-and-empty is rejected; never a user list |
| Zero/empty semantics | omitted means no audience label is declared |
| Active when | sharing configured on a location with route_id |

## `servers.*.locations.*.sharing.external_enforcer` {#servers-x-locations-x-sharing-external_enforcer}

ExternalEnforcer names an external gate declared by the operator (1..64 bytes of printable UTF-8, no control characters, SD-12).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | 1 to 64 bytes of printable UTF-8 with no control characters; present-and-empty is rejected; rendered only as declared by the operator, not verified by Jul |
| Zero/empty semantics | omitted means no external enforcer is declared |
| Active when | sharing configured on a location with route_id |

## `servers.*.locations.*.sharing.mode` {#servers-x-locations-x-sharing-mode}

Mode is the declared sharing posture: "preview", "private_network", "restricted", or "public".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `routing` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `preview`, `private_network`, `restricted`, `public` |
| Constraint | exact lowercase enum; required when [servers.locations.sharing] is present and requires route_id on the same location |
| Zero/empty semantics | required when [servers.locations.sharing] is present; there is no default |
| Active when | sharing configured on a location with route_id |

## `servers.*.locations.*.try_files` {#servers-x-locations-x-try_files}

TryFiles lists candidate paths tried in order before falling back to the location's action.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `try_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.upload_admission_timeout` {#servers-x-locations-x-upload_admission_timeout}

Replace [upload_pacing] admission_timeout for this route's paced uploads; requires upload_pacing_methods.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers |
| Constraint | 0 < value <= 5s; requires upload_pacing_methods |
| Zero/empty semantics | omitted/zero inherits upload_pacing.admission_timeout |
| Active when | used for this route's paced uploads when upload pacing is enabled |

## `servers.*.locations.*.upload_max_duration` {#servers-x-locations-x-upload_max_duration}

Replace [upload_pacing] max_upload_duration for this route's paced uploads; requires upload_pacing_methods.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers |
| Constraint | 0 < value <= 168h; requires upload_pacing_methods |
| Zero/empty semantics | omitted/zero inherits upload_pacing.max_upload_duration |
| Active when | used for this route's paced uploads when upload pacing is enabled |

## `servers.*.locations.*.upload_pacing_methods` {#servers-x-locations-x-upload_pacing_methods}

Opt request bodies of the listed methods (POST, PUT, PATCH) on this non-gRPC HTTP proxy route into the shared upload budget without changing route methods.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | method eligibility is published with the handler generation under the upload pacing selection fence |

## `servers.*.locations.*.upload_pacing_subpool` {#servers-x-locations-x-upload_pacing_subpool}

Bind opted-in request bodies on this route to a configured named upload pacing subpool.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | the route's child selection is published with the serving generation; affected route requests are fenced while bindings change |
| Constraint | empty or a canonical configured upload subpool name |
| Zero/empty semantics | omitted/empty uses the shared parent budget |
| Active when | upload pacing enabled |

## `servers.*.locations.*.upload_read_stall_timeout` {#servers-x-locations-x-upload_read_stall_timeout}

Replace [upload_pacing] read_stall_timeout for this route's paced uploads; requires upload_pacing_methods.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers |
| Constraint | 0 < value <= 1h; requires upload_pacing_methods |
| Zero/empty semantics | omitted/zero inherits upload_pacing.read_stall_timeout |
| Active when | used for this route's paced uploads when upload pacing is enabled |

## `servers.*.locations.*.uwsgi_pass` {#servers-x-locations-x-uwsgi_pass}

UWSGIPass is the uWSGI backend address this location dispatches to.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `uwsgi` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.locations.*.waf.block_status` {#servers-x-locations-x-waf-block_status}

BlockStatus is the HTTP status returned when a request is blocked in "block" mode.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 100..599 effective |
| Zero/empty semantics | omitted/zero defaults to 403 |
| Active when | WAF enabled |

## `servers.*.locations.*.waf.blocking_paranoia` {#servers-x-locations-x-waf-blocking_paranoia}

BlockingParanoia sets the CRS blocking paranoia level (1–4) independently of DetectionParanoia when CRSEnabled is set.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 0 or 1..4; non-zero requires CRS and cannot conflict with legacy paranoia |
| Zero/empty semantics | 0 falls back to legacy paranoia or CRS default (1) |
| Active when | WAF enabled |

## `servers.*.locations.*.waf.crs_enabled` {#servers-x-locations-x-waf-crs_enabled}

CRSEnabled loads the embedded OWASP Core Rule Set with zero external setup (the rules ship inside the binary in builds with the "waf" tag).

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.detection_paranoia` {#servers-x-locations-x-waf-detection_paranoia}

DetectionParanoia sets the CRS detection paranoia level (1–4) when CRSEnabled is set, allowing higher-paranoia rules to execute and log without contributing to the blocking anomaly threshold.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 0 or 1..4; non-zero requires CRS and must be at least blocking_paranoia |
| Zero/empty semantics | 0 defaults to effective blocking_paranoia |
| Active when | WAF enabled |

## `servers.*.locations.*.waf.directives_files` {#servers-x-locations-x-waf-directives_files}

DirectivesFiles lists SecLang rule files to load, in order, after the CRS (when crs_enabled) and before InlineRules.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.enabled` {#servers-x-locations-x-waf-enabled}

Enabled turns the firewall on for the scope it appears in.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.created_at` {#servers-x-locations-x-waf-exceptions-x-created_at}

CreatedAt records the ISO-8601 date (YYYY-MM-DD) when the exception was created.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.fixtures` {#servers-x-locations-x-waf-exceptions-x-fixtures}

Fixtures lists synthetic regression fixture IDs associated with this exception.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.id` {#servers-x-locations-x-waf-exceptions-x-id}

ID is an optional stable operator identifier for this exception.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.methods` {#servers-x-locations-x-waf-exceptions-x-methods}

Methods restricts the exception to specific HTTP methods, e.g. POST or PUT.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Allowed values | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS` |
| Constraint | non-duplicate uppercase HTTP method tokens |
| Zero/empty semantics | omitted/empty applies the exception to all HTTP methods |
| Active when | WAF exception configured |

## `servers.*.locations.*.waf.exceptions.*.owner` {#servers-x-locations-x-waf-exceptions-x-owner}

Owner records the responsible team or operator handle for review.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.rationale` {#servers-x-locations-x-waf-exceptions-x-rationale}

Rationale records the bounded non-secret operator reason for the exception.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.reference` {#servers-x-locations-x-waf-exceptions-x-reference}

Reference records an issue, pull request, or change-management identifier.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.review_at` {#servers-x-locations-x-waf-exceptions-x-review_at}

ReviewAt records the ISO-8601 date (YYYY-MM-DD) when the exception is due for review; past-due dates emit a waf_exception_review_due lint warning.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.exceptions.*.rule_id` {#servers-x-locations-x-waf-exceptions-x-rule_id}

RuleID is the target CRS or custom rule identifier (e.g. 942100).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 1..99999999 excluding Jul reserved generated IDs 890000..900001 |
| Zero/empty semantics | 0 is rejected |
| Active when | WAF exception configured |

## `servers.*.locations.*.waf.exceptions.*.scope` {#servers-x-locations-x-waf-exceptions-x-scope}

Scope selects the exception breadth: "narrow_target" (default when target is set; removes only target from rule_id) or "rule_remove" (whole-rule removal on the selected policy scope).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Allowed values | `narrow_target`, `rule_remove` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to narrow_target when target is set or rule_remove otherwise |
| Active when | WAF exception configured |

## `servers.*.locations.*.waf.exceptions.*.target` {#servers-x-locations-x-waf-exceptions-x-target}

Target names the bounded variable and field excluded when scope is "narrow_target", e.g. ARGS:profile_bio or REQUEST_HEADERS:User-Agent.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | <COLLECTION>:<KEY> with COLLECTION in {ARGS, ARGS_GET, ARGS_POST, ARGS_NAMES, REQUEST_HEADERS, REQUEST_COOKIES} and 1..64 byte token key |
| Zero/empty semantics | required when scope is narrow_target; must be empty when scope is rule_remove |
| Active when | WAF exception configured |

## `servers.*.locations.*.waf.inline_rules` {#servers-x-locations-x-waf-inline_rules}

InlineRules is a SecLang snippet appended last (after files and the CRS).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.waf.mode` {#servers-x-locations-x-waf-mode}

Mode is "block" (default) — a rule interruption returns BlockStatus — or "detect", which records and logs the event but lets the request proceed.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Default | block |
| Allowed values | `block`, `detect` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | WAF enabled |

## `servers.*.locations.*.waf.paranoia` {#servers-x-locations-x-waf-paranoia}

Paranoia sets the CRS blocking paranoia level (1–4) when CRSEnabled is set.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 0 or 1..4; non-zero requires CRS |
| Zero/empty semantics | 0 selects the CRS default |
| Active when | WAF enabled |

## `servers.*.locations.*.waf.request_body_limit` {#servers-x-locations-x-waf-request_body_limit}

RequestBodyLimit caps how many request-body bytes are buffered for inspection.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Default | 128k |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 128 KiB |
| Active when | WAF enabled |

## `servers.*.locations.*.waf.response_body_check` {#servers-x-locations-x-waf-response_body_check}

ResponseBodyCheck enables inspection of text/plain, text/html and text/xml response bodies (phase 4) with or without CRS; false disables it.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `servers.*.locations.*.withdrawn` {#servers-x-locations-x-withdrawn}

Withdrawn enables the outermost per-location withdrawal gate (ADR 0026 #642 amendment, spec §8.4/§9.3).

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `access_control` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |

## `servers.*.max_header_bytes` {#servers-x-max_header_bytes}

MaxHeaderBytes caps the size of request headers (default 1 MiB).

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `new_listener_only` |
| Subsystem | `listener_limits` |
| Why | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| Default | 1m |
| Flags | conditional |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 1 MiB |
| Active when | always |

## `servers.*.mime.default_type` {#servers-x-mime-default_type}

DefaultType is the media type for unmapped files; empty inherits.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | valid media type, at most 256 bytes, no CR/LF |
| Zero/empty semantics | empty inherits; no policy retains native MIME behavior |
| Active when | static serving |

## `servers.*.mime.types.*` {#servers-x-mime-types-x}

Types replaces the inherited extension table.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `static_files` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | at most 4096 lowercase dotted extensions (2..64 bytes) mapped to valid media types (at most 256 bytes, no CR/LF) |
| Zero/empty semantics | omitted inherits; explicit empty map clears inherited extension table |
| Active when | static serving |

## `servers.*.name` {#servers-x-name}

Name is a descriptive label for this server block, used only in projections.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `server_identity` |
| Why | the block label appears only in configuration projections, which are rebuilt from the effective config on each reload |

## `servers.*.plugins` {#servers-x-plugins}

Plugins lists middleware plugin names applied to every location in this server, outermost first.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `plugins` |
| Why | the plugin set is rebuilt and re-instantiated on each successful reload |
| Requires | `wasm_plugins` |

## `servers.*.proxy_protocol` {#servers-x-proxy_protocol}

ProxyProtocol enables ingesting a HAProxy PROXY-protocol header from a TCP load balancer: "" (off) or "in".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `client_address` |
| Why | the PROXY-protocol wrapper is installed when the address binds, ahead of the TLS wrap, so it is fixed for the listener's lifetime |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.read_header_timeout` {#servers-x-read_header_timeout}

ReadHeaderTimeout bounds reading request headers for this server block.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `new_listener_only` |
| Subsystem | `listener_timeouts` |
| Why | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| Flags | conditional |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 10s |
| Active when | always |

## `servers.*.read_timeout` {#servers-x-read_timeout}

ReadTimeout bounds reading the full request for this server block.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `new_listener_only` |
| Subsystem | `listener_timeouts` |
| Why | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| Flags | conditional |
| Constraint | non-negative |
| Zero/empty semantics | zero disables the timeout |
| Active when | always |

## `servers.*.redirect_https` {#servers-x-redirect_https}

RedirectHTTPS, when set on an HTTP server block, issues a redirect to the equivalent HTTPS URL.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `server_redirect` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | `0`, `301`, `308` |
| Constraint | 0, 301, or 308 |
| Zero/empty semantics | 0 disables redirect |
| Active when | always |

## `servers.*.send_timeout` {#servers-x-send_timeout}

SendTimeout bounds stalled downstream writes; zero disables the inactivity deadline.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `listener_timeouts` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero disables downstream write inactivity deadlines |
| Active when | always |

## `servers.*.server_names` {#servers-x-server_names}

ServerNames lists the virtual-host names this server block matches, used for routing and TLS certificate selection.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `server_names` |
| Why | virtual-host routing uses the rebuilt handler tree; when the block terminates TLS the name set is also part of the listener's certificate identity and is compared by the bind-time gate |

## `servers.*.tls.acme.ca` {#servers-x-tls-acme-ca}

CA selects the directory: "letsencrypt", "letsencrypt-staging", or a full ACME directory URL.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| Requires | `acme` |
| Default | letsencrypt-staging |
| Flags | startup-consumed, per-address, conditional |
| Allowed values | `letsencrypt`, `letsencrypt-staging` |
| Constraint | letsencrypt, letsencrypt-staging, or an https directory URL |
| Zero/empty semantics | omitted defaults to letsencrypt-staging |
| Active when | ACME enabled |

## `servers.*.tls.acme.cache_dir` {#servers-x-tls-acme-cache_dir}

CacheDir is where issued certificates and account keys are stored.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| Requires | `acme` |
| Default | ./jul-data/certs |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.tls.acme.challenge` {#servers-x-tls-acme-challenge}

Challenge selects "http-01" (default), "tls-alpn-01", or "dns-01".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| Requires | `acme` |
| Default | http-01 |
| Flags | startup-consumed, per-address, conditional |
| Allowed values | `http-01`, `tls-alpn-01`, `dns-01` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | ACME enabled |

## `servers.*.tls.acme.dns_provider` {#servers-x-tls-acme-dns_provider}

DNSProvider must be "rfc2136" for DNS-01 and empty for other challenges.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.acme.domains` {#servers-x-tls-acme-domains}

Domains is the allow-list of hostnames to obtain certificates for.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| Requires | `acme` |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.tls.acme.email` {#servers-x-tls-acme-email}

Email is the ACME account contact address (required when enabled).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| Requires | `acme` |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.tls.acme.enabled` {#servers-x-tls-acme-enabled}

Enabled turns on automatic certificate management (ACME) for this listener.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| Requires | `acme` |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.tls.acme.ocsp_stapling` {#servers-x-tls-acme-ocsp_stapling}

OCSPStapling enables OCSP stapling for ACME-issued certificates so clients can verify revocation without a separate round-trip.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `acme` |
| Why | the process-lifetime ACME manager keeps a stable stapling wrapper whose atomic policy changes at Publish; no manager, account, cache, HostPolicy or listener is replaced (#106) |
| Requires | `acme` |
| Default | true |

## `servers.*.tls.acme.rfc2136.cname_delegations.*.observers` {#servers-x-tls-acme-rfc2136-cname_delegations-x-observers}

Observers are authoritative DNS endpoints for this challenge alias.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.acme.rfc2136.cname_delegations.*.target` {#servers-x-tls-acme-rfc2136-cname_delegations-x-target}

Target is the exact one-hop TXT owner inside the update zone.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.acme.rfc2136.observers` {#servers-x-tls-acme-rfc2136-observers}

Observers are CA-facing authoritative DNS endpoints, each as host:port.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.acme.rfc2136.poll_interval` {#servers-x-tls-acme-rfc2136-poll_interval}

PollInterval controls how often the authoritative server is queried.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |
| Constraint | 250ms to 30s and no greater than propagation_timeout |
| Zero/empty semantics | omitted/zero defaults to 2s |
| Active when | DNS-01 is enabled |

## `servers.*.tls.acme.rfc2136.propagation_timeout` {#servers-x-tls-acme-rfc2136-propagation_timeout}

PropagationTimeout bounds polling after the first authoritative DNS observation.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |
| Constraint | 1s to 15m |
| Zero/empty semantics | omitted/zero defaults to 2m |
| Active when | DNS-01 is enabled |

## `servers.*.tls.acme.rfc2136.server` {#servers-x-tls-acme-rfc2136-server}

Server is the authoritative DNS update endpoint, as host:port.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.acme.rfc2136.tsig_key_name` {#servers-x-tls-acme-rfc2136-tsig_key_name}

TSIGKeyName identifies the TSIG key authorized to update the zone.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.acme.rfc2136.tsig_secret` {#servers-x-tls-acme-rfc2136-tsig_secret}

TSIGSecret is a single environment or file reference to the base64 TSIG key.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager uses the credential resolved at startup |
| Requires | `acme` |
| Flags | startup-consumed, secret |

## `servers.*.tls.acme.rfc2136.zone` {#servers-x-tls-acme-rfc2136-zone}

Zone is the DNS zone containing the ACME challenge records.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `acme` |
| Why | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| Requires | `acme` |
| Flags | startup-consumed |

## `servers.*.tls.cert` {#servers-x-tls-cert}

Cert is the path to the PEM certificate file for static (non-ACME) TLS.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `tls` |
| Why | a candidate certificate provider is built and validated during Prepare and swapped atomically into the listener's existing dynamic provider at Publish, without rebinding (#100) |
| Flags | secret |

## `servers.*.tls.client_auth.ca_file` {#servers-x-tls-client_auth-ca_file}

CAFile is the PEM bundle of certificate authorities that client certificates are verified against.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `mtls` |
| Why | the client CA pool is loaded and validated during Prepare and swapped into the listener's client-auth holder at Publish; the fingerprint digests the file contents so an in-place rotation reloads (#486) |
| Flags | secret |

## `servers.*.tls.client_auth.crl_file` {#servers-x-tls-client_auth-crl_file}

CRLFile, when set, is a PEM- or DER-encoded certificate revocation list.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `mtls` |
| Why | the revocation list is loaded and signature-checked during Prepare and swapped into the listener's client-auth holder at Publish; the fingerprint digests the file contents so an in-place rotation reloads (#486) |
| Flags | secret |

## `servers.*.tls.client_auth.forward_certificate` {#servers-x-tls-client_auth-forward_certificate}

ForwardCertificate conveys the verified client certificate to backends with the RFC 9440 Client-Cert header: "none" (default), "leaf", or "chain" (which adds Client-Cert-Chain).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `mtls` |
| Why | the client-certificate forwarding mode is read when the handler tree is rebuilt |
| Default | none |

## `servers.*.tls.client_auth.mode` {#servers-x-tls-client_auth-mode}

Mode selects enforcement at the TLS handshake: "none" — off (the default).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `mtls` |
| Why | the client-certificate policy is a per-listener holder read by every handshake; a candidate is built during Prepare and swapped at Publish without rebinding (#486) |
| Default | none |
| Allowed values | `none`, `request`, `require` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | client_auth configured |

## `servers.*.tls.client_auth.verify_san` {#servers-x-tls-client_auth-verify_san}

VerifySAN, when non-empty, is an allow-list of subject alternative names (DNS name, URI, email, or IP).

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `mtls` |
| Why | the SAN allow-list is part of the client-auth holder swapped at Publish (#486) |

## `servers.*.tls.enabled` {#servers-x-tls-enabled}

Enabled turns on TLS termination for this server block.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `restart_required` |
| Subsystem | `tls` |
| Why | whether the listener terminates TLS is decided when the address binds |
| Flags | startup-consumed, per-address, conditional |

## `servers.*.tls.key` {#servers-x-tls-key}

Key is the path to the PEM private key file paired with cert.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `tls` |
| Why | a candidate certificate provider is built and validated during Prepare and swapped atomically into the listener's existing dynamic provider at Publish, without rebinding (#100) |
| Flags | secret |

## `servers.*.tls.min_version` {#servers-x-tls-min_version}

MinVersion is one of "1.2" or "1.3".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `restart_required` |
| Subsystem | `tls` |
| Why | the minimum protocol version is written into the listener's tls.Config at bind time |
| Flags | startup-consumed, per-address, conditional |
| Allowed values | `1.2`, `1.3` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | TLS enabled |

## `servers.*.write_timeout` {#servers-x-write_timeout}

WriteTimeout bounds writing the response for this server block.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `new_listener_only` |
| Subsystem | `listener_timeouts` |
| Why | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| Flags | conditional |
| Constraint | non-negative |
| Zero/empty semantics | zero disables the timeout |
| Active when | always |

## `stream.*.alpn_routes.*.protocols` {#stream-x-alpn_routes-x-protocols}

Protocols are complete, case-sensitive UTF-8 identifiers encoded verbatim, each 1–255 bytes.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Constraint | 1–64 distinct UTF-8 identifiers of 1–255 encoded bytes; complete case-sensitive match of any client offer |
| Zero/empty semantics | empty is rejected |
| Active when | TCP ALPN rules configured |

## `stream.*.alpn_routes.*.proxy_pass` {#stream-x-alpn_routes-x-proxy_pass}

ProxyPass is a named upstream or literal host:port selected by this rule.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Constraint | known upstream name or literal host:port |
| Zero/empty semantics | empty is rejected |
| Active when | TCP ALPN rules configured |

## `stream.*.alpn_routes.*.server_name` {#stream-x-alpn_routes-x-server_name}

ServerName is an exact, case-insensitive SNI name, or "*" for any/absent SNI.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Constraint | exact ASCII SNI name or *, 1–255 bytes; no surrounding whitespace or partial wildcard |
| Zero/empty semantics | empty is rejected |
| Active when | TCP ALPN rules configured |

## `stream.*.connect_timeout` {#stream-x-connect_timeout}

ConnectTimeout bounds dialing the backend.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Default | 10s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 10s |
| Active when | always |

## `stream.*.idle_timeout` {#stream-x-idle_timeout}

IdleTimeout closes a relayed connection/UDP session after this period with no traffic in either direction.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Default | 5m |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 5m |
| Active when | always |

## `stream.*.listen` {#stream-x-listen}

Listen is the bind address (host:port), e.g. "0.0.0.0:5432".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `new_listener_only` |
| Subsystem | `stream` |
| Why | an L4 listener is keyed by protocol and address; moving to a different address binds a new socket and retires the old one |
| Requires | `stream_proxy` |
| Flags | conditional |

## `stream.*.max_udp_sessions` {#stream-x-max_udp_sessions}

MaxUDPSessions caps the number of concurrent UDP sessions (one per client source address) a UDP listener tracks, bounding memory and backend sockets on the public internet where source addresses are cheap to spoof.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Default | 10000 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 10000 |
| Active when | always |

## `stream.*.protocol` {#stream-x-protocol}

Protocol is "tcp" (default) or "udp".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream reload binds the candidate protocol's listener before retiring the previous one; established connections and UDP sessions follow the retired listener's drain boundary while new traffic uses the candidate protocol |
| Requires | `stream_proxy` |
| Default | tcp |
| Allowed values | `tcp`, `udp` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | stream configured |

## `stream.*.proxy_pass` {#stream-x-proxy_pass}

ProxyPass is the default backend: a named upstream or a literal host:port.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |

## `stream.*.proxy_protocol` {#stream-x-proxy_protocol}

ProxyProtocol controls HAProxy PROXY-protocol handling (TCP only): "" (off), "in" (parse a header from the client), "out" (emit a v2 header to the backend), or "both".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |
| Allowed values | `in`, `out`, `both` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | non-empty |

## `stream.*.sni_routes.*` {#stream-x-sni_routes-x}

SNIRoutes maps a TLS server name (SNI host) to a backend (named upstream or host:port).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |

## `stream.*.tls_passthrough` {#stream-x-tls_passthrough}

TLSPassthrough documents that the listener forwards TLS unmodified.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |

## `stream.*.trusted_proxies` {#stream-x-trusted_proxies}

TrustedProxies lists the CIDR prefixes, or bare addresses meaning a single host, permitted to assert a client address with an inbound PROXY header.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `stream` |
| Why | the stream listener swaps its route pointer atomically on each successful reload |
| Requires | `stream_proxy` |

## `upload_pacing.admission_timeout` {#upload_pacing-admission_timeout}

AdmissionTimeout bounds the initial budget wait before any body read, automatic 100 Continue, or upstream payload forwarding.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds |
| Default | 250ms |
| Constraint | 0 < value <= 5s |
| Zero/empty semantics | omitted/zero selects 250ms |
| Active when | used when pacing is enabled |

## `upload_pacing.burst_bytes` {#upload_pacing-burst_bytes}

BurstBytes is the aggregate bucket capacity in request-body bytes.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence upload selections and disabled values are stored |
| Constraint | 0 or 65536..16777216 |
| Zero/empty semantics | omitted/zero is allowed only while disabled |
| Active when | validated when set; used when pacing is enabled |

## `upload_pacing.enabled` {#upload_pacing-enabled}

Enabled requests node-wide upload pacing.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | the process-owned upload budget is published with the handler generation; enable waits for in-flight unpaced body-bearing requests to finish |
| Constraint | true requires a positive rate and a burst of at least 65536 bytes |
| Zero/empty semantics | omitted/false leaves upload pacing disabled |
| Active when | always |

## `upload_pacing.lend_unused_capacity` {#upload_pacing-lend_unused_capacity}

LendUnusedCapacity configures lending of unused child capacity in this direction.

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | publishes the direction's scheduler mode; existing grants settle normally while new eligible work follows the selected lending policy |
| Constraint | true lends idle reserved upload capacity to competing eligible traffic |
| Zero/empty semantics | omitted/false keeps child capacity isolated |
| Active when | upload pacing enabled |

## `upload_pacing.max_upload_duration` {#upload_pacing-max_upload_duration}

MaxUploadDuration bounds the whole paced upload, including token waits, body reads and stalled upstream forwarding.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds |
| Default | 1h |
| Constraint | 0 < value <= 168h |
| Zero/empty semantics | omitted/zero selects 1h |
| Active when | used when pacing is enabled |

## `upload_pacing.rate_bytes_per_second` {#upload_pacing-rate_bytes_per_second}

RateBytesPerSecond is the sustained aggregate request-body byte rate.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence upload selections and disabled values are stored |
| Constraint | 0..1073741824 |
| Zero/empty semantics | omitted/zero is allowed only while disabled |
| Active when | validated when set; used when pacing is enabled |

## `upload_pacing.read_stall_timeout` {#upload_pacing-read_stall_timeout}

ReadStallTimeout bounds each wait for client bytes while a grant is held.

| | |
| --- | --- |
| Type | `duration` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds |
| Default | 60s |
| Constraint | 0 < value <= 1h |
| Zero/empty semantics | omitted/zero selects 60s |
| Active when | used when pacing is enabled |

## `upload_pacing.subpools.*.burst_bytes` {#upload_pacing-subpools-x-burst_bytes}

Maximum accumulated request-byte credit for this named upload subpool, bounded by the parent burst.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| Constraint | 65536..16777216 and no greater than the directional parent burst |
| Zero/empty semantics | required for every configured subpool |
| Active when | subpool configured |

## `upload_pacing.subpools.*.rate_bytes_per_second` {#upload_pacing-subpools-x-rate_bytes_per_second}

Sustained request-byte rate for this named upload subpool, bounded by the parent rate.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| Constraint | 1..1073741824 and no greater than the directional parent rate |
| Zero/empty semantics | required for every configured subpool |
| Active when | subpool configured |

## `upload_pacing.subpools.*.reserved_rate_bytes_per_second` {#upload_pacing-subpools-x-reserved_rate_bytes_per_second}

Minimum scheduler entitlement for this named upload subpool while lending is enabled, bounded by the pool maximum and parent rate.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upload_pacing` |
| Why | reservations publish with the parent scheduler and are active only when lending is enabled; retained tuning preserves pool identity |
| Constraint | 0..1073741824, no greater than the subpool or parent rate, and the sum must not exceed the parent rate |
| Zero/empty semantics | omitted/zero reserves no scheduler entitlement |
| Active when | subpool configured |

## `upstreams.*.backend_tls.ca_file` {#upstreams-x-backend_tls-ca_file}

CAFile is a PEM bundle of trust roots.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Flags | secret |

## `upstreams.*.backend_tls.ca_mode` {#upstreams-x-backend_tls-ca_mode}

CAMode is "system" (default), "system_and_file" or "file_only".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Default | system |
| Allowed values | `system`, `system_and_file`, `file_only` |
| Constraint | exact lowercase enum; never inferred from the presence of ca_file |
| Zero/empty semantics | omitted means system roots only |
| Active when | the backend is reached over TLS |

## `upstreams.*.backend_tls.client_cert` {#upstreams-x-backend_tls-client_cert}

ClientCert and ClientKey are the client certificate presented to the backend (mutual TLS).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Flags | secret |

## `upstreams.*.backend_tls.client_key` {#upstreams-x-backend_tls-client_key}

ClientKey is the private key paired with client_cert for backend mutual TLS; both are required together.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Flags | secret |

## `upstreams.*.backend_tls.insecure_skip_verify` {#upstreams-x-backend_tls-insecure_skip_verify}

InsecureSkipVerify disables backend certificate verification.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |

## `upstreams.*.backend_tls.min_version` {#upstreams-x-backend_tls-min_version}

MinVersion is "1.2" (default) or "1.3".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Default | 1.2 |
| Allowed values | `1.2`, `1.3` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to 1.2, matching Go's client default |
| Active when | the backend is reached over TLS |

## `upstreams.*.backend_tls.peer_identities` {#upstreams-x-backend_tls-peer_identities}

PeerIdentities are prefixed identities ("dns:name", "uri:spiffe://...") matched against the backend certificate after standard verification.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Constraint | prefixed identities: dns:<name> or uri:<uri>; ORed, matched after standard verification, never by regex or substring |
| Zero/empty semantics | omitted or empty applies standard chain and name verification only |
| Active when | the backend is reached over TLS and insecure_skip_verify is false |

## `upstreams.*.backend_tls.server_name` {#upstreams-x-backend_tls-server_name}

ServerName overrides the verified identity and the SNI value.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |

## `upstreams.*.discovery.consul.address` {#upstreams-x-discovery-consul-address}

Address is the Consul HTTP API base URL (default "http://127.0.0.1:8500").

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `consul` |
| Default | http://127.0.0.1:8500 |

## `upstreams.*.discovery.consul.datacenter` {#upstreams-x-discovery-consul-datacenter}

Datacenter, when set, queries a specific datacenter.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `consul` |

## `upstreams.*.discovery.consul.passing_only` {#upstreams-x-discovery-consul-passing_only}

PassingOnly restricts results to instances whose health checks are passing (default true).

| | |
| --- | --- |
| Type | `bool` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `consul` |
| Default | true |

## `upstreams.*.discovery.consul.service` {#upstreams-x-discovery-consul-service}

Service is the Consul service name to resolve (required).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `consul` |

## `upstreams.*.discovery.consul.tag` {#upstreams-x-discovery-consul-tag}

Tag, when set, restricts results to instances carrying this tag.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `consul` |

## `upstreams.*.discovery.consul.tls.ca_file` {#upstreams-x-discovery-consul-tls-ca_file}

CAFile is a PEM bundle of trust roots.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |
| Flags | secret |

## `upstreams.*.discovery.consul.tls.ca_mode` {#upstreams-x-discovery-consul-tls-ca_mode}

CAMode is "system" (default), "system_and_file" or "file_only".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |
| Default | system |

## `upstreams.*.discovery.consul.tls.client_cert` {#upstreams-x-discovery-consul-tls-client_cert}

ClientCert and ClientKey are the client certificate presented to the backend (mutual TLS).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |
| Flags | secret |

## `upstreams.*.discovery.consul.tls.client_key` {#upstreams-x-discovery-consul-tls-client_key}

ClientKey is the private key paired with client_cert used to authenticate to the Consul agent; both are required together.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |
| Flags | secret |

## `upstreams.*.discovery.consul.tls.insecure_skip_verify` {#upstreams-x-discovery-consul-tls-insecure_skip_verify}

InsecureSkipVerify disables backend certificate verification.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |

## `upstreams.*.discovery.consul.tls.min_version` {#upstreams-x-discovery-consul-tls-min_version}

MinVersion is "1.2" (default) or "1.3".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |
| Default | 1.2 |

## `upstreams.*.discovery.consul.tls.peer_identities` {#upstreams-x-discovery-consul-tls-peer_identities}

PeerIdentities are prefixed identities ("dns:name", "uri:spiffe://...") matched against the backend certificate after standard verification.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |

## `upstreams.*.discovery.consul.tls.server_name` {#upstreams-x-discovery-consul-tls-server_name}

ServerName overrides the verified identity and the SNI value.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `backend_tls` |
| Why | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| Requires | `consul` |

## `upstreams.*.discovery.consul.token` {#upstreams-x-discovery-consul-token}

Token is an optional ACL token sent as X-Consul-Token.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `consul` |
| Flags | secret |

## `upstreams.*.discovery.kubernetes.api_server` {#upstreams-x-discovery-kubernetes-api_server}

APIServer overrides the API server base URL (default from the in-cluster KUBERNETES_SERVICE_HOST/PORT environment).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |

## `upstreams.*.discovery.kubernetes.authoritative_empty` {#upstreams-x-discovery-kubernetes-authoritative_empty}

AuthoritativeEmpty withdraws serving membership and any configured seed when a complete, validated Kubernetes snapshot has no ready targets.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |
| Constraint | true requires Kubernetes discovery |
| Zero/empty semantics | omitted/false retains installed membership when no targets are returned |
| Active when | Kubernetes discovery |

## `upstreams.*.discovery.kubernetes.ca_file` {#upstreams-x-discovery-kubernetes-ca_file}

CAFile overrides the API server CA bundle (default: the mounted service-account CA).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |

## `upstreams.*.discovery.kubernetes.insecure_skip_tls_verify` {#upstreams-x-discovery-kubernetes-insecure_skip_tls_verify}

InsecureSkipTLSVerify disables API server certificate verification.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |

## `upstreams.*.discovery.kubernetes.namespace` {#upstreams-x-discovery-kubernetes-namespace}

Namespace of the target Service (required).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |

## `upstreams.*.discovery.kubernetes.port` {#upstreams-x-discovery-kubernetes-port}

Port selects the endpoint port by name or number.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |

## `upstreams.*.discovery.kubernetes.service` {#upstreams-x-discovery-kubernetes-service}

Service is the Kubernetes Service name whose endpoints are resolved (required).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |

## `upstreams.*.discovery.kubernetes.token` {#upstreams-x-discovery-kubernetes-token}

Token overrides the bearer token (default: the mounted service-account token).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Requires | `kubernetes` |
| Flags | secret |

## `upstreams.*.discovery.refresh` {#upstreams-x-discovery-refresh}

Refresh is the polling interval (default 30s).

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Default | 30s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 30s for dynamic providers |
| Active when | dynamic discovery |

## `upstreams.*.discovery.target` {#upstreams-x-discovery-target}

Target is the resolver query.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |

## `upstreams.*.discovery.type` {#upstreams-x-discovery-type}

Type selects the resolver: "dns" (A/AAAA records), "dns_srv" (SRV records), "consul", or "kubernetes".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `discovery` |
| Why | the per-pool discovery refresher is restarted with the pool on each successful reload |
| Allowed values | `static`, `dns`, `dns_srv`, `consul`, `kubernetes` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | discovery block configured |

## `upstreams.*.fail_timeout` {#upstreams-x-fail_timeout}

FailTimeout is the deprecated spelling of [upstreams.resilience] fail_timeout: how long a backend stays out of rotation before being probed again.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| Default | 10s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 10s; deprecated in favour of upstreams[].resilience.fail_timeout, and setting both is an error |
| Active when | always |

## `upstreams.*.fallback_upstream` {#upstreams-x-fallback_upstream}

FallbackUpstream names one exclusive static HTTP pool to use when this discovery-owned HTTP primary has no eligible member.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |

## `upstreams.*.hash.algorithm` {#upstreams-x-hash-algorithm}

Algorithm pins the key-to-backend mapping.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |
| Allowed values | `rendezvous_v1` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects rendezvous_v1, the only mapping; a future mapping is a new value, never a change to this one |
| Active when | strategy consistent_hash |

## `upstreams.*.hash.fallback` {#upstreams-x-hash-fallback}

Fallback is the strategy used for a request without a usable key (absent, empty, oversized or unattributed): "round_robin" (default), "weighted_round_robin" or "least_conn".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |
| Allowed values | `round_robin`, `weighted_round_robin`, `least_conn` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects round_robin for requests without a usable key |
| Active when | strategy consistent_hash |

## `upstreams.*.hash.key` {#upstreams-x-hash-key}

Key is the affinity key source: "client_ip" (the canonical client address), "header" or "cookie".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |
| Allowed values | `client_ip`, `header`, `cookie` |
| Constraint | exact lowercase enum; required; stream routes accept client_ip only |
| Zero/empty semantics | required when strategy is consistent_hash; there is no default key |
| Active when | strategy consistent_hash |

## `upstreams.*.hash.name` {#upstreams-x-hash-name}

Name is the request header or cookie name.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |

## `upstreams.*.health_check.enabled` {#upstreams-x-health_check-enabled}

Enabled turns on active health checking for this upstream pool.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |

## `upstreams.*.health_check.expect_body` {#upstreams-x-health_check-expect_body}

ExpectBody, when set, requires the HTTP probe response body to contain this substring.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |

## `upstreams.*.health_check.expect_status` {#upstreams-x-health_check-expect_status}

ExpectStatus lists acceptable HTTP status codes for a passing probe (default [200]).

| | |
| --- | --- |
| Type | list of `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Default | [200] |

## `upstreams.*.health_check.headers.*` {#upstreams-x-health_check-headers-x}

Headers sets HTTP-only probe headers.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | probe headers are snapshotted with the replacement pool; values are secret-bearing |
| Flags | secret |
| Constraint | HTTP only; 32 entries, 128-byte RFC header names, 4096-byte valid values, 16384 combined bytes; no case duplicates, Host, Content-Length or hop-by-hop fields; resolved secret values validated |
| Zero/empty semantics | omitted/empty sends no custom headers; omitted structured patch preserves existing HTTP headers |
| Active when | health check enabled |

## `upstreams.*.health_check.healthy_threshold` {#upstreams-x-health_check-healthy_threshold}

HealthyThreshold is the number of consecutive successes to mark a backend healthy again (default 2).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Default | 2 |
| Constraint | at least 1 effective |
| Zero/empty semantics | omitted/zero defaults to 2 |
| Active when | health check enabled |

## `upstreams.*.health_check.host` {#upstreams-x-health_check-host}

Host overrides HTTP Host or gRPC :authority.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Constraint | ASCII DNS hostname or IP with optional port, at most 253 bytes; IPv6 in brackets; http/grpc only; independent from backend TLS identity |
| Zero/empty semantics | omitted/empty uses backend authority |
| Active when | health check enabled |

## `upstreams.*.health_check.interval` {#upstreams-x-health_check-interval}

Interval is the delay between probe rounds (default 5s).

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Default | 5s |
| Constraint | positive effective value |
| Zero/empty semantics | omitted/zero defaults to 5s |
| Active when | health check enabled |

## `upstreams.*.health_check.path` {#upstreams-x-health_check-path}

Path is the request path for HTTP probes (required for type "http").

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |

## `upstreams.*.health_check.service` {#upstreams-x-health_check-service}

Service is the grpc.health.v1.HealthCheckRequest service name sent by a "grpc" probe.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |

## `upstreams.*.health_check.timeout` {#upstreams-x-health_check-timeout}

Timeout bounds a single probe (default 2s); must be less than Interval.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Default | 2s |
| Constraint | positive and less than interval |
| Zero/empty semantics | omitted/zero defaults to 2s |
| Active when | health check enabled |

## `upstreams.*.health_check.type` {#upstreams-x-health_check-type}

Type is the probe protocol: "http" (default), "tcp", or "grpc".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Default | http |
| Allowed values | `http`, `tcp`, `grpc` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | health check enabled |

## `upstreams.*.health_check.unhealthy_threshold` {#upstreams-x-health_check-unhealthy_threshold}

UnhealthyThreshold is the number of consecutive failures to take a backend out of rotation (default 3).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `health_check` |
| Why | active probes are restarted with the pool on each successful reload |
| Default | 3 |
| Constraint | at least 1 effective |
| Zero/empty semantics | omitted/zero defaults to 3 |
| Active when | health check enabled |

## `upstreams.*.max_fails` {#upstreams-x-max_fails}

MaxFails and FailTimeout are the circuit breaker's failure threshold and open duration.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| Default | 3 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 3; deprecated in favour of upstreams[].resilience.max_fails, and setting both is an error |
| Active when | always |

## `upstreams.*.name` {#upstreams-x-name}

Name is the pool's identifier, referenced by proxy_pass and the admin API.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |

## `upstreams.*.resilience.circuit_half_open_probes` {#upstreams-x-resilience-circuit_half_open_probes}

CircuitHalfOpenProbes bounds how many requests may test a recovering backend at once.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| Default | 1 |
| Constraint | 0 or greater |
| Zero/empty semantics | omitted means 1; an explicit zero means unbounded probing |
| Active when | always |

## `upstreams.*.resilience.circuit_on` {#upstreams-x-resilience-circuit_on}

CircuitOn lists opt-in application outcome tokens counted against passive backend circuit health ("http_500", "http_502", "http_503", "http_504", "http_429").

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| Allowed values | `http_500`, `http_502`, `http_503`, `http_504`, `http_429` |
| Constraint | exact lowercase enum; no duplicate values |
| Zero/empty semantics | omitted or [] disables application-status circuit accounting |
| Active when | HTTP proxy, forward-auth and JWKS consumers |

## `upstreams.*.resilience.fail_timeout` {#upstreams-x-resilience-fail_timeout}

FailTimeout is how long a backend stays out of rotation before it is probed.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| Default | 10s |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 10s |
| Active when | always |

## `upstreams.*.resilience.max_active_per_backend` {#upstreams-x-resilience-max_active_per_backend}

MaxActivePerBackend bounds admitted logical requests per backend.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| Constraint | 0 to 10000000 |
| Zero/empty semantics | omitted/zero means unlimited |
| Active when | always |

## `upstreams.*.resilience.max_active_requests` {#upstreams-x-resilience-max_active_requests}

MaxActiveRequests bounds admitted logical requests, streams and connections for the pool.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| Constraint | 0 to 10000000 |
| Zero/empty semantics | omitted/zero means unlimited |
| Active when | always |

## `upstreams.*.resilience.max_connections_per_backend` {#upstreams-x-resilience-max_connections_per_backend}

MaxConnectionsPerBackend bounds physical sockets to one backend host on one transport.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is a property of the outbound transport, which is already rebuilt with the handler generation that owns it, so a changed value takes effect on the next successful reload; connections established under the previous bound follow that generation's drain boundary |
| Constraint | 0 to 100000 |
| Zero/empty semantics | omitted/zero means unlimited |
| Active when | HTTP proxy routes; not applicable to native gRPC or transcoding |

## `upstreams.*.resilience.max_fails` {#upstreams-x-resilience-max_fails}

MaxFails is how many consecutive failures take a backend out of rotation.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| Default | 3 |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 3 |
| Active when | always |

## `upstreams.*.resilience.max_pending_requests` {#upstreams-x-resilience-max_pending_requests}

MaxPendingRequests bounds the queue of requests waiting for a slot.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| Constraint | 0 to 100000; requires max_active_requests > 0 |
| Zero/empty semantics | omitted/zero means no queue, never unlimited |
| Active when | always |

## `upstreams.*.resilience.pending_timeout` {#upstreams-x-resilience-pending_timeout}

PendingTimeout bounds how long a request may wait for a slot.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| Constraint | 0s to 60s; must not exceed global.shutdown_timeout |
| Zero/empty semantics | omitted/zero leaves the request context as the only bound |
| Active when | max_pending_requests > 0 |

## `upstreams.*.resilience.retry_attempts` {#upstreams-x-resilience-retry_attempts}

RetryAttempts caps total attempts for one retryable request.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0 to 100 |
| Zero/empty semantics | omitted/zero means try every distinct backend once |
| Active when | always |

## `upstreams.*.resilience.retry_backoff_initial` {#upstreams-x-resilience-retry_backoff_initial}

RetryBackoffInitial is the first backoff interval, doubling per attempt with full jitter.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0s to 60s; must not exceed retry_backoff_max or retry_deadline |
| Zero/empty semantics | omitted/zero means immediate failover |
| Active when | always |

## `upstreams.*.resilience.retry_backoff_max` {#upstreams-x-resilience-retry_backoff_max}

RetryBackoffMax clamps the doubling.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0s to 60s; requires retry_backoff_initial |
| Zero/empty semantics | omitted/zero means 500ms when backoff is enabled |
| Active when | retry_backoff_initial > 0 |

## `upstreams.*.resilience.retry_budget_percent` {#upstreams-x-resilience-retry_budget_percent}

RetryBudgetPercent bounds retries as a percentage of primary attempts over a trailing window.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the percentage is swapped into the live budget while its accumulated window is deliberately preserved: resetting the window on reload would hand out a fresh burst of retries, and a reload during an incident is the least appropriate moment to forgive the retry load that helped cause it |
| Constraint | 0 to 1000 |
| Zero/empty semantics | omitted/zero means unbudgeted |
| Active when | always |

## `upstreams.*.resilience.retry_deadline` {#upstreams-x-resilience-retry_deadline}

RetryDeadline bounds the whole retry sequence, attempts and backoff sleeps alike.

| | |
| --- | --- |
| Type | `duration` |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Constraint | 0s to 5m |
| Zero/empty semantics | omitted/zero means the request context is the only bound |
| Active when | always |

## `upstreams.*.resilience.retry_on` {#upstreams-x-resilience-retry_on}

RetryOn lists opt-in application outcome tokens eligible for bounded retry ("http_500", "http_502", "http_503", "http_504", "http_429").

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `resilience` |
| Why | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| Allowed values | `http_500`, `http_502`, `http_503`, `http_504`, `http_429` |
| Constraint | exact lowercase enum; no duplicate values |
| Zero/empty semantics | omitted or [] disables application-status retries |
| Active when | HTTP proxy, forward-auth and JWKS consumers |

## `upstreams.*.servers.*.address` {#upstreams-x-servers-x-address}

Address is the backend's host:port (or unix socket path).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |

## `upstreams.*.servers.*.backup` {#upstreams-x-servers-x-backup}

Backup makes the member a standby: it is selected only when no primary (non-backup) member is eligible.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |

## `upstreams.*.servers.*.maintenance` {#upstreams-x-servers-x-maintenance}

Maintenance withdraws the member from new selections while its admitted exchanges finish.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |

## `upstreams.*.servers.*.weight` {#upstreams-x-servers-x-weight}

Weight biases backend selection under weighted-round-robin; higher values receive proportionally more requests.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |
| Constraint | positive when explicitly materialized; zero is treated as omitted for direct struct callers |
| Zero/empty semantics | omitted/zero defaults to 3 |
| Active when | always |

## `upstreams.*.strategy` {#upstreams-x-strategy}

Strategy is one of "round_robin", "weighted_round_robin", "least_conn", "consistent_hash".

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `upstream` |
| Why | the upstream registry stages and swaps pools on each successful reload |
| Default | round_robin |
| Allowed values | `round_robin`, `weighted_round_robin`, `least_conn`, `consistent_hash` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | upstream configured |

## `upstreams.*.websocket_upstream_protocol` {#upstreams-x-websocket_upstream_protocol}

WebSocketUpstreamProtocol selects this pool's WebSocket handshake only.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `proxy_pass` |
| Why | the handler tree is rebuilt from the effective config on each successful reload |
| Allowed values | ``, `http1`, `http3` |
| Constraint | trimmed lowercase enum; http3 requires HTTPS HTTP proxy consumers and UDP backends |
| Zero/empty semantics | omitted/empty or http1 retains HTTP/1.1 WebSocket Upgrade; ordinary HTTP is unchanged |
| Active when | WebSocket handshake to this named pool; http3 requires the http3 build tag |

## `waf.block_status` {#waf-block_status}

BlockStatus is the HTTP status returned when a request is blocked in "block" mode.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 100..599 effective |
| Zero/empty semantics | omitted/zero defaults to 403 |
| Active when | WAF enabled |

## `waf.blocking_paranoia` {#waf-blocking_paranoia}

BlockingParanoia sets the CRS blocking paranoia level (1–4) independently of DetectionParanoia when CRSEnabled is set.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 0 or 1..4; non-zero requires CRS and cannot conflict with legacy paranoia |
| Zero/empty semantics | 0 falls back to legacy paranoia or CRS default (1) |
| Active when | WAF enabled |

## `waf.crs_enabled` {#waf-crs_enabled}

CRSEnabled loads the embedded OWASP Core Rule Set with zero external setup (the rules ship inside the binary in builds with the "waf" tag).

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.detection_paranoia` {#waf-detection_paranoia}

DetectionParanoia sets the CRS detection paranoia level (1–4) when CRSEnabled is set, allowing higher-paranoia rules to execute and log without contributing to the blocking anomaly threshold.

| | |
| --- | --- |
| Type | `integer` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 0 or 1..4; non-zero requires CRS and must be at least blocking_paranoia |
| Zero/empty semantics | 0 defaults to effective blocking_paranoia |
| Active when | WAF enabled |

## `waf.directives_files` {#waf-directives_files}

DirectivesFiles lists SecLang rule files to load, in order, after the CRS (when crs_enabled) and before InlineRules.

| | |
| --- | --- |
| Type | list of `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.enabled` {#waf-enabled}

Enabled turns the firewall on for the scope it appears in.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.created_at` {#waf-exceptions-x-created_at}

CreatedAt records the ISO-8601 date (YYYY-MM-DD) when the exception was created.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.fixtures` {#waf-exceptions-x-fixtures}

Fixtures lists synthetic regression fixture IDs associated with this exception.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.id` {#waf-exceptions-x-id}

ID is an optional stable operator identifier for this exception.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.methods` {#waf-exceptions-x-methods}

Methods restricts the exception to specific HTTP methods, e.g. POST or PUT.

| | |
| --- | --- |
| Type | list of `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Allowed values | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS` |
| Constraint | non-duplicate uppercase HTTP method tokens |
| Zero/empty semantics | omitted/empty applies the exception to all HTTP methods |
| Active when | WAF exception configured |

## `waf.exceptions.*.owner` {#waf-exceptions-x-owner}

Owner records the responsible team or operator handle for review.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.rationale` {#waf-exceptions-x-rationale}

Rationale records the bounded non-secret operator reason for the exception.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.reference` {#waf-exceptions-x-reference}

Reference records an issue, pull request, or change-management identifier.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.review_at` {#waf-exceptions-x-review_at}

ReviewAt records the ISO-8601 date (YYYY-MM-DD) when the exception is due for review; past-due dates emit a waf_exception_review_due lint warning.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.exceptions.*.rule_id` {#waf-exceptions-x-rule_id}

RuleID is the target CRS or custom rule identifier (e.g. 942100).

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 1..99999999 excluding Jul reserved generated IDs 890000..900001 |
| Zero/empty semantics | 0 is rejected |
| Active when | WAF exception configured |

## `waf.exceptions.*.scope` {#waf-exceptions-x-scope}

Scope selects the exception breadth: "narrow_target" (default when target is set; removes only target from rule_id) or "rule_remove" (whole-rule removal on the selected policy scope).

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Allowed values | `narrow_target`, `rule_remove` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted defaults to narrow_target when target is set or rule_remove otherwise |
| Active when | WAF exception configured |

## `waf.exceptions.*.target` {#waf-exceptions-x-target}

Target names the bounded variable and field excluded when scope is "narrow_target", e.g. ARGS:profile_bio or REQUEST_HEADERS:User-Agent.

| | |
| --- | --- |
| Type | `string` |
| Optional | yes |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | <COLLECTION>:<KEY> with COLLECTION in {ARGS, ARGS_GET, ARGS_POST, ARGS_NAMES, REQUEST_HEADERS, REQUEST_COOKIES} and 1..64 byte token key |
| Zero/empty semantics | required when scope is narrow_target; must be empty when scope is rule_remove |
| Active when | WAF exception configured |

## `waf.inline_rules` {#waf-inline_rules}

InlineRules is a SecLang snippet appended last (after files and the CRS).

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

## `waf.mode` {#waf-mode}

Mode is "block" (default) — a rule interruption returns BlockStatus — or "detect", which records and logs the event but lets the request proceed.

| | |
| --- | --- |
| Type | `string` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Default | block |
| Allowed values | `block`, `detect` |
| Constraint | exact lowercase enum |
| Zero/empty semantics | omitted selects the documented default where supported |
| Active when | WAF enabled |

## `waf.paranoia` {#waf-paranoia}

Paranoia sets the CRS blocking paranoia level (1–4) when CRSEnabled is set.

| | |
| --- | --- |
| Type | `integer` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Constraint | 0 or 1..4; non-zero requires CRS |
| Zero/empty semantics | 0 selects the CRS default |
| Active when | WAF enabled |

## `waf.request_body_limit` {#waf-request_body_limit}

RequestBodyLimit caps how many request-body bytes are buffered for inspection.

| | |
| --- | --- |
| Type | `size` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |
| Default | 128k |
| Constraint | non-negative |
| Zero/empty semantics | omitted/zero defaults to 128 KiB |
| Active when | WAF enabled |

## `waf.response_body_check` {#waf-response_body_check}

ResponseBodyCheck enables inspection of text/plain, text/html and text/xml response bodies (phase 4) with or without CRS; false disables it.

| | |
| --- | --- |
| Type | `bool` |
| Lifecycle | `hot_reload` |
| Subsystem | `waf` |
| Why | the WAF policy is rebuilt on each successful reload |
| Requires | `waf` |

