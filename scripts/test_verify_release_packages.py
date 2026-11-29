#!/usr/bin/env python3
"""Deterministic control-flow tests; gh verification is mocked, not cryptographic evidence."""

import hashlib
import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

import yaml

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("release_verifier", ROOT / "scripts/verify-release-packages.py")
verifier = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verifier)

TAG = "v9.8.7-rc.1"
COMMIT = "a" * 40


class VerificationTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.events = []
        self.statements = {}
        self.failure = None

    def fixture(self, os_name="linux", profile="lean", contents=b"fixture"):
        name = f"jul_{TAG}_{os_name}_amd64_{profile}"
        archive = self.root / (name + (".zip" if os_name == "windows" else ".tar.gz"))
        files = {"jul.exe" if os_name == "windows" else "jul": contents,
                 "README.md": b"readme", "SECURITY.md": b"security",
                 "server.toml": b"config", "jul.spdx.json": b'{"spdxVersion":"SPDX-2.3"}',
                 "LICENSE": b"license"}
        if os_name == "windows":
            with zipfile.ZipFile(archive, "w") as package:
                for path, data in files.items():
                    package.writestr(f"{name}/{path}", data)
        else:
            with tarfile.open(archive, "w:gz") as package:
                for path, data in files.items():
                    member = tarfile.TarInfo(f"{name}/{path}")
                    member.size = len(data)
                    package.addfile(member, io.BytesIO(data))
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        self.statements[digest] = name + (".zip" if os_name == "windows" else ".tar.gz")
        self.checksums(archive)
        return archive

    def checksums(self, archive):
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        Path(str(archive) + ".sha256").write_text(digest)
        (self.root / "SHA256SUMS").write_text(f"{digest}  {archive.name}\n")

    def test_windows_key_root_uses_protected_user_profile_directory(self):
        user_profile = self.root / "UserProfile"
        user_profile.mkdir()
        with patch.object(verifier, "command") as provision:
            key_root = verifier.create_windows_key_root(user_profile)
        self.assertEqual(key_root.parent, user_profile)
        self.assertNotEqual(key_root.parent, self.root)
        provision.assert_called_once()
        args = provision.call_args.args
        self.assertEqual(args[:4], ("powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive"))
        self.assertEqual(Path(args[args.index("-File") + 1]),
                         ROOT / "deploy/windows/new-secure-data-dir.ps1")
        self.assertEqual(Path(args[-1]), key_root)

    def test_windows_key_root_cleans_up_failed_provisioning(self):
        user_profile = self.root / "UserProfile"
        user_profile.mkdir()

        def partial_provision(*args, **kwargs):
            Path(args[-1]).mkdir()
            raise RuntimeError("ACL provisioning failed")

        with patch.object(verifier, "command", side_effect=partial_provision):
            with self.assertRaisesRegex(RuntimeError, "ACL provisioning failed"):
                verifier.create_windows_key_root(user_profile)
        self.assertEqual(list(user_profile.iterdir()), [])

    def fake_command(self, *args, **kwargs):
        self.events.append(args)
        if args[0] == "gh":
            self.assertEqual(list(args[4:]), [
                "--repo", verifier.REPOSITORY, "--signer-workflow", verifier.WORKFLOW,
                "--source-ref", f"refs/tags/{TAG}", "--source-digest", COMMIT,
                "--deny-self-hosted-runners", "--predicate-type", args[args.index("--predicate-type") + 1],
            ] + (["--format", "json"] if "--format" in args else []))
            if self.failure:
                raise RuntimeError(self.failure)
            if "--format" in args:
                digest = hashlib.sha256(Path(args[3]).read_bytes()).hexdigest()
                name = self.statements.get(digest)
                if name is None:
                    raise RuntimeError("no valid evidence")
                return json.dumps([{"verificationResult": {"statement": {
                    "predicateType": verifier.PROVENANCE,
                    "subject": [{"name": name, "digest": {"sha256": digest}}]}}}])
            return ""
        if args[1] == "version":
            return json.dumps({"version": TAG, "commit": COMMIT, "os": self.os_name,
                               "arch": "amd64", "dirty": False})
        return json.dumps({"features": {"waf": self.profile == "full", "console": self.profile == "full"}})

    def verify(self, os_name="linux", profile="lean", **kwargs):
        self.os_name, self.profile = os_name, profile
        with patch.object(verifier, "command", side_effect=self.fake_command):
            return verifier.verify_archive(self.root, TAG, COMMIT, os_name, "amd64", profile, **kwargs)

    def test_both_formats_profiles_and_order(self):
        for os_name in ("linux", "windows"):
            for profile in ("lean", "full"):
                with self.subTest(os=os_name, profile=profile):
                    self.events.clear()
                    archive = self.fixture(os_name, profile)
                    binary, report = self.verify(os_name, profile)
                    self.assertTrue(binary.is_file())
                    self.assertEqual(report["archive_subject"], archive.name)
                    self.assertEqual(report["archive_provenance"], "passed")
                    self.assertEqual(report["binary_provenance"], "passed")
                    self.assertEqual(report["sbom"], "passed")
                    self.assertEqual([x[0] for x in self.events[:3]], ["gh", "gh", "gh"])
                    self.assertEqual(self.events[3][1], "version")

    def test_changed_and_sibling_with_replaced_checksums_stop_before_unpack(self):
        for sibling in (False, True):
            with self.subTest(sibling=sibling):
                requested = self.fixture()
                if sibling:
                    other = self.fixture(profile="full", contents=b"sibling")
                    requested.write_bytes(other.read_bytes())
                else:
                    requested.write_bytes(requested.read_bytes() + b"changed")
                self.checksums(requested)
                with patch.object(verifier, "unpack") as unpack:
                    with self.assertRaises(RuntimeError):
                        self.verify()
                    unpack.assert_not_called()
                self.assertTrue(all(event[0] == "gh" for event in self.events))

    def test_invalid_evidence_stops_before_unpack(self):
        self.fixture()
        for failure in ("missing evidence", "corrupt evidence", "wrong repository",
                        "wrong workflow", "wrong ref", "wrong source", "unsupported runner",
                        "gh unavailable"):
            with self.subTest(failure=failure), patch.object(verifier, "unpack") as unpack:
                self.failure = failure
                with self.assertRaisesRegex(RuntimeError, failure):
                    self.verify()
                unpack.assert_not_called()
        self.failure = None
        with patch.object(verifier, "command", return_value="not json"), patch.object(verifier, "unpack") as unpack:
            with self.assertRaises(json.JSONDecodeError):
                verifier.verify_archive(self.root, TAG, COMMIT, "linux", "amd64", "lean")
            unpack.assert_not_called()

    def test_name_and_digest_must_match_same_statement(self):
        archive = self.fixture()
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        statements = [{"verificationResult": {"statement": {"predicateType": verifier.PROVENANCE,
                       "subject": [{"name": archive.name, "digest": {"sha256": "0" * 64}}]}}},
                      {"verificationResult": {"statement": {"predicateType": verifier.PROVENANCE,
                       "subject": [{"name": "sibling.tar.gz", "digest": {"sha256": digest}}]}}}]
        with patch.object(verifier, "command", return_value=json.dumps(statements)), patch.object(verifier, "unpack") as unpack:
            with self.assertRaisesRegex(RuntimeError, "subject mismatch"):
                verifier.verify_archive(self.root, TAG, COMMIT, "linux", "amd64", "lean")
            unpack.assert_not_called()

    def test_binary_verification_failure_stops_execution(self):
        self.fixture()
        original = self.fake_command
        def fail_binary(*args, **kwargs):
            if args[0] == "gh" and "--format" not in args:
                raise RuntimeError("binary evidence unavailable")
            return original(*args, **kwargs)
        with patch.object(verifier, "command", side_effect=fail_binary):
            with self.assertRaisesRegex(RuntimeError, "binary evidence"):
                verifier.verify_archive(self.root, TAG, COMMIT, "linux", "amd64", "lean")
        self.assertTrue(all(event[0] == "gh" for event in self.events))

    def test_historical_v220_digest_pins_auxiliary_files(self):
        with patch.dict(globals(), TAG="v2.2.0", COMMIT=verifier.HISTORICAL_RELEASES["v2.2.0"]):
            archive = self.fixture(profile="full")
            with patch.object(verifier, "unpack") as unpack:
                with self.assertRaisesRegex(RuntimeError, "historical archive digest mismatch"):
                    self.verify(profile="full", legacy="v2.2.0")
                unpack.assert_not_called()
            self.assertNotEqual(hashlib.sha256(archive.read_bytes()).hexdigest(),
                                verifier.V220_FULL_DIGESTS[("linux", "amd64")])

    def test_legacy_is_explicit_and_pinned(self):
        self.fixture()
        for legacy in ("v2.1.0", "v2.2.0", TAG):
            with self.subTest(legacy=legacy), patch.object(verifier, "unpack") as unpack:
                with self.assertRaisesRegex(RuntimeError, "pinned historical"):
                    self.verify(legacy=legacy)
                unpack.assert_not_called()
        historical_tag = "v2.1.0"
        historical_commit = verifier.HISTORICAL_RELEASES[historical_tag]
        with patch.object(verifier, "attest") as attest, patch.object(verifier, "unpack") as unpack:
            with self.assertRaises(FileNotFoundError):
                verifier.verify_archive(self.root, historical_tag, historical_commit, "linux", "amd64", "lean")
            attest.assert_not_called()
            unpack.assert_not_called()
        with patch.dict(globals(), TAG=historical_tag, COMMIT=historical_commit):
            self.fixture()
            binary, evidence = self.verify(legacy=historical_tag)
            self.assertTrue(binary.is_file())
            self.assertEqual(evidence["archive_provenance"], "unavailable (pinned historical release)")
            self.assertIsNone(evidence["archive_subject"])
            self.assertEqual(evidence["binary_provenance"], "passed")
            self.assertNotIn("--format", self.events[-4])


class WorkflowTests(unittest.TestCase):
    def test_release_matrix_and_required_archive_attestation(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        build = workflow["jobs"]["build"]
        self.assertEqual(build["strategy"]["matrix"]["os"], ["linux", "windows", "darwin"])
        self.assertEqual(build["strategy"]["matrix"]["arch"], ["amd64", "arm64"])
        self.assertEqual(build["strategy"]["matrix"]["profile"], ["lean", "full"])
        steps = build["steps"]
        package = next(i for i, step in enumerate(steps) if step.get("id") == "pkg")
        archive = next(i for i, step in enumerate(steps) if step.get("name") == "Attest archive provenance")
        upload = next(i for i, step in enumerate(steps) if step.get("name") == "Upload build artifact")
        self.assertLess(package, archive)
        self.assertLess(archive, upload)
        self.assertEqual(steps[archive]["with"]["subject-path"], "${{ steps.pkg.outputs.archive }}")
        self.assertNotIn("continue-on-error", steps[archive])
        self.assertIn("${{ steps.pkg.outputs.archive }}", steps[upload]["with"]["path"])
        self.assertEqual(workflow["jobs"]["publish"]["needs"], "build")
        self.assertEqual(build["needs"], ["gate", "soak"])

    def test_v220_digest_pins_match_committed_evidence(self):
        record = json.loads((ROOT / "docs/audit/evidence/2026-10-12-deployment/journey-7-archives/archive-evidence.json").read_text())
        expected = {(entry["os"], entry["arch"]): entry["archive_sha256"]
                    for entry in record["profiles"] if entry["profile"] == "full"}
        self.assertEqual(verifier.V220_FULL_DIGESTS, expected)

    def test_dispatch_checks_tag_and_runs_current_verifier(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/release-package-verification.yml").read_text())
        steps = workflow["jobs"]["native-download"]["steps"]
        checkout = next(step for step in steps if step.get("uses", "").startswith("actions/checkout@"))
        self.assertNotIn("ref", checkout.get("with", {}))
        preflight = next(step["run"] for step in steps if step.get("name") == "Verify immutable source")
        self.assertIn("(-rc\\.[0-9]+)?", preflight)
        self.assertIn('refs/tags/$EXPECTED_TAG^{commit}', preflight)
        self.assertIn('"$EXPECTED_SOURCE"', preflight)
        self.assertIn('"$GITHUB_SHA"', preflight)
        with tempfile.TemporaryDirectory() as temporary:
            origin = Path(temporary) / "origin"
            checkout_dir = Path(temporary) / "checkout"
            subprocess.run(["git", "init", "-q", str(origin)], check=True)
            subprocess.run(["git", "-C", str(origin), "-c", "user.name=Test",
                            "-c", "user.email=test@example.invalid", "commit", "-q",
                            "--allow-empty", "-m", "fixture"], check=True)
            sha = subprocess.check_output(["git", "-C", str(origin), "rev-parse", "HEAD"], text=True).strip()
            for tag in ("v1.2.3", "v1.2.3-rc.1", "v1.2.3-beta.1"):
                subprocess.run(["git", "-C", str(origin), "tag", tag], check=True)
            subprocess.run(["git", "clone", "-q", "--no-tags", str(origin), str(checkout_dir)], check=True)
            for tag, source, expected in (("v1.2.3", sha, 0), ("v1.2.3-rc.1", sha, 0),
                                          ("v1.2.3-beta.1", sha, 1), ("v1.2.3", "0" * 40, 1)):
                with self.subTest(tag=tag, source=source):
                    result = subprocess.run(["bash", "-e", "-c", preflight], cwd=checkout_dir,
                                            env={**os.environ, "EXPECTED_TAG": tag,
                                                 "EXPECTED_SOURCE": source, "GITHUB_SHA": sha},
                                            capture_output=True)
                    self.assertEqual(result.returncode == 0, expected == 0, result.stderr.decode())

    def test_publish_requires_every_archive_and_matching_checksum(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        script = next(step["run"] for step in workflow["jobs"]["publish"]["steps"]
                      if step.get("name") == "Aggregate checksums")
        with tempfile.TemporaryDirectory() as temporary:
            artifacts = Path(temporary) / "artifacts"
            artifacts.mkdir()
            for os_name in ("linux", "windows", "darwin"):
                for arch in ("amd64", "arm64"):
                    for profile in ("lean", "full"):
                        ext = "zip" if os_name == "windows" else "tar.gz"
                        archive = artifacts / f"jul_{TAG}_{os_name}_{arch}_{profile}.{ext}"
                        archive.write_bytes(archive.name.encode())
                        Path(str(archive) + ".sha256").write_text(hashlib.sha256(archive.read_bytes()).hexdigest())
            def run():
                return subprocess.run(["bash", "-c", script], cwd=temporary,
                                      env={**os.environ, "GITHUB_REF_NAME": TAG}, capture_output=True)
            self.assertEqual(run().returncode, 0)
            archive.unlink()
            self.assertNotEqual(run().returncode, 0)
            archive.write_bytes(b"modified")
            self.assertNotEqual(run().returncode, 0)


class RunbookTests(unittest.TestCase):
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
                result = subprocess.run(["bash", "-c", script], cwd=root,
                                        env={**os.environ, "PATH": f"{tool_dir}{os.pathsep}{os.environ['PATH']}",
                                             "tag": TAG, "commit": COMMIT, "MOCK_MODE": mode},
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

    def test_prefilled_operator_recipes_enforce_prerequisites_and_four_steps(self):
        docs = (ROOT / "docs/release.md").read_text(encoding="utf-8")
        section = docs.split("## Verifying a download", 1)[1].split("### First RC qualification handoff", 1)[0]
        prereq_pos = section.index("### Prerequisites")
        bash_pos = section.index("### Linux and macOS (Bash")
        ps_pos = section.index("### Windows (PowerShell")
        self.assertLess(prereq_pos, bash_pos)
        self.assertLess(bash_pos, ps_pos)

        bash_recipe = section.split("```bash\n", 1)[1].split("\n```", 1)[0]
        ps_recipe = section.split("```powershell\n", 1)[1].split("\n```", 1)[0]
        for recipe in (bash_recipe, ps_recipe):
            self.assertIn("v2.3.1", recipe)
            self.assertIn("ef409c0c7ea0ebabb9b6307352db8ba13e3edf95", recipe)
            self.assertIn("attestation verify --help", recipe)
            self.assertIn("check -config", recipe)
        # Neither recipe changes the caller's working directory or clobbers PowerShell's $PROFILE.
        self.assertNotIn("\ncd ", bash_recipe)
        self.assertNotIn("Set-Location", ps_recipe)
        self.assertNotIn("$profile", ps_recipe.lower().replace("$buildprofile", ""))

        mock_gh = r'''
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
    "--source-ref", "refs/tags/v2.3.1",
    "--source-digest", "ef409c0c7ea0ebabb9b6307352db8ba13e3edf95",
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
    sibling_name = "jul_v2.3.1_windows_amd64_lean.zip" if subject.suffix == ".zip" else "jul_v2.3.1_linux_amd64_lean.tar.gz"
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
        mock_jul = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
mode = os.environ["RECIPE_MODE"]
pathlib.Path(os.environ["JUL_LOG"]).open("a").write(" ".join(sys.argv[1:]) + "\n")
if sys.argv[1:] == ["version", "-json"]:
    arch = "arm64" if mode == "wrong_arch" else "amd64"
    print(json.dumps({
        "product": "Jul.IA",
        "version": "v2.3.1",
        "commit": "ef409c0c7ea0ebabb9b6307352db8ba13e3edf95",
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
    if not cfg.is_file() or cfg.read_text().strip() == "invalid":
        print("invalid config", file=sys.stderr)
        sys.exit(1)
    print("valid")
    sys.exit(0)
sys.exit(2)
'''
        modes = (
            "ok", "ok_zero_config", "old_gh", "old_gh_missing_flags",
            "archive_tampered", "sibling_renamed", "split_statement", "split_subject",
            "unsafe_traversal", "unsafe_spaced_traversal", "unsafe_symlink",
            "sbom_fail", "wrong_arch", "wrong_profile", "bad_config",
        )
        if os.name != "nt":
            for mode in modes:
                with self.subTest(shell="bash", mode=mode), tempfile.TemporaryDirectory() as temporary:
                    root = Path(temporary)
                    tool_dir = root / "bin"
                    tool_dir.mkdir()
                    gh = tool_dir / "gh"
                    gh.write_text(f"#!{sys.executable}\n" + mock_gh, encoding="utf-8")
                    gh.chmod(0o755)

                    victim = root / "secret-key.pem"
                    victim.write_text("secret\n", encoding="utf-8")
                    victim.chmod(0o600)

                    pkg_name = "jul_v2.3.1_linux_amd64_full"
                    archive = root / f"{pkg_name}.tar.gz"
                    with tarfile.open(archive, "w:gz") as pkg:
                        if mode == "unsafe_traversal":
                            data = b"escaped"
                            member = tarfile.TarInfo("../escaped.txt")
                            member.size = len(data)
                            pkg.addfile(member, io.BytesIO(data))
                        elif mode == "unsafe_spaced_traversal":
                            data = b"escaped"
                            member = tarfile.TarInfo("outside_pkg/escaped.txt")
                            member.size = len(data)
                            pkg.addfile(member, io.BytesIO(data))
                        elif mode == "unsafe_symlink":
                            member = tarfile.TarInfo(f"{pkg_name}/jul")
                            member.type = tarfile.SYMTYPE
                            member.linkname = str(victim)
                            pkg.addfile(member)
                        else:
                            data = mock_jul.encode()
                            member = tarfile.TarInfo(f"{pkg_name}/jul")
                            member.size = len(data)
                            member.mode = 0o755
                            pkg.addfile(member, io.BytesIO(data))

                    cfg_file = root / "rel-server.toml"
                    cfg_file.write_text("invalid\n" if mode == "bad_config" else "valid\n", encoding="utf-8")
                    cfg_value = "" if mode == "ok_zero_config" else "./rel-server.toml"
                    script = bash_recipe.replace("config='/etc/jul/server.toml'", f"config='{cfg_value}'")
                    wrapped_caller = (
                        "trap 'printf CALLER_TRAP_OK' EXIT\n"
                        "before_opts=\"$-\"\n"
                        "set +e\n"
                        f"{script}\n"
                        "recipe_rc=$?\n"
                        "after_opts=\"$-\"\n"
                        "test \"$before_opts\" = \"$after_opts\"\n"
                        "exit \"$recipe_rc\"\n"
                    )

                    jul_log = root / "jul-invocations.log"
                    tmp_home = root / "tmp"
                    tmp_home.mkdir()
                    result = subprocess.run(
                        ["bash", "-c", wrapped_caller],
                        cwd=root,
                        env={
                            **os.environ,
                            "PATH": f"{tool_dir}{os.pathsep}{os.environ['PATH']}",
                            "RECIPE_MODE": mode,
                            "JUL_LOG": str(jul_log),
                            "TMPDIR": str(tmp_home),
                            "PYTHONWARNINGS": "error",
                        },
                        capture_output=True,
                        text=True,
                    )
                    self.assertIn("CALLER_TRAP_OK", result.stdout)
                    self.assertEqual(victim.stat().st_mode & 0o777, 0o600)
                    leftover_dirs = list(tmp_home.iterdir())
                    invocations = jul_log.read_text(encoding="utf-8").splitlines() if jul_log.exists() else []
                    if mode == "ok":
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("Verified jul_v2.3.1_linux_amd64_full.tar.gz", result.stdout)
                        self.assertEqual(invocations, ["version -json", "capabilities -json", "check -config ./rel-server.toml"])
                        self.assertEqual(len(leftover_dirs), 1)
                    elif mode == "ok_zero_config":
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual(invocations, ["version -json", "capabilities -json"])
                        self.assertEqual(len(leftover_dirs), 1)
                    elif mode in ("old_gh", "old_gh_missing_flags", "archive_tampered", "sibling_renamed", "split_statement", "split_subject"):
                        self.assertNotEqual(result.returncode, 0)
                        self.assertEqual(leftover_dirs, [], "staging/extract directory was not cleaned on pre-extraction failure")
                        self.assertEqual(invocations, [])
                        if mode in ("old_gh", "old_gh_missing_flags"):
                            self.assertIn("https://github.com/cli/cli#installation", result.stderr)
                    elif mode in ("unsafe_traversal", "unsafe_spaced_traversal", "unsafe_symlink", "sbom_fail"):
                        self.assertNotEqual(result.returncode, 0)
                        self.assertEqual(leftover_dirs, [])
                        self.assertFalse((root / "escaped.txt").exists())
                        self.assertEqual(invocations, [], "unverified or unsafe binary was executed")
                    elif mode in ("wrong_arch", "wrong_profile", "bad_config"):
                        self.assertNotEqual(result.returncode, 0)
                        self.assertEqual(leftover_dirs, [])
                        self.assertNotIn("Verified ", result.stdout)

        ps_shells = []
        for candidate in ("pwsh", "powershell.exe" if os.name == "nt" else None):
            resolved = shutil.which(candidate) if candidate else None
            if resolved and resolved not in ps_shells:
                ps_shells.append(resolved)
        for pwsh in ps_shells:
            for mode in modes:
                with self.subTest(shell=Path(pwsh).name, mode=mode), tempfile.TemporaryDirectory() as temporary:
                    root = Path(temporary)
                    tool_dir = root / "bin"
                    tool_dir.mkdir()
                    if os.name == "nt":
                        (tool_dir / "gh.py").write_text(mock_gh, encoding="utf-8")
                        (tool_dir / "gh.cmd").write_text(f'@"{sys.executable}" "%~dp0gh.py" %*\r\n', encoding="utf-8")
                    else:
                        gh = tool_dir / "gh"
                        gh.write_text(f"#!{sys.executable}\n" + mock_gh, encoding="utf-8")
                        gh.chmod(0o755)

                    pkg_name = "jul_v2.3.1_windows_amd64_full"
                    archive = root / f"{pkg_name}.zip"
                    with zipfile.ZipFile(archive, "w") as pkg:
                        if mode == "unsafe_traversal":
                            pkg.writestr("../escaped.txt", "escaped")
                            ps_body = ps_recipe
                        elif mode == "unsafe_spaced_traversal":
                            pkg.writestr(f"{pkg_name}/ ../ ../escaped.txt", "escaped")
                            ps_body = ps_recipe
                        elif mode == "unsafe_symlink":
                            info = zipfile.ZipInfo(f"{pkg_name}/jul.exe")
                            info.external_attr = 0o120777 << 16
                            pkg.writestr(info, "secret-key.pem")
                            ps_body = ps_recipe
                        elif os.name == "nt":
                            pkg.writestr(f"{pkg_name}/jul.py", mock_jul)
                            pkg.writestr(f"{pkg_name}/jul.cmd", f'@"{sys.executable}" "%~dp0jul.py" %*\r\n')
                            ps_body = ps_recipe.replace("jul.exe", "jul.cmd")
                        else:
                            info = zipfile.ZipInfo(f"{pkg_name}/jul.exe")
                            info.external_attr = 0o755 << 16
                            pkg.writestr(info, f"#!{sys.executable}\n" + mock_jul)
                            ps_body = ps_recipe

                    cfg_file = root / "rel-server.toml"
                    cfg_file.write_text("invalid\n" if mode == "bad_config" else "valid\n", encoding="utf-8")
                    cfg_val = "" if mode == "ok_zero_config" else "./rel-server.toml"
                    ps_body = ps_body.replace("C:\\ProgramData\\Jul\\server.toml", cfg_val)

                    jul_log = root / "jul-invocations.log"
                    tmp_home = root / "tmp"
                    tmp_home.mkdir()
                    ps_file = root / "verify.ps1"
                    ps_file.write_text(ps_body, encoding="utf-8")
                    res = subprocess.run(
                        [pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", str(ps_file)],
                        cwd=root,
                        env={
                            **os.environ,
                            "PATH": f"{tool_dir}{os.pathsep}{os.environ['PATH']}",
                            "RECIPE_MODE": mode,
                            "JUL_MOCK_OS": "windows",
                            "JUL_LOG": str(jul_log),
                            "TMPDIR": str(tmp_home),
                            "TEMP": str(tmp_home),
                            "TMP": str(tmp_home),
                        },
                        capture_output=True,
                        text=True,
                    )
                    invocations = jul_log.read_text(encoding="utf-8").splitlines() if jul_log.exists() else []
                    if mode == "ok":
                        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
                        self.assertIn("Verified jul_v2.3.1_windows_amd64_full.zip", res.stdout)
                        self.assertEqual(invocations, ["version -json", "capabilities -json", "check -config ./rel-server.toml"])
                        self.assertEqual(len(list(tmp_home.iterdir())), 1)
                    elif mode == "ok_zero_config":
                        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
                        self.assertEqual(invocations, ["version -json", "capabilities -json"])
                        self.assertEqual(len(list(tmp_home.iterdir())), 1)
                    else:
                        self.assertNotEqual(res.returncode, 0, res.stdout)
                        self.assertEqual(list(tmp_home.iterdir()), [])
                        self.assertFalse((root / "escaped.txt").exists())
                        if mode in ("old_gh", "old_gh_missing_flags", "archive_tampered", "sibling_renamed", "split_statement", "split_subject", "unsafe_traversal", "unsafe_spaced_traversal", "unsafe_symlink", "sbom_fail"):
                            self.assertEqual(invocations, [])


if __name__ == "__main__":
    unittest.main()
