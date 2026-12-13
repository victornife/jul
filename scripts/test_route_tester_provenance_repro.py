#!/usr/bin/env python3
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
"""Early-failure test for the #807 Route Tester reproduction script.

The script starts two upstreams before it runs Jul. A failure at any later step
must stop every child it started and remove its lab directory.

Run with: python3 scripts/test_route_tester_provenance_repro.py
"""

import os
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
REPRO = ROOT / "docs" / "reviews" / "evidence" / "2026-12-13-807" / "repro.sh"

# Stands in for `python3 -m http.server`: records its PID, then stays alive
# like an upstream would.
FAKE_PYTHON = """#!/bin/sh
echo $$ >> "$PIDLOG"
exec sleep 300
"""

# Fails at `jul version-key init`, once both upstreams have had time to start.
FAKE_JUL = """#!/bin/sh
sleep 0.5
echo "version-key init failed" >&2
exit 7
"""


def alive(pid: int) -> bool:
    try:
        stat = Path(f"/proc/{pid}/stat").read_text()
    except FileNotFoundError:
        return False
    except OSError:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        return True
    return stat.rsplit(")", 1)[1].split()[0] != "Z"


def write_exec(path: Path, body: str) -> None:
    path.write_text(body)
    path.chmod(0o755)


def test_setup_failure_stops_children_and_removes_lab() -> None:
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        bin_dir, tmpdir, repo = work / "bin", work / "tmp", work / "repo"
        for d in (bin_dir, tmpdir, repo / "portal", repo / "api"):
            d.mkdir(parents=True)
        for name in ("jul.toml", "fixed.toml"):
            (repo / name).write_text('[[servers]]\nlisten = "127.0.0.1:18081"\n')
        write_exec(bin_dir / "python3", FAKE_PYTHON)
        write_exec(bin_dir / "jul", FAKE_JUL)
        pidlog = work / "pids"
        env = dict(
            os.environ,
            PATH=f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            PIDLOG=str(pidlog),
            REPO=str(repo),
            TMPDIR=str(tmpdir),
        )
        pids: list[int] = []
        try:
            proc = subprocess.run(
                ["bash", str(REPRO), str(bin_dir / "jul"), str(work / "out")],
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            pids = [int(p) for p in pidlog.read_text().split()] if pidlog.exists() else []
            assert proc.returncode == 7, f"exit {proc.returncode}: {proc.stderr}"
            assert len(pids) == 2, f"expected both upstreams to start, got {pids}"
            deadline = time.monotonic() + 5
            while any(alive(p) for p in pids) and time.monotonic() < deadline:
                time.sleep(0.05)
            survivors = [p for p in pids if alive(p)]
            assert not survivors, f"children left running: {survivors}"
            leftover = list(tmpdir.iterdir())
            assert not leftover, f"lab directory left behind: {leftover}"
        finally:
            for p in pids:
                try:
                    os.kill(p, 9)
                except ProcessLookupError:
                    pass


def main() -> int:
    if os.name != "posix":
        print("SKIP: the reproduction script needs a POSIX shell")
        return 0
    test_setup_failure_stops_children_and_removes_lab()
    print("PASS: test_setup_failure_stops_children_and_removes_lab")
    return 0


if __name__ == "__main__":
    sys.exit(main())
