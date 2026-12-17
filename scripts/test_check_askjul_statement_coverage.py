"""Regression tests for the Ask Jul statement coverage gate."""
import importlib.util
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("check-askjul-statement-coverage.py")
spec = importlib.util.spec_from_file_location("askjul_statement_coverage", SCRIPT)
gate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gate)


class CoverageGateTests(unittest.TestCase):
    def test_duplicates_merge_hits_and_preserve_uncovered_blocks(self):
        profile = """mode: set
jul/internal/askjul/a.go:1.1,2.1 9 0
jul/internal/askjul/a.go:1.1,2.1 9 1
jul/internal/askjul/a.go:3.1,4.1 1 0
jul/internal/askjul/a.go:5.1,5.1 0 0
jul/internal/other/a.go:1.1,2.1 100 0
"""
        self.assertEqual(gate.score(profile), (9, 10))
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "coverage.out"
            path.write_text(profile)
            self.assertEqual(subprocess.run([sys.executable, SCRIPT, path], check=False).returncode, 0)
            path.write_text(profile.replace(" 9 ", " 8 "))
            self.assertEqual(subprocess.run([sys.executable, SCRIPT, path], check=False).returncode, 1)
            path.write_text("mode: count\njul/internal/askjul/a.go:1.1,2.1 8999 1\n"
                            "jul/internal/askjul/a.go:3.1,4.1 1001 0\n")
            self.assertEqual(subprocess.run([sys.executable, SCRIPT, path], check=False).returncode, 1)

    def test_empty_and_conflicting_profiles_fail(self):
        for profile in (
            "mode: set\njul/internal/other/a.go:1.1,2.1 1 1\n",
            "mode: set\njul/internal/askjul/a.go:1.1,2.1 1 0\njul/internal/askjul/a.go:1.1,2.1 2 1\n",
            "invalid\njul/internal/askjul/a.go:1.1,2.1 1 1\n",
        ):
            with self.subTest(profile=profile), self.assertRaises(ValueError):
                gate.score(profile)


if __name__ == "__main__":
    unittest.main()
