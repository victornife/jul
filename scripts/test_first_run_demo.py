# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
"""Port-ownership, loopback-only, and token-secrecy regressions for examples/first-run-demo/run.sh.

Requires JUL_BIN to point at a full-feature build; skipped otherwise.
"""

import http.server
import os
import pathlib
import signal
import socket
import socketserver
import subprocess
import tempfile
import threading
import unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent
LAUNCHER = ROOT / "examples" / "first-run-demo" / "run.sh"
DEMO_PORTS = (18443, 19002, 19091)
PROXY_VARIABLES = ("http_proxy", "https_proxy", "all_proxy", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY")
NO_PROXY_VARIABLES = ("no_proxy", "NO_PROXY")


class ConnectionCounter:
    """A fake proxy that counts every TCP connection, whatever the protocol."""

    def __init__(self):
        self.connections = 0
        owner = self

        class Handler(socketserver.BaseRequestHandler):
            def handle(self):
                owner.connections += 1

        self.server = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Handler)
        self.url = "http://127.0.0.1:%d" % self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.server.shutdown()
        self.server.server_close()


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
        text = self.run_to_ready()
        self.assertIn("HTTPS clean request: 200", text)
        self.assertRegex(text, r"Console event: wev_[0-9a-f]{32} recorded as interrupted_request")

    def test_configured_proxy_is_bypassed_for_loopback_requests(self):
        with ConnectionCounter() as proxy:
            for name in NO_PROXY_VARIABLES:
                self.env.pop(name, None)
            self.env.update({name: proxy.url for name in PROXY_VARIABLES})
            text = self.run_to_ready()
        self.assertRegex(text, r"Console event: wev_[0-9a-f]{32} recorded as interrupted_request")
        self.assertEqual(proxy.connections, 0, "a loopback demo request was sent to the proxy")

    def test_user_curlrc_cannot_print_the_admin_token(self):
        curl_dir = tempfile.TemporaryDirectory()
        self.addCleanup(curl_dir.cleanup)
        curl_home = pathlib.Path(curl_dir.name)
        (curl_home / ".curlrc").write_text("verbose\n")
        self.env.update(CURL_HOME=str(curl_home), XDG_CONFIG_HOME=str(curl_home))
        tokens = []
        text = self.run_to_ready(tokens)
        self.assertRegex(text, r"Console event: wev_[0-9a-f]{32} recorded as interrupted_request")
        self.assertEqual(len(tokens), 1, "could not read the launcher's private token file")
        self.assertTrue(tokens[0])
        # Boolean checks keep a failure message from echoing the token itself.
        self.assertFalse(tokens[0] in text, "the admin token appeared in launcher output")
        self.assertFalse("Authorization:" in text, "an Authorization header appeared in launcher output")

    def run_to_ready(self, tokens=None):
        launcher = subprocess.Popen(["bash", str(LAUNCHER)], cwd=ROOT, env=self.env,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        output = []
        try:
            for line in launcher.stdout:
                output.append(line)
                if tokens is not None and line.startswith("Console token: read the private file "):
                    token_file = line.split("private file ", 1)[1].split(";", 1)[0]
                    tokens.append(pathlib.Path(token_file).read_text())
                if line.startswith("Press Ctrl-C"):
                    break
        finally:
            launcher.send_signal(signal.SIGINT)
            output.append(launcher.communicate(timeout=30)[0])
        text = "".join(output)
        self.assertEqual(launcher.returncode, 130, text)
        return text


if __name__ == "__main__":
    unittest.main()
