import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import {
  MANIFEST_PATH,
  PRIVACY_MD_PATH,
  VANI_ROOT,
  loadPrivacyManifest,
  renderPrivacyMarkdown,
} from "../../scripts/sync-privacy-manifest.mjs";

const readRepoFile = (relPath: string): string => readFileSync(resolve(VANI_ROOT, relPath), "utf8");

describe("privacy manifest and disclosure drift checks", () => {
  const manifest = loadPrivacyManifest(MANIFEST_PATH);

  test("PRIVACY.md matches docs/privacy-data-flows.json", () => {
    const actual = readFileSync(PRIVACY_MD_PATH, "utf8");
    const expected = renderPrivacyMarkdown(manifest);
    expect(actual).toBe(expected);
  });

  test("canonical manifest documents required storage, opt-in submission, and AI flows", () => {
    // The policy lives in this public repository (PRIVACY.md), so the link resolves wherever the repo does.
    expect(manifest.canonicalPrivacyUrl).toBe("https://github.com/bharathvbcr/vani/blob/main/PRIVACY.md");
    expect(manifest.manifestVersion).toMatch(/^\d{4}-\d{2}-\d{2}\.\d+$/);

    const storageText = JSON.stringify(manifest.localStoragePaths);
    for (const requiredPath of ["chrome.storage.local", "vaniBank", "bank.json", "fill-reports.jsonl", "activity.jsonl"]) {
      expect(storageText).toContain(requiredPath);
    }

    const submitText = JSON.stringify(manifest.optInSubmissionRule);
    expect(submitText).toContain("#submit-arm");
    expect(submitText).toContain("#submit-page");

    const flowsText = JSON.stringify(manifest.externalNetworkFlows);
    expect(flowsText).toContain("llm.provider");
    // The extension's own requests (a listing crawl the user starts) are disclosed, not denied.
    expect(flowsText).toContain("extension_listing_crawl");
    expect(flowsText).toContain("openrouter.ai");
    expect(flowsText).toContain("claude-code");
    expect(flowsText).toContain("antigravity");
    expect(flowsText).toContain("Google");
    expect(flowsText).toContain("manvi");
  });

  test("the manifest carries no personal contact details (public repo): contact goes through GitHub issues", () => {
    const text = JSON.stringify(manifest);
    expect(text).not.toMatch(/mailto:|[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+\.[A-Za-z]{2,}/);
    expect(manifest.contact).toEqual({ issuesUrl: expect.stringMatching(/^https:\/\/github\.com\/[^/]+\/vani\/issues$/), takedownNote: expect.any(String) });
  });

  test("no banned absolute privacy claims appear in manifests, popup UI, or docs", () => {
    const bannedClaims: string[] = [
      ...new Set([
        ...(Array.isArray(manifest.bannedClaims) ? manifest.bannedClaims : []),
        "Never submits",
        "Vani never submits for you",
        "Encryption & Sync Engine",
        "only network traffic",
      ]),
    ];

    const auditedFiles = [
      "extension/static/manifest.json",
      "macos/Support/Extension-Info.plist",
      "extension/static/popup.html",
      "macos/README.md",
      "extension/README.md",
      "macos/Sources/VaniApply/SettingsView.swift",
      "PRIVACY.md",
    ];

    const violations: Array<{ file: string; claim: string }> = [];
    for (const file of auditedFiles) {
      const content = readRepoFile(file);
      const lower = content.toLowerCase();
      for (const claim of bannedClaims) {
        if (lower.includes(claim.toLowerCase())) {
          violations.push({ file, claim });
        }
      }
    }

    expect(violations).toEqual([]);
  });

  test("manifest, popup settings, and macOS Settings link to canonical privacy URL and version", () => {
    const extManifest = JSON.parse(readRepoFile("extension/static/manifest.json")) as {
      homepage_url?: string;
      description?: string;
    };
    expect(extManifest.homepage_url).toBe(manifest.canonicalPrivacyUrl);

    const popupHtml = readRepoFile("extension/static/popup.html");
    const settingsStart = popupHtml.indexOf('id="tab-settings"');
    expect(settingsStart).toBeGreaterThan(-1);
    const settingsSlice = popupHtml.slice(settingsStart);
    expect(settingsSlice).toContain(manifest.canonicalPrivacyUrl);
    expect(settingsSlice).toContain(manifest.manifestVersion);

    const settingsSwift = readRepoFile("macos/Sources/VaniApply/SettingsView.swift");
    expect(settingsSwift).toContain(manifest.canonicalPrivacyUrl);
    expect(settingsSwift).toContain(manifest.manifestVersion);
  });

  test("all AI review providers in cmd/vani/autofillcmd.go appear in docs/privacy-data-flows.json", () => {
    const autofillConfig = readRepoFile("internal/config/autofill.go");
    const autofillCmd = readRepoFile("cmd/vani/autofillcmd.go");

    // Extract const Autofill<Name> = "<value>" from internal/config/autofill.go
    const constMap = new Map<string, string>();
    for (const match of autofillConfig.matchAll(/\b(Autofill[A-Z][A-Za-z0-9]*)\s*=\s*"([^"]+)"/g)) {
      constMap.set(match[1], match[2]);
    }
    expect(constMap.size).toBeGreaterThanOrEqual(3);

    // Extract every config.Autofill<Name> routed in `switch name { case ...: }` in cmd/vani/autofillcmd.go
    const switchStart = autofillCmd.indexOf("switch name {");
    expect(switchStart).toBeGreaterThan(-1);
    const switchSlice = autofillCmd.slice(switchStart, autofillCmd.indexOf("\n\treturn nil,", switchStart));
    const routedProviders = new Set<string>();
    for (const caseMatch of switchSlice.matchAll(/\bcase\s+([^:]+):/g)) {
      for (const match of caseMatch[1].matchAll(/\bconfig\.(Autofill[A-Z][A-Za-z0-9]*)\b/g)) {
        const constName = match[1];
        const value = constMap.get(constName);
        expect(value, `Unmapped provider constant config.${constName} in cmd/vani/autofillcmd.go`).toBeDefined();
        if (value) routedProviders.add(value);
      }
    }
    expect(routedProviders.size).toBeGreaterThanOrEqual(3);

    const declaredProviders = new Set<string>(manifest.autofillReviewProviders);
    const flowProviders = new Set<string>(
      manifest.externalNetworkFlows
        .map((f: { providerId?: string }) => f.providerId)
        .filter((id: string | undefined): id is string => Boolean(id)),
    );

    for (const provider of routedProviders) {
      expect(declaredProviders.has(provider), `Provider "${provider}" missing from autofillReviewProviders`).toBe(true);
      expect(flowProviders.has(provider), `Provider "${provider}" missing from externalNetworkFlows`).toBe(true);
    }
  });

  test("all host_permissions and optional_host_permissions in extension/static/manifest.json appear in docs/privacy-data-flows.json", () => {
    const extManifest = JSON.parse(readRepoFile("extension/static/manifest.json")) as {
      host_permissions: string[];
      optional_host_permissions?: string[];
    };
    const declaredHosts = new Set<string>(manifest.extensionHostPermissions);
    const manifestHosts = new Set<string>(extManifest.host_permissions);

    for (const host of manifestHosts) {
      expect(declaredHosts.has(host), `Host permission "${host}" missing from docs/privacy-data-flows.json`).toBe(true);
    }
    for (const host of declaredHosts) {
      expect(manifestHosts.has(host), `Stale host permission "${host}" in docs/privacy-data-flows.json`).toBe(true);
    }

    const declaredOpt = new Set<string>(manifest.extensionOptionalHostPermissions ?? []);
    const manifestOpt = new Set<string>(extManifest.optional_host_permissions ?? []);
    expect(manifestOpt.has("https://*/*")).toBe(true);
    expect([...declaredOpt].sort()).toEqual([...manifestOpt].sort());
    const optPolicyText = JSON.stringify(manifest.extensionOptionalHostPolicy ?? {});
    expect(optPolicyText).toContain("explicit user click");
    expect(optPolicyText).toContain("revoke");
  });

  test("all 38 built-in ATS and job-board platforms in internal/posting/posting.go appear in docs/privacy-data-flows.json", () => {
    const postingGo = readRepoFile("internal/posting/posting.go");
    const genericCodes = new Set(["fd", "pg", "x"]);
    const codePlatforms = new Set<string>();

    for (const match of postingGo.matchAll(/^\s+[A-Za-z0-9]+\s+ATS\s*=\s*"([^"]+)"/gm)) {
      const code = match[1];
      if (!genericCodes.has(code)) {
        codePlatforms.add(code);
      }
    }

    const declaredCodes = new Set<string>(
      manifest.atsAndJobBoardPlatforms.map((p: { code: string }) => p.code),
    );

    expect(codePlatforms.size).toBe(38);
    expect(declaredCodes.size).toBe(38);
    for (const code of codePlatforms) {
      expect(declaredCodes.has(code), `ATS/job-board code "${code}" missing from docs/privacy-data-flows.json`).toBe(true);
    }
  });
});
