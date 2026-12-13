# Route/upstream diagnosis fixture (#792)

Lab-only additions to the [#787 first-proxy fixture](../README.md) for the
[#792 diagnosis design](../../../docs/specs/ask-jul-diagnose.md). This is native-tool
evidence only. It contacts no model provider and reads no deployment data.

| File | Purpose |
| --- | --- |
| `lab-overlay.toml.in` | Fragment adding a JSON access-log file, a loopback admin listener on 18090 and two RBAC principals. Not a standalone configuration. |
| `ground-truth.json` | Expected native facts and finding code for each scenario, and the permission matrix |

Run the oracle from the repository root with an extracted package binary:

```bash
python3 scripts/askjul-diagnose-fixture.py --jul /absolute/path/to/jul \
  --evidence /tmp/diagnose-native.json
```

Ports 18081, 18082, 18083 and 18090 must be free. If any has a listener, the
script stops before starting anything. It builds `server.toml` from
`../jul.toml` or `../fixed.toml` plus the overlay inside a new `0700`
directory, validates each with `jul check`, generates per-run tokens in the
environment only, and removes the directory unless `--keep` is given. The
evidence file replaces the lab path with `$LAB` and never contains a token.

To check the reference classifier against its counterexamples without a
binary, ports or a lab directory, run:

```bash
python3 scripts/askjul-diagnose-fixture.py --self-test
```

Expected output ends with:

```text
S1-wrong-route                       finding=route.unexpected_selection         evidence=simulated_and_observed
S4a-no-observation                   finding=evidence.observation_unavailable   evidence=simulated_only
S3-file-active-divergence            finding=config.file_active_divergence      evidence=simulated_and_observed_disagree
S3b-after-reload                     finding=None                               evidence=simulated_and_observed
S2-intended-route-upstream-error     finding=upstream.error_observed            evidence=simulated_and_observed
S4b-stale-after-restart              finding=evidence.stale_generation          evidence=stale
permissions {'anonymous_logs_tail': 401, 'reader_logs_tail': 200, 'reader_status': 200, 'reader_route_test': 403, 'admin_route_test': 200}
PASS 6 scenarios in 0.6s
```

The finding codes come from the script's reference classifier, which is the
acceptance oracle for #792. Jul does not ship a diagnosis command yet.
