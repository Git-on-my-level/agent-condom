#!/usr/bin/env python3
"""Unit tests for contrib/precedents bridges (stdlib only)."""
import importlib.util
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent


def load_module(name, relpath):
    spec = importlib.util.spec_from_file_location(name, ROOT / relpath)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


sc = load_module("sc_bridge", "shared-context/rulings_bridge.py")
gb = load_module("gb_bridge", "rulings/rulings_bridge.py")


class SharedContextBridgeTest(unittest.TestCase):
    def test_select_precedents_ranks_matching_and_filters_project(self):
        rows = [
            {
                "id": "r-20260108-aaaaaa", "project": "omi", "topic": "db",
                "decided_at": "2026-01-08T00:00:00Z", "decider": "David",
                "words": "Postgres only. No second datastore.",
                "question": "Which database do we build on?",
                "status": "in_force", "surviving_excerpts": [],
            },
            {
                "id": "r-20260109-bbbbbb", "project": "*", "topic": "spend",
                "decided_at": "2026-01-09T00:00:00Z", "decider": "David",
                "words": "Ask above $20/day recurring or $100 one-time.",
                "question": "Spend threshold?",
                "status": "in_force", "surviving_excerpts": ["No unpriced restores"],
            },
            {
                "id": "r-20260110-cccccc", "project": "other", "topic": "db",
                "decided_at": "2026-01-10T00:00:00Z", "decider": "Other",
                "words": "Use MongoDB.", "question": "DB?", "status": "in_force",
            },
        ]
        got = sc.select_precedents(rows, {"project": "omi", "question": "Should we add Pinecone as a second datastore?"})
        self.assertEqual([g["id"] for g in got], ["r-20260108-aaaaaa", "r-20260109-bbbbbb"])
        self.assertEqual(got[0]["words"], "Postgres only. No second datastore.")
        self.assertEqual(got[1]["surviving_excerpts"], ["No unpriced restores"])

    def test_audit_catches_immutability_cycles_partials_and_topics(self):
        rulings = [
            {"id": "r-1", "project": "omi", "topic": "db", "words": "Postgres only."},
            {"id": "r-2", "project": "omi", "topic": "db", "words": "Postgres and SQLite."},
        ]
        events = [
            {"event_id": "e1", "ruling_id": "r-1", "status": "in_force", "superseded_by": None, "at": "2026-01-01T00:00:00Z"},
            {"event_id": "e2", "ruling_id": "r-2", "status": "in_force", "superseded_by": None, "at": "2026-01-02T00:00:00Z"},
        ]
        partials = [
            {"id": "p1", "source_ruling_id": "r-1", "replacement_ruling_id": "r-2", "surviving_excerpt": "not in original"},
        ]
        res = sc.audit_data(rulings, events, partials, [{"table": "rulings", "op": "UPDATE", "pk": "r-1"}])
        self.assertFalse(res["ok"])
        joined = "\n".join(res["errors"])
        self.assertIn("immutability", joined)
        self.assertIn("partial_supersession", joined)
        self.assertIn("topic conflict", joined)

    def test_audit_clean_superseded_chain(self):
        rulings = [
            {"id": "r-1", "project": "omi", "topic": "db", "words": "Postgres only. Never lose data."},
            {"id": "r-2", "project": "omi", "topic": "db", "words": "Postgres + local SQLite cache."},
        ]
        events = [
            {"event_id": "e2", "ruling_id": "r-1", "status": "superseded", "superseded_by": "r-2", "at": "2026-01-02T00:00:00Z"},
            {"event_id": "e1", "ruling_id": "r-2", "status": "in_force", "superseded_by": None, "at": "2026-01-02T00:00:00Z"},
        ]
        partials = [
            {"id": "p1", "source_ruling_id": "r-1", "replacement_ruling_id": "r-2", "surviving_excerpt": "Never lose data."},
        ]
        res = sc.audit_data(rulings, events, partials, [])
        self.assertTrue(res["ok"], res)


    def test_normalize_rfc3339_and_empty_omitted(self):
        self.assertEqual(sc.normalize_rfc3339("2026-01-08"), "2026-01-08T00:00:00Z")
        self.assertEqual(sc.normalize_rfc3339("2026-01-08 12:34:56+00:00"), "2026-01-08T12:34:56+00:00")
        self.assertEqual(sc.normalize_rfc3339("2026-01-08T12:34:56"), "2026-01-08T12:34:56Z")
        self.assertIsNone(sc.normalize_rfc3339(""))
        item = sc.to_precedent({"id": "r-1", "words": "Use Postgres", "question": "DB?", "decided_at": ""}, "omi")
        self.assertNotIn("created_at", item)

    def test_select_precedents_backfills_past_50(self):
        rows = [
            {"id": f"r-{i:03d}", "project": "omi", "words": f"Rule {i}", "question": f"Q {i}", "status": "in_force"}
            for i in range(60)
        ]
        got = sc.select_precedents(rows, {"project": "omi", "question": "completely unrelated synonym"}, limit=50)
        self.assertEqual(len(got), 50)


class GbasinBridgeTest(unittest.TestCase):
    def test_parse_ruling_markdown(self):
        md = (
            "---\nstatus: in force\n---\n# Ruling r-20260108-d28d23\n\n"
            "## Words\n\n> Postgres only. No second datastore.\n\n"
            "## The question\n\n> Which database?\n\n"
            "## Record\n\n- date: 2026-01-08\n- decider: Alice\n"
        )
        item = gb.parse_ruling_markdown("r-20260108-d28d23", md, "default")
        self.assertIsNotNone(item)
        self.assertEqual(item["words"], "Postgres only. No second datastore.")
        self.assertEqual(item["question"], "Which database?")
        self.assertEqual(item["created_by"], "Alice")
        self.assertEqual(item["status"], "in_force")
        self.assertEqual(item["created_at"], "2026-01-08T00:00:00Z")

    def test_parse_search_ids(self):
        self.assertEqual(gb.parse_search_ids('{"results":[{"id":"r-20260108-d28d23"}]}'), ["r-20260108-d28d23"])
        self.assertEqual(gb.parse_search_ids('{"results":["r-20260108-d28d23", "-bad-flag"]}'), ["r-20260108-d28d23"])
        self.assertEqual(gb.parse_search_ids("1. r-20260108-d28d23 Postgres only"), ["r-20260108-d28d23"])


if __name__ == "__main__":
    unittest.main()
