#!/usr/bin/env python3
"""Unit tests for scripts/sync_metadata.py drift and parity gates."""

from __future__ import annotations

import json
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sync_metadata

REPO_ROOT = Path(__file__).resolve().parent.parent


def copy_minimal_repo(dst: Path) -> None:
    files = [
        "internal/posting/posting.go",
        "extension/static/manifest.json",
        "macos/Support/App-Info.plist",
        "macos/Support/Extension-Info.plist",
        "CHANGELOG.md",
        "README.md",
        "extension/README.md",
        "docs/product-metadata.json",
        "assets/extension-popup.png",
        "assets/vani-apply.png",
        "cmd/vani/main.go",
        "decide/go.mod",
        "rkb/go.mod",
    ]
    for rel in files:
        src = REPO_ROOT / rel
        target = dst / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(src, target)


class SyncMetadataTests(unittest.TestCase):
    def test_repo_is_in_sync_and_has_expected_facts(self) -> None:
        meta = sync_metadata.build_metadata(REPO_ROOT)
        self.assertEqual(meta["adapter_count"], 40)
        self.assertEqual(len(meta["adapters"]), 40)  # type: ignore[arg-type]
        self.assertEqual(meta["go_binary"], "cmd/vani")
        self.assertEqual(meta["extension"]["runtime"], "TypeScript")  # type: ignore[index]
        self.assertIn("SAP SuccessFactors", meta["extension"]["autorun_platforms"])  # type: ignore[index]
        self.assertEqual(meta["version"], "0.2.0")
        self.assertEqual(sync_metadata.run_sync(REPO_ROOT, check_only=True), [])

    def test_check_fails_when_all_ats_diverges(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            copy_minimal_repo(root)
            posting = root / "internal/posting/posting.go"
            posting.write_text(
                posting.read_text(encoding="utf-8").replace("\tPage,\n", ""),
                encoding="utf-8",
            )
            stale = sync_metadata.run_sync(root, check_only=True)
            self.assertIn("docs/product-metadata.json", stale)
            self.assertIn("README.md", stale)

    def test_check_fails_when_readme_diverges(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            copy_minimal_repo(root)
            readme = root / "README.md"
            readme.write_text(
                readme.read_text(encoding="utf-8").replace("Vani polls 40 ATS", "Vani polls 30 ATS"),
                encoding="utf-8",
            )
            stale = sync_metadata.run_sync(root, check_only=True)
            self.assertEqual(stale, ["README.md"])

    def test_check_fails_when_extension_readme_diverges(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            copy_minimal_repo(root)
            ext_readme = root / "extension/README.md"
            ext_readme.write_text(
                ext_readme.read_text(encoding="utf-8").replace(" and SAP SuccessFactors", ""),
                encoding="utf-8",
            )
            stale = sync_metadata.run_sync(root, check_only=True)
            self.assertEqual(stale, ["extension/README.md"])

    def test_check_fails_when_version_manifest_diverges(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            copy_minimal_repo(root)
            manifest_path = root / "extension/static/manifest.json"
            data = json.loads(manifest_path.read_text(encoding="utf-8"))
            data["version"] = "0.1.0"
            manifest_path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "Version mismatch"):
                sync_metadata.build_metadata(root)

    def test_check_fails_when_screenshot_missing(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            copy_minimal_repo(root)
            (root / "assets/vani-apply.png").unlink()
            with self.assertRaisesRegex(ValueError, "Missing or empty screenshot"):
                sync_metadata.build_metadata(root)


if __name__ == "__main__":
    unittest.main()
