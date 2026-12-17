#!/usr/bin/env python3
"""Generate the deterministic, curated Ask Jul corpus Go source."""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SELECTION = ROOT / "internal/askjul/corpus/selection.toml"
OUTPUT = ROOT / "internal/docscorpus/corpus_generated.go"
MAX_CORPUS_BYTES = 512 * 1024
MAX_TOPIC_BYTES = 24 * 1024


def heading_slug(heading: str) -> str:
    value = re.sub(r"<[^>]*>", "", heading.lower())
    value = value.replace("`", "")
    value = re.sub(r"[^\w -]", "", value)
    return re.sub(r"\s+", "-", value.strip())


FENCE = re.compile(r"^\s{0,3}(`{3,}|~{3,})")
HEADING = re.compile(r"^(#{1,6})\s+(.+?)\s*#*\s*$")
MIN_INTRO_BYTES = 160


def read_lines(source_path: str) -> list[str]:
    path = (ROOT / source_path).resolve()
    if ROOT not in path.parents or not path.is_file():
        raise ValueError(f"source is outside repository or missing: {source_path}")
    return path.read_text(encoding="utf-8").replace("\r\n", "\n").splitlines()


def headings(lines: list[str]) -> list[tuple[int, int, str]]:
    """Return (line index, level, text) for headings outside fenced code."""
    out: list[tuple[int, int, str]] = []
    fence: str | None = None
    for index, line in enumerate(lines):
        marker = FENCE.match(line)
        if marker:
            token = marker.group(1)
            if fence is None:
                fence = token[0] * 3
            elif token.startswith(fence):
                fence = None
            continue
        if fence is not None:
            continue
        match = HEADING.match(line)
        if match:
            out.append((index, len(match.group(1)), match.group(2).strip()))
    return out


def section_end(heads: list[tuple[int, int, str]], start: int, level: int, total: int) -> int:
    for index, head_level, _ in heads:
        if index > start and head_level <= level:
            return index
    return total


def render(lines: list[str], start: int, end: int, label: str) -> str:
    section = "\n".join(lines[start:end]).strip() + "\n"
    if len(section.encode("utf-8")) > MAX_TOPIC_BYTES:
        raise ValueError(f"topic exceeds {MAX_TOPIC_BYTES} bytes: {label}")
    return section


def extract_section(source_path: str, heading: str) -> str:
    lines = read_lines(source_path)
    heads = headings(lines)
    for index, level, text in heads:
        if text == heading:
            end = section_end(heads, index, level, len(lines))
            return render(lines, index, end, f"{source_path}#{heading_slug(heading)}")
    raise ValueError(f"heading not found: {source_path}#{heading_slug(heading)}")


def topic_id_from(prefix: str, heading: str) -> str:
    slug = re.sub(r"[^a-z0-9]+", "-", heading_slug(heading).replace("_", "-")).strip("-")
    value = f"{prefix}-{slug}" if slug else prefix
    return value[:64].rstrip("-")


def document_sections(document: dict[str, object], explicit: set[str]) -> list[dict[str, object]]:
    """Split one document into leaf sections that each fit MAX_TOPIC_BYTES.

    A section is emitted whole when it fits and contains no explicitly curated
    heading; otherwise its introduction and each child section are emitted
    separately. Explicit headings are owned by their [[topics]] entry.
    """
    source = str(document["source"])
    lines = read_lines(source)
    heads = headings(lines)
    excluded = set(document.get("exclude", []))
    overrides: dict[str, list[str]] = dict(document.get("section_capabilities", {}))
    base_capabilities = list(document.get("capabilities", []))
    # Sections named in `split` are emitted as their introduction and child
    # sections even when they fit, so a focused subsection, not a whole
    # chapter, competes for the per-answer source budget.
    split = set(document.get("split", []))
    out: list[dict[str, object]] = []

    def emit(start: int, end: int, heading: str, capabilities: list[str]) -> None:
        out.append({
            "source": source,
            "heading": heading,
            "capabilities": sorted(set(capabilities)),
            "content": render(lines, start, end, f"{source}#{heading_slug(heading)}"),
        })

    def visit(start: int, end: int, level: int, heading: str, capabilities: list[str]) -> None:
        inner = [h for h in heads if start < h[0] < end]
        if not inner and start == 0 and level == 0:
            raise ValueError(f"document has no headings: {source}")
        fits = len("\n".join(lines[start:end]).encode("utf-8")) <= MAX_TOPIC_BYTES and heading not in split
        holds_explicit = any(text in explicit for _, _, text in inner)
        if level > 0 and fits and not holds_explicit:
            emit(start, end, heading, capabilities)
            return
        if not inner:
            emit(start, end, heading, capabilities)
            return
        child_level = min(h[1] for h in inner)
        children = [h for h in inner if h[1] == child_level]
        intro_end = children[0][0]
        intro_text = "\n".join(line for line in lines[start:intro_end] if not HEADING.match(line)).strip()
        if heading and len(intro_text.encode("utf-8")) >= MIN_INTRO_BYTES:
            emit(start, intro_end, heading, capabilities)
        for index, child, text in children:
            if text in excluded or text in explicit:
                continue
            child_end = section_end(heads, index, child, end)
            visit(index, child_end, child, text, capabilities + overrides.get(text, []))

    known = {text for _, _, text in heads}
    unknown = (excluded | set(overrides) | split) - known
    if unknown:
        raise ValueError(f"{source}: exclude/split/section_capabilities name unknown headings: {sorted(unknown)}")
    title = next((text for _, level, text in heads if level == 1), "")
    visit(0, len(lines), 0, title, base_capabilities)
    return out


def topic_record(topic_id: str, source: str, heading: str, capabilities: list[str], content: str) -> dict[str, object]:
    content_bytes = content.encode("utf-8")
    anchor = heading_slug(heading)
    if not re.fullmatch(r"[a-z0-9_-]{1,128}", anchor):
        raise ValueError(f"heading does not produce a portable anchor: {source}#{anchor}")
    return {
        "id": topic_id,
        "source": source,
        "anchor": anchor,
        "heading": heading,
        "capabilities": sorted(capabilities),
        "sha256": hashlib.sha256(content_bytes).hexdigest(),
        "content": content,
    }


def generated_source() -> bytes:
    selection = tomllib.loads(SELECTION.read_text(encoding="utf-8"))
    topics: list[dict[str, object]] = []
    seen_topics: set[str] = set()
    explicit_headings: dict[str, set[str]] = {}
    for item in sorted(selection.get("topics", []), key=lambda x: x["id"]):
        topic_id = item["id"]
        if topic_id in seen_topics:
            raise ValueError(f"duplicate topic id: {topic_id}")
        seen_topics.add(topic_id)
        explicit_headings.setdefault(item["source"], set()).add(item["heading"])
        content = extract_section(item["source"], item["heading"])
        topics.append(topic_record(topic_id, item["source"], item["heading"], item.get("capabilities", []), content))

    for document in selection.get("documents", []):
        prefix = document["prefix"]
        if not re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", prefix):
            raise ValueError(f"invalid document prefix: {prefix}")
        for section in document_sections(document, explicit_headings.get(document["source"], set())):
            base = topic_id_from(prefix, str(section["heading"]))
            topic_id, suffix = base, 2
            while topic_id in seen_topics:
                topic_id = f"{base[:60]}-{suffix}"
                suffix += 1
            seen_topics.add(topic_id)
            topics.append(topic_record(topic_id, str(section["source"]), str(section["heading"]),
                                       list(section["capabilities"]), str(section["content"])))

    topics.sort(key=lambda topic: str(topic["id"]))
    total_bytes = sum(len(str(topic["content"]).encode("utf-8")) for topic in topics)

    questions: list[dict[str, object]] = []
    seen_questions: set[str] = set()
    for item in sorted(selection.get("questions", []), key=lambda x: x["id"]):
        question_id = item["id"]
        if question_id in seen_questions:
            raise ValueError(f"duplicate question id: {question_id}")
        seen_questions.add(question_id)
        if not item["topics"] or any(topic_id not in seen_topics for topic_id in item["topics"]):
            raise ValueError(f"question has an unknown or empty topic set: {question_id}")
        questions.append(
            {
                "id": question_id,
                "text": item["text"],
                "topics": item["topics"],
                "keywords": item["keywords"],
                "capabilities": sorted(item.get("capabilities", [])),
            }
        )

    if total_bytes > MAX_CORPUS_BYTES:
        raise ValueError(f"corpus exceeds {MAX_CORPUS_BYTES} bytes: {total_bytes}")
    payload = json.dumps(
        {"format_version": 1, "topics": topics, "questions": questions},
        ensure_ascii=True,
        separators=(",", ":"),
        sort_keys=True,
    )
    quoted = json.dumps(payload, ensure_ascii=True)
    source = (
        "// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>\n"
        "// SPDX-License-Identifier: agpl\n\n"
        "// Code generated by scripts/generate-askjul-corpus.py; DO NOT EDIT.\n"
        "//go:build askjul || mcp\n\n"
        "package docscorpus\n\n"
        f"const generatedCorpusJSON = {quoted}\n"
    )
    return source.encode("utf-8")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--check", action="store_true", help="fail if generated source is stale")
    args = parser.parse_args()
    try:
        output = generated_source()
    except (OSError, ValueError, tomllib.TOMLDecodeError) as exc:
        print(f"askjul corpus generation failed: {exc}", file=sys.stderr)
        return 1
    if args.check:
        if not OUTPUT.exists() or OUTPUT.read_bytes() != output:
            print(f"{OUTPUT.relative_to(ROOT)} is stale; run make askjul-corpus-generate", file=sys.stderr)
            return 1
        return 0
    OUTPUT.write_bytes(output)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
