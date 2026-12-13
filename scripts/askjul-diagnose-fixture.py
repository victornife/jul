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
source: the access record has a status and upstream reason but names no route
or upstream (G3), so it cannot establish the target. "tail+fixture_marker"
adds the lab-only response marker, which stands in for a target-identifying
source that Jul does not have yet.

It exits non-zero on any mismatch. The evidence file holds no token, and the
lab path is replaced by $LAB.
"""

from __future__ import annotations

import argparse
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
TARGET_BY_FAMILY = {family: target for target, family in TARGET_MARKER_FAMILY.items()}
SOURCE_PROFILES = ("tail", "tail+fixture_marker")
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
        self.env = dict(lab_env(os.environ), FIXTURE_ADMIN_TOKEN=self.admin_token,
                        FIXTURE_READER_TOKEN=self.reader_token)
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
    return isinstance(sim, dict) and bool(sim.get("match")) and sim.get("target") in TARGET_MARKER_FAMILY


def classify(c: dict) -> tuple[str | None, str]:
    """Reference classifier for the draft finding contract (docs/specs/ask-jul-diagnose.md).

    It consumes only native facts and is the oracle the #792 implementation must
    reproduce; it is not shipped product code. ``simulated`` is the serving
    simulation; ``disk_simulated`` is present only when the file on disk was
    simulated separately. Every available observation must agree, and a fact a
    source does not carry (such as an absent marker) never counts as agreement.
    Divergence needs two valid simulations and is reported with or without a
    request record; an empty or failed result on either side is malformed. The tail-only pilot has no authorized read-only disk
    simulation, so it defers that case (A3).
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
        if not valid_simulation(sim):
            # No route was simulated, so no routing conclusion is supported.
            return "evidence.malformed", "unknown"
        if any(not isinstance(o.get("status"), int) for o in observations):
            return "evidence.malformed", "unknown"
        if len({o["status"] for o in observations}) != 1:
            return "evidence.inconsistent", "observations_disagree"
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


def simulation_intent(sim: dict, intended: str) -> str | None:
    if not sim.get("target"):
        return None
    return "matches" if sim["target"] == intended else "differs"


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
    # The access record names no route or upstream (G3), so it carries no target.
    return {"source": "access_log.tail", "status": tail.get("status"), "upstream_reason": tail.get("upstream_reason")}


def marker_observation(response: dict) -> dict:
    """The lab-only response marker; it names a target only when an upstream answered."""
    family = (response.get("marker") or "").split("-")[0]
    return {"source": "fixture.response_marker", "status": response["status"],
            "target": TARGET_BY_FAMILY.get(family)}


def observations_for(obs: dict, profile: str) -> list[dict] | None:
    # The Jul-owned record anchors correlation in both profiles.
    if obs["observed"] is None:
        return None
    items = [obs["observed"]]
    if profile == "tail+fixture_marker" and obs["response"] is not None and not obs["observed"].get("ambiguous"):
        items.append(marker_observation(obs["response"]))
    return items


def observe(lab: Lab, req: dict, request_id: str, *, send: bool = True) -> dict:
    response = lab.send(req, request_id) if send else None
    tail = lab.tail_record(request_id)
    return {"response": response, "tail": tail, "file": lab.file_record(request_id),
            "observed": correlate(tail, req)}


API = "http://127.0.0.1:18083"
PORTAL = "http://127.0.0.1:18082"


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
)


# Native checks a finding may recommend under the pilot's read permissions.
NEXT_CHECK_APIS = {"GET /api/v1/status": "status:read", "GET /api/observability/logs": "observability:read"}
NEXT_CHECK_COMMANDS = {"jul status": "status:read"}


def next_check_problems(text: str) -> list[str]:
    """A next check must be runnable by the diagnosing operator on a shipped build."""
    problems = [f"unsupported API {api}" for api in re.findall(r"\b(?:GET|POST|PUT|PATCH|DELETE) /api/\S+", text)
                if api.rstrip(".,;)") not in NEXT_CHECK_APIS]
    problems += [f"unsupported command {cmd}" for cmd in re.findall(r"\bjul [a-z-]+", text)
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
    if failures:
        print("FAIL", *failures, sep="\n  ", file=sys.stderr)
        return 1
    print(f"PASS self-test: {len(SELF_TEST_CASES) + 7} cases, next checks for {len(truth['scenarios'])} scenarios")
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
    evidence: dict = {"schema": "jul.askjul.diagnose-native-evidence.v2", "kind": "native_tools_only",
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

        def record(sid: str, obs: dict, status: dict, sim_result: dict, t0: float, *,
                   disk_result: dict | None = None, boot_changed: bool = False) -> None:
            truth_row = next(s for s in truth["scenarios"] if s["id"] == sid)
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
            intent = simulation_intent(serving_sim, truth["intended_target"])
            check(failures, sid, "simulation_intent", intent, truth_row.get("simulation_intent"))
            findings = {}
            for profile in SOURCE_PROFILES:
                finding, kind = classify({"simulated": serving_sim, "disk_simulated": disk_sim,
                                          "observations": observations_for(obs, profile),
                                          "intended_target": truth["intended_target"], "boot_changed": boot_changed})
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
                "seconds": round(time.monotonic() - t0, 3),
            })

        # S1: the exact /api/ location shadows the API prefix.
        t0 = time.monotonic()
        obs = observe(lab, req, "diag-s1-wrong-route")
        code, sim = lab.route_test(req)
        status1 = lab.status()
        # Regression: a caller's token file or token must never reach the lab CLI.
        poisoned = {"JUL_TOKEN_FILE": str(lab.lab / "operator-token-must-not-be-read"), "JUL_TOKEN": "operator-token",
                    "JUL_ENDPOINT": "https://operator.invalid"}
        check(failures, "setup", "caller JUL_TOKEN_FILE/JUL_TOKEN/JUL_ENDPOINT ignored",
              lab.cli_status(poisoned).get("serving_version"), status1["serving_version"])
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
        # The S1 finding's recorded target, compared with a fresh status read.
        check(failures, "S3-file-active-divergence", "S1 target currency", target_currency(status1, lab.cli_status()), "current")
        # Native status cannot see a file-owned divergence; the finding must not rely on it.
        check(failures, "S3-file-active-divergence", "config_state", status3.get("config_state"), "file_owned_clean")
        check(failures, "S3-file-active-divergence", "route tester follows disk",
              sim_disk.get("base_version") != sim.get("base_version"), True)
        # The S1 simulation was taken while the disk matched serving, and serving
        # has not changed since, so it stands for the serving simulation (G1).
        record("S3-file-active-divergence", obs, status3, sim, t0, disk_result=sim_disk)

        # S3b: after the file-owned reload the observation agrees with the simulation.
        t0 = time.monotonic()
        new_version = lab.reload(status3["serving_version"])
        obs = observe(lab, req, "diag-s3b-after-reload")
        code, sim = lab.route_test(req)
        status3b = lab.status()
        check(failures, "S3b-after-reload", "S3 target currency", target_currency(status3, lab.cli_status()), "superseded")
        record("S3b-after-reload", obs, status3b, sim, t0)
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
        check(failures, "S4b-stale-after-restart", "S2 target currency", target_currency(status2, lab.cli_status()), "superseded")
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
        tail, marker = (row["findings"][p]["finding"] for p in SOURCE_PROFILES)
        print(f"{row['id']:34} tail={tail!s:30} tail+marker={marker}")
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
