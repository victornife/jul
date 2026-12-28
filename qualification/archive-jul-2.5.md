# Jul 2.5 qualification archives

This archival tag preserves exact commits used during qualification. It contains workflow and fixture evidence for already-integrated or closed work. The product release has its own version tag.

The [PR #866 archive](archive-866.md) retains the original browser-agent fixture histories, live staging evidence, hosted peak-load and rollback evidence, and the original source history through the integration. The previous archive tree is retained at [`27c107d`](/victornife/jul/commit/27c107d9129a54d1657659dfd8e0c74a31fe715d).

| Retired branch | Source commit | Evidence |
| --- | --- | --- |
| `codex/pr860-qualification-teardown-14e10f6` | [`f5b981a`](/victornife/jul/commit/f5b981aaae87a9576c40a4bf138bd723843fb24b) | [Workflow](/victornife/jul/actions/runs/52186294119) |
| `codex/ci-865-verify-code` | [`ff58a95`](/victornife/jul/commit/ff58a95f66ac424f9a11c4a8dea0e034e2902450) | [Workflow](/victornife/jul/actions/runs/52184602706) |
| `codex/pr860-qualification-14e10f6` | [`394870d`](/victornife/jul/commit/394870d459793e3a652b4dff308b45f482b00e8c) | [Workflow](/victornife/jul/actions/runs/52184243264) |
| `codex/jul-ci-pr860-replay` | [`c1c6908`](/victornife/jul/commit/c1c6908760f30eceeba5eb5ad5dcd311d1469ce7) | [Workflow](/victornife/jul/actions/runs/52163327234) |

The PR #860 qualification workflow recorded the performance measurements before a teardown failure. Its follow-up replay passed, and the [merged PR](/victornife/jul/pull/860) records both results. The CI replay was a timing fixture. The #865 code verification ran against [closed draft #867](/victornife/jul/pull/867).
