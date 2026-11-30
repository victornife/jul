# Current documentation state review — 2026-11-30

## Scope and baseline

This review reconciles current product and capability claims across the
documentation entry points and affected guides against `main` at
`81ceda98bed65ba056b6d94d80ce37305daab4a3` (the tree containing PRs #761–#766).
It is a focused current-state review of the maturity manifest, status and
navigation projections, current roadmap and known-limitations claims, and the
affected resilience, traffic-control, configuration, HTTP/3, and WebSocket
guides. It does not claim line-by-line semantic certification of every document
or every external link.

## Findings corrected

1. **#406 was still described as deferred.** PR #761 added the default-off
   application-outcome classification, and #766 resolved its post-merge
   findings. Current docs now record it as a separate Beta capability merged
   after v2.3.1, with runnable examples and Console status coverage. It does not
   inherit the CGC-RES GA/soak evidence; #522 ejection remains deferred.
2. **Merged #745 and #746 traffic controls were missing from feature status.**
   The application quota and early-admission capabilities now have separate
   Beta/merged rows in `feature-status.yaml`, `status.md`, and `index.md`.
   Staging/deployment qualification remains open, as the feature guides and
   acceptance records state.
3. **WebSocket backend support claims had drifted after #742.** The current
   docs now distinguish Extended CONNECT on HTTP/2/HTTP/3 frontends, opt-in
   native HTTP/3 WebSocket upstreams, and unsupported native HTTP/2 upstreams.
   The two delivered capabilities have separate Beta/merged maturity rows.
   HTTP/2 advertisement remains a startup opt-in; #741 remains the deferred
   native HTTP/2 upstream work. The current limitation no longer says the
   admin listener supports Extended CONNECT.
4. **Status projections did not reflect the current main/release boundary.**
   The maturity manifest, human status matrix, feature guide table, roadmap,
   release note, and known-limitations text now agree that these additions are
   on `main`, after stable v2.3.1, and do not change its immutable packages.

Historical audit and soak records remain unchanged; their dated statements
describe their original baselines.

## Validation

- `scripts/docs-check.py`: **2,809 passed, 0 failed**.
- `git diff --check`: passed.
- The docs checker emitted two future-date warnings for `2026-11-30` because it
  compares against the execution host's UTC date (`2026-11-29`); the document
  date follows the current Europe/Madrid date. No documentation check failed.
- No application or Console test suite was run; this change is documentation
  only.

## Remaining review boundary

The automated docs gate checks links, generated contracts, maturity/index
consistency, terminology and semantic-drift rules. It does not establish that
every operational claim is current against live deployments, that every
external URL is reachable, or that all prose across the repository has had a
fresh line-by-line editorial review.
