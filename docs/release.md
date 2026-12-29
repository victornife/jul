# Releases

> How Jul.IA (`jul`) is built, published, verified, and installed. Releases are
> cut by [`.github/workflows/release.yml`](../.github/workflows/release.yml) when
> a `v*` tag is pushed or the workflow is explicitly dispatched at an existing
> immutable `v*` tag. The build/test gate **and** five-minute release
> soak-smoke must both be green — a regression cannot ship under a tag. The
> smoke gate is release-blocking evidence, but it does not replace ADR 0005's
> long-running GA-soak minimums.

## Contents

- [What ships](#what-ships)
- [Variants](#variants)
- [How a release is produced](#how-a-release-is-produced)
- [Release candidates](#release-candidates)
- [v2.5.0 release verification](#v250-release-verification)
- [Published v2.4.0 verification](#published-v240-verification)
- [Verifying a download](#verifying-a-download)
- [Installing](#installing)

## What ships

Each release attaches, for every platform × profile:

| Asset | What it is |
| --- | --- |
| `jul_<ver>_<os>_<arch>_<profile>.tar.gz` / `.zip` | The archive (binary + `server.toml` + `README` + `SECURITY` + SBOM). `.zip` for Windows, `.tar.gz` otherwise. |
| `…​.sha256` | SHA-256 of that archive. |
| `SHA256SUMS` | One file with the checksums of every archive. |

For releases built with archive attestation, each finished archive has a
keyless **build-provenance** attestation. Each binary also carries a
**build-provenance** attestation and an
**SBOM (SPDX JSON)** attestation, both keyless-signed via Sigstore and verifiable
with `gh attestation verify` (see [below](#verifying-a-download)). The SPDX SBOM
is also bundled inside each archive as `jul.spdx.json`.

The packaged README and Getting Started guide keep links to bundled files
(including `LICENSE`, setup guides and media) relative for offline use. Links
to other repository documentation and examples are pinned to the exact source
ref: the full `HEAD` SHA for local `build-release.ps1` archives and the immutable
version tag for official releases. Both paths verify the staged archive's README
and linked guide, including their markers and links, before distribution.

## Variants

Releases are a matrix of **operating system × architecture × profile**.

**OS / arch:**

| OS | `amd64` | `arm64` |
| --- | --- | --- |
| Linux | ✅ | ✅ |
| Windows | ✅ | ✅ |
| macOS (Darwin) | ✅ | ✅ |

**Profiles** (same split as CI):

| Profile | Build tags | Use when |
| --- | --- | --- |
| `lean` | _(none)_ | You want the smallest binary and only need the default HTTP feature set. |
| `full` | `brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf` | You want Console, WAF and the other bundled features. This is the recommended profile for most installations. |

The workflow tag lists in [release.yml](../.github/workflows/release.yml)
and [ci.yml](../.github/workflows/ci.yml) define the full release profile.
[Ask Jul](ask-jul.md) and [Jul MCP](mcp.md) require the separate `askjul` and
`mcp` source-build tags. To check a binary, run `jul version --json` and
`jul capabilities --json`. To verify dependency versions in a published
binary, inspect that archive's bundled `jul.spdx.json`. For a source build,
use the module graph at the revision you built.

## How a release is produced

```mermaid
flowchart LR
  tag([tag push or tag-ref dispatch]) --> preflight[require refs/tags/v*]
  preflight --> gate[gate: vet + build + test]
  preflight --> soak[release soak-smoke: 5m/scenario]
  gate --> build[build matrix: os × arch × profile]
  soak --> build
  build --> publish[publish: draft GitHub Release]
```

1. **`preflight`** — fails closed unless the run is bound to an existing
   immutable `refs/tags/v*` ref.
2. **`gate`** — `go vet`/`go build`/`go test` with the full tag set.
3. **`soak`** — a five-minute-per-scenario release smoke gate; a red run
   blocks the release, but the run does not satisfy ADR 0005's long-running GA
   soak minimums.
4. **`build`** (matrix) — cross-compiles a static (`CGO_ENABLED=0`),
   `-trimpath` binary per cell, stamps `jul/internal/buildmeta.Version` from the
   tag, generates the SBOM, archives, checksums, and attests archive and binary
   provenance plus the binary's SBOM.
5. **`publish`** — collects every archive, writes `SHA256SUMS`, and opens a
   **draft** GitHub Release. A maintainer reviews the assets and publishes it.

Because the release is created as a draft, publishing is a deliberate human
step, not an automatic side effect of creating a tag. A controlled
`workflow_dispatch` at the **existing tag ref** is supported for recovery when a
tag push did not start the workflow; dispatch from a branch fails preflight and
the workflow never creates or moves tags. GitHub-generated release notes are a
starting point: before publication they must be reconciled with `CHANGELOG.md`,
the current security/status/known-limitations documents, and the actual
artifacts produced for the tagged SHA.

## v2.5.0 release verification

The [v2.5.0 changelog](../CHANGELOG.md#250---2026-12-29) describes the release
scope, including opt-in [browser-agent traffic policies](agent-traffic.md),
[named pacing pools](download-pacing.md), Wasm download-pacing compatibility
and Console fixes. Ask Jul and Jul MCP require separate source-build tags.
Feature maturity and qualification are tracked in [Feature status](status.md).

Stable [v2.5.0](https://github.com/victornife/jul/releases/tag/v2.5.0) was
published **2026-12-29T01:41:48Z**. Its annotated tag object
`6f6300c55ddac5b91b00a83cb5e6c03515c6a76f` resolves to
`67b7b46164f73e4500e9f0762ba0e0116a4041d2`. The
[exact-source main CI](https://github.com/victornife/jul/actions/runs/52415459400)
and [tag workflow](https://github.com/victornife/jul/actions/runs/52421106816)
are linked from the release. The tag workflow passed all 16 jobs, including
the build and test gate, five-minute release soak, twelve platform and profile
builds, and draft creation.

The [native package verification](https://github.com/victornife/jul/actions/runs/52423064180)
passed on all six OS and architecture pairs. It verified the twelve downloaded
draft archives, checksums, archive and binary provenance, SBOMs, package
identity, startup, upgrade, and rollback. The 25 published assets match the
verified draft. They include twelve Linux, macOS and Windows amd64/arm64
archives across Lean and Full, twelve checksum sidecars, and `SHA256SUMS`.
Named pacing pools and browser-agent policies retain their feature-specific
Beta limits in [Feature status](status.md).

## Published v2.4.0 verification

Stable [v2.4.0](https://github.com/victornife/jul/releases/tag/v2.4.0) was
published **2026-12-03T17:29:45Z** from source
`5cae0fddf9fafdb3797ffd7987d01faf7e490352`; annotated tag object
`210d5cbe880b0d2fafafce1150957dcfabd1af27` resolves to that commit. The
[tag release run](https://github.com/victornife/jul/actions/runs/47137003719)
passed all 16 jobs, including preflight, full build/test, the five-minute
release smoke, twelve platform/profile builds and draft creation.

The published release has 25 assets: twelve lean/full archives for Linux,
macOS and Windows on amd64/arm64, twelve checksum sidecars and `SHA256SUMS`.
The [stable-draft native verification run](https://github.com/victornife/jul/actions/runs/47161871277)
used the full candidate SHA above and passed all six OS/architecture jobs,
covering all twelve actual downloaded packages. The retained per-platform
reports record passing checksums, archive and binary provenance bound to the
tag and source SHA, SBOM, package identity, native startup, and upgrade and
rollback against the verifier baseline. They also cover explicit-loopback
static and proxy startup without a key, expected full-profile Console and WAF
behavior, and packaged README links with bundled `LICENSE` and pinned
documentation refs.

The package gate verifies these artifacts; it does not extend historical
feature-specific soak evidence or promote Beta features. DNS-01 remains opt-in
Beta: BIND/Pebble evidence covers issuance, renewal and TXT cleanup, but public
Let’s Encrypt staging issuance/renewal was not run because no authorized
disposable RFC 2136 zone was available. Production/staging traffic-control and
production network-rate qualification also remain open. Hierarchical pacing
sub-pools (#769) and native HTTP/2 WebSocket upstreams (#741) are outside this
release scope.

## Published v2.3.1 verification

Stable [v2.3.1](https://github.com/victornife/jul/releases/tag/v2.3.1) was
published **2026-11-24T00:12:45Z** from source
`ef409c0c7ea0ebabb9b6307352db8ba13e3edf95` (annotated tag object
`63936a1ef36cf6e0aa850931778f34837923e11c`). The exact-source main workflows
completed successfully, and the [tag release run](https://github.com/victornife/jul/actions/runs/45293311709)
passed all 16 jobs: preflight, full build/test, the five-minute release smoke,
all twelve platform/profile builds and draft creation.

The published release contains 25 assets: twelve lean/full archives for Linux,
macOS and Windows on amd64/arm64, twelve checksum sidecars and `SHA256SUMS`.
All actual downloaded asset digests matched GitHub's published digests; each
archive's checksums and packaged README, SECURITY and effective-version guide
matched the tagged source.

The [native actual-download run](https://github.com/victornife/jul/actions/runs/45294503446)
passed on all six platform/architecture pairs against the stable draft assets,
for both profiles. It verified archive and binary provenance, SBOM, checksums,
package identity, startup and upgrade/rollback. Actual-download negative checks
also rejected a modified archive and a genuine full-profile sibling substituted
under the lean filename; positive controls passed. These package and release
gates do not establish the longer post-GA soak minimums or promote Beta/Alpha
features to GA.

The release changed no feature maturity. Post-tag documentation records the
Beta and Alpha additions as released while preserving their open GA criteria
and soak limits. This reconciliation does not modify the immutable tag or
archives.

## Historical v2.2.0 preparation

v2.2.0 is a historical published release. Its immutable preparation
record remains preserved; see the
[release preparation record](release-candidates/v2.2.0.md) for the frozen
scope, macOS 13+/Go 1.27.2 compatibility, #569's seven exact HTTP/3 exceptions,
security-advisory coordination and actual-download/upgrade acceptance.

The historical `v2.2.0` verification used the verifier available at that tag;
its archive has no archive-level attestation. Its original evidence is not
reclassified by the current verifier.

## Published v2.2.0 verification

Stable [v2.2.0](https://github.com/victornife/jul/releases/tag/v2.2.0) was
published **2026-10-11T23:49:52Z**, from immutable source
`b12e051139f652b400cff37d9f063f5637a7d550` (annotated tag object
`9115edc5961b92526b9ec76b2c752bc146ce3523`). All fourteen applicable
merged-source workflows passed; the preparation PR's final head passed 61
checks. The [official tag release run](https://github.com/victornife/jul/actions/runs/38184479322)
passed build/test, the unchanged short smoke and all twelve package builds.

All twelve actual archives, lean/full on Linux/macOS/Windows amd64/arm64,
passed aggregate/individual SHA-256, embedded tag/source/clean/platform/profile
identity, bundled SPDX and signed provenance/SBOM bound to the release workflow
and exact source. The [native actual-download run](https://github.com/victornife/jul/actions/runs/38185464698)
executed all six native hosts: config/startup, static/proxy, authenticated admin
metrics, full Console/WAF and v2.1.0-to-v2.2.0-to-v2.1.0 upgrade/rollback using
a v2.1-compatible config. Both new Linux/arm64 packages additionally passed on
the maintainer host. No unexecuted native cell is called passed.

The [downloadable verification record](https://github.com/victornife/jul/releases/download/v2.2.0/package-verification.json)
retains every profile digest, build metadata, attestation and upgrade verdict.
The first native attempt failed before tests because its read-only token could
not see draft assets. Verification-only #573 corrected job access; definition
source `9b73d7cb` still checked out and verified package source `b12e0511`.
The tag and archives were never moved or replaced.

Both #514 advisories were published after verified fixed downloads:
[GHSA-4338-8694-mm4g](https://github.com/victornife/jul/security/advisories/GHSA-4338-8694-mm4g)
and [GHSA-376x-77gx-jmmf](https://github.com/victornife/jul/security/advisories/GHSA-376x-77gx-jmmf).
Affected releases are `>=1.32.1-rc.1, <2.2.0`; v2.2.0 is the first patched
release, with no CVE requested. Private synthetic evidence remains restricted.

macOS 13+ is required. The seven exact #569 HTTP/3 exceptions remain visible;
raw 42/49 h3spec and skipped 0-RTT limits are not full RFC conformance.
The three separately approved GA contracts were **soak pending at publication**.
Their eight-hour post-GA gate completed on 2026-10-14 under
[the source-bound #590 review](reviews/2026-10-14-ga-soak-590-results.md),
with the collector failure and authorised supplement preserved. No overall
coverage target or maturity promotion for other Beta features is claimed.
This post-tag publication-status documentation does not
change packaged READMEs or previous release/runtime evidence.

## Published v2.1.0 verification

Stable [`v2.1.0`](https://github.com/victornife/jul/releases/tag/v2.1.0)
was published **2026-09-30T16:58:24Z**, from immutable source
`0951090a6fb7703769a15b4749be9664a9842c98`.
[Final-source CI](https://github.com/victornife/jul/actions/runs/36742333911)
and the other applicable exact-main workflows completed successfully: 59
check runs across 16 workflows. The supported
[release workflow](https://github.com/victornife/jul/actions/runs/36744401880)
passed its tag preflight, build/test gate, five-minute release smoke and all
twelve OS/architecture/profile builds before creating the reviewed draft.

All twelve downloaded archives passed aggregate `SHA256SUMS`, embedded
source/platform/clean-tree metadata and bundled SPDX validation. Each binary's
keyless build-provenance and SBOM attestations were verified against this
repository, release workflow, exact source/tag and non-self-hosted runner policy
(24 checks). Individual `.sha256` files are also provided. The published
[package verification record](https://github.com/victornife/jul/releases/download/v2.1.0/package-verification.json)
records results and execution limits.

Actual downloaded-package smoke passed Linux arm64 lean/full and Windows
arm64/amd64 lean/full: version/capabilities, config check/lint, static/proxy
startup, authenticated admin health/readiness/metrics, and full WAF/Console
startup. Windows amd64 ran under Windows x64 execution support on an arm64
host, not a physical amd64 host. Downloaded macOS and Linux amd64 archives
were not executed on that host; their package identity/checksums/SBOM/signed
attestations were verified and exact-source native platform CI passed.
No unrun package execution is called a pass.

[Runtime evidence](soak-evidence.md#2026-09-30-v210-source-bound-runtime-evidence)
preserves the failed old-source log-integrity result and the corrected affected
validation under the recorded impact review. Large raw evidence archives remain
checksummed and retained locally, not attached to the release; the published
summaries and #480 retain their source identities and limitations. These web
documentation updates are post-tag commits, not changes to `0951090a` or its
packaged READMEs. Publication changes eligible delivery to `released`, not
Beta maturity or any GA criterion.

## Upgrading from v2.0.0 to v2.1.0

The candidate runtime freeze is `f036b063`, with exact-source CI and affected
logging/reload validation recorded in [soak evidence](soak-evidence.md) and
[#480](https://github.com/victornife/jul/issues/480). The earlier four-hour
measurements on `3258f1a3` retain that identity and their found log defect;
the post-fix impact review does not relabel them as another SHA's soak.
Documentation-only changes before the immutable tag require an explicit delta
review and exact-tag-source gates; package metadata/attestations bind the tag's
actual source. No tag may be moved to repair a failed candidate.

The tag's documentation-only delta from `f036b063` was reviewed before
publication; its runtime tree was unchanged and exact-tag-source gates passed.
The [published verification](#published-v210-verification) identifies the
actual tag, artifacts and native execution limits. No Beta capability becomes
GA by shipping.

Run `jul check` with the target binary before replacing a running process.
Rollback is the previous published archive, `v2.0.0`, started against a config
that `v2.0.0`'s `jul check` accepts. Do not point a v2.0.0 binary at a config
that uses keys added after that tag (`consistent_hash`, gRPC health probes,
`plugins.*.abi = "jul-abi/v2"`, plugin `sha256` pins).

Before upgrading an existing deployment:

1. If admin listens off loopback without a token or enabled RBAC, add one or
   bind loopback. TLS alone does not authenticate callers.
2. Expect canonical path matching. A location that only matched via `//`, `.`
   or `..` will not match those requests anymore; `jul lint` reports
   unreachable exact/prefix paths.
3. Cache disk entries written by v2.0.0 miss after upgrade because variant
   keys changed. That is a cold cache, not corruption. Rollback to v2.0.0
   likewise misses v2.1.0 entries.
4. CGI and uWSGI backends that emit conflicting status lines, repeated
   `Content-Length`, or hop-by-hop response fields now produce 502.
5. A plaintext remote CLI URL must still be loopback, and the client dials
   only addresses that resolve to loopback.

## Release candidates

A release-candidate tag uses the normal semantic-version pre-release form:

```text
vX.Y.Z-rc.N
```

It runs the **same** release gate, five-minute release soak-smoke,
cross-platform lean/full matrix, checksums, SBOM generation, and
archive/binary provenance and binary SBOM attestation as a stable tag. The
workflow still creates a **draft** GitHub Release. An RC draft remains
unpublished unless a maintainer explicitly decides otherwise; it is an artifact
and release-path validation point, not a claim that all selected correctness or
maturity work is complete.

The latest historical RC, [`v2.0.0-rc.1`](release-candidates/v2.0.0-rc.1.md),
is an independently verified prerelease at
`c9ab3a05af6a6088b2721de0a87995ce37d468cf`. It predates #420 and
remains immutable. Stable [`v2.0.0`](https://github.com/victornife/jul/releases/tag/v2.0.0)
was separately published 2026-09-21 from post-#420
`d56f5ceaf7ddb8a3875cbe6e27c9540db4130f75`, with exact release evidence
in [#425](https://github.com/victornife/jul/issues/425). The older
[`v1.32.1-rc.1` evidence](release-candidates/v1.32.1-rc.1.md) remains
historical. The [roadmap checkpoint](roadmap/README.md#published-stable-checkpoint)
and [status matrix](status.md) distinguish stable releases from later work on
`main`. No RC was renamed or reused as a stable tag.

Before creating any tag:

1. confirm the target commit is the intended integrated `main` SHA;
2. confirm required CI is green for that exact SHA;
3. confirm `CHANGELOG.md`, README, security, status, known-limitations and release
   notes describe both delivered fixes and unresolved limitations truthfully;
4. push the immutable tag;
5. review the resulting draft release, assets, checksums, SBOMs, attestations and
   soak artifact before any publication decision;
6. record the exact source SHA and links to the passing tag and six-platform
   native verification runs in the GitHub release notes before publication.
   The [download recipes](#verifying-a-download) take the reviewed SHA as an input.

## Verifying a download

For `v2.3.1` and later releases built with archive attestation, follow this
four-step sequence before replacing or starting `jul`:

1. **Select the exact archive** for your OS (`linux`, `darwin`, `windows`),
   architecture (`amd64`, `arm64`), and profile (`full` recommended default, or
   `lean`). Choose a published release from
   [GitHub Releases](https://github.com/victornife/jul/releases/latest) and
   take both its tag and reviewed 40-character source commit from that release's
   verification record. Use that same pair throughout the recipe.
2. **Authenticate the archive before extraction** against `victornife/jul`,
   `.github/workflows/release.yml`, `refs/tags/<tag>`, `<commit>`, and GitHub's
   hosted-runner policy, confirming that one verified SLSA v1 statement binds
   **both** the exact archive filename and its SHA-256 digest.
3. **Extract to a fresh directory and verify the binary and SBOM** (`SLSA v1`
   build provenance and `SPDX v2.3` SBOM) before executing the binary.
4. **Check your configuration with the authenticated target binary** (`jul check
   -config <path>`) from your deployment working directory before replacing the
   installed binary or restarting the service. Before starting configured
   serving, using a non-loopback listener, or recovering established state,
   provision or restore the protected
   [effective-version key](effective-versions.md); the v2.4.0+ keyless exception
   is limited to synthesized serving/proxy commands on explicit numeric loopback.

### Prerequisites

- **Compatible GitHub CLI (`gh >= 2.68.0`) with `gh attestation verify`:**
  requires `--signer-workflow`, `--source-ref`, `--source-digest`,
  `--deny-self-hosted-runners`, and `--format json` (verified with `gh 2.102.0`
  and `gh 2.106.0`), authenticated (`gh auth login` or `GH_TOKEN`), with online
  access to GitHub and Sigstore trust endpoints. Older releases—such as Ubuntu
  24.04's stock `apt` `gh 2.45.0` (`unknown command "attestation"`) or `gh
  2.49–2.67` (missing `--source-ref` / `--source-digest`)—fail the prerequisite
  check below; install or upgrade `gh` from
  [GitHub's official CLI packages](https://github.com/cli/cli#installation)
  first.
- **Linux / macOS:** `bash`, `jq`, and `python3`.
- **Windows:** PowerShell 5.1+ or PowerShell 7+ (`Get-FileHash`,
  `ConvertFrom-Json`, `System.IO.Compression.FileSystem`).

Complete archive authentication before extraction. Stop on missing tools,
unavailable evidence, or an identity mismatch. A failed binary or SBOM check
stops execution. A failed `jul check` stops installation and restart. The
workflow's keyless identity is trusted to produce the claimed subject. A
compromised release workflow can sign malicious bytes.

The published v2.3.1 binary predates the read-only preflight fix. Its WAF
preflight can create configured audit files, and its diagnostics can contain
sensitive values. This warning is specific to v2.3.1 and earlier; v2.4.0
includes the preflight fixes. Review the configured paths before checking an
older binary and review its output before sharing it.

### Linux and macOS (Bash)

Adjust `os` (`linux` or `darwin`), `arch` (`amd64` or `arm64`), `profile`
(`full` or `lean`), and `config` for your host. In the directory with the
downloaded archive, set `JUL_RELEASE_TAG` and `JUL_RELEASE_SOURCE` from the
same reviewed release record. For example, after downloading a v2.5.0 archive:

```bash
export JUL_RELEASE_TAG='v2.5.0'
export JUL_RELEASE_SOURCE='67b7b46164f73e4500e9f0762ba0e0116a4041d2'
```

Then run the verification recipe:

```bash
(
  set -euo pipefail

  # Prerequisite check: ensure gh >= 2.68.0 supports all required attestation flags.
  gh_help="$(gh attestation verify --help 2>&1)" || gh_help=''
  for flag in --signer-workflow --source-ref --source-digest --deny-self-hosted-runners --format; do
    case "$gh_help" in
      *"$flag"*) ;;
      *)
        printf 'error: compatible gh (>= 2.68.0) is required; upgrade from https://github.com/cli/cli#installation\n' >&2
        exit 1
        ;;
    esac
  done

  # 1. Select the reviewed release identity and exact host/profile archive.
  tag="${JUL_RELEASE_TAG:-}"
  if ! [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?([+][0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$ ]]; then
    printf 'error: set JUL_RELEASE_TAG to the version tag from the release record\n' >&2
    exit 1
  fi
  commit="${JUL_RELEASE_SOURCE:-}"
  if ! [[ "$commit" =~ ^[0-9a-f]{40}$ ]]; then
    printf 'error: set JUL_RELEASE_SOURCE to the 40-character source commit from the release record\n' >&2
    exit 1
  fi
  os=linux arch=amd64 profile=full # os: linux|darwin; arch: amd64|arm64; profile: full|lean
  config='/etc/jul/server.toml'    # path to your deployment config (leave '' on a zero-config first install)
  pkg_dir="jul_${tag}_${os}_${arch}_${profile}"
  archive="${pkg_dir}.tar.gz"
  test -f "$archive"

  # Stage a private copy so verification and extraction read the exact same bytes.
  tmpdir="${TMPDIR:-/tmp}"
  inspection="$(mktemp -d "${tmpdir%/}/jul-verify.XXXXXXXXXX")"
  verified_ok=0
  trap 'test "$verified_ok" = 1 || rm -rf "$inspection"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  staged_archive="$inspection/$archive"
  cp -- "$archive" "$staged_archive"

  # 2. Authenticate the staged archive bytes and exact filename before extracting.
  digest="$(python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$staged_archive")"
  gh attestation verify "$staged_archive" --repo victornife/jul \
    --signer-workflow victornife/jul/.github/workflows/release.yml \
    --source-ref "refs/tags/$tag" --source-digest "$commit" \
    --deny-self-hosted-runners --predicate-type https://slsa.dev/provenance/v1 \
    --format json |
    jq -e --arg name "$archive" --arg digest "$digest" \
      'any(.[]; .verificationResult.statement |
        .predicateType == "https://slsa.dev/provenance/v1" and
        any(.subject[]?; .name == $name and .digest.sha256 == $digest))' >/dev/null

  # 3. Safely unpack (rejecting path traversal/symlinks and runner UID/GID) and verify binary + SBOM.
  python3 - "$staged_archive" "$inspection" "$pkg_dir" <<'PY'
import pathlib, sys, tarfile
archive, dest, pkg = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2]).resolve(), sys.argv[3]
pkg_root = (dest / pkg).resolve()
with tarfile.open(archive, "r:gz") as tf:
    members = tf.getmembers()
    if not members:
        raise SystemExit("empty release archive")
    for m in members:
        if not (m.isfile() or m.isdir()):
            raise SystemExit(f"unsafe non-regular member in archive: {m.name}")
        if m.name.startswith("/") or "\\" in m.name or ".." in pathlib.PurePosixPath(m.name).parts:
            raise SystemExit(f"unsafe archive member path: {m.name}")
        target = (dest / m.name).resolve()
        if target != pkg_root and pkg_root not in target.parents:
            raise SystemExit(f"unsafe archive path outside package root: {m.name}")
        m.uid = m.gid = 0
        m.uname = m.gname = ""
        m.mode = 0o755 if m.isdir() else 0o644
    extract_kwargs = {"filter": "data"} if hasattr(tarfile, "data_filter") else {}
    tf.extractall(dest, **extract_kwargs)
PY
  target_bin="$inspection/$pkg_dir/jul"
  test -f "$target_bin" && test ! -L "$target_bin"
  for predicate in https://slsa.dev/provenance/v1 https://spdx.dev/Document/v2.3; do
    gh attestation verify "$target_bin" --repo victornife/jul \
      --signer-workflow victornife/jul/.github/workflows/release.yml \
      --source-ref "refs/tags/$tag" --source-digest "$commit" \
      --deny-self-hosted-runners --predicate-type "$predicate"
  done
  chmod 0755 "$target_bin"

  # 4. Confirm binary identity/profile and check the configuration with the target binary.
  "$target_bin" version -json |
    jq -e --arg v "$tag" --arg c "$commit" --arg os "$os" --arg arch "$arch" \
      '.version == $v and .commit == $c and .os == $os and .arch == $arch and .dirty == false' >/dev/null
  "$target_bin" capabilities -json |
    jq -e --arg p "$profile" '(.features.waf == ($p == "full")) and (.features.console == ($p == "full"))' >/dev/null
  if [ -n "$config" ]; then
    "$target_bin" check -config "$config"
  fi
  verified_ok=1
  printf 'Verified %s at %s\n' "$archive" "$target_bin"
)
```

### Windows (PowerShell)

Adjust `$arch` (`amd64` or `arm64`), `$buildProfile` (`full` or `lean`), and
`$config` for your host. In the directory with the downloaded archive,
set both values from the reviewed release record. For example, after
downloading a v2.5.0 archive:

```powershell
$env:JUL_RELEASE_TAG = 'v2.5.0'
$env:JUL_RELEASE_SOURCE = '67b7b46164f73e4500e9f0762ba0e0116a4041d2'
```

Then run the verification recipe:

```powershell
& {
  $ErrorActionPreference = 'Stop'

  # Prerequisite check: ensure a native gh >= 2.68.0 executable supports all required flags.
  $ghCmd = Get-Command gh -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
  if (-not $ghCmd) {
    throw 'GitHub CLI (gh >= 2.68.0) is required; install from https://github.com/cli/cli#installation'
  }
  $ghExe = $ghCmd.Source
  $global:LASTEXITCODE = 1
  $ghHelp = & { $ErrorActionPreference = 'Continue'; & $ghExe attestation verify --help 2>&1 | Out-String }
  $ghHelpExit = $LASTEXITCODE
  foreach ($flag in @('--signer-workflow', '--source-ref', '--source-digest', '--deny-self-hosted-runners', '--format')) {
    if ($ghHelpExit -ne 0 -or $ghHelp -notlike "*$flag*") {
      throw 'Upgrade GitHub CLI (gh >= 2.68.0) from https://github.com/cli/cli#installation'
    }
  }

  # 1. Select the reviewed release identity and exact host/profile archive.
  $tag = $env:JUL_RELEASE_TAG
  if ($tag -cnotmatch '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?([+][0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$') {
    throw 'Set JUL_RELEASE_TAG to the version tag from the release record'
  }
  $commit = $env:JUL_RELEASE_SOURCE
  if ($commit -cnotmatch '^[0-9a-f]{40}$') {
    throw 'Set JUL_RELEASE_SOURCE to the 40-character source commit from the release record'
  }
  $arch = 'amd64'                            # amd64 or arm64
  $buildProfile = 'full'                     # full or lean
  $config = 'C:\ProgramData\Jul\server.toml' # set '' on a zero-config first install
  $pkgDir = "jul_${tag}_windows_${arch}_${buildProfile}"
  $archive = "${pkgDir}.zip"
  if (-not (Test-Path -LiteralPath $archive -PathType Leaf)) { throw "Archive not found: $archive" }

  # Stage a private copy so verification and extraction read the exact same bytes.
  $inspection = Join-Path ([System.IO.Path]::GetTempPath()) ("jul-verify-" + [System.IO.Path]::GetRandomFileName())
  [void][System.IO.Directory]::CreateDirectory($inspection)
  $verifiedOk = $false
  try {
    $stagedArchive = Join-Path $inspection $archive
    Copy-Item -LiteralPath $archive -Destination $stagedArchive

    # 2. Authenticate the staged archive bytes and exact filename before extracting.
    $digest = (Get-FileHash -LiteralPath $stagedArchive -Algorithm SHA256).Hash.ToLowerInvariant()
    $global:LASTEXITCODE = 1
    $json = & $ghExe attestation verify $stagedArchive --repo victornife/jul `
      --signer-workflow victornife/jul/.github/workflows/release.yml `
      --source-ref "refs/tags/$tag" --source-digest $commit `
      --deny-self-hosted-runners --predicate-type https://slsa.dev/provenance/v1 --format json
    if ($LASTEXITCODE -ne 0) { throw 'Archive provenance verification failed' }
    $parsed = ($json -join "`n") | ConvertFrom-Json
    $matched = $false
    foreach ($entry in $parsed) {
      if (-not ($entry -is [pscustomobject])) { continue }
      $stmt = $entry.verificationResult.statement
      if (-not ($stmt -is [pscustomobject]) -or $stmt.predicateType -cne 'https://slsa.dev/provenance/v1') { continue }
      foreach ($subj in $stmt.subject) {
        if ($subj -is [pscustomobject] -and $subj.name -is [string] -and $subj.digest -is [pscustomobject] -and
            $subj.digest.sha256 -is [string] -and $subj.name -ceq $archive -and $subj.digest.sha256 -ceq $digest) {
          $matched = $true
          break
        }
      }
      if ($matched) { break }
    }
    if (-not $matched) { throw 'Archive subject or digest mismatch' }

    # 3. Validate and extract ZIP entries directly (rejecting traversal, trimmed-".." segments, and symlinks/reparse points), then verify binary + SBOM.
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $pkgRootFull = [System.IO.Path]::GetFullPath((Join-Path $inspection $pkgDir))
    $pkgRootPrefix = $pkgRootFull.TrimEnd([System.IO.Path]::DirectorySeparatorChar) + [System.IO.Path]::DirectorySeparatorChar
    $zip = [System.IO.Compression.ZipFile]::OpenRead($stagedArchive)
    try {
      if ($zip.Entries.Count -eq 0) { throw 'Empty release archive' }
      $entriesToExtract = @()
      foreach ($ze in $zip.Entries) {
        if ($ze.FullName -match '^[\\/]' -or $ze.FullName.Contains('\') -or $ze.FullName.Contains(':')) {
          throw "Unsafe archive entry path: $($ze.FullName)"
        }
        $parts = $ze.FullName.TrimEnd('/').Split('/')
        foreach ($part in $parts) {
          if ($part -eq '' -or $part -ne $part.Trim() -or $part.Trim('.') -eq '') {
            throw "Unsafe archive path segment in: $($ze.FullName)"
          }
        }
        $unixMode = ($ze.ExternalAttributes -shr 16) -band 0xF000
        $winAttr = $ze.ExternalAttributes -band 0x400
        if ($unixMode -eq 0xA000 -or $winAttr -ne 0) {
          throw "Unsafe symlink or reparse entry in archive: $($ze.FullName)"
        }
        $relNative = $ze.FullName.TrimEnd('/').Replace('/', [string][System.IO.Path]::DirectorySeparatorChar)
        $destPath = [System.IO.Path]::GetFullPath((Join-Path $inspection $relNative))
        if ($destPath -ne $pkgRootFull -and -not $destPath.StartsWith($pkgRootPrefix, [System.StringComparison]::OrdinalIgnoreCase)) {
          throw "Unsafe archive path outside package root: $($ze.FullName)"
        }
        $entriesToExtract += [pscustomobject]@{ Entry = $ze; Dest = $destPath; IsDir = $ze.FullName.EndsWith('/') }
      }
      foreach ($item in $entriesToExtract) {
        if ($item.IsDir) {
          [void][System.IO.Directory]::CreateDirectory($item.Dest)
        } else {
          [void][System.IO.Directory]::CreateDirectory([System.IO.Path]::GetDirectoryName($item.Dest))
          [System.IO.Compression.ZipFileExtensions]::ExtractToFile($item.Entry, $item.Dest, $false)
        }
      }
    } finally {
      $zip.Dispose()
    }
    $targetBin = Join-Path $pkgRootFull 'jul.exe'
    if (-not (Test-Path -LiteralPath $targetBin -PathType Leaf)) { throw "Missing extracted binary: $targetBin" }
    if (((Get-Item -LiteralPath $targetBin -Force).Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) {
      throw "Refusing reparse-point binary: $targetBin"
    }
    foreach ($predicate in @('https://slsa.dev/provenance/v1', 'https://spdx.dev/Document/v2.3')) {
      $global:LASTEXITCODE = 1
      & $ghExe attestation verify $targetBin --repo victornife/jul `
        --signer-workflow victornife/jul/.github/workflows/release.yml `
        --source-ref "refs/tags/$tag" --source-digest $commit `
        --deny-self-hosted-runners --predicate-type $predicate
      if ($LASTEXITCODE -ne 0) { throw "Binary attestation verification failed: $predicate" }
    }

    # 4. Confirm binary identity/profile and check the configuration with the target binary.
    $global:LASTEXITCODE = 1
    $verRaw = & $targetBin version -json | Out-String
    if ($LASTEXITCODE -ne 0) { throw 'Target binary version check failed' }
    $verMeta = $verRaw | ConvertFrom-Json
    if ($verMeta.version -cne $tag -or $verMeta.commit -cne $commit -or
        $verMeta.os -cne 'windows' -or $verMeta.arch -cne $arch -or $verMeta.dirty -ne $false) {
      throw 'Target binary version or platform identity mismatch'
    }
    $global:LASTEXITCODE = 1
    $capRaw = & $targetBin capabilities -json | Out-String
    if ($LASTEXITCODE -ne 0) { throw 'Target binary capabilities check failed' }
    $capMeta = $capRaw | ConvertFrom-Json
    $wantFull = ($buildProfile -ceq 'full')
    if ($capMeta.features.waf -ne $wantFull -or $capMeta.features.console -ne $wantFull) {
      throw 'Target binary build-profile capabilities mismatch'
    }
    if ($config -ne '') {
      $global:LASTEXITCODE = 1
      & $targetBin check -config $config
      if ($LASTEXITCODE -ne 0) { throw "Target binary rejected configuration: $config" }
    }
    $verifiedOk = $true
    Write-Host "Verified $archive at $targetBin"
  } finally {
    if (-not $verifiedOk -and (Test-Path -LiteralPath $inspection)) {
      Remove-Item -LiteralPath $inspection -Recurse -Force
    }
  }
}
```

The verified JSON subject name and SHA-256 must occur together in the same
verified statement. This rejects a valid sibling asset renamed to the selected
filename. Keep downloads in a directory not writable by untrusted users while
verifying and extracting. These examples use online evidence; offline bundle
and trusted-root provisioning are not qualified here.

**Historical releases:** v2.2.0 and older immutable archives were not
archive-attested. Do not claim pre-extraction authentication for them. If
needed, check their unsigned checksums, extract only in a disposable isolated
environment as an unprivileged user, and verify binary provenance and SBOM
against the historical tag and source before executing the binary. Isolation
does not authenticate the archive. See the historical records above.

**Optional integrity checks:**

Each per-archive `.sha256` asset contains only the hash; `SHA256SUMS` has the
usual hash-plus-filename lines. Replace `<file>` with the downloaded archive:

```bash
# Linux
test "$(sha256sum "<file>" | awk '{print $1}')" = "$(cat "<file>.sha256")"
# macOS
test "$(shasum -a 256 "<file>" | awk '{print $1}')" = "$(cat "<file>.sha256")"
```

The `test` command exits nonzero on a mismatch. On Windows (PowerShell), use:

```powershell
$archive = '<file>'
$expected = (Get-Content "$archive.sha256" -Raw).Trim()
if ((Get-FileHash $archive -Algorithm SHA256).Hash -ne $expected) {
    throw 'Archive checksum mismatch'
}
```

The checksum files are unsigned. A match detects corruption but does not
independently authenticate the archive.

### First RC qualification handoff

After this verifier has merged and an authorized immutable RC tag is built, record the tag, full source
commit and release workflow run URL from the reviewed release decision. Confirm
the tag resolves to that commit from a trusted checkout. Dispatch the native
verifier from the current workflow definition:

```bash
set -euo pipefail
tag='vX.Y.Z-rc.N'                 # authorized RC
commit='FULL_40_CHARACTER_COMMIT' # reviewed tag's source
test "$(git rev-parse "refs/tags/$tag^{commit}")" = "$commit"
gh workflow run release-package-verification.yml --ref main -f tag="$tag" -f source="$commit"
gh run list --workflow release-package-verification.yml --limit 5
gh release view "$tag" --json assets --jq '.assets[] | [.name, .digest] | @tsv'
```

Record the verification run URL and all six native reports: twelve actual
draft asset names and SHA-256 digests, OS/architecture/profile, gh version,
archive pre-extraction, binary and SBOM verdicts, and upgrade/rollback results.
Perform and retain representative negative checks against actual RC evidence,
including changed bytes and a same-release sibling renamed to the selected
asset. Do not count local fixtures or workflow artifacts as downloaded draft
evidence. Review failures before publication. If a stable tag builds new
bytes, independently verify its actual downloaded draft assets against the
stable tag and source before publication.

For a reproducible Linux negative check, use gh 2.102.0, a fresh empty directory,
the same trusted `tag` and `commit` above, and actual draft assets. This checks
both a modified archive and a genuine full sibling renamed to the lean name,
with replacement unsigned checksums. Neither check extracts the archive.
Unexpected CLI diagnostics, network errors, or failed positive controls are
**inconclusive**, not negative-test passes:

```bash
set -euo pipefail
requested="jul_${tag}_linux_amd64_lean.tar.gz"
sibling="jul_${tag}_linux_amd64_full.tar.gz"
gh release download "$tag" --repo victornife/jul --pattern "$requested" --pattern "$sibling" --dir .
check_subject() {
  local file=$1 expected=$2 digest
  digest="$(sha256sum "$file" | awk '{print $1}')"
  gh attestation verify "$file" --repo victornife/jul \
    --signer-workflow victornife/jul/.github/workflows/release.yml \
    --source-ref "refs/tags/$tag" --source-digest "$commit" \
    --deny-self-hosted-runners --predicate-type https://slsa.dev/provenance/v1 --format json |
    jq -e --arg name "$expected" --arg digest "$digest" \
      'any(.[]; .verificationResult.statement |
        .predicateType == "https://slsa.dev/provenance/v1" and
        any(.subject[]?; .name == $name and .digest.sha256 == $digest))' >/dev/null
}
check_subject "$requested" "$requested"
check_subject "$sibling" "$sibling"
mkdir changed sibling
cp "$requested" "changed/$requested"
printf x >> "changed/$requested"
cp "$sibling" "sibling/$requested"
for case in changed sibling; do
  (cd "$case"; sha256sum "$requested" > SHA256SUMS; awk '{print $1}' SHA256SUMS > "$requested.sha256")
done
original_digest="$(sha256sum "$requested" | awk '{print $1}')"
changed_digest="$(sha256sum "changed/$requested" | awk '{print $1}')"
test "$changed_digest" != "$original_digest"
if gh attestation verify "changed/$requested" --repo victornife/jul \
  --signer-workflow victornife/jul/.github/workflows/release.yml \
  --source-ref "refs/tags/$tag" --source-digest "$commit" \
  --deny-self-hosted-runners --predicate-type https://slsa.dev/provenance/v1 \
  --format json >changed.json 2>changed.err; then
  echo "ERROR: changed archive was accepted" >&2
  exit 1
else
  status=$?
fi
# gh 2.102.0 reports this exact endpoint and digest when no attestation exists.
if [ "$status" -ne 1 ] || ! grep -Fq \
  "Error: HTTP 404: Not Found (https://api.github.com/repos/victornife/jul/attestations/sha256:$changed_digest?" changed.err; then
  echo "INCONCLUSIVE: unexpected verifier failure" >&2
  cat changed.err >&2
  exit 1
fi
check_subject "$requested" "$requested"
echo "PASS: changed digest has no provenance; original still verifies"

sibling_digest="$(sha256sum "sibling/$requested" | awk '{print $1}')"
gh attestation verify "sibling/$requested" --repo victornife/jul \
  --signer-workflow victornife/jul/.github/workflows/release.yml \
  --source-ref "refs/tags/$tag" --source-digest "$commit" \
  --deny-self-hosted-runners --predicate-type https://slsa.dev/provenance/v1 \
  --format json >sibling.json
jq -e --arg name "$sibling" --arg digest "$sibling_digest" \
  'any(.[]; .verificationResult.statement |
    .predicateType == "https://slsa.dev/provenance/v1" and
    any(.subject[]?; .name == $name and .digest.sha256 == $digest))' sibling.json >/dev/null
jq -r --arg name "$requested" --arg digest "$sibling_digest" \
  'any(.[]; .verificationResult.statement |
    .predicateType == "https://slsa.dev/provenance/v1" and
    any(.subject[]?; .name == $name and .digest.sha256 == $digest))' sibling.json | grep -Fx false
echo "PASS: verified sibling subject is not the selected asset"
```

Save the commands, outputs and the twelve native reports with the release
qualification record. The two positive checks above must succeed; an
unavailable verifier is not a successful qualification.

## Installing

Use the extracted directory whose binary passed verification above. Create a
page for a first run with zero-config mode; the bundled `server.toml` is a
multi-service example, not a standalone site. It expects `/srv/www/example` and two backends at
`127.0.0.1:3000` and `127.0.0.1:3001`, so adapt those dependencies before
starting it.
The published v2.0.0 `jul check` does **not** inspect static roots; create the
content directory before starting this package. Development builds with the
post-v2.0.0 root-check change open and immediately close each configured static
root, but cannot prove it will remain readable at startup or that the example
backends respond.

The published v2.2.0 binary and older releases do not have or require a private
effective-version key. The published v2.3.1 binary requires one before every
serving mode: provision it once as the serving identity with `jul version-key
init`, then preserve it across restarts and in a restricted backup. Stable
v2.4.0+ has a narrower keyless first-run exception for synthesized
`jul run --serve` and `jul run --proxy` on an explicit numeric loopback
listener when the protected platform-default key is verified absent. That
process-only context is not comparable across launches. Do not initialize a
replacement for an established lost key. See
[effective-version provisioning and recovery](effective-versions.md).

**Linux / macOS:**

```bash
chmod +x ./jul
mkdir -p public
printf '<h1>Hello from Jul.IA</h1>\n' > public/index.html
./jul run --serve ./public --listen 127.0.0.1:8080
```

**Windows (PowerShell):**

```powershell
New-Item -ItemType Directory -Force public | Out-Null
Set-Content public\index.html '<h1>Hello from Jul.IA</h1>'
.\jul.exe run --serve .\public --listen 127.0.0.1:8080
```

Open `http://127.0.0.1:8080/` to confirm the page. For a real config, edit the
sample's paths, backend addresses and feature prerequisites, run
`jul check -config server.toml`, then start it and exercise its routes. See
[Getting started](getting-started.md) for the step-by-step path.

To run Jul.IA as a managed, hardened service (systemd, Docker, or a Windows
service) with the right writable directories, follow
[docs/deployment.md](deployment.md).
