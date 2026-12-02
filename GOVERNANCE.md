# Governance and project direction

Jul.IA is an open-source, single-node application gateway. The permanent
open-source and open-core boundary is defined in
[ADR 0012](docs/adr/0012-oss-open-core-boundary.md); this document is a
maintainer-facing guide to the project's current planning and evidence sources,
not a second status register.

## Planning and execution

- [Issue #62](https://github.com/victornife/jul/issues/62) is the live
  programme tracker for execution and sequencing.
- The [roadmap](docs/roadmap/README.md) records the durable portfolio sequence.
- The [audit register](docs/audit-register.md) records current audit disposition;
  dated audit reports remain historical evidence.

## Maturity, delivery, and evidence

Maturity and delivery are separate axes. The maintained
[feature status matrix](docs/status.md) and its
[machine-readable manifest](docs/feature-status.yaml) are the sources for
capability-level maturity and delivery; this file intentionally duplicates
neither table.

[Soak procedures](docs/soak-procedures.md) describe repeatable qualification
workflows. [Soak evidence](docs/soak-evidence.md) records completed runs and
their limits. A release or short smoke does not by itself establish a feature's
maturity or satisfy a long-running soak criterion.
