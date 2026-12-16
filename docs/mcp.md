# Jul MCP interface

Jul can expose structured, read-only operations to an MCP host such as an IDE
or editor assistant. A local `jul mcp` process speaks MCP over standard input
and output and connects to one Jul admin API. The operator chooses the target
and credentials when starting the process.

## Build and connect

Build a binary with the `mcp` tag and check it with `jul capabilities --json`.
The command is independent of the `askjul` build tag and provider settings.

```sh
go build -tags mcp -o jul ./cmd/jul
./jul capabilities --json
```

In the MCP host's stdio server configuration, use the absolute path to this
binary as the command and set its arguments as follows:

```text
mcp --profile workstation
```

Use an existing [CLI profile](remote-cli.md#endpoint-and-profile-resolution), or specify
`--endpoint` and `--token-file` directly. Prefer a dedicated read-only RBAC
principal. Use a protected token file or the existing mTLS connection flags.
The MCP process takes its connection from these explicit settings. Standard
input carries the protocol, so use a file for the token. Set `--timeout` to
override the profile's read timeout.

## Tools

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
path-level decision samples. Jul pins the native diagnosis to the serving
target it reads immediately before the call. A stale
or unverifiable finding, target mismatch or denial of required evidence
produces a bounded error. Cache diagnosis can still return a finding when
optional access-log evidence is unavailable or denied, if the native API can
answer from the caller's permitted cache data. Follow up through `jul diagnose`
or the Console for the full operator view.

Diagnostic results use the same categorical projection as the native Ask Jul
handoff. The serialized finding is capped at 4 KiB. Its fields contain no
raw request, route, log, credential or serving target data.

Select an MCP host and target whose data-sharing policies you trust. The host
sees tool arguments, including any host, path or request ID it submits, and may
forward results to its own model. Launching the bridge authorizes its
status and capability reads. Adding `--allow-diagnose` authorizes its bounded
diagnosis reads. Ask Jul's interactive confirmation applies to Ask Jul's own
provider requests.

The bridge uses the native admin API and its permission checks. Its tool
catalog is fixed to these read operations. Stop the MCP server in the host to
end the connection.
