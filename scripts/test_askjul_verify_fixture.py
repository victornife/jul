# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import http.client
from pathlib import Path
import runpy
import signal
import subprocess
import sys
import tempfile
import threading
import tomllib
import unittest

SCRIPT = Path(__file__).with_name("askjul-verify-fixture.py")
S1 = runpy.run_path(str(SCRIPT))


class ObservationTest(unittest.TestCase):
    def test_diagnose_lab_uses_finite_read_budget(self):
        config = S1["FIXTURE"]["build_config"](Path(tempfile.gettempdir()), "jul.toml")
        parsed = tomllib.loads(config)
        self.assertEqual(parsed["admin"]["rate_limit_read_per_min"], 6000)

    def test_unexpected_rate_limit_reports_retry_after_without_credentials(self):
        with self.assertRaises(S1["FIXTURE"]["FixtureError"]) as raised:
            S1["FIXTURE"]["require_status"](
                "GET /api/v1/status", 429, {"Retry-After": "15", "Authorization": "secret"},
                b'{"error":{"code":"rate_limited","message":"secret","details":{"required_permission":"status:read"}}}',
            )
        self.assertIn("GET /api/v1/status returned 429", str(raised.exception))
        self.assertIn("Retry-After: 15s", str(raised.exception))
        self.assertIn("rate_limited", str(raised.exception))
        self.assertIn("requires status:read", str(raised.exception))
        self.assertNotIn("secret", str(raised.exception))

    def test_diagnose_permission_controls_remain_expected_statuses(self):
        require_status = S1["FIXTURE"]["require_status"]
        require_status("POST /api/v1/diagnose", 401, {}, expected=(200, 401, 403))
        require_status("POST /api/v1/diagnose", 403, {}, expected=(200, 401, 403))

    def test_partial_or_stale_evidence_never_verifies(self):
        target = {"boot_id": "boot", "serving_version": "ev1:fixture", "generation": 2}
        response = {"curl_exit": 0, "vantage": "loopback_through_jul", "echo_matches": True,
                    "status": 200, "marker": "API-EXPECTED", "started": "2026-12-15T10:00:00Z"}
        record = {"request_id": "one", "time": "2026-12-15T10:00:01Z", "method": "GET",
                  "host": "127.0.0.1", "path": "/api/", "client_ip": "127.0.0.1", "status": 200,
                  "generation": 2, "responder": "127.0.0.1:18083"}
        for label, after, seen, dispatch, want in (
            ("current", target, response, record, "verified"),
            ("wrong_boot", {**target, "boot_id": "next"}, response, record, "changed"),
            ("reload", {**target, "generation": 3}, response, record, "changed"),
            ("previous_dispatch", target, response, {**record, "generation": 1}, "stale"),
            ("previous_request", target, response, {**record, "request_id": "other"}, "partial"),
            ("wrong_host", target, response, {**record, "host": "other"}, "partial"),
            ("old_record", target, response, {**record, "time": "2026-12-15T09:00:00Z"}, "stale"),
            ("missing", target, response, None, "partial"),
            ("duplicate", target, response, {"ambiguous": "duplicate request id"}, "partial"),
            ("wrong_body", target, {**response, "marker": "PORTAL-FALLBACK"}, record, "partial"),
            ("wrong_responder", target, response, {**record, "responder": "127.0.0.1:18082"}, "partial"),
            ("no_responder", target, response, {**record, "responder": None}, "partial"),
            ("wrong_status", target, {**response, "status": 503}, {**record, "status": 503}, "partial"),
            ("direct_origin", target, {**response, "vantage": "origin_direct"}, record, "partial"),
            ("failed_client", target, {**response, "curl_exit": 28}, None, "probe_failed"),
        ):
            with self.subTest(label=label):
                result, _ = S1["assess_observation"](target, after, seen, dispatch, "one",
                                                      "API-EXPECTED", record["responder"], "2026-12-15T10:00:02Z")
                self.assertEqual(result, want)

    def test_serving_outcomes_stay_distinguishable_before_any_request(self):
        status = {"ready": True, "config_authority": "managed", "pending": False, "drift": False,
                  "boot_id": "boot", "serving_version": "ev1:pool", "persisted_version": "base"}
        route = {"matched": True, "listen": "127.0.0.1:18081", "match": "/api/", "match_type": "prefix",
                 "target": S1["POOL"], "source": "saved_configuration", "config_authority": "managed",
                 "source_version": "base", "serving_base_version": "base"}
        receipt = {k: status[k] for k in ("boot_id", "serving_version", "persisted_version")}
        for label, seen, target, bound, want in (
            ("serving", status, S1["POOL"], receipt, None),
            ("previous_intent", status, S1["API"], receipt, "changed"),
            ("superseded_receipt", {**status, "serving_version": "ev1:next"}, S1["POOL"], receipt, "changed"),
            ("staged_only", {**status, "pending": True}, S1["POOL"], None, "pending"),
            ("drift", {**status, "drift": True}, S1["POOL"], None, "changed"),
        ):
            with self.subTest(label=label):
                self.assertEqual(S1["serving_outcome"](route, seen, "base", "managed", target, bound), want)

    def test_native_evidence_codes_never_verify(self):
        for code, want in (("evidence.observation_unavailable", "unknown"),
                           ("evidence.permission_denied", "denied"),
                           ("evidence.stale_generation", "stale"),
                           ("route.selection_observed", None)):
            with self.subTest(code=code):
                self.assertEqual(S1["evidence_outcome"]({"code": code}), want)

    def test_pool_verifies_only_after_the_ordered_retry(self):
        target = {"boot_id": "boot", "serving_version": "ev1:pool", "generation": 4}
        response = {"curl_exit": 0, "vantage": "loopback_through_jul", "echo_matches": True,
                    "status": 200, "marker": "API-EXPECTED", "started": "2026-12-15T10:00:00Z"}
        record = {"request_id": "one", "time": "2026-12-15T10:00:01Z", "method": "GET",
                  "host": "127.0.0.1", "path": "/api/", "client_ip": "127.0.0.1", "status": 200,
                  "generation": 4, "responder": "127.0.0.1:18083"}
        failed = {"backend": "127.0.0.1:18084", "outcome": "upstream_connect_failed"}
        served = {"backend": "127.0.0.1:18083", "outcome": "response", "status": 200}
        for label, attempts, want in (
            ("retry", [failed, served], "verified"),
            ("single_success", [served], "partial"),
            ("reversed", [served, failed], "partial"),
            ("no_attempts", None, "partial"),
        ):
            with self.subTest(label=label):
                got, _ = S1["assess_observation"](target, target, response, {**record, "attempts": attempts}, "one",
                                                   "API-EXPECTED", "127.0.0.1:18083", "2026-12-15T10:00:02Z",
                                                   S1["ATTEMPTS"][S1["POOL"]])
                self.assertEqual(got, want)


class DisconnectTest(unittest.TestCase):
    """Losing Jul mid-verification is a typed outcome that keeps facts and never resends."""

    STATUS = {"ready": True, "config_authority": "managed", "pending": False, "drift": False,
              "boot_id": "boot", "serving_version": "ev1:api", "persisted_version": "base"}

    class Lab:
        authority = "managed"

        def __init__(self, down_on, error):
            self.down_on, self.error, self.down, self.lab = down_on, error, False, Path(tempfile.gettempdir())

        def check(self, step):
            self.down = self.down or step == self.down_on
            if self.down:
                raise self.error()

        def identity(self, *, role="reader"):
            self.check("identity")
            return dict(DisconnectTest.STATUS)

        def read_route(self):
            self.check("route")
            return {"matched": True, "listen": "127.0.0.1:18081", "match": "/api/", "match_type": "prefix",
                    "target": S1["API"], "source": "saved_configuration", "config_authority": "managed",
                    "source_version": "base", "serving_base_version": "base"}

        def find(self, status, request_id=None, intended=None, sent_under=None):
            self.check("find")
            return {"target": {"boot_id": "boot", "serving_version": "ev1:api", "generation": 1},
                    "simulation": {"intent": "matches"},
                    "evidence": [{"selected": {"listen": "127.0.0.1:18081", "match": "/api/",
                                               "match_type": "prefix", "target": S1["API"]}}]}

        def tail_record(self, request_id):
            self.check("tail")
            return {"request_id": request_id, "status": 200, "attempts": []}

    def run_observe(self, down_on, after_request, error=ConnectionRefusedError, lab=None, raises="unreachable"):
        lab, sent = lab or self.Lab(down_on, error), []
        observe_globals = S1["observe"].__globals__
        original = observe_globals["probe"]

        def probe(request_id, _):
            sent.append(request_id)
            lab.down = after_request
            return {"curl_exit": 0, "status": 200, "marker": "API-EXPECTED", "echo_matches": True,
                    "vantage": "loopback_through_jul", "started": S1["utc_now"]()}
        observe_globals["probe"] = probe
        evidence = {}
        try:
            with self.assertRaisesRegex(S1["FixtureError"], raises):
                S1["observe"](lab, evidence, "stage", "base", S1["API"], S1["API"])
        finally:
            observe_globals["probe"] = original
        return evidence["stage"], sent

    def test_disconnect_after_the_request_keeps_its_facts(self):
        for name, error in (("refused", ConnectionRefusedError),
                            ("truncated_body", lambda: http.client.IncompleteRead(b""))):
            with self.subTest(error=name):
                entry, sent = self.run_observe(None, True, error)
                self.assertEqual(len(sent), 1)
                self.assertEqual((entry["outcome"], entry["phase"], entry["requests_sent"]),
                                 ("unavailable", "evidence_read", 1))
                self.assertEqual(entry["request_id"], sent[0])
                self.assertEqual(entry["response"]["status"], 200)
                self.assertEqual(entry["status"]["boot_id"], "boot")
                self.assertEqual(entry["next_check"], S1["NEXT_CHECK"]["unavailable"])

    def test_disconnect_before_the_request_sends_nothing(self):
        for down_on in ("identity", "route", "find"):
            with self.subTest(down_on=down_on):
                entry, sent = self.run_observe(down_on, False)
                self.assertEqual(sent, [])
                self.assertEqual((entry["outcome"], entry["phase"], entry["requests_sent"]),
                                 ("unavailable", "pre_request", 0))

    def test_every_stop_while_jul_answers_is_typed(self):
        class TailFails(self.Lab):
            def tail_record(self, request_id):
                raise S1["FixtureError"]("log tail returned 500")

        class Staged(self.Lab):
            def identity(self, *, role="reader"):
                return {**DisconnectTest.STATUS, "pending": True}

        class Restarted(self.Lab):
            reads = 0

            def identity(self, *, role="reader"):
                self.reads += 1
                return {**DisconnectTest.STATUS, "boot_id": "boot" if self.reads == 1 else "next"}

        class Rerouted(self.Lab):
            def find(self, status, request_id=None, intended=None, sent_under=None):
                return {**super().find(status), "simulation": {"intent": "differs"}}

        class Disagrees(self.Lab):
            def find(self, status, request_id=None, intended=None, sent_under=None):
                found = super().find(status)
                found["evidence"][0]["selected"]["target"] = S1["PORTAL"]
                return found

        for label, lab, sends, want, reason in (
            ("log_read_failed", TailFails, 1, "partial", "native_read_failed"),
            ("staged_only", Staged, 0, "pending", "serving_not_confirmed"),
            ("identity_shift", Restarted, 0, "changed", "identity_changed_before_request"),
            ("simulation_differs", Rerouted, 0, "changed", "serving_simulation_mismatch"),
            ("source_disagrees", Disagrees, 0, "changed", "simulation_source_mismatch"),
        ):
            with self.subTest(label=label):
                entry, sent = self.run_observe(None, False, lab=lab(None, None), raises="")
                self.assertEqual((len(sent), entry["requests_sent"]), (sends, sends))
                self.assertEqual((entry["outcome"], entry["reason"]), (want, reason))
                self.assertEqual(entry["next_check"], S1["NEXT_CHECK"][want])
                self.assertEqual(entry["status"]["boot_id"], "boot")
                if sends:
                    self.assertEqual((entry["response"]["status"], entry["phase"]), (200, "evidence_read"))
                if label == "identity_shift":
                    self.assertEqual(entry["identity_before_request"]["boot_id"], "next")

    def test_permission_loss_after_the_request_is_denied(self):
        denied = S1["NativeDenied"]

        class StatusLost(self.Lab):
            reads = 0

            def identity(self, *, role="reader"):
                self.reads += 1
                if self.reads > 2:
                    raise denied("GET", "/api/v1/status", 401 if self.reads % 2 else 403)
                return dict(DisconnectTest.STATUS)

            def find(self, status, request_id=None, intended=None, sent_under=None):
                found = super().find(status)
                return {**found, "schema": "diagnosis", "code": "route.selection_observed", "scope": {}} \
                    if request_id else found

        class TailForbidden(self.Lab):
            def tail_record(self, request_id):
                raise denied("GET", "/api/observability/logs?limit=64", 403)

        class FindFailsThenStatusForbidden(StatusLost):
            def find(self, status, request_id=None, intended=None, sent_under=None):
                if request_id:
                    raise S1["FixtureError"]("jul diagnose --json failed (3)")
                return super().find(status)

        summary = S1["FIXTURE"]["finding_summary"]
        S1["FIXTURE"]["finding_summary"] = lambda finding: {"code": finding["code"]}
        self.addCleanup(S1["FIXTURE"].__setitem__, "finding_summary", summary)
        for label, lab, read, permission in (
            ("status_recheck", StatusLost, "GET /api/v1/status", "status:read"),
            ("log_tail", TailForbidden, "GET /api/observability/logs", "observability:read"),
            ("found_by_fallback", FindFailsThenStatusForbidden, "GET /api/v1/status", "status:read"),
        ):
            with self.subTest(label=label):
                entry, sent = self.run_observe(None, False, lab=lab(None, None), raises="denied")
                self.assertEqual((len(sent), entry["requests_sent"], entry["phase"]), (1, 1, "evidence_read"))
                self.assertEqual((entry["outcome"], entry["reason"]), ("denied", "native_read_denied"))
                self.assertEqual({k: entry["denied_read"][k] for k in ("read", "permission")},
                                 {"read": read, "permission": permission})
                self.assertIn(permission, entry["next_check"])
                self.assertEqual("Re-authenticate" in entry["next_check"], entry["denied_read"]["http_status"] == 401)
                self.assertEqual(entry["response"]["status"], 200)
                self.assertIn("recorded request ID", entry["next_check"])

        class RouteForbidden(self.Lab):
            def read_route(self):
                raise denied("POST", "/api/v1/routes/test", 403)

        with self.assertRaisesRegex(S1["FixtureError"], r"HTTP 403\) during pre_request; no request was sent"):
            S1["observe"](RouteForbidden(None, None), evidence := {}, "stage", "base", S1["API"], S1["API"])
        entry = evidence["stage"]
        self.assertEqual((entry["outcome"], entry["requests_sent"], entry["denied_read"]["permission"]),
                         ("denied", 0, "config:write"))
        self.assertNotIn("recorded request ID", entry["next_check"])
        self.assertIn("restart verification", entry["next_check"])

    def test_unauthorized_native_reads_raise_typed_denials(self):
        lab = S1["S1Lab"].__new__(S1["S1Lab"])
        lab.reader_token = lab.admin_token = "token"
        lab.tokens = {"review": "review"}
        lab.status_token = "status"
        lab.diagnose_api = lambda body: (403, {})
        http_fn = S1["FIXTURE"]["http"]
        try:
            for code in (401, 403):
                S1["FIXTURE"]["http"] = lambda *args, code=code, **kwargs: (code, {}, b"{}")
                with self.subTest(code=code):
                    for call, permission in ((lab.identity, "status:read"), (lab.tail, "observability:read"),
                                             (lambda: lab.find({}), "status:read"),
                                             (lab.read_route, "config:write")):
                        with self.assertRaises(S1["NativeDenied"]) as raised:
                            call()
                        self.assertEqual(raised.exception.permission, permission)
            S1["FIXTURE"]["http"] = lambda *args, **kwargs: (500, {}, b"{}")
            with self.assertRaises(S1["FixtureError"]) as raised:
                lab.tail()
            self.assertNotIsInstance(raised.exception, S1["NativeDenied"])
        finally:
            S1["FIXTURE"]["http"] = http_fn


class DeployGateTest(unittest.TestCase):
    def test_refused_source_never_stops_jul_or_writes_the_source(self):
        with tempfile.TemporaryDirectory() as directory:
            lab = S1["S1Lab"].__new__(S1["S1Lab"])
            lab.lab = Path(directory)
            lab.server_toml = lab.lab / "server.toml"
            lab.server_toml.write_bytes(b"serving")
            stopped = []
            lab.run = lambda *args: subprocess.CompletedProcess(args, 1)
            lab.stop_server = lambda: stopped.append(True)
            with self.assertRaises(S1["RecoveryRefused"]):
                lab.deploy_file(b"broken")
            self.assertEqual((stopped, lab.server_toml.read_bytes()), ([], b"serving"))

    def test_restore_refused_by_the_native_plan_never_stops_jul(self):
        with tempfile.TemporaryDirectory() as directory:
            lab = S1["S1Lab"].__new__(S1["S1Lab"])
            lab.lab = Path(directory)
            stopped = []
            lab.run = lambda *args: subprocess.CompletedProcess(args, 0)
            lab.cli = lambda *args, **kwargs: {"valid": False}
            lab.stop_server = lambda: stopped.append(True)
            with self.assertRaisesRegex(S1["RecoveryRefused"], "native plan refused"):
                S1["file_recovery"](lab, {}, "restore", b"source", b"serving", "base", {}, lambda diff: None,
                                    False, "")
            self.assertEqual(stopped, [])


class FindingTest(unittest.TestCase):
    def test_native_finding_can_only_lower_the_client_assessment(self):
        observed = {"code": "route.selection_observed", "attribution": "observed",
                    "freshness": {"state": "current"}}
        for label, outcome, finding, want in (
            ("verified", "verified", observed, "verified"),
            ("unknown", "verified", {"code": "evidence.observation_unavailable"}, "unknown"),
            ("denied", "verified", {"code": "evidence.permission_denied"}, "denied"),
            ("stale", "partial", {"code": "evidence.stale_generation"}, "stale"),
            ("changed_wins", "changed", {"code": "evidence.stale_generation"}, "changed"),
            ("other_code", "verified", {**observed, "code": "route.unexpected_selection"}, "partial"),
            ("superseded", "verified", {**observed, "freshness": {"state": "superseded"}}, "partial"),
            ("unattributed", "verified", {**observed, "attribution": "unattributed"}, "partial"),
            ("client_partial", "partial", observed, "partial"),
        ):
            with self.subTest(label=label):
                got, _ = S1["classify_finding"](outcome, "client", finding, "route.selection_observed")
                self.assertEqual(got, want)


class PoolCandidateTest(unittest.TestCase):
    CORRECTED = """[[servers]]
listen = "127.0.0.1:18081"
  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://127.0.0.1:18083"
"""
    POOL = """[[upstreams]]
name = "apipool"
strategy = "round_robin"
servers = [%s]
  [upstreams.resilience]
  max_fails = 100
%s
[[servers]]
listen = "127.0.0.1:18081"
  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://apipool"
"""
    MEMBERS = '"127.0.0.1:18084", "127.0.0.1:18083"'

    def test_only_the_fixture_pool_is_accepted(self):
        S1["require_pool_candidate"](self.POOL % (self.MEMBERS, ""), self.CORRECTED)
        S1["require_pool_candidate"](
            (Path(__file__).resolve().parent.parent / "examples/ask-jul-baseline/diagnose/pool.toml").read_text(),
            (Path(__file__).resolve().parent.parent / "examples/ask-jul-baseline/fixed.toml").read_text())
        for label, candidate in (
            ("external_member", self.POOL % ('"127.0.0.1:18084", "203.0.113.7:443"', "")),
            ("reordered", self.POOL % ('"127.0.0.1:18083", "127.0.0.1:18084"', "")),
            ("active_probe", self.POOL % (self.MEMBERS, '  [upstreams.health_check]\n  path = "/"\n')),
            ("other_route", (self.POOL % (self.MEMBERS, "")).replace('"/api/"', '"/v2/"')),
        ):
            with self.subTest(label=label), self.assertRaises(S1["FixtureError"]):
                S1["require_pool_candidate"](candidate, self.CORRECTED)


class PoolDeltaTest(unittest.TestCase):
    ROUTE = {"kind": "location", "name": "127.0.0.1:18081 prefix /api/",
             "before": S1["API"], "after": S1["POOL"]}
    POOL = {"kind": "upstream", "name": "apipool", "after": "2 backends"}

    def test_only_the_operator_pool_change_is_accepted(self):
        wildcard = {"name": "upstreams.*.resilience.max_fails"}
        S1["require_pool_delta"]({"additions": [self.POOL], "modifications": [self.ROUTE, wildcard]})
        S1["require_pool_delta"]({"removals": [{**self.POOL, "before": "2 backends", "after": None}],
                                  "modifications": [{**self.ROUTE, "before": S1["POOL"], "after": S1["API"]}]},
                                 restoring=True)
        for label, diff in (
            ("extra_route", {"additions": [self.POOL], "modifications": [self.ROUTE, {**self.ROUTE, "name": "x"}]}),
            ("exact_route_removed", {"additions": [self.POOL], "removals": [{"name": "exact"}],
                                     "modifications": [self.ROUTE]}),
            ("other_wildcard", {"additions": [self.POOL],
                                "modifications": [self.ROUTE, {"name": "servers.*.listen"}]}),
            ("wrong_target", {"additions": [self.POOL], "modifications": [{**self.ROUTE, "after": S1["PORTAL"]}]}),
            ("no_pool", {"modifications": [self.ROUTE]}),
        ):
            with self.subTest(label=label), self.assertRaises(S1["FixtureError"]):
                S1["require_pool_delta"](diff)


class ProbeTest(unittest.TestCase):
    @contextmanager
    def endpoint(self, respond):
        paths = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                paths.append(self.path)
                respond(self)

            def log_message(self, *_):
                pass

        with ThreadingHTTPServer(("127.0.0.1", 18081), Handler) as server:
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            try:
                yield paths
            finally:
                server.shutdown()
                worker.join()

    def probe(self, work):
        return S1["probe"]("s1-control", Path(work))

    def test_probe_never_follows_redirect_to_another_path(self):
        def redirect(handler):
            handler.send_response(302)
            handler.send_header("Location", "/must-not-follow")
            handler.end_headers()

        with self.endpoint(redirect) as paths, tempfile.TemporaryDirectory() as work:
            self.assertEqual(self.probe(work)["status"], 302)
            self.assertEqual(paths, ["/api/"])

    def test_unknown_length_body_cannot_exceed_limit(self):
        def oversized(handler):
            handler.send_response(200)
            handler.end_headers()
            handler.wfile.write(b"x" * (S1["PROBE_BYTES"] + 1))

        with self.endpoint(oversized) as paths, tempfile.TemporaryDirectory() as work:
            out = self.probe(work)
            self.assertEqual(out["curl_exit"], 63)
            self.assertLessEqual((Path(work) / "probe-body").stat().st_size, S1["PROBE_BYTES"])
            self.assertEqual(paths, ["/api/"])

    def test_deadline_and_interrupt_end_the_in_flight_request(self):
        for label in ("deadline", "interrupt"):
            with self.subTest(label=label):
                in_flight, disconnected = threading.Event(), threading.Event()

                def hold(handler):
                    handler.connection.settimeout(4)
                    in_flight.set()
                    try:
                        if handler.connection.recv(1) == b"":
                            disconnected.set()
                    except (TimeoutError, ConnectionResetError):
                        pass

                with self.endpoint(hold) as paths, tempfile.TemporaryDirectory() as work:
                    if label == "deadline":
                        self.assertEqual(self.probe(work)["curl_exit"], 28)
                    else:
                        child = subprocess.Popen(
                            [sys.executable, "-B", "-c",
                             "from pathlib import Path; import runpy,sys; "
                             "runpy.run_path(sys.argv[1])['probe']('s1-cancel', Path(sys.argv[2]))",
                             str(SCRIPT), work], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                        try:
                            self.assertTrue(in_flight.wait(1.5))
                            child.send_signal(signal.SIGINT)
                            self.assertNotEqual(child.wait(timeout=2), 0)
                        finally:
                            if child.poll() is None:
                                child.kill()
                                child.wait(timeout=2)
                    self.assertTrue(disconnected.wait(1))
                    self.assertEqual(paths, ["/api/"])


if __name__ == "__main__":
    unittest.main()
