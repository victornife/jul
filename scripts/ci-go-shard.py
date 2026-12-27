#!/usr/bin/env python3
"""Assign each go list package to one CI shard."""

import argparse
import json
from pathlib import Path
import re
import sys


# Package elapsed seconds from PR #860's full race run. These estimates only
# affect placement. New packages are included with the default weight.
RACE_SECONDS = {
    "jul/internal/app": 784,
    "jul/internal/plugins": 465,
    "jul/internal/waf": 335,
    "jul/internal/server": 201,
    "jul/scripts/inspection-assessment": 170,
    "jul/internal/admin": 74,
    "jul/cmd/jul": 73,
}


# Weighting only. The fuzz harness still compiles every Go test package and
# discovers its actual targets with go test -list.
NONSPACE = re.compile(r"\S")
FUZZ_DECLARATION = re.compile(r"(?m)^[ \t]*func[ \t]+Fuzz[A-Z0-9_]\w*[ \t]*\(")


def package_weights(stream, suite):
    decoder = json.JSONDecoder()
    packages = {}
    document = stream.read()
    index = 0
    while index < len(document):
        match = NONSPACE.search(document, index)
        if not match:
            break
        package, index = decoder.raw_decode(document, match.start())
        name = package["ImportPath"]
        if name in packages:
            raise ValueError(f"duplicate package {name}")
        sources = package.get("TestGoFiles", []) + package.get("XTestGoFiles", [])
        if suite == "fuzz":
            directory = Path(package["Dir"])
            hits = sum(len(FUZZ_DECLARATION.findall((directory / file).read_text())) for file in sources)
            # Weight target-bearing packages primarily by the 20s test budget.
            # File count only approximates discovery and compilation overhead.
            packages[name] = (hits, 2 + min(10, len(sources) // 10))
        else:
            packages[name] = RACE_SECONDS.get(name, 1 + len(sources))
    return packages


def assign(packages, count):
    shards = [[] for _ in range(count)]
    totals = [0] * count
    for package, weight in sorted(packages.items(), key=lambda entry: (-entry[1], entry[0])):
        index = min(range(count), key=lambda candidate: totals[candidate])
        shards[index].append(package)
        totals[index] += weight
    return shards


def assign_fuzz(packages, count):
    shards = [[] for _ in range(count)]
    targets = [0] * count
    discovery = [0] * count
    for name, (hits, cost) in sorted(packages.items(), key=lambda entry: (entry[1], entry[0]), reverse=True):
        if hits:
            index = min(range(count), key=lambda candidate: (targets[candidate], discovery[candidate]))
        else:
            index = min(range(count), key=lambda candidate: 20 * targets[candidate] + discovery[candidate])
        targets[index] += hits
        discovery[index] += cost
        shards[index].append(name)
    return shards


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("suite", choices=["race", "fuzz"])
    parser.add_argument("index", type=int)
    parser.add_argument("count", type=int)
    args = parser.parse_args()
    if not 1 <= args.index <= args.count:
        parser.error("shard index must be between 1 and the shard count")

    try:
        packages = package_weights(sys.stdin, args.suite)
    except (OSError, KeyError, ValueError) as error:
        parser.error(str(error))

    if len(packages) < args.count:
        parser.error("package discovery returned fewer packages than shards")
    assign_packages = assign_fuzz if args.suite == "fuzz" else assign
    print("\n".join(assign_packages(packages, args.count)[args.index - 1]))


if __name__ == "__main__":
    main()
