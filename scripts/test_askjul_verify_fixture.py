# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import runpy
import signal
import subprocess
import sys
import tempfile
import threading
import unittest

SCRIPT = Path(__file__).with_name("askjul-verify-fixture.py")
S1 = runpy.run_path(str(SCRIPT))


class ObservationTest(unittest.TestCase):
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
