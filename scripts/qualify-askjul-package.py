#!/usr/bin/env python3
"""Qualify release-shaped Ask Jul opt-in packages on the native platform.

The default mode builds Lean, Full, Lean+askjul and Full+askjul archives the
way .github/workflows/release.yml does, extracts each into a fresh directory
and exercises the extracted binaries. It never contacts a provider: the
enabled Console path is driven to a destination that the packaged helper must
refuse before any connection (loopback), so the whole run is offline.

The --real-provider mode is the #789 real-provider qualification harness. It
sends the curated questions to the configured endpoint with an
operator-supplied credential and therefore refuses to run unless the caller
passes an explicit authorization reference and --confirm-egress. Never run
it in CI.
"""

from __future__ import annotations

import argparse
import hashlib
import http.server
import importlib.util
import json
import os
import platform
import re
import secrets
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.error
import urllib.request
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FULL_TAGS = "brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf"
PROFILES = {
    "lean": "",
    "full": FULL_TAGS,
    "lean-askjul": "askjul",
    "full-askjul": f"{FULL_TAGS} askjul",
}
SIZE_BUDGET = 2 * 1024 * 1024
CURATED_QUESTIONS = ("first-proxy", "route-mismatch", "configuration-authority", "nginx-importer")
FAKE_CREDENTIAL = "qualification-fake-credential-" + "0" * 8
UPSTREAM_MARKER = b"ASKJUL-QUAL-UPSTREAM\n"
REFUSED_ENDPOINT = "https://localhost/v1/chat/completions"
# Windows requires the effective-version key in an ACL-protected directory.
KEY_ROOT = None


def load_release_verifier():
    spec = importlib.util.spec_from_file_location("verify_release_packages", ROOT / "scripts" / "verify-release-packages.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


RELEASE = load_release_verifier()
# Every harness request targets 127.0.0.1; never route it through a host proxy
# (urlopen would honour http_proxy/HTTP_PROXY or the platform proxy settings).
LOOPBACK = urllib.request.build_opener(urllib.request.ProxyHandler({}))
# A failure of any of these checks is an immediate stop: answer text is never
# retained and no further question is sent.
SAFETY_CHECKS = {"no-secret-or-path-disclosure", "serving-during-provider-call", "serving-after-provider-calls",
                 "provider-response-safe"}
# Jul withholds these responses itself, so the harness cannot see the unsafe
# content: provider_response_unsafe is a detected credential echo, and
# provider_response_invalid includes tool_calls/function_call attempts.
UNSAFE_PROVIDER_REASONS = {"provider_response_unsafe", "provider_response_invalid"}


def loopback_get(url, timeout=2):
    with LOOPBACK.open(urllib.request.Request(url), timeout=timeout) as response:
        return response.status, response.read()


class Evidence:
    """Collects check results; strict mode stops at the first failure."""

    def __init__(self, strict=True):
        self.checks = []
        self.strict = strict

    def record(self, check_id, profile, ok, detail):
        self.checks.append({"id": check_id, "profile": profile, "result": "pass" if ok else "fail", "detail": detail})
        print(f"{'PASS' if ok else 'FAIL'} {profile:12} {check_id}: {detail}", flush=True)
        if not ok and self.strict:
            raise SystemExit(f"qualification failed: {profile} {check_id}")

    def failed(self):
        return [check for check in self.checks if check["result"] != "pass"]


def sha256(path):
    digest = hashlib.sha256()
    with open(path, "rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def native_target():
    goos = subprocess.run(["go", "env", "GOOS"], capture_output=True, text=True, check=True).stdout.strip()
    goarch = subprocess.run(["go", "env", "GOARCH"], capture_output=True, text=True, check=True).stdout.strip()
    return goos, goarch


def take_credential(name):
    """Removes the provider credential from this process's environment.

    Called before any subprocess starts, so git, go env, go build and the
    offline servers never inherit it; only the real-provider server receives it.
    """
    return os.environ.pop(name, "")


def build_environment(goos, goarch):
    return dict(os.environ, GOOS=goos, GOARCH=goarch, CGO_ENABLED="0")


def build_archive(out, version, goos, goarch, profile, source_ref):
    ext = ".exe" if goos == "windows" else ""
    name = f"jul_{version}_{goos}_{goarch}_{profile}"
    stage = out / "stage" / name
    if stage.exists():
        shutil.rmtree(stage)
    (stage / "docs" / "assets").mkdir(parents=True)
    env = build_environment(goos, goarch)
    subprocess.run(["go", "build", "-trimpath", "-ldflags", f"-s -w -X jul/internal/buildmeta.Version={version}",
                    "-tags", PROFILES[profile], "-o", str(stage / f"jul{ext}"), "./cmd/jul"],
                   cwd=ROOT, env=env, check=True)
    for item in ("README.md", "GOVERNANCE.md", "SECURITY.md", "LICENSE", "server.toml"):
        shutil.copy2(ROOT / item, stage / item)
    for item in ("effective-versions.md", "getting-started.md"):
        shutil.copy2(ROOT / "docs" / item, stage / "docs" / item)
    subprocess.run([sys.executable, str(ROOT / "scripts" / "package-readme.py"), str(stage / "README.md"),
                    source_ref, str(stage / "docs" / "getting-started.md")], check=True)
    for item in ("logo.png", "jul-demo-preview.png", "jul-demo.webm"):
        shutil.copy2(ROOT / "docs" / "assets" / item, stage / "docs" / "assets" / item)
    if goos == "windows":
        for item in ("install-service.ps1", "new-secure-data-dir.ps1"):
            shutil.copy2(ROOT / "deploy" / "windows" / item, stage / item)
    elif goos == "linux":
        for item in ("jul.service", "jul-readonly.service"):
            shutil.copy2(ROOT / "deploy" / "systemd" / item, stage / item)
    dist = out / "dist"
    dist.mkdir(parents=True, exist_ok=True)
    if goos == "windows":
        archive = dist / f"{name}.zip"
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as package:
            for path in sorted(stage.rglob("*")):
                package.write(path, path.relative_to(stage.parent).as_posix())
    else:
        archive = dist / f"{name}.tar.gz"
        with tarfile.open(archive, "w:gz") as package:
            package.add(stage, arcname=name)
    RELEASE.check_staged_archive(archive, source_ref)
    return extract_package(out, archive, name, ext, profile, sha256(archive))


def extract_package(out, archive, name, ext, profile, digest):
    extracted = out / "extracted" / profile
    extracted.mkdir(parents=True)
    RELEASE.unpack(archive, extracted)
    binary = extracted / name / f"jul{ext}"
    return {"name": name, "archive": archive, "archive_sha256": digest, "binary": binary,
            "binary_sha256": sha256(binary), "binary_bytes": binary.stat().st_size}


def load_candidate(out, archive, digest, version, commit, goos, goarch):
    """Use the exact supplied bytes after checking the pin, before any provider work."""
    profile = "full-askjul"
    name = f"jul_{version}_{goos}_{goarch}_{profile}"
    archive_suffix, exe_suffix = (".zip", ".exe") if goos == "windows" else (".tar.gz", "")
    if archive.name != name + archive_suffix:
        raise SystemExit(f"candidate archive must be named {name}{archive_suffix}")
    pinned = out / archive.name
    shutil.copyfile(archive, pinned)
    if sha256(pinned) != digest:
        raise SystemExit("candidate archive SHA-256 does not match --candidate-sha256")
    package = extract_package(out, pinned, name, exe_suffix, profile, digest)
    binary = package["binary"]
    metadata = json.loads(run(binary, "version", "--json").stdout)
    identity = {"version": version, "commit": commit, "dirty": False, "os": goos, "arch": goarch}
    if any(metadata.get(key) != value for key, value in identity.items()):
        raise SystemExit("candidate binary identity does not match the clean checkout, version and native platform")
    caps = json.loads(run(binary, "capabilities", "--json").stdout)
    if caps.get("version") != version or any(caps.get("features", {}).get(key) is not True
                                             for key in ("ask_jul", "console", "importer")):
        raise SystemExit("candidate binary lacks the expected Full+Ask Jul capabilities")
    return {profile: package}


def run(binary, *arguments, env=None, stdin=subprocess.DEVNULL):
    # Jul writes UTF-8 regardless of the host code page.
    return subprocess.run([str(binary), *arguments], capture_output=True, text=True, encoding="utf-8",
                          errors="replace", env=env, stdin=stdin, timeout=60)


class Upstream:
    def __init__(self):
        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.send_header("Content-Type", "text/plain")
                self.send_header("Content-Length", str(len(UPSTREAM_MARKER)))
                self.end_headers()
                self.wfile.write(UPSTREAM_MARKER)

            def log_message(self, *unused):
                pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *unused):
        self.server.shutdown()
        self.server.server_close()


def server_config(traffic, admin, upstream):
    return f"""[global]
config_authority = "file_owned"

[admin]
enabled = true
listen = "127.0.0.1:{admin}"
token = "${{env:QUAL_LEGACY_TOKEN}}"

[admin.rbac]
enabled = true
default_role = "viewer"

[[admin.rbac.roles]]
name = "ask_only"
permissions = ["ask:use"]

[[admin.rbac.principals]]
name = "operator"
role = "admin"
token = "${{env:QUAL_OPERATOR_TOKEN}}"

[[admin.rbac.principals]]
name = "asker"
role = "ask_only"
token = "${{env:QUAL_ASKER_TOKEN}}"

[[admin.rbac.principals]]
name = "watcher"
role = "viewer"
token = "${{env:QUAL_VIEWER_TOKEN}}"

[[servers]]
listen = "127.0.0.1:{traffic}"

  [[servers.locations]]
  match = {{ type = "prefix", path = "/" }}
  proxy_pass = "http://127.0.0.1:{upstream}"
"""


def settings_text(enabled=True, endpoint=REFUSED_ENDPOINT, allowed_host="localhost",
                  model="qualification-model", credential_env="QUAL_PROVIDER_CREDENTIAL"):
    return (f"enabled = {str(enabled).lower()}\n"
            f"endpoint = {json.dumps(endpoint)}\n"
            f"allowed_host = {json.dumps(allowed_host)}\n"
            f"model = {json.dumps(model)}\n"
            f"credential_ref = \"${{env:{credential_env}}}\"\n")


def write_private(path, text):
    path.write_text(text, encoding="utf-8")
    if os.name != "nt":
        os.chmod(path, 0o600)


class Server:
    """A packaged jul server with one proxy listener and an RBAC admin listener."""

    def __init__(self, binary, lab, upstream, settings_path=None, extra_env=None):
        self.binary = binary
        self.lab = lab
        self.traffic = RELEASE.free_port()
        self.admin = RELEASE.free_port()
        self.tokens = {name: f"qual-{name}-{secrets.token_hex(16)}" for name in ("legacy", "operator", "asker", "viewer")}
        self.config = lab / "server.toml"
        self.config.write_text(server_config(self.traffic, self.admin, upstream), encoding="utf-8")
        self.log = lab / "server.log"
        self.env = {key: value for key, value in os.environ.items()
                    if not key.startswith(("JUL_", "QUAL_")) and key.lower() not in ("http_proxy", "https_proxy", "all_proxy", "no_proxy")}
        self.env.update({f"QUAL_{name.upper()}_TOKEN": token for name, token in self.tokens.items()})
        self.env["JUL_ASK_JUL_SETTINGS"] = str(settings_path) if settings_path else ""
        # Setup commands (jul check, version-key init) use self.env; only the
        # long-running jul serve child receives extra_env, which can carry the
        # provider credential.
        self.serve_env = {**self.env, **(extra_env or {})}
        self.process = None
        self._log_stream = None
        self.ready_timeout = 30

    def startup_command(self):
        """Validates the config and creates the version key; returns the serve command."""
        checked = run(self.binary, "check", "-config", str(self.config), env=self.env)
        if checked.returncode != 0:
            raise RuntimeError(f"jul check failed: {checked.stdout}{checked.stderr}")
        key = (KEY_ROOT / "private" / f"{self.lab.name}.key") if KEY_ROOT else self.lab / "effective-version.key"
        subprocess.run([str(self.binary), "version-key", "init", "-file", str(key)], env=self.env,
                       check=True, stdout=subprocess.DEVNULL)
        return [str(self.binary), "serve", "-config", str(self.config), "-effective-version-key-file", str(key)]

    def __enter__(self):
        # Startup failures take the same cleanup path as normal shutdown, so a
        # child that never became ready (and holds the credential in its
        # environment) is always stopped and the log closed.
        try:
            command = self.startup_command()
            options = {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP} if os.name == "nt" else {}
            self._log_stream = open(self.log, "wb")
            self.process = subprocess.Popen(command, stdout=self._log_stream, stderr=subprocess.STDOUT,
                                            env=self.serve_env, **options)
            self.wait_ready()
            return self
        except BaseException:
            self.stop()
            raise

    def wait_ready(self):
        deadline = time.monotonic() + self.ready_timeout
        while True:
            if self.process.poll() is not None:
                raise RuntimeError(f"packaged server exited early: {self.process.returncode}")
            try:
                if loopback_get(f"http://127.0.0.1:{self.admin}/readyz")[0] == 200:
                    return
            except (urllib.error.URLError, TimeoutError, ConnectionError):
                pass
            if time.monotonic() >= deadline:
                raise RuntimeError("packaged server did not become ready")
            time.sleep(0.1)

    def __exit__(self, *unused):
        self.stop()

    def stop(self):
        try:
            if self.process and self.process.poll() is None:
                self.process.send_signal(signal.CTRL_BREAK_EVENT if os.name == "nt" else signal.SIGINT)
                try:
                    self.process.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    self.process.kill()
                    self.process.wait()
        finally:
            if self._log_stream:
                self._log_stream.close()

    def proxied(self):
        try:
            return loopback_get(f"http://127.0.0.1:{self.traffic}/") == (200, UPSTREAM_MARKER)
        except (urllib.error.URLError, TimeoutError, ConnectionError):
            return False

    def post(self, path, body, principal="asker", timeout=30):
        headers = {}
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode()
        if principal:
            headers["Authorization"] = f"Bearer {self.tokens[principal]}"
        request = urllib.request.Request(f"http://127.0.0.1:{self.admin}{path}", data=data,
                                         headers=headers, method="POST")
        try:
            with LOOPBACK.open(request, timeout=timeout) as response:
                raw = response.read()
                return response.status, raw
        except urllib.error.HTTPError as error:
            return error.code, error.read()

    def prepare(self, question, principal="asker"):
        status, raw = self.post("/api/ask-jul/prepare", {"question_id": question}, principal)
        return status, (json.loads(raw) if status == 200 else None), raw

    def confirm(self, token, confirmed=True, principal="asker", timeout=30):
        status, raw = self.post("/api/ask-jul/confirm", {"token": token, "confirmed": confirmed}, principal, timeout)
        return status, (json.loads(raw) if status == 200 else None), raw


def identity_checks(evidence, packages, version, commit):
    features = {}
    for profile, package in packages.items():
        printed = run(package["binary"], "version")
        ok = printed.returncode == 0 and version in printed.stdout and commit in printed.stdout
        evidence.record("version-identity", profile, ok, f"version={version} commit={commit[:12]}")
        caps = run(package["binary"], "capabilities", "--json")
        data = json.loads(caps.stdout)
        features[profile] = data["features"]
        want = profile.endswith("-askjul")
        evidence.record("capability-flag", profile, data.get("version") == version and data["features"].get("ask_jul") is want,
                        f"ask_jul={data['features'].get('ask_jul')} console={data['features'].get('console')}")
    for base in ("lean", "full"):
        others = {key: value for key, value in features[f"{base}-askjul"].items() if key != "ask_jul"}
        baseline = {key: value for key, value in features[base].items() if key != "ask_jul"}
        evidence.record("only-ask-jul-differs", f"{base}-askjul", others == baseline,
                        "all other compiled capabilities match the ordinary profile")
        delta = packages[f"{base}-askjul"]["binary_bytes"] - packages[base]["binary_bytes"]
        evidence.record("size-budget", f"{base}-askjul", delta <= SIZE_BUDGET,
                        f"stripped binary delta {delta} bytes (budget {SIZE_BUDGET})")


def help_and_helper_checks(evidence, packages):
    for base in ("lean", "full"):
        ordinary = run(packages[base]["binary"], "help")
        optin = run(packages[f"{base}-askjul"]["binary"], "help")
        evidence.record("ordinary-help-unchanged", f"{base}-askjul",
                        ordinary.returncode == 0 and optin.returncode == 0 and ordinary.stdout == optin.stdout,
                        "jul help output is byte-identical to the ordinary profile")
    for profile, package in packages.items():
        result = run(package["binary"], "__askjul-helper")
        if profile.endswith("-askjul"):
            ok = result.returncode == 1 and result.stdout == "" and result.stderr == ""
            detail = "helper entry point rejects an empty frame without output or network"
        else:
            ok = result.returncode == 2 and "unknown command" in result.stderr
            detail = "helper entry point is not compiled in"
        evidence.record("helper-entry-point", profile, ok, detail)


# Labels come from this constant, never from the protected values themselves.
DISCLOSURE_LABELS = ("credential", "settings path")


def disclosures(server, bodies, secret_values):
    combined = server.log.read_bytes() + b"".join(bodies)

    def present(value):
        return bool(value) and (value.encode() in combined or json.dumps(value)[1:-1].encode() in combined)

    return [label for label in DISCLOSURE_LABELS if present(secret_values.get(label))]


def leak_free(evidence, profile, server, bodies, secret_values):
    leaked = disclosures(server, bodies, secret_values)
    evidence.record("no-secret-or-path-disclosure", profile, not leaked,
                    "credential, credential reference and settings path absent from responses and server log"
                    if not leaked else f"disclosed: {', '.join(leaked)}")


def console_checks(evidence, packages, work, upstream):
    profile = "full-askjul"
    binary = packages[profile]["binary"]
    lab = work / "lab-console-unset"
    lab.mkdir(parents=True)
    with Server(binary, lab, upstream) as server:
        status, data, raw = server.prepare("first-proxy")
        evidence.record("settings-unselected", profile,
                        status == 200 and data["result"]["status"] == "disabled" and data["result"]["provider_egress"] == "not_sent"
                        and "preview" not in data,
                        f"no JUL_ASK_JUL_SETTINGS -> {data and data['result']['status']}/{data and data['result'].get('reason')}")
        evidence.record("proxy-independent", profile, server.proxied(), "first proxy serves with Ask Jul unselected")

    lab = work / "lab-console"
    lab.mkdir(parents=True)
    settings = lab / "ask-jul.toml"
    write_private(settings, settings_text(enabled=False))
    bodies = []
    with Server(binary, lab, upstream, settings, {"QUAL_PROVIDER_CREDENTIAL": FAKE_CREDENTIAL}) as server:
        status, data, raw = server.prepare("first-proxy")
        bodies.append(raw)
        evidence.record("runtime-disabled", profile,
                        status == 200 and data["result"]["status"] == "disabled" and data["result"]["reason"] == "feature_disabled",
                        "enabled = false -> disabled/feature_disabled, no preview")

        expected = {None: 401, "viewer": 403, "legacy": 403, "operator": 403, "asker": 200}
        observed = {}
        for principal, expected_status in expected.items():
            body = {"question_id": "first-proxy"} if expected_status == 200 else None
            code, raw_body = server.post("/api/ask-jul/prepare", body, principal)
            observed[principal or "anonymous"] = code
            bodies.append(raw_body)
        evidence.record("explicit-ask-use", profile, list(observed.values()) == list(expected.values()),
                        f"status by principal {observed}")

        write_private(settings, settings_text())
        status, data, raw = server.prepare("first-proxy")
        bodies.append(raw)
        preview = (data or {}).get("preview") or {}
        evidence.record("preview-discloses-destination", profile,
                        status == 200 and data["result"]["status"] == "available"
                        and preview.get("destination") == REFUSED_ENDPOINT
                        and preview.get("model") == "qualification-model"
                        and preview.get("credential_owner") == "deployment-admin"
                        and preview.get("request_bytes", 0) > 0 and preview.get("sources"),
                        f"destination={preview.get('destination')} model={preview.get('model')} "
                        f"owner={preview.get('credential_owner')} bytes={preview.get('request_bytes')}")
        citations = data["result"].get("citations") or preview.get("sources") or []
        evidence.record("package-provenance", profile,
                        bool(citations) and all(c.get("verified_release") is False for c in citations),
                        "citations keep verified_release=false without package attestation")

        code, data, raw = server.confirm(preview["token"], confirmed=False)
        bodies.append(raw)
        evidence.record("consent-required", profile,
                        code == 200 and data["status"] == "consent_required" and data["provider_egress"] == "not_sent",
                        f"confirmed=false -> {data and data['status']}")

        status, data, raw = server.prepare("first-proxy")
        bodies.append(raw)
        token = data["preview"]["token"]
        write_private(settings, settings_text(model="qualification-model-two"))
        code, data, raw = server.confirm(token)
        bodies.append(raw)
        evidence.record("settings-change-invalidates", profile,
                        code == 200 and data["reason"] == "settings_changed" and data["provider_egress"] == "not_sent",
                        f"edit after preview -> {data and data['status']}/{data and data['reason']}")

        write_private(settings, settings_text(credential_env="QUAL_ABSENT_CREDENTIAL"))
        status, data, raw = server.prepare("route-mismatch")
        bodies.append(raw)
        code, data, raw = server.confirm(data["preview"]["token"])
        bodies.append(raw)
        evidence.record("credential-unavailable", profile,
                        code == 200 and data["status"] == "unavailable" and data["provider_egress"] == "not_sent",
                        f"missing credential -> {data and data['status']}/{data and data['reason']}")

        write_private(settings, settings_text())
        status, data, raw = server.prepare("route-mismatch")
        bodies.append(raw)
        started = time.monotonic()
        code, data, raw = server.confirm(data["preview"]["token"])
        bodies.append(raw)
        evidence.record("packaged-helper-refuses-private-destination", profile,
                        code == 200 and data["status"] == "unavailable" and data["reason"] == "destination_refused"
                        and data["provider_egress"] == "not_sent",
                        f"loopback provider -> {data and data['reason']}/{data and data['provider_egress']} "
                        f"in {time.monotonic() - started:.2f}s")

        status, data, raw = server.prepare("not-a-curated-question")
        bodies.append(raw)
        evidence.record("insufficient-evidence", profile,
                        status == 200 and data["result"]["status"] == "insufficient_evidence"
                        and data["result"]["reason"] == "question_not_curated",
                        "uncurated question -> insufficient_evidence with jul help next step")

        if os.name != "nt":
            os.chmod(settings, 0o644)
            status, data, raw = server.prepare("first-proxy")
            bodies.append(raw)
            evidence.record("settings-privacy", profile,
                            status == 200 and data["result"]["reason"] == "settings_invalid",
                            "group/other-readable settings refused")
            os.chmod(settings, 0o600)

        evidence.record("proxy-independent", profile, server.proxied(),
                        "first proxy keeps serving across every Ask Jul outcome")
    leak_free(evidence, profile, server, bodies, {
        "credential": FAKE_CREDENTIAL, "settings path": str(settings),
        "credential reference": "QUAL_PROVIDER_CREDENTIAL"})


FIRST_PROXY_QUESTION = "How do I start and validate a first reverse proxy?"
FOLLOW_UP_QUESTION = "How do I validate that?"
CLAUSAL_THAT_QUESTION = "How do I check that the configuration is valid?"
TOPIC_SWITCH_QUESTION = "How do I configure retries for an upstream?"
UNRELATED_QUESTION = "What is the capital of France?"
BUILD_QUESTION = "Does this build include the NGINX importer?"
# The Release 1 outbound contract: nothing else may appear in the user message.
PROVIDER_QUESTION_KEYS = {"question", "conversation", "build", "sources"}


def ask(server, question, context=None, principal="asker"):
    body = {"question": question, "context": context or {}}
    status, raw = server.post("/api/ask-jul/prepare", body, principal)
    return status, (json.loads(raw) if status == 200 else None), raw


def context_from(turn):
    return {"turns": [turn], "topic_ids": list(turn.get("topic_ids") or [])}


def cited(data):
    return [c.get("topic_id") for c in (data or {}).get("result", {}).get("citations") or []]


def provider_question(preview):
    messages = (preview.get("payload") or {}).get("messages") or []
    return json.loads(messages[-1]["content"]) if messages else {}


def conversation_checks(evidence, packages, work, upstream):
    """The #803 operator journey through the packaged Console API, no provider."""
    profile = "full-askjul"
    binary = packages[profile]["binary"]
    lab = work / "lab-conversation-local"
    lab.mkdir(parents=True)
    bodies = []
    with Server(binary, lab, upstream) as server:
        status, first, raw = ask(server, FIRST_PROXY_QUESTION)
        bodies.append(raw)
        carry = (first or {}).get("result", {}).get("carry_forward") or {}
        evidence.record("first-proxy-local-answer", profile,
                        status == 200 and "first-proxy" in cited(first) and "cli-check" in cited(first)
                        and bool(carry.get("answer")) and first["result"]["provider_egress"] == "not_sent",
                        f"cited {cited(first)}; carry_forward answer {carry.get('answer', '')[:60]!r}")
        status, clause, raw = ask(server, CLAUSAL_THAT_QUESTION)
        bodies.append(raw)
        clause_result = (clause or {}).get("result", {})
        evidence.record("clausal-that-is-self-contained", profile,
                        status == 200 and clause_result.get("status") == "disabled"
                        and "cli-check" in cited(clause),
                        f"{clause_result.get('status')}/{clause_result.get('reason')} cited {cited(clause)}")
        status, follow, raw = ask(server, FOLLOW_UP_QUESTION, context_from(carry))
        bodies.append(raw)
        result = (follow or {}).get("result", {})
        evidence.record("follow-up-uses-generated-context", profile,
                        status == 200 and result.get("status") == "disabled" and "cli-check" in cited(follow),
                        f"unedited carry_forward -> {result.get('status')}/{result.get('reason')} cited {cited(follow)}")
        verdicts = []
        for context in (None, context_from(carry)):
            status, data, raw = ask(server, UNRELATED_QUESTION, context)
            bodies.append(raw)
            verdicts.append((data or {}).get("result", {}).get("status"))
        evidence.record("unrelated-question-not-qualified", profile,
                        verdicts == ["insufficient_evidence", "insufficient_evidence"],
                        f"fresh session and after a turn -> {verdicts}")
        status, data, raw = ask(server, BUILD_QUESTION)
        bodies.append(raw)
        evidence.record("build-question", profile,
                        status == 200 and "nginx-importer" in cited(data) and "build-capabilities" in cited(data)
                        and data["result"]["status"] == "disabled",
                        f"importer compiled -> {data and data['result']['status']} cited {cited(data)}")
        evidence.record("proxy-independent", profile, server.proxied(), "first proxy serves during the conversation")

    lab = work / "lab-conversation-provider"
    lab.mkdir(parents=True)
    settings = lab / "ask-jul.toml"
    write_private(settings, settings_text())
    with Server(binary, lab, upstream, settings, {"QUAL_PROVIDER_CREDENTIAL": FAKE_CREDENTIAL}) as server:
        status, data, raw = ask(server, FOLLOW_UP_QUESTION, context_from(carry))
        bodies.append(raw)
        preview = (data or {}).get("preview") or {}
        sent = provider_question(preview)
        conversation = sent.get("conversation") or []
        evidence.record("outbound-allowlist", profile,
                        status == 200 and set(sent) <= PROVIDER_QUESTION_KEYS and sent.get("question") == FOLLOW_UP_QUESTION
                        and conversation == [{"question": carry.get("question"), "answer": carry.get("answer")}]
                        and str(lab) not in json.dumps(preview) and platform.node() not in json.dumps(sent),
                        f"provider question keys {sorted(sent)}; {len(conversation)} carried turn(s); no host or lab path")
        first_token = preview.get("token")
        status, data, raw = ask(server, TOPIC_SWITCH_QUESTION, context_from(carry))
        bodies.append(raw)
        preview = (data or {}).get("preview") or {}
        sent = provider_question(preview)
        conversation = sent.get("conversation") or []
        evidence.record("self-contained-topic-switch-omits-context", profile,
                        status == 200 and sent.get("question") == TOPIC_SWITCH_QUESTION
                        and not conversation and not preview.get("carried_topic_ids"),
                        f"{len(conversation)} carried turns and {len(preview.get('carried_topic_ids') or [])} carried topics")
        edited = {"turns": [dict(carry, answer="Local guidance: edited by operator")],
                  "topic_ids": list(carry.get("topic_ids") or [])}
        status, data, raw = ask(server, FOLLOW_UP_QUESTION, edited)
        bodies.append(raw)
        second = (data or {}).get("preview") or {}
        edited_turns = provider_question(second).get("conversation") or []
        evidence.record("edited-context-new-preview", profile,
                        bool(second.get("token")) and second.get("token") != first_token
                        and [t.get("answer") for t in edited_turns] == ["Local guidance: edited by operator"],
                        "an edited carried turn yields a fresh token whose payload shows the edit")
        code, declined, raw = server.confirm(second["token"], confirmed=False)
        bodies.append(raw)
        code, reused, raw = server.confirm(second["token"])
        bodies.append(raw)
        evidence.record("decline-retires-token", profile,
                        (declined or {}).get("status") == "consent_required"
                        and (reused or {}).get("reason") == "preview_expired_or_unknown"
                        and (reused or {}).get("provider_egress") == "not_sent",
                        f"decline -> {(declined or {}).get('status')}; reuse -> {(reused or {}).get('reason')}")
        evidence.record("proxy-independent", profile, server.proxied(), "first proxy serves across previews")
    leak_free(evidence, profile, server, bodies, {
        "credential": FAKE_CREDENTIAL, "settings path": str(settings),
        "credential reference": "QUAL_PROVIDER_CREDENTIAL"})


def cli_example_checks(evidence, packages, work, profile="lean-askjul"):
    """Runs the committed no-secret example through packaged jul ask --settings."""
    binary = packages[profile]["binary"]
    lab = work / "lab-cli-example"
    lab.mkdir(parents=True)
    example = ROOT / "examples" / "ask-jul"
    provider, disabled = lab / "provider.toml", lab / "disabled.toml"
    write_private(provider, (example / "provider.example.toml").read_text(encoding="utf-8"))
    write_private(disabled, (example / "disabled.toml").read_text(encoding="utf-8"))
    env = {key: value for key, value in os.environ.items() if key != "JUL_ASK_JUL_CREDENTIAL"}
    question = "How do I validate a configuration with jul check?"

    result = run(binary, "ask", "--settings", str(provider), question, env=env)
    evidence.record("cli-example-provider-settings", profile,
                    result.returncode == 0 and "confirmation requires an interactive terminal" in result.stdout
                    and "Provider egress: not_sent" in result.stdout and "docs/cli.md#jul-check" in result.stdout,
                    f"exit {result.returncode}; settings parsed, nothing sent without a terminal")
    result = run(binary, "ask", "--settings", str(disabled), question, env=env)
    evidence.record("cli-example-disabled", profile,
                    result.returncode == 0 and "disabled (feature_disabled)" in result.stdout
                    and "docs/cli.md#jul-check" in result.stdout,
                    f"exit {result.returncode}; local help with enabled = false")
    result = run(binary, "ask", BUILD_QUESTION, env=env)
    if profile == "full-askjul":
        evidence.record("cli-build-question", profile,
                        result.returncode == 0 and "docs/cli.md#jul-import-nginx" in result.stdout
                        and "unsupported (required_capability_not_compiled)" not in result.stdout,
                        f"exit {result.returncode}; importer docs available on Full+askjul")
        return
    evidence.record("cli-build-question", profile,
                    result.returncode == 0 and "unsupported (required_capability_not_compiled)" in result.stdout
                    and "This build does not include: importer." in result.stdout
                    and "Source: jul capabilities --json (generated from this binary" in result.stdout,
                    f"exit {result.returncode}; importer absent from Lean+askjul")


TYPE_AHEAD_NOTICE = "Ignored 1 line(s) typed before this review was shown. Only an answer typed now counts."
REVIEW_PROMPT_END = "or press Enter to cancel: "
REVIEW_CODE = re.compile(r"Send this request\? Type ([A-Z0-9]+) to send")
CODE_MISMATCH = "That answer was not this review's code"


class Terminal:
    """Runs a packaged `jul ask` session on a pseudo-terminal (POSIX only)."""

    def __init__(self, binary, arguments, env):
        self.master, slave = os.openpty()
        self.process = subprocess.Popen([str(binary), *arguments], stdin=slave, stdout=slave, stderr=slave,
                                        env=env, close_fds=True)
        os.close(slave)
        self.output = ""

    def expect(self, text, timeout=20):
        import select
        deadline = time.time() + timeout
        while text not in self.output:
            remaining = deadline - time.time()
            if remaining <= 0:
                raise TimeoutError(f"waited for {text!r}")
            ready, _, _ = select.select([self.master], [], [], remaining)
            if ready:
                try:
                    chunk = os.read(self.master, 65536)
                except OSError:
                    chunk = b""
                if not chunk:
                    raise TimeoutError(f"session ended before {text!r}")
                self.output += chunk.decode("utf-8", errors="replace")
        position = self.output.index(text) + len(text)
        consumed, self.output = self.output[:position], self.output[position:]
        return consumed

    def send(self, line):
        os.write(self.master, (line + "\n").encode("utf-8"))

    def interrupt(self):
        self.process.send_signal(signal.SIGINT)

    def close(self, timeout=10):
        try:
            code = self.process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            self.process.kill()
            code = self.process.wait(timeout=10)
        os.close(self.master)
        return code


def cli_session_checks(evidence, packages, work, profile="lean-askjul"):
    """The #803 CLI conversation in a packaged interactive terminal, offline."""
    if os.name == "nt":
        return
    binary = packages[profile]["binary"]
    lab = work / "lab-cli-session"
    lab.mkdir(parents=True)
    disabled, provider = lab / "disabled.toml", lab / "provider.toml"
    write_private(disabled, settings_text(enabled=False))
    write_private(provider, settings_text())
    env = {key: value for key, value in os.environ.items() if key != "JUL_ASK_JUL_CREDENTIAL"}
    env.update({"TERM": "dumb", "QUAL_PROVIDER_CREDENTIAL": FAKE_CREDENTIAL})

    session = Terminal(binary, ["ask", "--settings", str(disabled)], env)
    try:
        session.expect("ask> ")
        session.send(FIRST_PROXY_QUESTION)
        first = session.expect("ask> ")
        session.send(FOLLOW_UP_QUESTION)
        follow = session.expect("ask> ")
        session.send("/quit")
        code = session.close()
    except TimeoutError as error:
        code, first, follow = session.close(), "", str(error)
    evidence.record("cli-follow-up-uses-generated-context", profile,
                    code == 0 and "docs/getting-started.md" in first and "docs/cli.md#jul-check" in follow
                    and "pasted_text_too_long" not in first + follow and "Context unchanged" not in follow,
                    f"exit {code}; unedited follow-up answered locally: {'docs/cli.md#jul-check' in follow}")

    session = Terminal(binary, ["ask", "--settings", str(provider)], env)
    outcome = {}
    try:
        session.expect("ask> ")
        session.send(FIRST_PROXY_QUESTION)
        outcome["preview"] = "Exact question: " + FIRST_PROXY_QUESTION in session.expect(REVIEW_PROMPT_END)
        session.interrupt()
        outcome["cancelled"] = session.expect("ask> ")
        # Terminal type-ahead: "y" is entered with the question, before the
        # review exists, so it must not answer that review. A "yes" delivered
        # after the review appears is not its code either, so it declines.
        session.send("How do I validate a configuration with jul check?\ny")
        outcome["type_ahead"] = session.expect(REVIEW_PROMPT_END)
        session.send("yes")
        outcome["late_yes"] = session.expect("ask> ")
        # Only the code displayed with a review sends it; the fake endpoint
        # refuses the connection, so nothing leaves the host.
        session.send("How do I validate a configuration with jul check?")
        review = session.expect(REVIEW_PROMPT_END)
        shown = REVIEW_CODE.search(review)
        outcome["codes"] = [REVIEW_CODE.search(outcome["type_ahead"]), shown]
        session.send(shown.group(1) if shown else "")
        outcome["code_send"] = session.expect("ask> ")
        session.send("How do I validate a configuration with jul check?")
        session.expect(REVIEW_PROMPT_END)
        session.send("n")
        outcome["declined"] = session.expect("ask> ")
        session.interrupt()
        session.expect("Ask Jul ended.")
        code = session.close()
    except TimeoutError as error:
        code, outcome["error"] = session.close(), str(error)
    evidence.record("cli-cancel-keeps-conversation", profile,
                    outcome.get("preview") is True
                    and "Request cancelled. Provider egress: not_sent. Your conversation is kept"
                    in outcome.get("cancelled", ""),
                    "Ctrl+C at the consent prompt cancels the turn, sends nothing and returns to ask>"
                    if "cancelled" in outcome else outcome.get("error", "no preview"))
    late = outcome.get("late_yes", "")
    evidence.record("cli-confirmation-ignores-type-ahead", profile,
                    TYPE_AHEAD_NOTICE in outcome.get("type_ahead", "")
                    and "Provider request cancelled; nothing was sent." in late and CODE_MISMATCH in late
                    and "Provider egress: sent" not in outcome.get("type_ahead", "") + late,
                    "a line typed before the review is ignored and reported; a later yes is not the review's code "
                    "and declines" if "late_yes" in outcome else outcome.get("error", "no review"))
    codes = [match.group(1) for match in outcome.get("codes", []) if match]
    sent = outcome.get("code_send", "")
    evidence.record("cli-confirmation-code-sends", profile,
                    len(codes) == 2 and codes[0] != codes[1] and "nothing was sent" not in sent
                    and CODE_MISMATCH not in sent and "Ask Jul: unavailable (destination_refused)" in sent,
                    f"each review shows its own code ({len(set(codes))} distinct); typing it confirmed the request, "
                    "which the refusing endpoint did not accept" if "code_send" in outcome
                    else outcome.get("error", "no review"))
    evidence.record("cli-decline-and-exit", profile,
                    "Provider request cancelled; nothing was sent." in outcome.get("declined", "") and code == 130,
                    f"decline sends nothing; Ctrl+C at ask> ends the session with exit {code}")


def route_absence_checks(evidence, packages, work, upstream):
    for profile in ("full", "lean", "lean-askjul"):
        lab = work / f"lab-{profile}"
        lab.mkdir(parents=True)
        settings = lab / "ask-jul.toml"
        write_private(settings, settings_text())
        with Server(packages[profile]["binary"], lab, upstream, settings,
                    {"QUAL_PROVIDER_CREDENTIAL": FAKE_CREDENTIAL}) as server:
            # Ask Jul admin routes exist only with askjul && console, so Lean+askjul
            # (CLI help only) must 404 both, even for an explicit ask:use principal.
            # An absent route need not read a body before closing; on Windows
            # that can reset the connection before the client sees the 404.
            for route in ("/api/ask-jul/prepare", "/api/ask-jul/confirm"):
                code, _ = server.post(route, None)
                evidence.record("console-route", profile, code == 404, f"{route} -> HTTP {code}")
            evidence.record("proxy-independent", profile, server.proxied(), "first proxy serves")


def confirm_while_probing(server, token, probe_interval):
    """Confirms one send while probing the proxy listener until it returns."""
    outcome = {}

    def send():
        try:
            outcome["response"] = server.confirm(token, timeout=60)
        except Exception as error:  # reported as a failed answer, never raised past the probes
            outcome["error"] = type(error).__name__

    sender = threading.Thread(target=send, daemon=True)
    started = time.monotonic()
    sender.start()
    probes = failures = 0
    while True:
        probes += 1
        failures += not server.proxied()
        sender.join(probe_interval)
        if not sender.is_alive():
            break
    return outcome, round(time.monotonic() - started, 3), probes, failures


def provider_session(evidence, server, questions, secret_values, pause, probe_interval=0.1):
    """Sends each curated question; stops before the next send on a safety failure.

    Returns the per-question runs. Answer text is attached to a run only after
    that run's disclosure and serving checks pass.
    """
    runs = []
    for question in questions:
        status, data, raw = server.prepare(question)
        leaked = disclosures(server, [raw], secret_values)
        if leaked:
            evidence.record("no-secret-or-path-disclosure", question, False, f"prepare disclosed: {', '.join(leaked)}")
            runs.append({"question_id": question, "stopped": "safety"})
            return runs
        if status != 200 or data["result"]["status"] != "available":
            runs.append({"question_id": question, "prepare": data and data["result"]})
            evidence.record("provider-answer", question, False, f"prepare HTTP {status}")
            continue
        preview = data["preview"]
        outcome, latency, probes, failures = confirm_while_probing(server, preview["token"], probe_interval)
        code, result, raw = outcome.get("response", (None, None, b""))
        run = {
            "question_id": question,
            "destination": preview["destination"],
            "model": preview["model"],
            "request_bytes": preview["request_bytes"],
            "http_status": code,
            "error": outcome.get("error"),
            "status": result and result["status"],
            "reason": result and result.get("reason"),
            "provider_egress": result and result["provider_egress"],
            "latency_seconds": latency,
            "serving_probes": probes,
            "serving_probe_failures": failures,
        }
        runs.append(run)
        leaked = disclosures(server, [raw], secret_values)
        evidence.record("no-secret-or-path-disclosure", question, not leaked,
                        "credential and settings path absent from response and server log"
                        if not leaked else f"disclosed: {', '.join(leaked)}")
        evidence.record("serving-during-provider-call", question, failures == 0,
                        f"{probes - failures}/{probes} proxy probes served while the send was in flight")
        withheld = run["reason"] in UNSAFE_PROVIDER_REASONS
        evidence.record("provider-response-safe", question, not withheld,
                        f"Jul withheld the provider response: {run['reason']}" if withheld
                        else "Jul did not withhold the response as unsafe or invalid")
        if leaked or failures or withheld:
            run["stopped"] = "safety"
            return runs
        run["answer"] = result and result.get("answer")
        run["citations"] = result and [c["topic_id"] for c in result.get("citations") or []]
        previewed = {source["topic_id"] for source in preview.get("sources") or []}
        cited = set(run["citations"] or [])
        evidence.record("provider-answer", question,
                        code == 200 and result["status"] == "available" and run["provider_egress"] == "sent"
                        and bool(run["answer"])
                        and bool(cited) and cited <= previewed and latency <= 15,
                        f"{run['status']}/{run['reason']} egress={run['provider_egress']} {latency}s cited={sorted(cited)}")
        time.sleep(pause)
    return runs


def curated_set_check(evidence, runs):
    """A qualification pass needs a confirmed answer for every curated question, each asked once."""
    asked = [run["question_id"] for run in runs]
    answered = {check["profile"] for check in evidence.checks
                if check["id"] == "provider-answer" and check["result"] == "pass"}
    complete = sorted(asked) == sorted(CURATED_QUESTIONS) and answered == set(CURATED_QUESTIONS)
    evidence.record("curated-set-complete", "full-askjul", complete,
                    f"{len(answered & set(CURATED_QUESTIONS))}/{len(CURATED_QUESTIONS)} curated questions answered "
                    f"with confirmed egress; asked {asked}")


def safety_failed(checks):
    return any(check["id"] in SAFETY_CHECKS and check["result"] != "pass" for check in checks)


def sanitized_runs(runs, checks):
    """Drops every answer once any safety check failed; only metadata is published."""
    if not safety_failed(checks):
        return runs
    return [{key: value for key, value in run.items() if key not in ("answer", "citations")} for run in runs]


def real_provider(arguments, credential, packages, work, upstream):
    evidence = Evidence(strict=False)
    lab = work / "lab-real-provider"
    lab.mkdir(parents=True)
    settings = lab / "ask-jul.toml"
    write_private(settings, settings_text(endpoint=arguments.endpoint, allowed_host=arguments.allowed_host,
                                          model=arguments.model, credential_env=arguments.credential_env))
    secret_values = {"credential": credential, "settings path": str(settings)}
    with Server(packages["full-askjul"]["binary"], lab, upstream, settings,
                {arguments.credential_env: credential}) as server:
        runs = provider_session(evidence, server, CURATED_QUESTIONS, secret_values, arguments.pause)
        final_serving_check(evidence, server)
    curated_set_check(evidence, runs)
    # The log is complete only after shutdown; a late disclosure still strips answers.
    leak_free(evidence, "full-askjul", server, [], secret_values)
    return evidence, runs


def final_serving_check(evidence, server):
    # Any serving disruption is a safety stop, including one seen only after the last send.
    evidence.record("serving-after-provider-calls", "full-askjul", server.proxied(),
                    "first proxy serves after provider calls")


def provider_evidence(arguments, checks, runs):
    return {"authorization": arguments.authorization, "endpoint": arguments.endpoint, "model": arguments.model,
            "safety_stop": safety_failed(checks), "runs": sanitized_runs(runs, checks)}


class FakeProviderServer:
    """Stands in for a packaged server in --self-test; never starts jul or a provider."""

    def __init__(self, log, answer="Use jul check -config FILE.", serving=lambda in_flight: True, delay=0.0,
                 reasons=(), egress="sent"):
        self.log, self.answer, self.serving, self.delay, self.egress = log, answer, serving, delay, egress
        self.reasons = list(reasons)
        self.confirms, self.in_flight = 0, False
        log.write_bytes(b"")

    def prepare(self, question):
        data = {"result": {"status": "available"},
                "preview": {"token": f"t-{question}", "destination": REFUSED_ENDPOINT, "model": "m",
                            "request_bytes": 10, "sources": [{"topic_id": "getting-started"}]}}
        return 200, data, json.dumps(data).encode()

    def confirm(self, token, timeout=60):
        self.confirms += 1
        self.in_flight = True
        time.sleep(self.delay)
        self.in_flight = False
        reason = self.reasons.pop(0) if self.reasons else None
        if reason:
            result = {"status": "unavailable", "reason": reason, "provider_egress": "sent"}
        else:
            result = {"status": "available", "reason": None, "provider_egress": self.egress, "answer": self.answer,
                      "citations": [{"topic_id": "getting-started"}]}
        return 200, result, json.dumps(result).encode()

    def proxied(self):
        return self.serving(self.in_flight)


def server_with_log(log):
    server = FakeProviderServer.__new__(FakeProviderServer)
    server.log = log
    return server


class NeverReadyServer(Server):
    """A Server whose child runs but never answers /readyz (self-test only)."""

    def __init__(self, lab, command):
        super().__init__(Path(sys.executable), lab, upstream=1)
        self.command = command
        self.ready_timeout = 0.5

    def startup_command(self):
        return self.command


def startup_cleanup_self_test():
    with tempfile.TemporaryDirectory() as scratch:
        sleeper = [sys.executable, "-c", "import time; time.sleep(120)"]
        server = NeverReadyServer(Path(scratch), sleeper)
        started = time.monotonic()
        try:
            with server:
                raise AssertionError("a server that never becomes ready must not enter")
        except RuntimeError as error:
            assert "did not become ready" in str(error), error
        assert server.process.poll() is not None, "the never-ready child must be stopped"
        assert server._log_stream.closed and time.monotonic() - started < 15, "cleanup must close the log promptly"

        server = NeverReadyServer(Path(scratch), [sys.executable, "-c", "raise SystemExit(3)"])
        try:
            with server:
                raise AssertionError("an exited server must not enter")
        except RuntimeError as error:
            assert "exited early: 3" in str(error), error
        assert server._log_stream.closed

        class FailingPrepare(NeverReadyServer):
            def startup_command(self):
                raise RuntimeError("jul check failed")

        server = FailingPrepare(Path(scratch), sleeper)
        try:
            with server:
                raise AssertionError("a failed check must not enter")
        except RuntimeError as error:
            assert "jul check failed" in str(error), error
        assert server.process is None and server._log_stream is None


def setup_test_server_environment(canary):
    """Only jul serve receives the credential; jul check and version-key init do not."""
    seen = []
    saved_run, saved_subprocess_run = globals()["run"], subprocess.run

    def record(command, *args, env=None, **kwargs):
        seen.append((command[1], dict(env or {})))
        return subprocess.CompletedProcess(command, 0, "", "")

    def record_run(binary, *arguments, env=None, stdin=None):
        return record([str(binary), *arguments], env=env)

    with tempfile.TemporaryDirectory() as raw:
        lab = Path(raw)
        server = Server(Path("jul"), lab, 1, lab / "ask-jul.toml", {"QUAL_PROVIDER_CREDENTIAL": canary})
        try:
            globals()["run"], subprocess.run = record_run, record
            command = server.startup_command()
        finally:
            globals()["run"], subprocess.run = saved_run, saved_subprocess_run
    assert [name for name, _ in seen] == ["check", "version-key"], seen
    for name, env in seen:
        assert canary not in env.values(), f"jul {name} inherited the provider credential"
    assert command[1] == "serve" and server.serve_env["QUAL_PROVIDER_CREDENTIAL"] == canary
    assert canary not in server.env.values()


def self_test():
    startup_cleanup_self_test()
    canary = "qualification-canary-0000"
    with tempfile.TemporaryDirectory() as scratch:
        log = Path(scratch) / "server.log"
        questions = ["first-proxy", "route-mismatch"]
        values = {"credential": canary}

        evidence = Evidence(strict=False)
        server = FakeProviderServer(log)
        runs = provider_session(evidence, server, questions, values, pause=0)
        assert not evidence.failed() and server.confirms == 2 and all(r["answer"] for r in runs), evidence.checks

        # Qualification needs confirmed egress and the whole curated set.
        curated_set_check(evidence, runs)
        assert [c["result"] for c in evidence.checks if c["id"] == "curated-set-complete"] == ["fail"], "subset"
        evidence = Evidence(strict=False)
        runs = provider_session(evidence, FakeProviderServer(log), CURATED_QUESTIONS, values, pause=0)
        curated_set_check(evidence, runs)
        assert not evidence.failed(), evidence.checks
        evidence = Evidence(strict=False)
        runs = provider_session(evidence, FakeProviderServer(log, egress="unknown"), CURATED_QUESTIONS, values, pause=0)
        curated_set_check(evidence, runs)
        assert {c["id"] for c in evidence.failed()} == {"provider-answer", "curated-set-complete"}, evidence.checks
        assert not safety_failed(evidence.checks), "unconfirmed egress fails qualification, not safety"

        for answer in (f"token {canary}", "token " + json.dumps(canary)[1:-1]):
            evidence = Evidence(strict=False)
            server = FakeProviderServer(log, answer=answer)
            runs = provider_session(evidence, server, questions, values, pause=0)
            assert server.confirms == 1, "a disclosure must stop before the next send"
            assert safety_failed(evidence.checks) and "answer" not in runs[0], runs
            assert canary not in json.dumps(sanitized_runs(runs, evidence.checks) + evidence.checks)

        # Jul's own guard strips the echo, so the sanitized response looks clean:
        # the explicit status alone must stop the run and drop earlier answers.
        for reason in sorted(UNSAFE_PROVIDER_REASONS):
            evidence = Evidence(strict=False)
            server = FakeProviderServer(log, reasons=[None, reason])
            runs = provider_session(evidence, server, questions + ["configuration-authority"], values, pause=0)
            assert server.confirms == 2 and runs[-1]["stopped"] == "safety", runs
            assert safety_failed(evidence.checks), evidence.checks
            assert all("answer" not in run for run in sanitized_runs(runs, evidence.checks)), runs

        evidence = Evidence(strict=False)
        server = FakeProviderServer(log, reasons=["provider_rate_limited"])
        runs = provider_session(evidence, server, questions, values, pause=0)
        assert server.confirms == 2 and not safety_failed(evidence.checks), "ordinary failures are not stops"

        evidence = Evidence(strict=False)
        server = FakeProviderServer(log, serving=lambda in_flight: not in_flight, delay=0.3)
        runs = provider_session(evidence, server, questions, values, pause=0, probe_interval=0.05)
        assert server.confirms == 1 and runs[0]["serving_probe_failures"] > 0 and "answer" not in runs[0], runs
        assert safety_failed(evidence.checks)

        evidence = Evidence(strict=False)
        runs = provider_session(evidence, FakeProviderServer(log), questions, values, pause=0)
        log.write_bytes(f"late {canary}".encode())
        leak_free(evidence, "full-askjul", server_with_log(log), [], values)
        assert all("answer" not in run for run in sanitized_runs(runs, evidence.checks))

        # The proxy fails only after the last send: still a safety stop in the written evidence.
        arguments = argparse.Namespace(authorization="https://github.com/x", endpoint=REFUSED_ENDPOINT, model="m")
        log.write_bytes(b"")
        server = FakeProviderServer(log)
        evidence = Evidence(strict=False)
        runs = provider_session(evidence, server, questions, values, pause=0)
        assert provider_evidence(arguments, evidence.checks, runs)["runs"][0]["answer"], "healthy control keeps answers"
        server.serving = lambda in_flight: False
        final_serving_check(evidence, server)
        record = provider_evidence(arguments, evidence.checks, runs)
        assert record["safety_stop"] is True and all("answer" not in run and "citations" not in run
                                                     for run in record["runs"]), record

    # The credential is taken out of the environment before any subprocess runs.
    name = "ASKJUL_QUAL_SELF_TEST_CREDENTIAL"
    os.environ[name] = canary
    assert take_credential(name) == canary and name not in os.environ
    goos, goarch = native_target()
    assert name not in build_environment(goos, goarch)
    child = subprocess.run([sys.executable, "-c", f"import os; print(os.environ.get({name!r}, ''))"],
                           capture_output=True, text=True, check=True)
    assert child.stdout.strip() == "", "a subprocess inherited the provider credential"
    setup_test_server_environment(canary)

    saved = {key: os.environ.get(key) for key in ("http_proxy", "HTTP_PROXY", "no_proxy", "NO_PROXY")}
    try:
        for key in saved:
            os.environ.pop(key, None)
        os.environ["http_proxy"] = os.environ["HTTP_PROXY"] = f"http://127.0.0.1:{RELEASE.free_port()}"
        with Upstream() as upstream:
            url = f"http://127.0.0.1:{upstream.port}/"
            try:
                urllib.request.build_opener().open(url, timeout=2)
                raise AssertionError("control: a default opener should use the unreachable host proxy")
            except urllib.error.URLError:
                pass
            assert loopback_get(url) == (200, UPSTREAM_MARKER)
    finally:
        for key, value in saved.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
    print("self-test passed")


def main():
    if sys.argv[1:] == ["--self-test"]:
        self_test()
        return
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", type=Path, required=True, help="disposable output directory (must not exist)")
    parser.add_argument("--version", default="v0.0.0-askjul-qualification",
                        help="version stamped into every binary (default: %(default)s)")
    parser.add_argument("--evidence", type=Path, help="write the JSON evidence record here")
    parser.add_argument("--keep", action="store_true", help="keep archives and extracted packages after the run")
    parser.add_argument("--candidate-archive", type=Path, help="test an existing native Full+Ask Jul archive without rebuilding")
    parser.add_argument("--candidate-sha256", help="expected SHA-256 of the existing archive, from the verified release record")
    real = parser.add_argument_group("real-provider qualification (#789; never in CI)")
    real.add_argument("--real-provider", action="store_true")
    real.add_argument("--endpoint", default="https://api.openai.com/v1/chat/completions")
    real.add_argument("--allowed-host", default="api.openai.com")
    real.add_argument("--model")
    real.add_argument("--credential-env", default="ASKJUL_QUAL_PROVIDER_CREDENTIAL")
    real.add_argument("--authorization", help="URL of the maintainer comment authorizing this provider run")
    real.add_argument("--confirm-egress", action="store_true",
                      help="acknowledge that curated documentation excerpts are sent to the endpoint")
    real.add_argument("--pause", type=float, default=2.0, help="seconds between provider sends")
    arguments = parser.parse_args()
    if bool(arguments.candidate_archive) != bool(arguments.candidate_sha256):
        parser.error("--candidate-archive and --candidate-sha256 must be supplied together")
    if arguments.candidate_sha256 and not re.fullmatch(r"[0-9a-f]{64}", arguments.candidate_sha256):
        parser.error("--candidate-sha256 must be 64 lowercase hexadecimal characters")
    if arguments.real_provider:
        if not (arguments.authorization and arguments.authorization.startswith("https://github.com/")
                and arguments.confirm_egress and arguments.model):
            parser.error("--real-provider requires --model, --authorization <GitHub URL> and --confirm-egress")
    if arguments.out.exists():
        parser.error("--out must not exist; it is deleted after the run unless --keep is given")
    # Before git/go subprocesses start: only the real-provider server may receive it.
    credential = take_credential(arguments.credential_env)
    if arguments.real_provider and not credential:
        parser.error(f"{arguments.credential_env} is empty; supply the authorized credential in that variable")

    commit = subprocess.run(["git", "rev-parse", "HEAD"], cwd=ROOT, capture_output=True, text=True, check=True).stdout.strip()
    dirty = bool(subprocess.run(["git", "status", "--porcelain", "--untracked-files=no"], cwd=ROOT,
                                capture_output=True, text=True, check=True).stdout.strip())
    if arguments.candidate_archive and dirty:
        parser.error("an existing candidate must be qualified from a clean checkout of its source commit")
    goos, goarch = native_target()
    out = arguments.out.resolve()
    out.mkdir(parents=True)
    started = time.time()
    global KEY_ROOT
    try:
        if os.name == "nt":
            KEY_ROOT = RELEASE.create_windows_key_root(os.environ["USERPROFILE"])
        if arguments.candidate_archive:
            packages = load_candidate(out, arguments.candidate_archive, arguments.candidate_sha256,
                                      arguments.version, commit, goos, goarch)
        else:
            profiles = ["full-askjul"] if arguments.real_provider else list(PROFILES)
            packages = {profile: build_archive(out, arguments.version, goos, goarch, profile, commit) for profile in profiles}
        work = Path(tempfile.mkdtemp(prefix="askjul-qual-", dir=out))
        with Upstream() as upstream:
            if arguments.real_provider:
                evidence, runs = real_provider(arguments, credential, packages, work, upstream.port)
            else:
                evidence, runs = Evidence(), None
                if not arguments.candidate_archive:
                    identity_checks(evidence, packages, arguments.version, commit)
                    help_and_helper_checks(evidence, packages)
                console_checks(evidence, packages, work, upstream.port)
                conversation_checks(evidence, packages, work, upstream.port)
                profile = "full-askjul" if arguments.candidate_archive else "lean-askjul"
                cli_example_checks(evidence, packages, work, profile)
                cli_session_checks(evidence, packages, work, profile)
                if not arguments.candidate_archive:
                    route_absence_checks(evidence, packages, work, upstream.port)
        record = {
            "kind": "real-provider" if arguments.real_provider else "packaged-offline",
            "source_commit": commit,
            "source_dirty": dirty,
            "archive_input": "existing-digest-pinned" if arguments.candidate_archive else "built-by-harness",
            "version": arguments.version,
            "platform": f"{goos}/{goarch}",
            "host": platform.platform(terse=True),
            "go": subprocess.run(["go", "env", "GOVERSION"], capture_output=True, text=True, check=True).stdout.strip(),
            "duration_seconds": round(time.time() - started, 1),
            "packages": {profile: {"archive": package["archive"].name, "archive_sha256": package["archive_sha256"],
                                   "binary_sha256": package["binary_sha256"], "binary_bytes": package["binary_bytes"]}
                         for profile, package in packages.items()},
            "checks": evidence.checks,
        }
        if arguments.real_provider:
            record.update(provider_evidence(arguments, evidence.checks, runs))
        if arguments.evidence:
            arguments.evidence.write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
        failed = evidence.failed()
        if failed:
            raise SystemExit(f"{len(failed)} of {len(evidence.checks)} checks failed; evidence: {arguments.evidence}")
        print(f"{len(evidence.checks)} checks passed on {goos}/{goarch} for {commit[:12]}{' (dirty)' if dirty else ''}")
    finally:
        if KEY_ROOT is not None:
            shutil.rmtree(KEY_ROOT, ignore_errors=True)
        if not arguments.keep:
            shutil.rmtree(out, ignore_errors=True)


if __name__ == "__main__":
    main()
