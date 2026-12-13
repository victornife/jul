# #807 Route Tester source provenance — reproduction evidence

Fixture: `examples/ask-jul-baseline` (the #806 S3 setup). In `jul.toml` an
exact `/api/` location shadows the `/api/` prefix and sends the probe to the
portal (`PORTAL-FALLBACK`, port 18082); `fixed.toml` removes that location, so
the prefix routes it to the API upstream (`API-EXPECTED`, port 18083). The probe is `GET /api/` on
`127.0.0.1:18081`.

```sh
go build -buildvcs=true -tags "brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf" -o /tmp/jul ./cmd/jul
AUTH=managed    docs/reviews/evidence/2026-12-13-807/repro.sh /tmp/jul /tmp/out/managed
AUTH=file_owned docs/reviews/evidence/2026-12-13-807/repro.sh /tmp/jul /tmp/out/file_owned
```

The script starts Jul and two `http.server` upstreams on ports 18081–18083 and
18090. It captures stage 1 (initial), then replaces the configuration file
with `fixed.toml` and captures stage 2 at once, *before* any publish. It then
publishes the change — `POST /reload` (file-owned) or refresh + adoption
preview + `POST /api/v1/config/adopt-external` (managed) — and captures stage
3. Each stage reads live traffic first, then the legacy and v1 route tests,
the export (routes trimmed) and the status. Under file-owned authority the
watcher reloads about 300 ms after an edit, so stage 2 shows the divergence
only because it is taken immediately; under managed authority the watcher only
reports drift and the divergence persists until adoption.

`before/` was produced by `origin/main` 5cce608e; `after/` by this branch.
`console-*.txt` is the text of the Route Tester provenance block, read by
Playwright from the embedded Console of the same binaries on `/routes`.

## Results

| Build | Authority | Stage | Live traffic | Tester target | `provenance` |
| --- | --- | --- | --- | --- | --- |
| before | managed | edited, not adopted | PORTAL-FALLBACK | 18083 (API) | absent |
| before | managed | after adopt | API-EXPECTED | 18083 | absent |
| before | file_owned | edited, not reloaded | PORTAL-FALLBACK | 18083 (API) | absent |
| before | file_owned | after reload | API-EXPECTED | 18083 | absent |
| after | managed | edited, not adopted | PORTAL-FALLBACK | 18083 (API) | `saved_configuration`, source `d649be311b4f05dc` ≠ serving `fdb8f75e2be7a73f` |
| after | managed | after adopt | API-EXPECTED | 18083 | `saved_configuration`, source = serving `d649be311b4f05dc` |
| after | file_owned | edited, not reloaded | PORTAL-FALLBACK | 18083 (API) | `configuration_source`, source `30b6109ae7f903bb` ≠ serving `fb61f4727bab9a32` |
| after | file_owned | after reload | API-EXPECTED | 18083 | `configuration_source`, source = serving `30b6109ae7f903bb` |

Legacy `POST /api/routes/test`, `POST /api/v1/routes/test` and
`GET /api/v1/config/export` return the same provenance at every stage; route
selection, `base_version` and every pre-existing field are unchanged.

Before, the Console showed the route-test result with no indication of what it
evaluated (`console-managed.txt`: "no provenance shown"). After, while the edit
is unadopted it shows:

> Evaluated: Saved configuration · version d649be311b4f05dc — When this test
> ran, the serving configuration was version fdb8f75e2be7a73f. Live traffic
> follows the serving configuration until a reload or apply publishes this one.

and after adoption it keeps the label and says the serving configuration was
the same version. Both versions are raw configuration revisions (hashes of the
unresolved configuration), so "source = serving" in the table means the source
and the serving snapshot had the same raw configuration revision. The effective
serving identity is `serving_version` in `GET /api/v1/status`, a separate
namespace.

`repro.sh` installs its cleanup trap before the first upstream starts, so a
failure at any step stops every child and removes the lab directory.
`scripts/test_route_tester_provenance_repro.py` covers that early-failure path.
The trap was moved after this evidence was captured. A rerun of both authority
modes with the updated script reproduced the same tester targets, provenance,
exports and upstreams; the only difference was the license header in the
upstream HTML, which the committed live-traffic files omit.

The #806 oracle (`scripts/askjul-diagnose-fixture.py`, from PR #806) passes all
six scenarios on both builds; its permission probe still reports
`reader_route_test` 403 and `admin_route_test` 200.
