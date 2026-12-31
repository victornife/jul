# Candidate route assertions

Use [`jul route-assert`](cli.md#jul-route-assert) to catch route selection
regressions **before** deployment. Both files are required; Jul never chooses
a default candidate, reads a managed store, or contacts a running server.

## Fixture v1

The version 1 TOML suite is a `version = 1` field and one to 1,024 `[[cases]]`.
Give each case a unique `name` and a literal `host`, `method`, and escaped
absolute `path`. Use `raw_query` for the encoded query without the leading `?`.
List `headers` as `{ name = "...", value = "..." }` entries; repeat an entry's
name for multiple values. Supply `Host` separately through `host`. Jul applies
the production router's host normalization, path cleanup, precedence and
predicate rules on an HTTP/1.1 request parsed in memory. An omitted `listen` is
accepted only when one HTTP listener can take the host. A listener's default
server counts, even when another
listener has an explicit `server_names` match. Set `listen` to the exact
candidate address to disambiguate.
If the selected server has an `X-Request-ID` predicate, supply exactly one
valid request ID. Otherwise the server would generate an ID and the offline
assertion reports `unavailable` rather than guessing.

```toml
version = 1

[[cases]]
name = "write-item"
listen = "127.0.0.1:18081"
host = "shop.example.test"
method = "POST"
path = "/api/catalog/item"
raw_query = "view=full+detail"
headers = [{ name = "X-Mode", value = "write" }]
expect = { matched = true, route_id = "write-item", action = "proxy", upstream = "writer" }

[[cases]]
name = "no-match"
host = "shop.example.test"
method = "GET"
path = "/not-configured/"
expect = { matched = false }
```

`expect.matched` is required. With `matched = true`, the optional `route_id`,
`action`, and `upstream` fields narrow the assertion. `upstream = ""` requires
no named pool; it does not pin the address of a direct target. Name a pool
when the fixture needs to assert a target independently of the route identity.
Jul never guesses a stable identity from a declaration index:
an assertion on `route_id` is unavailable if the selected location has none.
Supported configured actions are `static`, `proxy`, `grpc`, `grpc_transcode`,
`fastcgi`, `uwsgi`, `redirect`, `return`, `deny`, and `plugin`.

## Scope and limits

This command reads only the two supplied files (candidate limit 16 MiB, fixture
limit 1 MiB). It does not resolve environment or file secrets, start listeners,
call backends, replay requests, or modify configuration. A reference in a
matcher, listen address, host name, route identity, action target, or upstream
name makes the candidate unavailable instead of treating the reference as a
literal. An absent listener, a listener redirect that runs before route
selection, a policy-only pacing refusal with no application selection, or a
selected action that needs a missing gRPC or WASM build feature also cannot pass.
If Jul cannot validate the unresolved document because runtime inputs are
unavailable, the suite cannot pass offline. Check that candidate separately
with the intended runtime prerequisites; the assertion command never expands
its references.
Route assertions do not verify TLS materials, middleware, authentication,
backend health, response status, or readiness to deploy. Run
[`jul check`](cli.md#jul-check) separately with the intended runtime
prerequisites. Use synthetic header/query values, not credentials, in checked-in
fixtures.

## Automation contract

With `--json`, after flags parse, Jul prints one `jul.route-assert.v1` object.
`candidate_sha256` identifies the exact unresolved file bytes; it is not a
serving version. `cases` is in declaration order and each entry has `name`,
`category`, `expected`, `actual` (or `null`), and a `detail` when needed. A known
result has `actual.matched`, `listen` and a zero-based `server_index`. A match
includes zero-based `location_index`, `action`, and `route_id` and `upstream`
when configured. Request values, raw action targets, secret references and
resolved secrets are not printed.

| Exit | Report `category` | Meaning |
| --- | --- | --- |
| `0` | `passed` | Every case passed. |
| `1` | `mismatch` | A valid case matched a different route, action, or pool than expected, or its match/no-match result differed. |
| `2` | `invalid_input`, `invalid_candidate`, `invalid_fixture`, `unavailable`, or `indeterminate` | Input cannot be evaluated or at least one case is `ambiguous` or `unavailable`. This takes precedence over mismatches in the same suite. |

Flag syntax and output I/O errors also exit `2` and print a diagnostic to
stderr; `--help` exits `0`. For invalid files, inspect the candidate or suite
locally. Do not publish raw config or verbose validation logs from secret-bearing
files.

## File-owned CI

Check the TOML candidate and route suite into the same repository and run both
commands from a checkout in the PR job. The example uses the local Jul source
(use a pinned binary with `route-assert` in an application repository):

```bash
set -e
go build -o ./jul-ci ./cmd/jul
./jul-ci check --config testdata/route-assertions/jul.toml
./jul-ci route-assert --config testdata/route-assertions/jul.toml \
  --fixtures testdata/route-assertions/assertions.toml --json
```

The committed [candidate](../testdata/route-assertions/jul.toml) passes the
[suite](../testdata/route-assertions/assertions.toml). Substitute the equally
valid [shadowed candidate](../testdata/route-assertions/shadowed.toml): `check`
still passes, but the assertion on `write-item` fails because an earlier exact
route selects the `catalog` pool instead of `writer`.

## Managed candidate

Export the *unresolved TOML candidate* from the
[authorized typed patch preview](console.md#atomic-structured-patch-assessment)
(`POST /api/config/patch/candidate`, requires `config:raw`). Inspect the
preview, save only its `candidate` string to a private file, and use that file
as `--config`. The redacted `jul export` JSON projection cannot be used as
candidate TOML. Do not commit raw exports that contain credentials. Rerun the
assertions if the patch is re-previewed against a different source.

For interactive testing of the saved source use the
[Console Route tester](console.md#route-tester). For serving-generation evidence
or verifying a deployed correction, use
[`jul diagnose`](ask-jul.md#diagnose-a-request) with the post-change request
evidence, not a local route assertion.
