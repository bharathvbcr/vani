#!/bin/bash
# Deterministic offline evaluation runner for Vani.
# Runs:
#   1. Ranking evaluations (headline + VANI_RANK_SWEEP=1 + VANI_RANK_REDTEAM=1; excludes local-only VANI_REAL_STATE)
#   2. Deduplication fixture evaluations (TestNearDupFixtureEval + near-dup/dedup suite)
#   3. Extension autofill fixture evaluations (extension/test/live.ts across all 6 ATS portals)
#
# Usage:
#   scripts/eval/run_offline_eval.sh --out <metrics.json> [--chrome <path>] [--skip-autofill] [--repo-dir <dir>]
set -euo pipefail

OUT=""
CHROME=""
SKIP_AUTOFILL=0
REPO_DIR="$(cd "$(dirname "$0")/../.." && pwd)"

while [ $# -gt 0 ]; do
  case "$1" in
    --out) shift; OUT="$1" ;;
    --chrome) shift; CHROME="$1" ;;
    --skip-autofill) SKIP_AUTOFILL=1 ;;
    --repo-dir) shift; REPO_DIR="$1" ;;
    *) echo "run_offline_eval.sh: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done

[ -n "$OUT" ] || { echo "run_offline_eval.sh: --out <path> is required" >&2; exit 2; }

# Guardrail: personal ledger data must never enter offline eval runs.
unset VANI_REAL_STATE
export VANI_NO_KEYCHAIN=1

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

RANK_LOG="$WORK_DIR/rankeval.log"
DEDUP_LOG="$WORK_DIR/dedup.log"
AUTOFILL_JSON="$WORK_DIR/autofill.json"

echo "== [1/3] Ranking evaluations (headline + VANI_RANK_SWEEP=1 + VANI_RANK_REDTEAM=1)"
# Explicitly exclude TestRealLedgerComposition (which requires private VANI_REAL_STATE).
RANK_TESTS='^(TestAdversarialOrdering|TestUnsureStillScores|TestOneCompanyCannotFlood|TestWorldIsNotTautological|TestScoreBeatsLegacy|TestHeadlineRejectsStub|TestDefaultWeightsKeepInvariants|TestInvariantCheckerDetects|TestRT.*|TestRedTeamVariants|TestVariantSweep)$'
VANI_RANK_REDTEAM=1 VANI_RANK_SWEEP=1 \
  go -C "$REPO_DIR" test -count=1 -v -timeout 15m -run "$RANK_TESTS" ./internal/jobinsight/rankeval/ \
  2>&1 | tee "$RANK_LOG"

if grep -Eq '^[[:space:]]*--- SKIP:' "$RANK_LOG"; then
  echo "ERROR: unexpected Go t.Skip in ranking evaluation" >&2
  grep -E '^[[:space:]]*--- SKIP:' "$RANK_LOG" >&2
  exit 1
fi

echo "== [2/3] Deduplication fixture evaluations"
go -C "$REPO_DIR" test -count=1 -v -timeout 10m -run '^(TestNearDupFixtureEval|TestNearDup.*|TestCrossStage.*|TestDedup.*)$' ./internal/pipeline/ \
  2>&1 | tee "$DEDUP_LOG"

if grep -Eq '^[[:space:]]*--- SKIP:' "$DEDUP_LOG"; then
  echo "ERROR: unexpected Go t.Skip in deduplication evaluation" >&2
  grep -E '^[[:space:]]*--- SKIP:' "$DEDUP_LOG" >&2
  exit 1
fi

if [ "$SKIP_AUTOFILL" = 0 ]; then
  echo "== [3/3] Extension autofill fixture evaluations (6 ATS portals)"
  LIVE_ARGS=(run "$REPO_DIR/extension/test/live.ts" --metrics-out "$AUTOFILL_JSON")
  if [ -n "$CHROME" ]; then
    LIVE_ARGS+=(--chrome "$CHROME")
  fi
  bun "${LIVE_ARGS[@]}"
else
  echo "== [3/3] Extension autofill skipped (--skip-autofill)"
fi

COMMIT="$(git -C "$REPO_DIR" rev-parse HEAD 2>/dev/null || echo "unknown")"
REF="${GITHUB_REF_NAME:-$(git -C "$REPO_DIR" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")}"
TS="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

mkdir -p "$(dirname "$OUT")"

python3 - "$RANK_LOG" "$DEDUP_LOG" "$AUTOFILL_JSON" "$OUT" "$COMMIT" "$REF" "$TS" "$SKIP_AUTOFILL" <<'PY'
import json
import re
import sys

rank_log_path, dedup_log_path, autofill_path, out_path, commit, ref, ts, skip_autofill = sys.argv[1:]

with open(rank_log_path, "r", encoding="utf-8") as f:
    rank_text = f.read()

# Parse headline Score NDCG@10 across all utility x scenario blocks
cell_re = re.compile(r"==\s+(sharp|gentle)\s+recency\s+\|\s+([a-z0-9-]+)\s+\|")
score_re = re.compile(r"\bScore\s+ndcg@10 mean ([0-9.]+)\s+min ([0-9.]+)\s+\|\s+ndcg@25 mean ([0-9.]+)")

headline_cells = {}
current_cell = None
for line in rank_text.splitlines():
    cm = cell_re.search(line)
    if cm:
        current_cell = f"{cm.group(1)}/{cm.group(2)}"
        continue
    if current_cell:
        sm = score_re.search(line)
        if sm:
            headline_cells[current_cell] = float(sm.group(1))
            current_cell = None

if not headline_cells:
    raise SystemExit("ERROR: failed to parse headline NDCG@10 metrics from rankeval log")

sweep_m = re.search(r"DefaultWeights \([^)]*\):\s+mean ([0-9.]+)\s+worst ([0-9.]+);", rank_text)
if not sweep_m:
    raise SystemExit("ERROR: failed to parse TestVariantSweep metrics from rankeval log")

redteam_m = re.search(r"mean ([0-9.]+)\s+min ([0-9.]+)\s+\|[^|]+\|\s+DEFAULT\s+", rank_text)
if not redteam_m:
    raise SystemExit("ERROR: failed to parse TestRedTeamVariants metrics from rankeval log")

ranking_metrics = {
    "headline_mean_ndcg10": round(sum(headline_cells.values()) / len(headline_cells), 6),
    "headline_min_ndcg10": round(min(headline_cells.values()), 6),
    "headline_sharp_full_ndcg10": round(headline_cells["sharp/full"], 6),
    "headline_gentle_full_ndcg10": round(headline_cells["gentle/full"], 6),
    "sweep_default_mean_ndcg10": float(sweep_m.group(1)),
    "sweep_default_worst_ndcg10": float(sweep_m.group(2)),
    "redteam_default_mean_ndcg10": float(redteam_m.group(1)),
    "redteam_default_min_ndcg10": float(redteam_m.group(2)),
}

with open(dedup_log_path, "r", encoding="utf-8") as f:
    dedup_text = f.read()

dedup_m = re.search(r"DEDUP_EVAL_METRICS\s+(\{.*\})", dedup_text)
if not dedup_m:
    raise SystemExit("ERROR: failed to parse DEDUP_EVAL_METRICS from dedup log")
dedup_raw = json.loads(dedup_m.group(1))
dedup_metrics = {
    "precision": round(float(dedup_raw["precision"]), 6),
    "recall": round(float(dedup_raw["recall"]), 6),
    "f1": round(float(dedup_raw["f1"]), 6),
    "false_merge_rate": round(float(dedup_raw["false_merge_rate"]), 6),
}

stages = {
    "ranking": ranking_metrics,
    "dedup": dedup_metrics,
}

if skip_autofill != "1":
    with open(autofill_path, "r", encoding="utf-8") as f:
        af = json.load(f)
    stages["autofill"] = {
        "pass_rate": round(float(af["pass_rate"]), 6),
        "portal_pass_rate": round(float(af["portal_pass_rate"]), 6),
        "autofill_recall": round(float(af["autofill_recall"]), 6),
        "dom_pass_rate": round(float(af["dom_pass_rate"]), 6),
    }

payload = {
    "schema_version": 1,
    "commit": commit,
    "ref": ref,
    "timestamp": ts,
    "stages": stages,
}

with open(out_path, "w", encoding="utf-8") as f:
    json.dump(payload, f, indent=2, sort_keys=True)
    f.write("\n")

print(f"Wrote offline eval metrics to {out_path}")
PY
