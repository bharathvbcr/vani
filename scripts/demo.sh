#!/bin/bash
# Drive the demo studio: build what is missing or stale into build/demo/, then hand over to vani-demo
# (cmd/vani-demo), which works on a throwaway root of invented data. See docs/DEMO.md.
#
#   scripts/demo.sh [--root DIR] COMMAND [ARGS]      (--root may stand anywhere)
#
#   build [--rebuild]                      build vani, vani-demo and the demo app
#   up [--reset] [--activate]              build, set up the root, start the app in the background
#   record SCENARIO [--name N] [--speed N] up, then play a scenario into <root>/out/N.mp4
#   record start|stop|status ...           goes to vani-demo as it is
#   record-all [--speed N]                 up, then record every built-in scenario
#   tour [--labs|--all] [--name N] ...     up, then record a tour built from the catalog
#   snap-all                               up, then one picture of every surface
#   down                                   quit the demo app on the root
#   check                                  validate the scenarios and that they visit every surface
#   COMMAND ...                            anything else goes to vani-demo as it is
#
# A flag this script does not know goes on to vani-demo (--json, --hold-ms), and "COMMAND -h" only
# prints help. A command line vani-demo refuses is refused before anything is built or started.
#
# An app that is already up is used as it is when it is the current build. One from an older build
# would be filmed without a word, so it is restarted if this script started it, and else refused.
#
# A Swift build of the app happens only when the bundle is missing or a source under macos/ is newer
# than it; "build --rebuild" forces one. The Go tools are built when a file that goes into them, here
# or in a sibling checkout, has changed since; "build" always builds them.
#
# Environment: VANI_DEMO_ROOT (default root), GOWORK (passed to go; see docs/DEMO.md),
# VANI_DEMO_JOBS (swift build -j), VANI_DEMO_DEBUG=1 (debug app bundle),
# VANI_SIGN_IDENTITY (read by macos/scripts/demo-bundle.sh).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd -P)" # as ps names a program under it
OUT="$ROOT/build/demo"
DEMO="$OUT/vani-demo"
APP="$OUT/Vani Apply Demo.app"
APP_BIN="$APP/Contents/MacOS/VaniApplyDemo"
export VANI_NO_KEYCHAIN=1   # nothing here may read the owner's decision key

die() { echo "demo.sh: $*" >&2; exit 1; }
usage() { sed -n '/^#   scripts/,/^#   COMMAND/s/^# \{0,1\}//p' "$0"; }

DEMO_ROOT="${VANI_DEMO_ROOT:-}"
STARTED="$OUT/.started" # "PID ROOT" of each app this script started
rest=()
while [ $# -gt 0 ]; do
  case "$1" in
    --) rest+=("$@"); break ;;
    --root) [ $# -ge 2 ] || die "--root needs a directory"; DEMO_ROOT="$2"; shift ;;
    --root=*) DEMO_ROOT="${1#--root=}" ;;
    *) rest+=("$1") ;;
  esac
  shift
done
set -- ${rest[@]+"${rest[@]}"}

# vani-demo with the chosen root; --root may stand after the command.
demo() {
  local cmd="$1"; shift
  if [ -n "$DEMO_ROOT" ]; then "$DEMO" "$cmd" --root "$DEMO_ROOT" "$@"; else "$DEMO" "$cmd" "$@"; fi
}

GO_STAMP="$OUT/.go-built" # what the Go tools were last built from, as old as that build's start

# What the Go tools are built from: the toolchain, the workspace, and each file that goes in.
go_inputs() {
  # shellcheck disable=SC2016 # a Go template's variable
  local dir='{{$d := .Dir}}' files="" kind
  for kind in GoFiles CgoFiles CFiles MFiles HFiles SFiles SysoFiles EmbedFiles; do
    files="$files{{range .$kind}}{{\$d}}/{{.}}{{\"\\n\"}}{{end}}"
  done
  go version || return 1
  echo "${GOWORK:-$ROOT/go.work}"
  go -C "$ROOT" list -deps -f "{{if not .Standard}}$dir$files{{with .Module}}{{.GoMod}}{{end}}{{end}}" ./cmd/vani ./cmd/vani-demo | sed '/^$/d' | sort -u
}

go_stale() { # INPUTS
  [ -x "$OUT/vani" ] && [ -x "$DEMO" ] && [ -f "$GO_STAMP" ] || return 0
  [ "$1" = "$(cat "$GO_STAMP")" ] || return 0
  local path paths=() newer
  while IFS= read -r path; do
    case "$path" in /*) paths+=("$path") ;; esac
  done <<<"$1"
  [ ${#paths[@]} -gt 0 ] || return 0
  # A file that cannot be looked at is one that may have changed.
  newer="$(find "${paths[@]}" -newer "$GO_STAMP" -print 2>/dev/null)" || return 0
  [ -n "$newer" ]
}

build_go() { # [force]
  command -v go >/dev/null 2>&1 || die "go is not on PATH"
  [ -n "${GOWORK:-}" ] || [ -f "$ROOT/go.work" ] || die "no go.work in $ROOT; run scripts/bootstrap.sh, or set GOWORK"
  mkdir -p "$OUT"
  local inputs
  # With no list there is nothing to compare, and the build says what is wrong.
  inputs="$(go_inputs 2>/dev/null)" || inputs=""
  if [ "${1:-}" != force ] && [ -n "$inputs" ] && ! go_stale "$inputs"; then return 0; fi
  # Written first: a file edited during the build is newer than this, and is built next time.
  printf '%s\n' "$inputs" >"$GO_STAMP.new"
  if ! go -C "$ROOT" build -o "$OUT/" ./cmd/vani ./cmd/vani-demo; then
    die "go build failed. The sibling replaces in go.mod resolve from the main checkout only; from a linked worktree set GOWORK to a workspace file with absolute replaces"
  fi
  mv "$GO_STAMP.new" "$GO_STAMP"
}

app_stale() {
  [ -x "$APP_BIN" ] || return 0
  local newer
  # Directories are included, so a deleted or renamed source counts as a change too.
  newer="$(find "$ROOT/macos/Sources" "$ROOT/macos/Support" "$ROOT/macos/Package.swift" "$ROOT/macos/scripts/demo-bundle.sh" -newer "$APP_BIN" -print -quit)" || die "could not tell whether the demo app is current"
  [ -n "$newer" ]
}

build_app() { # [force]
  [ "$(uname -s)" = Darwin ] || die "the demo app is built and run on a Mac"
  if [ "${1:-}" != force ] && ! app_stale; then return 0; fi
  local args=()
  [ "${VANI_DEMO_DEBUG:-0}" = 1 ] && args+=(--debug)
  [ -n "${VANI_DEMO_JOBS:-}" ] && args+=(--jobs "$VANI_DEMO_JOBS")
  if running; then echo "demo.sh: the demo app that is up keeps running the old build; 'scripts/demo.sh up' to use the new one" >&2; fi
  VANI_DEMO_OUT="$OUT" "$ROOT/macos/scripts/demo-bundle.sh" ${args[@]+"${args[@]}"}
}

# True when an app answers on the root. A root that does not exist yet has none.
running() {
  [ -x "$DEMO" ] || return 1
  local s
  s="$(demo status --json 2>/dev/null)" || return 1
  case "$s" in *'"running": true'*) return 0 ;; *) return 1 ;; esac
}

# One value of the running app's status: its pid, or the root as vani-demo resolved it.
status_value() { # NAME
  demo status --json 2>/dev/null | sed -n 's/^ *"'"$1"'": "\{0,1\}\([^",]*\)"\{0,1\},\{0,1\}$/\1/p' | head -n 1
}

# Quits a running app that is not the build a video should show, if this script started it.
drop_old_app() {
  if ! running; then return 0; fi
  local pid root command why=""
  pid="$(status_value pid)"; root="$(status_value root)"
  [ -n "$pid" ] && [ -n "$root" ] || die "an app answers, but its status has no pid or root"
  command="$(ps -ww -o command= -p "$pid" || true)"
  case "$command" in
    *"$APP_BIN"*) ;;
    *) why="is not the one in build/demo" ;;
  esac
  # The app makes its socket when it starts.
  if [ -z "$why" ]; then
    if app_stale; then why="is older than its sources"
    elif [ "$APP_BIN" -nt "$root/control.sock" ]; then why="was started before the last build"; fi
  fi
  if [ -z "$why" ]; then return 0; fi
  if [ -f "$STARTED" ] && grep -Fqx -- "$pid $root" "$STARTED"; then
    echo "demo.sh: the running demo app (pid $pid) $why; restarting it" >&2
    demo quit
    return 0
  fi
  die "the running demo app (pid $pid) $why, and this script did not start it, so it was left alone. Quit it with 'scripts/demo.sh down' and run this again"
}

up() { # [--reset] [--activate]
  local reset=() activate=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --reset) reset=(--reset) ;;
      --activate) activate=(--activate) ;;
      *) die "up takes --reset and --activate, not $1" ;;
    esac
    shift
  done
  build_go
  drop_old_app
  build_app
  demo setup --vani "$OUT/vani" ${reset[@]+"${reset[@]}"}
  local said
  said="$(demo launch --app "$APP" ${activate[@]+"${activate[@]}"})"
  echo "$said"
  case "$said" in
    started*) echo "$(status_value pid) $(status_value root)" >>"$STARTED" ;;
  esac
}

# Runs a vani-demo command that only checks, and shows what it says when it refuses.
checked() {
  local said rc=0
  said="$(demo "$@")" || rc=$?
  if [ "$rc" -ne 0 ]; then
    if [ -n "$said" ]; then echo "$said"; fi
    exit "$rc"
  fi
}

# The word a command line is about: the first that is no flag and no flag's value.
first_word() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --name|--speed|--record|--fps|--codec|--hold-ms) shift ;;
      -*) ;;
      *) echo "$1"; return 0 ;;
    esac
    [ $# -eq 0 ] || shift
  done
}

record() {
  local scenario name="" pass=() dry=0
  scenario="$(first_word "$@")"
  build_go
  case "$scenario" in
    "") die "record needs a scenario name or file, or start, stop or status" ;;
    start|stop|status) demo record "$@"; return ;;
  esac
  while [ $# -gt 0 ]; do
    case "$1" in
      --name) [ $# -ge 2 ] || die "--name needs a value"; name="$2"; shift ;;
      --name=*) name="${1#--name=}" ;;
      --speed) [ $# -ge 2 ] || die "--speed needs a value"; pass+=(--speed "$2"); shift ;;
      --dry-run) dry=1 ;;
      *) pass+=("$1") ;; # the scenario among them
    esac
    shift
  done
  [ -n "$name" ] || name="$(basename "$scenario" .json)"
  if [ "$dry" = 1 ]; then demo play --record "$name" --dry-run "${pass[@]}"; return; fi
  checked play --record "$name" --dry-run "${pass[@]}"
  up
  demo play --record "$name" "${pass[@]}"
}

record_all() {
  local speed=() word
  word="$(first_word "$@")"
  [ -z "$word" ] || die "record-all takes no scenario, and got $word"
  speed=("$@")
  build_go
  checked play quick-look ${speed[@]+"${speed[@]}"} --dry-run
  up
  local file name rc total=0 failed=""
  for file in "$ROOT"/cmd/vani-demo/scenarios/*.json; do
    [ -f "$file" ] || die "no scenarios in cmd/vani-demo/scenarios"
    name="$(basename "$file" .json)"
    total=$((total + 1))
    rc=0
    demo play "$name" --record "$name" ${speed[@]+"${speed[@]}"} || rc=$?
    case "$rc" in
      0) ;;
      3) die "the demo app is gone at $name; $((total - 1)) scenarios were tried before it" ;;
      130) exit 130 ;;
      *) failed="$failed $name" ;;
    esac
  done
  [ -z "$failed" ] || die "not recorded:$failed (of $total)"
  echo "recorded $total scenarios"
}

tour() {
  local args=() name=tour own=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --labs) args+=(--labs); name=tour-labs ;;
      --all) args+=(--all); name=tour-all ;;
      --name) [ $# -ge 2 ] || die "--name needs a value"; args+=(--record "$2"); own=1; shift ;;
      --name=*) args+=(--record "${1#--name=}"); own=1 ;;
      --record|--record=*) args+=("$1"); own=1; if [ "$1" = --record ]; then [ $# -ge 2 ] || die "--record needs a value"; args+=("$2"); shift; fi ;;
      *) args+=("$1") ;;
    esac
    shift
  done
  [ "$own" = 1 ] || args+=(--record "$name")
  build_go
  # --print only writes the scenario out: no app is needed for it.
  case " ${args[*]} " in
    *" --print "*) ;;
    *) checked tour "${args[@]}" --print; up ;;
  esac
  demo tour "${args[@]}"
}

down() {
  [ $# -eq 0 ] || die "down takes no arguments"
  [ -x "$DEMO" ] || build_go
  local rc=0
  demo quit || rc=$?
  # 3 is "not running", which is what down is for.
  [ "$rc" -eq 0 ] || [ "$rc" -eq 3 ] || exit "$rc"
}

# Every surface in the catalog must be shown by some scenario, or lie above one that is.
check() {
  [ $# -eq 0 ] || die "check takes no arguments"
  build_go
  demo scenarios check
  command -v jq >/dev/null 2>&1 || die "jq is not on PATH, so surface coverage was NOT CHECKED"
  local missing
  missing="$(jq -r -n --slurpfile c "$ROOT/cmd/vani-demo/catalog.json" '
    ($c[0].surfaces | map({(.id): (.parent // "")}) | add) as $up
    | def path(id): if id == "" then empty else id, path($up[id] // "") end;
      [inputs | .steps[] | select(.op == "show") | path(.args.surface)] as $seen
    | $c[0].surfaces[].id | select(. as $id | $seen | index($id) | not)
  ' "$ROOT"/cmd/vani-demo/scenarios/*.json)" || die "surface coverage could not be computed"
  [ -z "$missing" ] || die "no scenario shows: $(echo "$missing" | tr '\n' ' ')"
  echo "every catalog surface is shown by a scenario"
}

[ $# -gt 0 ] || { usage; exit 2; }
command="$1"; shift
for word in "$@"; do
  case "$word" in
    --) break ;;
    -h|--help)
      case "$command" in
        build|up|record|record-all|tour|snap-all|down|check) usage ;;
      esac
      case "$command" in
        build|up|record-all|snap-all|down|check) exit 0 ;;
      esac
      build_go
      demo "$command" -h
      exit 0 ;;
  esac
done
case "$command" in
  -h|--help|help) usage; if [ -x "$DEMO" ]; then "$DEMO" help; fi ;;
  build)
    [ $# -eq 0 ] || [ "$*" = --rebuild ] || die "build takes only --rebuild"
    build_go force
    if [ $# -eq 1 ]; then build_app force; else build_app; fi ;;
  up) up "$@" ;;
  record) record "$@" ;;
  record-all) record_all "$@" ;;
  tour) tour "$@" ;;
  snap-all) [ -z "$(first_word "$@")" ] || die "snap-all takes no name"; up; demo snap --all "$@" ;;
  down) down "$@" ;;
  check) check "$@" ;;
  *) build_go; demo "$command" "$@" ;;
esac
