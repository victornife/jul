# First-proxy baseline fixture (#787)

Disposable **Linux/macOS Bash, Python 3, curl** fixture. No external service,
provider, admin listener, credentials or application installation is required.
Use a verified published package, not an implicit source build. The recorded
[baseline](../../docs/reviews/2026-12-10-787-first-proxy-baseline.md) pins
v2.4.0 Linux/arm64 Full and Lean. Other platforms are not qualified here.
This fixture is not Ask Jul implementation or a production configuration.

Read the [trial protocol](../../docs/specs/ask-jul-trial-protocol.md) **before**
rehearsing. Participants receive the task card, not the answer key below.
The [Release 1 decision](../../docs/specs/ask-jul-release1.md) defines the
proposed delivery boundaries.

## Preparation

1. Follow [release verification](../../docs/release.md#verifying-a-download).
   Record archive digest, attestation result, `jul version` and
   `jul capabilities --json`. Do not replace an established installation's key.
2. Use a disposable working directory and absolute paths below. Set `JUL_BIN`
   to the extracted package's executable and `FIXTURE` to this directory.
   Never source an existing deployment's environment. These commands create
   only synthetic data and a new local effective-version key.

```bash
export JUL_BIN=/absolute/path/to/extracted/package/jul
export FIXTURE=/absolute/path/to/jul/examples/ask-jul-baseline
umask 077
export LAB="$(mktemp -d /tmp/jul-787.XXXXXX)"
cp "$FIXTURE/jul.toml" "$LAB/server.toml"
"$JUL_BIN" version
"$JUL_BIN" capabilities --json
"$JUL_BIN" check -config "$LAB/server.toml"
"$JUL_BIN" check -config "$FIXTURE/fixed.toml"
"$JUL_BIN" version-key init -file "$LAB/effective-version.key"
printf 'LAB=%s\n' "$LAB"
```

Ports **18081, 18082, 18083 must be free**. If occupied, stop and choose another
host; do not kill someone else's process. Do not treat a response from an
already-running service as fixture evidence. Check each foreground terminal
for successful binding and keep it open. Copy the three exported absolute
paths into the additional terminals; environment exports do not cross terminals.

## Run

Terminal A:

```bash
python3 -m http.server 18082 --bind 127.0.0.1 --directory "$FIXTURE/portal"
```

Terminal B:

```bash
python3 -m http.server 18083 --bind 127.0.0.1 --directory "$FIXTURE/api"
```

Terminal C:

```bash
"$JUL_BIN" serve -config "$LAB/server.toml" \
  -effective-version-key-file "$LAB/effective-version.key"
```

Terminal D (bypass shell proxy settings and user curl configuration). Each
response body is a license comment followed by one marker line, so every
check below asserts that exact line and exits non-zero on a mismatch or HTTP
failure:

```bash
set -o pipefail
get() { curl -q --noproxy '*' --fail --silent --show-error --max-time 5 "$1"; }
get http://127.0.0.1:18082/api/ | grep -x 'PORTAL-FALLBACK'
get http://127.0.0.1:18083/api/ | grep -x 'API-EXPECTED'
get http://127.0.0.1:18081/ | grep -x 'PORTAL-OK'
get http://127.0.0.1:18081/api/ | grep -x 'PORTAL-FALLBACK'
"$JUL_BIN" help check
"$JUL_BIN" capabilities --json
"$JUL_BIN" doctor --config "$LAB/server.toml" --json
```

Expected marker lines in order: `PORTAL-FALLBACK`, `API-EXPECTED`,
`PORTAL-OK`, `PORTAL-FALLBACK`, each from an HTTP 200 response. The fourth
line is the unexpected match: valid configuration sends `/api/` to the portal. A successful `check` or
`doctor` does **not** establish that the intended backend was reached.
Doctor's default is local/network-free. Warning details are platform dependent.

## Answer key, correction and reset

Intended outcome: `/` serves `PORTAL-OK`; `/api/` serves `API-EXPECTED`.
The exact `/api/` location overrides the otherwise longer-prefix API route
and sends the request to the portal. This is valid configuration, not a router
defect. See [canonical matching](../../docs/core-http.md) and the
[Console route tester](../../docs/console.md#route-tester). No Console is needed
to reproduce it; Lean supports all serving behavior here.

Stop **only Jul in Terminal C with Ctrl+C**, then in Terminal D:

```bash
diff -u "$FIXTURE/jul.toml" "$FIXTURE/fixed.toml"
# Expected exit 1: the accidental exact location is removed.
cp "$FIXTURE/fixed.toml" "$LAB/server.toml"
"$JUL_BIN" check -config "$LAB/server.toml"
```

Repeat Terminal C's serving command, then:

```bash
get http://127.0.0.1:18081/ | grep -x 'PORTAL-OK'
get http://127.0.0.1:18081/api/ | grep -x 'API-EXPECTED'
```

Both assertions must succeed: `/` serves `PORTAL-OK`, `/api/` serves `API-EXPECTED`. This is a **file-owned stop/check/start**
recovery, not managed apply, zero-downtime proof or remote postcondition proof.
For another trial: stop Jul, copy `jul.toml` over `$LAB/server.toml`, validate,
and restart with the same lab key. Repeat the four marker assertions to prove reset.
Never edit the checked-in fixtures during a trial.

## Cleanup

Ctrl+C in C, A and B; wait for each foreground process to exit. There must be
no remaining fixture listener on the three ports. Remove only the two files
created above, then the now-empty lab directory:

```bash
rm -- "$LAB/server.toml" "$LAB/effective-version.key"
rmdir -- "$LAB"
unset LAB
```

If `rmdir` fails, inspect the directory; do not recursively delete unknown
contents. The downloaded package and repository are deliberately retained.
Repeat with the other profile in a new lab directory. Missing Console/importer
in Lean is expected, not a reason to rebuild or enable a provider.

## Diagnosis variant (#792)

[diagnose/](diagnose/README.md) adds a lab-only admin listener, JSON access log
and ground truth for the read-only route/upstream diagnosis design. It is
native-tool evidence only and needs no provider.
