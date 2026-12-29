#!/usr/bin/env python3
"""Check that the CI planner, required result, and timing samples fail safely."""

import importlib.util
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch
from urllib.error import HTTPError

import yaml


ROOT = Path(__file__).resolve().parents[1]


def script(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


policy = script("ci-policy")
timing = script("ci-timing")
retry = script("ci-retry-native")


def raw(path, status="M", mode="100644"):
    return f":100644 {mode} abc1234 def5678 {status}\0{path}\0".encode()


def rules(*checks):
    return [{"type": "required_status_checks", "parameters": {
        "required_status_checks": [{"context": context, "integration_id": integration_id}
                                   for context, integration_id in checks],
    }}]


class PlanTest(unittest.TestCase):
    def test_only_allowlisted_edits_are_editorial(self):
        self.assertTrue(policy.editorial_diff(raw("website/site.css") + raw("CONTRIBUTING.md")))
        for invalid in (
            b"", raw("README.md"), raw("docs/adr/0012.md"), raw("go.mod"),
            raw("website/site.css", "D"), raw("website/site.css", mode="120000"),
            raw("website/site.css", mode="100755"), raw("website/../go.mod"),
            raw("website/site.css") + raw(".github/workflows/ci.yml"),
            raw("website/site.css").rstrip(b"\0"),
        ):
            with self.subTest(invalid=invalid):
                self.assertFalse(policy.editorial_diff(invalid))

    def test_fast_path_requires_the_exact_merge_and_both_trusted_checks(self):
        expected = sorted(policy.REQUIRED_CHECKS)
        env = {
            "GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_REF": "main",
            "GITHUB_SHA": "merge", "CI_BASE_SHA": "base", "CI_HEAD_SHA": "head",
            "GITHUB_REPOSITORY": "victornife/jul",
        }
        candidates = [
            (env, b"merge base head\n", rules(*expected), ("editorial", "editorial")),
            (env, b"merge base head\n", rules(expected[0]), ("editorial", "full")),
            (env, b"merge base head\n", rules(expected[0], (expected[1][0], 42)), ("editorial", "full")),
            (env, b"merge base stale\n", rules(*expected), ("full", "full")),
            (env | {"CI_FORCE_FULL": "true"}, b"merge base head\n", rules(*expected), ("editorial", "full")),
            (env | {"GITHUB_EVENT_NAME": "push"}, b"merge base head\n", rules(*expected), ("full", "full")),
        ]
        for candidate, parents, protected, selection in candidates:
            with self.subTest(selection=selection, candidate=candidate, protected=protected):
                with patch.dict(policy.os.environ, candidate, clear=True), \
                     patch.object(policy, "git", side_effect=[parents, raw("CONTRIBUTING.md")]), \
                     patch.object(policy.subprocess, "check_output", return_value=json.dumps(protected)), \
                     patch.object(policy, "review_diff_is_editorial", return_value=True):
                    self.assertEqual(policy.plan()[:2], selection)

    def test_review_diff_rejects_specialist_changes_hidden_by_the_merge(self):
        for files, expected in [
            ([{"status": "modified", "filename": "website/site.css"}], True),
            ([{"status": "modified", "filename": "internal/server/server.go"}], False),
            ([{"status": "renamed", "filename": "website/page.html"}], False),
            ([], False),
            (None, False),
        ]:
            with self.subTest(files=files), patch.object(
                policy.subprocess, "check_output", return_value=json.dumps({"files": files}),
            ) as compare:
                self.assertEqual(policy.review_diff_is_editorial("victornife/jul", "base", "head"), expected)
                self.assertIn("repos/victornife/jul/compare/base...head?per_page=1", compare.call_args.args[0])

        env = {
            "GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_REF": "main",
            "GITHUB_SHA": "merge", "CI_BASE_SHA": "base", "CI_HEAD_SHA": "head",
            "GITHUB_REPOSITORY": "victornife/jul",
        }
        with patch.dict(policy.os.environ, env, clear=True), \
             patch.object(policy, "git", side_effect=[b"merge base head\n", raw("website/site.css")]), \
             patch.object(policy.subprocess, "check_output",
                          side_effect=[json.dumps(rules(*policy.REQUIRED_CHECKS)),
                                       json.dumps({"files": [{"status": "modified", "filename": "go.mod"}]})]):
            self.assertEqual(policy.plan()[:2], ("full", "full"))

    def test_real_git_output_reports_rename_as_two_changes(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*args):
                return subprocess.check_output(["git", "-C", directory, *args])
            git("init", "--quiet")
            git("config", "user.name", "CI fixture")
            git("config", "user.email", "ci@example.invalid")
            original = Path(directory, "CONTRIBUTING.md")
            original.write_text("before\n")
            git("add", ".")
            git("commit", "--quiet", "-m", "base")
            original.write_text("after\n")
            diff = git("diff", "--raw", "--no-renames", "-z", "HEAD")
            self.assertTrue(policy.editorial_diff(diff))
            git("add", ".")
            git("commit", "--quiet", "-m", "change")
            original.rename(Path(directory, "CODE_OF_CONDUCT.md"))
            git("add", "-A")
            diff = git("diff", "--cached", "--raw", "--no-renames", "-z", "HEAD")
            self.assertFalse(policy.editorial_diff(diff))

    def test_gate_requires_all_workflow_jobs_and_rejects_bad_results(self):
        workflow = yaml.load((ROOT / ".github/workflows/ci.yml").read_text(), Loader=yaml.BaseLoader)
        jobs = workflow["jobs"]
        gate = jobs["ci-result"]
        all_jobs = set(jobs) - {"ci-result"}
        self.assertEqual(set(gate["needs"]), all_jobs)
        self.assertEqual(gate["name"], "coverage gate")
        self.assertEqual(gate["if"], "${{ always() }}")
        for job in all_jobs - policy.ALWAYS_RUN:
            self.assertIn("needs.ci-plan.outputs.mode == 'full'", jobs[job]["if"])
        for job in policy.ALWAYS_RUN:
            self.assertNotIn("if", jobs[job])

        for mode in ("full", "editorial"):
            results = {job: {"result": "success" if job in policy.ALWAYS_RUN or mode == "full" else "skipped"}
                       for job in all_jobs}
            results["ci-plan"]["outputs"] = {"mode": mode}
            self.assertEqual(policy.check_results(results), [])
            for invalid in ("failure", "cancelled", "skipped"):
                self.assertTrue(policy.check_results(results | {"console": {"result": invalid}}))
            self.assertTrue(policy.check_results(results | {"ci-plan": {"result": "success"}}))
            if mode == "full":
                for macos_job in ("test-macos", "test-macos-results", "askjul"):
                    self.assertTrue(policy.check_results(results | {macos_job: {"result": "failure"}}))
        for missing in policy.ALWAYS_RUN:
            reduced = {job: data for job, data in results.items() if job != missing}
            self.assertTrue(policy.check_results(reduced))


    def test_native_macos_reports_each_suite_independently(self):
        workflow = yaml.load((ROOT / ".github/workflows/ci.yml").read_text(), Loader=yaml.BaseLoader)
        jobs = workflow["jobs"]
        plan = jobs["ci-plan"]
        native, reports = jobs["test-macos"], jobs["test-macos-results"]
        askjul = jobs["askjul"]
        self.assertEqual(plan["runs-on"], "ubuntu-slim")
        self.assertEqual(native["needs"], "ci-plan")
        self.assertNotIn("needs", jobs["license-check"])
        self.assertEqual(native["runs-on"], "macos-latest")
        self.assertEqual(native["name"], "test-macos (full)")
        self.assertEqual(reports["needs"], ["ci-plan", "test-macos"])
        self.assertEqual(reports["strategy"]["fail-fast"], "false")
        self.assertEqual(reports["strategy"]["matrix"]["include"], [
            {"suite": "lean", "check": "test-macos (lean)"},
            {"suite": "askjul", "check": "Ask Jul opt-in tests and packaged qualification (macos-latest)"},
            {"suite": "unix-http", "check": "Unix HTTP E2E (macos-latest)"},
            {"suite": "semantic-noop", "check": "semantic-noop-platforms (macos-latest)"},
        ])

        for suite in ("lean", "askjul", "unix-http", "semantic-noop"):
            self.assertEqual(native["outputs"][suite], f"${{{{ steps.{suite}.outcome }}}}")
            step = next(step for step in native["steps"] if step.get("id") == suite)
            self.assertEqual(step["if"], "${{ !cancelled() && steps.modules.outcome == 'success' }}")
            self.assertEqual(step["continue-on-error"], "true")
            if suite == "askjul":
                self.assertEqual(step["uses"], "./.github/actions/qualify-askjul")

        self.assertEqual(askjul["strategy"]["matrix"]["os"], ["ubuntu-latest", "windows-latest"])
        self.assertEqual(askjul["steps"][-1]["uses"], "./.github/actions/qualify-askjul")
        self.assertIn("!cancelled()", reports["if"])
        verdict = reports["steps"][0]
        self.assertEqual(verdict["env"]["NATIVE_RESULT"], "${{ needs.test-macos.outputs[matrix.suite] }}")
        for outcome in ("success", "failure", "skipped", "cancelled", ""):
            with self.subTest(outcome=outcome):
                check = subprocess.run(
                    ["bash", "-c", verdict["run"]],
                    env={"NATIVE_RESULT": outcome, "SUITE": "fixture"},
                    capture_output=True, check=False,
                )
                self.assertEqual(check.returncode, 0 if outcome == "success" else 1)


    def test_specialist_platform_fallbacks_align_with_primary_events(self):
        read = lambda name: yaml.load((ROOT / ".github/workflows" / name).read_text(), Loader=yaml.BaseLoader)
        primary = read("ci.yml")["on"]
        routing = []
        for number, job_id, suite in [
            (407, "unix-http-platforms", "unix-http"),
            (408, "semantic-noop-platforms", "semantic-noop"),
        ]:
            workflow = read(f"issue{number}-quality.yml")
            job = workflow["jobs"][job_id]
            matrix = job["strategy"]["matrix"]["os"]
            routing.append(matrix)
            self.assertIn("github.event_name == 'pull_request'", matrix)
            self.assertIn("github.event_name == 'push' && github.ref == 'refs/heads/main'", matrix)
            pr_branches = json.dumps(primary["pull_request"]["branches"], separators=(",", ":"))
            self.assertIn(f"fromJSON('{pr_branches}')", matrix)
            self.assertIn('["ubuntu-latest","windows-latest"]', matrix)
            self.assertIn('["ubuntu-latest","macos-latest","windows-latest"]', matrix)
            self.assertIn("workflow_dispatch", workflow["on"])
            self.assertEqual(job["steps"][-1]["run"], f"bash scripts/ci-platform-contracts.sh {suite}")
        self.assertEqual(*routing)


class TimingTest(unittest.TestCase):
    def test_uses_runner_start_and_waits_for_matching_patch(self):
        run = {
            "id": 101, "head_sha": "head", "html_url": "https://example.invalid/run",
            "conclusion": "success", "run_attempt": 1,
            "created_at": "2026-07-12T10:00:00Z", "updated_at": "2026-07-12T10:12:00Z",
        }
        jobs = [{
            "name": "license-check", "created_at": "2026-07-12T10:00:01Z",
            "started_at": "2026-07-12T10:03:00Z", "completed_at": "2026-07-12T10:04:00Z",
            "steps": [
                {"name": "Set up job", "started_at": "2026-07-12T10:03:00Z"},
                {"name": "Classify this revision", "conclusion": "success"},
                {"name": "Editorial fast path selected", "conclusion": "success"},
            ],
        }, {
            "name": "coverage gate", "conclusion": "success", "created_at": "2026-07-12T10:10:00Z",
            "started_at": "2026-07-12T10:11:00Z", "completed_at": "2026-07-12T10:11:20Z",
            "steps": [{"name": "Set up job", "started_at": "2026-07-12T10:11:00Z"}],
        }, {
            "name": "cancelled before it got a runner", "created_at": "2026-07-12T10:00:01Z",
            "started_at": "2026-07-12T10:11:00Z", "completed_at": "2026-07-12T10:12:00Z",
        }]
        patch_status = {"conclusion": "success", "completed_at": "2026-07-12T10:13:00Z"}
        row = timing.summarize(run, jobs, patch_status)
        self.assertEqual(row["profile"], "editorial fast path")
        self.assertEqual(timing.summarize(run, [jobs[0] | {"name": "CI plan"}, *jobs[1:]], patch_status), row)
        self.assertEqual(row["time_to_ci_and_patch_green_seconds"], 780)
        self.assertEqual(row["time_to_coverage_gate_seconds"], 680)
        self.assertEqual(row["longest_runner_wait_seconds"], 179)
        self.assertEqual(row["runner_seconds"], 80)
        self.assertIsNone(timing.summarize(run, jobs, None)["time_to_ci_and_patch_green_seconds"])
        report = timing.report([row, row | {"attempt": 2, "workflow_seconds": 5000}], 30)
        self.assertIn("| editorial fast path | 2 | 2 | 0 | 1 |", report)
        self.assertIn("12m 00s / 12m 00s (n=1)", report)


    def test_macos_history_counts_unassigned_jobs_and_deduplicates_reused_jobs(self):
        queued = {
            "id": 10, "run_attempt": 1, "name": "test-macos (full)", "labels": ["macos-latest"],
            "runner_id": 0, "runner_name": "", "status": "completed", "conclusion": "cancelled",
            "created_at": "2026-07-12T10:00:00Z", "completed_at": "2026-07-12T10:20:00Z",
            "steps": [],
        }
        run = queued | {
            "id": 11, "run_attempt": 2, "runner_id": 42, "conclusion": "success",
            "created_at": "2026-07-12T10:21:00Z", "started_at": "2026-07-12T10:22:00Z",
            "completed_at": "2026-07-12T10:30:00Z",
            "steps": [
                {"name": "Set up job", "started_at": "2026-07-12T10:22:01Z"},
                {"name": "Qualify Full on macOS", "started_at": "2026-07-12T10:22:30Z",
                 "completed_at": "2026-07-12T10:27:30Z"},
            ],
        }
        reused = run | {"id": 12, "run_attempt": 3, "created_at": "2026-07-12T10:31:00Z"}
        with patch.object(timing.ci_actions, "check_run_annotations", return_value=[runner_error()]):
            rows = timing.macos_attempts("victornife/jul", [queued, run, reused])
        self.assertEqual(len(rows), 2)
        self.assertEqual(rows[0]["allocation"], "runner not acquired")
        self.assertEqual(rows[0]["queue_seconds"], 1200)
        self.assertEqual(rows[1]["queue_seconds"], 60)
        self.assertEqual(rows[1]["execution_seconds"], 480)
        self.assertEqual(rows[1]["suites"], {"Qualify Full on macOS": 300})


def runner_error():
    return {"annotation_level": "failure", "message": retry.ci_actions.RUNNER_NOT_ACQUIRED}


class NativeRetryTest(unittest.TestCase):
    def setUp(self):
        self.run = {
            "id": 20, "head_sha": "tested", "head_branch": "main", "event": "push",
            "head_repository": {"id": 12}, "path": retry.CI_PATH, "run_attempt": 1,
            "status": "completed", "conclusion": "failure",
        }
        self.job = {
            "id": 11, "run_attempt": 1, "name": "test-macos (full)", "labels": ["macos-latest"],
            "status": "completed", "conclusion": "cancelled", "steps": [],
            "runner_id": 0, "runner_name": "",
        }

    def test_excludes_superseded_runs_forks_and_started_tests(self):
        with patch.object(retry.ci_actions, "request", return_value={"commit": {"sha": "tested"}}):
            self.assertTrue(retry.eligible_run("victornife/jul", 12, "main", self.run))
            for override in [
                {"run_attempt": 2}, {"conclusion": "cancelled"}, {"head_sha": "old"},
                {"head_repository": {"id": 999}}, {"status": "queued"},
            ]:
                self.assertFalse(retry.eligible_run("victornife/jul", 12, "main", self.run | override))

        with patch.object(retry.ci_actions, "check_run_annotations", return_value=[runner_error()]):
            self.assertEqual(retry.retry_endpoint("victornife/jul", self.run, [self.job]),
                             "/actions/jobs/11/rerun")
            for override in [
                {"conclusion": "timed_out"}, {"runner_id": 9}, {"steps": [{"name": "Set up job"}]},
                {"labels": ["ubuntu-slim"]}, {"name": "test-macos (lean)"}, {"run_attempt": 2},
            ]:
                self.assertIsNone(retry.retry_endpoint("victornife/jul", self.run, [self.job | override]))
        with patch.object(retry.ci_actions, "check_run_annotations", return_value=[
            {"annotation_level": "failure", "message": "Canceling since a higher priority waiting request exists"},
        ]):
            self.assertIsNone(retry.retry_endpoint("victornife/jul", self.run, [self.job]))

    def test_retries_both_release_lanes_only_if_no_assertion_failures_would_restart(self):
        release = self.run | {"path": retry.RELEASE_PATH, "event": "workflow_dispatch"}
        jobs = [
            self.job | {"id": 11, "name": "Download and upgrade (darwin/amd64)", "labels": ["macos-15-intel"]},
            self.job | {"id": 12, "name": "Download and upgrade (darwin/arm64)", "labels": ["macos-15"]},
        ]
        self.assertTrue(retry.eligible_run("victornife/jul", 12, "main", release))
        self.assertFalse(retry.eligible_run("victornife/jul", 12, "main", release | {"head_branch": "test"}))
        with patch.object(retry.ci_actions, "check_run_annotations", return_value=[runner_error()]):
            self.assertEqual(retry.retry_endpoint("victornife/jul", release, jobs),
                             "/actions/runs/20/rerun-failed-jobs")
            jobs.append(self.job | {"id": 13, "name": "Download and upgrade (linux/amd64)",
                                    "labels": ["ubuntu-latest"], "conclusion": "failure"})
            self.assertIsNone(retry.retry_endpoint("victornife/jul", release, jobs))

    def test_only_read_requests_retry_transient_http_errors(self):
        def error():
            return HTTPError("https://api.github.com/", 502, "Bad Gateway", None, None)

        api = retry.ci_actions
        reply = MagicMock()
        reply.__enter__.return_value.read.return_value = b'{"ok": true}'
        with patch.object(api, "urlopen", side_effect=[error(), reply]) as urlopen, patch.object(api, "sleep"):
            self.assertEqual(api.request("victornife/jul", "/actions/jobs/11"), {"ok": True})
            self.assertEqual(urlopen.call_count, 2)
        with patch.object(api, "urlopen", side_effect=error()) as urlopen, patch.object(api, "sleep"):
            with self.assertRaises(HTTPError):
                api.request("victornife/jul", "/actions/jobs/11/rerun", method="POST")
            urlopen.assert_called_once()

    def test_requires_the_open_pull_requests_exact_head_and_base(self):
        run = self.run | {"event": "pull_request", "pull_requests": [{"number": 7, "base": {"sha": "base"}}]}
        pr = {"state": "open", "base": {"ref": "main", "sha": "base", "repo": {"id": 12}},
              "head": {"sha": "tested", "repo": {"id": 12}}}
        with patch.object(retry.ci_actions, "request", return_value=pr):
            self.assertTrue(retry.eligible_run("victornife/jul", 12, "main", run))
            pr["base"]["sha"] = "newer"
            self.assertFalse(retry.eligible_run("victornife/jul", 12, "main", run))


if __name__ == "__main__":
    unittest.main()
