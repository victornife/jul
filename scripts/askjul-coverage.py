#!/usr/bin/env python3
"""Check docs/ask-jul-coverage.yaml against its owners and render the page.

The manifest maps shipped feature families to Ask Jul grounding and to the
Diagnose, Propose and Apply/Verify journeys. Every other fact is read from its
canonical owner: feature rows from docs/feature-status.yaml, build capabilities
from internal/buildcaps, embedded sources from the generated Ask Jul corpus,
held-out cases from internal/askjul/corpus/evaluation.toml, CLI commands from
cmd/jul/help.go and admin API paths from docs/generated/openapi.json.

    python3 scripts/askjul-coverage.py           # check and report
    python3 scripts/askjul-coverage.py --write   # check and render the page
    python3 scripts/askjul-coverage.py --check   # also fail if the page is stale
"""

from __future__ import annotations

import argparse
import fnmatch
import json
import re
import sys
import tomllib
from dataclasses import dataclass, field
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
DOCS = ROOT / "docs"
MANIFEST = DOCS / "ask-jul-coverage.yaml"
PAGE = DOCS / "ask-jul-coverage.md"
STAGES = ("explain", "diagnose", "propose", "apply_verify")
STAGE_TITLES = {"explain": "Explain", "diagnose": "Diagnose", "propose": "Propose", "apply_verify": "Apply/Verify"}
LEVELS = ("qualified", "partial", "deferred", "unavailable")
# feature-status.yaml tags that name a build tag, mapped to the capability
# reported by jul capabilities --json. Other tags (core) need no capability.
TAG_CAPABILITY = {
    "acme": "acme", "brotli": "brotli", "zstd": "zstd", "console": "console", "otel": "otel",
    "grpc": "grpc", "http3": "http3", "importer": "importer", "wasmplugins": "wasm_plugins",
    "stream": "stream_proxy", "consul": "consul", "kubernetes": "kubernetes", "waf": "waf",
}
# Ask Jul and MCP report operator interface capabilities.
SURFACE_CAPABILITIES = {"ask_jul", "mcp"}
EVIDENCE_URL = re.compile(r"https://github\.com/victornife/jul/(issues|pull)/\d+")


@dataclass
class Turn:
    status: str
    sources: set[str]
    missing: set[str]


@dataclass
class Case:
    """One held-out evaluation case, normalized across the pack's case kinds.

    build is the profile it runs on ("lean", "full", "any", or "" for the
    default test build); turns are in order, one for single-question kinds.
    """

    id: str
    kind: str
    build: str
    turns: list[Turn]


@dataclass
class Owners:
    features: dict[str, dict]
    capabilities: set[str]
    topics: dict[str, dict]
    cases: dict[str, Case]
    cli: set[str]
    api: set[str]
    docs: set[str] = field(default_factory=set)


def load_cases(evaluation: dict) -> dict[str, Case]:
    def turn(entry: dict) -> Turn:
        return Turn(entry.get("expected_status", ""), set(entry.get("expected_sources", [])),
                    set(entry.get("expected_missing_capabilities", [])))

    cases: dict[str, Case] = {}
    for kind in ("prepare_cases", "open_cases", "multi_turn_cases"):
        for entry in evaluation.get(kind, []):
            cases[entry["id"]] = Case(entry["id"], kind, entry.get("build", ""), [turn(entry)])
    for entry in evaluation.get("conversation_cases", []):
        cases[entry["id"]] = Case(entry["id"], "conversation_cases", entry.get("build", ""),
                                  [turn(t) for t in entry.get("turns", [])])
    return cases


def feature_gate(row: dict) -> set[str]:
    """The capability a feature row cannot work without, if any.

    A row tagged with one capability needs it. A row tagged with several
    (brotli and zstd, consul and kubernetes) works with any of them, so it
    needs none in particular. console is the operating surface of a feature
    whose capability is something else, so it gates only console-only rows.
    """
    gated = {TAG_CAPABILITY[tag] for tag in row.get("tags", []) if tag in TAG_CAPABILITY}
    if gated - {"console"}:
        gated -= {"console"}
    return gated if len(gated) == 1 else set()


def load_owners(root: Path = ROOT) -> Owners:
    status = yaml.safe_load((root / "docs/feature-status.yaml").read_text(encoding="utf-8"))
    features = {row["id"]: row for row in status["features"]}

    buildcaps = (root / "internal/buildcaps/buildcaps.go").read_text(encoding="utf-8")
    named = buildcaps[buildcaps.index("func (f Flags) Named()"):]
    capabilities = set(re.findall(r'\{"([a-z0-9_]+)",', named[:named.index("\n}\n")]))

    generated = (root / "internal/docscorpus/corpus_generated.go").read_text(encoding="utf-8")
    quoted = re.search(r'const generatedCorpusJSON = (".*")\n', generated)
    if quoted is None:
        raise ValueError("internal/docscorpus/corpus_generated.go has no generatedCorpusJSON")
    corpus = json.loads(json.loads(quoted.group(1)))
    topics = {topic["id"]: topic for topic in corpus["topics"]}

    evaluation = tomllib.loads((root / "internal/askjul/corpus/evaluation.toml").read_text(encoding="utf-8"))
    cases = load_cases(evaluation)

    help_text = (root / "cmd/jul/help.go").read_text(encoding="utf-8")
    cli = {match.strip() for match in re.findall(r"^  (jul [^\s]+(?: [a-z<][^\s]*)?)\s{2,}", help_text, re.M)}

    openapi = json.loads((root / "docs/generated/openapi.json").read_text(encoding="utf-8"))
    docs = {str(path.relative_to(root / "docs")) for path in (root / "docs").rglob("*.md")}
    return Owners(features, capabilities, topics, cases, cli, set(openapi["paths"]), docs)


def check(manifest: dict, owners: Owners) -> list[str]:
    errors: list[str] = []
    families = manifest.get("families") or []
    if not manifest.get("owner"):
        errors.append("manifest has no owner")
    seen_families: set[str] = set()
    assigned: dict[str, str] = {}
    covered_capabilities: set[str] = set()
    doc_families: dict[str, set[str]] = {}
    # Topics an ungated family cites, so a gated family's document may hold a
    # section every build serves, such as the route tester API in console.md.
    ungated_topics: set[str] = set()
    for family in families:
        for doc in family.get("docs", []):
            doc_families.setdefault(doc, set()).add(family.get("id", ""))
        if not family.get("requires"):
            for pattern in family.get("topics", []):
                ungated_topics.update(fnmatch.filter(owners.topics, pattern))

    for family in families:
        fid = family.get("id", "")
        where = f"family {fid or '?'}"
        if not fid or fid in seen_families:
            errors.append(f"{where}: missing or duplicate id")
        seen_families.add(fid)
        requires = set(family.get("requires", []))
        optional = set(family.get("optional", []))
        for capability in sorted((requires | optional) - owners.capabilities):
            errors.append(f"{where}: unknown build capability {capability!r}")
        for capability in sorted(requires & optional):
            errors.append(f"{where}: capability {capability!r} is both required and optional")
        covered_capabilities |= requires | optional

        gates = [feature_gate(owners.features[f]) for f in family.get("features", []) if f in owners.features]
        needed = set.intersection(*gates) if gates else set()
        for capability in sorted(needed - requires):
            errors.append(f"{where}: every feature needs {capability!r}, so the family must require it; "
                          "listing it as optional would claim the family on builds without it")
        for capability in sorted(requires - needed):
            errors.append(f"{where}: requires {capability!r}, which not every feature row is gated on")

        docs = family.get("docs", [])
        for doc in docs:
            if doc not in owners.docs:
                errors.append(f"{where}: canonical document docs/{doc} does not exist")
        for feature_id in family.get("features", []):
            row = owners.features.get(feature_id)
            if row is None:
                errors.append(f"{where}: feature {feature_id} is not in docs/feature-status.yaml")
                continue
            if feature_id in assigned:
                errors.append(f"{where}: feature {feature_id} is already in family {assigned[feature_id]}")
            assigned[feature_id] = fid
            if row.get("doc") not in docs:
                errors.append(f"{where}: feature {feature_id} documents in docs/{row.get('doc')}, "
                              "which the family does not list")
            gated = {TAG_CAPABILITY[tag] for tag in row.get("tags", []) if tag in TAG_CAPABILITY}
            for capability in sorted(gated - requires - optional):
                errors.append(f"{where}: feature {feature_id} is tagged for {capability!r}, "
                              "which the family neither requires nor lists as optional")

        matched: set[str] = set()
        for pattern in family.get("topics", []):
            hits = fnmatch.filter(owners.topics, pattern)
            if not hits:
                errors.append(f"{where}: corpus topic {pattern!r} matches no embedded source")
            matched.update(hits)
        for topic_id in sorted(matched):
            missing = requires - set(owners.topics[topic_id]["capabilities"])
            if missing:
                errors.append(f"{where}: topic {topic_id} omits required capability "
                              f"{sorted(missing)}, so Ask Jul would claim it on builds without it")
        if requires:
            for doc in docs:
                if doc_families.get(doc) != {fid}:
                    continue
                for topic_id, topic in sorted(owners.topics.items()):
                    if topic_id in ungated_topics:
                        continue
                    if topic["source"] == f"docs/{doc}" and requires - set(topic["capabilities"]):
                        errors.append(f"{where}: embedded section {topic_id} of docs/{doc} is not gated on "
                                      f"{sorted(requires)}")

        surfaces = family.get("surfaces") or {}
        for command in surfaces.get("cli", []):
            if command not in owners.cli:
                errors.append(f"{where}: CLI surface {command!r} is not a command in jul help")
        for path in surfaces.get("api", []):
            if path not in owners.api:
                errors.append(f"{where}: API surface {path} is not in docs/generated/openapi.json")

        for stage in STAGES:
            errors.extend(check_stage(where, stage, family.get(stage), requires, optional, matched, owners))

    for feature_id in sorted(set(owners.features) - set(assigned)):
        errors.append(f"feature {feature_id} in docs/feature-status.yaml has no coverage family")
    for capability in sorted(owners.capabilities - covered_capabilities - SURFACE_CAPABILITIES):
        errors.append(f"build capability {capability!r} is not mapped to any coverage family")
    for topic_id, topic in sorted(owners.topics.items()):
        for capability in sorted(set(topic["capabilities"]) - owners.capabilities):
            errors.append(f"corpus topic {topic_id} requires unknown capability {capability!r}")
    return errors


def check_stage(where: str, stage: str, entry: dict | None, requires: set[str], optional: set[str],
                matched: set[str], owners: Owners) -> list[str]:
    where = f"{where} {stage}"
    if not isinstance(entry, dict):
        return [f"{where}: missing stage entry"]
    errors: list[str] = []
    level = entry.get("level")
    if level not in LEVELS:
        return [f"{where}: level {level!r} is not one of {', '.join(LEVELS)}"]
    evidence = entry.get("evidence")
    if level in ("qualified", "partial", "deferred") and not evidence:
        errors.append(f"{where}: {level} needs an evidence link")
    if evidence and not EVIDENCE_URL.fullmatch(evidence):
        target = (DOCS / evidence).resolve()
        if evidence.startswith("http") or not target.exists():
            errors.append(f"{where}: evidence {evidence!r} is neither a jul issue/PR nor an existing path")
    if level != "qualified" and not entry.get("note"):
        errors.append(f"{where}: {level} needs a note stating the scope or the native alternative")

    cited = entry.get("cases", [])
    for case_id in cited:
        if case_id not in owners.cases:
            errors.append(f"{where}: evaluation case {case_id} does not exist")
    if stage != "explain":
        if cited:
            errors.append(f"{where}: only explain cites evaluation cases")
        return errors
    if level in ("qualified", "partial") and not matched:
        errors.append(f"{where}: {level} explain needs embedded corpus topics")
    cases = [owners.cases[c] for c in cited if c in owners.cases]
    for case in cases:
        has_family_source = any(turn.sources & matched for turn in case.turns)
        has_capability_evidence = any(
            turn.status == "unsupported"
            and turn.missing
            and bool(turn.missing & (requires | optional))
            and turn.sources == {"build-capabilities"}
            for turn in case.turns
        )
        if not has_family_source and not has_capability_evidence:
            errors.append(f"{where}: case {case.id} cites none of the family's topics")
    if level != "qualified":
        return errors
    if not cited:
        errors.append(f"{where}: qualified explain needs held-out evaluation cases")
    if requires:
        lacking = [c for c in cases if c.build in ("lean", "any") and any(
            t.status == "unsupported" and requires <= t.missing for t in c.turns)]
        having = [c for c in cases if c.build in ("full", "any") and any(
            t.status != "unsupported" and t.sources & matched for t in c.turns)]
        if not lacking:
            errors.append(f"{where}: qualified explain needs a Lean case reporting {sorted(requires)} as missing")
        if not having:
            errors.append(f"{where}: qualified explain needs a full-build case that is grounded")
    conversations = [c for c in cases if c.kind == "conversation_cases"]
    for profile in (("full",) if requires else ("lean", "full")):
        applicable = [c for c in conversations if c.build in (profile, "any")]
        follow_up = any(prev.sources & matched and turn.sources & matched
                        for c in applicable for prev, turn in zip(c.turns, c.turns[1:]))
        switch = any(prev.sources and not prev.sources & matched and turn.sources & matched
                     for c in applicable for prev, turn in zip(c.turns, c.turns[1:]))
        if not follow_up:
            errors.append(f"{where}: qualified explain needs a conversation case whose follow-up stays on the "
                          f"family's topics ({profile})")
        if not switch:
            errors.append(f"{where}: qualified explain needs a conversation case that switches to the family "
                          f"from another topic ({profile})")
    return errors


def build_label(family: dict) -> str:
    requires = family.get("requires", [])
    optional = family.get("optional", [])
    parts = ["needs " + ", ".join(f"`{c}`" for c in requires)] if requires else ["all builds"]
    if optional:
        parts.append("optional " + ", ".join(f"`{c}`" for c in optional))
    return "; ".join(parts)


def evidence_link(evidence: str | None) -> str:
    if not evidence:
        return ""
    match = re.fullmatch(r"https://github\.com/victornife/jul/(?:issues|pull)/(\d+)", evidence)
    if match:
        return f"[#{match.group(1)}]({evidence})"
    return f"[{Path(evidence).name}]({evidence})"


def render(manifest: dict, owners: Owners) -> str:
    families = manifest["families"]
    out = [
        "<!-- Generated by scripts/askjul-coverage.py from ask-jul-coverage.yaml; DO NOT EDIT. -->",
        "",
        "# Ask Jul feature coverage",
        "",
        "This page shows what Ask Jul can do for each shipped feature family, on which",
        "builds, and through which surfaces. Each Ask Jul stage is tracked separately:",
        "",
        "- **Explain:** answer from the documentation embedded in this binary.",
        "- **Diagnose:** produce a typed `jul.diagnosis.v1` finding from deployment evidence.",
        "- **Propose:** prepare a reviewable change from a finding. Jul never applies it.",
        "- **Apply/Verify:** native apply or file edit, then an operator-triggered check.",
        "",
        "| Level | Meaning |",
        "| --- | --- |",
        "| qualified | Checked in CI at the stated scope, with an owner and evidence |",
        "| partial | Works for the bounded scope in the note |",
        "| deferred | Planned in a later tranche; use the native tools meanwhile |",
        "| unavailable | No Ask Jul path; use the native tools in the note |",
        "",
        "Explain `qualified` means held-out questions in",
        "[`evaluation.toml`](../internal/askjul/corpus/evaluation.toml) select the right",
        "sources and report the right availability on Lean and Full builds. That covers",
        "standalone questions and conversations: a follow-up that stays on the family and",
        "a switch to it from another topic. The conversations are replayed through",
        "`jul ask` and the Console API, which carry context the way each client does, and",
        "must match the direct prepare. It does not grade provider answers. A family that",
        "needs a capability is answered as `unsupported` on a build without it, naming",
        "the capability, even when the question names the feature in words; check yours with",
        "`jul capabilities --json`. Console surfaces need a build with `console`, and",
        "Ask Jul itself needs `askjul` (see [Ask Jul](ask-jul.md)).",
        "",
        f"Owner: {manifest['owner']}. Source of truth:",
        "[`ask-jul-coverage.yaml`](ask-jul-coverage.yaml), checked against",
        "[feature status](feature-status.yaml), the compiled capabilities, the embedded",
        "corpus, `jul help` and the [admin API](generated/openapi.json).",
        "",
        "## Summary",
        "",
        "| Family | Build | Explain | Diagnose | Propose | Apply/Verify |",
        "| --- | --- | --- | --- | --- | --- |",
    ]
    for family in families:
        cells = [f"[{family['name']}](#{family['id']})", build_label(family)]
        cells += [family[stage]["level"] for stage in STAGES]
        out.append("| " + " | ".join(cells) + " |")
    out.append("")
    for family in families:
        out += [f"<a id=\"{family['id']}\"></a>", "", f"## {family['name']}", ""]
        features = ", ".join(f"{fid} ({owners.features[fid]['name']})" for fid in family["features"])
        docs = ", ".join(f"[{doc}]({doc})" for doc in family["docs"])
        out += [f"- **Features:** {features}", f"- **Build:** {build_label(family)}", f"- **Documents:** {docs}"]
        surfaces = family.get("surfaces") or {}
        for key, title in (("cli", "CLI"), ("api", "API"), ("console", "Console")):
            if surfaces.get(key):
                out.append(f"- **{title}:** " + ", ".join(f"`{s}`" if key != "console" else s for s in surfaces[key]))
        out += ["", "| Stage | Level | Scope or alternative | Evidence |", "| --- | --- | --- | --- |"]
        for stage in STAGES:
            entry = family[stage]
            note = " ".join(str(entry.get("note", "")).split())
            if entry.get("cases"):
                note = (note + " " if note else "") + "Cases: " + ", ".join(f"`{c}`" for c in entry["cases"]) + "."
            out.append(f"| {STAGE_TITLES[stage]} | {entry['level']} | {note} | {evidence_link(entry.get('evidence'))} |")
        out.append("")
    out += [
        "## Adding a feature",
        "",
        "A new row in [feature status](feature-status.yaml) fails CI until it is assigned",
        "to one family in [`ask-jul-coverage.yaml`](ask-jul-coverage.yaml). A new build",
        "capability fails until a family names it. A family that needs a capability may",
        "only cite embedded sections gated on that capability, and must require it when",
        "every one of its feature rows is tagged for it. Gate sections with",
        "`capabilities` or `section_capabilities` in",
        "[`selection.toml`](../internal/askjul/corpus/selection.toml). Then run",
        "`python3 scripts/generate-askjul-corpus.py` and",
        "`python3 scripts/askjul-coverage.py --write`.",
        "",
    ]
    return "\n".join(out)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--write", action="store_true", help="render docs/ask-jul-coverage.md")
    mode.add_argument("--check", action="store_true", help="fail if docs/ask-jul-coverage.md is stale")
    args = parser.parse_args()
    try:
        manifest = yaml.safe_load(MANIFEST.read_text(encoding="utf-8"))
        owners = load_owners()
    except (OSError, ValueError, KeyError, yaml.YAMLError, tomllib.TOMLDecodeError) as exc:
        print(f"askjul coverage: cannot load: {exc}", file=sys.stderr)
        return 1
    errors = check(manifest, owners)
    for message in errors:
        print(f"askjul coverage: {message}", file=sys.stderr)
    if errors:
        return 1
    page = render(manifest, owners)
    if args.write:
        PAGE.write_text(page, encoding="utf-8")
    elif args.check and (not PAGE.exists() or PAGE.read_text(encoding="utf-8") != page):
        print("askjul coverage: docs/ask-jul-coverage.md is stale; run scripts/askjul-coverage.py --write",
              file=sys.stderr)
        return 1
    print(f"askjul coverage: {len(manifest['families'])} families, {len(owners.features)} features checked")
    return 0


if __name__ == "__main__":
    sys.exit(main())
