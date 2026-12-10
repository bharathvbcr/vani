import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  DYNAMIC_SCRIPT_PREFIX,
  collectCandidateOrigins,
  createHostScriptManager,
  hasDynamicRegistration,
  isOptionalATSHost,
  isStaticManifestHost,
  isStaticMatch,
  normalizeHostPattern,
  originPattern,
  scriptIdForPattern,
} from "../src/hostperms";

describe("manifest optional_host_permissions", () => {
  const manifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf-8")) as {
    optional_host_permissions?: string[];
    content_scripts?: Array<{ matches?: string[] }>;
  };

  test("covers SuccessFactors, EU Greenhouse, and user-selected HTTPS origins without touching static matches", () => {
    expect(manifest.optional_host_permissions).toEqual([
      "https://*.successfactors.com/*",
      "https://*.successfactors.eu/*",
      "https://*.sapsf.com/*",
      "https://*.sapsf.eu/*",
      "https://boards.eu.greenhouse.io/*",
      "https://job-boards.eu.greenhouse.io/*",
      "https://*/*",
    ]);
    const staticMatches = manifest.content_scripts?.[0]?.matches ?? [];
    expect(staticMatches).toContain("https://boards.greenhouse.io/*");
    expect(staticMatches).toContain("https://*.myworkdayjobs.com/*");
    expect(staticMatches).not.toContain("https://*/*");
  });
});

describe("origin normalization and host classification", () => {
  test("originPattern converts HTTPS URLs to canonical origin match patterns and rejects non-HTTPS", () => {
    expect(originPattern("https://Performancemanager8.SuccessFactors.COM/career?career_job_req_id=1")).toBe(
      "https://performancemanager8.successfactors.com/*",
    );
    expect(originPattern("https://careers.acme.com:8443/jobs/123")).toBe("https://careers.acme.com/*");
    expect(originPattern("https://boards.eu.greenhouse.io/*")).toBe("https://boards.eu.greenhouse.io/*");
    for (const bad of ["http://careers.acme.com/jobs", "chrome://extensions", "file:///a", "", undefined, "not a url"]) {
      expect(originPattern(bad)).toBeNull();
    }
  });

  test("normalizeHostPattern preserves scoped wildcards and refuses blanket https://*/*", () => {
    expect(normalizeHostPattern("https://*.successfactors.com/*")).toBe("https://*.successfactors.com/*");
    expect(normalizeHostPattern("https://*.SAPSF.EU/*")).toBe("https://*.sapsf.eu/*");
    expect(normalizeHostPattern("https://boards.eu.greenhouse.io/*")).toBe("https://boards.eu.greenhouse.io/*");
    expect(normalizeHostPattern("https://*/*")).toBeNull();
    expect(normalizeHostPattern("http://*.successfactors.com/*")).toBeNull();
  });

  test("identifies static manifest hosts and optional ATS hosts accurately", () => {
    expect(isStaticManifestHost("boards.greenhouse.io")).toBe(true);
    expect(isStaticManifestHost("acme.wd5.myworkdayjobs.com")).toBe(true);
    expect(isStaticMatch("https://jobs.lever.co/acme/1")).toBe(true);
    expect(isStaticMatch("https://*.myworkdayjobs.com/*")).toBe(true);

    expect(isStaticManifestHost("boards.eu.greenhouse.io")).toBe(false);
    expect(isStaticManifestHost("career4.successfactors.eu")).toBe(false);

    expect(isOptionalATSHost("boards.eu.greenhouse.io")).toBe(true);
    expect(isOptionalATSHost("job-boards.eu.greenhouse.io")).toBe(true);
    expect(isOptionalATSHost("performancemanager8.successfactors.com")).toBe(true);
    expect(isOptionalATSHost("career4.successfactors.eu")).toBe(true);
    expect(isOptionalATSHost("career2.sapsf.com")).toBe(true);
    expect(isOptionalATSHost("career5.sapsf.eu")).toBe(true);
    expect(isOptionalATSHost("evil-successfactors.com")).toBe(false);
  });

  test("collectCandidateOrigins includes tab origin and embedded optional ATS iframes, excluding static matches", () => {
    expect(
      collectCandidateOrigins("https://careers.white-label.com/jobs/42", [
        "https://career4.successfactors.eu/sfcareer/jobreqcareer?jobId=99",
        "https://boards.greenhouse.io/embed/job_app?for=acme&token=1",
        "https://analytics.tracker.example/pixel",
      ]),
    ).toEqual([
      "https://careers.white-label.com/*",
      "https://career4.successfactors.eu/*",
    ]);

    // Static top-level host is excluded, but an EU Greenhouse iframe is still collected.
    expect(
      collectCandidateOrigins("https://boards.greenhouse.io/acme/jobs/1", [
        "https://boards.eu.greenhouse.io/embed/job_app?for=acme&token=1",
      ]),
    ).toEqual(["https://boards.eu.greenhouse.io/*"]);
  });
});

describe("createHostScriptManager", () => {
  function fakeEnv(initialOrigins: string[] = []) {
    let grantedOrigins = [...initialOrigins];
    const scripts = new Map<string, chrome.scripting.RegisteredContentScript>();
    const registerCalls: chrome.scripting.RegisteredContentScript[][] = [];
    const unregisterCalls: string[][] = [];

    const manager = createHostScriptManager({
      permissions: {
        getAll: async () => ({ origins: [...grantedOrigins] }),
      },
      scripting: {
        getRegisteredContentScripts: async () => [...scripts.values()],
        registerContentScripts: async list => {
          registerCalls.push(list);
          for (const s of list) scripts.set(s.id, s);
        },
        unregisterContentScripts: async filter => {
          const ids = filter?.ids ?? [];
          unregisterCalls.push(ids);
          for (const id of ids) scripts.delete(id);
        },
      },
    });

    return {
      manager,
      scripts,
      registerCalls,
      unregisterCalls,
      setOrigins(next: string[]) {
        grantedOrigins = [...next];
      },
    };
  }

  test("registers persistent allFrames content scripts for granted origins and skips static and blanket origins", async () => {
    const env = fakeEnv([
      "https://performancemanager8.successfactors.com/*",
      "https://boards.eu.greenhouse.io/*",
      "https://boards.greenhouse.io/*", // static match: skipped
      "https://*/*", // blanket: never registered
    ]);

    expect(env.manager.supported).toBe(true);
    const r1 = await env.manager.sync();
    expect(r1.supported).toBe(true);
    expect(r1.unregistered).toEqual([]);
    expect(r1.registered).toEqual([
      scriptIdForPattern("https://performancemanager8.successfactors.com/*"),
      scriptIdForPattern("https://boards.eu.greenhouse.io/*"),
    ]);

    const sfScript = env.scripts.get(scriptIdForPattern("https://performancemanager8.successfactors.com/*"));
    expect(sfScript).toEqual({
      id: `${DYNAMIC_SCRIPT_PREFIX}performancemanager8.successfactors.com`,
      matches: ["https://performancemanager8.successfactors.com/*"],
      js: ["content.js"],
      allFrames: true,
      runAt: "document_idle",
      persistAcrossSessions: true,
    });

    // Second sync with no changes is a no-op.
    const r2 = await env.manager.sync();
    expect(r2.registered).toEqual([]);
    expect(r2.unregistered).toEqual([]);
    expect(env.registerCalls.length).toBe(1);
  });

  test("unregisters dynamic scripts cleanly when permission is revoked and leaves unrelated scripts alone", async () => {
    const env = fakeEnv([
      "https://performancemanager8.successfactors.com/*",
      "https://careers.custom-ats.com/*",
    ]);
    // Simulate a non-vani script owned by something else; must never be touched.
    env.scripts.set("other-script", { id: "other-script", matches: ["https://example.com/*"], js: ["other.js"] });

    await env.manager.sync();
    expect(env.scripts.size).toBe(3);

    // Revoke SuccessFactors permission.
    env.setOrigins(["https://careers.custom-ats.com/*"]);
    const r = await env.manager.sync();
    expect(r.unregistered).toEqual([scriptIdForPattern("https://performancemanager8.successfactors.com/*")]);
    expect(r.registered).toEqual([]);
    expect(env.scripts.has(scriptIdForPattern("https://performancemanager8.successfactors.com/*"))).toBe(false);
    expect(env.scripts.has(scriptIdForPattern("https://careers.custom-ats.com/*"))).toBe(true);
    expect(env.scripts.has("other-script")).toBe(true);
  });

  test("degrades gracefully on Safari when chrome.permissions or registerContentScripts is absent", async () => {
    expect(hasDynamicRegistration(undefined, undefined)).toBe(false);
    expect(hasDynamicRegistration({ getAll: async () => ({}) }, {})).toBe(false);

    const noPerms = createHostScriptManager({ permissions: undefined, scripting: {} });
    expect(noPerms.supported).toBe(false);
    expect(await noPerms.sync()).toEqual({ supported: false, registered: [], unregistered: [] });

    const throwing = createHostScriptManager({
      permissions: { getAll: async () => { throw new Error("not supported in Safari"); } },
      scripting: {
        getRegisteredContentScripts: async () => [],
        registerContentScripts: async () => undefined,
        unregisterContentScripts: async () => undefined,
      },
    });
    const res = await throwing.sync();
    expect(res.supported).toBe(false);
    expect(res.error).toContain("not supported in Safari");
  });
});
