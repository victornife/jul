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


def build_archive(out, version, goos, goarch, profile, source_ref):
    ext = ".exe" if goos == "windows" else ""
    name = f"jul_{version}_{goos}_{goarch}_{profile}"
    stage = out / "stage" / name
    if stage.exists():
        shutil.rmtree(stage)
    (stage / "docs" / "assets").mkdir(parents=True)
    env = dict(os.environ, GOOS=goos, GOARCH=goarch, CGO_ENABLED="0")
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
    extracted = out / "extracted" / profile
    if extracted.exists():
        shutil.rmtree(extracted)
    extracted.mkdir(parents=True)
    RELEASE.unpack(archive, extracted)
    binary = extracted / name / f"jul{ext}"
    return {"name": name, "archive": archive, "archive_sha256": sha256(archive), "binary": binary,
            "binary_sha256": sha256(binary), "binary_bytes": binary.stat().st_size}


def run(binary, *arguments, env=None, stdin=subprocess.DEVNULL):
    return subprocess.run([str(binary), *arguments], capture_output=True, text=True, env=env, stdin=stdin, timeout=60)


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
        self.env.update(extra_env or {})
        self.process = None

    def __enter__(self):
        checked = run(self.binary, "check", "-config", str(self.config), env=self.env)
        if checked.returncode != 0:
            raise RuntimeError(f"jul check failed: {checked.stdout}{checked.stderr}")
        key = (KEY_ROOT / "private" / f"{self.lab.name}.key") if KEY_ROOT else self.lab / "effective-version.key"
        subprocess.run([str(self.binary), "version-key", "init", "-file", str(key)], env=self.env,
                       check=True, stdout=subprocess.DEVNULL)
        options = {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP} if os.name == "nt" else {}
        self._log_stream = open(self.log, "wb")
        self.process = subprocess.Popen([str(self.binary), "serve", "-config", str(self.config),
                                         "-effective-version-key-file", str(key)],
                                        stdout=self._log_stream, stderr=subprocess.STDOUT, env=self.env, **options)
        deadline = time.monotonic() + 30
        while True:
            if self.process.poll() is not None:
                raise RuntimeError(f"packaged server exited early: {self.process.returncode}")
            try:
                if RELEASE.request(f"http://127.0.0.1:{self.admin}/readyz")[0] == 200:
                    return self
            except (urllib.error.URLError, TimeoutError, ConnectionError):
                pass
            if time.monotonic() >= deadline:
                raise RuntimeError("packaged server did not become ready")
            time.sleep(0.1)

    def __exit__(self, *unused):
        if self.process and self.process.poll() is None:
            self.process.send_signal(signal.CTRL_BREAK_EVENT if os.name == "nt" else signal.SIGINT)
            try:
                self.process.wait(timeout=15)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait()
        self._log_stream.close()

    def proxied(self):
        return RELEASE.request(f"http://127.0.0.1:{self.traffic}/") == (200, UPSTREAM_MARKER)

    def post(self, path, body, principal="asker", timeout=30):
        headers = {"Content-Type": "application/json"}
        if principal:
            headers["Authorization"] = f"Bearer {self.tokens[principal]}"
        request = urllib.request.Request(f"http://127.0.0.1:{self.admin}{path}", data=json.dumps(body).encode(),
                                         headers=headers, method="POST")
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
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


def leak_free(evidence, profile, server, bodies, secret_values):
    log = server.log.read_bytes()
    combined = log + b"".join(bodies)
    leaked = [label for label, value in secret_values.items()
              if value and (value.encode() in combined or json.dumps(value)[1:-1].encode() in combined)]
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
        for principal in expected:
            code, raw_body = server.post("/api/ask-jul/prepare", {"question_id": "first-proxy"}, principal)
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


def route_absence_checks(evidence, packages, work, upstream):
    for profile in ("full", "lean", "lean-askjul"):
        lab = work / f"lab-{profile}"
        lab.mkdir(parents=True)
        settings = lab / "ask-jul.toml"
        write_private(settings, settings_text())
        with Server(packages[profile]["binary"], lab, upstream, settings,
                    {"QUAL_PROVIDER_CREDENTIAL": FAKE_CREDENTIAL}) as server:
            code, _ = server.post("/api/ask-jul/prepare", {"question_id": "first-proxy"})
            # Lean+askjul has no Console UI but still serves the RBAC-gated admin API route.
            evidence.record("console-route", profile, code == (200 if profile == "lean-askjul" else 404),
                            f"/api/ask-jul/prepare -> HTTP {code}")
            evidence.record("proxy-independent", profile, server.proxied(), "first proxy serves")


def real_provider(arguments, packages, work, upstream):
    credential = os.environ.get(arguments.credential_env, "")
    if not credential:
        raise SystemExit(f"{arguments.credential_env} is empty; supply the authorized credential in that variable")
    evidence = Evidence(strict=False)
    lab = work / "lab-real-provider"
    lab.mkdir(parents=True)
    settings = lab / "ask-jul.toml"
    write_private(settings, settings_text(endpoint=arguments.endpoint, allowed_host=arguments.allowed_host,
                                          model=arguments.model, credential_env=arguments.credential_env))
    runs = []
    bodies = []
    with Server(packages["full-askjul"]["binary"], lab, upstream, settings,
                {arguments.credential_env: credential}) as server:
        for question in arguments.questions:
            status, data, raw = server.prepare(question)
            bodies.append(raw)
            if status != 200 or data["result"]["status"] != "available":
                runs.append({"question_id": question, "prepare": data and data["result"]})
                evidence.record("provider-answer", question, False, f"prepare HTTP {status}")
                continue
            preview = data["preview"]
            started = time.monotonic()
            code, result, raw = server.confirm(preview["token"], timeout=60)
            bodies.append(raw)
            runs.append({
                "question_id": question,
                "destination": preview["destination"],
                "model": preview["model"],
                "request_bytes": preview["request_bytes"],
                "http_status": code,
                "status": result and result["status"],
                "reason": result and result.get("reason"),
                "provider_egress": result and result["provider_egress"],
                "latency_seconds": round(time.monotonic() - started, 3),
                "answer": result and result.get("answer"),
                "citations": result and [c["topic_id"] for c in result.get("citations") or []],
            })
            previewed = {source["topic_id"] for source in preview.get("sources") or []}
            cited = set(runs[-1]["citations"] or [])
            latency = runs[-1]["latency_seconds"]
            evidence.record("provider-answer", question,
                            code == 200 and result["status"] == "available" and bool(runs[-1]["answer"])
                            and bool(cited) and cited <= previewed and latency <= 15,
                            f"{result and result['status']}/{result and result.get('reason')} "
                            f"egress={result and result['provider_egress']} {latency}s cited={sorted(cited)}")
            time.sleep(arguments.pause)
        evidence.record("proxy-independent", "full-askjul", server.proxied(), "first proxy serves during provider calls")
    leak_free(evidence, "full-askjul", server, bodies, {"credential": credential, "settings path": str(settings)})
    return evidence, runs


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", type=Path, required=True, help="disposable output directory (must not exist)")
    parser.add_argument("--version", default="v0.0.0-askjul-qualification",
                        help="version stamped into every binary (default: %(default)s)")
    parser.add_argument("--evidence", type=Path, help="write the JSON evidence record here")
    parser.add_argument("--keep", action="store_true", help="keep archives and extracted packages after the run")
    real = parser.add_argument_group("real-provider qualification (#789; never in CI)")
    real.add_argument("--real-provider", action="store_true")
    real.add_argument("--endpoint", default="https://api.openai.com/v1/chat/completions")
    real.add_argument("--allowed-host", default="api.openai.com")
    real.add_argument("--model")
    real.add_argument("--credential-env", default="ASKJUL_QUAL_PROVIDER_CREDENTIAL")
    real.add_argument("--authorization", help="URL of the maintainer comment authorizing this provider run")
    real.add_argument("--confirm-egress", action="store_true",
                      help="acknowledge that curated documentation excerpts are sent to the endpoint")
    real.add_argument("--questions", nargs="+", default=list(CURATED_QUESTIONS))
    real.add_argument("--pause", type=float, default=2.0, help="seconds between provider sends")
    arguments = parser.parse_args()
    if arguments.real_provider:
        if not (arguments.authorization and arguments.authorization.startswith("https://github.com/")
                and arguments.confirm_egress and arguments.model):
            parser.error("--real-provider requires --model, --authorization <GitHub URL> and --confirm-egress")
    if arguments.out.exists():
        parser.error("--out must not exist; it is deleted after the run unless --keep is given")

    commit = subprocess.run(["git", "rev-parse", "HEAD"], cwd=ROOT, capture_output=True, text=True, check=True).stdout.strip()
    dirty = bool(subprocess.run(["git", "status", "--porcelain", "--untracked-files=no"], cwd=ROOT,
                                capture_output=True, text=True, check=True).stdout.strip())
    goos, goarch = native_target()
    out = arguments.out.resolve()
    out.mkdir(parents=True)
    started = time.time()
    global KEY_ROOT
    try:
        if os.name == "nt":
            KEY_ROOT = RELEASE.create_windows_key_root(os.environ["USERPROFILE"])
        profiles = ["full-askjul"] if arguments.real_provider else list(PROFILES)
        packages = {profile: build_archive(out, arguments.version, goos, goarch, profile, commit) for profile in profiles}
        work = Path(tempfile.mkdtemp(prefix="askjul-qual-", dir=out))
        with Upstream() as upstream:
            if arguments.real_provider:
                evidence, runs = real_provider(arguments, packages, work, upstream.port)
            else:
                evidence, runs = Evidence(), None
                identity_checks(evidence, packages, arguments.version, commit)
                help_and_helper_checks(evidence, packages)
                console_checks(evidence, packages, work, upstream.port)
                route_absence_checks(evidence, packages, work, upstream.port)
        record = {
            "kind": "real-provider" if arguments.real_provider else "packaged-offline",
            "source_commit": commit,
            "source_dirty": dirty,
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
            record.update({"authorization": arguments.authorization, "endpoint": arguments.endpoint,
                           "model": arguments.model, "runs": runs})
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
