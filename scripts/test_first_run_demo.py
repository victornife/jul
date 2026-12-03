# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
"""Port-ownership regressions for examples/first-run-demo/run.sh.

Requires JUL_BIN to point at a full-feature build; skipped otherwise.
"""

import http.server
import os
import pathlib
import signal
import socket
import subprocess
import tempfile
import threading
import unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent
LAUNCHER = ROOT / "examples" / "first-run-demo" / "run.sh"
DEMO_PORTS = (18443, 19002, 19091)


class RecordingServer:
    """A responsive HTTP server that records which requests carried credentials."""

    def __init__(self, port, body=b"{}"):
        self.requests = 0
        self.authorized = 0
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                owner.requests += 1
                if self.headers.get("Authorization") is not None:
                    owner.authorized += 1
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.server.shutdown()
        self.server.server_close()


def port_free(port):
    with socket.socket() as probe:
        # Match the servers under test, which set SO_REUSEADDR, so TIME_WAIT
        # connections from a previous run are not mistaken for a listener.
        probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            probe.bind(("127.0.0.1", port))
        except OSError:
            return False
    return True


@unittest.skipUnless(os.environ.get("JUL_BIN"), "set JUL_BIN to a full-feature jul build")
class FirstRunDemoPortOwnership(unittest.TestCase):
    def setUp(self):
        busy = [port for port in DEMO_PORTS if not port_free(port)]
        if busy:
            self.fail(f"demo ports already in use before the test: {busy}")
        self.tmp = tempfile.TemporaryDirectory()
        self.env = dict(os.environ, TMPDIR=self.tmp.name,
                        JUL_BIN=str(pathlib.Path(os.environ["JUL_BIN"]).resolve()))

    def tearDown(self):
        leftovers = list(pathlib.Path(self.tmp.name).iterdir())
        self.tmp.cleanup()
        self.assertEqual(leftovers, [], "launcher left its workspace behind")

    def run_to_failure(self):
        result = subprocess.run(["bash", str(LAUNCHER)], cwd=ROOT, env=self.env,
                                capture_output=True, text=True, timeout=120)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        return result

    def test_occupied_console_port_receives_no_credentials(self):
        with RecordingServer(19091) as squatter:
            result = self.run_to_failure()
        self.assertIn("is port 19091 in use?", result.stderr)
        self.assertEqual(squatter.authorized, 0, "the demo admin token reached another server")
        self.assertEqual(squatter.requests, 0)
        self.assertNotIn("Console event:", result.stdout)

    def test_occupied_origin_port_is_not_mistaken_for_the_demo_origin(self):
        page = (ROOT / "examples/first-run-demo/origin/index.html").read_bytes()
        with RecordingServer(19002, body=page):
            result = self.run_to_failure()
        self.assertIn("is port 19002 in use?", result.stderr)
        self.assertNotIn("HTTPS clean request", result.stdout)

    def test_normal_run_confirms_the_structured_console_event(self):
        launcher = subprocess.Popen(["bash", str(LAUNCHER)], cwd=ROOT, env=self.env,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        output = []
        try:
            for line in launcher.stdout:
                output.append(line)
                if line.startswith("Press Ctrl-C"):
                    break
        finally:
            launcher.send_signal(signal.SIGINT)
            output.append(launcher.communicate(timeout=30)[0])
        text = "".join(output)
        self.assertEqual(launcher.returncode, 130, text)
        self.assertIn("HTTPS clean request: 200", text)
        self.assertRegex(text, r"Console event: wev_[0-9a-f]{32} recorded as interrupted_request")


if __name__ == "__main__":
    unittest.main()
