# Jul MCP interface

Jul exposes an offline documentation catalog and, when explicitly configured,
read-only operations from one Jul admin API to MCP hosts such as IDEs. The
local `jul mcp` process speaks MCP over standard input and output. A running
Jul can separately opt into an authenticated Streamable HTTP listener.

## Build

Build a binary with the `mcp` tag. The curated documentation corpus is embedded
in the binary; `jul mcp --docs-only` never reads a profile or credential file
and never contacts a Jul target.

```sh
go build -tags mcp -o jul ./cmd/jul
./jul capabilities --json
./jul mcp --docs-only
```

In the MCP host's stdio server configuration, use the absolute path to the
binary. For example, an editor configuration can launch local documentation
mode with:

```json
{
  "servers": {
    "jul-docs": {
      "type": "stdio",
      "command": "/absolute/path/to/jul",
      "args": ["mcp", "--docs-only"]
    }
  }
}
```

The host starts one process per stdio server. Do not add credentials or
connection flags to the docs-only configuration. Jul rejects explicitly
supplied `--endpoint`, `--profile`, `--token-file`, `--ca-file`,
`--client-cert`, `--client-key`, `--timeout`, and `--allow-diagnose` in this
mode. Help flags remain available.

## Documentation catalog

The local catalog works without `askjul`, a provider, server configuration,
or a network connection. Search operates only on the release-curated
documentation embedded in the running binary.

| MCP item | Purpose |
|---|---|
| `search_docs` | Search headings and documentation passages; returns bounded excerpts, a source citation, and a resource link for each result |
| `jul://docs/{id}` | Read a curated topic by its corpus ID |
| `jul://build` | Read the local binary identity and its compiled capabilities |
| `jul-{question-id}` prompts | Start one of the curated documentation questions with matching source excerpts |
| `explain_feature` | Explain a feature using local documentation and citations |

`search_docs` accepts a UTF-8 query (1–2,048 bytes) and an optional result
count from 1 to 4 (default 4). Search results use the
`jul.mcp.docs.search.v1` schema and a status of `matched`, `no_matches`, or
`required_capability_not_compiled`. The response includes local build
provenance and never echoes the caller query. Search `structuredContent` is
limited to 4 KiB and the complete serialized tool result to 12 KiB. Each
resource and prompt result is limited to 4 KiB. Long excerpts are shortened
at UTF-8 boundaries, with truncation metadata retained alongside the matching
citation and resource URI.
Topics requiring an optional feature absent from the local binary are not
returned as evidence. If a query also has supported alternatives, their
results are returned with the missing capability identified; a search with no
supported result reports `required_capability_not_compiled`.

The build resource always identifies its source as the local MCP binary and
includes the binary version when available. A source commit is included only
when Go build metadata identifies a clean, pinned source revision. A source
digest identifies each embedded documentation section; it is not a package
attestation.

The `diagnose_failing_route` and `diagnose_cache_outcome` prompts are available
only in connected mode with `--allow-diagnose`. They guide the host to call
`diagnose_request`; they do not run diagnosis when a prompt is selected.

## Connected stdio mode

To expose live target context and operations, use an existing
[CLI profile](remote-cli.md#endpoint-and-profile-resolution), or specify
`--endpoint` and `--token-file` directly. Prefer a dedicated read-only RBAC
principal. Use a protected token file or the existing mTLS connection flags.
Standard input carries the protocol, so use a file for the token. Set
`--timeout` to override the profile's read timeout.

```text
mcp --profile workstation
```

Connected mode includes all local documentation items above, plus the
`jul://status` and `jul://capabilities` resources and the tools below. The
`jul://build` resource describes the local MCP process;
`jul://capabilities` and `get_capabilities` describe the configured remote
target. The target resources are not registered in docs-only mode. Local docs
search is gated only by the local binary's compiled capabilities, never by
target flags.

Connected mode also exposes `check_build_compatibility`, which compares the
local MCP binary with the connected Jul target and documented feature
requirements. It is not advertised in docs-only mode because that mode has no
connected target.

## Operations tools

| Tool | Returned fields | Native permissions |
|---|---|---|
| `get_status` | Readiness, configuration authority, whether drift is detected and whether a restart is pending | `status:read` |
| `get_capabilities` | Compiled feature flags and the configuration schema version | `status:read` |
| `diagnose_request` | Finding schema, code, conclusion, freshness at capture and up to eight categorical evidence entries | `status:read`, plus `observability:read` for request evidence and `cache:inspect` for cache samples |

`diagnose_request` is available only with `--allow-diagnose`. The host supplies
the request host, path and optional method and scheme. Supply `listen` when
multiple listeners accept the host. Choose `route` (the
default) or `cache` as the question. Route diagnosis requires the ID of an
existing request in the access-log tail. Cache diagnosis can also use current
path-level decision samples when `request_id` is omitted; supplying an existing
request ID scopes cache evidence to that request. Jul pins the native diagnosis
to the serving target it reads immediately before the call. A stale
or unverifiable finding, target mismatch or denial of required evidence
produces a bounded error. Cache diagnosis can still return a finding when
optional access-log evidence is unavailable or denied, if the native API can
answer from the caller's permitted cache data. Follow up through `jul diagnose`
or the Console for the full operator view.

The opt-in prompts `diagnose_failing_route` and `diagnose_cache_outcome`
request the corresponding `diagnose_request` workflow. They appear only when
that tool is enabled, and require the host to provide the prompt arguments.

Diagnostic results use the same categorical projection as the native Ask Jul
handoff. The serialized finding is capped at 4 KiB. Its fields contain no
raw request, route, log, credential or serving target data.

Select an MCP host and target whose data-sharing policies you trust. The host
sees tool arguments, including any host, path or request ID it submits, and may
forward results to its own model. Launching the bridge authorizes its
status and capability reads. Adding `--allow-diagnose` authorizes its bounded
diagnosis reads. Ask Jul's interactive confirmation applies to Ask Jul's own
provider requests.

The stdio bridge uses the native admin API and its permission checks. The target
resources reuse the same safe projections as their corresponding tools. Stop
the MCP server in the host to end the connection.

## Team setup over HTTPS

1. Use a binary built with `-tags mcp`. Keep the regular admin listener
   private and enable its native RBAC. Add the `[mcp]` section and subject
   mappings shown in [`testdata/mcp-https.toml`](../testdata/mcp-https.toml).
   Supply the TLS certificate chain and key, an explicit advertised HTTPS
   resource URL ending in `/mcp`, the OAuth issuer and its HTTPS JWKS URL.
   The listen address defaults to `127.0.0.1:9443`. To allow network
   connections, set the bind address explicitly and permit traffic only from
   the intended network. Run `jul check --config /path/to/jul.toml` and start
   Jul with `jul serve --config /path/to/jul.toml`. Restart Jul to change `[mcp]`
   values or replace its TLS key pair. The Console Status overview reports
   whether the **MCP HTTPS listener** is running.
2. Register the advertised resource with the OAuth authorization server.
   The IDE needs an OAuth client that can use authorization code with PKCE
   and request the Jul resource; configure its registration and redirect
   URI on that issuer. Configure the issuer to provide signed JWT access
   tokens (`typ: at+jwt` or `application/at+jwt`), with exact `iss`, `sub`,
   `iat`, `exp`, an audience containing only the canonical MCP resource URL,
   and a space-separated `scope` claim. ID tokens, opaque tokens and tokens
   for the admin API are not accepted. Use short-lived access tokens.
   When Jul's egress policy is enabled, allow its auth subsystem to fetch
   the JWKS endpoint.
3. Configure the IDE as an HTTP MCP client. For example, in VS Code put the
   following in `.vscode/mcp.json`. Start the server from the editor, then
   complete the OAuth consent flow on the configured issuer. The issuer
   and MCP endpoint must both present certificates the client trusts.

   ```json
   {
     "servers": {
       "jul-team": {
         "type": "http",
         "url": "https://jul.example.net:9443/mcp"
       }
     }
   }
   ```

4. Search the docs, open a returned `jul://docs/{id}` resource, and attach
   `jul://status` or `jul://capabilities`. With diagnosis enabled and the
   required grants, select `diagnose_cache_outcome` or
   `diagnose_failing_route` and supply the request scope. The prompt prepares
   the tool call; retrieving the prompt does not run the diagnosis.

   The initial sign-in requests only `mcp:read`. If your native role allows
   live reads, select `get_status` to request `status:read` when your token
   lacks it. For Diagnose, Jul requests the scopes for the selected route or
   cache operation together. An OAuth client that supports scope step-up will
   prompt for authorization again and retry the operation. Configure the
   issuer to grant these additional scopes to the operators who need them.
   If your client does not handle scope challenges, configure its OAuth
   integration to request the required scopes in the table below before
   connecting. Changing OAuth scopes never changes the assigned Jul role.

The OAuth discovery endpoint is
`/.well-known/oauth-protected-resource/mcp`, advertised by the HTTP
`WWW-Authenticate` challenge. For an independent check, use a short-lived
token issued for this resource, supplied through the client, not committed to
the IDE configuration. For example:

```sh
curl -sS -H "Authorization: Bearer $JUL_MCP_ACCESS_TOKEN" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  --data '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"jul-smoke","version":"1"}}}' \
  https://jul.example.net:9443/mcp
```

### Permissions and transport limits

Jul maps the issuer's exact `sub` to one native RBAC role via
`[mcp.subject_roles]`. An issuer claim cannot grant a Jul role. Every request
must carry `mcp:read`; live reads require the following additional **token
scopes and native permissions**, with the same names in both systems:

| Operation | Additional requirements |
|---|---|
| Docs, search and build identity of the hosting binary | None |
| Status and capabilities, via tool or resource | `status:read` |
| Route diagnosis | `status:read` and `observability:read` |
| Cache diagnosis | `status:read` and `cache:inspect`; `observability:read` additionally enables access-log evidence |

`allow_diagnose` defaults to false. The deployed catalog is stable; discovery
hides entries the caller's native role cannot use. Entries the role permits
remain discoverable even when the current token lacks scope. Attempting one
returns HTTP 403 with a `WWW-Authenticate` `insufficient_scope` challenge
and no live data. Jul verifies the access token on every protocol request and checks the
native policy generation before returning diagnostic evidence. No incoming
token becomes an admin bearer, and no shared admin credential is used. Jul's
admin audit records a stable issuer/subject-derived principal, the bounded
operation category and outcome, not the access token or request body.

The endpoint accepts only TLS. The request authority must match the configured
resource; if the request supplies an `Origin`, it must match an exact
`allowed_origins` entry. Leave the list empty for native clients that do not
send `Origin`. The MCP listener does not use proxy headers to trust more
authorities. It is not a browser CORS API.

The listener is stateless: requests use POST, responses are JSON, GET and
DELETE on `/mcp` are not session operations, and no session ID is issued.
Requests are limited to 16 KiB, responses to 256 KiB (in addition to individual
catalog limits), and at most 16 HTTP requests run concurrently. Native reads
honor request cancellation and a ten-second request deadline, with a tighter
native budget for Diagnose. Automated tests cover negotiation of `2026-07-28`
with Go MCP SDK v1.9.1 and legacy initialization at `2025-11-25`.
