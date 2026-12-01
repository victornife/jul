#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import http.server
import itertools
import json
import pathlib
import sys
import threading
import time

from workload import sample_body


DOWNLOAD = sample_body()
DOWNLOAD_ETAG = '"fixture-v1"'
EXPORT_SEQUENCE = itertools.count(1)
BURST_GATE = None
BURST_LOCK = threading.Lock()
BURST_ARRIVALS = 0
BURST_ACTIVE = 0
BURST_PEAK = 0


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        if self.path not in ("/post.bin", "/post-burst") or self.headers.get("Content-Length") != "6":
            self.send_error(400)
            return
        if self.rfile.read(6) != b"export":
            self.send_error(400)
            return
        if self.path == "/post-burst":
            self.burst_post()
            return
        self.send_response(200)
        self.send_header("X-Fixture-Origin", str(next(EXPORT_SEQUENCE)))
        self.send_header("Cache-Control", "public, max-age=60")
        self.send_header("Content-Length", str(len(DOWNLOAD)))
        self.end_headers()
        self.wfile.write(DOWNLOAD)

    def burst_post(self):
        global BURST_ARRIVALS, BURST_ACTIVE, BURST_PEAK
        if BURST_GATE is None:
            self.send_error(404)
            return
        with BURST_LOCK:
            BURST_ARRIVALS += 1
            BURST_ACTIVE += 1
            BURST_PEAK = max(BURST_PEAK, BURST_ACTIVE)
        try:
            try:
                BURST_GATE.wait()
            except threading.BrokenBarrierError:
                self.send_error(503)
                return
            self.send_response(200)
            self.send_header("X-Fixture-Origin", str(next(EXPORT_SEQUENCE)))
            self.send_header("Content-Length", "1024")
            self.end_headers()
            self.wfile.write(b"x" * 1024)
        finally:
            with BURST_LOCK:
                BURST_ACTIVE -= 1

    def do_GET(self):
        if self.path == "/post-burst-stats" and BURST_GATE is not None:
            with BURST_LOCK:
                body = json.dumps({
                    "arrivals": BURST_ARRIVALS,
                    "active": BURST_ACTIVE,
                    "peak_active": BURST_PEAK,
                }).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path not in ("/tiny.txt", "/slow", "/proxy.bin", "/cached.bin"):
            self.send_error(404)
            return
        if self.path == "/slow":
            pathlib.Path(sys.argv[1]).touch()
            time.sleep(4)
        body = DOWNLOAD if self.path in ("/proxy.bin", "/cached.bin") else b"ok\n"
        range_header = self.headers.get("Range")
        if (range_header == "bytes=1024-2047" and self.path in ("/proxy.bin", "/cached.bin")
                and self.headers.get("If-Range") in (None, DOWNLOAD_ETAG)):
            body = body[1024:2048]
            self.send_response(206)
            self.send_header("Content-Range", "bytes 1024-2047/2097152")
        else:
            self.send_response(200)
        if self.path in ("/proxy.bin", "/cached.bin"):
            self.send_header("ETag", DOWNLOAD_ETAG)
        if self.path == "/cached.bin":
            self.send_header("Cache-Control", "public, max-age=60")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


if __name__ == "__main__":
    server_class = http.server.ThreadingHTTPServer
    if len(sys.argv) > 2 and sys.argv[2] == "post-burst":
        BURST_GATE = threading.Barrier(200, timeout=20)

        class BurstServer(http.server.ThreadingHTTPServer):
            request_queue_size = 512

        server_class = BurstServer
    server_class(("127.0.0.1", 18081), Handler).serve_forever()
