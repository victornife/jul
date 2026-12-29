"""GitHub Actions evidence shared by the CI timing and retry commands."""

import json
import os
from time import sleep
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


RUNNER_NOT_ACQUIRED = "The job was not acquired by Runner of type hosted even after multiple attempts"


def request(repository, path, *, method="GET", **params):
    root = os.environ.get("GITHUB_API_URL", "https://api.github.com")
    token = os.environ.get("GH_TOKEN")
    headers = {"Accept": "application/vnd.github+json", "User-Agent": "jul-ci"}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    query = f"?{urlencode(params)}" if params else ""
    payload = b"{}" if method == "POST" else None
    if payload is not None:
        headers["Content-Type"] = "application/json"
    req = Request(f"{root}/repos/{repository}{path}{query}", data=payload, headers=headers, method=method)
    for attempt in range(3):
        try:
            with urlopen(req, timeout=20) as reply:
                body = reply.read()
                return json.loads(body) if body else None
        except HTTPError as error:
            if method != "GET" or attempt == 2 or error.code not in {502, 503, 504}:
                raise
        except (URLError, TimeoutError):
            if method != "GET" or attempt == 2:
                raise
        sleep(2 ** attempt)


def jobs_for_attempt(repository, run_id, attempt):
    jobs = []
    page = 1
    while True:
        response = request(repository, f"/actions/runs/{run_id}/attempts/{attempt}/jobs",
                           per_page=100, page=page)
        batch = response["jobs"]
        jobs.extend(batch)
        if len(jobs) == response["total_count"]:
            if len({job["id"] for job in jobs}) != len(jobs):
                break
            return jobs
        if not batch or len(jobs) > response["total_count"]:
            break
        page += 1
    raise RuntimeError(f"incomplete job inventory for run {run_id}, attempt {attempt}")


def macos_job(job):
    return any(label.lower().startswith("macos") for label in job.get("labels") or [])


def unassigned_job(job):
    return (job.get("status") == "completed" and job.get("conclusion") in {"cancelled", "failure"}
            and job.get("runner_id") == 0 and not job.get("runner_name") and job.get("steps") == [])


def check_run_annotations(repository, job):
    check_id = (job.get("check_run_url") or "").rsplit("/", 1)[-1]
    if not check_id.isascii() or not check_id.isdecimal():
        return []
    # An unassigned job has at most a few scheduler annotations. A truncated
    # response can withhold a retry, but cannot create a qualifying annotation.
    return request(repository, f"/check-runs/{check_id}/annotations", per_page=100)


def runner_not_acquired(annotations):
    return any(annotation.get("annotation_level") == "failure"
               and (annotation.get("message") or "").strip().rstrip(".") == RUNNER_NOT_ACQUIRED
               for annotation in annotations)
