#!/usr/bin/env python3
"""Unit tests for scripts/eval/compare_metrics.py and scripts/eval/record_history.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import compare_metrics  # noqa: E402
import record_history  # noqa: E402


def sample_metrics(commit: str = "aaaa1111") -> dict:
    return {
        "schema_version": 1,
        "commit": commit,
        "ref": "main",
        "timestamp": "2026-12-14T00:00:00Z",
        "stages": {
            "ranking": {
                "headline_mean_ndcg10": 0.4800,
                "headline_min_ndcg10": 0.4190,
                "headline_sharp_full_ndcg10": 0.4860,
                "headline_gentle_full_ndcg10": 0.4860,
                "sweep_default_mean_ndcg10": 0.4641,
                "sweep_default_worst_ndcg10": 0.4186,
                "redteam_default_mean_ndcg10": 0.5540,
                "redteam_default_min_ndcg10": 0.3967,
            },
            "dedup": {
                "precision": 1.0,
                "recall": 1.0,
                "f1": 1.0,
                "false_merge_rate": 0.0,
            },
            "autofill": {
                "pass_rate": 1.0,
                "portal_pass_rate": 1.0,
                "autofill_recall": 1.0,
                "dom_pass_rate": 1.0,
            },
        },
    }


class TestCompareMetrics(unittest.TestCase):
    def test_identical_metrics_pass(self) -> None:
        base = sample_metrics("base1111")
        head = sample_metrics("head2222")
        report = compare_metrics.compare_reports(base, head)
        self.assertTrue(report["passed"])
        self.assertEqual(report["stage_status"], {"ranking": "PASS", "dedup": "PASS", "autofill": "PASS"})
        self.assertEqual(len(report["rows"]), 16)
        seen = [(r["stage"], r["metric"]) for r in report["rows"]]
        self.assertEqual(len(seen), len(set(seen)))
        md = compare_metrics.render_markdown(report)
        self.assertIn("**Status:** `PASS`", md)
        self.assertIn("`ranking`", md)
        self.assertIn("`dedup`", md)
        self.assertIn("`autofill`", md)

    def test_small_within_tolerance_drop_passes(self) -> None:
        base = sample_metrics("base1111")
        head = sample_metrics("head2222")
        head["stages"]["ranking"]["headline_mean_ndcg10"] = 0.4780  # -0.0020 within 1% (0.0048)
        report = compare_metrics.compare_reports(base, head)
        self.assertTrue(report["passed"])

    def test_planted_ndcg_regression_fails(self) -> None:
        base = sample_metrics("base1111")
        head = sample_metrics("head2222")
        head["stages"]["ranking"]["headline_mean_ndcg10"] = 0.4500  # -0.0300 exceeds 1%
        report = compare_metrics.compare_reports(base, head)
        self.assertFalse(report["passed"])
        self.assertEqual(report["stage_status"]["ranking"], "FAIL")
        self.assertEqual(report["stage_status"]["dedup"], "PASS")

    def test_planted_false_merge_increase_fails(self) -> None:
        base = sample_metrics("base1111")
        head = sample_metrics("head2222")
        head["stages"]["dedup"]["false_merge_rate"] = 0.05
        report = compare_metrics.compare_reports(base, head)
        self.assertFalse(report["passed"])
        self.assertEqual(report["stage_status"]["dedup"], "FAIL")

    def test_planted_autofill_recall_regression_fails(self) -> None:
        base = sample_metrics("base1111")
        head = sample_metrics("head2222")
        head["stages"]["autofill"]["autofill_recall"] = 0.90
        report = compare_metrics.compare_reports(base, head)
        self.assertFalse(report["passed"])
        self.assertEqual(report["stage_status"]["autofill"], "FAIL")

    def test_embedding_calibration_drift_fails(self) -> None:
        base = {
            "commit": "base1111",
            "stages": {
                "embedding": {
                    "max_neg_cosine": 0.9646,
                    "min_pos_cosine": 0.8682,
                    "zero_fp_cut": 0.9646,
                    "zero_fp_recall": 0.45,
                    "neardup_candidate_cosine": 0.78,
                }
            },
        }
        head = json.loads(json.dumps(base))
        head["commit"] = "head2222"
        head["stages"]["embedding"]["max_neg_cosine"] = 0.9800  # drifted by 0.0154 > 0.01
        report = compare_metrics.compare_reports(base, head)
        self.assertFalse(report["passed"])
        self.assertEqual(report["stage_status"]["embedding"], "FAIL")

    def test_missing_head_metric_fails(self) -> None:
        base = sample_metrics("base1111")
        head = sample_metrics("head2222")
        del head["stages"]["dedup"]["precision"]
        report = compare_metrics.compare_reports(base, head)
        self.assertFalse(report["passed"])
        self.assertEqual(report["stage_status"]["dedup"], "FAIL")

    def test_cli_exit_codes_and_outputs(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            p = Path(td)
            base_p = p / "base.json"
            head_p = p / "head.json"
            md_p = p / "out.md"
            json_p = p / "out.json"

            base_p.write_text(json.dumps(sample_metrics("base1111")), encoding="utf-8")
            head = sample_metrics("head2222")
            head["stages"]["ranking"]["sweep_default_mean_ndcg10"] = 0.4000
            head_p.write_text(json.dumps(head), encoding="utf-8")

            rc = compare_metrics.main([
                "--base", str(base_p),
                "--head", str(head_p),
                "--markdown-out", str(md_p),
                "--json-out", str(json_p),
            ])
            self.assertEqual(rc, 1)
            self.assertTrue(md_p.exists())
            self.assertTrue(json_p.exists())
            self.assertIn("**Status:** `FAIL`", md_p.read_text(encoding="utf-8"))


class TestRecordHistory(unittest.TestCase):
    def test_append_dedupe_and_merge_embedding(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            hdir = Path(td) / "history"
            m1 = sample_metrics("commit111")
            m2 = sample_metrics("commit222")
            emb = {
                "commit": "commit222",
                "stages": {
                    "embedding": {
                        "max_neg_cosine": 0.9646,
                        "min_pos_cosine": 0.8682,
                    }
                },
            }

            record_history.record_history(hdir, m1)
            record_history.record_history(hdir, m2, emb)
            # Re-recording same commit replaces its line rather than duplicating.
            record_history.record_history(hdir, m2, emb)

            latest = json.loads((hdir / "latest.json").read_text(encoding="utf-8"))
            self.assertEqual(latest["commit"], "commit222")
            self.assertIn("embedding", latest["stages"])
            self.assertAlmostEqual(latest["stages"]["embedding"]["max_neg_cosine"], 0.9646)

            self.assertTrue((hdir / "commits" / "commit111.json").exists())
            self.assertTrue((hdir / "commits" / "commit222.json").exists())

            lines = (hdir / "index.jsonl").read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lines), 2)
            self.assertEqual([json.loads(x)["commit"] for x in lines], ["commit111", "commit222"])


if __name__ == "__main__":
    unittest.main()
