# Contributing to Jul.IA

Thank you for your interest in Jul.IA. This document covers coding standards,
documentation conventions, and the contribution workflow.

## Code of conduct

Participation in Jul.IA community spaces is governed by the
[Code of Conduct](CODE_OF_CONDUCT.md). All contributions are evaluated on
technical merit aligned with the project's vision.

## Getting started

1. **Fork** the repository.
2. **Clone** your fork and create a feature branch.
3. **Install** Go 1.27.5 or later and ensure `$GOPATH/bin` is in your `$PATH`.
   CI and release builds select the version in `go.mod`; the Docker builder must
   use the same patch version. See [compatibility.md](docs/compatibility.md#supported-build-toolchain-and-platforms).
4. **Run tests** before opening a PR:
   ```bash
   make ci-fast          # lean build — fast, catches most issues
   ```
   If your change touches an opt-in feature (anything behind a build tag such
   as `grpc`, `wasmplugins`, `stream`, `http3`, `waf`, `consul`, `kubernetes`,
   `acme`, `console`, `otel`, `importer`, `brotli`, or `zstd`), also run:
   ```bash
   make ci-full          # full-tag Go build, lint, test, vulncheck, license
   ```
   For the closest local approximation of the full merge gate, run:
   ```bash
   make ci-pr            # ci-full + go vet + generated-check + config-check + docs-check
   ```
   Changes to RBAC, WAF, WASM plugins, or their build-tag boundaries can run the
   focused gate directly:
   ```bash
   make security-gates   # lean/full negative tests + package coverage floors
   ```
   `make ci-pr` also runs this focused security gate.

   **What `ci-pr` does not cover** (still requires a CI push):
   - repository-wide coverage floor enforcement
   - Windows / macOS platform lanes
   - frontend typecheck/lint/coverage tests (run `make console-check` separately)
   - Playwright E2E
   - benchmark / fuzz / soak smoke

   The race detector needs a CGO C toolchain, so it is not part of `ci-pr`, but
   it is reproducible locally with `make test-race` (mirrors the CI `race` job;
   ~20–25 min). Run it before touching `internal/app`, `internal/server`,
   `internal/admin`, or `internal/upstream` — those packages carry the
   concurrency-sensitive apply/reload and admission paths.

### Hosted PR validation

The hosted `coverage gate` reports the combined CI result. The full suite
covers product code, build tags, dependencies, workflow changes, and diffs
outside the editorial allowlist. Codecov enforces the 90% patch target.

Regular-file edits limited to the public website's editorial files, this
guide, or the code of conduct qualify for the shorter suite. Eligibility
requires the exact PR merge diff and active `main` rules requiring
`coverage gate` from GitHub Actions and `codecov/patch` from Codecov. The
shorter suite still validates documentation, builds and tests the Console,
uploads Console coverage, and checks the public website in a browser. Add
the `ci-full` label before a new PR run to request full validation.

The weekly `CI timing` workflow publishes median and 90th-percentile
latency, runner queue time, cancellations, and reruns. Maintainers can run
it on demand from Actions and download the sample data for comparisons.

### Git hooks (optional local gate parity)

Repo-managed Git hooks mirror the CI **fast** gates so common failures surface
before you push. Install them in one command (safe to re-run):

```bash
make hooks                 # or: sh scripts/install-hooks.sh
# Windows (PowerShell):    pwsh scripts/install-hooks.ps1
# Any platform, directly:  git config core.hooksPath .githooks
```

What they check:

| Hook | Checks | Mirrors |
|------|--------|---------|
| `pre-commit` | `gofmt` on staged Go files | CI `gofmt` gate |
| `pre-push` | `gofmt`, `go vet`, `go build`, and `go test` for changed Go packages; compatible `golangci-lint` and affected Console checks **when usable** | Fast affected-scope subset of CI |

The hooks are **non-destructive** (they only check, never rewrite files) and easy
to bypass on purpose: pass `--no-verify` to a single `git commit`/`git push`, or
set `JUL_SKIP_HOOKS=1` to disable them entirely. Uninstall with
`git config --unset core.hooksPath`.

The pre-push hook deliberately avoids repeating platform-dependent E2E tests and
repository-wide work on every branch push. An unavailable or incompatible
optional tool is reported as skipped instead of blocking unrelated code; the
corresponding hosted CI gate remains authoritative.

The repository-wide documentation schema scan is intentionally CI-owned. Set
`JUL_HOOK_FULL_DOCS=1` for a push to opt into it locally when a working Python
interpreter is useful for a docs-focused change.

**Parity and limits.** The hooks are a fast subset, not the whole pipeline. They
do **not** run the full build-tag profile, the race detector (needs a CGO
toolchain), the coverage floors, `govulncheck`, or the bench/fuzz/soak smoke
jobs — those still run in CI, and you should run `make ci-full` /
`make vulncheck-full` before a release-sensitive change. A green pre-push is a
good signal, not a guarantee the full CI will pass.

### Console coverage gates

`make console-check` runs typecheck, lint and the full Vitest coverage command
once. `pnpm --dir internal/admin/ui run test` remains the fast plain-test path.
The existing global statement floor is 58% in both local and CI coverage;
branches/functions/lines remain 45/40/50. The owning
[`coverage-policy.json`](internal/admin/ui/coverage-policy.json) additionally
enforces aggregate config/client >=80% statements and >=70% branches, history
>=80% statements, plus individual ConfigPanel/reducer >=80% statement floors.
These exact-file gates prevent helper coverage from masking the core apply flow.

The report companion fails on empty production matches, missing target files or
missing summary/raw reports. It writes per-file/global/area counts to
`internal/admin/ui/coverage/contract-summary.json`. The normal coverage command
also tests those failure boundaries. For an independent enforcement proof, run
`pnpm --dir internal/admin/ui run test:coverage:probes`; it temporarily raises
one named metric at a time, requires the full suite to pass and only that gate
to fail, restores the policy and reruns the unmodified gate. See the
[dated evidence](docs/audit/2026-10-13-console-coverage.md). Never exclude a
hard-to-test target, ignore statements or lower a floor to obtain a pass.

### Security-package gates

`make security-gates` enforces the dedicated fail-closed matrices and statement
coverage floors for `internal/rbac`, `internal/waf`, and `internal/plugins`.
The thresholds and exact baseline live in
`scripts/security-package-coverage.json`; the checker fails distinctly when a
required package is absent from the profile, so build-tag drift cannot turn a
missing package into a false pass.

Do not lower a security-package floor just to make a pull request green. Add a
linked rationale covering the changed trust boundary and replacement evidence.
See [docs/security-testing.md](docs/security-testing.md) for the negative matrix,
local commands, exit-code contract, and floor-change policy.

### Upgrading Coraza or the embedded CRS

Review the upstream changes against Jul's connector and the embedded CRS
directives Jul actually loads. In particular, check request-body error and
argument-limit signals, response inspection, compiled rule/exception metadata,
and audit relevance, status precedence, and writer/formatter behavior.

Run the WAF suite without `-short` or `-race` so the request and response
allocation calibration actually runs. Check phase-5 audit accounting separately
under the race detector and exercise the same WAF policies across routes:

```bash
go test -count=1 -tags waf ./internal/waf
go test -race -count=1 -tags waf ./internal/waf ./internal/inspection -run 'Test(GovernedWAF.*Audit|Logging|ChargeCommitted)'
go test -count=1 -tags 'waf http3' ./internal/app -run '^TestWAFArgumentGuardAndResponseInspectionAcrossRoutes$'
```

The phase-5-only audit test distinguishes a pre-construction reservation from
writer reconciliation: a late match must be accounted for even when formatting
is refused, and it must not change the response or leave charges behind.
Re-run deployment-specific rule and upload fixtures and record changes to
operator-visible behavior in [the WAF guide](docs/waf.md). These checks cover
Jul's supported accounting contract, not hard RSS or aggregate spool quotas.

### Dependency vulnerability scanning

Before opening a PR, check for known vulnerabilities in the dependency tree
using `govulncheck`:

```bash
go install golang.org/x/vuln/cmd/govulncheck@latest
govulncheck ./...                                      # lean build tags
govulncheck -tags "brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf" ./...
```

The CI `vulncheck` job will fail the build if any vulnerable dependencies are
detected. If a finding is known (e.g., a transitive dependency with a disclosed
but non-reachable vulnerability in your configuration), document the exception
in an issue comment and link the issue in your PR description.

### Repository health badges

The README uses maintained services for the badge categories in the
[2022 badge article](https://medium.com/@i.egilmez/top-5-badges-that-will-show-your-github-repository-is-well-tested-trusted-4edd3bd132b3):

| Article service | Repository badge |
| --- | --- |
| Snyk | Public repository security badge; a `monitored` label is not a zero-vulnerability claim. |
| Codecov | Existing coverage badge, unchanged. |
| LGTM | CodeQL workflow status. LGTM shut down in December 2022. |
| Code Climate | Qlty maintainability rating. |
| Thundra Foresight | Existing Tests & CI workflow status, not Foresight-specific metrics. |

The CodeQL badge tracks the existing GitHub-managed default setup workflow.
Its languages and query suite are managed in the repository's code scanning
settings; this badge integration does not change them or add a custom workflow,
new repository secrets, or an advanced-setup requirement. The badge reports
workflow completion, not an alert count or proof that the repository has no
vulnerabilities. It is not evidence of explicit lean/full build-tag coverage.

Qlty's GitHub app is connected to `victornife/jul`; the README displays its
measured [maintainability rating](https://qlty.sh/gh/victornife/projects/jul).
Badge snippets are available in the project's **Settings > Badges**. To
configure Qlty for another repository, follow the
[setup guide](https://docs.qlty.sh/cloud/quickstart).

No Qlty coverage uploader is needed; Codecov remains the coverage provider.
See [Qlty's badge documentation](https://docs.qlty.sh/coverage/status-badges).
The Tests & CI badge reflects the existing workflow's aggregate outcome,
including its lean/full test lanes. It does not expose passed/failed/skipped
counts, successful-test percentages, or setup/teardown utilization; those
Foresight metrics are not collected by this integration.

## Coding standards

- Go style follows `gofmt` and `golangci-lint`.
- Build tags for optional features use `//go:build <tag>`.
- Every `_stub.go` file must provide a clear error when the tag is missing.
- Config changes require updates to `internal/config/schema.go` and
  `internal/config/validate.go`.
- New handlers and middleware must have table-driven tests.
- Panics are contained: `middleware/recover.go` catches them; re-panic only
  `http.ErrAbortHandler`.

### Error handling and sentinel errors

Preserve error context with wrapping instead of discarding it. When a lower-level
error is relevant, wrap it with `%w` so callers can still use `errors.Is` and
`errors.As` to inspect the failure. For expected, reusable failure modes, prefer
small package-level sentinel errors over ad hoc strings or boolean flags; export
those sentinels when other packages need to match them. The repository's current
sentinel set includes `ErrNoAvailableBackend`, `ErrRestartRequired`,
`errFetchBlocked`, `errBodyTooLarge`, and `egress.ErrBlocked`. For
lifecycle/cleanup code, prefer `io.Closer` and make teardown deterministic so
resources are released even when a later step fails.

## Documentation conventions

Every feature change must include docs. The rule is simple: **if a user could
configure it, they must be able to read about it.**

### Where docs live

| Audience | Location |
|----------|----------|
| New users evaluating the project | `README.md` (overview + quick-start only) |
| Operators configuring the server | `docs/configuration.md` (canonical reference) |
| Developers using a specific feature | `docs/<feature>.md` (deep-dive) |
| Contributors | `CONTRIBUTING.md` (this file) |

### Writing docs

1. **Use clear headings.** A reader should know what a section covers from its
   title alone.
2. **Provide concrete examples.** Every config key should have a copy-pasteable
   TOML snippet.
3. **State defaults explicitly.** Use tables with a "Default" column.
4. **Document build tags.** Every optional feature must state its build tag
   prominently.
5. **Document limitations.** If a feature does not support something (e.g.,
   WebSocket over HTTP/3), say so explicitly.
6. **Keep cross-links working.** Use relative paths (`docs/cache.md`, not
   absolute URLs).
7. **Match code and docs.** When a default or behavior changes, update the doc
   in the same PR.

### Semantic authorities and drift correction

Human-facing docs may repeat objective facts for operator usability, but they do
not become another source of truth. `scripts/docs-check.py` runs the
cross-artifact guard against the existing authorities below:

| Fact | Authority | Change/regenerate |
| --- | --- | --- |
| Configuration structure/defaults/value metadata | `docs/generated/config-metadata.json` and the config-contract sources behind it | edit the real config/config-contract source; run `make config-contract-generate` |
| Lifecycle/restart classification | `internal/lifecycle` via `docs/generated/config-lifecycle.json` | edit the lifecycle registry; run `make lifecycle-generate` |
| Metrics | `docs/metrics-contract.json`, backed by the runtime contract tests | change the #126-owned runtime/contract source; run its owner tests |
| Product maturity/delivery | `docs/feature-status.yaml` | make the explicit product-status decision there, then update the human projection |
| Build capabilities | shipped `jul capabilities --json` plus generated capability metadata | change the existing build-capability source, never a docs allowlist |
| External API | `docs/generated/openapi.json` | change the API route/DTO authority; run `make api-contract-generate` |
| Remote CLI commands | shipped `jul --help` | change the CLI implementation/help surface |
| Remote CLI exits | `internal/adminapi.ExitCodes()` via `jul capabilities --json` | change the admin API exit contract and owner tests |
| Current programme execution | GitHub issue `#62` | update the tracker rather than duplicating current execution state in prose |

When `docs-check` reports semantic drift, fix the stale consumer unless the
machine authority is itself intentionally changing. Generated files under
`docs/generated/` must never be hand-edited. The guard is read-only and
network-free: it consumes committed projections and the locally built shipped
CLI. It deliberately ignores subjective prose and historical review archives.

For a full contract check after changing an authority, run:

```bash
make generated-check
python3 scripts/docs-check.py
python3 scripts/test_docs_check.py
python3 scripts/test_semantic_drift.py
```

The #128-specific CI lane additionally measures `scripts/semantic_drift.py` with
branch coverage and fails below 90%. Do not weaken an owner check or add a broad
suppression list to silence a real mismatch.

The per-issue "added Go production statements >= 90%" gates measure only lines
a change actually adds or edits: `scripts/strip_moved_lines.py` drops added
lines that are verbatim copies of lines removed in the same diff, so a pure
file split is not charged for pre-existing code it moved. Keep structural moves
in their own commits with no edits, so the filter and reviewers see them as
moves.

### Adding a new feature

When adding a new feature, include **all** of these in your PR:

- [ ] Code implementation with tests (`*_test.go`).
- [ ] Config schema update (`internal/config/schema.go`).
- [ ] Config validation (`internal/config/validate.go`).
- [ ] Lifecycle disposition for every new configuration leaf
      (`internal/lifecycle/registry.go`), then `make lifecycle-generate`.
- [ ] Description for every new configuration leaf (a Go doc comment on the
      field, or an `internal/configcontract.DescriptionOverrides` entry when
      none applies), then `make config-contract-generate`.
- [ ] Admin diff support (`internal/admin/diff_helpers.go`) when applicable.
- [ ] Documentation in `docs/<feature>.md` or update to `docs/configuration.md`.
- [ ] README mention (brief, with a link to the deep-dive doc).
- [ ] Example config in `testdata/<feature>.toml` or `examples/<feature>/`.
- [ ] Security/threat note update in `SECURITY.md` or `docs/<feature>.md` when
      security-relevant.
- [ ] `CHANGELOG.md` entry under `[Unreleased]`.
- [ ] Metrics update in `internal/observability/metrics.go` when applicable.

When adding operator-facing consequences to a configuration preview, generate
them beside the server-side domain diff or policy owner. Keep claims bound to
candidate evidence, mark unobserved runtime outcomes explicitly, and test that
typed and raw previews agree; do not derive policy advice from frontend
configuration heuristics.

### Adding a configuration field

The configuration lifecycle is closed-world: every public TOML leaf must have
exactly one disposition, and CI fails when one is missing. Follow this order:

1. Add the field to `internal/config/schema.go` with its `toml` tag.
2. Add validation to `internal/config/validate.go`.
3. Add its lifecycle entry to `internal/lifecycle/registry.go`. Classify what
   the code **already does** — never mark a field `hot_reload` in anticipation
   of work that has not landed. If the effective value needs different
   comparison semantics (a file-content digest, an order-insensitive list, a
   secret digest, a per-listener grouping), add a case to `specialExtractor`.
4. Run `make lifecycle-generate` and review the diff in
   `docs/config-lifecycle.yaml` and `docs/generated/config-lifecycle.{md,json}`.
   Never hand-edit those files: they are outputs, and the runtime does not read
   them.
5. Run `make config-contract-generate` and review the diff in
   `docs/generated/config.schema.json`, `config-metadata.json` and
   `config-reference.md` (ADR 0019 §21-23). These are also outputs, rendered
   from `config.SchemaPaths()`, the lifecycle registry, `docs/config-value-contract.json`
   and the small capability/resource/description tables in
   `internal/configcontract`. A new leaf needs a description (a Go doc comment
   on the field is usually enough); `make generated-check` fails otherwise.
6. Update conceptual prose in `docs/reload-semantics.md` only when the
   transition semantics changed — the per-field table is generated.
7. Verify with `make generated-check` (which `make ci-pr` runs) and
   `go test ./internal/lifecycle ./internal/config ./internal/configcontract`.

A stale artifact fails with the exact regeneration command, so a missing
regeneration is never a guess.

### Adding NGINX migration evidence

Treat `testdata/nginx-corpus/` as a reviewed compatibility contract, not a bag
of parser examples. A fixture change must update its origin/license README,
strict manifest, assessment/candidate golden, `coverage.json` when category
evidence changes, and the generated `inventory.json`. Never add proprietary
configuration, production endpoints, credentials, private keys, arbitrary
traffic, or an externally derived sample without explicit license/privacy
review.

Run:

```bash
go run -tags importer scripts/nginx-corpus-report.go -write
make nginx-corpus-check
make nginx-migration-e2e
```

Review the inventory diff; do not use `-write` as an automatic blanket golden
update. See [the corpus guide](docs/nginx-migration-corpus.md) for the scenario,
sanitization, comparison, protocol-decision, and deferral rules.

### Changelog entries

Add an entry to `CHANGELOG.md` under `[Unreleased]` for every user-visible
change:

- **Added** for new features.
- **Changed** for behavior changes.
- **Fixed** for bug fixes.
- **Security** for vulnerability fixes.

Move entries into a version section at release time.

## Commit message style

Use conventional commits when possible:

- `feat:` — new feature
- `fix:` — bug fix
- `docs:` — documentation only
- `test:` — adding or correcting tests
- `refactor:` — code change that neither fixes a bug nor adds a feature
- `chore:` — build process or auxiliary tool changes

Example:

```
feat(cache): add stale-if-error support

When a background revalidation encounters a 5xx upstream error,
extend the stale-serving window by the configured stale_if_error
duration. This protects clients from backend outages.

Closes #42.
```

## Pull request process

1. Open a **draft PR** early for feedback.
2. Ensure CI passes (`make ci-fast`; `make ci-full` if build-tagged features changed).
3. For any user-visible gateway/runtime capability, complete the
   [NGINX migration impact](#nginx-migration-impact-definition-of-done) section
   below.
4. Request review from at least one maintainer.
5. Address review comments and mark conversations as resolved.
6. Maintainers will merge when approved and CI is green.

### NGINX migration impact (Definition of Done)

Jul ships an NGINX configuration importer (`internal/migrate/nginx`, `jul import
nginx`) and a migration compatibility corpus (`testdata/nginx-corpus`,
[docs/nginx-migration-corpus.md](docs/nginx-migration-corpus.md)). Without a
standing rule, product changes silently make that importer/corpus stale — this
already happened twice in one migration-focused effort (#367): a stale
`h2c`/`http2` listener mapping that quietly left `grpc_pass` unable to serve
real traffic, and a PROXY-protocol wire-format gap (v2 support existed in the
runtime but was never exercised by the corpus).

For every PR that adds or changes a **user-visible gateway/runtime capability**,
answer this question and include the answer in the PR description:

> Does an NGINX directive, module behavior, configuration pattern, or existing
> Jul migration assessment correspond meaningfully to this capability?

**If no**, write `NGINX migration impact: not applicable` with a short
rationale when the answer isn't obvious. Do not invent NGINX scope for
Jul-specific internals or operability features that have no source analogue.

**If yes**, choose exactly one disposition and do the matching work:

| Disposition | When | Required work |
| --- | --- | --- |
| **Supported** | Jul can now represent the NGINX construct faithfully | Importer mapping, assessment code/registry entry, provenance/target mapping, generated candidate, strict validation, a corpus fixture with goldens, real NGINX-vs-Jul E2E where the corpus harness supports it, and migration docs |
| **Approximated** | Jul represents it with a documented semantic difference | The approximation code, an explanation of the exact difference, operator guidance, and corpus/E2E evidence for the affected dimension |
| **Blocking** | Jul still cannot represent the source safely | Keep (or add) the blocking finding with a specific reason; improve guidance if useful. Never create runtime work merely for directive-count parity |
| **Not applicable** | No meaningful source analogue exists | State it explicitly; this is not a way to skip the other three when one does apply |

**Bidirectional regression rule.** If your change modifies behavior the
importer already maps, re-audit that classification — still equivalent stays
`supported`; a new semantic difference becomes `approximated`; something now
unsafe or unrepresentable becomes `blocking`. A report label's backward
compatibility is never a reason to keep an inaccurate `supported`
classification.

Include in the PR description: reviewed (yes/no), disposition, assessment
codes affected, corpus fixtures affected, real migration E2E affected, docs
affected, and a short rationale. Automation must never infer semantic
equivalence solely from matching config-field names.

## Release process

Only maintainers cut releases. See `docs/release.md` for the full checklist.

## Questions?

- Open a **discussion** for questions about usage or architecture.
- Open an **issue** for bugs or feature requests.
- Join the community channels listed in the repository README.

## Licensing & DCO

Jul.IA is licensed under the **GNU Affero General Public License v3.0 or later**
(AGPL-3.0-or-later). By contributing to this project, you agree that your
contributions will be licensed under the same terms.

We use the **Developer Certificate of Origin (DCO)**. By submitting a pull
request, you certify that you have the right to submit the code and that you
agree to the DCO (https://developercertificate.org).

All commits must include a `Signed-off-by:` line indicating who authored the
work. Use `git commit -s` to add it automatically:

```bash
git commit -s -m "feat(cache): add stale-if-error support"
```

The repository also uses the **DCO GitHub App**, which blocks pull requests
that contain commits without a `Signed-off-by` line.
