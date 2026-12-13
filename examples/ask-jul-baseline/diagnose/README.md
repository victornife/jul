# Route/upstream diagnosis fixture (#792)

Lab-only additions to the [#787 first-proxy fixture](../README.md) for the
[#792 diagnosis design](../../../docs/specs/ask-jul-diagnose.md). This is native-tool
evidence plus the shipped `jul diagnose` product. It contacts no model
provider and reads no deployment data.

| File | Purpose |
| --- | --- |
| `lab-overlay.toml.in` | Fragment adding a JSON access-log file, a loopback admin listener on 18090 and four RBAC principals: an admin, the diagnosis reader (`status:read` and `observability:read`), and two negative controls holding only `status:read` or only `ask:use`. Not a standalone configuration. |
| `ground-truth.json` | Expected native facts and the finding code for each scenario under each source profile, the expected product finding (`product`), the product negative controls, and the permission matrix |

Run the oracle from the repository root with an extracted package binary:

```bash
python3 scripts/askjul-diagnose-fixture.py --jul /absolute/path/to/jul \
  --evidence /tmp/diagnose-native.json
```

Ports 18081, 18082, 18083 and 18090 must be free. If any has a listener, the
script stops before starting anything. It builds `server.toml` from
`../jul.toml` or `../fixed.toml` plus the overlay inside a new `0700`
directory, validates each with `jul check`, generates per-run tokens that are
never written to disk, and removes the directory unless `--keep` is given.
Every `JUL_*` variable and proxy setting from your shell is removed before
anything starts, so the lab never uses your `JUL_TOKEN_FILE`, `JUL_TOKEN` or
endpoint. `jul status --json` receives the reader token on stdin
(`--token-file -`). The evidence file replaces the lab path with `$LAB` and
never contains a token.

To check the reference classifier against its counterexamples without a
binary, ports or a lab directory, run:

```bash
python3 scripts/askjul-diagnose-fixture.py --self-test
```

Expected output ends with:

```text
S1-wrong-route                     tail=evidence.target_unattributed   tail+marker=route.unexpected_selection     product=evidence.target_unattributed
S4a-no-observation                 tail=evidence.observation_unavailable tail+marker=evidence.observation_unavailable product=evidence.observation_unavailable
S3-file-active-divergence          tail=config.file_active_divergence  tail+marker=config.file_active_divergence  product=evidence.target_unattributed
S3b-after-reload                   tail=evidence.target_unattributed   tail+marker=None                           product=evidence.target_unattributed
S2-intended-route-upstream-error   tail=evidence.target_unattributed   tail+marker=evidence.target_unattributed   product=evidence.target_unattributed
S4b-stale-after-restart            tail=evidence.stale_generation      tail+marker=evidence.stale_generation      product=evidence.stale_generation
permissions {'anonymous_logs_tail': 401, 'reader_logs_tail': 200, 'reader_status': 200, 'reader_route_test': 403, 'admin_route_test': 200}
product controls {'target_mismatch': [200, 'target.mismatch', 0], 'status_only': [200, 'evidence.permission_denied', False], 'ask_only': [403], 'anonymous': [401], 'duplicate_request_id': [200, 'evidence.ambiguous'], 'no_request_id': [200, 'evidence.observation_unavailable', True], 'sent_before_reload': [200, 'evidence.stale_generation']}
PASS 6 scenarios in 0.7s
```

Each scenario is classified twice. The `tail` column uses only the product
source, the access-log tail. It names no route or upstream, so a request's
target stays unattributed. The `tail+marker` column adds the fixture upstreams'
response marker, a lab-only stand-in for a target-identifying source that Jul
does not have yet. A response Jul generates itself, such as the S2 502, carries
no marker, so even this profile cannot say which upstream failed.

The `tail` and `tail+marker` codes come from the script's reference
classifier, the acceptance oracle for #792. The `product` column is the
finding Jul itself returns. For every scenario the oracle diagnoses the request
as the reader through `POST /api/v1/diagnose`, the Console's source, and
through `jul diagnose --json`. It then checks that:

- the finding matches the `product` row in `ground-truth.json`;
- the CLI and API findings are equal apart from `freshness.observed_at`,
  `provenance.duration_ms` and the suggested `next_check.request` (A18);
- every suggested check is a read-only native command;
- the diagnosis leaves `serving_version`, `boot_id` and the access-log tail
  unchanged (A19).

The product controls cover a target that is not serving, the status-only and
`ask:use`-only principals, an anonymous call, a duplicated request ID, a
diagnosis with no request ID, and a request sent before a reload. The reader
diagnoses without `config:write`, which the route tester needs.

The product does not simulate the file on disk, so S3 stays unattributed
rather than reporting divergence. The S3 row is still diagnosed against the
version that serves it.

S3 simulates the file on disk with the existing route tester, which needs
`config:write`. The proposed tail-only pilot has no read-only disk simulation,
so it defers divergence (A3). The oracle reports divergence with or without a
request record, and the self-test covers both.
