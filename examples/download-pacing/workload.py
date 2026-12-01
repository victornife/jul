#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

"""HTTP/1 constrained-link workload; receiver timing alone cannot prove emission."""

import argparse
import concurrent.futures
import hashlib
import http.client
import json
import math
import threading
import time


HOST = "10.77.0.1"
PORT = 18080
COUNT = 50
INTERVAL = 0.2
EXPECTED = "de92fade8fa07e8ebcb9cf9dacb387fee40947a0d94a9cb9e36504dd469823ed"
EXPECTED_API = "dc51b8c96c2d745df3bd5590d990230a482fd247123599548e0632fdbf97fc22"
MAX_SAMPLES = 262144


def sample_body():
    return b"".join(i.to_bytes(2, "big") * 512 for i in range(2048))


class ByteSamples:
    def __init__(self):
        self.lock = threading.Lock()
        self.events = []
        self.details = []

    def record(self, size, source, read_started, read_finished):
        with self.lock:
            if len(self.events) >= MAX_SAMPLES:
                raise RuntimeError("download byte sample capacity exceeded")
            recorded = time.monotonic_ns()
            self.events.append((recorded, size))
            self.details.append((source, read_started, read_finished))


def maximum_window_excess(events, rate):
    """Return max(bytes - rate * duration) in byte-nanoseconds."""
    if rate <= 0:
        raise ValueError("rate must be positive")
    if not events:
        raise ValueError("no byte samples")
    origin = events[0][0]
    previous = origin
    total = 0
    minimum = None
    maximum = 0
    for timestamp, size in events:
        if timestamp < previous or size <= 0:
            raise ValueError("samples must be time-ordered and positive")
        previous = timestamp
        elapsed = timestamp - origin
        before = total * 1_000_000_000 - rate * elapsed
        minimum = before if minimum is None else min(minimum, before)
        total += size
        after = total * 1_000_000_000 - rate * elapsed
        maximum = max(maximum, after - minimum)
    return maximum


def request(path, scheduled=None, samples=None, host=HOST, port=PORT, source="download", method="GET"):
    start = time.monotonic()
    connection = http.client.HTTPConnection(host, port, timeout=20)
    try:
        connection.request(method, path, body=b"export" if method == "POST" else None,
                           headers={"Connection": "close"})
        response = connection.getresponse()
        digest = hashlib.sha256()
        size = 0
        while True:
            if samples is None:
                chunk = response.read1(16 * 1024)
            else:
                read_started = time.monotonic_ns()
                chunk = response.read1(16 * 1024)
                read_finished = time.monotonic_ns()
            if not chunk:
                break
            if samples is not None:
                samples.record(len(chunk), source, read_started, read_finished)
            digest.update(chunk)
            size += len(chunk)
        finished = time.monotonic()
        return {
            "status": response.status,
            "method": method,
            "_origin_serial": response.getheader("X-Fixture-Origin") if method == "POST" else None,
            "http_version": response.version,
            "cache_status": response.getheader("X-Cache"),
            "bytes": size,
            "sha256": digest.hexdigest(),
            "seconds": finished - start,
            "offered_seconds": finished - (scheduled if scheduled is not None else start),
            "schedule_lag_seconds": max(0, start - scheduled) if scheduled is not None else 0,
            "started_monotonic": start,
            "finished_monotonic": finished,
        }
    finally:
        connection.close()


def percentile(values, percentile_value):
    values = sorted(values)
    return values[math.ceil(len(values) * percentile_value) - 1]


def overlapping_actions(actions, downloads):
    return [
        action for action in actions
        if any(action["started_monotonic"] < download["finished_monotonic"]
               and download["started_monotonic"] < action["finished_monotonic"]
               for download in downloads)
    ]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--mode", choices=("baseline", "downloads", "flood"), required=True)
    parser.add_argument("--download-source", choices=("static", "proxy", "cache", "post", "mixed"), default="static")
    parser.add_argument("--host", default=HOST)
    parser.add_argument("--port", type=int, default=PORT)
    parser.add_argument("--rate", type=int, help="expected body bytes per second")
    parser.add_argument("--burst", type=int, help="allowed burst bytes")
    parser.add_argument("--tolerance", type=int, help="additional allowed bytes")
    parser.add_argument("--include-api-bytes", action="store_true", help="include API response bodies in the receiver envelope")
    parser.add_argument("--min-overlap", type=int, default=0, help="minimum API requests overlapping a download")
    parser.add_argument("--p95-ms", type=float, help="maximum p95 API latency in milliseconds")
    parser.add_argument("--p99-ms", type=float, help="maximum p99 API latency in milliseconds")
    args = parser.parse_args()
    envelope_args = (args.rate, args.burst, args.tolerance)
    if any(value is not None for value in envelope_args):
        if args.mode == "baseline" or any(value is None for value in envelope_args):
            parser.error("--rate, --burst and --tolerance must be supplied together in a download mode")
        if args.rate <= 0 or args.burst <= 0 or args.tolerance < 0:
            parser.error("rate and burst must be positive; tolerance must be nonnegative")
    if args.include_api_bytes and (args.rate is None or args.mode != "flood"):
        parser.error("--include-api-bytes requires an envelope check in flood mode")
    if args.min_overlap < 0 or (args.min_overlap and args.mode != "flood"):
        parser.error("--min-overlap must be nonnegative and applies only to flood mode")
    for limit in (args.p95_ms, args.p99_ms):
        if limit is not None and (not math.isfinite(limit) or limit <= 0):
            parser.error("latency limits must be finite and positive")
        if limit is not None and args.mode == "downloads":
            parser.error("latency limits apply only when API requests are offered")
    samples = ByteSamples() if args.rate is not None else None
    paths = {"static": "/sample.bin", "proxy": "/proxy.bin", "cache": "/cached.bin", "post": "/post.bin"}
    start = time.monotonic()
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as download_executor, \
            concurrent.futures.ThreadPoolExecutor(max_workers=10) as api_executor:
        downloads = []
        if args.mode != "baseline":
            for i in range(2):
                source = ("proxy" if i == 0 else "post") if args.download_source == "mixed" else args.download_source
                downloads.append(download_executor.submit(
                    request, paths[source], samples=samples, host=args.host, port=args.port,
                    source=f"download-{i}", method="POST" if source == "post" else "GET",
                ))
        api = []
        for i in range(0 if args.mode == "downloads" else COUNT):
            scheduled = start + i * INTERVAL
            time.sleep(max(0, scheduled - time.monotonic()))
            api.append(api_executor.submit(
                request, "/tiny.txt", scheduled,
                samples=samples if args.include_api_bytes else None, host=args.host, port=args.port, source="api",
            ))
        results = [future.result() for future in api]
        transfers = [future.result() for future in downloads]
    post_serials = [result["_origin_serial"] for result in transfers if result["method"] == "POST"]
    origins_ok = all(post_serials) and len(set(post_serials)) == len(post_serials)
    for result in results + transfers:
        result.pop("_origin_serial", None)
    latencies = [result["offered_seconds"] for result in results]
    overlapping = overlapping_actions(results, transfers)
    summary = {
        "protocol": "HTTP/1.1",
        "mode": args.mode,
        "download_source": args.download_source,
        "api_workers": 0 if args.mode == "downloads" else 10,
        "download_workers": 0 if args.mode == "baseline" else 2,
        "api_offer_interval_seconds": None if args.mode == "downloads" else INTERVAL,
        "download_count": len(transfers),
        "post_origin_calls_verified": origins_ok,
        "download_results": transfers,
        "api_count": len(results),
        "api_ok": sum(
            result["status"] == 200
            and result["http_version"] == 11
            and result["bytes"] == 3
            and result["sha256"] == EXPECTED_API
            for result in results
        ),
        "api_p95_seconds": percentile(latencies, 0.95) if latencies else None,
        "api_p99_seconds": percentile(latencies, 0.99) if latencies else None,
        "overlapping_api_count": len(overlapping),
        "overlapping_api_p95_seconds": percentile([result["offered_seconds"] for result in overlapping], 0.95) if overlapping else None,
        "overlapping_api_p99_seconds": percentile([result["offered_seconds"] for result in overlapping], 0.99) if overlapping else None,
        "max_schedule_lag_seconds": max((result["schedule_lag_seconds"] for result in results), default=0),
        "api_samples": results,
        "elapsed_seconds": time.monotonic() - start,
    }
    if args.rate is not None:
        excess = maximum_window_excess(samples.events, args.rate)
        summary["receiver_envelope"] = {
            "rate_bytes_per_second": args.rate,
            "burst_bytes": args.burst,
            "tolerance_bytes": args.tolerance,
            "scope": "downloads and API responses" if args.include_api_bytes else "download responses only",
            "max_window_excess_byte_nanoseconds": excess,
            "sample_count": len(samples.events),
            "sampled_bytes": sum(size for _, size in samples.events),
            "samples": [
                [timestamp - samples.events[0][0], size, source,
                 read_started - samples.events[0][0], read_finished - samples.events[0][0]]
                for (timestamp, size), (source, read_started, read_finished)
                in zip(samples.events, samples.details)
            ],
            "sample_fields": ["recorded_ns", "bytes", "source", "read_start_ns", "read_finish_ns"],
            "passed": excess <= (args.burst + args.tolerance) * 1_000_000_000,
            "limitation": "receiver timing can expose but cannot prove a server emission bound",
        }
    print(json.dumps(summary, indent=2))
    if (args.rate is not None and not summary["receiver_envelope"]["passed"]) or \
            len(overlapping) < args.min_overlap or \
            (args.p95_ms is not None and summary["api_p95_seconds"] * 1000 > args.p95_ms) or \
            (args.p99_ms is not None and summary["api_p99_seconds"] * 1000 > args.p99_ms) or \
            (overlapping and args.p95_ms is not None and summary["overlapping_api_p95_seconds"] * 1000 > args.p95_ms) or \
            (overlapping and args.p99_ms is not None and summary["overlapping_api_p99_seconds"] * 1000 > args.p99_ms) or \
            not origins_ok or summary["api_ok"] != (0 if args.mode == "downloads" else COUNT) or any(
        result["status"] != 200
        or result["http_version"] != 11
        or (args.download_source == "cache" and result["cache_status"] != "HIT")
        or (result["method"] == "POST" and result["cache_status"] == "HIT")
        or result["bytes"] != 2 * 1024 * 1024
        or result["sha256"] != EXPECTED
        for result in transfers
    ):
        raise SystemExit(1)


if __name__ == "__main__":
    main()
