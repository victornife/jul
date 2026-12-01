#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import importlib.util
import concurrent.futures
import contextlib
import hashlib
import http.client
import http.server
import io
import itertools
import json
import pathlib
import subprocess
import tempfile
import threading
import unittest
from unittest import mock

import backend
import post_export


path = pathlib.Path(__file__).with_name("workload.py")
spec = importlib.util.spec_from_file_location("netns_workload", path)
workload = importlib.util.module_from_spec(spec)
spec.loader.exec_module(workload)


class HeaderValidationTests(unittest.TestCase):
    def test_requires_one_exact_header(self):
        helper = pathlib.Path(__file__).with_name("check-header.sh")
        for headers, name, value, valid in (
            ("HTTP/1.1 206 Partial Content\r\ncontent-range: bytes 1024-2047/2097152\r\n",
             "Content-Range", "bytes 1024-2047/2097152", True),
            ("Content-Range: bytes 1024-2047/2097152\r\nContent-Range: bytes 0-1023/2097152\r\n",
             "Content-Range", "bytes 1024-2047/2097152", False),
            ("Content-Range: bytes 1024-2047/2097152\r\ncontent-range: bytes 1024-2047/2097152\r\n",
             "Content-Range", "bytes 1024-2047/2097152", False),
            ("Content-Range: bytes 0-1023/2097152\r\n", "Content-Range", "bytes 1024-2047/2097152", False),
            ("X-Cache: HIT\r\n", "Content-Range", "bytes 1024-2047/2097152", False),
            ("x-cache: hit\r\n", "X-Cache", "HIT", True),
            ("X-Cache: HIT\r\nX-Cache: MISS\r\n", "X-Cache", "HIT", False),
        ):
            with self.subTest(headers=headers), tempfile.TemporaryDirectory() as directory:
                path = pathlib.Path(directory) / "headers"
                path.write_bytes(headers.encode())
                result = subprocess.run(
                    ["sh", str(helper), str(path), name, value],
                    capture_output=True,
                )
                self.assertEqual(result.returncode == 0, valid)


class EnvelopeTests(unittest.TestCase):
    def test_detects_later_burst_hidden_by_long_run_average(self):
        samples = [(0, 10), (100_000_000_000, 10), (100_000_000_000, 10)]
        excess = workload.maximum_window_excess(samples, 10)
        self.assertEqual(excess, 20 * 1_000_000_000)

    def test_matches_all_contiguous_windows(self):
        for count in range(1, 5):
            for times in itertools.combinations_with_replacement((0, 100_000_000, 1_000_000_000), count):
                for sizes in itertools.product((1, 3), repeat=count):
                    samples = list(zip(times, sizes))
                    for rate in (1, 10, 100):
                        expected = max(
                            sum(size for _, size in samples[i : j + 1]) * 1_000_000_000
                            - rate * (samples[j][0] - samples[i][0])
                            for i in range(len(samples))
                            for j in range(i, len(samples))
                        )
                        self.assertEqual(workload.maximum_window_excess(samples, rate), expected)

    def test_rejects_bad_inputs(self):
        for samples, rate in (
            ([], 1),
            ([(0, 1)], 0),
            ([(0, 0)], 1),
            ([(2, 1), (1, 1)], 1),
        ):
            with self.subTest(samples=samples, rate=rate):
                with self.assertRaises(ValueError):
                    workload.maximum_window_excess(samples, rate)

    def test_overlap_uses_client_request_lifetimes(self):
        def span(start, end):
            return {"started_monotonic": start, "finished_monotonic": end}
        actions = [span(0, 1), span(1, 2), span(2, 4), span(6, 8), span(10, 11)]
        self.assertEqual(workload.overlapping_actions(actions, [span(1, 3), span(8, 10)]), actions[1:3])

    def test_concurrent_http_downloads_count_all_received_bytes(self):
        body = b"sample" * 10000

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            samples = workload.ByteSamples()
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as executor:
                futures = [
                    executor.submit(workload.request, "/", samples=samples, host="127.0.0.1", port=server.server_port)
                    for _ in range(2)
                ]
                results = [future.result() for future in futures]
            for result in results:
                self.assertEqual(result["status"], 200)
                self.assertEqual(result["bytes"], len(body))
                self.assertEqual(result["sha256"], hashlib.sha256(body).hexdigest())
            self.assertEqual(sum(size for _, size in samples.events), 2 * len(body))
            workload.maximum_window_excess(samples.events, 1_000_000)
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_downloads_only_excludes_api_and_checks_hashes(self):
        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_GET(self):
                if self.path != "/sample.bin":
                    self.send_error(500)
                    return
                body = workload.sample_body()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            args = [
                "workload", "--mode", "downloads", "--host", "127.0.0.1",
                "--port", str(server.server_port), "--rate", "1",
                "--burst", str(4 * 1024 * 1024), "--tolerance", "0",
            ]
            output = io.StringIO()
            with mock.patch("sys.argv", args), contextlib.redirect_stdout(output):
                workload.main()
            result = json.loads(output.getvalue())
            self.assertEqual(result["api_count"], 0)
            self.assertIsNone(result["api_p95_seconds"])
            self.assertEqual(result["download_count"], 2)
            self.assertTrue(result["receiver_envelope"]["passed"])
            self.assertEqual(result["receiver_envelope"]["sampled_bytes"], 4 * 1024 * 1024)
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_proxy_and_cached_downloads_require_expected_paths_and_hits(self):
        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            cache_status = "HIT"
            post_sequence = itertools.count(1)

            def do_GET(self):
                if self.path not in ("/proxy.bin", "/cached.bin"):
                    self.send_error(404)
                    return
                body = workload.sample_body()
                self.send_response(200)
                if self.path == "/cached.bin":
                    self.send_header("X-Cache", self.cache_status)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                if self.path != "/post.bin" or self.rfile.read(6) != b"export":
                    self.send_error(400)
                    return
                body = workload.sample_body()
                self.send_response(200)
                self.send_header("X-Fixture-Origin", str(next(self.post_sequence)))
                if self.cache_status:
                    self.send_header("X-Cache", self.cache_status)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            for source, status, expected in (
                ("proxy", "HIT", True), ("cache", "HIT", True), ("cache", "MISS", False),
                ("post", "", True), ("mixed", "", True), ("post", "HIT", False),
            ):
                Handler.cache_status = status
                args = [
                    "workload", "--mode", "downloads", "--download-source", source,
                    "--host", "127.0.0.1", "--port", str(server.server_port),
                ]
                output = io.StringIO()
                with mock.patch("sys.argv", args), contextlib.redirect_stdout(output):
                    if expected:
                        workload.main()
                    else:
                        with self.assertRaises(SystemExit) as failure:
                            workload.main()
                        self.assertEqual(failure.exception.code, 1)
                result = json.loads(output.getvalue())
                self.assertEqual(result["download_source"], source)
                self.assertEqual(result["download_count"], 2)
                if source == "cache":
                    self.assertTrue(all(transfer["cache_status"] == status for transfer in result["download_results"]))
                if source in ("post", "mixed"):
                    methods = [transfer["method"] for transfer in result["download_results"]]
                    self.assertEqual(methods, ["POST", "POST"] if source == "post" else ["GET", "POST"])
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_backend_only_serves_the_documented_range(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), backend.Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            for requested, validator, status in (
                ("bytes=1024-2047", None, 206),
                ("bytes=1024-2047", backend.DOWNLOAD_ETAG, 206),
                ("bytes=1024-2047", '"stale"', 200),
                ("bytes=0-9", None, 200),
            ):
                connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
                try:
                    headers = {"Range": requested, "Connection": "close"}
                    if validator is not None:
                        headers["If-Range"] = validator
                    connection.request("GET", "/proxy.bin", headers=headers)
                    response = connection.getresponse()
                    body = response.read()
                    self.assertEqual(response.status, status)
                    if status == 206:
                        self.assertEqual(response.getheader("Content-Range"), "bytes 1024-2047/2097152")
                        self.assertEqual(body, bytes((0, 1)) * 512)
                    else:
                        self.assertIsNone(response.getheader("Content-Range"))
                        self.assertEqual(body, workload.sample_body())
                finally:
                    connection.close()
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_backend_requires_the_export_request_body(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), backend.Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            for path, body, status in (
                ("/post.bin", b"export", 200),
                ("/post.bin", b"wrong!", 400),
                ("/missing", b"export", 400),
            ):
                connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
                try:
                    connection.request("POST", path, body=body, headers={"Connection": "close"})
                    response = connection.getresponse()
                    data = response.read()
                    self.assertEqual(response.status, status)
                    if status == 200:
                        self.assertEqual(hashlib.sha256(data).hexdigest(), workload.EXPECTED)
                finally:
                    connection.close()
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_backend_burst_barrier_reports_arrivals_and_timeout(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), backend.Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()

        def post():
            connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
            try:
                connection.request("POST", "/post-burst", b"export")
                response = connection.getresponse()
                return response.status, response.getheader("X-Fixture-Origin"), response.read()
            finally:
                connection.close()

        def stats():
            connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
            try:
                connection.request("GET", "/post-burst-stats")
                response = connection.getresponse()
                self.assertEqual(response.status, 200)
                return json.loads(response.read())
            finally:
                connection.close()

        try:
            with mock.patch.object(backend, "BURST_GATE", threading.Barrier(2, timeout=2)), \
                    mock.patch.object(backend, "BURST_ARRIVALS", 0), \
                    mock.patch.object(backend, "BURST_ACTIVE", 0), \
                    mock.patch.object(backend, "BURST_PEAK", 0):
                with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
                    first, second = [future.result() for future in (pool.submit(post), pool.submit(post))]
                self.assertEqual((first[0], second[0]), (200, 200))
                self.assertNotEqual(first[1], second[1])
                self.assertEqual((first[2], second[2]), (b"x" * 1024, b"x" * 1024))
                self.assertEqual(stats(), {"arrivals": 2, "active": 0, "peak_active": 2})

                backend.BURST_GATE = threading.Barrier(2, timeout=0.1)
                status, _, _ = post()
                self.assertEqual(status, 503)
                self.assertEqual(stats(), {"arrivals": 3, "active": 0, "peak_active": 2})
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_runnable_export_example_validates_request_and_streams_body(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), post_export.Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            for path, body, status in (
                ("/export", b"demo", 200),
                ("/missing", b"demo", 400),
                ("/export", b"x" * 4097, 400),
            ):
                with self.subTest(path=path, size=len(body)):
                    connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
                    try:
                        connection.request("POST", path, body=body, headers={"Connection": "close"})
                        response = connection.getresponse()
                        data = response.read()
                        self.assertEqual(response.status, status)
                        if status == 200:
                            self.assertEqual(data, b"jul-export-data\n" * 65536)
                    finally:
                        connection.close()
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_driver_enforces_receiver_window_limit(self):
        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_GET(self):
                body = workload.sample_body() if self.path == "/sample.bin" else b"ok\n"
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            for burst, extra_args, expected in (
                (4 * 1024 * 1024 + 6, [], True),
                (1, [], False),
                (4 * 1024 * 1024 + 6, ["--min-overlap", "3"], False),
                (4 * 1024 * 1024 + 6, ["--p95-ms", "0.000000001"], False),
            ):
                args = [
                    "workload", "--mode", "flood", "--host", "127.0.0.1",
                    "--port", str(server.server_port), "--rate", "1",
                    "--burst", str(burst), "--tolerance", "0", "--include-api-bytes",
                ] + extra_args
                output = io.StringIO()
                with mock.patch.object(workload, "COUNT", 2), mock.patch.object(workload, "INTERVAL", 0.01), \
                        mock.patch("sys.argv", args), contextlib.redirect_stdout(output):
                    if expected:
                        workload.main()
                    else:
                        with self.assertRaises(SystemExit) as failure:
                            workload.main()
                        self.assertEqual(failure.exception.code, 1)
                result = json.loads(output.getvalue())
                self.assertEqual(result["api_ok"], 2)
                self.assertEqual(result["receiver_envelope"]["passed"], burst != 1)
                self.assertEqual(result["receiver_envelope"]["sampled_bytes"], 4 * 1024 * 1024 + 6)
                samples = result["receiver_envelope"]["samples"]
                self.assertEqual({sample[2] for sample in samples}, {"download-0", "download-1", "api"})
                self.assertTrue(all(sample[3] <= sample[4] <= sample[0] for sample in samples))
        finally:
            server.shutdown()
            thread.join()
            server.server_close()

    def test_api_worker_capacity_matches_with_downloads(self):
        for mode in ("baseline", "flood"):
            release = threading.Event()
            ten_api = threading.Event()
            eleven_api = threading.Event()
            two_downloads = threading.Event()
            lock = threading.Lock()
            counts = {"api": 0, "download": 0}
            failures = []

            class Handler(http.server.BaseHTTPRequestHandler):
                protocol_version = "HTTP/1.1"

                def do_GET(self):
                    kind = "download" if self.path == "/sample.bin" else "api"
                    with lock:
                        counts[kind] += 1
                        if counts["api"] == 10:
                            ten_api.set()
                        if counts["api"] == 11:
                            eleven_api.set()
                        if counts["download"] == 2:
                            two_downloads.set()
                    release.wait(5)
                    body = workload.sample_body() if kind == "download" else b"ok\n"
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)

                def log_message(self, *_):
                    pass

            class Server(http.server.ThreadingHTTPServer):
                request_queue_size = 32

            server = Server(("127.0.0.1", 0), Handler)
            server_thread = threading.Thread(target=server.serve_forever)
            server_thread.start()
            args = ["workload", "--mode", mode, "--host", "127.0.0.1", "--port", str(server.server_port)]
            output = io.StringIO()

            def run():
                try:
                    workload.main()
                except BaseException as exc:
                    failures.append(exc)

            worker = None
            try:
                with mock.patch.object(workload, "COUNT", 12), mock.patch.object(workload, "INTERVAL", 0), \
                        mock.patch("sys.argv", args), contextlib.redirect_stdout(output):
                    worker = threading.Thread(target=run)
                    worker.start()
                    self.assertTrue(ten_api.wait(5))
                    if mode == "flood":
                        self.assertTrue(two_downloads.wait(5))
                    self.assertFalse(eleven_api.wait(0.2), f"{mode} exceeded the API worker limit")
                    release.set()
                    worker.join(10)
                    self.assertFalse(worker.is_alive())
                self.assertEqual(failures, [])
                self.assertEqual(json.loads(output.getvalue())["api_ok"], 12)
            finally:
                release.set()
                if worker is not None:
                    worker.join(10)
                server.shutdown()
                server_thread.join()
                server.server_close()


if __name__ == "__main__":
    unittest.main()
