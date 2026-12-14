#!/usr/bin/env python3
"""Generate docs/product-metadata.json from canonical Vani source files and sync
marker-delimited documentation blocks in README.md and extension/README.md.

Canonical sources:
  - internal/posting/posting.go          (AllATS constants & codes)
  - extension/static/manifest.json       (version, manifest_version, content_scripts matches)
  - macos/Support/App-Info.plist         (CFBundleShortVersionString, LSMinimumSystemVersion)
  - macos/Support/Extension-Info.plist   (CFBundleShortVersionString)
  - CHANGELOG.md                         (latest released version heading)
  - cmd/                                 (Go CLI binaries)
  - assets/                              (UI screenshots)

Usage:
  python3 scripts/sync_metadata.py          generate manifest and sync docs in place
  python3 scripts/sync_metadata.py --check  fail if manifest, docs, versions, or assets drift
"""

from __future__ import annotations

import argparse
import json
import plistlib
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

DISPLAY_NAMES: dict[str, str] = {
    "Greenhouse": "Greenhouse",
    "Lever": "Lever",
    "Ashby": "Ashby",
    "Workday": "Workday",
    "Amazon": "Amazon",
    "Google": "Google",
    "Apple": "Apple",
    "Eightfold": "Eightfold",
    "Jibe": "Jibe",
    "Gem": "Gem",
    "SmartRecruiters": "SmartRecruiters",
    "IBM": "IBM",
    "Avature": "Avature",
    "DEShaw": "D. E. Shaw",
    "Atlassian": "Atlassian",
    "Meta": "Meta",
    "Jobvite": "Jobvite",
    "OracleHCM": "Oracle HCM",
    "Rippling": "Rippling",
    "Workable": "Workable",
    "Recruitee": "Recruitee",
    "Pinpoint": "Pinpoint",
    "BambooHR": "BambooHR",
    "Personio": "Personio",
    "Breezy": "Breezy",
    "Teamtailor": "Teamtailor",
    "HireHive": "HireHive",
    "HiBob": "HiBob",
    "Manatal": "Manatal",
    "JazzHR": "JazzHR",
    "ICIMS": "iCIMS",
    "TikTok": "TikTok",
    "TalentBrew": "TalentBrew",
    "Himalayas": "Himalayas",
    "RemoteOK": "Remote OK",
    "ZipRecruiter": "ZipRecruiter",
    "Dice": "Dice",
    "Adzuna": "Adzuna",
    "Feed": "XML feeds",
    "Page": "generic careers pages",
}

HOST_PLATFORM_RULES: list[tuple[re.Pattern[str], str]] = [
    (re.compile(r"greenhouse\.io$"), "Greenhouse"),
    (re.compile(r"lever\.co$"), "Lever"),
    (re.compile(r"ashbyhq\.com$"), "Ashby"),
    (re.compile(r"myworkday(jobs|site)\.com$"), "Workday"),
    (re.compile(r"smartrecruiters\.com$"), "SmartRecruiters"),
    (re.compile(r"workable\.com$"), "Workable"),
    (re.compile(r"icims\.com$"), "iCIMS"),
    (re.compile(r"bamboohr\.com$"), "BambooHR"),
    (re.compile(r"jobvite\.com$"), "Jobvite"),
    (re.compile(r"(successfactors|sapsf)\.(com|eu)$"), "SAP SuccessFactors"),
]

SCREENSHOTS: list[dict[str, str]] = [
    {
        "id": "extension-popup",
        "title": "Vani Apply browser extension popup",
        "path": "assets/extension-popup.png",
        "portfolio_path": "/assets/vani/extension-popup.png",
        "alt": (
            "Vani Apply browser extension popup showing form readiness meter, "
            "Fill form action, and detected questions on a synthetic Greenhouse application"
        ),
    },
    {
        "id": "vani-apply",
        "title": "Vani Apply job resume attachment",
        "path": "assets/vani-apply.png",
        "portfolio_path": "/assets/vani/vani-apply.png",
        "alt": (
            "Vani Apply interface binding a redacted PDF resume locally to a "
            "synthetic job posting"
        ),
    },
]

SEMVER_RE = re.compile(r"^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$")


def parse_all_ats(posting_go: Path) -> list[dict[str, str]]:
    text = posting_go.read_text(encoding="utf-8")

    const_codes: dict[str, str] = {}
    for m in re.finditer(r"^\s*([A-Za-z0-9_]+)\s+ATS\s*=\s*\"([^\"]+)\"", text, re.MULTILINE):
        const_codes[m.group(1)] = m.group(2)

    slice_match = re.search(r"var\s+AllATS\s*=\s*\[\]ATS\s*\{(.*?)\}", text, re.DOTALL)
    if not slice_match:
        raise ValueError(f"Could not find `var AllATS = []ATS{{...}}` in {posting_go}")

    adapters: list[dict[str, str]] = []
    seen: set[str] = set()
    for raw_line in slice_match.group(1).splitlines():
        line = re.sub(r"//.*$", "", raw_line).strip().rstrip(",").strip()
        if not line:
            continue
        if line not in const_codes:
            raise ValueError(f"AllATS entry {line!r} has no ATS const definition in {posting_go}")
        if line in seen:
            raise ValueError(f"Duplicate AllATS entry {line!r} in {posting_go}")
        seen.add(line)
        adapters.append(
            {
                "const": line,
                "name": DISPLAY_NAMES.get(line, line),
                "code": const_codes[line],
            }
        )

    if not adapters:
        raise ValueError(f"AllATS is empty in {posting_go}")
    return adapters


def parse_cmd_binaries(cmd_dir: Path) -> list[str]:
    if not cmd_dir.is_dir():
        raise ValueError(f"cmd directory missing: {cmd_dir}")
    bins: list[str] = []
    for entry in sorted(cmd_dir.iterdir()):
        if entry.is_dir() and any(entry.glob("*.go")):
            bins.append(f"cmd/{entry.name}")
    if not bins:
        raise ValueError(f"No Go binaries found under {cmd_dir}")
    return bins


def parse_plist(plist_path: Path) -> dict[str, object]:
    with plist_path.open("rb") as f:
        data = plistlib.load(f)
    if not isinstance(data, dict):
        raise ValueError(f"Invalid plist dictionary in {plist_path}")
    return data


def parse_changelog_version(changelog_path: Path) -> str:
    text = changelog_path.read_text(encoding="utf-8")
    for m in re.finditer(r"^##\s+\[([^\]]+)\]", text, re.MULTILINE):
        ver = m.group(1).strip()
        if ver.lower() == "unreleased":
            continue
        if not SEMVER_RE.match(ver):
            raise ValueError(f"Invalid semver heading [{ver}] in {changelog_path}")
        return ver
    raise ValueError(f"No released version heading found in {changelog_path}")


def extract_autorun_platforms(matches: list[str]) -> list[str]:
    platforms: list[str] = []
    seen: set[str] = set()
    for pattern in matches:
        host_match = re.match(r"^https?://([^/]+)/", pattern)
        if not host_match:
            raise ValueError(f"Unsupported content_scripts match pattern: {pattern!r}")
        host = host_match.group(1).lstrip("*.")
        matched_name = None
        for regex, platform in HOST_PLATFORM_RULES:
            if regex.search(host):
                matched_name = platform
                break
        if matched_name is None:
            raise ValueError(
                f"Unmapped extension auto-run host {host!r} in pattern {pattern!r}; "
                "update HOST_PLATFORM_RULES in scripts/sync_metadata.py"
            )
        if matched_name not in seen:
            seen.add(matched_name)
            platforms.append(matched_name)
    return platforms


def build_metadata(root: Path = ROOT) -> dict[str, object]:
    adapters = parse_all_ats(root / "internal/posting/posting.go")
    cmd_binaries = parse_cmd_binaries(root / "cmd")

    manifest_path = root / "extension/static/manifest.json"
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    ext_version = str(manifest.get("version", "")).strip()
    if not SEMVER_RE.match(ext_version):
        raise ValueError(f"Invalid extension manifest version {ext_version!r}")

    app_plist = parse_plist(root / "macos/Support/App-Info.plist")
    ext_plist = parse_plist(root / "macos/Support/Extension-Info.plist")
    app_version = str(app_plist.get("CFBundleShortVersionString", "")).strip()
    ext_plist_version = str(ext_plist.get("CFBundleShortVersionString", "")).strip()
    changelog_version = parse_changelog_version(root / "CHANGELOG.md")

    versions = {
        "app_info_plist": app_version,
        "extension_info_plist": ext_plist_version,
        "extension_manifest": ext_version,
        "changelog": changelog_version,
    }
    unique_versions = set(versions.values())
    if len(unique_versions) != 1:
        details = ", ".join(f"{k}={v}" for k, v in versions.items())
        raise ValueError(f"Version mismatch across manifests and CHANGELOG.md: {details}")

    content_scripts = manifest.get("content_scripts") or []
    matches: list[str] = []
    for cs in content_scripts:
        for pat in cs.get("matches", []):
            if pat not in matches:
                matches.append(pat)
    autorun_platforms = extract_autorun_platforms(matches)

    for shot in SCREENSHOTS:
        shot_path = root / shot["path"]
        if not shot_path.is_file() or shot_path.stat().st_size == 0:
            raise ValueError(f"Missing or empty screenshot asset: {shot['path']}")

    nested_modules = [
        name for name in ("decide", "rkb") if (root / name / "go.mod").is_file()
    ]

    return {
        "schema_version": 1,
        "name": "Vani",
        "version": app_version,
        "versions": versions,
        "go_binary": cmd_binaries[0],
        "cmd_binaries": cmd_binaries,
        "runtimes": {
            "cli": {
                "language": "Go",
                "binary": cmd_binaries[0],
                "nested_modules": nested_modules,
            },
            "desktop_app": {
                "name": str(app_plist.get("CFBundleDisplayName", "Vani Apply")),
                "language": "Swift",
                "platform": f"macOS {app_plist.get('LSMinimumSystemVersion', '14.0')}+",
                "minimum_os": str(app_plist.get("LSMinimumSystemVersion", "14.0")),
                "bundle_id": str(app_plist.get("CFBundleIdentifier", "")),
            },
            "extension": {
                "name": str(manifest.get("name", "Vani Apply")),
                "runtime": "TypeScript",
                "manifest_version": int(manifest.get("manifest_version", 3)),
                "browsers": ["Chrome", "Safari"],
                "bundle_id": str(ext_plist.get("CFBundleIdentifier", "")),
            },
        },
        "adapter_count": len(adapters),
        "adapters": adapters,
        "extension": {
            "runtime": "TypeScript",
            "manifest_version": int(manifest.get("manifest_version", 3)),
            "version": ext_version,
            "browsers": ["Chrome", "Safari"],
            "autorun_platform_count": len(autorun_platforms),
            "autorun_platforms": autorun_platforms,
            "autorun_match_patterns": matches,
        },
        "screenshots": SCREENSHOTS,
    }


def format_list_english(items: list[str]) -> str:
    if not items:
        return ""
    if len(items) == 1:
        return items[0]
    return f"{', '.join(items[:-1])} and {items[-1]}"


def build_readme_replacements(meta: dict[str, object]) -> dict[str, str]:
    count = int(meta["adapter_count"])  # type: ignore[arg-type]
    adapters: list[dict[str, str]] = meta["adapters"]  # type: ignore[assignment]
    adapter_list = ", ".join(f"{a['name']} (`{a['code']}`)" for a in adapters)

    shots: list[dict[str, str]] = meta["screenshots"]  # type: ignore[assignment]
    shot_lines = [
        "## Screenshots",
        "",
        "| Vani Apply — Browser Extension Popup | Vani Apply — Local Resume Attachment |",
        "|---|---|",
        (
            f"| <img src=\"{shots[0]['path']}\" alt=\"{shots[0]['alt']}\" width=\"360\" /> "
            f"| <img src=\"{shots[1]['path']}\" alt=\"{shots[1]['alt']}\" width=\"480\" /> |"
        ),
    ]

    return {
        "intro-summary": (
            f"A personal job-search pipeline, resume studio, and application autofill suite. "
            f"Vani polls {count} ATS and careers sources, filters and deduplicates postings "
            f"deterministically, runs calibrated role triage and ranking against your skill "
            f"knowledge base, and serves results to the **Vani Apply** macOS app and browser "
            f"extension (Chrome and Safari)."
        ),
        "mermaid-ingest": "\n".join(
            [
                "```mermaid",
                "flowchart LR",
                '  subgraph Fetch["1. Ingest (Deterministic)"]',
                f'    ATS["{count} ATS APIs + Careers Pages"] --> Pipe["Fetch, Deduplicate & Liveness"]',
                '    Ext["Chrome / Safari Extension"] -->|"vani jobs ingest"| Pipe',
                '    Pipe --> Filter["Hard Exclusions & Tracks"]',
                "  end",
                "",
                '  subgraph Judge["2. Triage & Rank (Rule 7)"]',
                '    Filter --> Model["Primary Triage (OpenRouter / Lappi / Claude)"]',
                '    Model <-->|"Disagreements & Low-p Escalation"| Shadow["Shadow / LLM Escalation"]',
                '    Model --> Rank["Rank: DevPrism + Tessl Metal + LCA / Employer"]',
                "  end",
                "",
                '  subgraph Apply["3. Review & Apply (Human-in-the-Loop)"]',
                '    Rank --> Digest["Daily Digest & Export (.xlsx)"]',
                '    Rank --> App["Vani Apply Mac App & CLI"]',
                '    App <-->|"Bank, Covers, Tailor & Log"| Ext2["Browser Extension Autofill"]',
                "  end",
                "```",
            ]
        ),
        "ingestion-adapters": (
            f"- **Ingestion (`watchlist` + extension):** Polls {count} built-in sources: "
            f"{adapter_list}, plus pages crawled in your browser and Indeed jobs a Claude "
            f"session fetches through Indeed's connector (`skills/indeed-to-vani`). Only hosts "
            f"in `allowed_hosts` are contacted."
        ),
        "screenshots": "\n".join(shot_lines),
        "setup-tip": "\n".join(
            [
                "> [!TIP]",
                (
                    f"> New to Vani? Start with **[docs/ONBOARDING.md](docs/ONBOARDING.md)** (minimal "
                    f"portable setup & optional layers). For the full setup (manual `go.work`, Keychain, "
                    f"`-tags tessl`, all {count} board flags, `exclude`, `launchd`), follow "
                    f"**[docs/SETUP.md](docs/SETUP.md)**."
                ),
            ]
        ),
        "cli-commands-table": "\n".join(
            [
                "| Group | Common Commands | Purpose |",
                "|---|---|---|",
                "| **Setup & Config** | `init`, `config check`, `config exclude`, `config motivation` | Initialize/validate config, exclusions, motivation notes |",
                f"| **Watchlist** | `watchlist list \\| add \\| remove \\| discover`, `logos refresh` | Manage {count} board types, discover boards via freehire.me, manage tombstones |",
                "| **Pipeline** | `run-once`, `run-request`, `daemon`, `digest`, `status`, `runs list\\|show\\|failures` | Execute scheduled/scoped runs, write digests, inspect failures & spend |",
                "| **Jobs & Resumes** | `jobs list\\|shortlist\\|show\\|stats\\|folders\\|gaps\\|export\\|mark\\|note\\|retriage\\|resume\\|cover` | Browse ranked roles, track interview stages, tailor resumes/letters, export `.xlsx` |",
                "| **Triage & Tuning** | `prefilter`, `retriage`, `rescore`, `kb sync`, `kbmatch`, `semantic warm\\|status` | Dry-run exclusions, reopen policy drops, sync DevPrism bullets, warm Metal vectors |",
                "| **Learning & Audit** | `label`, `eval`, `audit`, `relevance`, `rankfit`, `doctor`, `teacher`, `auditor` | Weekly stratified audits, Platt/weight fitting, Opus pipeline diagnostics |",
            ]
        ),
        "docs-table": "\n".join(
            [
                "| Topic | Guide |",
                "|---|---|",
                "| **New-User Onboarding** | [docs/ONBOARDING.md](docs/ONBOARDING.md) — Portable `go.work`, minimal setup, optional layers, no-code board setup (`fd`/`pg`/extension) |",
                f"| **Installation & Configuration** | [docs/SETUP.md](docs/SETUP.md) — Local checkout setup, keys, Metal (`-tags tessl`), all {count} ATS flags, `exclude`, `launchd` |",
                "| **Agent Developer Guides** | [docs/ADAPTER_GUIDE.md](docs/ADAPTER_GUIDE.md) (building ATS adapters) & [docs/KNOWLEDGE_BASE_GUIDE.md](docs/KNOWLEDGE_BASE_GUIDE.md) (`bank.json`, selections, `rkb`, `kbsync.Eligible`) |",
                "| **Runtime & Internals** | [docs/RUNTIME.md](docs/RUNTIME.md) — Config/state pair, Rule 7, KB eligibility, Resume Studio, `doctor`, locks, liveness, cloud shadow, idle warm |",
                "| **macOS App & Agent** | [macos/README.md](macos/README.md) — Vani Apply SwiftUI app, Resume Studio, schedule agent, Apple Foundation Models (`vani-fm`) |",
                "| **Browser Extension** | [extension/README.md](extension/README.md) — Chrome & Safari autofill, Workday crawler, native messaging, privacy/security impact |",
                "| **Automation & Agents** | [skills/cli-anything-vani/SKILL.md](skills/cli-anything-vani/SKILL.md) — JSON envelopes, error codes, backlog workflows (`VANI_NO_KEYCHAIN=1`) |",
                "| **Career Tracks & Similarity** | [docs/TRACKS.md](docs/TRACKS.md), [docs/SIMILARITY.md](docs/SIMILARITY.md), [docs/EXTENSION_INGEST.md](docs/EXTENSION_INGEST.md) |",
                "| **Enrichment Badges** | [docs/LCA.md](docs/LCA.md) (DOL H-1B history), [docs/EMPLOYER.md](docs/EMPLOYER.md) (IRS/IPEDS cap-exempt/nonprofit) |",
                "| **Ranking, Benchmarks & Legal** | [docs/RANKING_PLAN.md](docs/RANKING_PLAN.md), [docs/BENCHMARKS.md](docs/BENCHMARKS.md), [docs/FOLLOWUPS.md](docs/FOLLOWUPS.md), [docs/LEGAL.md](docs/LEGAL.md), [docs/RELEASE.md](docs/RELEASE.md) |",
            ]
        ),
    }


def build_extension_readme_replacements(meta: dict[str, object]) -> dict[str, str]:
    ext: dict[str, object] = meta["extension"]  # type: ignore[assignment]
    platforms: list[str] = ext["autorun_platforms"]  # type: ignore[assignment]
    shots: list[dict[str, str]] = meta["screenshots"]  # type: ignore[assignment]
    return {
        "autorun-platforms": (
            f"It runs automatically on {format_list_english(platforms)} pages. "
            f"On any other site, open the popup: it runs on that page for that click only (`activeTab`)."
        ),
        "extension-screenshots": (
            f'<p align="center">\n'
            f'  <img src="../{shots[0]["path"]}" alt="{shots[0]["alt"]}" width="360" />\n'
            f"</p>"
        ),
    }


def sync_marker_blocks(content: str, replacements: dict[str, str], label: str) -> str:
    required = list(replacements.keys())
    known = set(required)

    for open_match in re.finditer(r"<!--\s*sync:metadata\b", content):
        close_idx = content.find("-->", open_match.start())
        next_open = content.find("<!--", open_match.start() + 4)
        if close_idx == -1 or (next_open != -1 and next_open < close_idx):
            raise ValueError(
                f"{label}: malformed or unclosed sync:metadata marker near offset {open_match.start()}"
            )

    marker_re = re.compile(r"<!--\s*sync:metadata([^\n]*?)-->")
    strict_re = re.compile(r"^<!-- sync:metadata:([a-z0-9-]+):(start|end) -->$")

    occurrences: dict[str, tuple[int, int]] = {}
    spans: list[tuple[str, str, int, int]] = []
    for m in marker_re.finditer(content):
        raw = m.group(0)
        parsed = strict_re.match(raw)
        if not parsed:
            raise ValueError(f"{label}: malformed sync:metadata marker {raw!r} at offset {m.start()}")
        block_id, kind = parsed.group(1), parsed.group(2)
        if block_id not in known:
            raise ValueError(f"{label}: unknown sync:metadata block {block_id!r} at offset {m.start()}")
        key = f"{block_id}:{kind}"
        if key in occurrences:
            raise ValueError(f"{label}: duplicate marker {raw!r} at offset {m.start()}")
        occurrences[key] = (m.start(), m.end())
        spans.append((block_id, kind, m.start(), m.end()))

    blocks: list[tuple[str, int, int]] = []
    for block_id in required:
        start = occurrences.get(f"{block_id}:start")
        end = occurrences.get(f"{block_id}:end")
        if not start:
            raise ValueError(f"{label}: missing start marker <!-- sync:metadata:{block_id}:start -->")
        if not end:
            raise ValueError(f"{label}: missing end marker <!-- sync:metadata:{block_id}:end -->")
        if end[0] < start[0]:
            raise ValueError(f"{label}: end marker appears before start marker for {block_id!r}")
        blocks.append((block_id, start[1], end[0]))

    open_block: str | None = None
    for block_id, kind, _, _ in spans:
        if kind == "start":
            if open_block is not None:
                raise ValueError(f"{label}: nested marker {block_id!r} inside {open_block!r}")
            open_block = block_id
        else:
            if open_block != block_id:
                raise ValueError(f"{label}: mismatched end marker {block_id!r} while inside {open_block!r}")
            open_block = None

    next_content = content
    for block_id, start_end, end_start in sorted(blocks, key=lambda item: item[1], reverse=True):
        body = replacements[block_id]
        next_content = f"{next_content[:start_end]}\n{body}\n{next_content[end_start:]}"
    return next_content


def run_sync(root: Path = ROOT, check_only: bool = False) -> list[str]:
    meta = build_metadata(root)
    manifest_text = json.dumps(meta, indent=2) + "\n"

    manifest_path = root / "docs/product-metadata.json"
    readme_path = root / "README.md"
    ext_readme_path = root / "extension/README.md"

    targets: list[tuple[str, Path, str]] = [
        ("docs/product-metadata.json", manifest_path, manifest_text),
        (
            "README.md",
            readme_path,
            sync_marker_blocks(
                readme_path.read_text(encoding="utf-8"),
                build_readme_replacements(meta),
                "README.md",
            ),
        ),
        (
            "extension/README.md",
            ext_readme_path,
            sync_marker_blocks(
                ext_readme_path.read_text(encoding="utf-8"),
                build_extension_readme_replacements(meta),
                "extension/README.md",
            ),
        ),
    ]

    stale: list[str] = []
    for label, path, expected in targets:
        current = path.read_text(encoding="utf-8") if path.is_file() else None
        if current != expected:
            stale.append(label)
            if not check_only:
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(expected, encoding="utf-8")

    return stale


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Generate Vani product metadata and sync docs.")
    parser.add_argument(
        "--check",
        action="store_true",
        help="Fail with non-zero status if docs/product-metadata.json, docs, or versions are stale.",
    )
    parser.add_argument(
        "--root",
        type=Path,
        default=ROOT,
        help="Repository root directory (defaults to repo containing this script).",
    )
    args = parser.parse_args(argv)

    try:
        stale = run_sync(root=args.root.resolve(), check_only=args.check)
    except Exception as exc:
        print(f"sync_metadata.py: {exc}", file=sys.stderr)
        return 1

    if not stale:
        print("Vani product metadata and docs are in sync.")
        return 0

    if args.check:
        print(
            f"Vani metadata/docs are stale: {', '.join(stale)}. "
            "Run `python3 scripts/sync_metadata.py`.",
            file=sys.stderr,
        )
        return 1

    print(f"Updated Vani metadata/docs: {', '.join(stale)}.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
