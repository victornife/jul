#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import http.server


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        length = self.headers.get("Content-Length", "")
        if self.path != "/export" or not length.isdecimal() or int(length) > 4096:
            self.send_error(400)
            return
        self.rfile.read(int(length))
        chunk = b"jul-export-data\n" * 1024
        self.send_response(200)
        self.send_header("Content-Type", "application/octet-stream")
        self.send_header("Content-Length", str(len(chunk) * 64))
        self.end_headers()
        for _ in range(64):
            self.wfile.write(chunk)


if __name__ == "__main__":
    http.server.ThreadingHTTPServer(("127.0.0.1", 18081), Handler).serve_forever()
