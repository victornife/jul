#!/usr/bin/env python3
"""Check that the CI planner, required result, and timing samples fail safely."""

import importlib.util
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import yaml


ROOT = Path(__file__).resolve().parents[1]


def script(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


policy = script("ci-policy")
timing = script("ci-timing")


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
                     patch.object(policy.subprocess, "check_output", return_value=json.dumps(protected)):
                    self.assertEqual(policy.plan()[:2], selection)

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


    def test_native_macos_accounts_for_both_profiles_independently(self):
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
        ])

        for suite in ("lean", "askjul"):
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


if __name__ == "__main__":
    unittest.main()
