# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import runpy
import signal
import subprocess
import sys
import tempfile
import threading
import unittest

SCRIPT = Path(__file__).with_name("askjul-verify-fixture.py")
S1 = runpy.run_path(str(SCRIPT))


class ObservationTest(unittest.TestCase):
    def test_partial_or_stale_evidence_never_verifies(self):
        target = {"boot_id": "boot", "serving_version": "ev1:fixture", "generation": 2}
        response = {"curl_exit": 0, "vantage": "loopback_through_jul", "echo_matches": True,
                    "status": 200, "marker": "API-EXPECTED", "started": "2026-12-15T10:00:00Z"}
        record = {"request_id": "one", "time": "2026-12-15T10:00:01Z", "method": "GET",
                  "host": "127.0.0.1", "path": "/api/", "client_ip": "127.0.0.1", "status": 200,
                  "generation": 2, "responder": "127.0.0.1:18083"}
        for label, after, seen, dispatch, want in (
            ("current", target, response, record, "verified"),
            ("wrong_boot", {**target, "boot_id": "next"}, response, record, "stale"),
            ("reload", {**target, "generation": 3}, response, record, "stale"),
            ("previous_dispatch", target, response, {**record, "generation": 1}, "stale"),
            ("previous_request", target, response, {**record, "request_id": "other"}, "partial"),
            ("wrong_host", target, response, {**record, "host": "other"}, "partial"),
            ("old_record", target, response, {**record, "time": "2026-12-15T09:00:00Z"}, "stale"),
            ("missing", target, response, None, "partial"),
            ("duplicate", target, response, {"ambiguous": "duplicate request id"}, "partial"),
            ("wrong_body", target, {**response, "marker": "PORTAL-FALLBACK"}, record, "partial"),
            ("wrong_responder", target, response, {**record, "responder": "127.0.0.1:18082"}, "partial"),
            ("no_responder", target, response, {**record, "responder": None}, "partial"),
            ("wrong_status", target, {**response, "status": 503}, {**record, "status": 503}, "partial"),
            ("direct_origin", target, {**response, "vantage": "origin_direct"}, record, "partial"),
            ("failed_client", target, {**response, "curl_exit": 28}, None, "probe_failed"),
        ):
            with self.subTest(label=label):
                result, _ = S1["assess_observation"](target, after, seen, dispatch, "one",
                                                      "API-EXPECTED", record["responder"], "2026-12-15T10:00:02Z")
                self.assertEqual(result, want)


class ProbeTest(unittest.TestCase):
    @contextmanager
    def endpoint(self, respond):
        paths = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                paths.append(self.path)
                respond(self)

            def log_message(self, *_):
                pass

        with ThreadingHTTPServer(("127.0.0.1", 18081), Handler) as server:
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            try:
                yield paths
            finally:
                server.shutdown()
                worker.join()

    def probe(self, work):
        return S1["probe"]("s1-control", Path(work))

    def test_probe_never_follows_redirect_to_another_path(self):
        def redirect(handler):
            handler.send_response(302)
            handler.send_header("Location", "/must-not-follow")
            handler.end_headers()

        with self.endpoint(redirect) as paths, tempfile.TemporaryDirectory() as work:
            self.assertEqual(self.probe(work)["status"], 302)
            self.assertEqual(paths, ["/api/"])

    def test_unknown_length_body_cannot_exceed_limit(self):
        def oversized(handler):
            handler.send_response(200)
            handler.end_headers()
            handler.wfile.write(b"x" * (S1["PROBE_BYTES"] + 1))

        with self.endpoint(oversized) as paths, tempfile.TemporaryDirectory() as work:
            out = self.probe(work)
            self.assertEqual(out["curl_exit"], 63)
            self.assertLessEqual((Path(work) / "probe-body").stat().st_size, S1["PROBE_BYTES"])
            self.assertEqual(paths, ["/api/"])

    def test_deadline_and_interrupt_end_the_in_flight_request(self):
        for label in ("deadline", "interrupt"):
            with self.subTest(label=label):
                in_flight, disconnected = threading.Event(), threading.Event()

                def hold(handler):
                    handler.connection.settimeout(4)
                    in_flight.set()
                    try:
                        if handler.connection.recv(1) == b"":
                            disconnected.set()
                    except (TimeoutError, ConnectionResetError):
                        pass

                with self.endpoint(hold) as paths, tempfile.TemporaryDirectory() as work:
                    if label == "deadline":
                        self.assertEqual(self.probe(work)["curl_exit"], 28)
                    else:
                        child = subprocess.Popen(
                            [sys.executable, "-B", "-c",
                             "from pathlib import Path; import runpy,sys; "
                             "runpy.run_path(sys.argv[1])['probe']('s1-cancel', Path(sys.argv[2]))",
                             str(SCRIPT), work], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                        try:
                            self.assertTrue(in_flight.wait(1.5))
                            child.send_signal(signal.SIGINT)
                            self.assertNotEqual(child.wait(timeout=2), 0)
                        finally:
                            if child.poll() is None:
                                child.kill()
                                child.wait(timeout=2)
                    self.assertTrue(disconnected.wait(1))
                    self.assertEqual(paths, ["/api/"])


if __name__ == "__main__":
    unittest.main()
