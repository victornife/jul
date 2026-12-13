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

It exits non-zero on any mismatch. The evidence file holds no token, and the
lab path is replaced by $LAB.
"""

from __future__ import annotations

import argparse
import json
import os
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FIXTURE = ROOT / "examples" / "ask-jul-baseline"
DIAGNOSE = FIXTURE / "diagnose"
PORTS = (18081, 18082, 18083, 18090)
PROXY = "http://127.0.0.1:18081"
ADMIN = "http://127.0.0.1:18090"
MARKERS = ("PORTAL-OK", "PORTAL-FALLBACK", "API-EXPECTED", "API-ROOT")
TARGET_MARKER_FAMILY = {"http://127.0.0.1:18082": "PORTAL", "http://127.0.0.1:18083": "API"}
TAIL_LIMIT = 64
STARTUP_DEADLINE = 15.0

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class FixtureError(Exception):
    pass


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


class Lab:
    def __init__(self, jul: str, lab: Path):
        self.jul = jul
        self.lab = lab
        self.admin_token = secrets.token_hex(24)
        self.reader_token = secrets.token_hex(24)
        self.env = dict(os.environ, FIXTURE_ADMIN_TOKEN=self.admin_token,
                        FIXTURE_READER_TOKEN=self.reader_token)
        for name in ("HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "JUL_ENDPOINT"):
            self.env.pop(name, None)
        self.upstreams: dict[int, subprocess.Popen] = {}
        self.server: subprocess.Popen | None = None
        self.server_toml = lab / "server.toml"
        self.key = lab / "effective-version.key"

    def run(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run([self.jul, *args], env=self.env, capture_output=True, text=True, timeout=60)

    def write_config(self, source: str) -> None:
        self.server_toml.write_text(build_config(self.lab, source))

    def start_upstream(self, port: int, directory: str) -> None:
        log = open(self.lab / f"upstream-{port}.log", "wb")
        self.upstreams[port] = subprocess.Popen(
            [sys.executable, "-m", "http.server", str(port), "--bind", "127.0.0.1",
             "--directory", str(FIXTURE / directory)],
            stdout=log, stderr=subprocess.STDOUT)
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
        code, _, body = http("GET", ADMIN + "/api/v1/status", token=self.reader_token)
        if code != 200:
            raise FixtureError(f"status returned {code}")
        return json.loads(body)

    def route_test(self, req: dict, token: str | None = None) -> tuple[int, dict]:
        code, _, body = http("POST", ADMIN + "/api/v1/routes/test", token=token or self.admin_token,
                             body={"method": req["method"], "host": req["host"], "path": req["path"]})
        return code, (json.loads(body) if code == 200 else {})

    def tail_record(self, request_id: str) -> dict | None:
        code, _, body = http("GET", f"{ADMIN}/api/observability/logs?limit={TAIL_LIMIT}", token=self.reader_token)
        if code != 200:
            raise FixtureError(f"log tail returned {code}")
        matches = [entry for entry in json.loads(body) if entry.get("request_id") == request_id]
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

    def send(self, req: dict, request_id: str) -> dict:
        code, headers, body = http(req["method"], PROXY + req["path"], headers={"X-Request-ID": request_id})
        echoed = {k.lower(): v for k, v in headers.items()}.get("x-request-id")
        if echoed != request_id:
            raise FixtureError(f"X-Request-ID not echoed for {request_id}: {echoed!r}")
        return {"status": code, "marker": marker_of(body)}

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


def classify(scenario_obs: dict) -> tuple[str | None, str]:
    """Reference classifier for the draft finding contract (docs/specs/ask-jul-diagnose.md).

    It consumes only native facts and is the oracle the #792 implementation must
    reproduce; it is not shipped product code.
    """
    sim = scenario_obs["simulated"]
    observed = scenario_obs["observed"]
    intended = scenario_obs["intended_target"]
    if scenario_obs.get("boot_changed") and observed is None:
        return "evidence.stale_generation", "stale"
    if observed is None:
        return "evidence.observation_unavailable", "simulated_only"
    if observed.get("ambiguous"):
        return "evidence.ambiguous", "unknown"
    if not sim.get("match") or sim.get("target") not in TARGET_MARKER_FAMILY:
        # No route was simulated, so no routing conclusion is supported.
        return "evidence.malformed", "unknown"
    simulated_family = TARGET_MARKER_FAMILY.get(sim.get("target"))
    observed_family = (observed.get("marker") or "").split("-")[0] or None
    disagree = observed_family is not None and observed_family != simulated_family
    if disagree and scenario_obs.get("simulation_source") == "disk" and scenario_obs.get("serving_unchanged_since_observation"):
        return "config.file_active_divergence", "simulated_and_observed_disagree"
    if disagree:
        return "evidence.inconsistent", "unknown"
    if sim.get("target") != intended:
        return "route.unexpected_selection", "simulated_and_observed"
    if observed.get("upstream_reason"):
        return "upstream.error_observed", "simulated_and_observed"
    return None, "simulated_and_observed"


def correlate(tail: dict | None, req: dict) -> dict | None:
    """Apply the correlation rule; a record for another method, path or host is ambiguous."""
    if tail is None:
        return None
    if tail.get("ambiguous"):
        return {"ambiguous": tail["ambiguous"]}
    # The tail strips the port (G8); the fixture has one listener per host name.
    want_host = req["host"].rsplit(":", 1)[0]
    if (tail.get("method"), tail.get("path"), tail.get("host")) != (req["method"], req["path"], want_host):
        return {"ambiguous": "method, path or host mismatch"}
    return {"status": tail.get("status"), "upstream_reason": tail.get("upstream_reason")}


def observe(lab: Lab, req: dict, request_id: str, *, send: bool = True) -> dict:
    response = lab.send(req, request_id) if send else None
    tail = lab.tail_record(request_id)
    observed = correlate(tail, req)
    if observed is not None and not observed.get("ambiguous"):
        observed["marker"] = response["marker"] if response else None
    return {"response": response, "tail": tail, "file": lab.file_record(request_id), "observed": observed}


SELF_TEST_CASES = (
    # (name, simulated target, observed, extra, expected finding)
    ("wrong route", "http://127.0.0.1:18082", {"marker": "PORTAL-FALLBACK", "upstream_reason": None}, {},
     "route.unexpected_selection"),
    ("intended route, upstream error", "http://127.0.0.1:18083", {"marker": None, "upstream_reason": "upstream_connect_failed"}, {},
     "upstream.error_observed"),
    ("upstream error on an unintended route", "http://127.0.0.1:18082", {"marker": None, "upstream_reason": "upstream_connect_failed"}, {},
     "route.unexpected_selection"),
    ("simulation and observation disagree", "http://127.0.0.1:18083", {"marker": "PORTAL-FALLBACK", "upstream_reason": None}, {},
     "evidence.inconsistent"),
    ("disk differs from serving", "http://127.0.0.1:18083", {"marker": "PORTAL-FALLBACK", "upstream_reason": None},
     {"simulation_source": "disk", "serving_unchanged_since_observation": True}, "config.file_active_divergence"),
    ("disk simulation but serving changed", "http://127.0.0.1:18083", {"marker": "PORTAL-FALLBACK", "upstream_reason": None},
     {"simulation_source": "disk", "serving_unchanged_since_observation": False}, "evidence.inconsistent"),
    ("ambiguous record", "http://127.0.0.1:18083", {"ambiguous": "method, path or host mismatch"}, {}, "evidence.ambiguous"),
    ("no observation", "http://127.0.0.1:18083", None, {}, "evidence.observation_unavailable"),
    ("restart", "http://127.0.0.1:18083", None, {"boot_changed": True}, "evidence.stale_generation"),
    ("no simulated route", None, {"marker": "API-EXPECTED", "upstream_reason": None}, {}, "evidence.malformed"),
    ("healthy", "http://127.0.0.1:18083", {"marker": "API-EXPECTED", "upstream_reason": None}, {}, None),
)


def self_test() -> int:
    intended = json.loads((DIAGNOSE / "ground-truth.json").read_text())["intended_target"]
    failures = []
    for name, target, observed, extra, want in SELF_TEST_CASES:
        got, _ = classify({"simulated": {"target": target, "match": "/api/" if target else None}, "observed": observed, "intended_target": intended, **extra})
        if got != want:
            failures.append(f"{name}: got {got!r}, want {want!r}")
    host_req = {"method": "GET", "host": "127.0.0.1:18081", "path": "/api/"}
    if not correlate({"method": "GET", "path": "/api/", "host": "other.test", "status": 200}, host_req).get("ambiguous"):
        failures.append("wrong host was correlated")
    if correlate({"method": "GET", "path": "/api/", "host": "127.0.0.1", "status": 200}, host_req).get("ambiguous"):
        failures.append("matching record was rejected")
    if failures:
        print("FAIL", *failures, sep="\n  ", file=sys.stderr)
        return 1
    print(f"PASS self-test: {len(SELF_TEST_CASES) + 2} cases")
    return 0


def check(failures: list[str], scenario: str, label: str, got, want) -> None:
    if got != want:
        failures.append(f"{scenario}: {label}: got {got!r}, want {want!r}")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--jul", help="Jul binary to exercise (Lean or Full)")
    parser.add_argument("--evidence", help="write sanitized JSON evidence here")
    parser.add_argument("--keep", action="store_true", help="keep the disposable lab directory")
    parser.add_argument("--self-test", action="store_true",
                        help="check the reference classifier against counterexamples; starts nothing")
    args = parser.parse_args()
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
    evidence: dict = {"schema": "jul.askjul.diagnose-native-evidence.v1", "kind": "native_tools_only",
                      "provider": "none", "scenarios": [], "permissions": {}, "native_regression": {}}
    started = time.monotonic()
    try:
        version = lab.run("version")
        evidence["jul_version"] = version.stdout.strip().splitlines()[0] if version.stdout else ""
        for source in ("jul.toml", "fixed.toml"):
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

        def record(sid: str, obs: dict, status: dict, sim_result: dict, t0: float, **extra) -> None:
            truth_row = next(s for s in truth["scenarios"] if s["id"] == sid)
            finding, kind = classify({"simulated": simulated(sim_result), "observed": obs["observed"],
                                      "intended_target": truth["intended_target"], **extra})
            if "simulated" in truth_row:
                check(failures, sid, "simulated", simulated(sim_result), truth_row["simulated"])
            if truth_row["observed"] is None:
                check(failures, sid, "observed", obs["observed"], None)
            else:
                for key, want in truth_row["observed"].items():
                    check(failures, sid, f"observed.{key}", (obs["observed"] or {}).get(key), want)
            check(failures, sid, "finding", finding, truth_row["expected_finding"])
            check(failures, sid, "evidence", kind, truth_row["expected_evidence"])
            evidence["scenarios"].append({
                "id": sid, "finding": finding, "evidence": kind,
                "observed": obs["observed"], "response": obs["response"],
                "file_record": {k: obs["file"].get(k) for k in ("status", "upstream_reason", "request_id")} if obs["file"] else None,
                "simulated": simulated(sim_result), "base_version": sim_result.get("base_version"),
                "serving_version_suffix": status["serving_version"][-12:], "boot_id": status["boot_id"],
                "config_state": status.get("config_state"),
                "seconds": round(time.monotonic() - t0, 3), **{k: v for k, v in extra.items() if k != "simulation_source"},
            })

        # S1: the exact /api/ location shadows the API prefix.
        t0 = time.monotonic()
        obs = observe(lab, req, "diag-s1-wrong-route")
        code, sim = lab.route_test(req)
        status1 = lab.status()
        record("S1-wrong-route", obs, status1, sim, t0)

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
        unchanged = status3["serving_version"] == status1["serving_version"]
        check(failures, "S3-file-active-divergence", "serving_version unchanged", unchanged, True)
        # Native status cannot see a file-owned divergence; the finding must not rely on it.
        check(failures, "S3-file-active-divergence", "config_state", status3.get("config_state"), "file_owned_clean")
        check(failures, "S3-file-active-divergence", "route tester follows disk",
              sim_disk.get("base_version") != sim.get("base_version"), True)
        record("S3-file-active-divergence", obs, status3, sim_disk, t0,
               simulation_source="disk", serving_unchanged_since_observation=unchanged)

        # S3b: after the file-owned reload the observation agrees with the simulation.
        t0 = time.monotonic()
        new_version = lab.reload(status3["serving_version"])
        obs = observe(lab, req, "diag-s3b-after-reload")
        code, sim = lab.route_test(req)
        record("S3b-after-reload", obs, lab.status(), sim, t0)
        evidence["native_regression"]["reload_changed_serving_version"] = new_version != status3["serving_version"]

        # S2: the intended route is selected but its upstream refuses connections.
        t0 = time.monotonic()
        lab.stop_upstream(18083)
        obs = observe(lab, req, "diag-s2-upstream-error")
        code, sim = lab.route_test(req)
        status2 = lab.status()
        record("S2-intended-route-upstream-error", obs, status2, sim, t0)

        # S4b: after a restart the process-local tail no longer holds the record.
        t0 = time.monotonic()
        lab.stop_server()
        lab.start_server()
        obs = observe(lab, req, "diag-s2-upstream-error", send=False)
        status4 = lab.status()
        boot_changed = status4["boot_id"] != status2["boot_id"]
        check(failures, "S4b-stale-after-restart", "boot_id changed", boot_changed, True)
        file_only = obs["file"]
        truth_row = next(s for s in truth["scenarios"] if s["id"] == "S4b-stale-after-restart")
        check(failures, "S4b-stale-after-restart", "file record",
              {k: (file_only or {}).get(k) for k in ("status", "upstream_reason")}, truth_row["observed_in_file_only"])
        record("S4b-stale-after-restart", obs, status4, sim, t0, boot_changed=boot_changed)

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
    if any(secret in text for secret in (lab.admin_token, lab.reader_token)):
        print("stop: refusing to write evidence containing a token", file=sys.stderr)
        return 1
    if args.evidence:
        Path(args.evidence).write_text(text + "\n")
    for row in evidence["scenarios"]:
        print(f"{row['id']:36} finding={row['finding']!s:34} evidence={row['evidence']}")
    print(f"permissions {evidence['permissions']}")
    if args.keep:
        print(f"lab kept at {lab_dir}")
    if failures:
        print("FAIL", *failures, sep="\n  ", file=sys.stderr)
        return 1
    print(f"PASS {len(evidence['scenarios'])} scenarios in {evidence['seconds']}s")
    return 0


if __name__ == "__main__":
    sys.exit(main())
