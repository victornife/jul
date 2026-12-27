#!/usr/bin/env python3
"""Deterministic control-flow tests; gh verification is mocked, not cryptographic evidence."""

import hashlib
import importlib.util
import io
import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

import yaml

if __package__:
    from .release_runbook_tests import RunbookTests as RunbookTests
else:
    from release_runbook_tests import RunbookTests as RunbookTests

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("release_verifier", ROOT / "scripts/verify-release-packages.py")
verifier = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verifier)

first_run_spec = importlib.util.spec_from_file_location("package_first_run", ROOT / "scripts/macos-package-first-run.py")
first_run = importlib.util.module_from_spec(first_run_spec)
first_run_spec.loader.exec_module(first_run)

package_readme_spec = importlib.util.spec_from_file_location(
    "package_readme", ROOT / "scripts/package-readme.py")
package_readme = importlib.util.module_from_spec(package_readme_spec)
package_readme_spec.loader.exec_module(package_readme)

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

    @unittest.skipIf(os.name == "nt", "symlinked temporary roots are not portable on Windows")
    def test_keyless_environment_resolves_macos_home_and_uses_native_key_path(self):
        physical_home = self.root / "physical-home"
        physical_home.mkdir()
        linked_home = self.root / "linked-home"
        linked_home.symlink_to(physical_home, target_is_directory=True)
        with patch.object(verifier.platform, "system", return_value="Darwin"), patch.dict(
                verifier.os.environ, {"XDG_CONFIG_HOME": str(self.root / "wrong-config")}):
            env, config_root, key_path = verifier.keyless_run_environment(linked_home)
        self.assertEqual(env["HOME"], str(physical_home.resolve()))
        self.assertEqual(config_root, physical_home / "Library" / "Application Support")
        self.assertEqual(key_path, config_root / "jul" / "effective-version.key")
        self.assertNotIn("XDG_CONFIG_HOME", env)

    def test_windows_keyless_home_uses_system_temp_not_protected_key_root(self):
        self.assertIsNone(verifier.keyless_temp_parent(self.root, windows=True))
        self.assertEqual(verifier.keyless_temp_parent(self.root, windows=False), self.root)

    def test_windows_keyless_environment_uses_protected_appdata_root(self):
        appdata = self.root / "protected-appdata"
        appdata.mkdir()
        with patch.dict(verifier.os.environ, {"USERPROFILE": r"C:\Users\runneradmin"}):
            env, config_root, key_path = verifier.keyless_run_environment(
                self.root, windows_appdata=appdata, windows=True)
        self.assertEqual(env["USERPROFILE"], r"C:\Users\runneradmin")
        self.assertEqual(env["APPDATA"], str(appdata.resolve()))
        self.assertEqual(config_root, appdata.resolve())
        self.assertEqual(key_path, config_root / "jul" / "effective-version.key")
        with self.assertRaisesRegex(RuntimeError, "requires a protected APPDATA root"):
            verifier.keyless_run_environment(self.root, windows=True)

    def test_keyless_startup_applies_only_to_v240_and_later(self):
        for tag, expected in (
                ("v2.3.1", False), ("v2.4.0-rc.1", True),
                ("v2.4.0", True), ("v3.0.0", True)):
            with self.subTest(tag=tag):
                self.assertEqual(verifier.supports_keyless_startup(tag), expected)
        with self.assertRaisesRegex(RuntimeError, "unsupported release tag"):
            verifier.supports_keyless_startup("not-a-release")

    def test_older_release_targets_report_keyless_startup_as_not_applicable(self):
        with patch.object(verifier, "verify_keyless_startup") as verify:
            result = verifier.verify_release_keyless_startup(
                Path("jul"), "v2.3.1", site=None, proxy_target=None,
                static_body=b"", proxy_body=b"")
        verify.assert_not_called()
        self.assertEqual(set(result), set(verifier.KEYLESS_CHECKS))
        self.assertTrue(all(value.startswith("not applicable") for value in result.values()))

    def test_v240_release_target_runs_keyless_startup_checks(self):
        expected = dict.fromkeys(verifier.KEYLESS_CHECKS, "passed")
        with patch.object(verifier, "verify_keyless_startup", return_value=expected) as verify:
            result = verifier.verify_release_keyless_startup(
                Path("jul"), "v2.4.0", site=Path("site"), proxy_target="http://127.0.0.1:8080",
                static_body=b"static", proxy_body=b"proxy", key_root=self.root)
        verify.assert_called_once_with(
            Path("jul"), site=Path("site"), proxy_target="http://127.0.0.1:8080",
            static_body=b"static", proxy_body=b"proxy", key_root=self.root)
        self.assertEqual(result, expected)

    def fixture(self, os_name="linux", profile="lean", contents=b"fixture",
                current_readme=False, omit=()):
        name = f"jul_{TAG}_{os_name}_amd64_{profile}"
        archive = self.root / (name + (".zip" if os_name == "windows" else ".tar.gz"))
        files = {"jul.exe" if os_name == "windows" else "jul": contents,
                 "README.md": b"readme", "GOVERNANCE.md": b"governance",
                 "SECURITY.md": b"security",
                 "server.toml": b"config", "jul.spdx.json": b'{"spdxVersion":"SPDX-2.3"}',
                 "LICENSE": b"license", "docs/effective-versions.md": b"keys",
                 "docs/getting-started.md": b"quick start",
                 "docs/assets/logo.png": b"logo",
                 "docs/assets/jul-demo-preview.png": b"preview",
                 "docs/assets/jul-demo.webm": b"video"}
        if current_readme:
            files["README.md"] = (
                f"<!-- jul-release-links: {TAG} -->\n".encode()
                + f"[License](LICENSE) [Guide](https://github.com/victornife/jul/blob/{TAG}/docs/cli.md) ".encode()
                + b"[Preview](docs/assets/jul-demo-preview.png) "
                b"[Watch](docs/assets/jul-demo.webm)"
            )
        for path in omit:
            files.pop(path, None)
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

    def staged_archive(self, readme, os_name="windows", include_license=True, files=None):
        package = Path(tempfile.mkdtemp(prefix=f"staged-{os_name}-", dir=self.root))
        (package / "README.md").write_text(readme, encoding="utf-8")
        if include_license:
            (package / "LICENSE").write_text("license", encoding="utf-8")
        for path, data in (files or {}).items():
            destination = package / path
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_bytes(data)
        archive = Path(str(package) + (".zip" if os_name == "windows" else ".tar.gz"))
        if os_name == "windows":
            with zipfile.ZipFile(archive, "w") as staged:
                for path in package.rglob("*"):
                    if path.is_file():
                        staged.write(path, f"{package.name}/{path.relative_to(package).as_posix()}")
        else:
            with tarfile.open(archive, "w:gz") as staged:
                for path in package.iterdir():
                    staged.add(path, f"{package.name}/{path.name}")
        return archive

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

    def test_readme_demo_links_require_packaged_assets(self):
        self.fixture(current_readme=True, omit=("docs/assets/jul-demo.webm",))
        with self.assertRaisesRegex(RuntimeError, "missing package file: docs/assets/jul-demo.webm"):
            self.verify()

    def test_packaged_readme_rewrites_unbundled_docs_and_keeps_bundled_assets(self):
        readme = self.root / "README.md"
        readme.write_text(
            "[CLI](docs/cli.md) [Guide](docs/getting-started.md) "
            "[Run](examples/first-run-demo/README.md) "
            "[Preview](docs/assets/jul-demo-preview.png) "
            "[Go](https://github.com/victornife/jul/blob/main/go.mod)",
            encoding="utf-8",
        )
        package_readme.package_readme(readme, TAG)
        rendered = readme.read_text(encoding="utf-8")
        self.assertIn(f"<!-- jul-release-links: {TAG} -->", rendered)
        self.assertIn(f"https://github.com/victornife/jul/blob/{TAG}/docs/cli.md", rendered)
        self.assertIn("docs/getting-started.md", rendered)
        self.assertIn(f"https://github.com/victornife/jul/blob/{TAG}/examples/first-run-demo/README.md", rendered)
        self.assertIn("(docs/assets/jul-demo-preview.png)", rendered)
        self.assertIn(f"https://github.com/victornife/jul/blob/{TAG}/go.mod", rendered)

    def test_staged_archive_accepts_source_sha_for_zip_and_tar(self):
        readme = self.root / "README.md"
        readme.write_text(
            "[License](LICENSE) [CLI](docs/cli.md) "
            "[Go](https://github.com/victornife/jul/blob/main/go.mod)",
            encoding="utf-8",
        )
        package_readme.package_readme(readme, COMMIT)
        packaged = readme.read_text(encoding="utf-8")
        self.assertIn(f"<!-- jul-release-links: {COMMIT} -->", packaged)
        self.assertIn(f"https://github.com/victornife/jul/blob/{COMMIT}/docs/cli.md", packaged)
        for os_name in ("windows", "linux"):
            with self.subTest(archive=os_name):
                archive = self.staged_archive(packaged, os_name)
                verifier.check_staged_archive(archive, COMMIT)

    def test_staged_archive_rejects_default_dev_tag(self):
        readme = self.root / "README.md"
        readme.write_text("[License](LICENSE) [Guide](docs/cli.md)", encoding="utf-8")
        package_readme.package_readme(readme, "v0.1.0-dev")
        archive = self.staged_archive(readme.read_text(encoding="utf-8"))
        with self.assertRaisesRegex(RuntimeError, "source-ref marker mismatch"):
            verifier.check_staged_archive(archive, COMMIT)

    def test_staged_archive_rejects_missing_bundled_license(self):
        readme = f"<!-- jul-release-links: {COMMIT} -->\n[License](LICENSE)"
        archive = self.staged_archive(readme, include_license=False)
        with self.assertRaisesRegex(RuntimeError, "bundled LICENSE"):
            verifier.check_staged_archive(archive, COMMIT)

    def test_staged_archive_rejects_docs_pinned_to_a_different_ref(self):
        readme = (
            f"<!-- jul-release-links: {COMMIT} -->\n[License](LICENSE) "
            "[Guide](https://github.com/victornife/jul/blob/v0.1.0-dev/docs/cli.md)"
        )
        archive = self.staged_archive(readme)
        with self.assertRaisesRegex(RuntimeError, "not pinned to"):
            verifier.check_staged_archive(archive, COMMIT)

    def test_real_packaged_guide_links_in_zip_and_tar(self):
        for source_ref in (TAG, COMMIT):
            with self.subTest(source_ref=source_ref):
                stage = Path(tempfile.mkdtemp(dir=self.root))
                readme = stage / "README.md"
                guide = stage / "docs/getting-started.md"
                guide.parent.mkdir()
                shutil.copyfile(ROOT / "README.md", readme)
                shutil.copyfile(ROOT / "docs/getting-started.md", guide)
                package_readme.package_readme(readme, source_ref)
                package_readme.package_guide(guide, source_ref)
                text = guide.read_text(encoding="utf-8")
                self.assertIn(f"https://github.com/victornife/jul/blob/{source_ref}/docs/release.md#verifying-a-download", text)
                self.assertIn(f"https://github.com/victornife/jul/blob/{source_ref}/examples/first-run-demo/README.md#requirements", text)
                self.assertIn(f"https://github.com/victornife/jul/tree/{source_ref}/examples", text)
                self.assertIn("(effective-versions.md)", text)
                files = {"docs/getting-started.md": guide.read_bytes()}
                for path in ("GOVERNANCE.md", "SECURITY.md", "server.toml",
                             "docs/effective-versions.md", "docs/assets/logo.png",
                             "docs/assets/jul-demo-preview.png", "docs/assets/jul-demo.webm"):
                    files[path] = (ROOT / path).read_bytes()
                for os_name in ("windows", "linux"):
                    with self.subTest(archive=os_name):
                        archive = self.staged_archive(readme.read_text(encoding="utf-8"),
                                                      os_name, files=files)
                        verifier.check_staged_archive(archive, source_ref)

    def test_staged_archive_checks_guide_link_targets_and_refs(self):
        readme = f"<!-- jul-release-links: {COMMIT} -->\n[License](LICENSE) [Guide](docs/getting-started.md)"
        for guide, error in (
                ("[Verify](release.md#verifying-a-download)", "unresolved packaged getting-started.md link"),
                ("[Demo](../examples/first-run-demo/README.md#requirements)", "unresolved packaged getting-started.md link"),
                ("[Demo](https://github.com/victornife/jul/blob/main/examples/first-run-demo/README.md)", "not pinned to"),
                ("[Examples](https://github.com/victornife/jul/tree/main/examples)", "not pinned to")):
            with self.subTest(guide=guide):
                text = f"<!-- jul-release-links: {COMMIT} -->\n{guide}"
                archive = self.staged_archive(readme, files={"docs/getting-started.md": text.encode()})
                with self.assertRaisesRegex(RuntimeError, error):
                    verifier.check_staged_archive(archive, COMMIT)
        archive = self.staged_archive(readme, files={"docs/getting-started.md": b"old guide"})
        with self.assertRaisesRegex(RuntimeError, "source-ref marker mismatch"):
            verifier.check_staged_archive(archive, COMMIT)

    def test_existing_unmarked_guide_remains_verifiable(self):
        package = self.root / "historical"
        (package / "docs").mkdir(parents=True)
        (package / "LICENSE").write_text("license", encoding="utf-8")
        (package / "docs/getting-started.md").write_text("[Verify](release.md)", encoding="utf-8")
        readme = f"<!-- jul-release-links: {TAG} -->\n[License](LICENSE) [Guide](docs/getting-started.md)"
        verifier.check_packaged_readme(package, readme, TAG)

    def test_packaged_readme_rejects_unresolved_relative_links(self):
        self.fixture()
        package = self.root / f"jul_{TAG}_linux_amd64_lean"
        package.mkdir()
        (package / "README.md").write_text("[Missing](docs/not-packaged.md)", encoding="utf-8")
        with self.assertRaisesRegex(RuntimeError, "unresolved packaged README.md link"):
            verifier.check_readme_links(package, (package / "README.md").read_text(encoding="utf-8"))

    def test_packaged_readme_rejects_invalid_tag(self):
        readme = self.root / "README.md"
        readme.write_text("[Guide](docs/cli.md)", encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "source ref"):
            package_readme.package_readme(readme, "../main")

    @unittest.skipIf(os.name == "nt", "Unix temporary-directory symlink")
    def test_packaged_first_run_resolves_its_temporary_home(self):
        archive = self.fixture(os_name="darwin")
        unpacked = self.root / "unpacked"
        unpacked.mkdir()
        verifier.unpack(archive, unpacked)
        package = next(unpacked.iterdir())
        alias = self.root / "temporary-alias"
        alias.symlink_to(self.root.resolve(), target_is_directory=True)
        temporary_directory = tempfile.TemporaryDirectory

        def check_paths(_binary, _package, args, _url, _expected, env):
            home = Path(env["HOME"])
            self.assertEqual(home, home.resolve())
            if "--serve" in args:
                site = Path(args[args.index("--serve") + 1])
                self.assertEqual(site, site.resolve())

        with patch.object(first_run.sys, "argv", ["first-run", str(package), str(archive), str(archive) + ".sha256"]), \
             patch.object(first_run.tempfile, "TemporaryDirectory",
                          side_effect=lambda **kwargs: temporary_directory(dir=alias, **kwargs)), \
             patch.object(first_run.subprocess, "run"), \
             patch.object(first_run, "run_and_check", side_effect=check_paths) as check, \
             patch.object(first_run, "unused_port", return_value=18080), \
             patch.object(first_run.http.server, "ThreadingHTTPServer") as origin, \
             patch.object(first_run.sys, "stdout", io.StringIO()):
            origin.return_value.server_port = 19002
            first_run.main()
        self.assertEqual(check.call_count, 2)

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
    def test_staged_readme_archive_is_checked_in_ci_and_release(self):
        release = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        build_steps = release["jobs"]["build"]["steps"]
        package_step = next(step for step in build_steps if step.get("id") == "pkg")
        self.assertIn('cp README.md GOVERNANCE.md SECURITY.md LICENSE server.toml "$dir/"',
                      package_step["run"])
        self.assertIn("package-readme.py", package_step["run"])
        self.assertIn("--source-ref \"$GITHUB_REF_NAME\"", package_step["run"])
        self.assertIn("--staged-archive \"$out\"", package_step["run"])
        self.assertLess(build_steps.index(package_step),
                        next(i for i, step in enumerate(build_steps)
                             if step.get("name") == "Attest archive provenance"))

        ci = yaml.safe_load((ROOT / ".github/workflows/ci.yml").read_text())
        macos_steps = ci["jobs"]["test-macos"]["steps"]
        macos_commands = {step.get("run") for step in macos_steps}
        self.assertIn('bash scripts/ci-macos-profile.sh full "$FULL_TAGS"', macos_commands)
        self.assertIn('bash scripts/ci-macos-profile.sh lean ""', macos_commands)
        packaged_profile = (ROOT / "scripts/ci-macos-profile.sh").read_text()
        self.assertIn('cp README.md GOVERNANCE.md SECURITY.md LICENSE server.toml', packaged_profile)
        self.assertIn("git rev-parse --verify HEAD", packaged_profile)
        self.assertIn("package-readme.py", packaged_profile)
        self.assertIn("--staged-archive \"$archive\"", packaged_profile)
        self.assertIn('macos-package-first-run.py "$unpack/$name" "$archive" "$archive.sha256"',
                      packaged_profile)
        macos_smoke = (ROOT / "scripts/macos-package-first-run.py").read_text()
        self.assertIn("release_verifier.verify_keyless_startup(", macos_smoke)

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


if __name__ == "__main__":
    unittest.main()
