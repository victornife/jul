#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
"""Rehearse #794 exclusively on the disposable, provider-off S1 fixture."""

import argparse
import hashlib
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
ADMIN, PROXY, PORTAL, API = (FIXTURE[k] for k in ("ADMIN", "PROXY", "PORTAL", "API"))
REQUEST = {"method": "GET", "host": "127.0.0.1:18081", "path": "/api/"}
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
    "stale": "Read jul status, then rerun Diagnose with a fresh request ID on the intended generation.",
    "partial": "Open the native receipt or Diagnose and inspect the missing evidence before retrying.",
    "backend_failure": "Inspect the upstream attempt in jul diagnose; review recovery separately.",
    "probe_failed": "Check the loopback fixture and retry only with a fresh request ID.",
}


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

    def deploy_file(self, raw):
        self.stop_server()
        self.server_toml.write_bytes(raw)
        require(self.run("check", "-config", str(self.server_toml)).returncode == 0, "jul check failed")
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

    def find(self, target, request_id=None, intended=API):
        body = {**REQUEST, "target": select(target, "serving_version", "boot_id"),
                "intended_target": intended}
        if request_id:
            body.update(request_id=request_id, sent_under=body["target"])
        code, api = self.diagnose_api(body)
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


def assess_observation(before, after, response, record, request_id, expected_marker, responder, end):
    if before != after or not before.get("generation"):
        return "stale", "identity_changed"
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
    return "verified", "all_observed_conditions_match"


def serve_candidate(route, status, native_base, authority, target, match_type):
    return (status["ready"] and status["config_authority"] == authority
            and not status["pending"] and not status["drift"]
            and route == {
                "matched": True, "listen": REQUEST["host"], "match": REQUEST["path"], "match_type": match_type,
                "target": target, "source": "saved_configuration" if authority == "managed" else "configuration_source",
                "config_authority": authority, "source_version": native_base, "serving_base_version": native_base,
            })


def observe(lab, evidence, label, base, expected_target, intended, expected_outcome="verified", receipt=None):
    entry = evidence[label] = {"expected_base": base, "target_instance": ADMIN, "request": REQUEST}
    status = entry["status"] = lab.identity()
    route = entry["source_simulation"] = lab.read_route()
    match, marker = ("prefix", "API-EXPECTED") if expected_target == API else ("exact", "PORTAL-FALLBACK")
    receipt_fields = ("boot_id", "serving_version", "persisted_version")
    if receipt and select(receipt, *receipt_fields) != select(status, *receipt_fields):
        entry.update(outcome="stale", next_check=NEXT_CHECK["stale"])
        raise FixtureError(f"{label}: terminal receipt no longer describes the intended configuration")
    if not serve_candidate(route, status, base, lab.authority, expected_target, match):
        outcome = "pending" if status["pending"] else "stale"
        entry.update(outcome=outcome, next_check=NEXT_CHECK[outcome])
        raise FixtureError(f"{label}: intended source is not confirmed serving; {entry['next_check']}")
    pre = lab.find(status, intended=expected_target)
    target = entry["target"] = pre["target"]
    entry["serving_simulation"] = next((e["selected"] for e in pre["evidence"] if e.get("selected")), {})
    require(select(target, "serving_version", "boot_id") == select(status, "serving_version", "boot_id")
            and target.get("generation") and pre["simulation"]["intent"] == "matches",
            f"{label}: serving simulation does not confirm the intended route")
    require(select(entry["serving_simulation"], "listen", "match", "match_type", "target") ==
            select(route, "listen", "match", "match_type", "target"),
            f"{label}: serving simulation and source route disagree")
    require(lab.identity() == status, f"{label}: native identity changed before the request")
    request_id = entry["request_id"] = reference(label)
    response = entry["response"] = probe(request_id, lab.lab)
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
                                         expected_target.removeprefix("http://"), read_at)
    expected_code = ("upstream.error_observed" if expected_outcome == "backend_failure" else
                     "route.selection_observed" if expected_target == intended else "route.unexpected_selection")
    if outcome in ("verified", "backend_failure") and (
        finding["code"] != expected_code or finding["attribution"] != "observed"
        or finding["freshness"]["state"] != "current"
    ):
        outcome, reason = "partial", "native_diagnosis_conflict"
    entry.update(outcome=outcome, reason=reason)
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
    original_file = lab.lab / "original.toml"
    original_file.write_bytes(original)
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

    if lab.authority == "managed":
        rows = [row for row in lab.history() if row.get("apply_id") == receipt["apply_id"]]
        require(len(rows) == 1 and rows[0]["previous_version"] == base and not rows[0].get("metadata_error"),
                "history does not contain the exact pre-correction snapshot")
        history_id = rows[0]["id"]
        diff_args = ("--history-id", history_id)
        preview = lab.cli("diff", *diff_args, role="rollback")
        require(preview["base_version"] == candidate_base and preview["history_id"] == history_id,
                "rollback has a stale or unexpected target/base")
        require_route_delta(preview, restoring=True)
        evidence["recovery_review"] = {"history_id": history_id, "base_version": candidate_base,
                                       "restoring_version": base, "warnings": preview.get("warnings")}
        rollback = {"id": history_id, "base_version": candidate_base}
        refused = lab.api("POST", V1 + "/config/rollback", role="apply", body=rollback, expect=403)
        controls["rollback_permission"] = refused["error"]["code"]
        stale = lab.api("POST", V1 + "/config/rollback", role="rollback",
                        body={**rollback, "base_version": base}, expect=409)
        controls["rollback_stale_base"] = stale["error"]["code"]
        if interactive:
            rollback_preview = lab.lab / "rollback-preview.json"
            rollback_preview.write_text(json.dumps({**preview, "warnings": preview.get("warnings") or []},
                                                   indent=2) + "\n")
            confirm(interactive, "Review the native rollback diff and warnings before restoring.\n"
                    f"Private rollback preview: {rollback_preview}\n"
                    f"Restore history entry {history_id} against {candidate_base}?")
        require(lab.cli("diff", *diff_args, role="rollback") == preview and
                lab.identity() == evidence["corrected"]["status"], "rollback target or identity changed")
        restored = lab.cli("rollback", *diff_args, "--base-version", candidate_base, "--poll-timeout", "10s",
                           "--idempotency-key", reference("recover"), role="rollback")
        recovery_receipt = terminal(lab, evidence, "rollback", restored)
    else:
        confirm(interactive, "Restore the original privately captured source and check/restart the owned file fixture?")
        require(lab.server_toml.read_bytes() == fixed and lab.identity() == evidence["corrected"]["status"],
                "file or serving identity changed before recovery")
        lab.deploy_file(original_file.read_bytes())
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
    evidence = {"schema": "jul.fixture.s1.verify.v1", "provider": "off",
                "mode": "interactive_rehearsal" if args.operator else "automated_rehearsal",
                "jul_version": version.strip().splitlines(), "binary_sha256": digest(args.jul.read_bytes()),
                "started": utc_now(), "limits": {"connect_seconds": CONNECT_SECONDS, "seconds": PROBE_SECONDS,
                                                "body_bytes": PROBE_BYTES, "in_flight": 1}, "labs": {}}
    fd = os.open(args.evidence, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as output:
        try:
            for authority in ("file_owned", "managed"):
                with tempfile.TemporaryDirectory(prefix=f"jul-794-{authority}-") as directory:
                    lab = S1Lab(str(args.jul), Path(directory), authority)
                    result = evidence["labs"][authority] = {"authority": authority}
                    t0 = time.monotonic()
                    try:
                        journey(lab, result, args.operator)
                        result["result"] = "passed"
                    finally:
                        lab.close()
                        result["seconds"] = round(time.monotonic() - t0, 3)
                print(f"{authority}: verified baseline, correction and explicit recovery")
        except (FixtureError, OSError, subprocess.SubprocessError, KeyboardInterrupt, EOFError,
                json.JSONDecodeError, tomllib.TOMLDecodeError) as exc:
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
