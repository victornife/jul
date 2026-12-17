# Jul MCP interface

Jul exposes an offline documentation catalog and, when explicitly configured,
read-only operations from one Jul admin API to MCP hosts such as IDEs. The
local `jul mcp` process speaks MCP over standard input and output.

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

## Connected mode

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

The bridge uses the native admin API and its permission checks. The target
resources reuse the same safe projections as their corresponding tools. Stop
the MCP server in the host to end the connection.
