# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import contextlib
import io
import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import patch

import workload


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


if __name__ == "__main__":
    unittest.main()
