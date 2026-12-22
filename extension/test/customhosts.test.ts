import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  OPTIONAL_HOST_PATTERNS,
  STATIC_HOST_PATTERNS,
  isStaticHostOrigin,
  matchesHostPattern,
} from "../src/hostregistry";
import {
  DYNAMIC_BOOT_SCRIPT,
  DYNAMIC_SCRIPT_PREFIX,
  dynamicScriptId,
  hasCustomOriginPermission,
  isCustomOriginEligible,
  listGrantedCustomOrigins,
  normalizeCustomOrigin,
  reconcileDynamicHostScripts,
  registerCustomOriginScript,
  requestAndRegisterCustomOrigin,
  revokeCustomOrigin,
} from "../src/customhosts";

const g = globalThis as unknown as { chrome?: unknown };
const savedChrome = g.chrome;

afterEach(() => {
  if (savedChrome === undefined) {
    delete g.chrome;
  } else {
    g.chrome = savedChrome;
  }
});

interface FakeBrowser {
  origins: Set<string>;
  scripts: Map<string, chrome.scripting.RegisteredContentScript>;
  requestResult: boolean;
  requestCalls: Array<{ origins?: string[] }>;
  removeCalls: Array<{ origins?: string[] }>;
  registerCalls: chrome.scripting.RegisteredContentScript[][];
  unregisterCalls: Array<{ ids?: string[] }>;
}

function installFakeChrome(initialOrigins: string[] = [], initialScripts: chrome.scripting.RegisteredContentScript[] = []): FakeBrowser {
  const state: FakeBrowser = {
    origins: new Set(initialOrigins),
    scripts: new Map(initialScripts.map(s => [s.id, s])),
    requestResult: true,
    requestCalls: [],
    removeCalls: [],
    registerCalls: [],
    unregisterCalls: [],
  };

  g.chrome = {
    permissions: {
      async contains(perms: { origins?: string[] }) {
        return (perms.origins ?? []).every(o => state.origins.has(o));
      },
      async request(perms: { origins?: string[] }) {
        state.requestCalls.push(perms);
        if (!state.requestResult) return false;
        for (const o of perms.origins ?? []) state.origins.add(o);
        return true;
      },
      async remove(perms: { origins?: string[] }) {
        state.removeCalls.push(perms);
        let removed = false;
        for (const o of perms.origins ?? []) {
          if (state.origins.delete(o)) removed = true;
        }
        return removed;
      },
      async getAll() {
        return { permissions: ["storage", "activeTab", "scripting"], origins: [...state.origins] };
      },
    },
    scripting: {
      async getRegisteredContentScripts(filter?: { ids?: string[] }) {
        const all = [...state.scripts.values()];
        if (!filter?.ids) return all;
        const wanted = new Set(filter.ids);
        return all.filter(s => wanted.has(s.id));
      },
      async registerContentScripts(scripts: chrome.scripting.RegisteredContentScript[]) {
        state.registerCalls.push(scripts);
        for (const s of scripts) {
          if (state.scripts.has(s.id)) throw new Error(`Duplicate script id: ${s.id}`);
          state.scripts.set(s.id, s);
        }
      },
      async unregisterContentScripts(filter?: { ids?: string[] }) {
        state.unregisterCalls.push(filter ?? {});
        if (!filter?.ids) {
          state.scripts.clear();
          return;
        }
        for (const id of filter.ids) state.scripts.delete(id);
      },
    },
  };

  return state;
}

describe("hostregistry", () => {
  test("all 16 portal fixtures in extension/test/fixtures/manifest.json match STATIC_HOST_PATTERNS", () => {
    const fixtureManifest = JSON.parse(
      readFileSync(join(import.meta.dir, "fixtures/manifest.json"), "utf8"),
    ) as { fixtures: Array<{ portal: string; host: string }> };

    expect(fixtureManifest.fixtures.length).toBe(16);
    for (const f of fixtureManifest.fixtures.filter(f => !f.host.endsWith(".example") && f.host !== "dynamic.ashbyhq.com")) {
      expect(
        isStaticHostOrigin(`https://${f.host}/apply`),
        `Fixture ${f.portal} (${f.host}) should match STATIC_HOST_PATTERNS`,
      ).toBe(true);
    }
  });

  test("covers Workday auth, SmartRecruiters, Taleo/Oracle Cloud, Rippling, LinkedIn Easy Apply, and Indeed Apply", () => {
    for (const url of [
      "https://wd5.myworkdayjobs.com/en-US/acme",
      "https://wd1.myworkdaysite.com/recruiting/acme",
      "https://login.workday.com/signin",
      "https://wd5.myworkday.com/wday/authgwy/acme",
      "https://my.smartrecruiters.com/signin",
      "https://jobs.smartrecruiters.com/Acme/123",
      "https://acme.taleo.net/careersection/ex/jobdetail.ftl",
      "https://fa.oraclecloud.com/hcmUI/CandidateExperience/en/sites/CX",
      "https://ats.rippling.com/acme/jobs",
      "https://boards.rippling-ats.com/acme",
      "https://www.linkedin.com/jobs/view/12345",
      "https://smartapply.indeed.com/beta/indeedapply/form/contact-info",
    ]) {
      expect(isStaticHostOrigin(url), url).toBe(true);
    }
  });

  test("excludes Glassdoor, Naukri, custom employer domains, lookalikes, and broad wildcards from static hosts", () => {
    expect(STATIC_HOST_PATTERNS).not.toContain("<all_urls>");
    expect(STATIC_HOST_PATTERNS).not.toContain("https://*/*");
    expect(OPTIONAL_HOST_PATTERNS).toEqual(["https://*/*"]);

    for (const url of [
      "https://www.glassdoor.com/Job/index.htm",
      "https://www.glassdoor.co.in/Job/index.htm",
      "https://www.naukri.com/jobs-in-india",
      "https://careers.acme.com/apply",
      "https://sso.acme.com/login",
      "https://workday.com.evil.example/login",
      "https://notworkday.com/login",
      "https://smartrecruiters.com.evil.example/jobs",
      "http://wd5.myworkdayjobs.com/insecure",
    ]) {
      expect(isStaticHostOrigin(url), url).toBe(false);
    }
  });

  test("matchesHostPattern handles exact hosts, wildcard subdomains, ports, and rejects non-HTTPS", () => {
    expect(matchesHostPattern("https://acme.taleo.net:8443/apply", "https://*.taleo.net/*")).toBe(true);
    expect(matchesHostPattern("https://taleo.net/apply", "https://*.taleo.net/*")).toBe(true);
    expect(matchesHostPattern("https://nottaleo.net/apply", "https://*.taleo.net/*")).toBe(false);
    expect(matchesHostPattern("http://acme.taleo.net/apply", "https://*.taleo.net/*")).toBe(false);
  });
});

describe("customhosts", () => {
  test("normalizeCustomOrigin accepts valid HTTPS URLs/patterns and rejects HTTP, wildcards, and browser URLs", () => {
    expect(normalizeCustomOrigin("https://Careers.Acme.com/jobs/42?ref=1")).toEqual({
      origin: "https://careers.acme.com",
      host: "careers.acme.com",
      pattern: "https://careers.acme.com/*",
    });
    expect(normalizeCustomOrigin("https://sso.acme.com:8443/*")).toEqual({
      origin: "https://sso.acme.com:8443",
      host: "sso.acme.com",
      pattern: "https://sso.acme.com:8443/*",
    });
    for (const bad of [
      "",
      "   ",
      "http://careers.acme.com/jobs",
      "chrome://extensions",
      "chrome-extension://abcdef/popup.html",
      "about:blank",
      "https://*/*",
      "https://*.acme.com/*",
      "not-a-url",
    ]) {
      expect(normalizeCustomOrigin(bad), bad).toBeNull();
    }
  });

  test("isCustomOriginEligible returns null for static manifest hosts and info for custom HTTPS hosts", () => {
    expect(isCustomOriginEligible("https://boards.greenhouse.io/acme")).toBeNull();
    expect(isCustomOriginEligible("https://acme.taleo.net/apply")).toBeNull();
    expect(isCustomOriginEligible("https://careers.acme.com/apply")).toEqual({
      origin: "https://careers.acme.com",
      host: "careers.acme.com",
      pattern: "https://careers.acme.com/*",
    });
  });

  test("requestAndRegisterCustomOrigin grants permission and registers persistent document_idle allFrames content-boot.js", async () => {
    const fake = installFakeChrome([...STATIC_HOST_PATTERNS]);

    const res = await requestAndRegisterCustomOrigin("https://careers.acme.com/jobs/123");
    expect(res).toEqual({
      granted: true,
      registered: true,
      pattern: "https://careers.acme.com/*",
    });
    expect(fake.requestCalls).toEqual([{ origins: ["https://careers.acme.com/*"] }]);

    const id = dynamicScriptId("https://careers.acme.com/*");
    expect(id).toBe(`${DYNAMIC_SCRIPT_PREFIX}careers.acme.com`);
    expect(fake.scripts.get(id)).toEqual({
      id,
      matches: ["https://careers.acme.com/*"],
      js: [DYNAMIC_BOOT_SCRIPT],
      runAt: "document_idle",
      allFrames: true,
      persistAcrossSessions: true,
    });
    expect(await hasCustomOriginPermission("https://careers.acme.com/jobs/999")).toBe(true);
    expect(await listGrantedCustomOrigins()).toEqual(["https://careers.acme.com/*"]);
  });

  test("requestAndRegisterCustomOrigin registers nothing when the user declines permission", async () => {
    const fake = installFakeChrome([...STATIC_HOST_PATTERNS]);
    fake.requestResult = false;

    const res = await requestAndRegisterCustomOrigin("https://sso.acme.com/login");
    expect(res).toEqual({
      granted: false,
      registered: false,
      pattern: "https://sso.acme.com/*",
    });
    expect(fake.registerCalls).toEqual([]);
    expect(fake.scripts.size).toBe(0);
    expect(await listGrantedCustomOrigins()).toEqual([]);
  });

  test("registerCustomOriginScript is idempotent when the exact script is already registered", async () => {
    const fake = installFakeChrome(["https://careers.acme.com/*"]);
    await registerCustomOriginScript("https://careers.acme.com/*");
    await registerCustomOriginScript("https://careers.acme.com/*");
    expect(fake.registerCalls.length).toBe(1);
    expect(fake.unregisterCalls.length).toBe(0);
  });

  test("revokeCustomOrigin unregisters dynamic script and removes browser host permission", async () => {
    const fake = installFakeChrome([...STATIC_HOST_PATTERNS]);
    await requestAndRegisterCustomOrigin("https://careers.acme.com/*");
    const id = dynamicScriptId("https://careers.acme.com/*");
    expect(fake.scripts.has(id)).toBe(true);

    const removed = await revokeCustomOrigin("https://careers.acme.com/*");
    expect(removed).toBe(true);
    expect(fake.scripts.has(id)).toBe(false);
    expect(fake.origins.has("https://careers.acme.com/*")).toBe(false);
    expect(await listGrantedCustomOrigins()).toEqual([]);
  });

  test("reconcileDynamicHostScripts unregisters revoked origins, registers missing granted origins, and ignores non-vani scripts", async () => {
    const revokedId = dynamicScriptId("https://old.acme.com/*");
    const keptId = dynamicScriptId("https://kept.acme.com/*");
    const fake = installFakeChrome(
      [...STATIC_HOST_PATTERNS, "https://kept.acme.com/*", "https://new-sso.acme.com/*"],
      [
        {
          id: revokedId,
          matches: ["https://old.acme.com/*"],
          js: [DYNAMIC_BOOT_SCRIPT],
          runAt: "document_idle",
          allFrames: true,
          persistAcrossSessions: true,
        },
        {
          id: keptId,
          matches: ["https://kept.acme.com/*"],
          js: [DYNAMIC_BOOT_SCRIPT],
          runAt: "document_idle",
          allFrames: true,
          persistAcrossSessions: true,
        },
        {
          id: "unrelated-script",
          matches: ["https://other.example/*"],
          js: ["other.js"],
          runAt: "document_idle",
          allFrames: false,
          persistAcrossSessions: true,
        },
      ],
    );

    const res = await reconcileDynamicHostScripts();
    expect(res).toEqual({
      registered: ["https://new-sso.acme.com/*"],
      unregistered: [revokedId],
    });
    expect(fake.scripts.has(revokedId)).toBe(false);
    expect(fake.scripts.has(keptId)).toBe(true);
    expect(fake.scripts.has(dynamicScriptId("https://new-sso.acme.com/*"))).toBe(true);
    expect(fake.scripts.has("unrelated-script")).toBe(true);
  });
});
