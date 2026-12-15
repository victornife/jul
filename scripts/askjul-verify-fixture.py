#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
"""Rehearse #794/#814 verification exclusively on the disposable, provider-off fixture."""

import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import runpy
import secrets
import subprocess
import sys
import tempfile
import time
import tomllib
from datetime import datetime, timezone

FIXTURE = runpy.run_path(str(Path(__file__).with_name("askjul-diagnose-fixture.py")))
Lab = FIXTURE["Lab"]
FixtureError = FIXTURE["FixtureError"]
ADMIN, PROXY, PORTAL, API, POOL = (FIXTURE[k] for k in ("ADMIN", "PROXY", "PORTAL", "API", "POOL"))
REQUEST = {"method": "GET", "host": "127.0.0.1:18081", "path": "/api/"}
# Serving target -> (expected match type, body marker, actual responder). The
# pool's configured target is never its responder.
ROUTES = {
    PORTAL: ("exact", "PORTAL-FALLBACK", "127.0.0.1:18082"),
    API: ("prefix", "API-EXPECTED", "127.0.0.1:18083"),
    POOL: ("prefix", "API-EXPECTED", "127.0.0.1:18083"),
}
# P1 qualifies only with a retry: the new pool's round robin starts at the dead
# member, so one correlated request must fail there before 18083 responds.
ATTEMPTS = {
    POOL: (("127.0.0.1:18084", "upstream_connect_failed"), ("127.0.0.1:18083", "response")),
}
# The only pool P1 may add: fixture loopback members, no probes or discovery.
POOL_UPSTREAM = {"name": "apipool", "strategy": "round_robin",
                 "servers": ["127.0.0.1:18084", "127.0.0.1:18083"], "resilience": {"max_fails": 100}}
# Native Diagnose codes that end verification without an observed postcondition.
EVIDENCE_OUTCOMES = {
    "evidence.observation_unavailable": "unknown",
    "evidence.permission_denied": "denied",
    "evidence.stale_generation": "stale",
}
OP = {"op": "location_remove", "listen": REQUEST["host"], "server_names": [],
      "match_type": "exact", "path": REQUEST["path"]}
V1 = "/api/v1"
CONNECT_SECONDS, PROBE_SECONDS, PROBE_BYTES = 1, 2, 4096
RECEIPT = ("apply_id", "operation", "mode", "terminal", "outcome", "ok", "boot_id",
           "serving_version", "persisted_version", "restored")
ROLE_PERMISSIONS = {
    "review": ("status:read", "observability:read", "config:write", "config:raw", "config:read"),
    "apply": ("status:read", "config:apply"),
    "rollback": ("status:read", "history:rollback", "config:raw"),
}
NEXT_CHECK = {
    "pending": "Read jul status and the native apply receipt; do not send a verification request.",
    "changed": "Read jul status and Route Test; the serving target is not the intended one, so re-review first.",
    "stale": "Read jul status, then rerun Diagnose with a fresh request ID on the intended generation.",
    "unknown": "No request carries this ID; send one fixture request with a fresh ID, then rerun Diagnose.",
    "denied": "Use a credential with observability:read; the denied read proves nothing about serving.",
    "unavailable": "Wait for readiness and read jul status; facts collected before Jul became unreachable stay "
                   "recorded but verify nothing, and the request is not repeated.",
    "recovery_failed": "Leave the current state intact; review a fresh history diff or the source check failure.",
    "partial": "Open the native receipt or Diagnose and inspect the missing evidence before retrying.",
    "backend_failure": "Inspect the upstream attempt in jul diagnose; review recovery separately.",
    "probe_failed": "Check the loopback fixture and retry only with a fresh request ID.",
}


class RecoveryRefused(FixtureError):
    """A native check refused a restore before anything was stopped or written."""


# Admin read -> permission it needs (internal/admin/route_catalog*.go).
READ_PERMISSIONS = {
    "/api/v1/status": "status:read",
    "/api/v1/diagnose": "status:read",
    "/api/v1/routes/test": "config:write",
    "/api/observability/logs": "observability:read",
}


class NativeDenied(FixtureError):
    """A native read returned 401/403: the credential lost a permission, which proves nothing about serving."""

    def __init__(self, method, path, code):
        self.read = f"{method} {path.split('?')[0]}"
        self.http_status = code
        self.permission = READ_PERMISSIONS.get(path.split("?")[0], "the endpoint's documented permission")
        super().__init__(f"{self.read} returned HTTP {code}; {self.permission} is required")


def require(condition, message):
    if not condition:
        raise FixtureError(message)


def select(obj, *keys):
    return {key: obj[key] for key in keys if key in obj}


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def utc_now():
    return datetime.now(timezone.utc).isoformat()


def reference(label):
    return f"s1-{label}-{secrets.token_hex(8)}"


class S1Lab(Lab):
    def __init__(self, binary, directory, authority):
        super().__init__(binary, directory)
        self.authority = authority
        self.tokens = {role: secrets.token_hex(24) for role in ROLE_PERMISSIONS}
        self.env = {k: v for k, v in self.env.items() if not k.lower().endswith("_proxy")}
        self.env.update({f"S1_{role.upper()}_TOKEN": token for role, token in self.tokens.items()})

    def source(self, name):
        text = FIXTURE["build_config"](self.lab, name).replace(
            'config_authority = "file_owned"', f'config_authority = "{self.authority}"', 1)
        text = text.replace("[admin]\n", f'[admin]\nhistory_dir = "{self.lab}/history"\n', 1)
        roles = ""
        for role, permissions in ROLE_PERMISSIONS.items():
            roles += f"""
[[admin.rbac.roles]]
name = "s1_{role}"
permissions = {json.dumps(permissions)}

[[admin.rbac.principals]]
name = "s1-{role}"
role = "s1_{role}"
token = "${{env:S1_{role.upper()}_TOKEN}}"
"""
        return text.replace("\n[[servers]]\n", roles + "\n[[servers]]\n", 1)

    def token(self, role):
        return {"admin": self.admin_token, "reader": self.reader_token,
                "status": self.status_token, **self.tokens}[role]

    def api(self, method, path, *, role="admin", body=None, headers=None, expect=200):
        code, _, raw = FIXTURE["http"](method, ADMIN + path, token=self.token(role),
                                       body=body, headers=headers)
        out = json.loads(raw)
        expected = (expect,) if isinstance(expect, int) else expect
        if code in (401, 403) and code not in expected:
            raise NativeDenied(method, path, code)
        require(code in expected, f"{method} {path}: HTTP {code}, expected {expected}")
        return out

    def cli(self, command, *args, role="admin", plain=False, allowed=(0,)):
        res = subprocess.run(
            [self.jul, command, "--endpoint", ADMIN, "--token-file", "-", "--timeout", "5s",
             *([] if plain else ["--json"]), *args],
            input=self.token(role), env=self.env, capture_output=True, text=True, timeout=30)
        if plain:
            require(res.returncode == 0, f"jul {command} exited {res.returncode}")
            return res.stdout
        out = json.loads(res.stdout)
        if res.returncode not in allowed:
            receipt = out.get("apply_id")
            suffix = f"; reconcile with jul status --apply-id {receipt}" if receipt else ""
            error = out.get("error") or {}
            code = error.get("code") or out.get("outcome") or "unknown"
            raise FixtureError(f"jul {command} exited {res.returncode} ({code}){suffix}; do not repeat a write")
        require(out.get("ok"), f"jul {command} did not confirm success")
        return out

    def check_source(self, raw):
        """Run jul check on exactly these bytes in a private copy; nothing serving is touched."""
        staged = self.lab / "deploy-check.toml"
        staged.write_bytes(raw)
        if self.run("check", "-config", str(staged)).returncode != 0:
            raise RecoveryRefused("jul check refused the source before the stop; Jul and its source are unchanged")
        return staged

    def deploy_file(self, raw, while_stopped=None):
        """Check these exact bytes before the stop, so a refused source never interrupts serving."""
        self.check_source(raw)
        self.stop_server()
        if while_stopped:
            while_stopped()
        self.server_toml.write_bytes(raw)
        self.start_server()

    def identity(self, *, role="reader"):
        status = self.api("GET", V1 + "/status", role=role)
        current = select(status, "boot_id", "serving_version", "persisted_version",
                         "config_authority", "config_state", "ready")
        current["drift"] = status["drift"]["detected"]
        current["pending"] = status["pending_restart"]["pending"]
        current["staged_version"] = status["pending_restart"].get("staged_version")
        current["last_apply"] = select(status["last_apply"] or {}, "apply_id", "state", "outcome")
        return current

    def read_route(self):
        route = self.api("POST", V1 + "/routes/test", role="review", body=REQUEST)
        return {**select(route, "matched", "listen", "match", "match_type", "target"),
                **route["provenance"]}

    def tail(self):
        path = "/api/observability/logs?limit=" + str(FIXTURE["TAIL_LIMIT"])
        code, _, body = FIXTURE["http"]("GET", ADMIN + path, token=self.reader_token)
        if code in (401, 403):
            raise NativeDenied("GET", path, code)
        require(code == 200, f"log tail returned {code}")
        return json.loads(body)

    def find(self, target, request_id=None, intended=API, sent_under=None):
        body = {**REQUEST, "target": select(target, "serving_version", "boot_id"),
                "intended_target": intended}
        if request_id:
            body.update(request_id=request_id,
                        sent_under=select(sent_under, "serving_version", "boot_id") if sent_under else body["target"])
        code, api = self.diagnose_api(body)
        if code in (401, 403):
            raise NativeDenied("POST", V1 + "/diagnose", code)
        require(code == 200, f"Diagnose HTTP {code}")
        cli = self.diagnose_cli(body)
        require(FIXTURE["comparable"](cli) == FIXTURE["comparable"](api), "CLI/API Diagnose disagree")
        return api

    def history(self):
        return self.api("GET", V1 + "/config/history?limit=16")["entries"]

    def audit(self, operation):
        events = self.api("GET", f"/api/audit?limit=32&op={operation}&result=success")
        return [select(event, "id", "time", "operation", "result") for event in events
                if event["operation"] == operation and event["result"] == "success"]


def probe(request_id, work):
    # -q must be first: never read curlrc. No redirects, retries, or proxy.
    # curl >= 8.4 also enforces --max-filesize on unknown-length responses.
    body = work / "probe-body"
    started = utc_now()
    proc = subprocess.run(
        ["curl", "-q", "--silent", "--show-error", "--noproxy", "*", "--proto", "=http",
         "--connect-timeout", str(CONNECT_SECONDS), "--max-time", str(PROBE_SECONDS),
         "--max-filesize", str(PROBE_BYTES), "--header", "X-Request-ID: " + request_id,
         "--output", str(body), "--write-out", "%{http_code}\t%header{x-request-id}",
         "--url", PROXY + REQUEST["path"]],
        env=FIXTURE["lab_env"](os.environ), capture_output=True, text=True, timeout=PROBE_SECONDS + 1)
    status, _, echoed = proc.stdout.partition("\t")
    response = {"curl_exit": proc.returncode, "status": int(status) if status.isdecimal() else None,
                "echo_matches": echoed == request_id, "marker": None, "started": started,
                "finished": utc_now(), "vantage": "loopback_through_jul"}
    if proc.returncode == 0:
        lines = body.read_bytes().splitlines()
        markers = [m.decode("ascii") for m in lines if m in (b"PORTAL-FALLBACK", b"API-EXPECTED")]
        if len(markers) == 1:
            response["marker"] = markers[0]
    return response


def assess_observation(before, after, response, record, request_id, expected_marker, responder, end,
                       attempts=None):
    if before != after or not before.get("generation"):
        return "changed", "identity_changed"
    if response["curl_exit"]:
        return "probe_failed", "bounded_client_failed"
    if response["vantage"] != "loopback_through_jul" or not response["echo_matches"]:
        return "partial", "wrong_vantage_or_request_id"
    if not record:
        return "partial", "record_missing_or_evicted"
    if record.get("ambiguous"):
        return "partial", "duplicate_request_id"
    if record.get("generation") != before["generation"]:
        return "stale", "wrong_dispatch_generation"
    if not record.get("time"):
        return "partial", "dispatch_time_missing"
    timestamp = datetime.fromisoformat(record["time"])
    if not datetime.fromisoformat(response["started"]) <= timestamp <= datetime.fromisoformat(end):
        return "stale", "outside_observation_window"
    if (record.get("request_id"), record.get("method"), record.get("host"),
        record.get("path"), record.get("peer_ip", record.get("client_ip")), record.get("status")) != (
            request_id, REQUEST["method"], "127.0.0.1", REQUEST["path"], "127.0.0.1", response["status"]):
        return "partial", "dispatch_scope_or_status_conflict"
    if response["status"] != 200:
        if any(a.get("backend") == responder and a.get("outcome") != "response" for a in record.get("attempts", [])):
            return "backend_failure", "upstream_attempt_failed"
        return "partial", "unexpected_http_status"
    if response["marker"] != expected_marker:
        return "partial", "body_marker_conflict"
    if record.get("responder") != responder:
        return "partial", "missing_or_conflicting_responder"
    if attempts and tuple((a.get("backend"), a.get("outcome"))
                          for a in record.get("attempts") or []) != attempts:
        return "partial", "attempt_sequence_not_observed"
    return "verified", "all_observed_conditions_match"


def serve_candidate(route, status, native_base, authority, target, match_type):
    return (status["ready"] and status["config_authority"] == authority
            and not status["pending"] and not status["drift"]
            and route == {
                "matched": True, "listen": REQUEST["host"], "match": REQUEST["path"], "match_type": match_type,
                "target": target, "source": "saved_configuration" if authority == "managed" else "configuration_source",
                "config_authority": authority, "source_version": native_base, "serving_base_version": native_base,
            })


def serving_outcome(route, status, base, authority, target, receipt=None):
    """Classify the serving postcondition before any request; None means the intended target serves."""
    fields = ("boot_id", "serving_version", "persisted_version")
    if receipt and select(receipt, *fields) != select(status, *fields):
        return "changed"
    if status["pending"]:
        return "pending"
    if not serve_candidate(route, status, base, authority, target, ROUTES[target][0]):
        return "changed"
    return None


def evidence_outcome(finding):
    """Map a native finding to a verification outcome that observed nothing, if it is one."""
    return EVIDENCE_OUTCOMES.get(finding["code"])


def classify_finding(outcome, reason, finding, expected_code):
    """Combine the client-side assessment with the native finding; Diagnose can only lower it."""
    if outcome == "changed":
        return outcome, reason
    native = evidence_outcome(finding)
    if native:
        return native, finding["code"]
    if outcome in ("verified", "backend_failure") and (
        finding["code"] != expected_code or finding["attribution"] != "observed"
        or finding["freshness"]["state"] != "current"
    ):
        return "partial", "native_diagnosis_conflict"
    return outcome, reason


def read_identity(lab):
    try:
        return lab.identity(), None
    except (OSError, http.client.HTTPException):
        return None, "unavailable"


def halt(entry, label, outcome, reason, message, next_check=None):
    """End a stage with a typed outcome and next check; collected facts stay in the entry."""
    entry.update(outcome=outcome, reason=reason, next_check=next_check or NEXT_CHECK[outcome])
    raise FixtureError(f"{label}: {message}; {entry['next_check']}")


def observe(lab, evidence, label, base, expected_target, intended, expected_outcome="verified", receipt=None):
    """Observe one stage; every stop keeps collected facts, types the outcome and never resends."""
    entry = evidence[label] = {"expected_base": base, "target_instance": ADMIN, "request": REQUEST,
                               "intended_target": intended, "phase": "pre_request", "requests_sent": 0}
    try:
        return observe_stage(lab, entry, label, base, expected_target, intended, expected_outcome, receipt)
    except (NativeDenied, OSError, http.client.HTTPException, FixtureError, subprocess.SubprocessError,
            json.JSONDecodeError) as exc:
        if "outcome" in entry:
            raise
        stopped(lab, entry, label, exc)


def stopped(lab, entry, label, exc):
    """Type a stage stop from the native state now readable; nothing here sends a request."""
    denied, unreachable = (exc, None) if isinstance(exc, NativeDenied) else (None, None)
    if not denied:
        try:
            _, unreachable = read_identity(lab)
        except NativeDenied as lost:
            denied = lost
    if denied:
        entry["denied_read"] = {"read": denied.read, "http_status": denied.http_status,
                                "permission": denied.permission}
        fix = (f"Re-authenticate with a valid credential that has {denied.permission}, because the verification "
               "credential is no longer accepted" if denied.http_status == 401 else
               f"Restore {denied.permission} for the verification credential")
        after = ("then read jul status and rerun Diagnose for the recorded request ID; the denied read proves "
                 "nothing about serving, and the request is not repeated." if entry["requests_sent"] else
                 "then restart verification from jul status; there is no request ID to diagnose yet.")
        halt(entry, label, "denied", "native_read_denied",
             f"{denied.read} was denied (HTTP {denied.http_status}) during {entry['phase']}; "
             + ("no further request was sent" if entry["requests_sent"] else "no request was sent"),
             f"{fix}, {after}")
    if unreachable:
        halt(entry, label, unreachable, "jul_unreachable",
             f"Jul became unreachable during {entry['phase']}; no further request was sent")
    # Jul still answers, but a native read failed: the evidence is incomplete, not unavailable.
    halt(entry, label, "partial", "native_read_failed",
         f"a native read failed during {entry['phase']}; no further request was sent")


def observe_stage(lab, entry, label, base, expected_target, intended, expected_outcome, receipt):
    status = entry["status"] = lab.identity()
    route = entry["source_simulation"] = lab.read_route()
    match, marker, responder = ROUTES[expected_target]
    outcome = serving_outcome(route, status, base, lab.authority, expected_target, receipt)
    if outcome:
        halt(entry, label, outcome, "serving_not_confirmed", "intended source is not confirmed serving")
    pre = lab.find(status, intended=expected_target)
    target = entry["target"] = pre["target"]
    entry["serving_simulation"] = next((e["selected"] for e in pre["evidence"] if e.get("selected")), {})
    if not (select(target, "serving_version", "boot_id") == select(status, "serving_version", "boot_id")
            and target.get("generation") and pre["simulation"]["intent"] == "matches"):
        halt(entry, label, "changed", "serving_simulation_mismatch",
             "serving simulation does not confirm the intended route")
    if select(entry["serving_simulation"], "listen", "match", "match_type", "target") != \
            select(route, "listen", "match", "match_type", "target"):
        halt(entry, label, "changed", "simulation_source_mismatch", "serving simulation and source route disagree")
    latest = lab.identity()
    if latest != status:
        entry["identity_before_request"] = latest
        halt(entry, label, "changed", "identity_changed_before_request",
             "native identity changed before the request; no request was sent")
    request_id = entry["request_id"] = reference(label)
    entry["phase"], entry["requests_sent"] = "request", 1
    response = entry["response"] = probe(request_id, lab.lab)
    entry["phase"] = "evidence_read"
    # The response may finish before middleware emits the record. Only poll the
    # tail, never repeat the request, and keep the original dispatch fence.
    end = time.monotonic() + 1
    record = lab.tail_record(request_id)
    while record is None and time.monotonic() < end and response["curl_exit"] == 0:
        time.sleep(0.02)
        record = lab.tail_record(request_id)
    read_at = entry["tail_read_at"] = utc_now()
    entry["dispatch"] = select(record or {}, "ambiguous", "request_id", "time", "method", "host", "path",
                               "client_ip", "peer_ip", "status", "generation", "responder", "attempts", "upstream_reason")
    finding = lab.find(status, request_id, intended)
    entry["diagnosis"] = FIXTURE["finding_summary"](finding)
    entry["finding_reference"] = {"schema": finding["schema"], "code": finding["code"],
                                  "scope": finding["scope"], "target": finding["target"]}
    after = finding["target"] if lab.identity() == status and lab.read_route() == route else {}
    outcome, reason = assess_observation(target, after, response, record, request_id, marker,
                                         responder, read_at, ATTEMPTS.get(expected_target))
    expected_code = ("upstream.error_observed" if expected_outcome == "backend_failure" else
                     "route.selection_observed" if expected_target == intended else "route.unexpected_selection")
    outcome, reason = classify_finding(outcome, reason, finding, expected_code)
    # Observed facts and the reviewed intent stay separate; only the former can verify.
    entry["postcondition"] = {
        "target_identity": select(target, "boot_id", "serving_version", "generation"),
        "intended": {"target": intended, "source_version": base,
                     "route": select(route, "match", "match_type", "target"),
                     "required_attempts": [dict(zip(("backend", "outcome"), a))
                                           for a in ATTEMPTS.get(expected_target, ())]},
        "observed": {"status": response["status"], "marker": response["marker"],
                     "responder": (record or {}).get("responder"),
                     "attempts": [select(a, "backend", "outcome", "status")
                                  for a in (record or {}).get("attempts") or []]},
    }
    entry.update(outcome=outcome, reason=reason, phase="assessed")
    if outcome != "verified":
        entry["next_check"] = NEXT_CHECK[outcome]
    require(outcome == expected_outcome, f"{label}: {outcome}; {NEXT_CHECK.get(outcome, 'inspect native evidence')}")
    return finding


def assessment_diff(assessment):
    diff = assessment["diff"]
    return {**select(diff, "summary", "affected", "warnings", "additions", "removals", "modifications"),
            "lifecycle": assessment["lifecycle"],
            "sharing": {k: v for k, v in assessment["sharing"].items() if k != "postcondition"}}


def require_route_delta(diff, *, restoring=False):
    changed = diff.get("additions" if restoring else "removals") or []
    unchanged = diff.get("removals" if restoring else "additions") or []
    require(len(changed) == 1 and not unchanged
            and changed[0]["name"] == f'{REQUEST["host"]} exact {REQUEST["path"]}'
            and changed[0].get("after" if restoring else "before") == f"proxy \u2192 {PORTAL}"
            and all(row["name"].startswith("servers.*.locations.*.")
                    and not row.get("before") and not row.get("after")
                    for row in (diff.get("modifications") or [])),
            "native diff is not solely the approved exact route change")


def review(lab, evidence, finding, fixed):
    finding_file = lab.lab / "finding.json"
    finding_file.write_text(json.dumps(finding))
    args = ("--diagnosis-file", str(finding_file))
    cli = lab.cli("propose", *args, role="review")
    native = lab.api("POST", V1 + "/diagnose/proposal", role="review",
                     body={"action": "review", "finding": finding})
    require(cli["proposal"] == native and native["state"] == "reviewed", "proposal parity or state mismatch")
    require(native["authority"]["config_authority"] == lab.authority and native["target"] == finding["target"],
            "proposal authority or target changed")
    review_file = lab.lab / "review.json"
    review_file.write_text(json.dumps(cli))
    base = native["base_version"]
    entry = evidence["review"] = {"base_version": base, "target": native["target"],
                                  "authority": native["authority"], "request_id": native["request_id"]}

    def export():
        out = lab.cli("propose", *args, "--export", "--review-file", str(review_file), role="review")
        patch = out["patch"]
        require(patch == {"base_version": base, "ops": [OP]} and
                out["proposal"]["assessment"] == native["assessment"],
                "export changed the approved binding, operation or assessment")
        return patch

    patch = export()
    bound = {"action": "export", "finding": finding, "authority": native["authority"], "base_version": base}
    for label, stale in (
        ("base", {**bound, "base_version": "wrong-base"}),
        ("authority", {**bound, "authority": {**bound["authority"], "config_authority": "wrong-authority"}}),
        ("boot", {**bound, "finding": {**finding, "target": {**finding["target"], "boot_id": "wrong-boot"}}}),
    ):
        denied = lab.api("POST", V1 + "/diagnose/proposal", role="review", body=stale, expect=409)
        entry[f"rejected_{label}"] = denied["error"]["code"]
    native_candidate = lab.api("POST", "/api/config/patch/candidate", role="review", body=patch)
    require({k: v for k, v in native_candidate.items() if k != "candidate"} == native["assessment"],
            "typed candidate differs from the native proposal")
    candidate = lab.lab / "candidate.toml"
    raw = native_candidate["candidate"].encode()
    candidate.write_bytes(raw)
    fixed_file = lab.lab / "fixed.toml"
    fixed_file.write_bytes(fixed)
    for path in (candidate, fixed_file):
        require(lab.run("check", "-config", str(path)).returncode == 0, "candidate jul check failed")
    results = [lab.cli(command, "--config", str(path), "--base-version", base, role="review")
               for command, path in (("plan", candidate), ("diff", candidate), ("plan", fixed_file))]
    plan, diff, expected = [{k: v for k, v in res.items() if k != "command"} for res in results]
    require(plan == diff == expected, "native CLI plan/diff or fixture candidate differ")
    reviewed = native["assessment"]
    require(reviewed["valid"] and plan["valid"] and assessment_diff(plan) == assessment_diff(reviewed),
            "typed assessment and raw candidate differ")
    require_route_delta(plan["diff"])
    require(plan["lifecycle"]["can_apply_hot"] and plan["sharing"]["requires_acknowledgement"]
            and plan["diff"]["warnings"], "expected native hot lifecycle, warnings and sharing acknowledgement")
    entry.update(operation=OP, candidate_sha256=digest(raw), diff_parity=True,
                 warnings=plan["diff"]["warnings"], lifecycle=select(plan["lifecycle"], "can_apply_hot", "can_stage_restart"),
                 summary=plan["diff"]["summary"], route_delta=plan["diff"]["removals"][0],
                 sharing_requires_acknowledgement=True)
    plain = lab.cli("plan", "--config", str(candidate), "--base-version", base, role="review", plain=True)
    require(base in plain and plan["diff"]["summary"] in plain, "plain CLI plan does not show the reviewed diff")
    plan_file = lab.lab / "plan.json"
    plan_file.write_text(json.dumps(plan))
    return patch, candidate, plan_file, export


def confirm(interactive, text):
    if interactive:
        require(input(f"{text}\nType yes to continue: ") == "yes", "operator declined; no action taken")


def terminal(lab, evidence, label, mutation, *, outcome="applied_live"):
    apply_id = mutation["apply_id"]
    read = lab.cli("status", "--apply-id", apply_id, role="reader")
    raw = lab.api("GET", f"{V1}/config/applies/{apply_id}", role="reader",
                  expect=(200, 202))
    evidence[label] = {**select(raw, *RECEIPT), "degraded": [item["kind"] for item in raw["degraded"]]}
    require(select(read, *RECEIPT) == select(raw, *RECEIPT) and raw["terminal"] and raw["ok"]
            and not raw["degraded"] and raw["outcome"] == outcome,
            f"{label}: not a clean terminal {outcome}; reconcile jul status --apply-id {apply_id}")
    return raw


def sharing(lab, plan, expected):
    out = lab.cli("postcondition", "--file", str(plan), role="review")
    require(out["candidate"] == expected, "sharing evaluator reported an unexpected candidate state")
    return select(out, "result", "candidate", "access", "serving_version")


def managed_stage_control(lab, evidence, base, fixed, baseline_status):
    control = evidence["staged_control"] = {}
    finding = observe(lab, control, "baseline", base, PORTAL, API)
    patch, candidate, plan, export = review(lab, control, finding, fixed)
    require(export() == patch and lab.identity() == control["baseline"]["status"], "staging review changed")
    staged = lab.cli("stage", "--config", str(candidate), "--base-version", base,
                     "--idempotency-key", reference("stage"), "--poll-timeout", "10s", role="apply",
                     allowed=(0, 3))
    control["stage"] = select(staged, *RECEIPT)
    require(staged["terminal"] and staged["outcome"] == "staged", "stage did not return a terminal staged result")
    status = control["status"] = lab.identity()
    route = control["source_simulation"] = lab.read_route()
    staged_base = control["review"]["candidate_sha256"][:16]
    require(status["pending"] and status["staged_version"] and status["persisted_version"] == staged_base
            and select(status, "boot_id", "serving_version") == select(baseline_status, "boot_id", "serving_version")
            and route["source_version"] == staged_base and route["serving_base_version"] == base,
            "staged candidate was not distinguishable from the unchanged serving source")
    control["sharing"] = sharing(lab, plan, "base_serving")
    control["outcome"], control["next_check"] = "pending", NEXT_CHECK["pending"]
    control["new_request_sent"] = False
    discarded = lab.api("POST", V1 + f"/config/pending-restart/discard?base_version={staged_base}", role="apply",
                        headers={"Idempotency-Key": reference("discard")})
    control["discard"] = select(discarded, *RECEIPT)
    require(discarded["ok"] and not lab.identity()["pending"], "native discard did not clear staged configuration")
    observe(lab, control, "after_discard", base, PORTAL, PORTAL)


def managed_recovery(lab, evidence, receipt, current_base, restoring_base, current_status, interactive,
                     check_delta, label):
    """Review, refuse-check and run one explicit native rollback of the change recorded by receipt."""
    rows = [row for row in lab.history() if row.get("apply_id") == receipt["apply_id"]]
    require(len(rows) == 1 and rows[0]["previous_version"] == restoring_base and not rows[0].get("metadata_error"),
            f"{label}: history does not contain the exact pre-change snapshot")
    history_id = rows[0]["id"]
    diff_args = ("--history-id", history_id)
    preview = lab.cli("diff", *diff_args, role="rollback")
    require(preview["base_version"] == current_base and preview["history_id"] == history_id,
            f"{label}: rollback has a stale or unexpected target/base")
    check_delta(preview)
    evidence["recovery_review"] = {"history_id": history_id, "base_version": current_base,
                                   "restoring_version": restoring_base, "warnings": preview.get("warnings")}
    controls = evidence.setdefault("controls", {})
    rollback = {"id": history_id, "base_version": current_base}
    refused = lab.api("POST", V1 + "/config/rollback", role="apply", body=rollback, expect=403)
    controls["rollback_permission"] = refused["error"]["code"]
    stale = lab.api("POST", V1 + "/config/rollback", role="rollback",
                    body={**rollback, "base_version": restoring_base}, expect=409)
    controls["rollback_stale_base"] = stale["error"]["code"]
    require(lab.identity() == current_status, f"{label}: refused recovery changed serving identity")
    controls["recovery_failed"] = {"outcome": "recovery_failed", "code": stale["error"]["code"],
                                   "serving_unchanged": True, "next_check": NEXT_CHECK["recovery_failed"]}
    if interactive:
        rollback_preview = lab.lab / f"{label}-rollback-preview.json"
        rollback_preview.write_text(json.dumps({**preview, "warnings": preview.get("warnings") or []},
                                               indent=2) + "\n")
        confirm(interactive, "Review the native rollback diff and warnings before restoring.\n"
                f"Private rollback preview: {rollback_preview}\n"
                f"Restore history entry {history_id} against {current_base}?")
    require(lab.cli("diff", *diff_args, role="rollback") == preview and
            lab.identity() == current_status, f"{label}: rollback target or identity changed")
    restored = lab.cli("rollback", *diff_args, "--base-version", current_base, "--poll-timeout", "10s",
                       "--idempotency-key", reference(label), role="rollback")
    return terminal(lab, evidence, "rollback", restored)


def file_recovery(lab, evidence, label, raw, current_raw, current_base, current_status, check_delta, interactive,
                  prompt):
    """Check, plan, confirm and restore one file-owned source; refusal never stops Jul or writes the source."""
    source = lab.check_source(raw)
    plan = lab.cli("plan", "--config", str(source), "--base-version", current_base, role="review")
    if not plan["valid"]:
        raise RecoveryRefused(f"{label}: native plan refused the restore source; Jul and its source are unchanged")
    check_delta(plan["diff"])
    preview = lab.lab / f"{label}-restore-preview.json"
    preview.write_text(json.dumps({k: v for k, v in plan.items() if k != "command"}, indent=2) + "\n")
    evidence["recovery_review"] = {"base_version": current_base, "restoring_sha256": digest(raw),
                                   "summary": plan["diff"]["summary"], "warnings": plan["diff"].get("warnings")}
    confirm(interactive, "Review the native restore diff and warnings before restarting.\n"
            f"Private restore preview: {preview}\n{prompt}")
    require(lab.server_toml.read_bytes() == current_raw and lab.identity() == current_status,
            f"{label}: file or serving identity changed before recovery")
    # Deploy the same in-memory bytes that were checked and previewed; no copy is reread.
    lab.deploy_file(raw)


def file_recovery_control(lab, controls, raw, current_raw, current_base, current_status):
    """A damaged restore (duplicate [global]) must be refused by the real recovery path and its deploy gate."""
    broken = raw + b"\n[global]\n"
    refusals = []
    for attempt in (lambda: file_recovery(lab, {}, "refused", broken, current_raw, current_base, current_status,
                                          lambda diff: None, False, ""),
                    lambda: lab.deploy_file(broken)):
        try:
            attempt()
        except RecoveryRefused as exc:
            refusals.append(str(exc))
        require(lab.server_toml.read_bytes() == current_raw and lab.identity() == current_status,
                "a refused restore stopped Jul or changed its source")
    require(len(refusals) == 2, "a damaged restore source was not refused before the stop")
    controls["recovery_failed"] = {"outcome": "recovery_failed", "code": "check_failed", "refused_before_stop": True,
                                   "serving_unchanged": True, "source_unchanged": True,
                                   "next_check": NEXT_CHECK["recovery_failed"]}


def require_pool_candidate(candidate, corrected):
    """The operator's P1 source must be the corrected source plus exactly the fixture pool."""
    want = tomllib.loads(corrected)
    routes = want["servers"][0]["locations"]
    api = {"match": {"type": "prefix", "path": REQUEST["path"]}, "proxy_pass": API}
    require(routes.count(api) == 1 and not want.get("upstreams"), "corrected source changed")
    routes[routes.index(api)] = {**api, "proxy_pass": POOL}
    want["upstreams"] = [POOL_UPSTREAM]
    require(tomllib.loads(candidate) == want,
            "pool candidate is not exactly the corrected source plus the loopback fixture pool")


def require_pool_delta(diff, *, restoring=False):
    pool, route = ("before", "after") if restoring else ("after", "before")
    changed = diff.get("removals" if restoring else "additions") or []
    unchanged = diff.get("additions" if restoring else "removals") or []
    valued = [row for row in diff.get("modifications") or [] if row.get("before") or row.get("after")]
    require(len(changed) == 1 and not unchanged
            and select(changed[0], "kind", "name", pool) == {"kind": "upstream", "name": "apipool", pool: "2 backends"}
            and len(valued) == 1 and valued[0]["name"] == f'{REQUEST["host"]} prefix {REQUEST["path"]}'
            and valued[0].get(pool) == POOL and valued[0].get(route) == API
            and all(row["name"].startswith("upstreams.*.") for row in diff.get("modifications") or []
                    if row not in valued),
            "native diff is not solely the operator-authored /api/ pool change")

def pool_scenario(lab, evidence, interactive, base, fixed):
    """P1 (#814): verify an operator-authored named-upstream change, then explicitly put back the corrected route."""
    stage = evidence["pool"] = {"scenario": "P1-named-upstream", "authored_by": "operator",
                                "proposed_by_jul": False, "intended_target": POOL, "request": REQUEST}
    controls = stage["controls"] = {}
    corrected = evidence["corrected"]
    authored = lab.source("diagnose/pool.toml")
    require_pool_candidate(authored, fixed.decode())
    raw = authored.encode()
    candidate = lab.lab / "pool.toml"
    candidate.write_bytes(raw)
    # Native canonical form, so the candidate's SHA-256 prefix is its canonical revision.
    formatted = lab.run("fmt", "--config", str(candidate))
    require(formatted.returncode == 0, "jul fmt rejected the pool candidate")
    raw = formatted.stdout.encode()
    candidate.write_bytes(raw)
    require(lab.run("check", "-config", str(candidate)).returncode == 0, "pool candidate jul check failed")
    plan = {k: v for k, v in lab.cli("plan", "--config", str(candidate), "--base-version", base,
                                     role="review").items() if k != "command"}
    require(plan["valid"] and plan["lifecycle"]["can_apply_hot"], "pool candidate is not a valid hot change")
    require_pool_delta(plan["diff"])
    pool_base = digest(raw)[:16]
    stage["review"] = {"base_version": base, "candidate_sha256": digest(raw), "summary": plan["diff"]["summary"],
                       "warnings": plan["diff"]["warnings"],
                       "lifecycle": select(plan["lifecycle"], "can_apply_hot", "can_stage_restart")}
    plan_file = lab.lab / "pool-plan.json"
    plan_file.write_text(json.dumps(plan, indent=2) + "\n")
    confirm(interactive, f"Review your change of {REQUEST['path']} to {POOL} and the native warnings.\n"
            f"Private plan: {plan_file}\nApply it through the native configuration owner?")
    require(lab.identity() == corrected["status"] and digest(candidate.read_bytes()) == digest(raw),
            "serving identity or pool candidate changed before the operator action")
    if lab.authority == "managed":
        applied = lab.cli("apply", "--config", str(candidate), "--base-version", base, "--poll-timeout", "10s",
                          "--idempotency-key", reference("pool"), role="apply")
        receipt = terminal(lab, stage, "apply", applied)
    else:
        def stopped():
            _, unreachable = read_identity(lab)
            require(unreachable == "unavailable", "stopped fixture still answered status")
            controls["unavailable"] = {"outcome": unreachable, "next_check": NEXT_CHECK[unreachable]}
        lab.deploy_file(raw, while_stopped=stopped)
        receipt = None

    # Controls read native state only; none of them sends a request.
    status = lab.identity()
    outcome = serving_outcome(lab.read_route(), status, base, lab.authority, API)
    require(outcome == "changed", f"previous intent was not reported as changed: {outcome}")
    controls["changed"] = {"outcome": outcome, "intended_target": API, "next_check": NEXT_CHECK[outcome]}
    for label, finding in (
        ("unknown", lab.find(status, reference("unsent"), POOL)),
        ("stale", lab.find(status, corrected["request_id"], POOL, sent_under=corrected["target"])),
    ):
        outcome = evidence_outcome(finding)
        require(outcome == label, f"{label} control returned {finding['code']}")
        controls[label] = {"outcome": outcome, "code": finding["code"], "next_check": NEXT_CHECK[outcome]}
    code, denied = lab.diagnose_api({**REQUEST, "request_id": corrected["request_id"]}, lab.status_token)
    require(code == 200 and evidence_outcome(denied) == "denied", "evidence permission is not enforced")
    controls["denied"] = {"outcome": "denied", "code": denied["code"], "next_check": NEXT_CHECK["denied"]}

    observe(lab, stage, "verified", pool_base, POOL, POOL, receipt=receipt)
    if lab.authority == "managed":
        recovery = managed_recovery(lab, stage, receipt, pool_base, base, stage["verified"]["status"], interactive,
                                    lambda diff: require_pool_delta(diff, restoring=True), "pool-recover")
    else:
        current = stage["verified"]["status"]
        file_recovery_control(lab, controls, fixed, raw, pool_base, current)
        file_recovery(lab, stage, "pool", fixed, raw, pool_base, current,
                      lambda diff: require_pool_delta(diff, restoring=True), interactive,
                      "Restore the corrected source and check/restart the owned file fixture?")
        recovery = None
    observe(lab, stage, "restored", base, API, API, receipt=recovery)


def journey(lab, evidence, interactive):
    original, fixed = (lab.source(name).encode() for name in ("jul.toml", "fixed.toml"))
    before_model, after_model = tomllib.loads(original.decode()), tomllib.loads(fixed.decode())
    listeners = before_model["servers"]
    require(len(listeners) == 1 and listeners[0]["listen"] == REQUEST["host"]
            and not listeners[0].get("server_names"), "fixture listener changed")
    routes = listeners[0]["locations"]
    exact = {"match": {"type": "exact", "path": REQUEST["path"]}, "proxy_pass": PORTAL}
    require(routes.count(exact) == 1, "the baseline exact route must be unique")
    routes.remove(exact)
    require(before_model == after_model, "fixture diff is not the sole approved removal")

    require(lab.run("version-key", "init", "-file", str(lab.key)).returncode == 0, "version-key init failed")
    lab.start_upstream(18082, "portal")
    lab.start_upstream(18083, "api")
    lab.deploy_file(original)
    initial = lab.identity()
    base = lab.read_route()["source_version"]
    require(initial["config_authority"] == lab.authority and not initial["drift"], "unexpected startup authority")
    if lab.authority == "managed":
        confirm(interactive, "Establish a native managed baseline for the unchanged lab fixture.")
        adoption = lab.cli("apply", "--adopt-external", "--base-version", base,
                           "--idempotency-key", reference("adopt"), "--poll-timeout", "10s")
        terminal(lab, evidence, "setup_adoption", adoption, outcome="no_change")
    evidence["original_source_sha256"] = digest(original)
    history_before = lab.history()
    baseline = observe(lab, evidence, "baseline", base, PORTAL, API)
    patch, candidate, plan_file, export = review(lab, evidence, baseline, fixed)
    candidate_base = evidence["review"]["candidate_sha256"][:16]
    evidence["review"]["sharing_before"] = sharing(lab, plan_file, "base_serving")
    controls = evidence["controls"] = {}
    denied, no_evidence = lab.diagnose_api({**REQUEST, "request_id": baseline["scope"]["request_id"]}, lab.status_token)
    require(denied == 200 and no_evidence["code"] == "evidence.permission_denied", "evidence permission is not enforced")
    controls["evidence_permission"] = no_evidence["code"]
    refusal = lab.api("POST", V1 + "/config/patch/apply", role="review", body=patch, expect=403)
    controls["apply_permission"] = refusal["error"]["code"]
    if lab.authority == "file_owned":
        for action, body in (("patch/apply", patch), ("rollback", {"id": "unused", "base_version": base})):
            refusal = lab.api("POST", f"{V1}/config/{action}", body=body, expect=409)
            require(refusal["error"]["code"] == "config_authority_read_only", "file-owned write was not blocked by authority")
            controls[f"file_owned_{action}"] = refusal["error"]["code"]
    require(lab.server_toml.read_bytes() == original and lab.history() == history_before,
            "review or refused apply changed source/history")
    confirm(interactive, "Review the single exact route removal, native warnings, and sharing acknowledgement.\n"
            f"Private plan: {plan_file}\nApply this correction through the native configuration owner?")
    require(export() == patch and lab.identity() == evidence["baseline"]["status"], "review changed before correction")
    require(digest(candidate.read_bytes()) == evidence["review"]["candidate_sha256"],
            "candidate bytes changed after review")
    if lab.authority == "managed":
        applied = lab.cli("apply", "--config", str(candidate), "--base-version", base, "--poll-timeout", "10s",
                          "--idempotency-key", reference("apply"), role="apply")
        receipt = terminal(lab, evidence, "apply", applied)
    else:
        lab.deploy_file(fixed)
        receipt = None
    observe(lab, evidence, "corrected", candidate_base, API, API, receipt=receipt)
    evidence["corrected"]["sharing"] = sharing(lab, plan_file, "serving" if receipt else "unverifiable")

    if not interactive:
        lab.stop_upstream(18083)
        try:
            observe(lab, evidence, "backend_failure", candidate_base, API, API, "backend_failure")
        finally:
            lab.start_upstream(18083, "api")

    pool_scenario(lab, evidence, interactive, candidate_base, fixed)
    current = evidence["pool"]["restored"]["status"]

    if lab.authority == "managed":
        recovery_receipt = managed_recovery(
            lab, evidence, receipt, candidate_base, base, current, interactive,
            lambda diff: require_route_delta(diff, restoring=True), "recover")
    else:
        file_recovery(lab, evidence, "recover", original, fixed, candidate_base, current,
                      lambda diff: require_route_delta(diff, restoring=True), interactive,
                      "Restore the original privately captured source and check/restart the owned file fixture?")
        recovery_receipt = None
    observe(lab, evidence, "recovered", base, PORTAL, PORTAL, receipt=recovery_receipt)
    if recovery_receipt:
        evidence["history"] = {
            "before": [r["id"] for r in history_before],
            "added": [select(r, "id", "apply_id", "operation", "previous_version", "candidate_version")
                      for r in lab.history() if r["id"] not in {old["id"] for old in history_before}],
        }
        evidence["audit"] = {operation: lab.audit(operation)
                             for operation in ("config.apply.accepted", "config.rollback")}
        require(all(evidence["audit"].values()), "expected native apply and recovery audit events are missing")
    require(tomllib.loads(lab.server_toml.read_text()) == tomllib.loads(original.decode()),
            "recovered configuration does not match the baseline semantically")
    evidence["restored_semantic_config"] = True
    if not interactive and lab.authority == "managed":
        managed_stage_control(lab, evidence, base, fixed, evidence["recovered"]["status"])
    lab.stop_server()
    _, unreachable = read_identity(lab)
    require(unreachable == "unavailable", "stopped fixture still answered status")
    controls["unavailable"] = {"outcome": unreachable, "next_check": NEXT_CHECK[unreachable]}


def summary(result):
    """One line per authority: each observed stage, then each no-request control outcome."""
    pool = result.get("pool", {})
    stages = [(name, entry) for name, entry in (
        ("baseline", result.get("baseline")), ("S1 corrected", result.get("corrected")),
        ("S1 backend down", result.get("backend_failure")), ("P1 applied", pool.get("verified")),
        ("P1 restored", pool.get("restored")), ("recovered", result.get("recovered")),
        ("staged", result.get("staged_control"))) if entry and "outcome" in entry]
    controls = sorted({value["outcome"] for group in (result.get("controls", {}), pool.get("controls", {}))
                       for value in group.values() if isinstance(value, dict) and "outcome" in value})
    return "; ".join(f"{name} {entry['outcome']}" for name, entry in stages) + \
        f"; distinguishable controls: {', '.join(controls)}"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--jul", required=True, type=Path, help="pinned Jul binary")
    parser.add_argument("--evidence", required=True, type=Path, help="new sanitized JSON file")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--rehearse", action="store_true", help="consent to automated fixture-only native writes")
    mode.add_argument("--operator", action="store_true", help="require explicit confirmation at each native action")
    args = parser.parse_args()
    if args.operator and not sys.stdin.isatty():
        parser.error("--operator requires an interactive terminal; use --rehearse for automation")
    args.jul = args.jul.resolve(strict=True)
    busy = [port for port in FIXTURE["PORTS"] if not FIXTURE["port_free"](port)]
    if busy:
        parser.exit(2, f"stop: fixture ports are occupied: {busy}; no processes were stopped\n")
    curl = subprocess.run(["curl", "-q", "--version"], capture_output=True, text=True, check=True).stdout.split()
    require(tuple(int(n) for n in curl[1].split(".")[:2]) >= (8, 4), "curl >= 8.4 required")
    version = subprocess.run([args.jul, "version"], env=FIXTURE["lab_env"](os.environ),
                             capture_output=True, text=True, check=True, timeout=5).stdout
    evidence = {"schema": "jul.fixture.verify.v2", "provider": "off",
                "mode": "interactive_rehearsal" if args.operator else "automated_rehearsal",
                "jul_version": version.strip().splitlines(), "binary_sha256": digest(args.jul.read_bytes()),
                "started": utc_now(), "limits": {"connect_seconds": CONNECT_SECONDS, "seconds": PROBE_SECONDS,
                                                "body_bytes": PROBE_BYTES, "in_flight": 1}, "labs": {}}
    fd = os.open(args.evidence, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as output:
        try:
            for authority in ("file_owned", "managed"):
                with tempfile.TemporaryDirectory(prefix=f"jul-verify-{authority}-") as directory:
                    lab = S1Lab(str(args.jul), Path(directory), authority)
                    result = evidence["labs"][authority] = {"authority": authority}
                    t0 = time.monotonic()
                    try:
                        journey(lab, result, args.operator)
                        result["result"] = "passed"
                    finally:
                        lab.close()
                        result["seconds"] = round(time.monotonic() - t0, 3)
                print(f"{authority}: {summary(result)}")
        except (FixtureError, OSError, http.client.HTTPException, subprocess.SubprocessError, KeyboardInterrupt,
                EOFError, json.JSONDecodeError, tomllib.TOMLDecodeError) as exc:
            # Only fixture assertions are safe to publish; exceptions from tools
            # can embed a local path, payload, or captured subprocess output.
            evidence["error"] = str(exc) if isinstance(exc, FixtureError) else type(exc).__name__
            print(f"stop: {evidence['error']}; inspect the sanitized evidence before continuing", file=sys.stderr)
            return 1
        finally:
            evidence["finished"] = utc_now()
            json.dump(evidence, output, indent=2)
            output.write("\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
