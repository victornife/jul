#!/usr/bin/env python3
"""Enforce the Ask Jul statement coverage floor across Go test binaries."""
import argparse
from pathlib import Path


def score(profile):
    lines = iter(profile.splitlines())
    if next(lines, "") not in {"mode: set", "mode: count", "mode: atomic"}:
        raise ValueError("invalid Go coverage profile header")
    blocks = {}
    for line in lines:
        span, statements, count = line.rsplit(" ", 2)
        if not span.startswith("jul/internal/askjul/"):
            continue
        statements, count = int(statements), int(count)
        if statements < 0 or count < 0:
            raise ValueError(f"invalid coverage record: {line}")
        if span in blocks and blocks[span][0] != statements:
            raise ValueError(f"conflicting statement counts for {span}")
        blocks[span] = (statements, count > 0 or blocks.get(span, (0, False))[1])
    total = sum(statements for statements, _ in blocks.values())
    if not total:
        raise ValueError("no Ask Jul statements in coverage profile")
    covered = sum(statements for statements, hit in blocks.values() if hit)
    return covered, total


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", type=Path)
    args = parser.parse_args()
    covered, total = score(args.profile.read_text(encoding="utf-8"))
    print(f"internal/askjul coverage: {covered}/{total} = {100 * covered / total:.4f}% (floor: 90%)")
    return 0 if covered * 100 >= 90 * total else 1


if __name__ == "__main__":
    raise SystemExit(main())
