#!/usr/bin/env python3
"""Exercise an extracted Darwin archive as a first-time operator would."""

from __future__ import annotations

import hashlib
import http.server
import importlib.util
import os
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

verifier_spec = importlib.util.spec_from_file_location(
    "release_package_verifier", Path(__file__).with_name("verify-release-packages.py"))
if verifier_spec is None or verifier_spec.loader is None:
    raise RuntimeError("could not load release package verifier")
release_verifier = importlib.util.module_from_spec(verifier_spec)
verifier_spec.loader.exec_module(release_verifier)


def unused_port() -> int:
    with socket.socket() as reserved:
        reserved.bind(("127.0.0.1", 0))
        return reserved.getsockname()[1]


def run_and_check(binary: Path, package: Path, args: list[str], url: str, expected: bytes, env: dict[str, str]) -> None:
    with tempfile.TemporaryFile(mode="w+t") as output:
        process = subprocess.Popen(
            [binary, *args],
            cwd=package,
            env=env,
            stdout=output,
            stderr=subprocess.STDOUT,
        )
        try:
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    raise RuntimeError(f"server exited early: {process.returncode}")
                try:
                    with urllib.request.urlopen(url, timeout=1) as response:
                        body = response.read()
                        if response.status != 200 or body != expected:
                            raise RuntimeError(f"unexpected HTTP response: {response.status}, {body!r}")
                        return
                except (urllib.error.URLError, TimeoutError):
                    time.sleep(0.2)
            raise RuntimeError("server did not answer within 20 seconds")
        except Exception:
            output.seek(0)
            print(output.read(), file=sys.stderr)
            raise
        finally:
            if process.poll() is None:
                process.send_signal(signal.SIGINT)
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


class DemoOrigin(http.server.BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        body = b"Jul macOS proxy first run\n"
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, _format: str, *_args: object) -> None:
        pass


def main() -> None:
    package, archive, checksum = (Path(arg).resolve() for arg in sys.argv[1:4])
    actual = hashlib.sha256(archive.read_bytes()).hexdigest()
    expected = checksum.read_text().split()[0]
    if actual != expected:
        raise RuntimeError(f"archive checksum mismatch: {actual} != {expected}")

    binary = package / "jul"
    for name in (
        "jul", "server.toml", "README.md", "GOVERNANCE.md", "SECURITY.md",
        "docs/getting-started.md", "docs/assets/jul-demo-preview.png",
        "docs/assets/jul-demo.webm",
    ):
        if not (package / name).is_file():
            raise RuntimeError(f"missing packaged file: {name}")
    subprocess.run([binary, "--version"], cwd=package, check=True)
    # The shipped config is a template with an operator-owned static root.
    subprocess.run(
        [binary, "check", "-config", "server.toml", "-skip-static-roots"],
        cwd=package,
        check=True,
    )

    with tempfile.TemporaryDirectory(prefix="jul-package-first-run-") as scratch:
        workspace = Path(scratch).resolve()
        home = workspace / "home"
        home.mkdir()
        env = dict(os.environ)
        env.pop("JUL_EFFECTIVE_VERSION_KEY_FILE", None)
        env["HOME"] = str(home)
        env["XDG_STATE_HOME"] = str(home / ".local" / "state")

        site = workspace / "public"
        site.mkdir()
        (site / "index.html").write_bytes(b"Jul macOS static first run\n")
        static_port = unused_port()
        run_and_check(
            binary,
            package,
            ["run", "--serve", str(site), "--listen", f"127.0.0.1:{static_port}"],
            f"http://127.0.0.1:{static_port}/",
            b"Jul macOS static first run\n",
            env,
        )

        origin = http.server.ThreadingHTTPServer(("127.0.0.1", 0), DemoOrigin)
        origin_thread = threading.Thread(target=origin.serve_forever, daemon=True)
        origin_thread.start()
        try:
            proxy_port = unused_port()
            run_and_check(
                binary,
                package,
                [
                    "run",
                    "--proxy",
                    f"http://127.0.0.1:{origin.server_port}",
                    "--listen",
                    f"127.0.0.1:{proxy_port}",
                ],
                f"http://127.0.0.1:{proxy_port}/",
                b"Jul macOS proxy first run\n",
                env,
            )
            if sys.platform == "darwin":
                release_verifier.verify_keyless_startup(
                    binary,
                    site=site,
                    proxy_target=f"http://127.0.0.1:{origin.server_port}",
                    static_body=b"Jul macOS static first run\n",
                    proxy_body=b"Jul macOS proxy first run\n",
                    key_root=home,
                )
        finally:
            origin.shutdown()
            origin.server_close()
            origin_thread.join(timeout=5)

        if sys.platform == "darwin":
            default_key = home / "Library" / "Application Support" / "jul" / "effective-version.key"
        elif os.name == "nt":
            default_key = Path(env.get("APPDATA", home)) / "jul" / "effective-version.key"
        else:
            default_key = Path(env["XDG_STATE_HOME"]) / "jul" / "effective-version.key"
        if default_key.exists():
            raise RuntimeError(f"keyless first run created a platform key: {default_key}")
        files = [path for path in home.rglob("*") if path.is_file()]
        if files:
            raise RuntimeError(f"keyless first run created state in isolated home: {files}")

        print(f"packaged first run passed: {package.name}, static and proxy HTTP 200 without key initialization")


if __name__ == "__main__":
    if len(sys.argv) != 4:
        raise SystemExit("usage: macos-package-first-run.py PACKAGE ARCHIVE SHA256_FILE")
    main()
