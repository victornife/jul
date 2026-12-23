#!/usr/bin/env python3
"""Run the #792 route/upstream diagnosis fixture and assert its ground truth.

This is native-tool evidence only: it never contacts a model provider, never
reads deployment data and uses loopback listeners in a disposable directory.
It starts the two #787 upstreams and a supplied Jul binary with the lab-only
overlay in examples/ask-jul-baseline/diagnose/, then drives each scenario in
ground-truth.json through the existing native owners:

  observed request outcome   response status/marker and X-Request-ID
  access record              /api/observability/logs tail and the JSON file sink
  simulated match            POST /api/v1/routes/test
  target and generation      GET /api/v1/status (serving_version, boot_id)

Each scenario is classified under two source profiles. "tail" is the product
source: the access record carries the status, upstream reason, the serving
generation that dispatched the request, its upstream attempts in order and the
backend whose response Jul relayed (G3). "tail+fixture_marker" adds the
lab-only response marker, an independent check that must agree with the tail.

The G3 scenarios switch to diagnose/retry.toml: a two-member pool whose first
member never listens (one of two requests retries and the second member
responds), and a lab slow upstream that keeps a request in flight across a
reload.

Each scenario is also diagnosed by the shipped product as the reader
principal, through POST /api/v1/diagnose (the Console's source) and
`jul diagnose --json`. Both findings must match the ground truth's "product"
row and each other apart from volatile fields (A18), and a diagnosis must not
change status, the access-log tail or serving (A19).

The #804 cache scenarios then switch to diagnose/cache.toml and ask the
cache question as a principal holding cache:inspect. The oracle reads the
cache's own sampled decisions through POST /api/v1/cache/inspect and the
location's cache switches from the configuration file, classifies them with
classify_cache (by decision stage, independently of the product's reason
table) and requires the shipped finding to agree.

It exits non-zero on any mismatch. The evidence file holds no token, and the
lab path is replaced by $LAB.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FIXTURE = ROOT / "examples" / "ask-jul-baseline"
DIAGNOSE = FIXTURE / "diagnose"
# 18084 is the pool member that never listens; 18085 is the lab slow upstream;
# 18086 is the second cache listener one scenario adds.
PORTS = (18081, 18082, 18083, 18084, 18085, 18086, 18090)
PROXY_LISTEN = "127.0.0.1:18081"
PROXY = "http://" + PROXY_LISTEN
ADMIN = "http://127.0.0.1:18090"
MARKERS = ("PORTAL-OK", "PORTAL-FALLBACK", "API-EXPECTED", "API-ROOT", "SLOW-OK")
PORTAL = "http://127.0.0.1:18082"
API = "http://127.0.0.1:18083"
POOL = "http://apipool"
SLOW = "http://127.0.0.1:18085"
RETRY_CONFIG = "diagnose/retry.toml"
CACHE_CONFIG = "diagnose/cache.toml"
# Per serving configuration: each proxy target, the backends Jul can attempt
# for it, and the response-marker family its upstreams answer with.
CONFIG_TARGETS = {
    "jul.toml": {PORTAL: ({"127.0.0.1:18082"}, "PORTAL"), API: ({"127.0.0.1:18083"}, "API")},
    "fixed.toml": {PORTAL: ({"127.0.0.1:18082"}, "PORTAL"), API: ({"127.0.0.1:18083"}, "API")},
    RETRY_CONFIG: {PORTAL: ({"127.0.0.1:18082"}, "PORTAL"), POOL: ({"127.0.0.1:18084", "127.0.0.1:18083"}, "API"),
                   SLOW: ({"127.0.0.1:18085"}, "SLOW")},
}
KNOWN_TARGETS = {t for targets in CONFIG_TARGETS.values() for t in targets}
SLOW_DELAY = 3.0
SIE_DELAY = 1.5
SOURCE_PROFILES = ("tail", "tail+fixture_marker")
TAIL_LIMIT = 64
STARTUP_DEADLINE = 15.0

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


class FixtureError(Exception):
    pass


def require_status(operation: str, status: int, headers: dict, body: bytes = b"",
                   expected: tuple[int, ...] = (200,)) -> None:
    if status in expected:
        return
    detail = f"{operation} returned {status}"
    if status == 429:
        retry_after = next((value for name, value in headers.items()
                            if name.lower() == "retry-after"), None)
        if retry_after:
            detail += f" (Retry-After: {retry_after}s)"
    try:
        envelope = json.loads(body)
    except (ValueError, UnicodeDecodeError):
        envelope = {}
    error = envelope.get("error") if isinstance(envelope, dict) else None
    if isinstance(error, dict) and isinstance(error.get("code"), str):
        detail += f" ({error['code']})"
        error_details = error.get("details")
        required = error_details.get("required_permission") if isinstance(error_details, dict) else None
        if isinstance(required, str):
            detail += f"; requires {required}"
    raise FixtureError(detail)


def port_free(port: int) -> bool:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        # Match the servers' own SO_REUSEADDR so TIME_WAIT from a prior run is
        # not mistaken for another process's listener.
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            sock.bind(("127.0.0.1", port))
        except OSError:
            return False
    return True


def http(method: str, url: str, *, token: str | None = None, body: dict | None = None,
         headers: dict | None = None) -> tuple[int, dict, bytes]:
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    for name, value in (headers or {}).items():
        req.add_header(name, value)
    try:
        with OPENER.open(req, timeout=5) as resp:
            return resp.status, dict(resp.headers), resp.read(1 << 20)
    except urllib.error.HTTPError as err:
        return err.code, dict(err.headers), err.read(1 << 20)


def marker_of(body: bytes) -> str | None:
    lines = [line.strip() for line in body.decode("utf-8", "replace").splitlines()]
    found = [line for line in lines if line in MARKERS]
    return found[0] if len(found) == 1 else None


def build_config(lab: Path, source: str) -> str:
    base = (FIXTURE / source).read_text()
    overlay = (DIAGNOSE / "lab-overlay.toml.in").read_text().replace("@LAB@", str(lab))
    cut = base.index("[[servers]]")
    return base[:cut] + overlay + "\n" + base[cut:]


def lab_env(base) -> dict:
    """The lab's base environment: no proxies and no caller Jul settings or credentials."""
    return {k: v for k, v in base.items()
            if not k.startswith("JUL_") and k not in ("HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy")}


class Lab:
    def __init__(self, jul: str, lab: Path):
        self.jul = jul
        self.lab = lab
        self.admin_token = secrets.token_hex(24)
        self.reader_token = secrets.token_hex(24)
        self.status_token = secrets.token_hex(24)
        self.ask_token = secrets.token_hex(24)
        self.cache_token = secrets.token_hex(24)
        self.env = dict(lab_env(os.environ), FIXTURE_ADMIN_TOKEN=self.admin_token,
                        FIXTURE_READER_TOKEN=self.reader_token, FIXTURE_STATUS_TOKEN=self.status_token,
                        FIXTURE_ASK_TOKEN=self.ask_token, FIXTURE_CACHE_TOKEN=self.cache_token,
                        FIXTURE_CACHE_LISTEN=PROXY_LISTEN)
        self.upstreams: dict[int, subprocess.Popen] = {}
        self.server: subprocess.Popen | None = None
        self.server_toml = lab / "server.toml"
        self.key = lab / "effective-version.key"

    def run(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run([self.jul, *args], env=self.env, capture_output=True, text=True, timeout=60)

    def write_config(self, source: str, edit=None) -> None:
        text = build_config(self.lab, source)
        self.server_toml.write_text(edit(text) if edit else text)

    def start_upstream(self, port: int, directory: str) -> None:
        self.start_process(port, ["-m", "http.server", str(port), "--bind", "127.0.0.1",
                                  "--directory", str(FIXTURE / directory)])

    def start_slow_upstream(self, port: int) -> None:
        self.start_process(port, [str(Path(__file__).resolve()), "--slow-upstream", str(port)])

    def start_process(self, port: int, args: list[str]) -> None:
        log = open(self.lab / f"upstream-{port}.log", "wb")
        self.upstreams[port] = subprocess.Popen([sys.executable, *args], stdout=log, stderr=subprocess.STDOUT)
        self.wait_port(port)

    def stop_upstream(self, port: int) -> None:
        reap(self.upstreams.pop(port), timeout=10)

    def start_server(self) -> None:
        log = open(self.lab / "jul.log", "ab")
        self.server = subprocess.Popen(
            [self.jul, "serve", "-config", str(self.server_toml),
             "-effective-version-key-file", str(self.key)],
            env=self.env, stdout=log, stderr=subprocess.STDOUT)
        deadline = time.monotonic() + STARTUP_DEADLINE
        while time.monotonic() < deadline:
            if self.server.poll() is not None:
                raise FixtureError("jul serve exited during startup; see $LAB/jul.log")
            try:
                if http("GET", ADMIN + "/readyz")[0] == 200:
                    return
            except OSError:
                pass
            time.sleep(0.1)
        raise FixtureError("jul serve did not become ready")

    def stop_server(self) -> None:
        if self.server is not None:
            proc, self.server = self.server, None
            reap(proc, timeout=20)

    def reload(self, before: str) -> str:
        assert self.server is not None
        self.server.send_signal(signal.SIGHUP)
        deadline = time.monotonic() + STARTUP_DEADLINE
        while time.monotonic() < deadline:
            current = self.status()["serving_version"]
            if current != before:
                return current
            time.sleep(0.1)
        raise FixtureError("serving_version did not change after SIGHUP")

    @staticmethod
    def wait_port(port: int) -> None:
        deadline = time.monotonic() + STARTUP_DEADLINE
        while time.monotonic() < deadline:
            with socket.socket() as sock:
                if sock.connect_ex(("127.0.0.1", port)) == 0:
                    return
            time.sleep(0.05)
        raise FixtureError(f"port {port} did not open")

    def status(self) -> dict:
        code, headers, body = http("GET", ADMIN + "/api/v1/status", token=self.reader_token)
        require_status("GET /api/v1/status", code, headers, body)
        return json.loads(body)

    def cli_status(self, caller_env: dict | None = None) -> dict:
        """`jul status --json` as a `status:read` reader, the next check a finding names.

        The reader token goes on stdin through ``--token-file -``, the highest
        credential precedence, and the environment is scrubbed again, so an
        operator's JUL_TOKEN_FILE, JUL_TOKEN or endpoint can never be used.
        """
        res = subprocess.run([self.jul, "status", "--json", "--endpoint", ADMIN, "--token-file", "-"],
                             input=self.reader_token, capture_output=True, text=True, timeout=30,
                             env=lab_env({**self.env, **(caller_env or {})}))
        out = json.loads(res.stdout or "{}")
        if res.returncode != 0 or not out.get("ok"):
            raise FixtureError(f"jul status --json failed ({res.returncode}): {out.get('error')}")
        return out

    def route_test(self, req: dict, token: str | None = None) -> tuple[int, dict]:
        code, _, body = http("POST", ADMIN + "/api/v1/routes/test", token=token or self.admin_token,
                             body={"method": req["method"], "host": req["host"], "path": req["path"]})
        return code, (json.loads(body) if code == 200 else {})

    def tail(self, limit: int = TAIL_LIMIT) -> list[dict]:
        code, headers, body = http("GET", f"{ADMIN}/api/observability/logs?limit={limit}", token=self.reader_token)
        require_status("GET /api/observability/logs", code, headers, body)
        return json.loads(body)

    def diagnose_api(self, body: dict, token: str | None = None) -> tuple[int, dict]:
        code, headers, raw = http("POST", ADMIN + "/api/v1/diagnose",
                                  token=token if token is not None else self.reader_token, body=body)
        require_status("POST /api/v1/diagnose", code, headers, raw, expected=(200, 401, 403))
        return code, json.loads(raw or b"{}")

    def diagnose_cli(self, body: dict, token: str | None = None, *, text: bool = False) -> dict | str:
        """`jul diagnose --json` as the reader; the token goes on stdin, as for `jul status`."""
        args = [self.jul, "diagnose", "--endpoint", ADMIN, "--token-file", "-"]
        if not text:
            args.append("--json")
        for flag, key in (("--method", "method"), ("--host", "host"), ("--path", "path"),
                          ("--request-id", "request_id"), ("--intended-target", "intended_target"),
                          ("--question", "question"), ("--listen", "listen"),
                          ("--pool", "pool"), ("--pool-scheme", "pool_scheme"),
                          ("--scheme", "scheme"), ("--event-id", "event_id"), ("--trace-id", "trace_id")):
            if body.get(key):
                args += [flag, body[key]]
        for prefix, key in (("--sent-under", "sent_under"), ("--target", "target")):
            for suffix, field in (("-version", "serving_version"), ("-boot", "boot_id")):
                if (body.get(key) or {}).get(field):
                    args += [prefix + suffix, body[key][field]]
        res = subprocess.run(args, input=token or self.reader_token, capture_output=True, text=True, timeout=30,
                             env=lab_env(self.env))
        if text:
            if res.returncode != 0:
                raise FixtureError(f"jul diagnose text failed ({res.returncode})")
            return res.stdout
        out = json.loads(res.stdout or "{}")
        if res.returncode != 0 or not out.get("ok"):
            raise FixtureError(f"jul diagnose --json failed ({res.returncode}): {out.get('error')}")
        return out["diagnosis"]

    def tail_record(self, request_id: str) -> dict | None:
        matches = [entry for entry in self.tail() if entry.get("request_id") == request_id]
        if len(matches) > 1:
            return {"ambiguous": "duplicate request id"}
        return matches[0] if matches else None

    def file_record(self, request_id: str) -> dict | None:
        path = self.lab / "access.log"
        if not path.exists():
            return None
        matches = []
        with path.open("rb") as handle:
            for raw in handle.read(1 << 20).splitlines():
                try:
                    entry = json.loads(raw)
                except ValueError:
                    continue
                if entry.get("msg") == "access" and entry.get("request_id") == request_id:
                    matches.append(entry)
        if len(matches) > 1:
            raise FixtureError(f"request id {request_id} is ambiguous in the access file")
        return matches[0] if matches else None

    def send(self, req: dict, request_id: str, headers: dict | None = None) -> dict:
        # wire_path sends another escaped spelling of the same decoded path.
        wire = req.get("wire_path") or urllib.parse.quote(req["path"], safe="/")
        code, headers, body = http(req["method"], PROXY + wire,
                                   headers={"X-Request-ID": request_id, **(headers or {})})
        echoed = {k.lower(): v for k, v in headers.items()}.get("x-request-id")
        if echoed != request_id:
            raise FixtureError(f"X-Request-ID not echoed for {request_id}: {echoed!r}")
        x_cache = {k.lower(): v for k, v in headers.items()}.get("x-cache")
        return {"status": code, "marker": marker_of(body), **({"x_cache": x_cache} if x_cache else {})}

    def cache_decisions(self, req: dict) -> list[dict]:
        """The native cache decisions for the request's host and decoded path, newest first.

        Inspection reports the escaped path the cache keyed the decision under,
        which may be any spelling of it, so the whole host is read and filtered."""
        code, headers, body = http("POST", ADMIN + "/api/v1/cache/inspect", token=self.cache_token,
                                   body={"selector": {"kind": "host", "host": req["host"]}})
        require_status("POST /api/v1/cache/inspect", code, headers, body)
        decisions = json.loads(body)["inspection"].get("decisions") or []
        exact = [{**d, "path": req["path"]} for d in decisions if urllib.parse.unquote(d.get("path", "")) == req["path"]]
        return sorted(exact, key=lambda d: d["observed_at"], reverse=True)

    def close(self) -> None:
        # Each child is reaped independently so one stuck process cannot leak the others.
        errors = []
        for stop in [self.stop_server] + [lambda p=p: self.stop_upstream(p) for p in list(self.upstreams)]:
            try:
                stop()
            except (OSError, subprocess.SubprocessError) as err:
                errors.append(str(err))
        if errors:
            raise FixtureError("cleanup failed: " + "; ".join(errors))


def reap(proc: subprocess.Popen, timeout: float) -> None:
    if proc.poll() is None:
        proc.send_signal(signal.SIGTERM)
        try:
            proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)


def simulated(result: dict) -> dict:
    return {k: result.get(k) for k in ("match_type", "match", "target")}


def target_currency(recorded: dict, live: dict) -> str:
    """Compare a finding's recorded target with a fresh status read (`jul status --json`).

    ``current`` means the same process still serves the same version. It does
    not attribute an earlier request: a reload and revert inside one boot can
    restore the same version (G7), so historical attribution stays with the
    correlation rules.
    """
    keys = ("serving_version", "boot_id")
    if any(not recorded.get(k) or not live.get(k) for k in keys):
        return "unknown"
    return "current" if all(recorded[k] == live[k] for k in keys) else "superseded"


def valid_simulation(sim) -> bool:
    return isinstance(sim, dict) and bool(sim.get("match")) and sim.get("target") in KNOWN_TARGETS


def classify(c: dict) -> tuple[str | None, str]:
    """Reference classifier for the draft finding contract (docs/specs/ask-jul-diagnose.md).

    It consumes only native facts and is the oracle the #792 implementation must
    reproduce; it is not shipped product code. ``simulated`` is the serving
    simulation; ``disk_simulated`` is present only when the file on disk was
    simulated separately. Every available observation must agree, and a fact a
    source does not carry (such as an absent marker) never counts as agreement.
    Divergence needs two valid simulations and is reported with or without a
    request record; an empty or failed result on either side is malformed. The tail-only pilot has no authorized read-only disk
    simulation, so it defers that case (A3). A record dispatched by another
    generation is stale: its attempts are shown but never compared (G3).
    """
    sim = c["simulated"]
    observations = c.get("observations")
    disk = c.get("disk_simulated")
    targets: set = set()
    # Divergence is concluded only from two valid simulations; a failed or empty
    # result on either side supports no comparison.
    if disk is not None and not (valid_simulation(sim) and valid_simulation(disk)):
        return "evidence.malformed", "unknown"
    if observations:
        if any(o.get("ambiguous") for o in observations):
            return "evidence.ambiguous", "unknown"
        if c.get("generation_changed"):
            return "evidence.stale_generation", "stale"
        if not valid_simulation(sim):
            # No route was simulated, so no routing conclusion is supported.
            return "evidence.malformed", "unknown"
        if any(not isinstance(o.get("status"), int) for o in observations):
            return "evidence.malformed", "unknown"
        if len({o["status"] for o in observations}) != 1:
            return "evidence.inconsistent", "observations_disagree"
        if any(o.get("contradictory") for o in observations):
            return "evidence.inconsistent", "record_contradicts_itself"
        targets = {o["target"] for o in observations if o.get("target")}
        if targets and targets != {sim["target"]}:
            return "evidence.inconsistent", "observation_contradicts_serving_simulation"
    # Divergence compares two simulations, so it needs no request record.
    if disk is not None and disk != sim:
        return "config.file_active_divergence", "disk_and_serving_simulations_differ"
    if not observations:
        if c.get("boot_changed"):
            return "evidence.stale_generation", "stale"
        return "evidence.observation_unavailable", "simulated_only"
    if not targets:
        return "evidence.target_unattributed", "outcome_observed_target_unattributed"
    if sim["target"] != c["intended_target"]:
        return "route.unexpected_selection", "target_observed"
    if any(o.get("upstream_reason") for o in observations):
        return "upstream.error_observed", "target_observed"
    return None, "target_observed"


# Reasons whose stage alone does not name the outcome. Everything else in the
# bypass, admission and capture stages kept the response out of the cache.
CACHE_REFUSED_REUSE = {"auth_reuse_restricted", "route_ownership_mismatch", "route_policy_mismatch",
                       "disk_read_failed", "fill_lock_not_reusable"}
# Recorded after the lookup, whatever their stage: an event stream or 101 from
# the origin, or a waiter that stopped waiting for another fill.
CACHE_NOT_STORED = {"sse_bypass", "interim_response_not_captured", "fill_lock_timeout"}
# A range request passed to the origin whole after its lookup and fill: the
# fill's own outcome decides.
CACHE_RANGE_FALLBACK = "range_bypass"
CACHE_STAGE_OUTCOME = {"bypass": "cache.bypass_observed", "admission": "cache.not_stored_observed",
                       "capture": "cache.not_stored_observed"}


def cache_decision_outcome(decision: dict) -> str | None:
    """The finding one native decision supports, or None when it is context only."""
    reason, stage = decision.get("reason"), decision.get("stage")
    if reason in CACHE_REFUSED_REUSE:
        return "cache.reuse_refused_observed"
    if reason in CACHE_NOT_STORED:
        return "cache.not_stored_observed"
    if stage in CACHE_STAGE_OUTCOME:
        return CACHE_STAGE_OUTCOME[stage]
    if stage == "publication":
        return "cache.stored_observed" if reason == "response_stored" else "cache.not_stored_observed"
    if stage == "fill_lock":
        return "cache.not_stored_observed"
    # Stale-if-error eligibility (validation stage) is context: a purge can
    # still prevent the reuse, which the cache records only when it serves.
    if stage == "reuse":
        return "cache.reuse_observed"
    return None


# Summary decisions the cache records after a more specific companion for the
# same request, such as capture_not_stored after response_no_store.
CACHE_GENERIC = {"capture_not_stored", "stale_reuse"}


def classify_cache(c: dict) -> tuple[str, str]:
    """Reference classifier for the cache question (docs/specs/ask-jul-diagnose.md).

    ``policy`` holds the switches the cache handler checks; ``decisions`` are
    the native decisions for the exact host and cache path, newest first, or
    None when the caller cannot read them. Native inspection does not
    disclose the request a decision was made for; the lab attributes each
    decision to the request it sent just before it (``sent_by``: the request
    ID, the send number, the method, listener and client path it was sent
    with, and the serving version that dispatched it). Only decisions of a
    send with the diagnosed ``method``, ``listen`` and ``path`` (and, with
    ``request_id``, that ID) decide; a decision marked ``refresh`` (a
    publication after the client was served from the cache) is context,
    decisions from two sends under one ID are ambiguous, and so is an ID
    whose decisions all belong to a send with another method, listener or
    path. A generic decision gives way to its specific companion from the
    same send, and a deciding send dispatched under another serving version
    than ``serving_version`` is stale. A decision supports a likely, never an
    observed, conclusion.
    """
    p = c["policy"]
    if not (p["enabled"] and p["route"] and p["action_cacheable"] and p["method_cacheable"]):
        return "cache.disabled", "likely"
    if c.get("denied"):
        return "evidence.permission_denied", "unknown"
    if not p["decision_samples"]:
        return "cache.no_evidence", "unknown"
    request_id = c.get("request_id")
    scope = (c.get("method", "GET"), c.get("listen"), c.get("path"))
    decisions = c.get("decisions") or []

    def bound(d: dict) -> bool:
        return bool(d.get("sent_by")) and tuple(d["sent_by"][2:5]) == scope
    named = [d for d in decisions if request_id and (d.get("sent_by") or (None,))[0] == request_id]
    mine = [d for d in named if bound(d)]
    if len({d["sent_by"][:2] for d in mine}) > 1:
        return "evidence.ambiguous", "unknown"
    for i, decision in enumerate(decisions):
        outcome = cache_decision_outcome(decision)
        if not outcome or decision.get("refresh") or not (decision in mine if request_id else bound(decision)):
            continue
        if decision["reason"] in CACHE_GENERIC or decision["reason"] == CACHE_RANGE_FALLBACK:
            fallback = decision["reason"] == CACHE_RANGE_FALLBACK
            specific = next((d for d in decisions[i + 1:] if d.get("sent_by") == decision["sent_by"]
                             and d.get("refresh") == decision.get("refresh") and d["reason"] not in CACHE_GENERIC
                             and d["reason"] != CACHE_RANGE_FALLBACK and cache_decision_outcome(d)
                             and (fallback or cache_decision_outcome(d) == outcome)), None)
            if specific:
                decision, outcome = specific, cache_decision_outcome(specific)
        c["deciding"] = decision["reason"]
        if c.get("serving_version") and decision["sent_by"][5] != c["serving_version"]:
            return "evidence.stale_generation", "unknown"
        return outcome, "likely"
    if len(named) > len(mine):
        return "evidence.ambiguous", "unknown"
    return "cache.no_evidence", "unknown"


def file_cache_policy(text: str, sim: dict, method: str, listen: str = "127.0.0.1:18081",
                      env: dict | None = None) -> dict:
    """The cache switches for the simulated location on ``listen``, read from configuration text.

    A ``${env:NAME}`` listener is resolved from ``env``, as Jul resolves it.
    """
    cfg = tomllib.loads(text)
    cache = cfg.get("cache") or {}

    def resolved(value: str | None) -> str | None:
        return re.sub(r"\$\{env:([A-Za-z_][A-Za-z0-9_]*)\}", lambda m: (env or {}).get(m[1], ""), value or "")
    locs = [loc for srv in cfg.get("servers") or [] if resolved(srv.get("listen")) == listen
            for loc in srv.get("locations") or [] if loc.get("match", {}).get("path") == sim.get("match")]
    loc = locs[0] if len(locs) == 1 else {}
    bypass = loc.get("cache_policy") or {}
    return {"enabled": bool(cache.get("enabled")), "route": bool(loc.get("cache")),
            "action_cacheable": bool(loc.get("proxy_pass") or loc.get("fastcgi_pass")),
            "method_cacheable": method in ("GET", "HEAD"),
            "cookie_bypass": bool(bypass.get("bypass_cookies") or bypass.get("bypass_any_cookie")),
            "decision_samples": bool(cache.get("decision_samples"))}


CACHE_POLICY_ON = {"enabled": True, "route": True, "action_cacheable": True, "method_cacheable": True,
                   "cookie_bypass": False, "decision_samples": True}


def dec(reason: str, stage: str) -> dict:
    return {"reason": reason, "stage": stage}


CACHE_SELF_TEST_CASES = (
    ("cache off", {**CACHE_POLICY_ON, "enabled": False}, [dec("fresh_hit", "reuse")], False, "cache.disabled"),
    ("location not cached", {**CACHE_POLICY_ON, "route": False}, [], False, "cache.disabled"),
    ("static action", {**CACHE_POLICY_ON, "action_cacheable": False}, [], False, "cache.disabled"),
    ("POST", {**CACHE_POLICY_ON, "method_cacheable": False}, [], False, "cache.disabled"),
    ("ineligible wins over denial", {**CACHE_POLICY_ON, "route": False}, None, True, "cache.disabled"),
    ("no cache:inspect", CACHE_POLICY_ON, None, True, "evidence.permission_denied"),
    ("samples off", {**CACHE_POLICY_ON, "decision_samples": False}, [], False, "cache.no_evidence"),
    ("nothing sampled", CACHE_POLICY_ON, [], False, "cache.no_evidence"),
    ("context only", CACHE_POLICY_ON, [dec("memory_eviction", "eviction"), dec("vary_changed", "validation")],
     False, "cache.no_evidence"),
    ("cookie bypass", CACHE_POLICY_ON, [dec("cookie_bypass", "bypass")], False, "cache.bypass_observed"),
    ("origin private", CACHE_POLICY_ON, [dec("response_private", "admission")], False, "cache.not_stored_observed"),
    ("oversize", CACHE_POLICY_ON, [dec("capture_oversize", "capture")], False, "cache.not_stored_observed"),
    ("fenced", CACHE_POLICY_ON, [dec("publication_failed_or_fenced", "publication")], False,
     "cache.not_stored_observed"),
    ("stored", CACHE_POLICY_ON, [dec("response_stored", "publication")], False, "cache.stored_observed"),
    ("newest wins", CACHE_POLICY_ON, [dec("fresh_hit", "reuse"), dec("response_stored", "publication")], False,
     "cache.reuse_observed"),
    ("context skipped", CACHE_POLICY_ON, [dec("disk_eviction", "eviction"), dec("cookie_bypass", "bypass")], False,
     "cache.bypass_observed"),
    ("stale if error is eligibility, not reuse", CACHE_POLICY_ON, [dec("stale_if_error", "validation")], False,
     "cache.no_evidence"),
    ("stale if error reuse", CACHE_POLICY_ON, [dec("stale_reuse", "reuse"), dec("stale_if_error_reuse", "reuse"),
                                               dec("stale_if_error", "validation")], False, "cache.reuse_observed"),
    ("route mismatch", CACHE_POLICY_ON, [dec("route_policy_mismatch", "reuse")], False,
     "cache.reuse_refused_observed"),
    ("fill lock timeout", CACHE_POLICY_ON, [dec("fill_lock_timeout", "fill_lock")], False,
     "cache.not_stored_observed"),
    ("event stream", CACHE_POLICY_ON, [dec("sse_bypass", "bypass")], False, "cache.not_stored_observed"),
    ("switching protocols", CACHE_POLICY_ON, [dec("interim_response_not_captured", "capture")], False,
     "cache.not_stored_observed"),
    ("upgrade request", CACHE_POLICY_ON, [dec("upgrade_bypass", "bypass")], False, "cache.bypass_observed"),
    ("fill lock uncacheable", CACHE_POLICY_ON, [dec("fill_lock_uncacheable", "fill_lock")], False,
     "cache.not_stored_observed"),
)


def simulation_intent(sim: dict, intended: str) -> str | None:
    if not sim.get("target"):
        return None
    return "matches" if sim["target"] == intended else "differs"


def attempt_target(tail: dict, config: str) -> tuple[str | None, bool]:
    """The target every recorded attempt belongs to under ``config``, and whether the record contradicts itself.

    Truncated, absent or mixed attempts name no target. A responder is only the
    backend of a final response attempt; a Jul-generated error has none.
    """
    attempts = tail.get("attempts") or []
    responder = tail.get("responder")
    if any(a.get("n") != i + 1 for i, a in enumerate(attempts)):
        return None, True
    if responder and (not attempts or (not tail.get("attempts_truncated") and (
            attempts[-1].get("backend") != responder or attempts[-1].get("outcome") != "response"))):
        return None, True
    if not attempts or tail.get("attempts_truncated"):
        return None, False
    backends = {a.get("backend") for a in attempts}
    owners = [t for t, (members, _) in CONFIG_TARGETS[config].items() if backends <= members]
    return (owners[0] if len(owners) == 1 else None), False


def correlate(tail: dict | None, req: dict, config: str = "jul.toml") -> dict | None:
    """Apply the correlation rule; a record for another method, path or host is ambiguous."""
    if tail is None:
        return None
    if tail.get("ambiguous"):
        return {"ambiguous": tail["ambiguous"]}
    # The tail strips the port (G8); the fixture has one listener per host name.
    want_host = req["host"].rsplit(":", 1)[0]
    if (tail.get("method"), tail.get("path"), tail.get("host")) != (req["method"], req["path"], want_host):
        return {"ambiguous": "method, path or host mismatch"}
    out = {"source": "access_log.tail", "status": tail.get("status"), "upstream_reason": tail.get("upstream_reason")}
    # G3: the recorded attempts name the target; an older record has none.
    target, contradictory = attempt_target(tail, config)
    if target:
        out["target"] = target
    if contradictory:
        out["contradictory"] = True
    return out


def marker_observation(response: dict, config: str) -> dict:
    """The lab-only response marker; it names a target only when an upstream answered."""
    family = (response.get("marker") or "").split("-")[0]
    targets = [t for t, (_, fam) in CONFIG_TARGETS[config].items() if fam == family]
    return {"source": "fixture.response_marker", "status": response["status"],
            "target": targets[0] if len(targets) == 1 else None}


def observations_for(obs: dict, profile: str) -> list[dict] | None:
    # The Jul-owned record anchors correlation in both profiles.
    if obs["observed"] is None:
        return None
    items = [obs["observed"]]
    if profile == "tail+fixture_marker" and obs["response"] is not None and not obs["observed"].get("ambiguous"):
        items.append(marker_observation(obs["response"], obs["config"]))
    return items


def observe(lab: Lab, req: dict, request_id: str, *, send: bool = True, config: str = "jul.toml",
            response: dict | None = None) -> dict:
    """Correlate one request; ``config`` is the serving configuration that handled it."""
    if send:
        response = lab.send(req, request_id)
    tail = lab.tail_record(request_id)
    return {"response": response, "tail": tail, "file": lab.file_record(request_id),
            "observed": correlate(tail, req, config), "config": config}


def serve_slow_upstream(port: int) -> int:
    """Lab slow upstream: every request is answered with SLOW-OK after SLOW_DELAY seconds.

    /api/swr/ is answered at once with a new version of the API page and no
    validator, so a cache refresh cannot be a 304 and stores a new body.
    /api/origin/no-store and /api/origin/private are answered at once with
    that Cache-Control. The first request for a /api/sie/ path is answered at
    once with a one-second, stale-if-error copy and a validator; later ones with a 503 after
    SIE_DELAY seconds, the window a purge lands in during validation.
    /api/validated/<id>/<stored|no-store> always carries a new validator: the
    first answer is cacheable, later ones (a client's no-cache validation)
    are a replacement 200 that is cacheable or no-store.
    """
    served = iter(range(1, 1 << 30))
    sie_seen: set[str] = set()
    validated_seen: set[str] = set()
    review_copies = iter(range(1, 1 << 30))

    class Slow(BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            self.rfile.read(int(self.headers.get("Content-Length", "0")))
            self.send_response(204)
            self.end_headers()

        def do_GET(self) -> None:  # noqa: N802 (http.server API)
            status, control = 200, None
            if self.path == "/diagnose-origin-rate":
                status, body = 429, b""
            elif self.path == "/diagnose-download":
                body = b"x" * 65536
            elif self.path.startswith("/api/swr/"):
                body = f"API-EXPECTED\nversion {next(served)}\n".encode()
            elif self.path.startswith("/api/origin/"):
                body, control = b"API-EXPECTED\n", self.path.rsplit("/", 1)[-1]
            elif self.path == "/api/review":
                body = b"API-EXPECTED\n"
                if self.headers.get("Authorization"):
                    control = "no-store"
                else:
                    control = ("max-age=1, stale-while-revalidate=60"
                               if next(review_copies) == 1 else "max-age=60")
            elif self.path.startswith("/api/validated/"):
                body = f"API-EXPECTED\nversion {next(served)}\n".encode()
                replaced = self.path in validated_seen and self.path.endswith("/no-store")
                control = "no-store" if replaced else "max-age=60"
                validated_seen.add(self.path)
            elif self.path.startswith("/api/sie/") and self.path not in sie_seen:
                sie_seen.add(self.path)
                body, control = b"API-EXPECTED\n", "max-age=1, stale-if-error=60"
            elif self.path.startswith("/api/sie/"):
                time.sleep(SIE_DELAY)
                status, body = 503, b"origin unavailable\n"
            else:
                time.sleep(SLOW_DELAY)
                body = b"SLOW-OK\n"
            self.send_response(status)
            self.send_header("Content-Type", "text/plain")
            if self.path == "/diagnose-download":
                self.send_header("Content-Length", str(len(body)))
            self.send_header("Content-Length", str(len(body)))
            if control:
                self.send_header("Cache-Control", control)
            if status == 200 and self.path.startswith("/api/sie/"):
                self.send_header("ETag", '"sie"')
            if self.path.startswith("/api/validated/"):
                self.send_header("ETag", f'"{hashlib.sha256(body).hexdigest()[:12]}"')
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, fmt: str, *args) -> None:
            sys.stderr.write(fmt % args + "\n")

    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    ThreadingHTTPServer(("127.0.0.1", port), Slow).serve_forever()
    return 0


def tail_obs(status: int, reason: str | None = None) -> dict:
    return {"source": "access_log.tail", "status": status, "upstream_reason": reason}


def marker_obs(status: int, target: str | None) -> dict:
    return {"source": "fixture.response_marker", "status": status, "target": target}


SELF_TEST_CASES = (
    # (name, serving target, observations, extra, expected finding)
    ("wrong route, tail only", PORTAL, [tail_obs(200)], {}, "evidence.target_unattributed"),
    ("wrong route, target observed", PORTAL, [tail_obs(200), marker_obs(200, PORTAL)], {},
     "route.unexpected_selection"),
    ("absent marker is not agreement", PORTAL, [tail_obs(200), marker_obs(200, None)], {},
     "evidence.target_unattributed"),
    ("upstream error, tail only", API, [tail_obs(502, "upstream_connect_failed")], {},
     "evidence.target_unattributed"),
    ("upstream error, Jul 502 has no marker", API, [tail_obs(502, "upstream_connect_failed"), marker_obs(502, None)], {},
     "evidence.target_unattributed"),
    ("upstream error, source names the target", API,
     [{**tail_obs(502, "upstream_connect_failed"), "target": API}], {}, "upstream.error_observed"),
    ("upstream error on an unintended route", PORTAL,
     [{**tail_obs(502, "upstream_connect_failed"), "target": PORTAL}], {}, "route.unexpected_selection"),
    ("200 response with a 502 record", API, [tail_obs(502, "upstream_connect_failed"), marker_obs(200, API)], {},
     "evidence.inconsistent"),
    ("record without status", API, [tail_obs(None)], {}, "evidence.malformed"),
    ("target contradicts serving simulation", API, [tail_obs(200), marker_obs(200, PORTAL)], {},
     "evidence.inconsistent"),
    ("disk differs from serving, tail only", PORTAL, [tail_obs(200)],
     {"disk_simulated": {"match_type": "prefix", "match": "/api/", "target": API}}, "config.file_active_divergence"),
    ("observed target follows disk, not serving", PORTAL, [tail_obs(200), marker_obs(200, API)],
     {"disk_simulated": {"match_type": "prefix", "match": "/api/", "target": API}}, "evidence.inconsistent"),
    ("disk differs from serving, no request record", PORTAL, None,
     {"disk_simulated": {"match_type": "prefix", "match": "/api/", "target": API}}, "config.file_active_divergence"),
    ("disk differs from serving, no record after restart", PORTAL, None,
     {"disk_simulated": {"match_type": "prefix", "match": "/api/", "target": API}, "boot_changed": True},
     "config.file_active_divergence"),
    ("empty disk simulation", PORTAL, None, {"disk_simulated": {}}, "evidence.malformed"),
    ("failed disk simulation, tail only", PORTAL, [tail_obs(200)],
     {"disk_simulated": {"match_type": None, "match": None, "target": None}}, "evidence.malformed"),
    ("empty serving simulation, valid disk", None, None,
     {"disk_simulated": {"match_type": "prefix", "match": "/api/", "target": API}}, "evidence.malformed"),
    ("disk equals serving, no request record", API, None,
     {"disk_simulated": {"target": API, "match": "/api/"}}, "evidence.observation_unavailable"),
    ("ambiguous record", API, [{"ambiguous": "method, path or host mismatch"}], {}, "evidence.ambiguous"),
    ("no observation", API, None, {}, "evidence.observation_unavailable"),
    ("restart", API, None, {"boot_changed": True}, "evidence.stale_generation"),
    ("no simulated route", None, [tail_obs(200), marker_obs(200, API)], {}, "evidence.malformed"),
    ("healthy, tail only", API, [tail_obs(200)], {}, "evidence.target_unattributed"),
    ("healthy, target observed", API, [tail_obs(200), marker_obs(200, API)], {}, None),
    # G3: the tail's recorded attempts name the target.
    ("tail attempts name the wrong target", PORTAL, [{**tail_obs(200), "target": PORTAL}], {},
     "route.unexpected_selection"),
    ("tail attempts and marker disagree", API, [{**tail_obs(200), "target": API}, marker_obs(200, PORTAL)], {},
     "evidence.inconsistent"),
    ("record contradicts itself", API, [{**tail_obs(200), "contradictory": True}], {}, "evidence.inconsistent"),
    ("dispatched by an earlier generation", API, [{**tail_obs(200), "target": API}], {"generation_changed": True},
     "evidence.stale_generation"),
)


def attempt(n: int, backend: str, outcome: str = "response", status: int | None = 200) -> dict:
    return {"n": n, "backend": backend, "outcome": outcome, **({"status": status} if outcome == "response" else {})}


ATTEMPT_TARGET_CASES = (
    # (name, config, tail record, expected (target, contradictory))
    ("older record without attempts", "jul.toml", {}, (None, False)),
    ("Jul-generated 502 names the attempted target", "fixed.toml",
     {"attempts": [attempt(1, "127.0.0.1:18083", "upstream_connect_failed")]}, (API, False)),
    ("retry stays inside the pool", RETRY_CONFIG,
     {"attempts": [attempt(1, "127.0.0.1:18084", "upstream_connect_failed"), attempt(2, "127.0.0.1:18083")],
      "responder": "127.0.0.1:18083"}, (POOL, False)),
    ("truncated attempts name nothing", RETRY_CONFIG,
     {"attempts": [attempt(1, "127.0.0.1:18083")], "attempts_truncated": True}, (None, False)),
    ("attempts across two targets name nothing", "jul.toml",
     {"attempts": [attempt(1, "127.0.0.1:18082", "upstream_timeout"), attempt(2, "127.0.0.1:18083")],
      "responder": "127.0.0.1:18083"}, (None, False)),
    ("responder after a failed attempt", "fixed.toml",
     {"attempts": [attempt(1, "127.0.0.1:18083", "upstream_connect_failed")], "responder": "127.0.0.1:18083"},
     (None, True)),
    ("responder is not the last attempt", RETRY_CONFIG,
     {"attempts": [attempt(1, "127.0.0.1:18083"), attempt(2, "127.0.0.1:18084")], "responder": "127.0.0.1:18083"},
     (None, True)),
    ("attempts out of order", "jul.toml", {"attempts": [attempt(2, "127.0.0.1:18082")]}, (None, True)),
)


# Native checks a finding may recommend under the pilot's read permissions.
# A cache finding may also name cache inspection, which its caller holds.
NEXT_CHECK_APIS = {"GET /api/v1/status": "status:read", "GET /api/observability/logs": "observability:read",
                   "POST /api/v1/cache/inspect": "cache:inspect", "GET /api/v1/waf/events": "observability:read"}
NEXT_CHECK_COMMANDS = {"jul status": "status:read", "jul cache": "cache:inspect",
                       "jul waf events": "observability:read"}


def next_check_problems(text: str) -> list[str]:
    """A next check must be runnable by the diagnosing operator on a shipped build."""
    apis = (api.rstrip(".,;)") for api in re.findall(r"\b(?:GET|POST|PUT|PATCH|DELETE) /api/\S+", text))
    problems = [f"unsupported API {api}" for api in apis
                if api not in NEXT_CHECK_APIS and not re.fullmatch(r"GET /api/v1/upstreams/[a-zA-Z0-9_.-]{1,128}", api)]
    problems += [f"unsupported command {cmd}" for cmd in re.findall(r"\bjul (?:waf events\b|[a-z-]+)", text)
                 if cmd not in NEXT_CHECK_COMMANDS]
    # One status read shows only the current version; it must be compared with the finding's record.
    if re.search(r"(unchanged|has not changed|not changed) since", text, re.I):
        problems.append("a single status read cannot show the version stayed unchanged")
    if re.search(r"route tester|config:write", text, re.I):
        problems.append("route tester requires config:write")
    return problems


def self_test() -> int:
    truth = json.loads((DIAGNOSE / "ground-truth.json").read_text())
    intended = truth["intended_target"]
    failures = [f"{row['id']} next check: {p}" for row in truth["scenarios"]
                for p in next_check_problems(row.get("native_next_check", ""))]
    for bad in ("Review that location with POST /api/v1/routes/test.", "jul routes test shows it.",
                "Use the Console route tester.", "jul status shows serving_version unchanged since the request."):
        if not next_check_problems(bad):
            failures.append(f"next-check guard accepted {bad!r}")
    for name, target, observations, extra, want in SELF_TEST_CASES:
        got, _ = classify({"simulated": {"target": target, "match": "/api/" if target else None},
                           "observations": observations, "intended_target": intended, **extra})
        if got != want:
            failures.append(f"{name}: got {got!r}, want {want!r}")
    scrubbed = lab_env({"PATH": "/bin", "JUL_TOKEN_FILE": "/x", "JUL_TOKEN": "t", "JUL_ADMIN_TOKEN": "a",
                        "JUL_ENDPOINT": "https://e", "HTTPS_PROXY": "p"})
    if scrubbed != {"PATH": "/bin"}:
        failures.append(f"lab_env kept caller settings: {sorted(scrubbed)}")
    rec = {"serving_version": "ev1:a", "boot_id": "b1"}
    for live, want in (({**rec}, "current"), ({**rec, "serving_version": "ev1:b"}, "superseded"),
                       ({**rec, "boot_id": "b2"}, "superseded"), ({"serving_version": "ev1:a"}, "unknown")):
        if target_currency(rec, live) != want:
            failures.append(f"target_currency({live}) != {want}")
    host_req = {"method": "GET", "host": "127.0.0.1:18081", "path": "/api/"}
    if not correlate({"method": "GET", "path": "/api/", "host": "other.test", "status": 200}, host_req).get("ambiguous"):
        failures.append("wrong host was correlated")
    if correlate({"method": "GET", "path": "/api/", "host": "127.0.0.1", "status": 200}, host_req).get("ambiguous"):
        failures.append("matching record was rejected")
    for name, config, tail, want in ATTEMPT_TARGET_CASES:
        if attempt_target(tail, config) != want:
            failures.append(f"attempt_target {name}: got {attempt_target(tail, config)}, want {want}")
    on = ("GET", "127.0.0.1:18081", "/api/")
    for name, policy, decisions, denied, want in CACHE_SELF_TEST_CASES:
        got, conclusion = classify_cache({"policy": policy, "denied": denied, "method": on[0], "listen": on[1],
                                          "path": on[2], "decisions": None if decisions is None else
                                          [{**d, "sent_by": ("x", 0, *on, "v1")} for d in decisions]})
        if got != want or conclusion != ("likely" if got.startswith("cache.") and got != "cache.no_evidence" else "unknown"):
            failures.append(f"classify_cache {name}: got {got!r} ({conclusion}), want {want!r}")
    other = [{**dec("cookie_bypass", "bypass"), "sent_by": ("b", 1, *on, "v1")},
             {**dec("fresh_hit", "reuse"), "sent_by": ("a", 0, *on, "v1")},
             {**dec("response_stored", "publication"), "sent_by": ("c", 2, *on, "v1"), "refresh": True},
             {**dec("stale_reuse", "reuse"), "sent_by": ("c", 2, *on, "v1")},
             {**dec("cookie_bypass", "bypass"), "sent_by": ("d", 4, *on, "v1")},
             {**dec("response_stored", "publication"), "sent_by": ("d", 3, *on, "v1")}]
    head = [{**dec("response_stored", "publication"), "sent_by": ("h", 0, "HEAD", *on[1:], "v1")}, *other]
    rewritten = [{**dec("response_stored", "publication"), "sent_by": ("r", 0, "GET", on[1], "/legacy/", "v1")}]
    specific = [{**dec("capture_not_stored", "capture"), "sent_by": ("s", 0, *on, "v1")},
                {**dec("response_no_store", "admission"), "sent_by": ("s", 0, *on, "v1")},
                {**dec("response_private", "admission"), "sent_by": ("t", 1, *on, "v1")}]
    range_fill = [{**dec("range_bypass", "bypass"), "sent_by": ("g", 0, *on, "v1")},
                  {**dec("response_no_store", "admission"), "sent_by": ("g", 0, *on, "v1")},
                  {**dec("range_bypass", "bypass"), "sent_by": ("g2", 1, *on, "v1")}]
    sie = [{**dec("stale_if_error", "validation"), "sent_by": ("e", 1, *on, "v1")},
           {**dec("response_stored", "publication"), "sent_by": ("e-0", 0, *on, "v1")}]
    request_cases = (
            ("a", "GET", on[1], "/api/", other, "v1", ("cache.reuse_observed", "likely"), "fresh_hit"),
            ("never-sent", "GET", on[1], "/api/", other, "v1", ("cache.no_evidence", "unknown"), None),
            (None, "GET", on[1], "/api/", other, "v1", ("cache.bypass_observed", "likely"), "cookie_bypass"),
            ("c", "GET", on[1], "/api/", other, "v1", ("cache.reuse_observed", "likely"), "stale_reuse"),
            ("d", "GET", on[1], "/api/", other, "v1", ("evidence.ambiguous", "unknown"), None),
            ("a", "HEAD", on[1], "/api/", other, "v1", ("evidence.ambiguous", "unknown"), None),
            ("a", "GET", "127.0.0.1:18086", "/api/", other, "v1", ("evidence.ambiguous", "unknown"), None),
            # Without an ID, decisions for another method or listener are context.
            (None, "HEAD", on[1], "/api/", other, "v1", ("cache.no_evidence", "unknown"), None),
            (None, "GET", "127.0.0.1:18086", "/api/", other, "v1", ("cache.no_evidence", "unknown"), None),
            (None, "GET", on[1], "/api/", head, "v1", ("cache.bypass_observed", "likely"), "cookie_bypass"),
            # A rewrite: the decision belongs to the client path, not the cache path.
            ("r", "GET", on[1], "/legacy/", rewritten, "v1", ("cache.stored_observed", "likely"), "response_stored"),
            ("r", "GET", on[1], "/api/", rewritten, "v1", ("evidence.ambiguous", "unknown"), None),
            (None, "GET", on[1], "/api/", rewritten, "v1", ("cache.no_evidence", "unknown"), None),
            # The specific cause outranks the summary decision of the same send.
            ("s", "GET", on[1], "/api/", specific, "v1", ("cache.not_stored_observed", "likely"), "response_no_store"),
            # A post-fill range fallback reports the fill's outcome.
            ("g", "GET", on[1], "/api/", range_fill, "v1", ("cache.not_stored_observed", "likely"), "response_no_store"),
            ("g2", "GET", on[1], "/api/", range_fill, "v1", ("cache.bypass_observed", "likely"), "range_bypass"),
            ("t", "GET", on[1], "/api/", specific, "v1", ("cache.not_stored_observed", "likely"), "response_private"),
            # Stale-if-error eligibility is not reuse.
            ("e", "GET", on[1], "/api/", sie, "v1", ("cache.no_evidence", "unknown"), None),
            # A send dispatched under an earlier serving version is stale.
            ("a", "GET", on[1], "/api/", other, "v2", ("evidence.stale_generation", "unknown"), "fresh_hit"))
    for request_id, method, listen, path, decisions, version, want, deciding in request_cases:
        case = {"policy": CACHE_POLICY_ON, "decisions": decisions, "request_id": request_id, "method": method,
                "listen": listen, "path": path, "serving_version": version}
        got = classify_cache(case)
        if got != want or case.get("deciding") != deciding:
            failures.append(f"classify_cache request {request_id} {method} on {listen} {path} under {version}: "
                            f"got {got} deciding {case.get('deciding')}, want {want} deciding {deciding}")
    cache_text = (FIXTURE / CACHE_CONFIG).read_text()
    if file_cache_policy(cache_text, {"match": "/api/"}, "GET") != {**CACHE_POLICY_ON, "cookie_bypass": True}:
        failures.append(f"file_cache_policy /api/: {file_cache_policy(cache_text, {'match': '/api/'}, 'GET')}")
    if file_cache_policy(cache_text, {"match": "/"}, "GET")["route"]:
        failures.append("file_cache_policy: the portal location is not cached")
    env_text = cache_text.replace('listen = "127.0.0.1:18081"', 'listen = "${env:FIXTURE_CACHE_LISTEN}"')
    if not file_cache_policy(env_text, {"match": "/api/"}, "GET", env={"FIXTURE_CACHE_LISTEN": "127.0.0.1:18081"})["route"]:
        failures.append("file_cache_policy: an env-backed listener resolves to its address")
    if failures:
        print("FAIL", *failures, sep="\n  ", file=sys.stderr)
        return 1
    total = len(SELF_TEST_CASES) + len(ATTEMPT_TARGET_CASES) + len(CACHE_SELF_TEST_CASES) + len(request_cases) + 10
    print(f"PASS self-test: {total} cases, next checks for {len(truth['scenarios'])} scenarios")
    return 0


def check(failures: list[str], scenario: str, label: str, got, want) -> None:
    if got != want:
        failures.append(f"{scenario}: {label}: got {got!r}, want {want!r}")


# Fields that legitimately differ between two diagnoses of the same evidence:
# when it ran, how long it took, and the fresh request ID in a suggested request.
VOLATILE = (("freshness", "observed_at"), ("provenance", "duration_ms"), ("next_check", "request"))


def comparable(finding: dict) -> dict:
    out = json.loads(json.dumps(finding))
    for section, key in VOLATILE:
        (out.get(section) or {}).pop(key, None)
    review = out.get("cache_purge_review")
    if review and "token" in review:
        review["token"] = isinstance(review["token"], str) and bool(review["token"])
    if out.get("scope", {}).get("question") == "upstream":
        # The checker can publish another probe between the API and CLI reads.
        for ev in out.get("evidence", []):
            if ev.get("member_health"):
                ev.pop("time", None)
        out["provenance"].pop("bytes_read", None)
    return out


def finding_summary(finding: dict) -> dict:
    evidence = finding.get("evidence", [])
    observed = [e for e in evidence if e.get("type") == "observed" and e.get("fact") in (None, "outcome")]
    responders = [e.get("responder") for e in evidence if e.get("fact") == "responder"]
    return {
        "code": finding.get("code"),
        "conclusion": finding.get("conclusion"),
        "intent": finding.get("simulation", {}).get("intent"),
        "attribution": finding.get("attribution"),
        "simulated": any(e.get("type") == "simulated" and e.get("selected") for e in finding.get("evidence", [])),
        "observed_status": observed[0].get("status") if observed else None,
        "upstream_reason": observed[0].get("upstream_reason") if observed else None,
        "attempts": [[a["attempt"].get("backend"), a["attempt"].get("outcome"), a["attempt"].get("status")]
                     for a in evidence if a.get("fact") == "attempt"],
        "responder": responders[0] if responders else None,
        "provider": finding.get("provenance", {}).get("provider"),
        **({"active": [e["member_health"]["active"] for e in evidence if e.get("member_health")]}
           if finding.get("scope", {}).get("question") == "upstream" else {}),
        **({"traffic": [e["traffic_decision"]["control"] for e in evidence if e.get("traffic_decision")]}
           if finding.get("scope", {}).get("question") == "traffic" else {}),
        **({"waf": [[e["waf_event"]["outcome"], e["waf_event"].get("historical", False)]
                    for e in evidence if e.get("waf_event")]} if finding.get("scope", {}).get("question") == "waf" else {}),
    }


def cache_finding_summary(finding: dict) -> dict:
    evidence = finding.get("evidence", [])
    policies = [e["cache_policy"] for e in evidence if e.get("cache_policy")]
    return {
        "code": finding.get("code"),
        "conclusion": finding.get("conclusion"),
        "question": finding.get("scope", {}).get("question"),
        "policy": policies[0] if len(policies) == 1 else None,
        "decisions": [[e["decision"]["reason"], e["decision"]["stage"]] for e in evidence if e.get("decision")],
        "for_request": [[e["decision"]["reason"], e["decision"]["stage"]] for e in evidence
                        if e.get("decision", {}).get("for_request")],
        "background": [[e["decision"]["reason"], e["decision"]["stage"]] for e in evidence
                       if e.get("decision", {}).get("background")],
        "provider": finding.get("provenance", {}).get("provider"),
        "summary": finding.get("summary", ""),
    }


def next_check_text(finding: dict) -> str:
    nc = finding.get("next_check", {})
    parts = [nc.get("confirm", "")]
    for c in nc.get("jul") or []:
        parts += [c.get("cli", ""), c.get("api", "")]
    return " ".join(parts)


def diagnose_product(lab: "Lab", failures: list[str], sid: str, body: dict, want: dict,
                     token: str | None = None) -> dict:
    """Diagnose through the API and the CLI as the reader; both must agree with the truth and each other."""
    before_status = lab.status()
    before_tail = len(lab.tail())
    t0 = time.monotonic()
    code, api = lab.diagnose_api(body, token=token)
    api_seconds = time.monotonic() - t0
    check(failures, sid, "product API status", code, 200)
    cli = lab.diagnose_cli(body, token=token)
    summary = (cache_finding_summary if body.get("question") == "cache" else finding_summary)(api)
    for key, value in want.items():
        check(failures, sid, f"product.{key}", summary.get(key), value)
    check(failures, sid, "product schema", api.get("schema"), "jul.diagnosis.v1")
    check(failures, sid, "A18 CLI equals API finding", comparable(cli), comparable(api))
    for problem in next_check_problems(next_check_text(api)):
        failures.append(f"{sid}: product next check: {problem}")
    after_status = lab.status()
    check(failures, sid, "A19 diagnosis leaves serving_version", after_status["serving_version"],
          before_status["serving_version"])
    check(failures, sid, "A19 diagnosis leaves boot_id", after_status["boot_id"], before_status["boot_id"])
    check(failures, sid, "A19 diagnosis sends no traffic", len(lab.tail()), before_tail)
    prov = api.get("provenance", {})
    return {**summary, "records_read": prov.get("records_read"), "bytes_read": prov.get("bytes_read"),
            "server_duration_ms": prov.get("duration_ms"), "api_seconds": round(api_seconds, 3),
            "cli_matches_api": comparable(cli) == comparable(api)}


def run_pool_scenarios(lab: "Lab", truth: dict, failures: list[str], evidence: dict) -> None:
    cases = truth["pool_scenarios"]
    body = {"question": "upstream", "pool": "apipool"}
    rows = evidence["pool_scenarios"]

    def capture(sid: str, extra: dict | None = None, token: str | None = None) -> None:
        rows.append({"id": sid, "product": diagnose_product(
            lab, failures, sid, {**body, **(extra or {})}, cases[sid], token=token)})

    def await_member_state(expected: str) -> None:
        deadline = time.monotonic() + STARTUP_DEADLINE
        while time.monotonic() < deadline:
            code, _, raw = http("GET", ADMIN + "/api/v1/upstreams/apipool", token=lab.reader_token)
            if code == 200 and [b.get("state") for b in json.loads(raw)["upstream"]["backends"]] == [expected]:
                return
            time.sleep(0.05)
        raise FixtureError(f"the independent upstream status did not converge to {expected}")

    old = lab.status()
    capture("U1-probes-disabled")
    capture("U2-request-evidence-denied", {**truth["request"], "request_id": "diag-pool-denied"},
            token=lab.status_token)

    def with_probes(text: str) -> str:
        return text.replace('"127.0.0.1:18084", ', "", 1).replace(
            "  [upstreams.resilience]",
            '  [upstreams.health_check]\n  enabled = true\n  path = "/api/"\n'
            '  interval = "1s"\n  timeout = "500ms"\n'
            '  healthy_threshold = 1\n  unhealthy_threshold = 1\n\n  [upstreams.resilience]', 1)

    lab.write_config(RETRY_CONFIG, edit=with_probes)
    lab.reload(old["serving_version"])
    capture("U3-superseded-generation", {"sent_under": {"serving_version": old["serving_version"],
                                                       "boot_id": old["boot_id"]}})
    # Witness a real health transition, independent of the Diagnose reader.
    lab.stop_upstream(18083)
    await_member_state("health_unhealthy")
    capture("U4-no-eligible-member")
    lab.start_upstream(18083, "api")
    await_member_state("available")
    capture("U5-recovered")


def run_traffic_scenarios(lab: Lab, truth: dict, failures: list[str], evidence: dict) -> None:
    traffic = """
[quota_policies.diagnose]
mode = "enforce"
rate = 1
burst = 1
max_callers = 16
[quota_policies.diagnose.classes.public]
shared = { rate = 1, burst = 1 }
per_caller = { rate = 1, burst = 1 }

[admission_policies.diagnose]
max_callers = 16
[admission_policies.diagnose.classes.public]
attempts = { rate = 1, burst = 1 }
per_caller_attempts = { rate = 1, burst = 1 }
max_active = 4
max_active_per_caller = 2

[download_pacing]
enabled = true
rate_bytes_per_second = 1
burst_bytes = 65536

[upload_pacing]
enabled = true
rate_bytes_per_second = 1
burst_bytes = 65536
admission_timeout = "50ms"

"""
    routes = """
[[servers.locations]]
match = { type = "exact", path = "/diagnose-rate" }
return = 204
[servers.locations.rate_limit]
enabled = true
rate = 1
burst = 1

[[servers.locations]]
match = { type = "exact", path = "/diagnose-quota" }
quota_policy = "diagnose"
return = 204

[[servers.locations]]
match = { type = "exact", path = "/diagnose-admission" }
admission_policy = "diagnose"
return = 204
[servers.locations.rate_limit]
enabled = true
rate = 1
burst = 1

[[servers.locations]]
match = { type = "exact", path = "/diagnose-download" }
proxy_pass = "http://127.0.0.1:18085"
download_pacing_post = true

[[servers.locations]]
match = { type = "exact", path = "/diagnose-upload" }
proxy_pass = "http://127.0.0.1:18085"
upload_pacing_methods = ["POST"]
"""
    origin_route = """
[[servers.locations]]
match = { type = "exact", path = "/diagnose-origin-rate" }
proxy_pass = "http://127.0.0.1:18085"
"""
    if 18085 not in lab.upstreams:
        lab.start_slow_upstream(18085)
    def configure(text: str) -> str:
        return text.replace("\n[[servers]]\n", "\n" + traffic + "[[servers]]\n", 1) + routes + origin_route

    lab.write_config("fixed.toml", edit=configure)
    config = lab.run("check", "-config", str(lab.server_toml))
    if config.returncode:
        raise FixtureError(f"traffic fixture configuration rejected: {config.stderr.strip()}")
    lab.stop_server()
    lab.start_server()
    rows = evidence["traffic_scenarios"]

    def capture(sid: str, req: dict, request_id: str, token: str | None = None) -> None:
        body = {**req, "question": "traffic", "request_id": request_id}
        want = truth["traffic_scenarios"][sid]
        row = diagnose_product(lab, failures, sid, body, want, token)
        transcript = lab.diagnose_cli(body, token, text=True)
        check(failures, sid, "CLI text includes typed code", want["code"] in transcript, True)
        rows.append({"id": sid, "product": row, "cli_text": transcript})

    for sid, path in (("T1-rate", "/diagnose-rate"), ("T2-admission", "/diagnose-admission"),
                      ("T3-quota", "/diagnose-quota")):
        req = {**truth["request"], "path": path}
        check(failures, sid, "initial response", lab.send(req, f"{sid}-first")["status"], 204)
        check(failures, sid, "client observed refusal", lab.send(req, sid)["status"], 429)
        capture(sid, req, sid)
    req = {**truth["request"], "path": "/diagnose-origin-rate"}
    def post(path: str, request_id: str, data: bytes) -> int:
        request = urllib.request.Request(PROXY + path, data=data, method="POST",
                                         headers={"X-Request-ID": request_id})
        try:
            response = OPENER.open(request, timeout=10)
        except urllib.error.HTTPError as err:
            response = err
        with response:
            response.read()
            return response.code

    upload = {**req, "method": "POST", "path": "/diagnose-upload"}
    check(failures, "T7-upload", "burst consumed", post(upload["path"], "T7-fill", b"x" * 65536), 204)
    check(failures, "T7-upload", "client observed refusal", post(upload["path"], "T7-upload", b"x" * 1024), 429)
    capture("T7-upload", upload, "T7-upload")
    download = {**req, "method": "POST", "path": "/diagnose-download"}
    status, _, data = http("GET", PROXY + download["path"])
    check(failures, "T8-download", "burst consumed", (status, len(data)), (200, 65536))
    check(failures, "T8-download", "client observed refusal", post(download["path"], "T8-download", b""), 429)
    capture("T8-download", download, "T8-download")

    lab.write_config("fixed.toml", edit=lambda text: configure(text).replace("return = 204", "return = 200", 1))
    lab.reload(lab.status()["serving_version"])
    capture("T9-stale", {**truth["request"], "path": "/diagnose-rate"}, "T1-rate")
    check(failures, "T4-origin", "same origin status", lab.send(req, "T4-origin")["status"], 429)
    capture("T4-origin", req, "T4-origin")
    capture("T5-denied", req, "T4-origin", lab.status_token)
    capture("T6-missing", req, "T6-missing")


def run_waf_scenarios(lab: Lab, truth: dict, failures: list[str], evidence: dict) -> None:
    cases = truth["waf_scenarios"]
    missing = "wev_00000000000000000000000000000000"

    def capture(sid: str, selector: dict, token: str | None = None) -> None:
        body = {"question": "waf", **selector}
        want = cases[sid]
        row = diagnose_product(lab, failures, sid, body, want, token)
        transcript = lab.diagnose_cli(body, token, text=True)
        check(failures, sid, "CLI text includes typed code", want["code"] in transcript, True)
        evidence["waf_scenarios"].append({"id": sid, "product": row, "cli_text": transcript})

    caps, _, raw = http("GET", ADMIN + "/api/v1/capabilities", token=lab.reader_token)
    if caps != 200:
        raise FixtureError(f"capabilities returned {caps}")
    if not json.loads(raw)["build"]["waf"]:
        capture("W1-not-compiled", {"event_id": missing})
        return
    capture("W2-disabled", {"event_id": missing})

    def publish(mode: str) -> None:
        policy = f"""
[global.inspection]
max_buffered_bytes = "512m"
[waf]
enabled = true
mode = "{mode}"
inline_rules = '''
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq diagnose" "id:100001,phase:1,deny,status:403,log"
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq response" "id:100002,phase:3,deny,status:403,log"
'''

"""
        override = """
[[servers.locations]]
match = { type = "exact", path = "/diagnose-waf-override" }
proxy_pass = "http://127.0.0.1:18083"
[servers.locations.waf]
enabled = true
mode = "block"
inline_rules = '''
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq diagnose" "id:100003,phase:1,deny,status:403,log"
'''
"""
        lab.write_config("fixed.toml", edit=lambda text: text.replace("\n[[servers]]\n", "\n" + policy + "[[servers]]\n", 1) + override)
        config = lab.run("check", "-config", str(lab.server_toml))
        if config.returncode:
            raise FixtureError(f"WAF fixture configuration rejected: {config.stderr.strip()}")
        lab.reload(lab.status()["serving_version"])

    def send(request_id: str, marker: str, status: int, path: str = "/api/") -> str:
        code, hdr, _ = http("GET", PROXY + path, headers={"X-Request-ID": request_id, "X-Fixture-Marker": marker})
        check(failures, request_id, "client status", code, status)
        issued = next((v for k, v in hdr.items() if k.lower() == "x-jul-waf-event"), "")
        deadline = time.monotonic() + STARTUP_DEADLINE
        while time.monotonic() < deadline:
            code, _, raw = http("GET", ADMIN + "/api/v1/waf/events?request_id=" + request_id, token=lab.reader_token)
            if code == 200:
                events = json.loads(raw).get("events", [])
                if len(events) == 1:
                    event_id = events[0]["event_id"]
                    if status == 403:
                        check(failures, request_id, "issued support ID equals retained event", issued, event_id)
                    return event_id
            time.sleep(0.05)
        raise FixtureError(f"{request_id}: independent WAF event not retained")

    publish("detect")
    observed = send("W3-detect", "diagnose", 200)
    capture("W3-detect", {"event_id": observed})
    publish("block")
    capture("W4-stale", {"event_id": observed})
    request = send("W5-request", "diagnose", 403)
    capture("W5-request", {"event_id": request})
    capture("W6-response", {"event_id": send("W6-response", "response", 403)})
    capture("W7-hint", {"request_id": "W5-request"})
    capture("W8-missing", {"event_id": missing})
    capture("W9-denied", {"event_id": request}, lab.status_token)
    for _ in range(256):
        code, _, _ = http("GET", PROXY + "/api/", headers={"X-Fixture-Marker": "diagnose"})
        if code != 403:
            raise FixtureError(f"WAF ring filler returned {code}")
    sid = "W10-override-full-ring"
    event_id = send(sid, "diagnose", 403, "/diagnose-waf-override")
    code, _, raw = http("GET", ADMIN + "/api/v1/waf/events?event_id=" + event_id, token=lab.reader_token)
    native = json.loads(raw)
    check(failures, sid, "native ring at capacity", (code, native.get("stats", {}).get("retained_events")), (200, 256))
    check(failures, sid, "native override route", [e.get("route", {}).get("scope") for e in native.get("events", [])], ["override"])
    capture(sid, {"event_id": event_id})


def run_cache_scenarios(lab: "Lab", truth: dict, failures: list[str], evidence: dict) -> None:
    """#804: why did the cache bypass, store or reuse this request?

    Each scenario sends its traffic, then classifies the native decisions
    (POST /api/v1/cache/inspect) and the file's cache switches with
    classify_cache, and diagnoses through the API and the CLI.
    """
    # Enabling the cache is restart-scoped; decision_samples reloads.
    lab.write_config(CACHE_CONFIG)
    lab.stop_server()
    lab.start_server()
    evidence["cache_scenarios"] = []
    # The lab sends one request at a time, so a decision first seen after a
    # send was made by that request (or the refresh it triggered). This is
    # independent of the product's own correlation, which inspection does not
    # disclose. A response the client got from the cache (X-Cache HIT or
    # STALE) was not stored by that request, so a publication after it is the
    # background refresh's.
    sent_by: dict[tuple, tuple] = {}
    refresh: set[tuple] = set()
    sends = 0

    def decision_key(d: dict) -> tuple:
        return d["reason"], d["stage"], d["observed_at"], d.get("has_query", False)

    def attribute(cached: dict, request_id: str, x_cache: str | None, client: dict, version: str) -> None:
        nonlocal sends
        sends += 1
        from_cache = x_cache in ("HIT", "STALE")
        deadline = time.monotonic() + 2
        while True:
            fresh = [d for d in lab.cache_decisions(cached) if decision_key(d) not in sent_by]
            # Publication is recorded once the captured body is stored, and a
            # stale response's refresh publishes after it; wait for them so
            # they are not attributed to the next request.
            waited = (any(d["stage"] == "publication" for d in fresh) if x_cache == "STALE"
                      else any(cache_decision_outcome(d) for d in fresh))
            if waited or time.monotonic() > deadline:
                break
            time.sleep(0.05)
        time.sleep(0.1)
        for d in lab.cache_decisions(cached):
            k = decision_key(d)
            if k not in sent_by:
                sent_by[k] = (request_id, sends, client["method"], PROXY_LISTEN, client["path"], version)
                if from_cache and d["stage"] == "publication":
                    refresh.add(k)

    def edited(text: str, sid: str, edits: list) -> str:
        # One [old, new] pair or a list of them.
        for old, new in edits if isinstance(edits[0], list) else [edits]:
            if old not in text:
                raise FixtureError(f"{sid}: edit anchor {old!r} not found")
            text = text.replace(old, new, 1)
        return text

    def during(sid: str, action: dict) -> None:
        """What the lab does while the last request is in flight: a purge or a reload."""
        time.sleep(action["after"])
        if action.get("purge"):
            res = subprocess.run([lab.jul, "cache", "purge", "--json", "--endpoint", ADMIN, "--token-file", "-",
                                  "--url", PROXY + action["purge"]], input=lab.admin_token, capture_output=True,
                                 text=True, timeout=30, env=lab_env(lab.env))
            if res.returncode != 0:
                raise FixtureError(f"{sid}: jul cache purge failed ({res.returncode}): {res.stdout[-300:]}")
        if action.get("edit"):
            before = lab.status()["serving_version"]
            lab.server_toml.write_text(edited(lab.server_toml.read_text(), sid, action["edit"]))
            lab.reload(before)

    for row in truth["cache_scenarios"]:
        sid = row["id"]
        t0 = time.monotonic()
        if row.get("edit"):
            lab.write_config(CACHE_CONFIG, edit=lambda text, row=row: edited(text, row["id"], row["edit"]))
            if row.get("restart"):
                # Adding or removing a listener is restart-scoped.
                lab.stop_server()
                lab.start_server()
            else:
                lab.reload(lab.status()["serving_version"])
        req = {**truth["request"], **row.get("request", {})}
        # A rewriting location stores under another path than the client sent.
        cached = {**req, "path": row.get("cache_path", req["path"])}
        # What the operator diagnoses can differ from what the lab sent
        # (another method, path, or the same ID on another listener).
        asked = {**req, **row.get("diagnose_as", {})}
        asked.pop("wire_path", None)
        listen = asked.pop("listen", PROXY_LISTEN)
        x_cache, statuses = [], []
        for i, headers in enumerate(row.get("send", [])):
            if i and row.get("pause"):
                time.sleep(row["pause"])
            last = i == len(row["send"]) - 1
            rid = row["request_id"] if last or row.get("same_id") else f"{row['request_id']}-{i}"
            version = lab.status()["serving_version"]
            side, errors = None, []
            if last and row.get("during_last"):
                side = threading.Thread(target=lambda: errors.append(capture(during, sid, row["during_last"])))
                side.start()
            sent = lab.send(req, rid, headers)
            if side is not None:
                side.join()
                if errors and errors[0]:
                    raise errors[0]
            x_cache.append(sent.get("x_cache"))
            statuses.append(sent["status"])
            if tomllib.loads(lab.server_toml.read_text()).get("cache", {}).get("decision_samples"):
                attribute(cached, rid, sent.get("x_cache"), req, version)
        if "x_cache" in row:
            check(failures, sid, "client X-Cache", x_cache, row["x_cache"])
        if "status" in row:
            check(failures, sid, "client status", statuses, row["status"])
        diagnosed = None if row.get("no_request_id") else row.get("diagnose", row["request_id"])
        code, sim = lab.route_test(asked)
        serving_sim = simulated(sim)
        denied = row.get("caller") == "reader"
        policy = file_cache_policy(lab.server_toml.read_text(), serving_sim, asked["method"], listen, lab.env)
        decisions = None if denied else [{**d, "sent_by": sent_by.get(decision_key(d)),
                                          "refresh": decision_key(d) in refresh} for d in lab.cache_decisions(cached)]
        case = {"policy": policy, "decisions": decisions, "denied": denied, "request_id": diagnosed,
                "method": asked["method"], "listen": listen, "path": asked["path"],
                "serving_version": lab.status()["serving_version"]}
        finding, conclusion = classify_cache(case)
        check(failures, sid, "oracle finding", [finding, conclusion], row["expected"])
        own = []
        if decisions is not None:
            own = [d for d in decisions if diagnosed and d["sent_by"] and d["sent_by"][0] == diagnosed
                   and tuple(d["sent_by"][2:5]) == (asked["method"], listen, asked["path"])]
            check(failures, sid, "oracle decisions made for the request",
                  [[d["reason"], d["stage"]] for d in own[:8]], row["product"]["for_request"])
            check(failures, sid, "oracle background refresh decisions",
                  [[d["reason"], d["stage"]] for d in decisions[:8] if d["refresh"]], row["product"]["background"])
        body = {**asked, "question": "cache", **({"request_id": diagnosed} if diagnosed else {}),
                **({"listen": listen} if "listen" in row.get("diagnose_as", {}) else {})}
        product = diagnose_product(lab, failures, sid, body, row["product"],
                                   token=lab.reader_token if denied else lab.cache_token)
        check(failures, sid, "product agrees with the oracle", [product["code"], product["conclusion"]],
              [finding, conclusion])
        if case.get("deciding"):
            # The product names the decision the oracle found deciding.
            check(failures, sid, "product names the deciding decision",
                  f"({case['deciding']}" in product["summary"] or f" {case['deciding']} (" in product["summary"], True)
        evidence["cache_scenarios"].append({
            "id": sid, "diagnosed_request_id": diagnosed,
            "oracle": {"finding": finding, "conclusion": conclusion, "policy": policy,
                       "deciding": case.get("deciding"),
                       "decisions": None if decisions is None else
                       [[d["reason"], d["stage"], d in own, d["refresh"]] for d in decisions]},
            "product": product, "seconds": round(time.monotonic() - t0, 3),
        })


def run_cache_purge_review(lab: "Lab", failures: list[str], evidence: dict) -> None:
    sid = "exact-cache-purge-review"
    lab.write_config(CACHE_CONFIG)
    lab.stop_server()
    lab.start_server()
    request = {"method": "GET", "path": "/api/review", "host": PROXY_LISTEN}
    control = {**request, "path": "/api/"}
    lab.send(request, sid + "-seed")
    lab.send(control, sid + "-control")
    time.sleep(2.1)
    lab.send(request, sid, {"Authorization": "Bearer fixture-only"})
    body = {**request, "question": "cache", "request_id": sid}
    selector = {"kind": "exact_url", "url": PROXY + request["path"], "route_id": "cache-review"}
    req_code, finding = lab.diagnose_api(body, token=lab.admin_token)
    check(failures, sid, "diagnosis status", req_code, 200)
    check(failures, sid, "origin response not stored", finding.get("code"), "cache.not_stored_observed")
    check(failures, sid, "cached response refused independently",
          "refused to reuse an existing representation (auth_reuse_restricted)" in finding.get("summary", ""), True)
    review = finding.get("cache_purge_review") or {}
    check(failures, sid, "review selector", review.get("selector"), selector)
    diagnosis_token = review.get("token")
    if not isinstance(diagnosis_token, str) or not diagnosis_token:
        raise FixtureError(f"{sid}: diagnosis did not issue a purge review token")
    check(failures, sid, "CLI equals API", comparable(lab.diagnose_cli(body, token=lab.admin_token)),
          comparable(finding))
    for scope, token in ((body, lab.cache_token),
                         ({**request, "question": "cache"}, lab.admin_token),
                         ({**body, "request_id": sid + "-absent"}, lab.admin_token)):
        _, unbound = lab.diagnose_api(scope, token=token)
        check(failures, sid, "no handoff without both exact evidence and purge grant",
              unbound.get("cache_purge_review"), None)

    preview_path = ADMIN + "/api/v1/cache/purge/preview"
    denied, _, _ = http("POST", preview_path, token=lab.cache_token, body={"selector": selector})
    check(failures, sid, "inspect grant does not grant preview", denied, 403)
    cli = subprocess.run([lab.jul, "cache", "purge", "--preview", "--include-samples", "--json",
                          "--endpoint", ADMIN, "--token-file", "-", "--url", selector["url"],
                          "--route-id", selector["route_id"], "--diagnosis-token", diagnosis_token],
                         input=lab.admin_token,
                         text=True, capture_output=True, timeout=30, env=lab_env(lab.env))
    if cli.returncode != 0:
        raise FixtureError(f"{sid}: native CLI preview failed with exit {cli.returncode}")
    preview = json.loads(cli.stdout)
    check(failures, sid, "preview is narrow", preview["broad_scope"], False)
    check(failures, sid, "one resource", preview["matched_resources"], 1)
    status, headers, raw = http("POST", ADMIN + "/api/v1/cache/inspect", token=lab.cache_token,
                                body={"selector": selector})
    require_status("POST cache inspect", status, headers, raw)
    resources = json.loads(raw)["inspection"]["resources"]
    check(failures, sid, "stale object", [s["freshness_state"] for s in resources], ["stale"])
    purge = ADMIN + "/api/v1/cache/purge"
    approval = {"selector": selector, "preview_token": preview["preview_token"]}
    status, _, raw = http("POST", purge, token=lab.admin_token, body={
        **approval, "selector": {**selector, "url": PROXY + control["path"]}},
        headers={"Idempotency-Key": sid + "-changed"})
    check(failures, sid, "token rejects a changed selector",
          [status, json.loads(raw).get("error", {}).get("code")], [409, "stale_evidence"])
    status, headers, raw = http("POST", purge, token=lab.admin_token, body=approval,
                                headers={"Idempotency-Key": sid})
    require_status("POST cache purge", status, headers, raw)
    receipt = json.loads(raw)
    check(failures, sid, "terminal receipt", [receipt["terminal"], receipt["state"]], [True, "succeeded"])
    status, headers, raw = http("POST", purge, token=lab.admin_token, body=approval,
                                headers={"Idempotency-Key": sid})
    require_status("POST cache purge retry", status, headers, raw)
    check(failures, sid, "same approval returns the original operation",
          json.loads(raw)["operation_id"], receipt["operation_id"])
    check(failures, sid, "affected URL refills", lab.send(request, sid + "-refill").get("x_cache"), "MISS")
    check(failures, sid, "refill is eligible", lab.send(request, sid + "-hit").get("x_cache"), "HIT")
    check(failures, sid, "unaffected control", lab.send(control, sid + "-control-hit").get("x_cache"), "HIT")
    previous = lab.status()["serving_version"]
    lab.write_config(CACHE_CONFIG, edit=lambda config: config.replace(
        'route_id = "cache-review"', 'route_id = "cache-review-replaced"', 1))
    lab.reload(previous)
    _, superseded = lab.diagnose_api({**body, "sent_under": {"serving_version": previous}}, token=lab.admin_token)
    check(failures, sid, "superseded request does not hand off",
          [superseded.get("code"), superseded.get("cache_purge_review")], ["evidence.stale_generation", None])
    stale_status, _, _ = http("POST", preview_path, token=lab.admin_token, body={"selector": selector})
    check(failures, sid, "removed route refuses the old selector", stale_status, 400)
    evidence["cache_purge_review"] = {"finding": finding.get("code"), "selector": selector,
                                      "matched_resources": preview["matched_resources"],
                                      "receipt": receipt["state"]}


def capture(fn, *args) -> BaseException | None:
    """Run ``fn`` and return the exception it raised, for a helper thread."""
    try:
        fn(*args)
    except BaseException as err:  # noqa: BLE001 (re-raised by the caller)
        return err
    return None


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--jul", help="Jul binary to exercise (Lean or Full)")
    parser.add_argument("--evidence", help="write sanitized JSON evidence here")
    parser.add_argument("--keep", action="store_true", help="keep the disposable lab directory")
    parser.add_argument("--self-test", action="store_true",
                        help="check the reference classifier against counterexamples; starts nothing")
    parser.add_argument("--slow-upstream", type=int, help=argparse.SUPPRESS)
    args = parser.parse_args()
    if args.slow_upstream:
        return serve_slow_upstream(args.slow_upstream)
    if args.self_test:
        return self_test()
    if not args.jul:
        parser.error("--jul is required unless --self-test is given")

    busy = [port for port in PORTS if not port_free(port)]
    if busy:
        print(f"stop: ports {busy} are in use; do not reuse another process as fixture evidence", file=sys.stderr)
        return 2

    truth = json.loads((DIAGNOSE / "ground-truth.json").read_text())
    req = truth["request"]
    old_umask = os.umask(0o077)
    lab_dir = Path(tempfile.mkdtemp(prefix="jul-792."))
    lab = Lab(os.path.abspath(args.jul), lab_dir)
    failures: list[str] = []
    evidence: dict = {"schema": "jul.askjul.diagnose-native-evidence.v5", "kind": "native_tools_only",
                      "provider": "none", "scenarios": [], "permissions": {}, "native_regression": {},
                      "pool_scenarios": [], "traffic_scenarios": [], "waf_scenarios": []}
    started = time.monotonic()
    try:
        version = lab.run("version")
        evidence["jul_version"] = version.stdout.strip().splitlines()[0] if version.stdout else ""
        for source in ("jul.toml", "fixed.toml", RETRY_CONFIG, CACHE_CONFIG):
            lab.write_config(source)
            res = lab.run("check", "-config", str(lab.server_toml))
            evidence["native_regression"][f"check_{source}"] = res.returncode
            check(failures, "setup", f"jul check {source}", res.returncode, 0)
        if lab.run("version-key", "init", "-file", str(lab.key)).returncode != 0:
            raise FixtureError("version-key init failed")
        lab.write_config("jul.toml")
        lab.start_upstream(18082, "portal")
        lab.start_upstream(18083, "api")
        lab.start_server()

        def record(sid: str, obs: dict, status: dict, sim_result: dict, t0: float, *,
                   disk_result: dict | None = None, boot_changed: bool = False, generation_changed: bool = False,
                   sent_under: dict | None = None, request_id: str | None = None) -> None:
            truth_row = next(s for s in truth["scenarios"] if s["id"] == sid)
            intended = truth_row.get("intended_target", truth["intended_target"])
            body = {**truth_row.get("request", req), "request_id": request_id or truth_row["request_id"],
                    "intended_target": intended}
            if sent_under is not None:
                body["sent_under"] = {k: sent_under[k] for k in ("serving_version", "boot_id")}
            product = diagnose_product(lab, failures, sid, body, truth_row["product"])
            serving_sim = simulated(sim_result)
            disk_sim = simulated(disk_result) if disk_result is not None else None
            if "simulated" in truth_row:
                check(failures, sid, "simulated (serving)", serving_sim, truth_row["simulated"])
            if "disk_simulated" in truth_row:
                check(failures, sid, "simulated (disk)", disk_sim, truth_row["disk_simulated"])
            if truth_row["observed"] is None:
                check(failures, sid, "observed", obs["observed"], None)
            else:
                for key, want in truth_row["observed"].items():
                    check(failures, sid, f"observed.{key}", (obs["observed"] or {}).get(key), want)
            if "response" in truth_row:
                check(failures, sid, "response", obs["response"], truth_row["response"])
            intent = simulation_intent(serving_sim, intended)
            check(failures, sid, "simulation_intent", intent, truth_row.get("simulation_intent"))
            findings = {}
            for profile in SOURCE_PROFILES:
                finding, kind = classify({"simulated": serving_sim, "disk_simulated": disk_sim,
                                          "observations": observations_for(obs, profile),
                                          "intended_target": intended, "boot_changed": boot_changed,
                                          "generation_changed": generation_changed})
                findings[profile] = {"finding": finding, "evidence": kind}
                want = truth_row["expected"][profile]
                check(failures, sid, f"{profile} finding", finding, want["finding"])
                check(failures, sid, f"{profile} evidence", kind, want["evidence"])
            evidence["scenarios"].append({
                "id": sid, "findings": findings, "simulation_intent": intent,
                "observed": obs["observed"], "response": obs["response"],
                "file_record": {k: obs["file"].get(k) for k in ("status", "upstream_reason", "request_id")} if obs["file"] else None,
                "simulated": serving_sim, "disk_simulated": disk_sim, "base_version": sim_result.get("base_version"),
                "serving_version_suffix": status["serving_version"][-12:], "boot_id": status["boot_id"],
                "config_state": status.get("config_state"), "boot_changed": boot_changed,
                "generation_changed": generation_changed,
                "attempts": (obs["tail"] or {}).get("attempts") if not (obs["tail"] or {}).get("ambiguous") else None,
                "responder": (obs["tail"] or {}).get("responder"),
                "product": product, "seconds": round(time.monotonic() - t0, 3),
            })

        # S1: the exact /api/ location shadows the API prefix.
        t0 = time.monotonic()
        pre1 = lab.status()
        obs = observe(lab, req, "diag-s1-wrong-route")
        code, sim = lab.route_test(req)
        status1 = lab.status()
        # Regression: a caller's token file or token must never reach the lab CLI.
        poisoned = {"JUL_TOKEN_FILE": str(lab.lab / "operator-token-must-not-be-read"), "JUL_TOKEN": "operator-token",
                    "JUL_ENDPOINT": "https://operator.invalid"}
        check(failures, "setup", "caller JUL_TOKEN_FILE/JUL_TOKEN/JUL_ENDPOINT ignored",
              lab.cli_status(poisoned).get("serving_version"), status1["serving_version"])
        record("S1-wrong-route", obs, status1, sim, t0, sent_under=pre1)

        # Product-only negative controls on the S1 generation (A11-A16).
        s1_body = {**req, "request_id": "diag-s1-wrong-route", "intended_target": truth["intended_target"]}
        controls = {}
        code, found = lab.diagnose_api({**s1_body, "target": {"serving_version": "ev1:not-serving"}})
        controls["target_mismatch"] = [code, found.get("code"), len(found.get("evidence") or [])]
        code, found = lab.diagnose_api(s1_body, token=lab.status_token)
        controls["status_only"] = [code, found.get("code"),
                                   any(e.get("type") == "observed" for e in found.get("evidence") or [])]
        controls["ask_only"] = [lab.diagnose_api(s1_body, token=lab.ask_token)[0]]
        controls["anonymous"] = [lab.diagnose_api(s1_body, token="")[0]]
        lab.send(req, "diag-dup")
        lab.send(req, "diag-dup")
        code, found = lab.diagnose_api({**s1_body, "request_id": "diag-dup"})
        controls["duplicate_request_id"] = [code, found.get("code")]
        code, found = lab.diagnose_api({**req, "intended_target": truth["intended_target"]})
        controls["no_request_id"] = [code, found.get("code"), bool(found.get("next_check", {}).get("request"))]
        evidence["product_controls"] = controls
        for key, want in truth["product_controls"].items():
            check(failures, "product controls", key, controls.get(key), want)

        # S4a: a valid simulation with no runtime observation for the reference.
        t0 = time.monotonic()
        obs = observe(lab, req, "diag-s4-never-sent", send=False)
        record("S4a-no-observation", obs, lab.status(), sim, t0)

        # S3: the file on disk is corrected but the process still serves the old generation.
        t0 = time.monotonic()
        lab.write_config("fixed.toml")
        obs = observe(lab, req, "diag-s3-divergence")
        code, sim_disk = lab.route_test(req)
        status3 = lab.status()
        # The S1 finding's recorded target, compared with a fresh status read.
        check(failures, "S3-file-active-divergence", "S1 target currency", target_currency(status1, lab.cli_status()), "current")
        # Native status cannot see a file-owned divergence; the finding must not rely on it.
        check(failures, "S3-file-active-divergence", "config_state", status3.get("config_state"), "file_owned_clean")
        check(failures, "S3-file-active-divergence", "route tester follows disk",
              sim_disk.get("base_version") != sim.get("base_version"), True)
        # The S1 simulation was taken while the disk matched serving, and serving
        # has not changed since, so it stands for the serving simulation (G1).
        record("S3-file-active-divergence", obs, status3, sim, t0, disk_result=sim_disk, sent_under=status1)

        # S3b: after the file-owned reload the observation agrees with the simulation.
        t0 = time.monotonic()
        new_version = lab.reload(status3["serving_version"])
        obs = observe(lab, req, "diag-s3b-after-reload", config="fixed.toml")
        code, sim = lab.route_test(req)
        status3b = lab.status()
        check(failures, "S3b-after-reload", "S3 target currency", target_currency(status3, lab.cli_status()), "superseded")
        record("S3b-after-reload", obs, status3b, sim, t0, sent_under=status3b)
        code, found = lab.diagnose_api({**req, "request_id": "diag-s3-divergence",
                                        "intended_target": truth["intended_target"],
                                        "sent_under": {k: status3[k] for k in ("serving_version", "boot_id")}})
        evidence["product_controls"]["sent_before_reload"] = [code, found.get("code")]
        check(failures, "product controls", "sent_before_reload", [code, found.get("code")],
              truth["product_controls_after_reload"]["sent_before_reload"])
        evidence["native_regression"]["reload_changed_serving_version"] = new_version != status3["serving_version"]

        # S2: the intended route is selected but its upstream refuses connections.
        t0 = time.monotonic()
        lab.stop_upstream(18083)
        obs = observe(lab, req, "diag-s2-upstream-error", config="fixed.toml")
        code, sim = lab.route_test(req)
        status2 = lab.status()
        record("S2-intended-route-upstream-error", obs, status2, sim, t0, sent_under=status2)

        # S4b: after a restart the process-local tail no longer holds the record.
        t0 = time.monotonic()
        lab.stop_server()
        lab.start_server()
        obs = observe(lab, req, "diag-s2-upstream-error", send=False, config="fixed.toml")
        status4 = lab.status()
        boot_changed = status4["boot_id"] != status2["boot_id"]
        check(failures, "S4b-stale-after-restart", "boot_id changed", boot_changed, True)
        check(failures, "S4b-stale-after-restart", "S2 target currency", target_currency(status2, lab.cli_status()), "superseded")
        file_only = obs["file"]
        truth_row = next(s for s in truth["scenarios"] if s["id"] == "S4b-stale-after-restart")
        check(failures, "S4b-stale-after-restart", "file record",
              {k: (file_only or {}).get(k) for k in ("status", "upstream_reason")}, truth_row["observed_in_file_only"])
        record("S4b-stale-after-restart", obs, status4, sim, t0, boot_changed=boot_changed, sent_under=status2)

        # Native evidence permissions are independent of any provider permission.
        perms = truth["permissions"]
        got = {
            "anonymous_logs_tail": http("GET", ADMIN + "/api/observability/logs?limit=1")[0],
            "reader_logs_tail": http("GET", ADMIN + "/api/observability/logs?limit=1", token=lab.reader_token)[0],
            "reader_status": http("GET", ADMIN + "/api/v1/status", token=lab.reader_token)[0],
            "reader_route_test": lab.route_test(req, token=lab.reader_token)[0],
            "admin_route_test": lab.route_test(req)[0],
        }
        evidence["permissions"] = got
        for key, want in perms.items():
            check(failures, "permissions", key, got.get(key), want)
        lab.start_upstream(18083, "api")
        evidence["native_regression"]["recovered_marker"] = lab.send(req, "diag-recovered")["marker"]
        check(failures, "native", "recovered marker", evidence["native_regression"]["recovered_marker"], "API-EXPECTED")

        # R1 (G3): the pool's first member never listens. Round robin starts
        # one of two requests on it; that request retries and the API answers.
        t0 = time.monotonic()
        lab.write_config(RETRY_CONFIG)
        lab.reload(lab.status()["serving_version"])
        lab.start_slow_upstream(18085)
        r1 = next(s for s in truth["scenarios"] if s["id"] == "R1-retry-first-fails")
        rreq = r1["request"]
        for i in range(512):
            if lab.send({**rreq, "path": "/"}, f"diag-tail-fill-{i}")["status"] != 200:
                raise FixtureError("retry tail filler did not reach its origin")
        check(failures, "U6-retry-and-responder", "native tail at capacity", len(lab.tail(512)), 512)
        responses = {rid: lab.send(rreq, rid) for rid in r1["request_ids"]}
        retried = [rid for rid in responses if len((lab.tail_record(rid) or {}).get("attempts") or []) == 2]
        check(failures, "R1-retry-first-fails", "a request started on the dead member and retried", bool(retried), True)
        if retried:
            obs = observe(lab, rreq, retried[0], send=False, config=RETRY_CONFIG, response=responses[retried[0]])
            code, sim = lab.route_test(rreq)
            record("R1-retry-first-fails", obs, lab.status(), sim, t0, request_id=retried[0])
            sid = "U6-retry-and-responder"
            product = diagnose_product(lab, failures, sid,
                                       {**rreq, "question": "upstream", "pool": "apipool", "request_id": retried[0]},
                                       truth["pool_scenarios"][sid])
            check(failures, sid, "two pool members and one indexed record", product["records_read"], 3)
            evidence["pool_scenarios"].append({"id": sid, "product": product})

        # R2 (G3): a request is in flight on the slow upstream when a reload lands.
        t0 = time.monotonic()
        r2 = next(s for s in truth["scenarios"] if s["id"] == "R2-request-crossing-reload")
        sreq = r2["request"]
        slow: dict = {}
        sender = threading.Thread(target=lambda: slow.update(lab.send(sreq, r2["request_id"])))
        sender.start()
        time.sleep(SLOW_DELAY / 4)
        # The reload drops the dead pool member and leaves /slow/ unchanged. A
        # reload that removed /slow/ would narrow the entry and retire the
        # stream instead (docs/known-limitations.md#long-lived-connections).
        lab.write_config(RETRY_CONFIG, edit=lambda text: text.replace('"127.0.0.1:18084", ', "", 1))
        lab.reload(lab.status()["serving_version"])
        check(failures, "R2-request-crossing-reload", "reload landed while the request was in flight",
              sender.is_alive(), True)
        sender.join(timeout=SLOW_DELAY * 4)
        lab.send(sreq, "diag-r2-probe")
        before = (lab.tail_record(r2["request_id"]) or {}).get("generation")
        after = (lab.tail_record("diag-r2-probe") or {}).get("generation")
        generation_changed = bool(before) and bool(after) and before != after
        check(failures, "R2-request-crossing-reload", "record generation precedes the probe's", generation_changed, True)
        obs = observe(lab, sreq, r2["request_id"], send=False, config=RETRY_CONFIG, response=slow or None)
        code, sim = lab.route_test(sreq)
        record("R2-request-crossing-reload", obs, lab.status(), sim, t0, generation_changed=generation_changed)

        run_pool_scenarios(lab, truth, failures, evidence)
        run_cache_scenarios(lab, truth, failures, evidence)
        run_cache_purge_review(lab, failures, evidence)
        run_traffic_scenarios(lab, truth, failures, evidence)
        run_waf_scenarios(lab, truth, failures, evidence)
    except (FixtureError, OSError, ValueError, KeyError, subprocess.SubprocessError) as err:
        failures.append(f"fatal: {type(err).__name__}: {err}")
    finally:
        try:
            lab.close()
        finally:
            os.umask(old_umask)
            if not args.keep:
                shutil.rmtree(lab_dir, ignore_errors=True)

    evidence["seconds"] = round(time.monotonic() - started, 3)
    evidence["failures"] = failures
    text = json.dumps(evidence, indent=2, sort_keys=True).replace(str(lab_dir), "$LAB")
    if any(secret in text for secret in (lab.admin_token, lab.reader_token, lab.status_token, lab.ask_token,
                                             lab.cache_token)):
        print("stop: refusing to write evidence containing a token", file=sys.stderr)
        return 1
    if args.evidence:
        Path(args.evidence).write_text(text + "\n")
    for row in evidence["scenarios"]:
        tail, marker = (row["findings"][p]["finding"] for p in SOURCE_PROFILES)
        print(f"{row['id']:34} tail={tail!s:30} tail+marker={marker!s:30} product={row['product']['code']}")
    for row in evidence.get("cache_scenarios", []):
        print(f"{row['id']:34} oracle={row['oracle']['finding']!s:30} product={row['product']['code']}")
    for group in ("pool_scenarios", "traffic_scenarios", "waf_scenarios"):
        for row in evidence[group]:
            print(f"{row['id']:34} product={row['product']['code']}")
    print(f"permissions {evidence['permissions']}")
    print(f"product controls {evidence.get('product_controls')}")
    if args.keep:
        print(f"lab kept at {lab_dir}")
    if failures:
        print("FAIL", *failures, sep="\n  ", file=sys.stderr)
        return 1
    print(f"PASS {len(evidence['scenarios'])} route, {len(evidence.get('cache_scenarios', []))} cache, "
          f"{len(evidence['pool_scenarios'])} upstream, {len(evidence['traffic_scenarios'])} traffic, "
          f"and {len(evidence['waf_scenarios'])} WAF scenarios in {evidence['seconds']}s")
    return 0


if __name__ == "__main__":
    sys.exit(main())
