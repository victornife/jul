#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import http.server
import pathlib
import sys
import time


DOWNLOAD = bytes(2 * 1024 * 1024)


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_GET(self):
        if self.path not in ("/tiny.txt", "/slow", "/proxy.bin", "/cached.bin"):
            self.send_error(404)
            return
        if self.path == "/slow":
            pathlib.Path(sys.argv[1]).touch()
            time.sleep(4)
        body = DOWNLOAD if self.path in ("/proxy.bin", "/cached.bin") else b"ok\n"
        self.send_response(200)
        if self.path == "/cached.bin":
            self.send_header("Cache-Control", "public, max-age=60")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


if __name__ == "__main__":
    http.server.ThreadingHTTPServer(("127.0.0.1", 18081), Handler).serve_forever()
