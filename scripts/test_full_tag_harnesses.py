#!/usr/bin/env python3
"""Exercise actual shell harness failure propagation and profile consumers."""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
FAKE_GO = '''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
args=sys.argv[1:]
path=Path(os.environ["JUL_HARNESS_CALLS"])
previous=[json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
with path.open("a") as stream: stream.write(json.dumps(args)+"\\n")
mode=os.environ["JUL_HARNESS_MODE"]
if args[0]=="list":
 if mode=="package-error": print("synthetic package listing failure",file=sys.stderr);sys.exit(42)
 print("jul/internal/synthetic")
elif "-list" in args:
 if mode=="target-error": print("synthetic target compilation failure",file=sys.stderr);sys.exit(43)
 if mode!="no-targets": print("FuzzSynthetic")
 print("ok jul/internal/synthetic")
elif "-fuzz" in args:
 number=1+sum("-fuzz" in call for call in previous)
 if mode=="persistent-error" or (mode=="retry-once" and number==1): sys.exit(1)
'''


class HarnessContracts(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="jul-harness-tests-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name)
        self.bin = self.base / "bin"
        self.bin.mkdir()
        go = self.bin / "go"
        go.write_text(FAKE_GO)
        go.chmod(0o755)
        self.calls = self.base / "calls.jsonl"
        self.tags = re.search(r"^FULL_TAGS\s*:=\s*(.+)$", (ROOT / "Makefile").read_text(), re.M)[1]

    def invoke(self, script, mode="success", args=(), override=None):
        env = dict(os.environ, PATH=str(self.bin)+":"+os.environ["PATH"],
                   JUL_HARNESS_CALLS=str(self.calls), JUL_HARNESS_MODE=mode,
                   FUZZTIME="1ms", BENCHTIME="1x")
        env.pop("BENCH_TAGS", None)
        env.pop("FUZZ_TAGS", None)
        if override is not None:
            env["BENCH_TAGS" if script == "bench.sh" else "FUZZ_TAGS"] = override
        result = subprocess.run(["bash", str(ROOT / "scripts" / script), *args],
                                env=env, text=True, capture_output=True, timeout=10)
        calls = [json.loads(line) for line in self.calls.read_text().splitlines()]
        return result, calls

    def test_module_package_listing_failure_fails_before_fuzz(self):
        result, calls = self.invoke("fuzz.sh", "package-error")
        self.assertEqual(result.returncode, 42, result.stdout+result.stderr)
        self.assertIn("synthetic package listing failure", result.stderr)
        self.assertEqual(len(calls), 1)

    def test_explicit_package_target_listing_failure_fails(self):
        result, calls = self.invoke("fuzz.sh", "target-error", ("./synthetic",))
        self.assertEqual(result.returncode, 43, result.stdout+result.stderr)
        self.assertIn("synthetic target compilation failure", result.stderr)
        self.assertEqual(len(calls), 1)

    def test_successful_package_without_targets_is_allowed(self):
        result, calls = self.invoke("fuzz.sh", "no-targets")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(any("-fuzz" in call for call in calls))

    def test_bounded_retry_recovers_without_changing_profile(self):
        result, calls = self.invoke("fuzz.sh", "retry-once")
        self.assertEqual(result.returncode, 0, result.stdout+result.stderr)
        attempts = [call for call in calls if "-fuzz" in call]
        self.assertEqual(len(attempts), 2)
        self.assertEqual(attempts[0], attempts[1])
        self.assertEqual(attempts[0][attempts[0].index("-tags")+1], self.tags)
        self.assertEqual(attempts[0][attempts[0].index("-fuzztime")+1], "1ms")

    def test_two_fuzz_failures_fail_the_harness(self):
        result, calls = self.invoke("fuzz.sh", "persistent-error")
        self.assertEqual(result.returncode, 1, result.stdout+result.stderr)
        self.assertEqual(sum("-fuzz" in call for call in calls), 2)

    def test_benchmark_default_executes_complete_profile(self):
        result, calls = self.invoke("bench.sh", args=("./internal/waf",))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][calls[0].index("-tags")+1], self.tags)
        self.assertEqual(calls[0][-1], "./internal/waf")

    def test_explicit_profile_overrides_are_preserved(self):
        for script in ("bench.sh", "fuzz.sh"):
            with self.subTest(script=script):
                self.calls.unlink(missing_ok=True)
                result, calls = self.invoke(script, override="grpc")
                self.assertEqual(result.returncode, 0, result.stdout+result.stderr)
                self.assertTrue(calls)
                for call in calls:
                    self.assertEqual(call[call.index("-tags")+1], "grpc")

    def test_guard_rejects_each_real_consumer_drift(self):
        clone = self.base / "clone"
        for path in ("Makefile", ".github/workflows/ci.yml", "scripts/bench.sh",
                     "scripts/fuzz.sh", "scripts/check-full-tags-sync.py"):
            target = clone / path
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / path, target)
        def check():
            return subprocess.run([sys.executable, str(clone / "scripts/check-full-tags-sync.py")],
                                  text=True, capture_output=True, timeout=10)
        self.assertEqual(check().returncode, 0)
        for name in ("bench.sh", "fuzz.sh"):
            target = clone / "scripts" / name
            source = target.read_text()
            for changed in (source.replace(" kubernetes waf\"", " kubernetes\""),
                            re.sub(r'^DEFAULT_TAGS=.*$', '', source, flags=re.M)):
                target.write_text(changed)
                result = check()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(name, result.stderr)
            target.write_text(source)


class CIShardContracts(unittest.TestCase):
    def invoke(self, suite, index, packages, count=3):
        return subprocess.run(
            [sys.executable, str(ROOT / "scripts/ci-go-shard.py"), suite, str(index), str(count)],
            input=packages, text=True, capture_output=True, timeout=10,
        )

    def test_every_package_is_assigned_once_in_both_suites(self):
        names = [
            "jul/internal/app", "jul/internal/plugins", "jul/internal/waf",
            "jul/internal/server", "jul/internal/config", "jul/internal/lifecycle",
            "jul/new/package",
        ]
        for suite, count in (("race", 3), ("fuzz", 2)):
            with self.subTest(suite=suite):
                packages = "\n".join(json.dumps({"ImportPath": name, "Dir": str(ROOT)}) for name in names)
                results = [self.invoke(suite, index, packages, count) for index in range(1, count + 1)]
                for result in results:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertTrue(result.stdout.splitlines())
                self.assertCountEqual([name for result in results for name in result.stdout.splitlines()], names)
                if suite == "race":
                    slow = names[:3]
                    self.assertEqual([sum(name in result.stdout.splitlines() for name in slow)
                                      for result in results], [1, 1, 1])

    def test_fuzz_shards_balance_targets_across_internal_and_external_files(self):
        with tempfile.TemporaryDirectory(prefix="jul fuzz packages ") as directory:
            packages = []
            weights = {"jul/a": 8, "jul/b": 6, "jul/c": 3, "jul/d": 1, "jul/no-tests": 0}
            for number, (name, weight) in enumerate(weights.items()):
                source = f"package{number}_test.go"
                Path(directory, source).write_text(
                    "".join(f"func FuzzTarget{i}(f *testing.F) {{}}\n" for i in range(weight))
                )
                key = "TestGoFiles" if number % 2 == 0 else "XTestGoFiles"
                packages.append(json.dumps({"ImportPath": name, "Dir": directory, key: [source]}))
            result = [self.invoke("fuzz", index, "\n".join(packages), 2) for index in (1, 2)]
            for shard in result:
                self.assertEqual(shard.returncode, 0, shard.stderr)
            totals = [sum(weights[name] for name in shard.stdout.splitlines()) for shard in result]
            self.assertEqual(totals, [9, 9])

    def test_invalid_discovery_does_not_produce_a_passing_empty_shard(self):
        repeated = json.dumps({"ImportPath": "jul/a", "Dir": str(ROOT)})
        for index, packages in ((0, repeated), (1, ""), (1, repeated + "\n" + repeated), (1, "{")):
            with self.subTest(index=index, packages=packages):
                result = self.invoke("fuzz", index, packages)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(result.stdout, "")


class SharedGoContracts(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="jul-shared-go-")
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name)
        self.git("init", "--quiet")
        self.git("config", "user.name", "CI fixture")
        self.git("config", "user.email", "ci@example.invalid")
        self.source = self.repo / "main.go"
        self.source.write_text("package jul\n")
        self.git("add", "main.go")
        self.git("commit", "--quiet", "-m", "head")
        self.git("commit", "--quiet", "--allow-empty", "-m", "equivalent merge tree")
        self.same = self.git("rev-parse", "HEAD").strip()
        self.source.write_text("package other\n")
        self.git("commit", "--quiet", "-am", "base introduces a change")
        self.changed = self.git("rev-parse", "HEAD").strip()
        self.git("checkout", "--quiet", "HEAD~2")

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.repo, text=True, timeout=10)

    def invoke(self, sha, event="pull_request", base="main"):
        output = self.repo / "output"
        output.unlink(missing_ok=True)
        result = subprocess.run(
            ["bash", str(ROOT / "scripts/ci-shared-go-tests.sh")],
            cwd=self.repo, text=True, capture_output=True, timeout=10,
            env=dict(os.environ, GITHUB_EVENT_NAME=event, GITHUB_BASE_REF=base,
                     GITHUB_SHA=sha, GITHUB_OUTPUT=str(output)),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        return output.read_text().strip()

    def test_equivalent_tree_can_reuse_go_checks(self):
        for base in ("main", "feat/diagnose-http3", "feat/diagnose-waf-verification"):
            with self.subTest(base=base):
                self.assertEqual(self.invoke(self.same, base=base), "reuse=true")

    def test_unproven_or_standalone_tree_keeps_its_checks(self):
        self.assertEqual(self.invoke(self.changed), "reuse=false")
        self.assertEqual(self.invoke("a" * 40), "reuse=false")
        self.assertEqual(self.invoke(self.same, event="workflow_dispatch"), "reuse=false")
        self.assertEqual(self.invoke(self.same, event="push"), "reuse=false")
        self.assertEqual(self.invoke(self.same, base="feature"), "reuse=false")


if __name__ == "__main__":
    unittest.main(verbosity=2)
