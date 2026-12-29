#!/usr/bin/env python3
"""Report Jul CI latency, macOS runner allocation and suite durations."""

import argparse
from collections import defaultdict
from datetime import datetime, timedelta, timezone
import json
import math
import os
from pathlib import Path
import statistics

import ci_actions


SOURCES = (
    ("ci.yml", "pull_request", "PR CI"),
    ("ci.yml", "push", "main CI"),
    ("issue407-quality.yml", "pull_request", "Unix HTTP PR"),
    ("issue407-quality.yml", "push", "Unix HTTP push"),
    ("issue408-quality.yml", "pull_request", "Semantic reload PR"),
    ("issue408-quality.yml", "push", "Semantic reload push"),
    ("release-package-verification.yml", "workflow_dispatch", "Release verification"),
)
SOURCE_NAMES = {(workflow, event): name for workflow, event, name in SOURCES}


def timestamp(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")) if value else None


def seconds(start, end):
    start, end = timestamp(start), timestamp(end)
    return int((end - start).total_seconds()) if start and end and end >= start else None


def summarize(run, jobs, patch):
    by_name = {job["name"]: job for job in sorted(jobs, key=lambda job: job.get("run_attempt", 1))}
    # Older samples ran the classifier in the license job.
    plan = (by_name.get("CI plan") or by_name.get("license-check") or {}).get("steps") or []
    passed = {step["name"] for step in plan if step.get("conclusion") == "success"}
    if run.get("event") and run["event"] != "pull_request":
        kind = source_name(run)
    elif "Classify this revision" not in passed:
        kind = "unclassified"
    elif "Editorial fast path selected" in passed:
        kind = "editorial fast path"
    elif "Editorial changes detected" in passed:
        kind = "editorial on full CI"
    else:
        kind = "full CI"

    started_jobs = [
        job for job in by_name.values() if any(step.get("name") == "Set up job" and step.get("started_at")
                                   for step in job.get("steps") or [])
    ]
    waits = [seconds(job.get("created_at"), job.get("started_at")) for job in started_jobs]
    durations = [seconds(job.get("started_at"), job.get("completed_at")) for job in started_jobs]
    queue = [wait for wait in waits if wait is not None]
    gate = by_name.get("coverage gate")
    green = run["conclusion"] == "success"
    patch_at = patch.get("completed_at") if patch and patch.get("conclusion") == "success" else None
    ready = max(filter(None, (run.get("updated_at"), patch_at)), key=timestamp) if green and patch_at else None

    return {
        "id": run["id"],
        "sha": run["head_sha"],
        "url": run["html_url"],
        "profile": kind,
        "conclusion": run["conclusion"],
        "attempt": run["run_attempt"],
        "workflow_seconds": seconds(run["created_at"], run.get("updated_at")) if green else None,
        "time_to_coverage_gate_seconds": seconds(run["created_at"], gate.get("completed_at"))
        if gate and gate.get("conclusion") == "success" else None,
        "time_to_ci_and_patch_green_seconds": seconds(run["created_at"], ready),
        "longest_runner_wait_seconds": max(queue) if queue else None,
        "runner_seconds": sum(duration for duration in durations if duration is not None),
    }


def source_name(run):
    key = ((run.get("path") or "").rsplit("/", 1)[-1], run.get("event"))
    return SOURCE_NAMES.get(key, "Other workflow")


def macos_attempts(repository, jobs):
    samples = []
    observed = set()
    for job in sorted(jobs, key=lambda job: job.get("run_attempt", 1)):
        if not ci_actions.macos_job(job) or job["conclusion"] == "skipped":
            continue
        steps = job.get("steps") or []
        setup = next((step.get("started_at") for step in steps if step["name"] == "Set up job"), None)
        started = job.get("started_at") if setup or job.get("runner_id") else None
        # The API repeats untouched jobs in a partial rerun, with new job IDs.
        signature = (job["name"], started, job.get("completed_at"))
        if signature in observed:
            continue
        observed.add(signature)
        allocation = "started" if started else "unverified"
        if ci_actions.unassigned_job(job):
            annotations = ci_actions.check_run_annotations(repository, job)
            if ci_actions.runner_not_acquired(annotations):
                allocation = "runner not acquired"
            elif any("higher priority waiting request" in (a.get("message") or "") for a in annotations):
                allocation = "superseded"
            else:
                allocation = "canceled before start"
        samples.append({
            "name": job["name"],
            "attempt": job.get("run_attempt", 1),
            "conclusion": job["conclusion"],
            "allocation": allocation,
            "queue_seconds": seconds(job.get("created_at"), started or job.get("completed_at")),
            "execution_seconds": seconds(started, job.get("completed_at")),
            "suites": {
                step["name"]: seconds(step.get("started_at"), step.get("completed_at"))
                for step in steps if step["name"].startswith((
                    "Qualify", "Verify actual downloads", "Real AF_UNIX", "Semantic no-op reload",
                    "Cross-platform semantic", "Packaged Ask Jul",
                ))
            },
        })
    return samples


def percentile(values, percentile):
    return sorted(values)[math.ceil(len(values) * percentile) - 1]


def duration(value):
    return f"{int(value) // 60}m {int(value) % 60:02d}s"


def pair(rows, field):
    values = [row[field] for row in rows if row[field] is not None]
    if not values:
        return "—"
    return f"{duration(statistics.median(values))} / {duration(percentile(values, .90))} (n={len(values)})"


def report(rows, days):
    groups = defaultdict(list)
    for row in rows:
        groups[row["profile"]].append(row)
    lines = [
        f"# Jul CI timing · up to {days} days", "",
        "Durations are median / 90th percentile. Retried runs count toward the retry column.",
        "Latency and queue samples use first-attempt green runs. Queue time uses the longest",
        "job creation-to-runner-start interval in each sample.",
        "CI + Codecov includes runs with a successful patch check linked to the same PR and head.",
        "", "| Profile | Runs | Green | Canceled | Retried | CI | CI + Codecov | Longest queue | Runner time |",
        "| --- | ---: | ---: | ---: | ---: | --- | --- | --- | --- |",
    ]
    for kind, group in sorted(groups.items()):
        green = [row for row in group if row["conclusion"] == "success"]
        first = [row for row in green if row["attempt"] == 1]
        canceled = sum(row["conclusion"] == "cancelled" for row in group)
        retried = sum(row["attempt"] > 1 for row in group)
        fields = ("workflow_seconds", "time_to_ci_and_patch_green_seconds",
                  "longest_runner_wait_seconds", "runner_seconds")
        aggregates = " | ".join(pair(first, field) for field in fields)
        lines.append(f"| {kind} | {len(group)} | {len(green)} | {canceled} | {retried} | {aggregates} |")
    lines += [
        "", "## Time to green, including successful retries", "",
        "| Profile | Primary workflow | CI + Codecov |",
        "| --- | --- | --- |",
    ]
    for kind, group in sorted(groups.items()):
        green = [row for row in group if row["conclusion"] == "success"]
        timing = [pair(green, field) for field in ("workflow_seconds", "time_to_ci_and_patch_green_seconds")]
        lines.append(f"| {kind} | {' | '.join(timing)} |")

    macos = defaultdict(list)
    for row in rows:
        macos[row.get("source", "Other workflow")].extend(row.get("macos", []))
    lines += [
        "", "## Native macOS attempts", "",
        "Allocation counts include earlier attempts and cancellations. Queue percentiles use started jobs.",
        "", "| Workflow | Attempts | Started | Not acquired | Superseded | Other unstarted | Queue | Execution |",
        "| --- | ---: | ---: | ---: | ---: | ---: | --- | --- |",
    ]
    for kind, samples in sorted(macos.items()):
        started = [sample for sample in samples if sample["allocation"] == "started"]
        abandoned = sum(sample["allocation"] == "runner not acquired" for sample in samples)
        superseded = sum(sample["allocation"] == "superseded" for sample in samples)
        other = len(samples) - len(started) - abandoned - superseded
        lines.append(f"| {kind} | {len(samples)} | {len(started)} | {abandoned} | {superseded} | {other} | "
                     f"{pair(started, 'queue_seconds')} | {pair(started, 'execution_seconds')} |")
    suites = defaultdict(list)
    for samples in macos.values():
        for sample in samples:
            if sample["conclusion"] == "success":
                for suite, elapsed in sample["suites"].items():
                    suites[suite].append({"elapsed": elapsed})
    if suites:
        lines += ["", "| macOS suite | Runtime |", "| --- | --- |"]
        lines += [f"| {name} | {pair(values, 'elapsed')} |" for name, values in sorted(suites.items())]
    return "\n".join(lines) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", default=os.environ.get("GITHUB_REPOSITORY"))
    parser.add_argument("--days", type=int, default=30)
    parser.add_argument("--limit", type=int, default=75)
    parser.add_argument("--run", type=int, action="append", help="compare explicit workflow runs")
    parser.add_argument("--output", type=Path, default=Path("ci-timing"))
    args = parser.parse_args()
    if not args.repository or not 1 <= args.days <= 90 or not 1 <= args.limit <= 100:
        parser.error("provide a repository, 1–90 days, and no more than 100 runs")

    def get(path, **params):
        return ci_actions.request(args.repository, path, **params)

    since = (datetime.now(timezone.utc) - timedelta(days=args.days)).strftime("%Y-%m-%dT%H:%M:%SZ")
    if args.run:
        runs = [get(f"/actions/runs/{run_id}") for run_id in dict.fromkeys(args.run)]
    else:
        runs = []
        for workflow, event, source in SOURCES:
            limit = args.limit if source == "PR CI" else min(args.limit, 15)
            result = get(f"/actions/workflows/{workflow}/runs", event=event, status="completed",
                         created=f">={since}", per_page=limit)
            runs.extend(result["workflow_runs"])

    rows = []
    for run in runs:
        if run["status"] != "completed":
            raise ValueError(f"run {run['id']} has not completed")
        jobs = [job for attempt in range(1, run["run_attempt"] + 1)
                for job in ci_actions.jobs_for_attempt(args.repository, run["id"], attempt)]
        patch = None
        if (source_name(run) == "PR CI" and run["conclusion"] == "success"
                and len(run.get("pull_requests") or []) == 1):
            pr = run["pull_requests"][0]["number"]
            response = get(f"/commits/{run['head_sha']}/check-runs", check_name="codecov/patch")
            patch = next((check for check in response["check_runs"]
                          if check["app"]["slug"] == "codecov"
                          and (check.get("details_url") or "").split("?", 1)[0].rstrip("/").endswith(f"/pull/{pr}")), None)
        row = summarize(run, jobs, patch)
        row["source"] = source_name(run)
        row["macos"] = macos_attempts(args.repository, jobs)
        rows.append(row)

    args.output.mkdir(parents=True, exist_ok=True)
    (args.output / "samples.json").write_text(json.dumps(rows, indent=2) + "\n")
    summary = report(rows, args.days)
    (args.output / "summary.md").write_text(summary)
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a") as out:
            out.write(summary)
    else:
        print(summary, end="")


if __name__ == "__main__":
    main()
