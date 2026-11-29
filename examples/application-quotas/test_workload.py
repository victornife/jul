# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import contextlib
import io
import json
import sqlite3
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import patch
from urllib.request import urlopen

import db_backend
import workload


class DatabaseConnectionTest(unittest.TestCase):
    def test_connections_close_after_initialization_and_each_request(self):
        connections = []
        connect = sqlite3.connect

        class TrackedConnection(sqlite3.Connection):
            def close(self):
                connections.remove(self)
                super().close()

        def tracked_connect(*args, **kwargs):
            connection = connect(*args, factory=TrackedConnection, **kwargs)
            connections.append(connection)
            return connection

        with tempfile.TemporaryDirectory() as directory, patch.object(db_backend.sqlite3, "connect", side_effect=tracked_connect):
            fixture = db_backend.Workload(f"{directory}/fixture.sqlite3", 3, 1, 100, 2)
            fixture.initialize()
            self.assertEqual(len(connections), 0, "initialization left a database connection open")
            server = db_backend.WorkloadServer(("127.0.0.1", 0), fixture)
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            try:
                for path in ("/account/data", "/export/"):
                    with urlopen(f"http://127.0.0.1:{server.server_port}{path}", timeout=3) as response:
                        response.read()
                    self.assertEqual(len(connections), 0, f"{path} left a database connection open")
            finally:
                server.shutdown()
                server.server_close()
                thread.join()

    def test_request_failure_closes_connection_before_releasing_permit(self):
        events = []
        connect = sqlite3.connect
        fixture = None

        class FailingConnection(sqlite3.Connection):
            def execute(self, *_args, **_kwargs):
                raise sqlite3.OperationalError("fixture failure")

            def close(self):
                events.append(fixture.snapshot()["active_db_work"])
                super().close()

        def failing_connect(*args, **kwargs):
            return connect(*args, factory=FailingConnection, **kwargs)

        with tempfile.TemporaryDirectory() as directory:
            fixture = db_backend.Workload(f"{directory}/fixture.sqlite3", 3, 1, 100, 2)
            handler = object.__new__(db_backend.Handler)
            handler.server = type("Server", (), {"workload": fixture})()
            with patch.object(db_backend.sqlite3, "connect", side_effect=failing_connect):
                for method in (handler.account, handler.export):
                    with self.subTest(method=method.__name__):
                        with self.assertRaisesRegex(sqlite3.OperationalError, "fixture failure"):
                            method()
                        self.assertEqual(events.pop(), 1)
                        self.assertEqual(fixture.snapshot()["active_db_work"], 0)
                        self.assertEqual(fixture.snapshot()["active_exports"], 0)


class WorkloadRedirectTest(unittest.TestCase):
    def test_records_original_status_and_never_follows_redirect(self):
        paths = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                paths.append(self.path)
                self.send_response(302 if self.path == "/account/data" else 200)
                if self.path == "/account/data":
                    self.send_header("Location", "/signin")
                self.end_headers()

            def log_message(self, format, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        output = io.StringIO()
        args = [
            "workload.py", "--base-url", f"http://127.0.0.1:{server.server_port}",
            "--accounts", "bob", "--skip-export-flood", "--duration-seconds", "1",
            "--action-interval-seconds", "2",
        ]
        with patch("sys.argv", args), patch("getpass.getpass", return_value="fixture"), contextlib.redirect_stdout(output):
            with self.assertRaises(SystemExit) as result:
                workload.main()
        self.assertEqual(result.exception.code, 1)
        self.assertEqual(json.loads(output.getvalue())["statuses"], {"account:302": 1})
        self.assertEqual(paths, ["/account/data"])


class WorkloadOutcomeTest(unittest.TestCase):
    def run_fixture(self, account_status, export_status, flood, invalid_kind=None):
        export_count = 0
        export_lock = threading.Lock()

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                nonlocal export_count
                account = self.path == "/account/data"
                if account_status is None and account:
                    self.connection.close()
                    return
                status = account_status if account else export_status
                if not account and isinstance(export_status, tuple):
                    with export_lock:
                        status = export_status[export_count % len(export_status)]
                        export_count += 1
                self.send_response(status)
                kind = "account" if account else "export"
                if invalid_kind == f"truncated-{kind}":
                    self.send_header("Content-Length", "100")
                if status == 200:
                    if kind == invalid_kind:
                        body = b"<html>Sign in</html>"
                        content_type = "text/html"
                    elif account and invalid_kind == "large-integer-account":
                        body = b'{"record_count":' + b"1" * 5000 + b',"balance":0}'
                        content_type = "application/json"
                    elif account:
                        body = b'{"record_count":1,"balance":2}'
                        content_type = "application/json"
                    else:
                        body = b"bucket,total\nall,12\n"
                        content_type = "text/csv"
                    self.send_header("Content-Type", content_type)
                self.end_headers()
                if status == 200:
                    self.wfile.write(body)
                elif invalid_kind == f"truncated-{kind}":
                    self.wfile.write(b"short")

            def log_message(self, format, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            args = [
                "workload.py", "--base-url", f"http://127.0.0.1:{server.server_port}",
                "--accounts", "alice", "bob", "--duration-seconds", "1",
                "--action-interval-seconds", "2",
            ]
            if not flood:
                args.append("--skip-export-flood")
            output = io.StringIO()
            exit_code = 0
            with patch("sys.argv", args), patch("getpass.getpass", return_value="fixture"), contextlib.redirect_stdout(output):
                try:
                    workload.main()
                except SystemExit as exc:
                    exit_code = exc.code
            return exit_code, json.loads(output.getvalue())
        finally:
            server.shutdown()
            server.server_close()
            thread.join()

    def test_account_failures_and_transport_errors_fail_the_run(self):
        for status in (401, 500, None):
            with self.subTest(status=status):
                code, result = self.run_fixture(status, 200, flood=False)
                self.assertEqual(code, 1)
                if status is None:
                    self.assertTrue(result["transport_failures"])
                else:
                    self.assertEqual(result["statuses"], {f"account:{status}": 2})

    def test_expected_export_overload_is_allowed_but_unexpected_errors_fail(self):
        for status, expected in ((429, 0), (503, 0), (403, 1)):
            with self.subTest(status=status):
                code, result = self.run_fixture(200, (200, status), flood=True)
                self.assertEqual(code, expected)
                self.assertEqual(result["ordinary_accounts"], ["bob"])
                self.assertGreater(result["statuses"][f"export:{status}"], 0)
                self.assertGreater(result["statuses"]["export:200"], 0)
                self.assertEqual(result["statuses"]["account:200"], 1)

    def test_all_export_requests_rejected_fails_the_run(self):
        for status in (429, 503):
            with self.subTest(status=status):
                code, result = self.run_fixture(200, status, flood=True)
                self.assertEqual(code, 1)
                self.assertGreater(result["statuses"][f"export:{status}"], 0)
                self.assertNotIn("export:200", result["statuses"])

    def test_success_status_with_wrong_content_fails(self):
        for kind in ("account", "export"):
            with self.subTest(kind=kind):
                code, result = self.run_fixture(200, 200, flood=kind == "export", invalid_kind=kind)
                self.assertEqual(code, 1)
                self.assertIn(f"{kind}: unexpected success response", result["content_failures"])

    def test_large_integer_response_is_reported_as_invalid_content(self):
        code, result = self.run_fixture(200, 200, flood=False, invalid_kind="large-integer-account")
        self.assertEqual(code, 1)
        self.assertEqual(result["statuses"], {"account:200": 2})
        self.assertEqual(result["content_failures"], ["account: unexpected success response"] * 2)

    def test_success_responses_require_fixture_data(self):
        for kind, content_type, body in (
            ("account", "application/json", b'{"error":"login required"}'),
            ("account", "application/json", b'{"record_count":true,"balance":0}'),
            ("export", "text/csv", b"bucket,total\nall,failed\n"),
            ("export", "text/csv", b"\xff"),
        ):
            with self.subTest(kind=kind, body=body):
                self.assertFalse(workload.valid_success(kind, content_type, body))

    def test_truncated_success_and_error_bodies_are_reported(self):
        for kind, account_status, export_status, flood in (
            ("account", 200, 200, False),
            ("export", 200, 429, True),
        ):
            with self.subTest(kind=kind):
                code, result = self.run_fixture(account_status, export_status, flood, f"truncated-{kind}")
                self.assertEqual(code, 1)
                self.assertTrue(any(failure.startswith(f"{kind}: IncompleteRead") for failure in result["transport_failures"]))

    def test_requires_an_ordinary_account_and_finite_rates(self):
        for options in (
            ["--accounts", "alice"],
            ["--accounts", "alice", "alice"],
            ["--export-rate-per-second", "nan"],
            ["--action-interval-seconds", "inf"],
        ):
            with self.subTest(options=options), patch("sys.argv", ["workload.py", *options]):
                with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as result:
                    workload.main()
                self.assertEqual(result.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
