#!/usr/bin/env python3
"""Retry a confirmed hosted macOS allocation failure once on the same run."""

import json
import os
from pathlib import Path
from urllib.error import HTTPError

import ci_actions


CI_PATH = ".github/workflows/ci.yml"
RELEASE_PATH = ".github/workflows/release-package-verification.yml"
NATIVE_JOBS = {
    CI_PATH: {"test-macos (full)"},
    RELEASE_PATH: {"Download and upgrade (darwin/amd64)", "Download and upgrade (darwin/arm64)"},
}
CI_BASES = {"main", "feat/diagnose-http3", "feat/diagnose-waf-verification"}


def eligible_run(repository, repo_id, default_branch, run):
    if (run.get("run_attempt") != 1 or run.get("status") != "completed" or run.get("conclusion") != "failure"
            or (run.get("head_repository") or {}).get("id") != repo_id):
        return False

    path, event = run.get("path"), run.get("event")
    branch = run.get("head_branch")
    if path == RELEASE_PATH:
        return event == "workflow_dispatch" and branch == default_branch
    if path != CI_PATH:
        return False
    if event == "push" and branch == default_branch:
        current = ci_actions.request(repository, f"/branches/{default_branch}")
        return current["commit"]["sha"] == run["head_sha"]
    if event != "pull_request" or len(run.get("pull_requests") or []) != 1:
        return False
    original = run["pull_requests"][0]
    pr = ci_actions.request(repository, f"/pulls/{int(original['number'])}")
    return (
        pr["state"] == "open" and pr["base"]["ref"] in CI_BASES
        and pr["base"]["repo"]["id"] == repo_id and (pr["head"].get("repo") or {}).get("id") == repo_id
        and pr["head"]["sha"] == run["head_sha"] and original["base"]["sha"] == pr["base"]["sha"]
    )


def retry_endpoint(repository, run, jobs):
    candidates = [
        job["id"] for job in jobs
        if job.get("run_attempt") == 1 and job["name"] in NATIVE_JOBS[run["path"]]
        and ci_actions.macos_job(job) and ci_actions.unassigned_job(job)
        and ci_actions.runner_not_acquired(ci_actions.check_run_annotations(repository, job))
    ]
    if len(candidates) == 1:
        return f"/actions/jobs/{candidates[0]}/rerun"
    # GitHub accepts one retry request at a time. Retry both Darwin release
    # lanes together only if no other job would be retried by this endpoint.
    unfinished = {job["id"] for job in jobs if job.get("conclusion") not in {"success", "skipped", "neutral"}}
    if len(candidates) > 1 and set(candidates) == unfinished:
        return f"/actions/runs/{run['id']}/rerun-failed-jobs"
    return None


def main():
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    repository = os.environ["GITHUB_REPOSITORY"]
    repo_id = event["repository"]["id"]
    default_branch = event["repository"]["default_branch"]
    trigger = event["workflow_run"]
    run_id = int(trigger["id"])
    run = ci_actions.request(repository, f"/actions/runs/{run_id}")

    if trigger["run_attempt"] != run["run_attempt"] or not eligible_run(repository, repo_id, default_branch, run):
        print(f"Run {run_id} is ineligible or already retried.")
        return
    endpoint = retry_endpoint(repository, run, ci_actions.jobs_for_attempt(repository, run_id, 1))
    if endpoint is None:
        print(f"Run {run_id} has no eligible macOS allocation retry.")
        return

    # A maintainer can restart the run while the retry workflow is waiting.
    try:
        ci_actions.request(repository, endpoint, method="POST")
    except HTTPError as error:
        if error.code not in {403, 409, 422}:
            raise
        current = ci_actions.request(repository, f"/actions/runs/{run_id}")
        if current["run_attempt"] == 1 and current["status"] == "completed":
            raise
        print(f"Run {run_id} already restarted.")
        return
    print(f"Requested a targeted macOS allocation retry for run {run_id}.")


if __name__ == "__main__":
    main()
