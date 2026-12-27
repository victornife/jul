#!/usr/bin/env python3
"""Assign each go list package to one CI shard."""

import argparse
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


def assign(packages, count):
    shards = [[] for _ in range(count)]
    totals = [0] * count
    for package, weight in sorted(packages.items(), key=lambda entry: (-entry[1], entry[0])):
        index = min(range(count), key=lambda candidate: totals[candidate])
        shards[index].append(package)
        totals[index] += weight
    return shards


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("suite", choices=["race", "fuzz"])
    parser.add_argument("index", type=int)
    parser.add_argument("count", type=int)
    args = parser.parse_args()
    if not 1 <= args.index <= args.count:
        parser.error("shard index must be between 1 and the shard count")

    packages = {}
    for line in sys.stdin:
        package, test_files, external_test_files = line.split()
        if package in packages:
            parser.error(f"duplicate package {package}")
        # Splitting by test-file count spreads fuzz target discovery across
        # runners. Target discovery still runs for every package.
        files = 1 + int(test_files) + int(external_test_files)
        packages[package] = RACE_SECONDS.get(package, files) if args.suite == "race" else files

    if len(packages) < args.count:
        parser.error("package discovery returned fewer packages than shards")
    print("\n".join(assign(packages, args.count)[args.index - 1]))


if __name__ == "__main__":
    main()
