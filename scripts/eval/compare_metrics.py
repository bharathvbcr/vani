#!/usr/bin/env python3
"""Compare base-vs-head offline evaluation metrics and enforce relative tolerances.

Usage:
  scripts/eval/compare_metrics.py \
    --base base-metrics.json \
    --head head-metrics.json \
    [--tolerances tolerances.json] \
    [--markdown-out comparison.md] \
    [--json-out comparison.json]

Exits 0 if all metrics stay within tolerance; exits 1 on any regression or missing head metric.
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any

# Default per-metric rules:
#   direction: "higher" (regression if head < base - allowed) or
#              "lower"  (regression if head > base + allowed) or
#              "band"   (regression if abs(head - base) > allowed)
#   rel_tol: relative tolerance as a fraction of abs(base)
#   abs_tol: minimum absolute tolerance floor
DEFAULT_RULES: dict[str, dict[str, Any]] = {
    # Ranking
    "ranking.headline_mean_ndcg10": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.002},
    "ranking.headline_min_ndcg10": {"direction": "higher", "rel_tol": 0.02, "abs_tol": 0.005},
    "ranking.headline_sharp_full_ndcg10": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.002},
    "ranking.headline_gentle_full_ndcg10": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.002},
    "ranking.sweep_default_mean_ndcg10": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.002},
    "ranking.sweep_default_worst_ndcg10": {"direction": "higher", "rel_tol": 0.02, "abs_tol": 0.005},
    "ranking.redteam_default_mean_ndcg10": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.002},
    "ranking.redteam_default_min_ndcg10": {"direction": "higher", "rel_tol": 0.02, "abs_tol": 0.005},
    # Deduplication
    "dedup.precision": {"direction": "higher", "rel_tol": 0.005, "abs_tol": 0.0},
    "dedup.recall": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.0},
    "dedup.f1": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.0},
    "dedup.false_merge_rate": {"direction": "lower", "rel_tol": 0.0, "abs_tol": 0.0},
    # Autofill
    "autofill.pass_rate": {"direction": "higher", "rel_tol": 0.0, "abs_tol": 0.0},
    "autofill.portal_pass_rate": {"direction": "higher", "rel_tol": 0.0, "abs_tol": 0.0},
    "autofill.autofill_recall": {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.0},
    "autofill.dom_pass_rate": {"direction": "higher", "rel_tol": 0.0, "abs_tol": 0.0},
    # Real embeddings (Apple Silicon)
    "embedding.max_neg_cosine": {"direction": "band", "rel_tol": 0.0, "abs_tol": 0.01},
    "embedding.min_pos_cosine": {"direction": "band", "rel_tol": 0.0, "abs_tol": 0.01},
    "embedding.zero_fp_cut": {"direction": "band", "rel_tol": 0.0, "abs_tol": 0.01},
    "embedding.zero_fp_recall": {"direction": "higher", "rel_tol": 0.02, "abs_tol": 0.01},
    "embedding.neardup_candidate_cosine": {"direction": "band", "rel_tol": 0.05, "abs_tol": 0.02},
}

DEFAULT_FALLBACK_RULE = {"direction": "higher", "rel_tol": 0.01, "abs_tol": 0.0}


def compare_reports(
    base_doc: dict[str, Any],
    head_doc: dict[str, Any],
    custom_rules: dict[str, dict[str, Any]] | None = None,
) -> dict[str, Any]:
    rules = dict(DEFAULT_RULES)
    if custom_rules:
        rules.update(custom_rules)

    base_stages: dict[str, dict[str, float]] = base_doc.get("stages", {})
    head_stages: dict[str, dict[str, float]] = head_doc.get("stages", {})

    rows: list[dict[str, Any]] = []
    stage_status: dict[str, str] = {}
    overall_pass = True

    stage_order = ["ranking", "dedup", "autofill", "embedding"]
    extra_stages = sorted((set(base_stages) | set(head_stages)) - set(stage_order))
    all_stages = [s for s in stage_order if s in base_stages or s in head_stages] + extra_stages

    for stage in all_stages:
        b_metrics = base_stages.get(stage, {})
        h_metrics = head_stages.get(stage, {})
        metric_names = sorted(set(b_metrics) | set(h_metrics))
        stage_ok = True

        for name in metric_names:
            key = f"{stage}.{name}"
            rule = rules.get(key, DEFAULT_FALLBACK_RULE)
            direction = rule.get("direction", "higher")
            rel_tol = float(rule.get("rel_tol", 0.01))
            abs_tol = float(rule.get("abs_tol", 0.0))

            in_base = name in b_metrics
            in_head = name in h_metrics

            if in_base and not in_head:
                stage_ok = False
                overall_pass = False
                rows.append({
                    "stage": stage,
                    "metric": name,
                    "base": float(b_metrics[name]),
                    "head": None,
                    "delta": None,
                    "direction": direction,
                    "tolerance": abs_tol,
                    "status": "FAIL",
                    "reason": "missing in head",
                })
                continue

            if not in_base and in_head:
                rows.append({
                    "stage": stage,
                    "metric": name,
                    "base": None,
                    "head": float(h_metrics[name]),
                    "delta": None,
                    "direction": direction,
                    "tolerance": abs_tol,
                    "status": "NEW",
                    "reason": "new metric (no base)",
                })
                continue

            b_val = float(b_metrics[name])
            h_val = float(h_metrics[name])
            delta = h_val - b_val
            allowed = max(abs(b_val) * rel_tol, abs_tol)

            if direction == "higher":
                ok = h_val >= b_val - allowed - 1e-12
                reason = "" if ok else f"dropped by {-delta:.4f} (allowed {allowed:.4f})"
            elif direction == "lower":
                ok = h_val <= b_val + allowed + 1e-12
                reason = "" if ok else f"increased by {delta:.4f} (allowed {allowed:.4f})"
            elif direction == "band":
                ok = abs(delta) <= allowed + 1e-12
                reason = "" if ok else f"drifted by {abs(delta):.4f} (allowed +/-{allowed:.4f})"
            else:
                raise ValueError(f"unknown direction {direction!r} for {key}")

            if not ok:
                stage_ok = False
                overall_pass = False

            rows.append({
                "stage": stage,
                "metric": name,
                "base": b_val,
                "head": h_val,
                "delta": delta,
                "direction": direction,
                "tolerance": allowed,
                "status": "PASS" if ok else "FAIL",
                "reason": reason,
            })

        stage_status[stage] = "PASS" if stage_ok else "FAIL"

    return {
        "passed": overall_pass,
        "base_commit": base_doc.get("commit", "unknown"),
        "head_commit": head_doc.get("commit", "unknown"),
        "stage_status": stage_status,
        "rows": rows,
    }


def render_markdown(report: dict[str, Any], title: str = "Offline Evaluation Comparison (Base vs Head)") -> str:
    overall = "PASS" if report["passed"] else "FAIL"
    base_sha = str(report.get("base_commit", "unknown"))[:12]
    head_sha = str(report.get("head_commit", "unknown"))[:12]

    lines = [
        f"## {title}",
        "",
        f"**Status:** `{overall}` | **Base:** `{base_sha}` | **Head:** `{head_sha}`",
        "",
        "### Stage Summary",
        "",
        "| Stage | Status |",
        "| --- | --- |",
    ]
    for stage, st in report["stage_status"].items():
        lines.append(f"| `{stage}` | **{st}** |")

    lines.extend([
        "",
        "### Metric Deltas",
        "",
        "| Stage | Metric | Base | Head | Delta | Tolerance | Status |",
        "| --- | --- | ---: | ---: | ---: | ---: | --- |",
    ])
    for r in report["rows"]:
        base_s = "-" if r["base"] is None else f"{r['base']:.4f}"
        head_s = "-" if r["head"] is None else f"{r['head']:.4f}"
        delta_s = "-" if r["delta"] is None else f"{r['delta']:+.4f}"
        tol_s = f"{r['tolerance']:.4f}"
        status_s = r["status"]
        if r.get("reason"):
            status_s = f"{status_s} ({r['reason']})"
        lines.append(
            f"| `{r['stage']}` | `{r['metric']}` | {base_s} | {head_s} | {delta_s} | {tol_s} | {status_s} |"
        )
    lines.append("")
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Compare base vs head offline eval metrics.")
    parser.add_argument("--base", required=True, help="Path to base metrics JSON")
    parser.add_argument("--head", required=True, help="Path to head metrics JSON")
    parser.add_argument("--tolerances", help="Optional JSON file overriding metric tolerances")
    parser.add_argument("--markdown-out", help="Optional path to write Markdown report")
    parser.add_argument("--json-out", help="Optional path to write JSON comparison report")
    parser.add_argument("--title", default="Offline Evaluation Comparison (Base vs Head)")
    args = parser.parse_args(argv)

    base_doc = json.loads(Path(args.base).read_text(encoding="utf-8"))
    head_doc = json.loads(Path(args.head).read_text(encoding="utf-8"))
    custom_rules = None
    if args.tolerances:
        custom_rules = json.loads(Path(args.tolerances).read_text(encoding="utf-8"))

    report = compare_reports(base_doc, head_doc, custom_rules)
    md = render_markdown(report, title=args.title)

    if args.markdown_out:
        out = Path(args.markdown_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(md, encoding="utf-8")
    if args.json_out:
        out = Path(args.json_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")

    print(md)
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    sys.exit(main())
