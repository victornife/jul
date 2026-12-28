# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

"""Loopback origin for the named download and upload pacing examples."""

import argparse
import hashlib
import http.server

from workload import sample_body


PAYLOAD = sample_body()
UPLOAD_LIMIT = 16 << 20


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    timeout = 15

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", str(len(PAYLOAD)))
        self.end_headers()
        self.wfile.write(PAYLOAD)

    def do_PUT(self):
        try:
            remaining = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            remaining = 0
        if not 0 < remaining <= UPLOAD_LIMIT:
            self.send_error(400, "Expected a fixed-length body of 1 to 16777216 bytes")
            return
        digest = hashlib.sha256()
        while remaining:
            chunk = self.rfile.read(min(64 << 10, remaining))
            if not chunk:
                self.send_error(400, "Incomplete upload")
                return
            digest.update(chunk)
            remaining -= len(chunk)
        result = (digest.hexdigest() + "\n").encode("ascii")
        self.send_response(200)
        self.send_header("Content-Length", str(len(result)))
        self.end_headers()
        self.wfile.write(result)

    do_POST = do_PUT


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("port", type=int, choices=(18081, 18082, 18083))
    args = parser.parse_args()
    with http.server.ThreadingHTTPServer(("127.0.0.1", args.port), Handler) as server:
        server.serve_forever()
