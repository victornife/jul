"""Exercise the published release verification recipes with an isolated fake verifier."""

import io
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
QUALIFICATION_TAG = "v9.8.7-rc.1"
QUALIFICATION_COMMIT = "a" * 40


RECIPE_MODES = (
    "ok", "ok_zero_config", "old_gh", "old_gh_missing_flags",
    "missing_tag", "invalid_tag", "missing_source", "invalid_source",
    "archive_tampered", "sibling_renamed", "split_statement", "split_subject",
    "unsafe_traversal", "unsafe_spaced_traversal", "unsafe_symlink",
    "sbom_fail", "wrong_arch", "wrong_profile", "bad_config",
)
PRE_EXEC_MODES = {
    "missing_tag", "invalid_tag", "missing_source", "invalid_source",
    "old_gh", "old_gh_missing_flags", "archive_tampered", "sibling_renamed",
    "split_statement", "split_subject", "unsafe_traversal",
    "unsafe_spaced_traversal", "unsafe_symlink", "sbom_fail",
}

RECIPE_MOCK_GH = r'''
import hashlib, json, os, pathlib, sys
args = sys.argv[1:]
mode = os.environ["RECIPE_MODE"]
if args == ["attestation", "verify", "--help"]:
    if mode == "old_gh":
        print('unknown command "attestation" for "gh"', file=sys.stderr)
        sys.exit(1)
    if mode == "old_gh_missing_flags":
        print("FLAGS: --signer-workflow --deny-self-hosted-runners --format")
        sys.exit(0)
    print("FLAGS: --signer-workflow --source-ref --source-digest --deny-self-hosted-runners --format")
    sys.exit(0)
assert args[:2] == ["attestation", "verify"], args
subject = pathlib.Path(args[2])
predicate = args[args.index("--predicate-type") + 1]
expected_tail = [
    "--repo", "victornife/jul",
    "--signer-workflow", "victornife/jul/.github/workflows/release.yml",
    "--source-ref", "refs/tags/v2.5.0",
    "--source-digest", "b" * 40,
    "--deny-self-hosted-runners",
    "--predicate-type", predicate,
] + (["--format", "json"] if "--format" in args else [])
assert args[3:] == expected_tail, f"unexpected gh args: {args[3:]}"
digest = hashlib.sha256(subject.read_bytes()).hexdigest()
if "--format" in args:
    if mode == "archive_tampered":
        print("Error: HTTP 404: Not Found", file=sys.stderr)
        sys.exit(1)
    if mode == "split_statement":
        print(json.dumps([
            {"verificationResult": {"statement": {
                "predicateType": "https://slsa.dev/provenance/v1",
                "subject": [{"name": subject.name, "digest": {"sha256": "0" * 64}}]}}},
            {"verificationResult": {"statement": {
                "predicateType": "https://slsa.dev/provenance/v1",
                "subject": [{"name": "other.tar.gz", "digest": {"sha256": digest}}]}}},
        ]))
        sys.exit(0)
    if mode == "split_subject":
        print(json.dumps([{"verificationResult": {"statement": {
            "predicateType": "https://slsa.dev/provenance/v1",
            "subject": [
                {"name": subject.name, "digest": {"sha256": "0" * 64}},
                {"name": "other.tar.gz", "digest": {"sha256": digest}},
            ]}}}]))
        sys.exit(0)
    sibling_name = "jul_v2.5.0_windows_amd64_lean.zip" if subject.suffix == ".zip" else "jul_v2.5.0_linux_amd64_lean.tar.gz"
    name = sibling_name if mode == "sibling_renamed" else subject.name
    print(json.dumps([{"verificationResult": {"statement": {
        "predicateType": "https://slsa.dev/provenance/v1",
        "subject": [{"name": name, "digest": {"sha256": digest}}]}}}]))
    sys.exit(0)
if mode == "sbom_fail" and predicate == "https://spdx.dev/Document/v2.3":
    print("Error: SBOM attestation verification failed", file=sys.stderr)
    sys.exit(1)
sys.exit(0)
'''

RECIPE_MOCK_JUL = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
mode = os.environ["RECIPE_MODE"]
pathlib.Path(os.environ["JUL_LOG"]).open("a", encoding="utf-8").write(" ".join(sys.argv[1:]) + "\n")
if sys.argv[1:] == ["version", "-json"]:
    arch = "arm64" if mode == "wrong_arch" else "amd64"
    print(json.dumps({
        "product": "Jul.IA",
        "version": "v2.5.0",
        "commit": "b" * 40,
        "os": os.environ.get("JUL_MOCK_OS", "linux"),
        "arch": arch,
        "dirty": False,
    }))
    sys.exit(0)
if sys.argv[1:] == ["capabilities", "-json"]:
    is_full = mode != "wrong_profile"
    print(json.dumps({"features": {"waf": is_full, "console": is_full}}))
    sys.exit(0)
if len(sys.argv) == 4 and sys.argv[1:3] == ["check", "-config"]:
    cfg = pathlib.Path(sys.argv[3])
    if not cfg.is_file() or cfg.read_text(encoding="utf-8").strip() == "invalid":
        print("invalid config", file=sys.stderr)
        sys.exit(1)
    print("valid")
    sys.exit(0)
sys.exit(2)
'''


def _write_tar_fixture(archive: Path, pkg_name: str, mode: str, victim: Path) -> None:
    with tarfile.open(archive, "w:gz") as pkg:
        if mode == "unsafe_traversal":
            data = b"escaped"
            member = tarfile.TarInfo("../escaped.txt")
            member.size = len(data)
            pkg.addfile(member, io.BytesIO(data))
            return
        if mode == "unsafe_spaced_traversal":
            data = b"escaped"
            member = tarfile.TarInfo("outside_pkg/escaped.txt")
            member.size = len(data)
            pkg.addfile(member, io.BytesIO(data))
            return
        if mode == "unsafe_symlink":
            member = tarfile.TarInfo(f"{pkg_name}/jul")
            member.type = tarfile.SYMTYPE
            member.linkname = str(victim)
            pkg.addfile(member)
            return
        data = RECIPE_MOCK_JUL.encode()
        member = tarfile.TarInfo(f"{pkg_name}/jul")
        member.size = len(data)
        member.mode = 0o755
        pkg.addfile(member, io.BytesIO(data))


def _write_zip_fixture(archive: Path, pkg_name: str, mode: str, ps_recipe: str) -> str:
    with zipfile.ZipFile(archive, "w") as pkg:
        if mode == "unsafe_traversal":
            pkg.writestr("../escaped.txt", "escaped")
            return ps_recipe
        if mode == "unsafe_spaced_traversal":
            pkg.writestr(f"{pkg_name}/ ../ ../escaped.txt", "escaped")
            return ps_recipe
        if mode == "unsafe_symlink":
            info = zipfile.ZipInfo(f"{pkg_name}/jul.exe")
            info.external_attr = 0o120777 << 16
            pkg.writestr(info, "secret-key.pem")
            return ps_recipe
        if os.name == "nt":
            pkg.writestr(f"{pkg_name}/jul.py", RECIPE_MOCK_JUL)
            pkg.writestr(f"{pkg_name}/jul.cmd", f'@"{sys.executable}" "%~dp0jul.py" %*\r\n')
            return ps_recipe.replace("jul.exe", "jul.cmd")
        info = zipfile.ZipInfo(f"{pkg_name}/jul.exe")
        info.external_attr = 0o755 << 16
        pkg.writestr(info, f"#!{sys.executable}\n" + RECIPE_MOCK_JUL)
        return ps_recipe


def _bash_executable() -> str:
    bash = shutil.which("bash")
    if not bash:
        raise RuntimeError("bash is required for release verification recipe tests")
    return str(Path(bash).resolve())


def _discover_powershells() -> list[str]:
    found: list[str] = []
    candidates = ("pwsh", "powershell.exe") if os.name == "nt" else ("pwsh",)
    for name in candidates:
        resolved = shutil.which(name)
        if resolved and resolved not in found:
            found.append(resolved)
    return found


def _recipe_tag(mode: str) -> str:
    if mode == "missing_tag":
        return ""
    if mode == "invalid_tag":
        return "v2.5.0/other"
    return "v2.5.0"


def _recipe_source(mode: str) -> str:
    if mode == "missing_source":
        return ""
    if mode == "invalid_source":
        return "b" * 39
    return "b" * 40


class RunbookTests(unittest.TestCase):
    def _assert_recipe_outcome(self, mode: str, res: subprocess.CompletedProcess[str],
                               root: Path, expected_archive: str) -> None:
        leftover_dirs = list((root / "tmp").iterdir())
        jul_log = root / "jul-invocations.log"
        invocations = jul_log.read_text(encoding="utf-8").splitlines() if jul_log.exists() else []
        if mode == "ok":
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn(f"Verified {expected_archive}", res.stdout)
            self.assertEqual(invocations, ["version -json", "capabilities -json", "check -config ./rel-server.toml"])
            self.assertEqual(len(leftover_dirs), 1)
            return
        if mode == "ok_zero_config":
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertEqual(invocations, ["version -json", "capabilities -json"])
            self.assertEqual(len(leftover_dirs), 1)
            return
        self.assertNotEqual(res.returncode, 0, res.stdout)
        self.assertEqual(leftover_dirs, [])
        self.assertFalse((root / "escaped.txt").exists())
        self.assertNotIn("Verified ", res.stdout)
        if mode in PRE_EXEC_MODES:
            self.assertEqual(invocations, [], "unverified or unsafe binary was executed")
        if mode in ("old_gh", "old_gh_missing_flags"):
            self.assertIn("https://github.com/cli/cli#installation", res.stderr + res.stdout)
        if mode in ("missing_tag", "invalid_tag"):
            self.assertIn("version tag from the release record", res.stderr + res.stdout)
        if mode in ("missing_source", "invalid_source"):
            self.assertIn("40-character source commit", res.stderr + res.stdout)

    def _run_bash_recipe_mode(self, bash_recipe: str, mode: str) -> None:
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            tool_dir = root / "bin"
            tool_dir.mkdir()
            gh = tool_dir / "gh"
            gh.write_text(f"#!{sys.executable}\n" + RECIPE_MOCK_GH, encoding="utf-8")
            gh.chmod(0o755)

            victim = root / "secret-key.pem"
            victim.write_text("secret\n", encoding="utf-8")
            victim.chmod(0o600)

            pkg_name = "jul_v2.5.0_linux_amd64_full"
            _write_tar_fixture(root / f"{pkg_name}.tar.gz", pkg_name, mode, victim)
            (root / "rel-server.toml").write_text("invalid\n" if mode == "bad_config" else "valid\n", encoding="utf-8")
            cfg_value = "" if mode == "ok_zero_config" else "./rel-server.toml"
            script = bash_recipe.replace("config='/etc/jul/server.toml'", f"config='{cfg_value}'")
            wrapped = (
                "trap 'printf CALLER_TRAP_OK' EXIT\n"
                "before_opts=\"$-\"\n"
                "set +e\n"
                f"{script}\n"
                "recipe_rc=$?\n"
                "test \"$before_opts\" = \"$-\"\n"
                "exit \"$recipe_rc\"\n"
            )

            jul_log = root / "jul-invocations.log"
            tmp_home = root / "tmp"
            tmp_home.mkdir()
            res = subprocess.run(
                [_bash_executable(), "-c", wrapped],
                cwd=root,
                env={
                    **os.environ,
                    "PATH": f"{tool_dir}{os.pathsep}{os.environ['PATH']}",
                    "RECIPE_MODE": mode,
                    "JUL_RELEASE_TAG": _recipe_tag(mode),
                    "JUL_RELEASE_SOURCE": _recipe_source(mode),
                    "JUL_LOG": str(jul_log),
                    "TMPDIR": str(tmp_home),
                    "PYTHONWARNINGS": "error",
                },
                capture_output=True,
                text=True,
            )
            self.assertIn("CALLER_TRAP_OK", res.stdout)
            self.assertEqual(victim.stat().st_mode & 0o777, 0o600)
            self._assert_recipe_outcome(mode, res, root, f"{pkg_name}.tar.gz")

    def _run_powershell_recipe_mode(self, pwsh: str, ps_recipe: str, mode: str) -> None:
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            tool_dir = root / "bin"
            tool_dir.mkdir()
            if os.name == "nt":
                (tool_dir / "gh.py").write_text(RECIPE_MOCK_GH, encoding="utf-8")
                (tool_dir / "gh.cmd").write_text(f'@"{sys.executable}" "%~dp0gh.py" %*\r\n', encoding="utf-8")
            else:
                gh = tool_dir / "gh"
                gh.write_text(f"#!{sys.executable}\n" + RECIPE_MOCK_GH, encoding="utf-8")
                gh.chmod(0o755)

            pkg_name = "jul_v2.5.0_windows_amd64_full"
            ps_body = _write_zip_fixture(root / f"{pkg_name}.zip", pkg_name, mode, ps_recipe)
            (root / "rel-server.toml").write_text("invalid\n" if mode == "bad_config" else "valid\n", encoding="utf-8")
            cfg_val = "" if mode == "ok_zero_config" else "./rel-server.toml"
            ps_file = root / "verify.ps1"
            ps_file.write_text(ps_body.replace("C:\\ProgramData\\Jul\\server.toml", cfg_val), encoding="utf-8")

            jul_log = root / "jul-invocations.log"
            tmp_home = root / "tmp"
            tmp_home.mkdir()
            res = subprocess.run(
                [pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", str(ps_file)],
                cwd=root,
                env={
                    **os.environ,
                    "PATH": f"{tool_dir}{os.pathsep}{os.environ['PATH']}",
                    "RECIPE_MODE": mode,
                    "JUL_RELEASE_TAG": _recipe_tag(mode),
                    "JUL_RELEASE_SOURCE": _recipe_source(mode),
                    "JUL_MOCK_OS": "windows",
                    "JUL_LOG": str(jul_log),
                    "TMPDIR": str(tmp_home),
                    "TEMP": str(tmp_home),
                    "TMP": str(tmp_home),
                },
                capture_output=True,
                text=True,
            )
            self._assert_recipe_outcome(mode, res, root, f"{pkg_name}.zip")

    def test_negative_checks_distinguish_rejection_from_verifier_errors(self):
        docs = (ROOT / "docs/release.md").read_text(encoding="utf-8")
        script = docs.split("For a reproducible Linux negative check", 1)[1].split("```bash\n", 1)[1].split("\n```", 1)[0]
        mock_gh = r'''
import hashlib, json, os, pathlib, sys
args = sys.argv[1:]
tag = os.environ["tag"]
requested = f"jul_{tag}_linux_amd64_lean.tar.gz"
sibling = f"jul_{tag}_linux_amd64_full.tar.gz"
mode = os.environ["MOCK_MODE"]
if args[:2] == ["release", "download"]:
    pathlib.Path(requested).write_bytes(b"lean")
    pathlib.Path(sibling).write_bytes(b"full")
    sys.exit(0)
path = pathlib.Path(args[2])
digest = hashlib.sha256(path.read_bytes()).hexdigest()
if path.parent.name == "changed":
    if mode == "changed_accept":
        print("[]")
        sys.exit(0)
    if mode == "changed_network":
        print("Error: HTTP 503: Service Unavailable", file=sys.stderr)
    elif mode == "wrong_404":
        print("Error: HTTP 404: Not Found (https://api.github.com/other)", file=sys.stderr)
    else:
        print(f"Error: HTTP 404: Not Found (https://api.github.com/repos/victornife/jul/attestations/sha256:{digest}?x)", file=sys.stderr)
    sys.exit(1)
if path.parent.name == "sibling":
    if mode == "sibling_network":
        print("Error: network unavailable", file=sys.stderr)
        sys.exit(1)
    if mode == "sibling_json":
        print("not json")
        sys.exit(0)
    name = requested if mode == "sibling_wrong_name" else sibling
else:
    if mode == "control_network" and pathlib.Path("changed.err").exists():
        print("Error: network unavailable", file=sys.stderr)
        sys.exit(1)
    name = path.name
print(json.dumps([{"verificationResult": {"statement": {
    "predicateType": "https://slsa.dev/provenance/v1",
    "subject": [{"name": name, "digest": {"sha256": digest}}]}}}]))
'''
        for mode in ("ok", "changed_accept", "changed_network", "wrong_404", "control_network",
                     "sibling_network", "sibling_json", "sibling_wrong_name"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                tool_dir = root / "bin"
                tool_dir.mkdir()
                gh = tool_dir / "gh"
                gh.write_text(f"#!{sys.executable}\n" + mock_gh)
                gh.chmod(0o755)
                result = subprocess.run([_bash_executable(), "-c", script], cwd=root,
                                        env={**os.environ, "PATH": f"{tool_dir}{os.pathsep}{os.environ['PATH']}",
                                             "tag": QUALIFICATION_TAG, "commit": QUALIFICATION_COMMIT, "MOCK_MODE": mode},
                                        capture_output=True, text=True)
                if mode == "ok":
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn("PASS: changed digest", result.stdout)
                    self.assertIn("PASS: verified sibling", result.stdout)
                else:
                    self.assertNotEqual(result.returncode, 0, result.stdout)
                    self.assertNotIn("PASS: verified sibling", result.stdout)
                    if mode.startswith("changed") or mode in ("wrong_404", "control_network"):
                        self.assertNotIn("PASS: changed digest", result.stdout)

    def test_operator_recipes_enforce_prerequisites_and_four_steps(self):
        docs = (ROOT / "docs/release.md").read_text(encoding="utf-8")
        section = docs.split("## Verifying a download", 1)[1].split("### First RC qualification handoff", 1)[0]
        prereq_pos = section.index("### Prerequisites")
        bash_pos = section.index("### Linux and macOS (Bash")
        ps_pos = section.index("### Windows (PowerShell")
        self.assertLess(prereq_pos, bash_pos)
        self.assertLess(bash_pos, ps_pos)

        bash_recipe = section.split("```bash\n", 2)[2].split("\n```", 1)[0]
        ps_recipe = section.split("```powershell\n", 2)[2].split("\n```", 1)[0]
        for recipe in (bash_recipe, ps_recipe):
            self.assertIn("JUL_RELEASE_TAG", recipe)
            self.assertIn("40-character source commit", recipe)
            self.assertIn("attestation verify --help", recipe)
            self.assertIn("check -config", recipe)
        # Neither recipe changes the caller's working directory or clobbers PowerShell's $PROFILE.
        self.assertNotIn("\ncd ", bash_recipe)
        self.assertNotIn("Set-Location", ps_recipe)
        self.assertNotIn("$profile", ps_recipe.lower().replace("$buildprofile", ""))

        if os.name != "nt":
            for mode in RECIPE_MODES:
                with self.subTest(runner="bash", mode=mode):
                    self._run_bash_recipe_mode(bash_recipe, mode)

        for pwsh in _discover_powershells():
            for mode in RECIPE_MODES:
                with self.subTest(runner=Path(pwsh).name, mode=mode):
                    self._run_powershell_recipe_mode(pwsh, ps_recipe, mode)
