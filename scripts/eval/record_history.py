#!/usr/bin/env python3
"""Record a main-branch evaluation report into the longitudinal history store.

Layout written under --history-dir:
  latest.json           - Most recent main commit's merged metrics JSON
  commits/<sha>.json    - Per-commit snapshot
  index.jsonl           - Append-only (deduplicated by commit) JSON lines trend log

Usage:
  scripts/eval/record_history.py \
    --history-dir /path/to/eval-history/history \
    --metrics eval-metrics.json \
    [--merge-metrics embedding-metrics.json]
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any


def merge_metric_docs(primary: dict[str, Any], extra: dict[str, Any] | None) -> dict[str, Any]:
    merged = json.loads(json.dumps(primary))
    if not extra:
        return merged
    stages = merged.setdefault("stages", {})
    for stage_name, stage_metrics in extra.get("stages", {}).items():
        if isinstance(stage_metrics, dict):
            stages.setdefault(stage_name, {}).update(stage_metrics)
    return merged


def record_history(
    history_dir: Path,
    metrics_doc: dict[str, Any],
    extra_doc: dict[str, Any] | None = None,
) -> dict[str, Any]:
    merged = merge_metric_docs(metrics_doc, extra_doc)
    commit = str(merged.get("commit", "")).strip()
    if not commit or commit == "unknown":
        raise ValueError("metrics document must contain a non-empty commit SHA")

    commits_dir = history_dir / "commits"
    commits_dir.mkdir(parents=True, exist_ok=True)

    snapshot_path = commits_dir / f"{commit}.json"
    snapshot_path.write_text(json.dumps(merged, indent=2, sort_keys=True) + "\n", encoding="utf-8")

    latest_path = history_dir / "latest.json"
    latest_path.write_text(json.dumps(merged, indent=2, sort_keys=True) + "\n", encoding="utf-8")

    index_path = history_dir / "index.jsonl"
    existing: list[dict[str, Any]] = []
    if index_path.exists():
        for raw in index_path.read_text(encoding="utf-8").splitlines():
            raw = raw.strip()
            if not raw:
                continue
            entry = json.loads(raw)
            if entry.get("commit") != commit:
                existing.append(entry)
    existing.append(merged)

    with index_path.open("w", encoding="utf-8") as f:
        for entry in existing:
            f.write(json.dumps(entry, sort_keys=True) + "\n")

    return merged


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Record main commit metrics into longitudinal history store.")
    parser.add_argument("--history-dir", required=True, help="Directory holding latest.json, commits/, index.jsonl")
    parser.add_argument("--metrics", required=True, help="Primary metrics JSON file")
    parser.add_argument("--merge-metrics", help="Optional secondary metrics JSON (e.g. embedding metrics)")
    args = parser.parse_args(argv)

    primary = json.loads(Path(args.metrics).read_text(encoding="utf-8"))
    extra = None
    if args.merge_metrics and Path(args.merge_metrics).exists():
        extra = json.loads(Path(args.merge_metrics).read_text(encoding="utf-8"))

    record_history(Path(args.history_dir), primary, extra)
    print(f"Recorded commit {primary.get('commit')} into {args.history_dir}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
