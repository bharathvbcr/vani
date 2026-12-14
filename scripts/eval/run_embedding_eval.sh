#!/bin/bash
# Real embedding evaluation runner for self-hosted Apple Silicon (macos-arm64) runners.
# Requires a pre-cached embeddinggemma-2 snapshot (VANI_TESSL_SNAPSHOT) and enforces
# VANI_EMBED_REQUIRE=1 so missing models or drifted cutoffs fail loudly with zero skips.
#
# Usage:
#   scripts/eval/run_embedding_eval.sh --out <embedding-metrics.json> [--repo-dir <dir>]
set -euo pipefail

OUT=""
REPO_DIR="$(cd "$(dirname "$0")/../.." && pwd)"

while [ $# -gt 0 ]; do
  case "$1" in
    --out) shift; OUT="$1" ;;
    --repo-dir) shift; REPO_DIR="$1" ;;
    *) echo "run_embedding_eval.sh: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done

[ -n "$OUT" ] || { echo "run_embedding_eval.sh: --out <path> is required" >&2; exit 2; }

unset VANI_REAL_STATE
export VANI_NO_KEYCHAIN=1
export VANI_EMBED_REQUIRE=1

if [ -z "${VANI_TESSL_SNAPSHOT:-}" ]; then
  echo "ERROR: VANI_EMBED_REQUIRE=1 but VANI_TESSL_SNAPSHOT is unset" >&2
  exit 1
fi
if [ ! -d "$VANI_TESSL_SNAPSHOT" ]; then
  echo "ERROR: VANI_TESSL_SNAPSHOT directory does not exist: $VANI_TESSL_SNAPSHOT" >&2
  exit 1
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

CAL_LOG="$WORK_DIR/calibration.log"
NEARDUP_LOG="$WORK_DIR/neardup-real.log"

echo "== [1/2] Real label calibration (internal/semantic, -tags tessl, VANI_EMBED_REQUIRE=1)"
go -C "$REPO_DIR" test -count=1 -v -tags tessl -timeout 10m \
  -run '^TestRealLabelCalibration$' ./internal/semantic/ \
  2>&1 | tee "$CAL_LOG"

if grep -Eq '^[[:space:]]*--- SKIP:' "$CAL_LOG"; then
  echo "ERROR: TestRealLabelCalibration skipped under VANI_EMBED_REQUIRE=1" >&2
  exit 1
fi

echo "== [2/2] Real near-dup cosine through daily run wiring (cmd/vani, -tags tessl, VANI_EMBED_REQUIRE=1)"
go -C "$REPO_DIR" test -count=1 -v -tags tessl -timeout 10m \
  -run '^TestRealNearDupCosineThroughTheDailyRunWiring$' ./cmd/vani/ \
  2>&1 | tee "$NEARDUP_LOG"

if grep -Eq '^[[:space:]]*--- SKIP:' "$NEARDUP_LOG"; then
  echo "ERROR: TestRealNearDupCosineThroughTheDailyRunWiring skipped under VANI_EMBED_REQUIRE=1" >&2
  exit 1
fi

COMMIT="$(git -C "$REPO_DIR" rev-parse HEAD 2>/dev/null || echo "unknown")"
REF="${GITHUB_REF_NAME:-$(git -C "$REPO_DIR" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")}"
TS="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

mkdir -p "$(dirname "$OUT")"

python3 - "$CAL_LOG" "$NEARDUP_LOG" "$OUT" "$COMMIT" "$REF" "$TS" <<'PY'
import json
import re
import sys

cal_path, nd_path, out_path, commit, ref, ts = sys.argv[1:]

with open(cal_path, "r", encoding="utf-8") as f:
    cal_text = f.read()
with open(nd_path, "r", encoding="utf-8") as f:
    nd_text = f.read()

m_ext = re.search(
    r"highest different-question cos ([0-9.]+),\s+lowest same-question cos ([0-9.]+)",
    cal_text,
)
if not m_ext:
    raise SystemExit("ERROR: failed to parse max_neg / min_pos from TestRealLabelCalibration")

m_zfp = re.search(
    r"zero-false-merge cutoff ([0-9.]+) keeps ([0-9.]+)% of same-question pairs",
    cal_text,
)
if not m_zfp:
    raise SystemExit("ERROR: failed to parse zero-FP cutoff/recall from TestRealLabelCalibration")

m_nd = re.search(r"candidate cosine ([0-9.]+)", nd_text)
if not m_nd:
    raise SystemExit("ERROR: failed to parse candidate cosine from TestRealNearDupCosineThroughTheDailyRunWiring")

payload = {
    "schema_version": 1,
    "commit": commit,
    "ref": ref,
    "timestamp": ts,
    "stages": {
        "embedding": {
            "max_neg_cosine": float(m_ext.group(1)),
            "min_pos_cosine": float(m_ext.group(2)),
            "zero_fp_cut": float(m_zfp.group(1)),
            "zero_fp_recall": round(float(m_zfp.group(2)) / 100.0, 6),
            "neardup_candidate_cosine": float(m_nd.group(1)),
        }
    },
}

with open(out_path, "w", encoding="utf-8") as f:
    json.dump(payload, f, indent=2, sort_keys=True)
    f.write("\n")

print(f"Wrote embedding eval metrics to {out_path}")
PY
