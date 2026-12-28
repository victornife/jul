#!/usr/bin/env python3
"""Report Jul PR workflow latency, runner queue time, and reruns."""

import argparse
from collections import defaultdict
from datetime import datetime, timedelta, timezone
import json
import math
import os
from pathlib import Path
import statistics
from urllib.parse import urlencode
from urllib.request import Request, urlopen


def timestamp(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")) if value else None


def seconds(start, end):
    start, end = timestamp(start), timestamp(end)
    return int((end - start).total_seconds()) if start and end and end >= start else None


def summarize(run, jobs, patch):
    by_name = {job["name"]: job for job in jobs}
    # Older samples ran the classifier in the license job.
    plan = (by_name.get("CI plan") or by_name.get("license-check") or {}).get("steps") or []
    passed = {step["name"] for step in plan if step.get("conclusion") == "success"}
    if "Classify this revision" not in passed:
        kind = "unclassified"
    elif "Editorial fast path selected" in passed:
        kind = "editorial fast path"
    elif "Editorial changes detected" in passed:
        kind = "editorial on full CI"
    else:
        kind = "full CI"

    started_jobs = [
        job for job in jobs if any(step.get("name") == "Set up job" and step.get("started_at")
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
        f"# Jul PR CI timing · past {days} days", "",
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
    return "\n".join(lines) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", default=os.environ.get("GITHUB_REPOSITORY"))
    parser.add_argument("--days", type=int, default=30)
    parser.add_argument("--limit", type=int, default=75)
    parser.add_argument("--output", type=Path, default=Path("ci-timing"))
    args = parser.parse_args()
    if not args.repository or not 1 <= args.days <= 90 or not 1 <= args.limit <= 100:
        parser.error("provide a repository, 1–90 days, and no more than 100 runs")

    root = os.environ.get("GITHUB_API_URL", "https://api.github.com")
    token = os.environ.get("GH_TOKEN")
    api_root = f"{root}/repos/{args.repository}"

    def get(path, **params):
        headers = {"Accept": "application/vnd.github+json", "User-Agent": "jul-ci-timing"}
        if token:
            headers["Authorization"] = f"Bearer {token}"
        query = f"?{urlencode(params)}" if params else ""
        with urlopen(Request(api_root + path + query, headers=headers), timeout=30) as reply:
            return json.load(reply)

    since = (datetime.now(timezone.utc) - timedelta(days=args.days)).strftime("%Y-%m-%dT%H:%M:%SZ")
    runs = get("/actions/workflows/ci.yml/runs", event="pull_request",
               status="completed", created=f">={since}", per_page=args.limit)["workflow_runs"]
    rows = []
    for run in runs:
        result = get(f"/actions/runs/{run['id']}/jobs", per_page=100)
        jobs = result["jobs"]
        if result["total_count"] != len(jobs):
            raise RuntimeError(f"incomplete job inventory for run {run['id']}")
        patch = None
        if run["conclusion"] == "success" and len(run.get("pull_requests") or []) == 1:
            pr = run["pull_requests"][0]["number"]
            response = get(f"/commits/{run['head_sha']}/check-runs", check_name="codecov/patch")
            patch = next((check for check in response["check_runs"]
                          if check["app"]["slug"] == "codecov"
                          and (check.get("details_url") or "").split("?", 1)[0].rstrip("/").endswith(f"/pull/{pr}")), None)
        rows.append(summarize(run, jobs, patch))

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
