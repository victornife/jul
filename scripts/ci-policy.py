#!/usr/bin/env python3
"""Select the PR checks and verify that the selected checks passed."""

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path


# Only regular-file edits in the separately validated public website or these
# repository policies qualify. Manuals, examples, generated docs and release
# inputs are covered by the full suite.
EDITORIAL_PATHS = {
    "CODE_OF_CONDUCT.md", "CONTRIBUTING.md", "website/README.md",
    "website/site.css", "website/examples.css", "website/page.html", "website/examples.html",
}
REQUIRED_CHECKS = {("coverage gate", 15368), ("codecov/patch", 254)}
ALWAYS_RUN = {
    "ci-plan", "license-check", "format", "full-tags-sync", "docs-check",
    "console", "console-e2e", "console-frontend",
}


def editorial_diff(raw):
    records = raw.split(b"\0")
    if len(records) < 3 or len(records) % 2 == 0 or records[-1]:
        return False

    for header, path in zip(records[:-1:2], records[1::2]):
        # Disable rename detection before obtaining this diff so a move out of
        # product code is visible as a deletion and never looks like text.
        if not re.fullmatch(rb":100644 100644 [0-9a-f]+ [0-9a-f]+ M", header):
            return False
        if os.fsdecode(path) not in EDITORIAL_PATHS:
            return False
    return True


def rules_enforce_checks(rules):
    if not isinstance(rules, list):
        return False
    checks = {
        (check.get("context"), check.get("integration_id"))
        for rule in rules if rule.get("type") == "required_status_checks"
        for check in rule.get("parameters", {}).get("required_status_checks", [])
    }
    return REQUIRED_CHECKS <= checks


def review_diff_is_editorial(repository, base, head):
    # Specialist workflow path filters use the PR's three-dot diff. An edit
    # already present in the updated base can disappear from the merge diff.
    comparison = json.loads(subprocess.check_output(
        ["gh", "api", f"repos/{repository}/compare/{base}...{head}?per_page=1"], timeout=15,
    ))
    files = comparison.get("files")
    return isinstance(files, list) and 0 < len(files) <= len(EDITORIAL_PATHS) and all(
        file.get("status") == "modified" and file.get("filename") in EDITORIAL_PATHS
        for file in files
    )


def git(*args):
    return subprocess.check_output(["git", *args], timeout=15)


def plan():
    if os.environ.get("GITHUB_EVENT_NAME") != "pull_request" or os.environ.get("GITHUB_BASE_REF") != "main":
        return "full", "full", "full suite for this event or target branch"

    try:
        # Match both parents to the event so queued or superseded runs cannot
        # classify a different revision using a stale moving branch name.
        merge, base, head = git("rev-list", "--parents", "-n", "1", "HEAD").decode().split()
        if (merge, base, head) != tuple(os.environ[key] for key in ("GITHUB_SHA", "CI_BASE_SHA", "CI_HEAD_SHA")):
            return "full", "full", "merge parents differ from the event"
        changes = git("diff", "--raw", "--no-renames", "--no-ext-diff", "-z", base, merge, "--")
        if not editorial_diff(changes):
            return "full", "full", "the diff needs full validation"
    except (OSError, KeyError, ValueError, subprocess.SubprocessError):
        return "full", "full", "the merge diff could not be verified"

    if os.environ.get("CI_FORCE_FULL") == "true":
        return "editorial", "full", "full validation requested by label"
    try:
        repository = os.environ["GITHUB_REPOSITORY"]
        rules = json.loads(subprocess.check_output(
            ["gh", "api", f"repos/{repository}/rules/branches/main"], timeout=15,
        ))
        protected = rules_enforce_checks(rules)
    except (OSError, KeyError, ValueError, TypeError, AttributeError, subprocess.SubprocessError):
        protected = False
    if not protected:
        return "editorial", "full", "coverage gate and Codecov must both be required by their GitHub Apps"
    try:
        if review_diff_is_editorial(repository, base, head):
            return "editorial", "editorial", "verified editorial diff and required checks"
    except (OSError, ValueError, TypeError, AttributeError, subprocess.SubprocessError):
        pass
    return "full", "full", "the pull request diff does not qualify for editorial validation"


def check_results(results):
    mode = results.get("ci-plan", {}).get("outputs", {}).get("mode")
    if mode not in {"editorial", "full"}:
        return ["CI did not publish a valid check plan"]
    if missing := ALWAYS_RUN - results.keys():
        return [f"{job}: missing CI result" for job in sorted(missing)]
    errors = []
    for job, result in results.items():
        expected = "success" if mode == "full" or job in ALWAYS_RUN else "skipped"
        if result.get("result") != expected:
            errors.append(f"{job}: expected {expected}, got {result.get('result', 'missing')}")
    return errors


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["plan", "gate"])
    if parser.parse_args().command == "gate":
        errors = check_results(json.load(sys.stdin))
        for error in errors:
            print(f"::error::{error}")
        if errors:
            return 1
        print("Every selected check passed.")
        return 0

    scope, mode, reason = plan()
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as out:
        print(f"scope={scope}\nmode={mode}", file=out)
    print(f"CI plan: {scope} changes, {mode} validation ({reason})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
