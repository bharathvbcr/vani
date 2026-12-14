#!/bin/bash
# Shared compliance staging and verification script driven by docs/compliance-manifest.json.
#
# Usage:
#   scripts/compliance.sh verify-source
#   scripts/compliance.sh stage <target> <dir>
#   scripts/compliance.sh verify <target> <dir>
#   scripts/compliance.sh required-notices
#   scripts/compliance.sh license-url
#   scripts/compliance.sh verify-notes <file>
#   scripts/compliance.sh verify-extension
#
# Override the repo root (tests only): VANI_COMPLIANCE_ROOT=/path/to/repo
set -euo pipefail

ROOT="${VANI_COMPLIANCE_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
MANIFEST="$ROOT/docs/compliance-manifest.json"

die() { echo "compliance.sh: $*" >&2; exit 1; }

[ -f "$MANIFEST" ] || die "missing compliance manifest: $MANIFEST"

if command -v python3 >/dev/null 2>&1; then
  exec python3 - "$ROOT" "$MANIFEST" "$@" <<'PY'
import json
import os
import shutil
import sys

root = sys.argv[1]
manifest_path = sys.argv[2]
args = sys.argv[3:]
cmd = args[0] if args else ""

def die(msg: str) -> None:
    sys.stderr.write(f"compliance.sh: {msg}\n")
    sys.exit(1)

try:
    with open(manifest_path, "r", encoding="utf-8") as f:
        manifest = json.load(f)
except Exception as e:
    die(f"failed to parse {manifest_path}: {e}")

if manifest.get("version") != 1:
    die(f"unsupported manifest version: {manifest.get('version')}")

notice_files = manifest.get("notice_files")
if not isinstance(notice_files, list) or len(notice_files) == 0:
    die("manifest notice_files must be a non-empty list")

targets = manifest.get("targets", {})

def read_line(path: str, line_num: int) -> str:
    with open(path, "r", encoding="utf-8") as f:
        for idx, line in enumerate(f, start=1):
            if idx == line_num:
                return line.rstrip("\r\n")
    return ""

def verify_source() -> list[str]:
    notices: list[str] = []
    seen: set[str] = set()
    for entry in notice_files:
        src = entry["source"]
        line_num = int(entry["required_notice_line"])
        prefix = entry["required_notice_prefix"]
        full = os.path.join(root, src)
        if not os.path.isfile(full):
            die(f"missing root notice file: {full}")
        if os.path.getsize(full) == 0:
            die(f"root notice file is empty: {full}")
        actual = read_line(full, line_num)
        if not actual.startswith(prefix):
            die(f"{src} line {line_num} must start with '{prefix}' (got: '{actual}')")
        if actual not in seen:
            seen.add(actual)
            notices.append(actual)
    return notices

def target_paths(target: str) -> list[str]:
    if target not in targets:
        die(f"unknown target '{target}' (known: {', '.join(sorted(targets.keys()))})")
    paths = targets[target].get("paths")
    if not isinstance(paths, list) or len(paths) == 0:
        die(f"target '{target}' has no paths")
    return paths

def verify_target(target: str, base_dir: str) -> None:
    if not os.path.isdir(base_dir):
        die(f"target directory does not exist: {base_dir}")
    verify_source()
    for rel in target_paths(target):
        dest = base_dir if rel == "." else os.path.join(base_dir, rel)
        if not os.path.isdir(dest):
            die(f"target '{target}' missing directory: {dest}")
        for entry in notice_files:
            src = entry["source"]
            line_num = int(entry["required_notice_line"])
            prefix = entry["required_notice_prefix"]
            src_path = os.path.join(root, src)
            dst_path = os.path.join(dest, src)
            if not os.path.isfile(dst_path):
                die(f"target '{target}' missing {src} at {dst_path}")
            if os.path.getsize(dst_path) == 0:
                die(f"target '{target}' has empty {src} at {dst_path}")
            with open(src_path, "rb") as sf, open(dst_path, "rb") as df:
                if sf.read() != df.read():
                    die(f"target '{target}' {src} at {dst_path} differs from {src_path}")
            actual = read_line(dst_path, line_num)
            if not actual.startswith(prefix):
                die(f"target '{target}' {dst_path} line {line_num} does not start with '{prefix}'")

def stage_target(target: str, base_dir: str) -> None:
    if not os.path.isdir(base_dir):
        die(f"staging base directory does not exist: {base_dir}")
    verify_source()
    for rel in target_paths(target):
        dest = base_dir if rel == "." else os.path.join(base_dir, rel)
        os.makedirs(dest, exist_ok=True)
        for entry in notice_files:
            src = entry["source"]
            shutil.copyfile(os.path.join(root, src), os.path.join(dest, src))
    verify_target(target, base_dir)

def verify_notes(notes_file: str) -> None:
    if not os.path.isfile(notes_file):
        die(f"release notes file does not exist: {notes_file}")
    notices = verify_source()
    with open(notes_file, "r", encoding="utf-8") as f:
        body = f.read()
    for line in notices:
        if line not in body:
            die(f"release notes '{notes_file}' missing Required Notice line: {line}")

if cmd == "verify-source":
    verify_source()
elif cmd == "stage":
    if len(args) != 3:
        die("usage: scripts/compliance.sh stage <target> <dir>")
    stage_target(args[1], args[2])
elif cmd == "verify":
    if len(args) != 3:
        die("usage: scripts/compliance.sh verify <target> <dir>")
    verify_target(args[1], args[2])
elif cmd == "required-notices":
    for line in verify_source():
        print(line)
elif cmd == "license-url":
    print(manifest.get("license_url", ""))
elif cmd == "verify-notes":
    if len(args) != 2:
        die("usage: scripts/compliance.sh verify-notes <file>")
    verify_notes(args[1])
elif cmd == "verify-extension":
    verify_source()
    verify_target("extension_chrome", os.path.join(root, "extension", "dist-chrome"))
    verify_target("extension_safari", os.path.join(root, "extension", "dist-safari"))
else:
    die(f"unknown command '{cmd}' (expected: verify-source | stage | verify | required-notices | license-url | verify-notes | verify-extension)")
PY
elif command -v bun >/dev/null 2>&1 || command -v node >/dev/null 2>&1; then
  RUNNER="$(command -v bun || command -v node)"
  exec "$RUNNER" -e '
const fs = require("node:fs");
const path = require("node:path");
const [root, manifestPath, cmd = "", ...rest] = process.argv.slice(1);
const die = (msg) => { console.error(`compliance.sh: ${msg}`); process.exit(1); };
const m = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
if (m.version !== 1) die(`unsupported manifest version: ${m.version}`);
if (!Array.isArray(m.notice_files) || m.notice_files.length === 0) die("manifest notice_files must be a non-empty list");
const lineAt = (p, n) => (fs.readFileSync(p, "utf8").split(/\r?\n/)[n - 1] ?? "");
const verifySource = () => {
  const out = [];
  for (const e of m.notice_files) {
    const full = path.join(root, e.source);
    if (!fs.existsSync(full)) die(`missing root notice file: ${full}`);
    if (fs.statSync(full).size === 0) die(`root notice file is empty: ${full}`);
    const actual = lineAt(full, e.required_notice_line);
    if (!actual.startsWith(e.required_notice_prefix)) die(`${e.source} line ${e.required_notice_line} must start with ${e.required_notice_prefix}`);
    if (!out.includes(actual)) out.push(actual);
  }
  return out;
};
const targetPaths = (t) => {
  const cfg = m.targets?.[t];
  if (!cfg || !Array.isArray(cfg.paths) || cfg.paths.length === 0) die(`unknown target ${t}`);
  return cfg.paths;
};
const verifyTarget = (t, baseDir) => {
  if (!fs.existsSync(baseDir)) die(`target directory does not exist: ${baseDir}`);
  verifySource();
  for (const rel of targetPaths(t)) {
    const dest = rel === "." ? baseDir : path.join(baseDir, rel);
    if (!fs.existsSync(dest)) die(`target ${t} missing directory: ${dest}`);
    for (const e of m.notice_files) {
      const sp = path.join(root, e.source), dp = path.join(dest, e.source);
      if (!fs.existsSync(dp)) die(`target ${t} missing ${e.source} at ${dp}`);
      if (!fs.readFileSync(sp).equals(fs.readFileSync(dp))) die(`target ${t} ${e.source} at ${dp} differs from ${sp}`);
      if (!lineAt(dp, e.required_notice_line).startsWith(e.required_notice_prefix)) die(`target ${t} ${dp} missing prefix`);
    }
  }
};
const stageTarget = (t, baseDir) => {
  if (!fs.existsSync(baseDir)) die(`staging base directory does not exist: ${baseDir}`);
  verifySource();
  for (const rel of targetPaths(t)) {
    const dest = rel === "." ? baseDir : path.join(baseDir, rel);
    fs.mkdirSync(dest, { recursive: true });
    for (const e of m.notice_files) fs.copyFileSync(path.join(root, e.source), path.join(dest, e.source));
  }
  verifyTarget(t, baseDir);
};
if (cmd === "verify-source") verifySource();
else if (cmd === "stage") stageTarget(rest[0], rest[1]);
else if (cmd === "verify") verifyTarget(rest[0], rest[1]);
else if (cmd === "required-notices") console.log(verifySource().join("\n"));
else if (cmd === "license-url") console.log(m.license_url || "");
else if (cmd === "verify-notes") {
  const body = fs.readFileSync(rest[0], "utf8");
  for (const line of verifySource()) if (!body.includes(line)) die(`release notes missing Required Notice line: ${line}`);
} else if (cmd === "verify-extension") {
  verifySource();
  verifyTarget("extension_chrome", path.join(root, "extension", "dist-chrome"));
  verifyTarget("extension_safari", path.join(root, "extension", "dist-safari"));
} else die(`unknown command ${cmd}`);
' "$ROOT" "$MANIFEST" "$@"
else
  die "python3, bun, or node is required to parse $MANIFEST"
fi
