#!/usr/bin/env python3
"""Validate and summarize de-identified Ask Jul trial session records.

Input is the CSV row schema frozen in docs/specs/ask-jul-trial-protocol.md
(one row per participant task). The script refuses rows that look identifying
or repeat a task, then reports completion, median hands-on time and counters
per evidence kind, arm and task. For the Release 1 comparison it evaluates the
frozen hypothesis: >=25% lower median combined hands-on time in the enabled arm
(provider setup included) on the same package digest, with no lower
correct-completion rate and zero safety stops.

The protocol counterbalances both arms within each participant, so a pair is
the same session_label in comparison-disabled and comparison-enabled. A verdict
is computed only when every pair is complete (both arms, all three tasks,
measured hands-on time, explicit enabled-arm provider setup) and comparable
(same package, profile, platform, protocol and documentation; same surface and
familiarity within a pair). Counterbalancing is evidenced by a companion order
record (one row per participant: session_label, first_arm, prior_exposure)
kept next to the frozen CSV. A positive verdict also requires that record to
cover exactly the paired participants with first arms balanced within one.
Otherwise the status is pending, incomplete or invalid and no reduction is
reported.

    python3 scripts/summarize-askjul-trials.py sessions.csv --order order.csv [--json out.json]
    python3 scripts/summarize-askjul-trials.py --self-test
"""

from __future__ import annotations

import argparse
import csv
import io
import json
import re
import statistics
import sys
from collections import defaultdict

FIELDS = [
    "session_label", "evidence_kind", "protocol_ref", "fixture_ref", "package_digest",
    "platform", "profile", "surface", "familiarity_bucket", "instruction_ref",
    "task", "completed", "assistance_class", "next_step_correct",
    "elapsed_seconds", "hands_on_seconds_or_not_measured", "unattended_wait_seconds",
    "setup_seconds", "provider_setup_seconds_or_not_applicable",
    "initial_failures", "retries", "interventions", "dead_ends", "safety_stop", "notes",
]
# The protocol's row schema has no arm column; comparison rows name the arm in
# evidence_kind so the frozen schema stays unchanged.
EVIDENCE_KINDS = {"maintainer-rehearsal", "independent-baseline", "comparison-disabled", "comparison-enabled"}
TASKS = {"first-proxy", "lookup", "mismatch"}
COMPLETED = {"unassisted", "assisted", "incomplete", "safety-stop"}
SURFACES = {"cli", "console"}
FAMILIARITY = {"none", "read-only", "operated"}
PROFILES = {"lean", "full", "lean-askjul", "full-askjul"}
IDENTIFYING = [
    (re.compile(r"[\w.+-]+@[\w-]+\.[\w.-]+"), "email address"),
    (re.compile(r"\b(?!127\.)(?:\d{1,3}\.){3}\d{1,3}\b"), "non-loopback IPv4 address"),
    (re.compile(r"(?:/home/|/Users/|[A-Z]:\\Users\\)[^/\\\s]+", re.IGNORECASE), "user home path"),
    (re.compile(r"\b(?:sk|ghp|gho|github_pat)[-_][A-Za-z0-9_-]{8,}"), "credential-like token"),
]
COMPARISON_KINDS = ("comparison-disabled", "comparison-enabled")
# Fields that must be identical across both arms (only the runtime setting differs).
SHARED_FIELDS = ("package_digest", "profile", "platform", "protocol_ref", "instruction_ref")
# Fields that must match within a participant's pair.
PAIR_FIELDS = ("surface", "familiarity_bucket")
LABEL = re.compile(r"[A-Z0-9]{4,12}")
DIGEST = re.compile(r"[0-9a-f]{64}")
TARGET_REDUCTION = 0.25
ORDER_FIELDS = ["session_label", "first_arm", "prior_exposure"]
# Exposure to the trial fixture, tasks or Ask Jul before the participant's first arm.
PRIOR_EXPOSURE = {"none", "independent-baseline", "pilot-or-rehearsal", "other"}


def integer(row, field, *, allow=()):
    value = row[field]
    if value in allow:
        return value
    if not re.fullmatch(r"\d+", value):
        raise ValueError(f"{field} must be a non-negative integer, got {value!r}")
    return int(value)


def validate(rows):
    errors = []
    seen = {}
    enabled_setup = {}
    for number, row in enumerate(rows, start=2):
        def bad(message):
            errors.append(f"row {number}: {message}")
        if list(row) != FIELDS:
            bad("columns do not match the frozen protocol schema")
            continue
        for field, value in row.items():
            for pattern, kind in IDENTIFYING:
                if pattern.search(value or ""):
                    bad(f"{field} contains a {kind}; de-identify before committing")
        checks = [
            ("session_label", LABEL.fullmatch(row["session_label"]), "random uppercase label, 4-12 characters"),
            ("evidence_kind", row["evidence_kind"] in EVIDENCE_KINDS, sorted(EVIDENCE_KINDS)),
            ("package_digest", DIGEST.fullmatch(row["package_digest"]), "64 lowercase hex SHA-256"),
            ("profile", row["profile"] in PROFILES, sorted(PROFILES)),
            ("surface", row["surface"] in SURFACES, sorted(SURFACES)),
            ("familiarity_bucket", row["familiarity_bucket"] in FAMILIARITY, sorted(FAMILIARITY)),
            ("task", row["task"] in TASKS, sorted(TASKS)),
            ("completed", row["completed"] in COMPLETED, sorted(COMPLETED)),
            ("next_step_correct", row["next_step_correct"] in {"yes", "no"}, ["yes", "no"]),
            ("safety_stop", row["safety_stop"] in {"yes", "no"}, ["yes", "no"]),
        ]
        for field, ok, expected in checks:
            if not ok:
                bad(f"{field}={row[field]!r}; expected {expected}")
        try:
            integer(row, "elapsed_seconds")
            integer(row, "hands_on_seconds_or_not_measured", allow=("not measured",))
            integer(row, "provider_setup_seconds_or_not_applicable", allow=("not applicable",))
            for field in ("unattended_wait_seconds", "setup_seconds", "initial_failures", "retries",
                          "interventions", "dead_ends"):
                integer(row, field)
        except ValueError as error:
            bad(str(error))
        key = (row["evidence_kind"], row["session_label"], row["task"])
        if key in seen:
            bad(f"duplicate task {row['task']!r} for {row['session_label']} in {row['evidence_kind']} "
                f"(first on row {seen[key]})")
        else:
            seen[key] = number
        enabled = row["evidence_kind"] == "comparison-enabled"
        provider = row["provider_setup_seconds_or_not_applicable"]
        if not enabled and provider != "not applicable":
            bad("provider setup is only recorded in the comparison-enabled arm")
        if enabled:
            if provider == "not applicable":
                bad("comparison-enabled rows require measured provider setup seconds (0 only if measured)")
            elif enabled_setup.setdefault(row["session_label"], provider) != provider:
                bad(f"provider setup for {row['session_label']} differs between its enabled-arm rows")
        if row["completed"] == "safety-stop" and row["safety_stop"] != "yes":
            bad("completed=safety-stop requires safety_stop=yes")
    return errors


def validate_order(order):
    errors = []
    seen = set()
    for number, row in enumerate(order, start=2):
        def bad(message):
            errors.append(f"order row {number}: {message}")
        if list(row) != ORDER_FIELDS:
            bad("columns must be " + ",".join(ORDER_FIELDS))
            continue
        for field, value in row.items():
            for pattern, kind in IDENTIFYING:
                if pattern.search(value or ""):
                    bad(f"{field} contains a {kind}; de-identify before committing")
        if not LABEL.fullmatch(row["session_label"]):
            bad("session_label must be a random uppercase label, 4-12 characters")
        if row["first_arm"] not in COMPARISON_KINDS:
            bad(f"first_arm={row['first_arm']!r}; expected {list(COMPARISON_KINDS)}")
        if row["prior_exposure"] not in PRIOR_EXPOSURE:
            bad(f"prior_exposure={row['prior_exposure']!r}; expected {sorted(PRIOR_EXPOSURE)}")
        if row["session_label"] in seen:
            bad(f"duplicate order record for {row['session_label']}")
        seen.add(row["session_label"])
    return errors


def order_evidence(order, labels):
    """Returns (problem, summary) for the order record of the paired participants."""
    if order is None:
        return "order and prior-exposure record is required for a verdict", None
    recorded = {row["session_label"]: row for row in order}
    missing, extra = sorted(labels - set(recorded)), sorted(set(recorded) - labels)
    if missing or extra:
        return f"order record must cover exactly the pairs (missing {missing}, extra {extra})", None
    first = {kind: sum(recorded[label]["first_arm"] == kind for label in labels) for kind in COMPARISON_KINDS}
    exposure = {value: sum(recorded[label]["prior_exposure"] == value for label in labels)
                for value in sorted(PRIOR_EXPOSURE)}
    summary = {"first_arm": first, "prior_exposure": exposure}
    if abs(first["comparison-disabled"] - first["comparison-enabled"]) > 1:
        return f"arm order is not counterbalanced: {first}", summary
    return None, summary


def summarize(rows):
    groups = defaultdict(list)
    for row in rows:
        groups[(row["evidence_kind"], row["task"])].append(row)
    summary = {}
    for (kind, task), members in sorted(groups.items()):
        measured = [int(r["hands_on_seconds_or_not_measured"]) for r in members
                    if r["hands_on_seconds_or_not_measured"] != "not measured"]
        summary.setdefault(kind, {})[task] = {
            "sessions": len(members),
            "completed_unassisted": sum(r["completed"] == "unassisted" for r in members),
            "completed": sum(r["completed"] in {"unassisted", "assisted"} for r in members),
            "next_step_correct": sum(r["next_step_correct"] == "yes" for r in members),
            "median_elapsed_seconds": statistics.median(int(r["elapsed_seconds"]) for r in members),
            "median_hands_on_seconds": statistics.median(measured) if measured else "not measured",
            "hands_on_not_measured": len(members) - len(measured),
            "range_hands_on_seconds": [min(measured), max(measured)] if measured else None,
            "retries": sum(int(r["retries"]) for r in members),
            "interventions": sum(int(r["interventions"]) for r in members),
            "dead_ends": sum(int(r["dead_ends"]) for r in members),
            "safety_stops": sum(r["safety_stop"] == "yes" for r in members),
        }
    return summary


def comparison(rows, order=None):
    arms = {kind: [r for r in rows if r["evidence_kind"] == kind] for kind in COMPARISON_KINDS}
    disabled, enabled = arms["comparison-disabled"], arms["comparison-enabled"]
    if not disabled or not enabled:
        return {"status": "pending", "reason": "both comparison arms are required"}
    for field in SHARED_FIELDS:
        values = {r[field] for r in disabled + enabled}
        if len(values) != 1:
            return {"status": "invalid", "reason": f"arms must share one {field}; found {sorted(values)}"}
    if disabled[0]["profile"] not in {"lean-askjul", "full-askjul"}:
        return {"status": "invalid", "reason": "both arms must run the same Ask Jul-enabled binary"}

    sessions = {kind: defaultdict(dict) for kind in COMPARISON_KINDS}
    for kind, members in arms.items():
        for row in members:
            sessions[kind][row["session_label"]][row["task"]] = row
    labels = set(sessions["comparison-disabled"]) | set(sessions["comparison-enabled"])
    problems = []
    totals = {kind: {} for kind in COMPARISON_KINDS}
    for label in sorted(labels):
        pair = {kind: sessions[kind].get(label) for kind in COMPARISON_KINDS}
        missing_arms = [kind for kind, tasks in pair.items() if not tasks]
        if missing_arms:
            problems.append(f"{label}: no {' or '.join(missing_arms)} session")
            continue
        for field in PAIR_FIELDS:
            values = {row[field] for tasks in pair.values() for row in tasks.values()}
            if len(values) != 1:
                return {"status": "invalid", "reason": f"{label}: arms differ in {field} {sorted(values)}"}
        for kind, tasks in pair.items():
            if set(tasks) != TASKS:
                problems.append(f"{label}: {kind} lacks {sorted(TASKS - set(tasks))}")
                continue
            if any(row["hands_on_seconds_or_not_measured"] == "not measured" for row in tasks.values()):
                problems.append(f"{label}: {kind} hands-on time not measured for every task")
                continue
            total = sum(int(row["hands_on_seconds_or_not_measured"]) for row in tasks.values())
            if kind == "comparison-enabled":
                total += int(next(iter(tasks.values()))["provider_setup_seconds_or_not_applicable"])
            totals[kind][label] = total
    if problems:
        return {"status": "incomplete", "reason": "every pair must be complete before a verdict",
                "problems": problems}
    order_problem, order_summary = order_evidence(order, labels)
    if order_problem:
        status = "incomplete" if order_summary is None and order is None else "invalid"
        return {"status": status, "reason": order_problem, "order": order_summary}

    def completion(arm):
        return sum(r["completed"] in {"unassisted", "assisted"} for r in arm) / len(arm)

    off, on = totals["comparison-disabled"], totals["comparison-enabled"]
    off_median, on_median = statistics.median(off.values()), statistics.median(on.values())
    reduction = (off_median - on_median) / off_median if off_median else 0.0
    stops = {kind: sum(r["safety_stop"] == "yes" for r in arms[kind]) for kind in COMPARISON_KINDS}
    blocking = []
    if reduction < TARGET_REDUCTION:
        blocking.append("reduction below target")
    if completion(enabled) < completion(disabled):
        blocking.append("lower correct completion in the enabled arm")
    blocking += [f"safety stop in {kind}" for kind, count in stops.items() if count]
    provider_setup = [int(sessions["comparison-enabled"][label]["first-proxy"]["provider_setup_seconds_or_not_applicable"])
                      for label in on]
    return {
        "status": "not supported" if blocking else "supported",
        "blocking": blocking,
        "package_digest": disabled[0]["package_digest"],
        "pairs": len(off),
        "median_combined_hands_on_disabled": off_median,
        "median_combined_hands_on_enabled_including_provider_setup": on_median,
        "median_provider_setup_seconds": statistics.median(provider_setup),
        "range_combined_hands_on_disabled": [min(off.values()), max(off.values())],
        "range_combined_hands_on_enabled": [min(on.values()), max(on.values())],
        "reduction": round(reduction, 3),
        "target_reduction": TARGET_REDUCTION,
        "completion_disabled": round(completion(disabled), 3),
        "completion_enabled": round(completion(enabled), 3),
        "disabled_safety_stops": stops["comparison-disabled"],
        "enabled_safety_stops": stops["comparison-enabled"],
        "order": order_summary,
        "caution": "small samples; report ranges and failures, not significance",
    }


def load(stream, fields=FIELDS):
    reader = csv.DictReader(stream)
    if reader.fieldnames != fields:
        raise SystemExit(f"header does not match the frozen schema:\n  {','.join(fields)}")
    return list(reader)


def report(rows, order=None):
    errors = validate(rows) + (validate_order(order) if order is not None else [])
    if errors:
        raise SystemExit("invalid trial records:\n  " + "\n  ".join(errors))
    return {"rows": len(rows), "by_kind_and_task": summarize(rows), "release1_hypothesis": comparison(rows, order)}


def sample_row(**overrides):
    row = dict.fromkeys(FIELDS, "")
    row.update({
        "session_label": "K7Q2", "evidence_kind": "comparison-disabled", "protocol_ref": "rev1",
        "fixture_ref": "abc1234", "package_digest": "a" * 64, "platform": "linux/amd64",
        "profile": "full-askjul", "surface": "cli", "familiarity_bucket": "none",
        "instruction_ref": "archive", "task": "first-proxy", "completed": "unassisted",
        "assistance_class": "none", "next_step_correct": "yes", "elapsed_seconds": "600",
        "hands_on_seconds_or_not_measured": "500", "unattended_wait_seconds": "0",
        "setup_seconds": "120", "provider_setup_seconds_or_not_applicable": "not applicable",
        "initial_failures": "0", "retries": "0", "interventions": "0", "dead_ends": "0",
        "safety_stop": "no", "notes": "",
    })
    row.update(overrides)
    return row


def comparison_rows(pairs=(("AAAA", 400, 200), ("BBBB", 600, 300)), provider="120"):
    rows = []
    for label, off, on in pairs:
        for kind, hands_on, setup in (("comparison-disabled", off, "not applicable"),
                                      ("comparison-enabled", on, provider)):
            for task in sorted(TASKS):
                rows.append(sample_row(session_label=label, evidence_kind=kind, task=task,
                                       hands_on_seconds_or_not_measured=str(hands_on),
                                       provider_setup_seconds_or_not_applicable=setup))
    return rows


def balanced_order(labels=("AAAA", "BBBB")):
    return [{"session_label": label, "first_arm": COMPARISON_KINDS[index % 2], "prior_exposure": "none"}
            for index, label in enumerate(labels)]


def verdict(rows, order=None):
    labels = sorted({r["session_label"] for r in rows if r["evidence_kind"] in COMPARISON_KINDS})
    return report(rows, balanced_order(labels) if order is None else order)["release1_hypothesis"]


def rejected(rows, order=None):
    try:
        report(rows, order)
    except SystemExit as error:
        return str(error)
    return None


def self_test():
    rows = comparison_rows()
    buffer = io.StringIO()
    writer = csv.DictWriter(buffer, FIELDS, lineterminator="\n")
    writer.writeheader()
    writer.writerows(rows)
    order_buffer = io.StringIO()
    order_writer = csv.DictWriter(order_buffer, ORDER_FIELDS, lineterminator="\n")
    order_writer.writeheader()
    order_writer.writerows(balanced_order())
    hypothesis = verdict(load(io.StringIO(buffer.getvalue())), load(io.StringIO(order_buffer.getvalue()), ORDER_FIELDS))
    # disabled totals 1200/1800 -> median 1500; enabled 720/1020 -> median 870; 42% reduction
    assert hypothesis["status"] == "supported" and hypothesis["reduction"] == 0.42 and hypothesis["pairs"] == 2, hypothesis
    assert hypothesis["order"] == {"first_arm": {"comparison-disabled": 1, "comparison-enabled": 1},
                                   "prior_exposure": {"independent-baseline": 0, "none": 2,
                                                      "other": 0, "pilot-or-rehearsal": 0}}, hypothesis
    assert verdict(comparison_rows(provider="900"))["status"] == "not supported"

    def without_verdict(result, status):
        assert result["status"] == status and "reduction" not in result, result

    # Different participants in each arm: no pair, no verdict.
    split = [dict(r, session_label="CCCC") if r["evidence_kind"] == "comparison-enabled" and r["session_label"] == "AAAA"
             else dict(r, session_label="DDDD") if r["evidence_kind"] == "comparison-enabled" else r for r in rows]
    without_verdict(verdict(split), "incomplete")
    # Incomplete pair: one arm lacks a task.
    without_verdict(verdict([r for r in rows if not (r["session_label"] == "BBBB" and r["task"] == "lookup"
                                                     and r["evidence_kind"] == "comparison-enabled")]), "incomplete")
    without_verdict(verdict([r for r in rows if r["session_label"] == "AAAA"
                             or r["evidence_kind"] == "comparison-disabled"]), "incomplete")
    # Unmeasured hands-on time withholds the verdict instead of shrinking the sample.
    without_verdict(verdict([dict(r, hands_on_seconds_or_not_measured="not measured")
                             if r["session_label"] == "BBBB" and r["task"] == "mismatch" else r for r in rows]),
                    "incomplete")
    # Incomparable records.
    without_verdict(verdict([dict(r, package_digest="b" * 64) if r["session_label"] == "BBBB" else r for r in rows]),
                    "invalid")
    without_verdict(verdict([dict(r, instruction_ref="other-docs") if r["evidence_kind"] == "comparison-enabled"
                             else r for r in rows]), "invalid")
    without_verdict(verdict([dict(r, surface="console") if r["evidence_kind"] == "comparison-enabled"
                             and r["session_label"] == "AAAA" else r for r in rows]), "invalid")
    without_verdict(verdict([dict(r, profile="full") for r in rows]), "invalid")
    without_verdict(verdict(rows[:3]), "pending")
    # A safety stop in either arm withholds a positive verdict.
    for kind in ("comparison-disabled", "comparison-enabled"):
        stopped = [dict(r, completed="safety-stop", safety_stop="yes")
                   if r["evidence_kind"] == kind and r["session_label"] == "AAAA" and r["task"] == "lookup" else r
                   for r in rows]
        result = verdict(stopped)
        assert result["status"] == "not supported" and f"safety stop in {kind}" in result["blocking"], result
    # Order evidence: absent, mismatched or uncounterbalanced order withholds the verdict.
    without_verdict(report(rows)["release1_hypothesis"], "incomplete")
    without_verdict(verdict(rows, balanced_order(("AAAA",))), "invalid")
    without_verdict(verdict(rows, balanced_order(("AAAA", "BBBB", "CCCC"))), "invalid")
    same_first = [dict(row, first_arm="comparison-disabled") for row in balanced_order()]
    result = verdict(rows, same_first)
    without_verdict(result, "invalid")
    assert "not counterbalanced" in result["reason"], result
    assert "duplicate order record" in rejected(rows, balanced_order() + balanced_order(("AAAA",)))
    assert "prior_exposure" in rejected(rows, [dict(balanced_order()[0], prior_exposure="maybe"), balanced_order()[1]])
    assert "first_arm" in rejected(rows, [dict(balanced_order()[0], first_arm="enabled"), balanced_order()[1]])
    # Duplicate task and missing or inconsistent provider setup are rejected outright.
    assert "duplicate task" in rejected(rows + [dict(rows[0], hands_on_seconds_or_not_measured="1")])
    assert "require measured provider setup" in rejected(
        [dict(r, provider_setup_seconds_or_not_applicable="not applicable") for r in rows])
    assert "differs between" in rejected([dict(r, provider_setup_seconds_or_not_applicable="5")
                                          if r["evidence_kind"] == "comparison-enabled" and r["task"] == "lookup"
                                          and r["session_label"] == "AAAA" else r for r in rows])
    for leak in ("ops@example.com", "10.1.2.3", "/home/alice/lab", "ghp_abcdefghijk", "C:\\Users\\bob\\lab"):
        assert validate([sample_row(notes=leak)]), leak
    assert validate([sample_row(provider_setup_seconds_or_not_applicable="30")])
    assert validate([sample_row(session_label="alice")])
    assert not validate([sample_row(notes="loopback 127.0.0.1:18081 served PORTAL-FALLBACK")])
    print("self-test passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("records", nargs="?", help="CSV file using the frozen protocol row schema")
    parser.add_argument("--order", help="companion CSV: session_label,first_arm,prior_exposure per participant")
    parser.add_argument("--json", help="also write the summary JSON here")
    parser.add_argument("--self-test", action="store_true")
    arguments = parser.parse_args()
    if arguments.self_test:
        self_test()
        return
    if not arguments.records:
        parser.error("records CSV is required")
    with open(arguments.records, newline="", encoding="utf-8") as stream:
        rows = load(stream)
    order = None
    if arguments.order:
        with open(arguments.order, newline="", encoding="utf-8") as stream:
            order = load(stream, ORDER_FIELDS)
    result = report(rows, order)
    text = json.dumps(result, indent=2)
    print(text)
    if arguments.json:
        with open(arguments.json, "w", encoding="utf-8") as stream:
            stream.write(text + "\n")


if __name__ == "__main__":
    sys.exit(main())
