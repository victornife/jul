#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

"""Bounded SQLite workload fixture for the application-quota example."""

from __future__ import annotations

import argparse
import json
import sqlite3
import threading
import time
from contextlib import closing
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse


class Workload:
    def __init__(self, database: str, db_slots: int, export_slots: int, rows: int, passes: int):
        self.database = database
        self.db_slot_limit = db_slots
        self.export_slot_limit = export_slots
        self.db_slots = threading.BoundedSemaphore(db_slots)
        self.export_slots = threading.BoundedSemaphore(export_slots)
        self.rows = rows
        self.passes = passes
        self.lock = threading.Lock()
        self.active = 0
        self.max_active = 0
        self.active_exports = 0
        self.max_active_exports = 0
        self.account_requests = 0
        self.export_requests = 0

    def initialize(self) -> None:
        with closing(sqlite3.connect(self.database)) as connection, connection:
            connection.execute(
                "CREATE TABLE IF NOT EXISTS records "
                "(id INTEGER PRIMARY KEY, bucket INTEGER NOT NULL, amount INTEGER NOT NULL, payload TEXT NOT NULL)"
            )
            count = connection.execute("SELECT COUNT(*) FROM records").fetchone()[0]
            if count < self.rows:
                connection.execute("DELETE FROM records")
                connection.executemany(
                    "INSERT INTO records (id, bucket, amount, payload) VALUES (?, ?, ?, ?)",
                    (
                        (row, row % 32, row % 997, f"account-{row % 1000}-record-{row:08d}")
                        for row in range(self.rows)
                    ),
                )
            connection.execute("CREATE INDEX IF NOT EXISTS records_bucket ON records(bucket)")

    def enter(self, export: bool) -> None:
        if export:
            self.export_slots.acquire()
        self.db_slots.acquire()
        with self.lock:
            self.active += 1
            self.max_active = max(self.max_active, self.active)
            if export:
                self.active_exports += 1
                self.max_active_exports = max(self.max_active_exports, self.active_exports)

    def leave(self, export: bool) -> None:
        with self.lock:
            self.active -= 1
            if export:
                self.active_exports -= 1
        self.db_slots.release()
        if export:
            self.export_slots.release()

    def snapshot(self) -> dict[str, int]:
        with self.lock:
            return {
                "active_db_work": self.active,
                "max_active_db_work": self.max_active,
                "active_exports": self.active_exports,
                "max_active_exports": self.max_active_exports,
                "account_requests": self.account_requests,
                "export_requests": self.export_requests,
                "db_slots": self.db_slot_limit,
                "export_slots": self.export_slot_limit,
                "rows": self.rows,
                "export_passes": self.passes,
            }


class Handler(BaseHTTPRequestHandler):
    server: "WorkloadServer"

    def do_GET(self) -> None:
        path = urlparse(self.path).path
        workload = self.server.workload
        if path == "/healthz":
            self.send_json(200, {"ok": True})
            return
        if path == "/diag":
            self.send_json(200, workload.snapshot())
            return
        if path == "/public/":
            self.send_text(200, "public route\n")
            return
        if path in ("/account/", "/account/data"):
            self.account()
            return
        if path == "/export/":
            self.export()
            return
        self.send_text(404, "not found\n")

    def account(self) -> None:
        workload = self.server.workload
        workload.enter(export=False)
        try:
            with workload.lock:
                workload.account_requests += 1
            with closing(sqlite3.connect(workload.database)) as connection:
                row = connection.execute(
                    "SELECT COUNT(*), SUM(amount) FROM records WHERE bucket = ?",
                    (int(time.time()) % 32,),
                ).fetchone()
            if urlparse(self.path).path == "/account/":
                body = (
                    "<!doctype html><title>Account</title>"
                    "<h1>Account overview</h1>"
                    '<button id="refresh" onclick="fetch(\'/account/data\')'
                    '.then(r=>r.json()).then(v=>document.querySelector(\'#result\').textContent=JSON.stringify(v))">'
                    "Refresh account</button><output id=\"result\">Ready</output>"
                )
                self.send_text(200, body, "text/html; charset=utf-8")
            else:
                self.send_json(200, {"record_count": row[0], "balance": row[1] or 0})
        finally:
            workload.leave(export=False)

    def export(self) -> None:
        workload = self.server.workload
        workload.enter(export=True)
        try:
            with workload.lock:
                workload.export_requests += 1
            total = 0
            with closing(sqlite3.connect(workload.database)) as connection:
                for bucket in range(workload.passes):
                    total += connection.execute(
                        "SELECT COALESCE(SUM(amount * length(payload)), 0) "
                        "FROM records WHERE bucket = ?",
                        (bucket % 32,),
                    ).fetchone()[0]
            self.send_text(200, f"bucket,total\nall,{total}\n", "text/csv")
        finally:
            workload.leave(export=True)

    def send_json(self, status: int, value: dict[str, object]) -> None:
        self.send_text(status, json.dumps(value), "application/json")

    def send_text(self, status: int, value: str, content_type: str = "text/plain; charset=utf-8") -> None:
        body = value.encode()
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def log_message(self, _format: str, *_args: object) -> None:
        return


class WorkloadServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, address: tuple[str, int], workload: Workload):
        super().__init__(address, Handler)
        self.workload = workload


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--address", default="127.0.0.1:3000")
    parser.add_argument("--database", default="./workload.sqlite3")
    parser.add_argument("--rows", type=int, default=50_000)
    parser.add_argument("--db-slots", type=int, default=6)
    parser.add_argument("--export-slots", type=int, default=2)
    parser.add_argument("--export-passes", type=int, default=16)
    args = parser.parse_args()
    host, raw_port = args.address.rsplit(":", 1)
    if args.rows < 1 or args.db_slots < 2 or not 1 <= args.export_slots < args.db_slots or args.export_passes < 1:
        parser.error("rows and export-passes must be positive; export-slots must be below db-slots")
    workload = Workload(args.database, args.db_slots, args.export_slots, args.rows, args.export_passes)
    workload.initialize()
    server = WorkloadServer((host, int(raw_port)), workload)
    print(f"SQLite workload backend listening on {host}:{server.server_port}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
