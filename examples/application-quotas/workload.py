#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

"""Run mixed authenticated account and export traffic against the local example."""

from __future__ import annotations

import argparse
import base64
import getpass
import json
import math
import threading
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor


class RejectRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def percentile(values: list[float], fraction: float) -> float:
    if not values:
        return 0
    rank = max(1, math.ceil(len(values) * fraction))
    return sorted(values)[rank - 1]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://127.0.0.1:8080")
    parser.add_argument("--accounts", nargs="+", default=["alice", "bob", "carol"])
    parser.add_argument("--flood-account", default="alice")
    parser.add_argument("--duration-seconds", type=int, default=30)
    parser.add_argument("--export-workers", type=int, default=8)
    parser.add_argument("--export-rate-per-second", type=float, default=8)
    parser.add_argument("--action-interval-seconds", type=float, default=0.5)
    parser.add_argument("--skip-export-flood", action="store_true")
    args = parser.parse_args()
    if (
        args.duration_seconds < 1
        or args.export_workers < 1
        or args.export_rate_per_second <= 0
        or args.action_interval_seconds <= 0
    ):
        parser.error("duration and worker counts must be positive")
    if not args.skip_export_flood and args.flood_account not in args.accounts:
        parser.error("--flood-account must be listed in --accounts")

    password = getpass.getpass("Password shared by these local fixture accounts: ")
    stop_at = time.monotonic() + args.duration_seconds
    lock = threading.Lock()
    counts: dict[str, int] = {}
    latencies: dict[str, list[float]] = {"account": [], "export": []}
    failures: list[str] = []
    opener = urllib.request.build_opener(RejectRedirects())

    def send(user: str, path: str, kind: str) -> None:
        token = base64.b64encode(f"{user}:{password}".encode()).decode("ascii")
        request = urllib.request.Request(
            args.base_url.rstrip("/") + path,
            headers={"Authorization": f"Basic {token}", "Connection": "close"},
        )
        started = time.monotonic()
        try:
            with opener.open(request, timeout=30) as response:
                status = response.status
                response.read()
        except urllib.error.HTTPError as error:
            with error:
                status = error.code
                error.read()
        except (OSError, TimeoutError) as error:
            with lock:
                failures.append(f"{kind}: {type(error).__name__}: {error}")
            return
        elapsed = time.monotonic() - started
        with lock:
            counts[f"{kind}:{status}"] = counts.get(f"{kind}:{status}", 0) + 1
            latencies[kind].append(elapsed)

    def export_flood() -> None:
        with ThreadPoolExecutor(max_workers=args.export_workers) as pool:
            pending = set()
            interval = 1 / args.export_rate_per_second
            next_submit = time.monotonic()
            while time.monotonic() < stop_at:
                done = {future for future in pending if future.done()}
                for future in done:
                    future.result()
                pending.difference_update(done)
                now = time.monotonic()
                if len(pending) < args.export_workers and now >= next_submit:
                    pending.add(pool.submit(send, args.flood_account, "/export/", "export"))
                    next_submit = now + interval
                else:
                    time.sleep(0.01)
            for future in pending:
                future.result()

    def normal_actions(user: str) -> None:
        while time.monotonic() < stop_at:
            send(user, "/account/data", "account")
            time.sleep(args.action_interval_seconds)

    users = args.accounts if args.skip_export_flood else [
        user for user in args.accounts if user != args.flood_account
    ]
    max_workers = len(users) + (0 if args.skip_export_flood else 1)
    with ThreadPoolExecutor(max_workers=max_workers) as pool:
        futures = [] if args.skip_export_flood else [pool.submit(export_flood)]
        futures.extend(pool.submit(normal_actions, user) for user in users)
        for future in futures:
            future.result()

    summary = {
        kind: {
            "requests": len(samples),
            "p50_seconds": percentile(samples, 0.50),
            "p95_seconds": percentile(samples, 0.95),
            "p99_seconds": percentile(samples, 0.99),
        }
        for kind, samples in latencies.items()
    }
    print(json.dumps({
        "duration_seconds": args.duration_seconds,
        "accounts": args.accounts,
        "ordinary_accounts": users,
        "flood_account": None if args.skip_export_flood else args.flood_account,
        "export_workers": 0 if args.skip_export_flood else args.export_workers,
        "export_rate_per_second": 0 if args.skip_export_flood else args.export_rate_per_second,
        "summary": summary,
        "statuses": counts,
        "transport_failures": failures,
    }, sort_keys=True))
    if any(300 <= int(key.rsplit(":", 1)[1]) < 400 for key in counts):
        raise SystemExit(1)


if __name__ == "__main__":
    main()
