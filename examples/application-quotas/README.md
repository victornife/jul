# Provider-free application quota example

This local example exercises a public route, a verified account, an approved
integration, and a tighter export operation without an external identity
provider. It uses Basic authentication backed by a local bcrypt htpasswd file.
It is a #745 candidate feature, not a GA commitment.

| Class | Admission budget | Principal |
| --- | --- | --- |
| `public` | 15 req/s, burst 30; 10 req/s per client, burst 20 | Fallback |
| `account` | 10 req/s, burst 20; 3 req/s per account, burst 6 | Basic `alice`, `bob`, or `carol` in `local-accounts` |
| `integration` | 5 req/s, burst 10; 2 req/s per account, burst 4 | Basic `integration` in `local-accounts` |

The policy ceiling is 30 req/s with burst 60. The `/export` route adds a shared
2 req/s, burst 4 limit and a 1 req/s, burst 2 per-caller limit, plus hard
limits of four in-flight exports total and one per caller. Class allocations
are fixed and do not borrow unused capacity. Different Basic accounts share
their class allocation but have separate caller limits; repeated sessions for
one account use the same caller bucket.

## Run

From this directory, create local credentials. The password hashes stay in an
ignored local file and no demo password is committed. Choose the same fixture
password for these four accounts if you intend to run the mixed workload:

```bash
htpasswd -B -c users.htpasswd alice
htpasswd -B users.htpasswd bob
htpasswd -B users.htpasswd carol
htpasswd -B users.htpasswd integration
```

In one terminal, start a local upstream:

```bash
python3 db_backend.py --database ./workload.sqlite3 --rows 50000 \
  --db-slots 6 --export-slots 2 --export-passes 16
```

In another terminal, validate and start Jul from this directory:

```bash
demo_dir=$(mktemp -d)
export JUL_EFFECTIVE_VERSION_KEY_FILE="$demo_dir/version-key"
go run ../../cmd/jul version-key init -file "$JUL_EFFECTIVE_VERSION_KEY_FILE"
go run ../../cmd/jul -check -config jul.toml
go run ../../cmd/jul -config jul.toml
```

Exercise the public and authenticated paths. `curl -u` prompts for the
password when none is included in the argument:

```bash
curl -i -H 'Host: quota.example.test' http://127.0.0.1:8080/public/
curl -i -u alice -H 'Host: quota.example.test' http://127.0.0.1:8080/account/
curl -i -u integration -H 'Host: quota.example.test' http://127.0.0.1:8080/export/
```

Send repeated requests to observe `429 Too Many Requests` and the upward-rounded
`Retry-After` header. The public route cannot select either identity-reserved
class. Basic credentials are verified by Jul before the corresponding account
class is selected. If an account is not explicitly mapped, it uses the public
fallback.

### Mixed authenticated workload

With the backend and Jul running, start the reproducible local workload:

```bash
python3 workload.py --accounts alice bob carol --flood-account alice \
  --duration-seconds 30 --export-workers 8 --export-rate-per-second 8 \
  --action-interval-seconds 0.5
curl -s http://127.0.0.1:3000/diag
```

The driver prompts for the shared local fixture password. It continuously
offers slow SQLite exports for `alice` while `bob` and `carol` perform indexed
account reads. It reports the actual ordinary-account set, requested duration,
elapsed time including in-flight drain, request status counts and p50/p95/p99 client latency;
the backend diagnostic endpoint reports observed database/export concurrency.
Redirects are not followed. After printing its summary, the driver exits
nonzero on transport failures, missing ordinary samples, no successful export
during a flood, an ordinary response other than `200`, or an export response
other than `200`, `429`, or `503`.
The `200` responses must also contain the fixture's account JSON or export CSV;
an HTML sign-in page is not a successful action. No response bodies are
retained in the summary. Allowed export overload responses still require inspection of the Jul reason
and backend health; the driver does not prove that every `503` was a quota
decision.
The export query and SQLite file are real local database work, but this fixture
is not a substitute for testing the deployment's database, storage, identity
provider, network, or hardware. Use the same workload against a representative
staging backend before drawing a production latency or capacity conclusion.

For a staging qualification, declare and save the run plan before measuring:
Jul revision/build tags; OS/kernel, CPU/memory, and database placement; the
real authentication and transport stack; accounts and session mix; normal
request rate and export concurrency; duration; baseline; p95/p99 objectives
from the service SLO; and error/latency abort thresholds. This fixture's
example profile is three Basic accounts, one export flood account with eight
HTTP workers offering eight exports/second, two ordinary accounts using a
closed loop with a 0.5-second pause after each response, and a five-minute
baseline and flood interval. The ordinary rate is at most two actions/second
per account and falls as response latency rises. Run the
baseline without exports:

```bash
set -o pipefail
python3 workload.py --accounts bob carol --skip-export-flood \
  --duration-seconds 300 --action-interval-seconds 0.5 | tee baseline.json
```

Then run the same ordinary-account mix while flooding one account:

```bash
python3 workload.py --accounts alice bob carol --flood-account alice \
  --duration-seconds 300 --export-workers 8 --export-rate-per-second 8 \
  --action-interval-seconds 0.5 \
  | tee export-flood.json
```

Keep ordinary-account request rates below their configured budgets. Under this
example's overload, operation-level 429 rate decisions and 503 in-flight
capacity decisions for the flood account are expected; ordinary-account 429/5xx,
a failed health check, or a backend concurrency bound violation is a failure.
Set the p95/p99 objectives and abort thresholds from the service SLO before
the run; the fixture does not invent a deployment latency target. Preserve
both JSON summaries, Jul logs, `/diag` output, and Console per-policy rate and
operation-slot utilization. Stop immediately if an abort threshold is crossed.
After the run, stop new traffic, allow in-flight work to drain, inspect the
final diagnostics, stop Jul and the fixture backend, and remove the local
SQLite file and generated credentials.
Remove the temporary effective-version key directory after stopping Jul. Real
deployments must provision and retain that protected key securely.

When the managed Admin API is enabled, use the same complete TOML candidate
with `jul plan --endpoint <admin-endpoint> --config jul.toml` and then the
reviewed `jul apply` workflow. The server validates and publishes the
candidate; the Console's guided editor submits typed preview/publish operations
against that same server-owned configuration. File-owned configuration remains
read-only remotely.

## Limits

This example demonstrates local authentication, SQLite-backed mixed request
accounting, and per-operation HTTP-handler concurrency only. It does not
qualify production latency, HTTP/2 or HTTP/3, real authentication providers,
application/database lifetime accounting, overload protection, early mTLS
admission, or managed-edge policy. The HTTP operation cap does not prove that
database work stopped when a client disconnects; the application must hold
database permits until work finishes or termination is confirmed. Keep account
credentials outside version control and use TLS and a suitable identity
provider for deployments beyond a local fixture.
