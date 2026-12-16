#!/usr/bin/env bash
# The license's Required Notice travels with every copy of Vani (PolyForm Noncommercial 1.0.0).
# This script is the one place that knows which notice files ship and where:
#
#   compliance.sh stage  <target> <dir>   copy LICENSE and NOTICE into the target's places under <dir>, then verify
#   compliance.sh verify <target> <dir>   each place holds byte-identical LICENSE and NOTICE whose line 1 is the
#                                         Required Notice
#   compliance.sh verify-extension        verify dist-chrome, dist-safari, dist-chrome-store and dist-chrome-store.zip
#   compliance.sh verify-store-extension  verify dist-chrome-store and dist-chrome-store.zip (after build.ts --store)
#   compliance.sh verify-zip <file>       verify byte-identical LICENSE and NOTICE entries inside <file>
#   compliance.sh required-notices        print line 1 of each notice file (for release notes)
#   compliance.sh verify-notes <file>     every Required Notice line appears verbatim in <file>
#   compliance.sh license-url             the license URL named in LICENSE
#
# Targets: macos_app (<dir> is Vani Apply.app: its Resources, the Safari appex's Resources and the embedded
# chrome-extension), macos_app_mas (the same app built with VANI_DISTRIBUTION=mas, which ships no
# chrome-extension), cli_stage and extension (<dir> itself). Bash only; exits non-zero with a reason on any miss.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NOTICE_FILES=(LICENSE NOTICE)
PREFIX="Required Notice:"

die() { echo "compliance: $*" >&2; exit 1; }

# The source files must themselves carry the notice on line 1, or nothing downstream can.
check_sources() {
  local f line
  for f in "${NOTICE_FILES[@]}"; do
    [ -f "$ROOT/$f" ] || die "missing $ROOT/$f"
    IFS= read -r line < "$ROOT/$f" || die "$ROOT/$f is empty"
    case "$line" in "$PREFIX"*) ;; *) die "$ROOT/$f line 1 does not start with '$PREFIX'" ;; esac
  done
}

# places <target> <dir>: set PLACES to the directories that must each hold the notice files. It runs in this
# shell (not a $(...) or <(...) subshell), so an unknown target stops the script instead of yielding no places.
PLACES=()
places() {
  local target="$1" dir="$2"
  case "$target" in
    macos_app)
      PLACES=("$dir/Contents/Resources"
        "$dir/Contents/PlugIns/Vani Apply Extension.appex/Contents/Resources"
        "$dir/Contents/Resources/chrome-extension") ;;
    macos_app_mas)
      PLACES=("$dir/Contents/Resources"
        "$dir/Contents/PlugIns/Vani Apply Extension.appex/Contents/Resources") ;;
    cli_stage|extension) PLACES=("$dir") ;;
    *) die "unknown target '$target' (macos_app, macos_app_mas, cli_stage, extension)" ;;
  esac
}

verify_dir() {
  local d="$1" f
  [ -d "$d" ] || die "no directory $d"
  for f in "${NOTICE_FILES[@]}"; do
    [ -f "$d/$f" ] || die "missing $d/$f"
    cmp -s "$ROOT/$f" "$d/$f" || die "$d/$f differs from $ROOT/$f"
  done
}

verify_zip() {
  local z="$1" f
  [ -f "$z" ] || die "no archive $z"
  command -v unzip >/dev/null 2>&1 || die "unzip is required to verify $z"
  for f in "${NOTICE_FILES[@]}"; do
    unzip -Z1 "$z" "$f" >/dev/null 2>&1 || die "missing $f in $z"
    cmp -s "$ROOT/$f" <(unzip -p "$z" "$f") || die "$f in $z differs from $ROOT/$f"
  done
}

stage() {
  local target="$1" dir="$2" d f
  check_sources
  places "$target" "$dir"
  [ -d "$dir" ] || die "no directory $dir"
  for d in "${PLACES[@]}"; do
    [ -d "$d" ] || die "no directory $d (build it before staging)"
  done
  for d in "${PLACES[@]}"; do
    for f in "${NOTICE_FILES[@]}"; do cp "$ROOT/$f" "$d/$f"; done
    verify_dir "$d"
  done
}

verify() {
  local target="$1" dir="$2" d
  check_sources
  places "$target" "$dir"
  for d in "${PLACES[@]}"; do verify_dir "$d"; done
}

required_notices() {
  local f line
  check_sources
  for f in "${NOTICE_FILES[@]}"; do
    IFS= read -r line < "$ROOT/$f"
    printf '%s\n' "$line"
  done | awk '!seen[$0]++'
}

case "${1:-}" in
  stage) [ $# -eq 3 ] || die "usage: compliance.sh stage <target> <dir>"; stage "$2" "$3" ;;
  verify) [ $# -eq 3 ] || die "usage: compliance.sh verify <target> <dir>"; verify "$2" "$3" ;;
  verify-extension)
    [ $# -eq 1 ] || die "usage: compliance.sh verify-extension"
    verify extension "$ROOT/extension/dist-chrome"
    verify extension "$ROOT/extension/dist-safari"
    verify extension "$ROOT/extension/dist-chrome-store"
    verify_zip "$ROOT/extension/dist-chrome-store.zip" ;;
  verify-store-extension)
    [ $# -eq 1 ] || die "usage: compliance.sh verify-store-extension"
    verify extension "$ROOT/extension/dist-chrome-store"
    verify_zip "$ROOT/extension/dist-chrome-store.zip" ;;
  verify-zip)
    [ $# -eq 2 ] || die "usage: compliance.sh verify-zip <file>"
    check_sources
    verify_zip "$2" ;;
  required-notices) [ $# -eq 1 ] || die "usage: compliance.sh required-notices"; required_notices ;;
  verify-notes)
    [ $# -eq 2 ] || die "usage: compliance.sh verify-notes <file>"
    [ -f "$2" ] || die "no notes file $2"
    check_sources # in this shell: a bad source stops here, not inside the read loop's subshell
    n=0
    while IFS= read -r line; do
      n=$((n + 1))
      grep -qxF -- "$line" "$2" || die "$2 lacks the Required Notice line: ${line:0:60}..."
    done < <(required_notices)
    [ "$n" -gt 0 ] || die "no Required Notice lines to check" ;;
  license-url)
    [ $# -eq 1 ] || die "usage: compliance.sh license-url"
    url="$(grep -oE 'https://polyformproject\.org/licenses/[a-z-]+/[0-9.]+' "$ROOT/LICENSE" | head -n 1 || true)"
    [ -n "$url" ] || die "LICENSE names no polyformproject.org license URL"
    printf '%s\n' "$url" ;;
  *) die "usage: compliance.sh stage|verify <target> <dir> | verify-extension | verify-store-extension | verify-zip <file> | required-notices | verify-notes <file> | license-url" ;;
esac
