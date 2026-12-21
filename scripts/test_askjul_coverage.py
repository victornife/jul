# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

import contextlib
import copy
import io
from pathlib import Path
import runpy
import sys
import tempfile
import unittest
from unittest import mock

import yaml

SCRIPT = Path(__file__).with_name("askjul-coverage.py")
COVERAGE = runpy.run_path(str(SCRIPT))
OWNERS = COVERAGE["load_owners"]()
MANIFEST = yaml.safe_load(COVERAGE["MANIFEST"].read_text(encoding="utf-8"))


def family(manifest, family_id):
    return next(item for item in manifest["families"] if item["id"] == family_id)


class CoverageCheckTest(unittest.TestCase):
    def check(self, mutate=None, owners=OWNERS):
        manifest = copy.deepcopy(MANIFEST)
        if mutate:
            mutate(manifest)
        return COVERAGE["check"](manifest, owners)

    def assertFails(self, errors, fragment):
        self.assertTrue(any(fragment in error for error in errors), f"{fragment!r} not in {errors}")

    def test_repository_manifest_passes(self):
        self.assertEqual(self.check(), [])

    def test_new_feature_row_needs_a_family(self):
        owners = copy.copy(OWNERS)
        owners.features = {**OWNERS.features, "NEW-1": {"id": "NEW-1", "doc": "cache.md", "tags": ["core"]}}
        self.assertFails(self.check(owners=owners), "feature NEW-1 in docs/feature-status.yaml has no coverage family")

    def test_feature_in_two_families_fails(self):
        self.assertFails(self.check(lambda m: family(m, "waf")["features"].append("core-cache")),
                         "feature core-cache is already in family caching")

    def test_new_build_capability_needs_a_family(self):
        owners = copy.copy(OWNERS)
        owners.capabilities = OWNERS.capabilities | {"quic_v2"}
        self.assertFails(self.check(owners=owners), "'quic_v2' is not mapped to any coverage family")

    def test_stale_topic_fails(self):
        self.assertFails(self.check(lambda m: family(m, "caching")["topics"].append("cache-removed-section")),
                         "'cache-removed-section' matches no embedded source")

    def test_ungated_topic_in_gated_family_is_false_availability(self):
        errors = self.check(lambda m: family(m, "waf")["topics"].append("cache-configuration"))
        self.assertFails(errors, "topic cache-configuration omits required capability ['waf']")

    def test_ungated_section_of_gated_document_fails(self):
        owners = copy.copy(OWNERS)
        topic = {**OWNERS.topics["waf-modes"], "id": "waf-new-section", "capabilities": []}
        owners.topics = {**OWNERS.topics, "waf-new-section": topic}
        self.assertFails(self.check(owners=owners), "embedded section waf-new-section of docs/waf.md is not gated")

    def test_qualified_gated_explain_needs_lean_and_full_cases(self):
        def lean_only(manifest):
            family(manifest, "waf")["explain"]["cases"] = ["waf-location-lean"]
        self.assertFails(self.check(lean_only), "needs a full-build case that is grounded")

        def full_only(manifest):
            family(manifest, "waf")["explain"]["cases"] = ["waf-location-full"]
        self.assertFails(self.check(full_only), "needs a Lean case reporting ['waf'] as missing")

    def test_unrelated_case_is_not_family_evidence(self):
        def mutate(manifest):
            family(manifest, "caching")["explain"]["cases"] = ["upstreams-follow-up"]
        errors = self.check(mutate)
        self.assertFails(errors, "family caching explain: case upstreams-follow-up cites none of the family's topics")

    def test_unsupported_case_uses_only_relevant_capability_evidence(self):
        case_type = COVERAGE["Case"]
        turn_type = COVERAGE["Turn"]

        def errors_for(missing):
            owners = copy.copy(OWNERS)
            owners.cases = {
                **OWNERS.cases,
                "waf-capability-only": case_type(
                    "waf-capability-only", "open_cases", "lean",
                    [turn_type("unsupported", {"build-capabilities"}, set(missing))],
                ),
            }

            def mutate(manifest):
                entry = family(manifest, "waf")["explain"]
                entry["level"] = "partial"
                entry["note"] = "Capability-only unsupported result."
                entry["cases"] = ["waf-capability-only"]

            return self.check(mutate, owners)

        self.assertEqual(errors_for({"waf"}), [])
        self.assertFails(errors_for({"acme"}), "case waf-capability-only cites none of the family's topics")

    def test_required_capability_cannot_be_downgraded_to_optional(self):
        def downgrade(manifest):
            waf = family(manifest, "waf")
            waf["requires"], waf["optional"] = [], ["waf", "console"]
        errors = self.check(downgrade)
        self.assertFails(errors, "family waf: every feature needs 'waf', so the family must require it")

        def both(manifest):
            family(manifest, "waf")["optional"].append("waf")
        self.assertFails(self.check(both), "capability 'waf' is both required and optional")

        def overclaim(manifest):
            family(manifest, "caching")["requires"] = ["console"]
        self.assertFails(self.check(overclaim), "family caching: requires 'console', which not every feature row")

    def test_any_of_and_console_tags_gate_nothing_in_particular(self):
        gate = COVERAGE["feature_gate"]
        self.assertEqual(gate({"tags": ["waf", "console"]}), {"waf"})
        self.assertEqual(gate({"tags": ["console"]}), {"console"})
        self.assertEqual(gate({"tags": ["brotli", "zstd"]}), set())
        self.assertEqual(gate({"tags": ["core"]}), set())

    def test_qualified_explain_needs_follow_up_and_switch_conversations(self):
        def standalone_only(manifest):
            family(manifest, "caching")["explain"]["cases"] = ["cache-why-not-served", "cache-bypass-meaning"]
        errors = self.check(standalone_only)
        self.assertFails(errors, "family caching explain: qualified explain needs a conversation case whose follow-up")
        self.assertFails(errors, "family caching explain: qualified explain needs a conversation case that switches")

        def follow_up_only(manifest):
            family(manifest, "caching")["explain"]["cases"] = ["cache-bypass-follow-up"]
        errors = self.check(follow_up_only)
        self.assertFalse(any("follow-up stays" in error for error in errors), errors)
        self.assertFails(errors, "family caching explain: qualified explain needs a conversation case that switches")

    def test_core_conversations_cannot_be_qualified_by_only_one_profile(self):
        for family_id, case_id, scope in (
            ("routes", "routes-follow-up-test-full", "follow-up"),
            ("upstreams", "upstreams-switch-from-routes-full", "switches"),
            ("config-lifecycle", "lifecycle-switch-from-cache-full", "switches"),
        ):
            with self.subTest(family=family_id):
                def mutate(manifest):
                    family(manifest, family_id)["explain"]["cases"].remove(case_id)
                errors = self.check(mutate)
                self.assertTrue(any(f"family {family_id} explain:" in error and
                                    scope in error and "(full)" in error
                                    for error in errors), errors)

    def test_conversation_cases_load_every_turn(self):
        case = OWNERS.cases["cache-bypass-follow-up"]
        self.assertEqual((case.kind, case.build), ("conversation_cases", "any"))
        self.assertGreaterEqual(len(case.turns), 3)
        self.assertIn("cache-observed-decisions", set().union(*(t.sources for t in case.turns)))

    def test_unknown_case_and_level(self):
        def mutate(manifest):
            family(manifest, "caching")["explain"]["cases"].append("cache-not-written")
            family(manifest, "tls")["diagnose"]["level"] = "beta"
        errors = self.check(mutate)
        self.assertFails(errors, "evaluation case cache-not-written does not exist")
        self.assertFails(errors, "level 'beta' is not one of")

    def test_partial_needs_evidence_and_note(self):
        def mutate(manifest):
            family(manifest, "routes")["propose"] = {"level": "partial"}
        errors = self.check(mutate)
        self.assertFails(errors, "family routes propose: partial needs an evidence link")
        self.assertFails(errors, "family routes propose: partial needs a note")

    def test_unknown_surfaces_fail(self):
        def mutate(manifest):
            family(manifest, "caching")["surfaces"]["cli"].append("jul cache warm")
            family(manifest, "caching")["surfaces"]["api"].append("/api/v1/cache/warm")
        errors = self.check(mutate)
        self.assertFails(errors, "CLI surface 'jul cache warm' is not a command")
        self.assertFails(errors, "API surface /api/v1/cache/warm is not in docs/generated/openapi.json")

    def test_structural_errors(self):
        def mutate(manifest):
            manifest["owner"] = ""
            routes = family(manifest, "routes")
            routes["requires"] = ["teleport"]
            routes["docs"].append("missing.md")
            routes["features"].append("NOT-A-ROW")
            routes["diagnose"]["cases"] = ["route-prefix-lean"]
            routes["diagnose"]["evidence"] = "https://example.com/proof"
            del routes["propose"]
            family(manifest, "upstreams")["id"] = "routes"
            family(manifest, "tls")["docs"].remove("tls-acme.md")
            caching = family(manifest, "caching")
            caching["topics"] = []
            caching["explain"]["cases"] = []
            family(manifest, "grpc")["explain"]["cases"].append("cache-bypass-meaning")
        errors = self.check(mutate)
        for fragment in (
            "manifest has no owner",
            "family routes: missing or duplicate id",
            "unknown build capability 'teleport'",
            "canonical document docs/missing.md does not exist",
            "feature NOT-A-ROW is not in docs/feature-status.yaml",
            "family routes diagnose: only explain cites evaluation cases",
            "evidence 'https://example.com/proof' is neither",
            "family routes propose: missing stage entry",
            "documents in docs/tls-acme.md, which the family does not list",
            "family caching explain: qualified explain needs embedded corpus topics",
            "family caching explain: qualified explain needs held-out evaluation cases",
            "case cache-bypass-meaning cites none of the family's topics",
        ):
            self.assertFails(errors, fragment)

    def test_topic_with_unknown_capability_fails(self):
        owners = copy.copy(OWNERS)
        owners.topics = {**OWNERS.topics, "cache-configuration":
                         {**OWNERS.topics["cache-configuration"], "capabilities": ["teleport"]}}
        self.assertFails(self.check(owners=owners), "corpus topic cache-configuration requires unknown capability")

    def test_rendered_page_is_current(self):
        page = COVERAGE["render"](MANIFEST, OWNERS)
        self.assertEqual(COVERAGE["PAGE"].read_text(encoding="utf-8"), page)
        self.assertIn("| [Response cache](#caching) | all builds; optional `console` |", page)

    def test_main_writes_and_detects_a_stale_page(self):
        scope = COVERAGE["main"].__globals__
        original = scope["PAGE"]
        with tempfile.TemporaryDirectory() as tmp:
            scope["PAGE"] = Path(tmp) / "coverage.md"
            try:
                with mock.patch.object(sys, "argv", ["askjul-coverage.py", "--check"]), \
                        contextlib.redirect_stderr(io.StringIO()) as stderr:
                    self.assertEqual(COVERAGE["main"](), 1)
                self.assertIn("is stale", stderr.getvalue())
                with mock.patch.object(sys, "argv", ["askjul-coverage.py", "--write"]), \
                        contextlib.redirect_stdout(io.StringIO()):
                    self.assertEqual(COVERAGE["main"](), 0)
                with mock.patch.object(sys, "argv", ["askjul-coverage.py", "--check"]), \
                        contextlib.redirect_stdout(io.StringIO()) as stdout:
                    self.assertEqual(COVERAGE["main"](), 0)
                self.assertIn("19 families", stdout.getvalue())
                scope["MANIFEST"], manifest = Path(tmp) / "absent.yaml", scope["MANIFEST"]
                try:
                    with mock.patch.object(sys, "argv", ["askjul-coverage.py"]), \
                            contextlib.redirect_stderr(io.StringIO()) as stderr:
                        self.assertEqual(COVERAGE["main"](), 1)
                    self.assertIn("cannot load", stderr.getvalue())
                finally:
                    scope["MANIFEST"] = manifest
            finally:
                scope["PAGE"] = original

    def test_main_reports_check_errors(self):
        scope = COVERAGE["main"].__globals__
        with mock.patch.dict(scope, {"check": lambda manifest, owners: ["broken rule"]}), \
                mock.patch.object(sys, "argv", ["askjul-coverage.py"]), \
                contextlib.redirect_stderr(io.StringIO()) as stderr:
            self.assertEqual(COVERAGE["main"](), 1)
        self.assertIn("askjul coverage: broken rule", stderr.getvalue())


if __name__ == "__main__":
    unittest.main()
