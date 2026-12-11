#!/usr/bin/env python3
"""Validate and summarize de-identified Ask Jul trial session records.

Input is the CSV row schema frozen in docs/specs/ask-jul-trial-protocol.md
(one row per participant task). The script refuses rows that look identifying,
then reports completion, median hands-on time and counters per evidence kind,
arm and task. For the Release 1 comparison it evaluates the frozen hypothesis:
>=25% lower median combined hands-on time in the enabled arm (provider setup
included) on the same package digest, with no lower correct-completion rate
and zero safety stops.

    python3 scripts/summarize-askjul-trials.py sessions.csv [--json out.json]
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
LABEL = re.compile(r"[A-Z0-9]{4,12}")
DIGEST = re.compile(r"[0-9a-f]{64}")
TARGET_REDUCTION = 0.25


def integer(row, field, *, allow=()):
    value = row[field]
    if value in allow:
        return value
    if not re.fullmatch(r"\d+", value):
        raise ValueError(f"{field} must be a non-negative integer, got {value!r}")
    return int(value)


def validate(rows):
    errors = []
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
        enabled = row["evidence_kind"] == "comparison-enabled"
        provider = row["provider_setup_seconds_or_not_applicable"]
        if not enabled and provider != "not applicable":
            bad("provider setup is only recorded in the comparison-enabled arm")
        if row["completed"] == "safety-stop" and row["safety_stop"] != "yes":
            bad("completed=safety-stop requires safety_stop=yes")
    return errors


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


def per_session_hands_on(rows, kind):
    sessions = defaultdict(dict)
    provider = {}
    for row in rows:
        if row["evidence_kind"] != kind:
            continue
        value = row["hands_on_seconds_or_not_measured"]
        sessions[row["session_label"]][row["task"]] = None if value == "not measured" else int(value)
        if row["provider_setup_seconds_or_not_applicable"] != "not applicable":
            provider[row["session_label"]] = max(provider.get(row["session_label"], 0),
                                                 int(row["provider_setup_seconds_or_not_applicable"]))
    totals = {}
    for label, tasks in sessions.items():
        if set(tasks) == TASKS and None not in tasks.values():
            totals[label] = sum(tasks.values()) + provider.get(label, 0)
    return totals, len(sessions)


def comparison(rows):
    disabled = [r for r in rows if r["evidence_kind"] == "comparison-disabled"]
    enabled = [r for r in rows if r["evidence_kind"] == "comparison-enabled"]
    if not disabled or not enabled:
        return {"status": "pending", "reason": "both comparison arms are required"}
    digests = {r["package_digest"] for r in disabled + enabled}
    if len(digests) != 1:
        return {"status": "invalid", "reason": "arms must use the same candidate package digest"}
    off, off_sessions = per_session_hands_on(rows, "comparison-disabled")
    on, on_sessions = per_session_hands_on(rows, "comparison-enabled")
    if not off or not on:
        return {"status": "pending", "reason": "no session has measured hands-on time for all three tasks"}

    def completion(arm):
        return sum(r["completed"] in {"unassisted", "assisted"} for r in arm) / len(arm)

    off_median, on_median = statistics.median(off.values()), statistics.median(on.values())
    reduction = (off_median - on_median) / off_median if off_median else 0.0
    safety = sum(r["safety_stop"] == "yes" for r in enabled)
    supported = (reduction >= TARGET_REDUCTION and completion(enabled) >= completion(disabled) and safety == 0)
    return {
        "status": "supported" if supported else "not supported",
        "package_digest": digests.pop(),
        "disabled_sessions_measured": f"{len(off)}/{off_sessions}",
        "enabled_sessions_measured": f"{len(on)}/{on_sessions}",
        "median_combined_hands_on_disabled": off_median,
        "median_combined_hands_on_enabled_including_provider_setup": on_median,
        "reduction": round(reduction, 3),
        "target_reduction": TARGET_REDUCTION,
        "completion_disabled": round(completion(disabled), 3),
        "completion_enabled": round(completion(enabled), 3),
        "enabled_safety_stops": safety,
        "caution": "small samples; report ranges and failures, not significance",
    }


def load(stream):
    reader = csv.DictReader(stream)
    if reader.fieldnames != FIELDS:
        raise SystemExit(f"header does not match the frozen schema:\n  {','.join(FIELDS)}")
    return list(reader)


def report(rows):
    errors = validate(rows)
    if errors:
        raise SystemExit("invalid trial records:\n  " + "\n  ".join(errors))
    return {"rows": len(rows), "by_kind_and_task": summarize(rows), "release1_hypothesis": comparison(rows)}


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


def self_test():
    rows = []
    for label, kind, hands_on, provider in (("AAAA", "comparison-disabled", 400, "not applicable"),
                                            ("BBBB", "comparison-disabled", 600, "not applicable"),
                                            ("CCCC", "comparison-enabled", 200, "120"),
                                            ("DDDD", "comparison-enabled", 300, "120")):
        for task in sorted(TASKS):
            rows.append(sample_row(session_label=label, evidence_kind=kind, task=task,
                                   hands_on_seconds_or_not_measured=str(hands_on),
                                   provider_setup_seconds_or_not_applicable=provider))
    buffer = io.StringIO()
    writer = csv.DictWriter(buffer, FIELDS, lineterminator="\n")
    writer.writeheader()
    writer.writerows(rows)
    result = report(load(io.StringIO(buffer.getvalue())))
    hypothesis = result["release1_hypothesis"]
    # disabled median 1500, enabled median (720+1020)/2 = 870 -> 42% reduction
    assert hypothesis["status"] == "supported" and hypothesis["reduction"] == 0.42, hypothesis
    slower = [dict(r, provider_setup_seconds_or_not_applicable="900") if r["evidence_kind"] == "comparison-enabled" else r
              for r in rows]
    assert report(slower)["release1_hypothesis"]["status"] == "not supported"
    mixed = [dict(r, package_digest="b" * 64) if r["session_label"] == "DDDD" else r for r in rows]
    assert report(mixed)["release1_hypothesis"]["status"] == "invalid"
    assert report(rows[:3])["release1_hypothesis"]["status"] == "pending"
    for leak in ("ops@example.com", "10.1.2.3", "/home/alice/lab", "ghp_abcdefghijk", "C:\\Users\\bob\\lab"):
        assert validate([sample_row(notes=leak)]), leak
    assert validate([sample_row(provider_setup_seconds_or_not_applicable="30")])
    assert validate([sample_row(session_label="alice")])
    assert not validate([sample_row(notes="loopback 127.0.0.1:18081 served PORTAL-FALLBACK")])
    print("self-test passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("records", nargs="?", help="CSV file using the frozen protocol row schema")
    parser.add_argument("--json", help="also write the summary JSON here")
    parser.add_argument("--self-test", action="store_true")
    arguments = parser.parse_args()
    if arguments.self_test:
        self_test()
        return
    if not arguments.records:
        parser.error("records CSV is required")
    with open(arguments.records, newline="", encoding="utf-8") as stream:
        result = report(load(stream))
    text = json.dumps(result, indent=2)
    print(text)
    if arguments.json:
        with open(arguments.json, "w", encoding="utf-8") as stream:
            stream.write(text + "\n")


if __name__ == "__main__":
    sys.exit(main())
