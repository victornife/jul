#!/usr/bin/env python3
"""Make repository README links usable from a release archive."""

import re
import sys
from pathlib import Path

REPOSITORY = "https://github.com/victornife/jul/blob"
BUNDLED_FILES = {
    "GOVERNANCE.md",
    "LICENSE",
    "SECURITY.md",
    "server.toml",
    "docs/effective-versions.md",
    "docs/getting-started.md",
}
LINK_TARGET = re.compile(r"(?<=\]\()[^)\s]+(?=\))")


def package_target(target, source_ref):
    source_branch_prefix = "https://github.com/victornife/jul/blob/main/"
    if target.startswith(source_branch_prefix):
        return f"{REPOSITORY}/{source_ref}/{target[len(source_branch_prefix):]}"
    if target.startswith(("#", "https://", "http://", "mailto:")):
        return target

    path, separator, suffix = target.partition("#")
    path_only, query_separator, query = path.partition("?")
    suffix = (f"?{query}" if query_separator else "") + (f"#{suffix}" if separator else "")

    if path_only in BUNDLED_FILES or path_only.startswith("docs/assets/"):
        return target
    return f"{REPOSITORY}/{source_ref}/{path_only}{suffix}"


def package_readme(readme, source_ref):
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.+_-]*", source_ref):
        raise ValueError("source ref must be a non-empty Git ref name without URL delimiters")
    text = readme.read_text(encoding="utf-8")
    marker = f"<!-- jul-release-links: {source_ref} -->"
    if marker in text:
        return
    if "<!-- jul-release-links:" in text:
        raise ValueError("README already has a different release-link source ref")
    packaged = LINK_TARGET.sub(lambda match: package_target(match.group(), source_ref), text)
    readme.write_text(f"{marker}\n{packaged}", encoding="utf-8")


def main(argv):
    if len(argv) != 3:
        raise SystemExit("usage: package-readme.py README SOURCE_REF")
    package_readme(Path(argv[1]), argv[2])


if __name__ == "__main__":
    main(sys.argv)
