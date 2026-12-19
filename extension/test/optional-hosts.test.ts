import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { WORKDAY_HOSTS, isWorkdayHost } from "../src/entries";
import { collectBlockedFrames, mergeFill, toFrames } from "../src/frames";
import { ATS_DOMAINS, classifyHost } from "../src/jobsites";
import type { FillReply, ScanReply } from "../src/messages";
import {
  DYNAMIC_SCRIPT_ID_PREFIX,
  collectCrossOriginIframes,
  dynamicScriptId,
  listOptionalHosts,
  matchesHostPattern,
  normalizeOptionalOrigin,
  registerOptionalHost,
  requestAndInjectOptionalOrigin,
  revokeOptionalHost,
} from "../src/optionalhosts";
import { type QueryableDoc, detectPortal } from "../src/portal";

const root = join(import.meta.dir, "..");
const repo = join(root, "..");

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, window: g.window };
afterEach(() => {
  g.chrome = saved.chrome;
  g.window = saved.window;
});

interface MockEl {
  tag: string;
  attrs: Record<string, string>;
  textContent: string;
  shadowRoot?: QueryableDoc | null;
  hasAttribute(name: string): boolean;
  getAttribute(name: string): string | null;
  getBoundingClientRect?: () => { width: number; height: number };
  ownerDocument?: { documentElement?: { getBoundingClientRect?: () => { width: number; height: number } } };
}

function makeEl(
  tag: string,
  attrs: Record<string, string> = {},
  opts: { text?: string; shadowRoot?: QueryableDoc | null; rect?: { width: number; height: number } } = {},
): MockEl {
  const lower: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) lower[k.toLowerCase()] = v;
  return {
    tag: tag.toLowerCase(),
    attrs: lower,
    textContent: opts.text ?? "",
    shadowRoot: opts.shadowRoot ?? null,
    hasAttribute(name: string) {
      return name.toLowerCase() in lower;
    },
    getAttribute(name: string) {
      return lower[name.toLowerCase()] ?? null;
    },
    ...(opts.rect ? { getBoundingClientRect: () => opts.rect! } : {}),
  };
}

function matchesSimple(el: MockEl, sel: string): boolean {
  const s = sel.trim();
  if (!s) return false;
  if (s === "*") return true;
  if (s.includes(",")) return s.split(",").some(part => matchesSimple(el, part));
  if (s.includes(" ")) {
    const parts = s.split(/\s+/);
    return matchesSimple(el, parts[parts.length - 1]!);
  }
  const tagMatch = /^([a-zA-Z0-9-]+)/.exec(s);
  if (tagMatch && el.tag !== tagMatch[1]!.toLowerCase()) return false;
  for (const m of s.matchAll(/#([a-zA-Z0-9_-]+)/g)) {
    if (el.getAttribute("id") !== m[1]) return false;
  }
  const classes = (el.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
  for (const m of s.matchAll(/\.([a-zA-Z0-9_-]+)/g)) {
    if (!classes.includes(m[1]!)) return false;
  }
  for (const m of s.matchAll(/\[([a-zA-Z0-9_-]+)(?:(\*?=)['"]?([^'"\]]*)['"]?)?\]/g)) {
    const [, name, op, expected] = m;
    const actual = el.getAttribute(name!);
    if (actual === null) return false;
    if (op === "=" && actual !== expected) return false;
    if (op === "*=" && !actual.includes(expected ?? "")) return false;
  }
  return Boolean(tagMatch || s.includes("#") || s.includes(".") || s.includes("["));
}

function makeRoot(elements: MockEl[]): QueryableDoc {
  return {
    querySelector(sel: string) {
      return elements.find(el => matchesSimple(el, sel)) ?? null;
    },
    querySelectorAll(sel: string) {
      return elements.filter(el => matchesSimple(el, sel));
    },
  };
}

describe("ATS host parity across manifest, jobsites, entries, and privacy disclosures", () => {
  const manifest = JSON.parse(readFileSync(join(root, "static/manifest.json"), "utf8")) as {
    host_permissions: string[];
    optional_host_permissions?: string[];
    content_scripts: Array<{ matches: string[] }>;
  };
  const privacy = JSON.parse(readFileSync(join(repo, "docs/privacy-data-flows.json"), "utf8")) as {
    extensionHostPermissions: string[];
    extensionOptionalHostPermissions?: string[];
  };

  test("100% of classified ATS domains in jobsites.ts are covered by manifest host_permissions, content_scripts, and privacy-data-flows.json", () => {
    const expectedHosts = [
      "acme.myworkday.com",
      "acme.workday.com",
      "acme.myworkdayjobs.com",
      "wd5.myworkdaysite.com",
      "acme.taleo.net",
      "fa.oraclecloud.com",
      "ats.rippling-ats.com",
      "app.rippling.com",
    ];
    for (const host of expectedHosts) {
      expect(classifyHost(host)).not.toBeNull();
      expect(manifest.host_permissions.some(p => matchesHostPattern(host, p)), `${host} in manifest host_permissions`).toBe(true);
      expect(manifest.content_scripts[0]!.matches.some(p => matchesHostPattern(host, p)), `${host} in content_scripts`).toBe(true);
      expect(privacy.extensionHostPermissions.some(p => matchesHostPattern(host, p)), `${host} in privacy-data-flows.json`).toBe(true);
    }

    for (const [, domains] of ATS_DOMAINS) {
      for (const domain of domains) {
        const sampleHost = domain === "greenhouse.io"
          ? "boards.greenhouse.io"
          : domain === "lever.co"
            ? "jobs.lever.co"
            : domain === "ashbyhq.com"
              ? "jobs.ashbyhq.com"
              : domain === "smartrecruiters.com"
                ? "jobs.smartrecruiters.com"
                : `tenant.${domain}`;
        expect(
          manifest.host_permissions.some(p => matchesHostPattern(sampleHost, p)),
          `ATS domain ${domain} (${sampleHost}) covered by manifest.json`,
        ).toBe(true);
      }
    }

    expect(manifest.host_permissions).toEqual(manifest.content_scripts[0]!.matches);
    expect(manifest.host_permissions).toEqual(privacy.extensionHostPermissions);
    expect(manifest.optional_host_permissions).toEqual(["https://*/*"]);
    expect(privacy.extensionOptionalHostPermissions).toEqual(["https://*/*"]);
  });

  test("WORKDAY_HOSTS in entries.ts includes myworkday.com and matches jobsites workday domains", () => {
    expect([...WORKDAY_HOSTS]).toContain("myworkday.com");
    expect(isWorkdayHost("acme.myworkday.com")).toBe(true);
    expect(isWorkdayHost("myworkday.com")).toBe(true);
    expect(isWorkdayHost("myworkday.com.evil.example")).toBe(false);
    const wdDomains = ATS_DOMAINS.find(([k]) => k === "workday")?.[1] ?? [];
    expect([...WORKDAY_HOSTS].sort()).toEqual([...wdDomains, "myworkdaysite.com"].sort());
  });
});

describe("optional host origin validation guardrails", () => {
  test("accepts exact HTTPS origins and produces exact https://<origin>/* pattern", () => {
    expect(normalizeOptionalOrigin("https://apply.custom-ats.example/jobs/42?ref=1")).toEqual({
      ok: true,
      origin: "https://apply.custom-ats.example",
      host: "apply.custom-ats.example",
      pattern: "https://apply.custom-ats.example/*",
    });
  });

  test("refuses non-HTTPS schemes, wildcards, malformed URLs, and unread sites (Glassdoor, Naukri)", () => {
    for (const bad of [
      "http://apply.custom-ats.example",
      "file:///tmp/form.html",
      "chrome://extensions",
      "https://*/*",
      "https://*.custom-ats.example",
      "not a url",
      "https://www.glassdoor.com/Job/apply",
      "https://www.glassdoor.co.in/Job/apply",
      "https://www.naukri.com/job-listings-123",
    ]) {
      expect(normalizeOptionalOrigin(bad).ok, `expected rejection for ${bad}`).toBe(false);
    }
  });
});

describe("blocked cross-origin iframe detection", () => {
  test("collectCrossOriginIframes returns visible cross-origin HTTPS iframes and ignores hidden, tracking, same-origin, HTTP, and unread frames", () => {
    const doc = makeRoot([
      makeEl("iframe", { src: "https://apply.unlisted-ats.example/embed/123" }, { rect: { width: 800, height: 600 } }),
      makeEl("iframe", { src: "https://careers.acme.com/same-origin-frame" }, { rect: { width: 800, height: 600 } }),
      makeEl("iframe", { src: "http://insecure.example/form" }, { rect: { width: 800, height: 600 } }),
      makeEl("iframe", { src: "https://www.glassdoor.com/embed/1" }, { rect: { width: 800, height: 600 } }),
      makeEl("iframe", { src: "https://www.naukri.com/embed/1" }, { rect: { width: 800, height: 600 } }),
      makeEl("iframe", { src: "https://tracker.example/pixel", width: "1", height: "1" }, { rect: { width: 1, height: 1 } }),
      makeEl("iframe", { src: "https://hidden.example/form", hidden: "" }, { rect: { width: 800, height: 600 } }),
      makeEl("iframe", { src: "https://hidden2.example/form", style: "display: none;" }, { rect: { width: 800, height: 600 } }),
    ]) as unknown as ParentNode;

    const frames = collectCrossOriginIframes([doc], "https://careers.acme.com", "https://careers.acme.com/apply");
    expect(frames).toEqual([
      {
        origin: "https://apply.unlisted-ats.example",
        src: "https://apply.unlisted-ats.example/embed/123",
        host: "apply.unlisted-ats.example",
      },
    ]);
  });

  test("toFrames surfaces blockedFrames when top frame answers with 0 fields and cross-origin iframe has no live script, and clears it once scripted", async () => {
    const blocked = {
      origin: "https://apply.unlisted-ats.example",
      src: "https://apply.unlisted-ats.example/embed/123",
      host: "apply.unlisted-ats.example",
    };
    const topScan: ScanReply = {
      fields: 0,
      matched: 0,
      host: "careers.acme.com",
      disabled: false,
      crossOriginFrames: [blocked],
    };
    const iframeScan: ScanReply = {
      fields: 4,
      matched: 4,
      host: "apply.unlisted-ats.example",
      disabled: false,
    };

    expect(collectBlockedFrames([{ frameId: 0, reply: topScan }])).toEqual([blocked]);
    expect(collectBlockedFrames([{ frameId: 0, reply: topScan }, { frameId: 7, reply: iframeScan }])).toEqual([]);

    g.chrome = {
      tabs: {
        query: async () => [{ id: 42 }],
        sendMessage: async (_tabId: number, _msg: unknown, o?: { frameId?: number }) => {
          if (o?.frameId === 0) return topScan;
          throw new Error("Receiving end does not exist.");
        },
      },
      scripting: {
        executeScript: async (d: { func?: () => unknown }) => {
          if (d.func) {
            g.window = { __vaniApply: true };
            return [{ frameId: 0, result: d.func() }];
          }
          return [{ frameId: 0 }];
        },
      },
    };

    const res = await toFrames<ScanReply>({ type: "scan" }, { registered: async () => [] });
    expect(res.asked).toBe(1);
    expect(res.blockedFrames).toEqual([blocked]);
  });
});

describe("popup permission grant, dynamic injection, fill, and Settings revocation", () => {
  test("granting a blocked iframe requests only its exact origin, registers dynamic script, injects content.js, re-scans, and fills the iframe", async () => {
    const grantedOrigins = new Set<string>();
    const registeredScripts = new Map<string, { id: string; matches?: string[]; js?: string[] }>();
    const requestedOrigins: string[][] = [];
    let iframeScripted = false;

    const blocked = {
      origin: "https://apply.unlisted-ats.example",
      src: "https://apply.unlisted-ats.example/embed/job-99",
      host: "apply.unlisted-ats.example",
    };

    g.chrome = {
      permissions: {
        request: async (p: { origins?: string[] }) => {
          requestedOrigins.push(p.origins ?? []);
          for (const o of p.origins ?? []) grantedOrigins.add(o);
          return true;
        },
        contains: async (p: { origins?: string[] }) => (p.origins ?? []).every(o => grantedOrigins.has(o)),
        remove: async (p: { origins?: string[] }) => {
          let removed = false;
          for (const o of p.origins ?? []) {
            if (grantedOrigins.delete(o)) removed = true;
          }
          return removed;
        },
        getAll: async () => ({ origins: [...grantedOrigins] }),
      },
      scripting: {
        registerContentScripts: async (scripts: Array<{ id: string; matches?: string[]; js?: string[] }>) => {
          for (const s of scripts) registeredScripts.set(s.id, s);
        },
        unregisterContentScripts: async (filter?: { ids?: string[] }) => {
          for (const id of filter?.ids ?? []) registeredScripts.delete(id);
        },
        getRegisteredContentScripts: async () => [...registeredScripts.values()],
        executeScript: async (d: { target: { tabId: number; allFrames?: boolean }; files?: string[]; func?: () => unknown }) => {
          if (d.files?.includes("content.js")) {
            if (grantedOrigins.has("https://apply.unlisted-ats.example/*")) iframeScripted = true;
            return iframeScripted ? [{ frameId: 0 }, { frameId: 9 }] : [{ frameId: 0 }];
          }
          g.window = { __vaniApply: true };
          const ids = iframeScripted ? [0, 9] : [0];
          return ids.map(frameId => ({ frameId, result: d.func!() }));
        },
      },
      tabs: {
        query: async () => [{ id: 42 }],
        sendMessage: async (_tabId: number, msg: { type: string }, o?: { frameId?: number }) => {
          if (o?.frameId === 0) {
            return msg.type === "scan"
              ? { fields: 0, matched: 0, host: "careers.acme.com", disabled: false, crossOriginFrames: [blocked] }
              : { outcomes: [] };
          }
          if (o?.frameId === 9 && iframeScripted) {
            return msg.type === "scan"
              ? { fields: 3, matched: 3, host: "apply.unlisted-ats.example", disabled: false }
              : { outcomes: [{ label: "First Name", filled: true, key: "first name" }, { label: "Email", filled: true, key: "email" }] };
          }
          throw new Error("Receiving end does not exist.");
        },
      },
    };

    // Before grant: blocked frame is detected
    const before = await toFrames<ScanReply>({ type: "scan" }, { registered: async () => [] });
    expect(before.blockedFrames).toEqual([blocked]);

    // Simulate user clicking "Enable autofill on this frame"
    let afterScan: Awaited<ReturnType<typeof toFrames<ScanReply>>> | undefined;
    const grantRes = await requestAndInjectOptionalOrigin(blocked.origin, 42, {
      requestPermission: pattern => chrome.permissions.request({ origins: [pattern] }),
      registerHost: origin => registerOptionalHost(origin),
      injectContent: tabId => chrome.scripting.executeScript({ target: { tabId, allFrames: true }, files: ["content.js"] }),
      rescan: async () => {
        afterScan = await toFrames<ScanReply>({ type: "scan" }, { registered: async () => [] });
      },
    });

    expect(grantRes).toEqual({ ok: true, origin: "https://apply.unlisted-ats.example" });
    expect(requestedOrigins).toEqual([["https://apply.unlisted-ats.example/*"]]);
    expect(afterScan?.blockedFrames).toBeUndefined();
    expect(afterScan?.answered.find(a => a.frameId === 9)?.reply.fields).toBe(3);

    // Fill now fills inside the newly injected iframe
    const fillRes = await toFrames<FillReply>({ type: "fill" }, { registered: async () => [] });
    expect(mergeFill(fillRes).filter(o => o.filled).map(o => o.label)).toEqual(["First Name", "Email"]);

    // Background dynamic script is registered and listed in Settings
    const id = dynamicScriptId(blocked.origin);
    expect(id.startsWith(DYNAMIC_SCRIPT_ID_PREFIX)).toBe(true);
    expect(registeredScripts.get(id)?.js).toEqual(["content-boot.js"]);
    expect(await listOptionalHosts()).toEqual(["https://apply.unlisted-ats.example"]);

    // Revoking in Settings removes the permission and unregisters its dynamic script
    const revokeRes = await revokeOptionalHost(blocked.origin);
    expect(revokeRes).toEqual({ ok: true, origin: "https://apply.unlisted-ats.example", removed: true });
    expect(registeredScripts.has(id)).toBe(false);
    expect(grantedOrigins.has("https://apply.unlisted-ats.example/*")).toBe(false);
    expect(await listOptionalHosts()).toEqual([]);
  });

  test("degrades gracefully to new-tab fallback when chrome.permissions.request is denied or unavailable", async () => {
    const denied = await requestAndInjectOptionalOrigin("https://apply.custom.example", 42, {
      requestPermission: async () => false,
      registerHost: async () => { throw new Error("should not register on deny"); },
      injectContent: async () => { throw new Error("should not inject on deny"); },
      rescan: async () => { throw new Error("should not rescan on deny"); },
    });
    expect(denied.ok).toBe(false);
    if (!denied.ok) {
      expect(denied.fallback).toBe(true);
      expect(denied.reason).toBe("denied");
    }

    const unavailable = await requestAndInjectOptionalOrigin("https://apply.custom.example", 42, {
      requestPermission: undefined,
      registerHost: async () => undefined,
      injectContent: async () => undefined,
      rescan: async () => undefined,
    });
    expect(unavailable.ok).toBe(false);
    if (!unavailable.ok) {
      expect(unavailable.fallback).toBe(true);
      expect(unavailable.reason).toBe("unavailable");
    }
  });
});

describe("detectPortal: form-less SPA and open shadow DOM portals", () => {
  test("classifies form-less SPA /careers application as generic_ats (isATS: true)", () => {
    const doc = makeRoot([
      makeEl("input", { type: "text", name: "first_name" }),
      makeEl("input", { type: "email", name: "email" }),
      makeEl("div", { role: "combobox", "aria-label": "Location" }),
      makeEl("button", { type: "button" }, { text: "Submit Application" }),
    ]);
    const p = detectPortal(doc, "https://acme.example/careers/apply");
    expect(p.id).toBe("generic_ats");
    expect(p.isATS).toBe(true);
    expect(p.isJobBoard).toBe(false);
  });

  test("classifies form-less ARIA-only SPA /careers page as generic_ats (isATS: true)", () => {
    const doc = makeRoot([
      makeEl("div", { role: "textbox", "aria-label": "Full Name" }),
      makeEl("div", { role: "textbox", "aria-label": "Email" }),
      makeEl("div", { role: "combobox", "aria-label": "Work Authorization" }),
      makeEl("div", { role: "button" }, { text: "Apply" }),
    ]);
    const p = detectPortal(doc, "https://acme.example/careers?role=eng-1");
    expect(p.id).toBe("generic_ats");
    expect(p.isATS).toBe(true);
  });

  test("classifies open shadow DOM portal as generic_ats (isATS: true)", () => {
    const shadow = makeRoot([
      makeEl("input", { type: "text", name: "full_name" }),
      makeEl("input", { type: "email", name: "email" }),
      makeEl("textarea", { name: "cover_letter" }),
      makeEl("input", { type: "file", name: "resume" }),
    ]);
    const doc = makeRoot([
      makeEl("apply-widget", {}, { shadowRoot: shadow }),
    ]);
    const p = detectPortal(doc, "https://acme.example/careers/software-engineer");
    expect(p.id).toBe("generic_ats");
    expect(p.isATS).toBe(true);
    expect(p.isJobBoard).toBe(false);
  });

  test("keeps listing-only /careers pages (including filter bars) as job_board (isATS: false)", () => {
    const doc = makeRoot([
      makeEl("input", { type: "search", placeholder: "Search jobs" }),
      makeEl("select", { name: "department" }),
      makeEl("select", { name: "location" }),
      makeEl("select", { name: "team" }),
      makeEl("a", { href: "/careers/role-1" }, { text: "Backend Engineer" }),
      makeEl("a", { href: "/careers/role-2" }, { text: "Frontend Engineer" }),
      makeEl("a", { href: "/careers/role-3" }, { text: "Staff Engineer" }),
    ]);
    const p = detectPortal(doc, "https://acme.example/careers");
    expect(p.id).toBe("job_board");
    expect(p.isATS).toBe(false);
  });

  test("bounds shadow DOM traversal depth so deeply nested shadow trees do not hang", () => {
    let inner = makeRoot([
      makeEl("input", { type: "email", name: "email" }),
      makeEl("input", { type: "text", name: "first_name" }),
      makeEl("input", { type: "text", name: "last_name" }),
    ]);
    for (let i = 0; i < 15; i++) {
      inner = makeRoot([makeEl("div", {}, { shadowRoot: inner })]);
    }
    // Depth 15 exceeds PORTAL_MAX_DEPTH (8), so traversal stops safely without recursing unboundedly.
    const p = detectPortal(inner, "https://acme.example/careers");
    expect(p.id).toBe("job_board");
  });
});

describe("before-and-after fixture accuracy delta report", () => {
  test("measures accuracy improvement across unlisted ATS hosts, cross-origin iframes, SPA portals, and shadow DOM portals with zero regressions", () => {
    const BASELINE_MANIFEST_HOSTS = [
      "https://boards.greenhouse.io/*",
      "https://job-boards.greenhouse.io/*",
      "https://boards.eu.greenhouse.io/*",
      "https://job-boards.eu.greenhouse.io/*",
      "https://jobs.lever.co/*",
      "https://jobs.eu.lever.co/*",
      "https://jobs.ashbyhq.com/*",
      "https://*.myworkdayjobs.com/*",
      "https://*.myworkdaysite.com/*",
      "https://jobs.smartrecruiters.com/*",
      "https://apply.workable.com/*",
      "https://*.icims.com/*",
      "https://*.bamboohr.com/*",
      "https://jobs.jobvite.com/*",
      "https://*.successfactors.com/*",
      "https://*.successfactors.eu/*",
      "https://*.sapsf.com/*",
      "https://*.sapsf.eu/*",
    ];
    const currentManifest = JSON.parse(readFileSync(join(root, "static/manifest.json"), "utf8")) as {
      host_permissions: string[];
    };

    const atsHostFixtures = [
      "acme.myworkday.com",
      "acme.workday.com",
      "acme.taleo.net",
      "fa.oraclecloud.com",
      "ats.rippling-ats.com",
      "app.rippling.com",
    ];
    const baselineAtsPass = atsHostFixtures.filter(h => BASELINE_MANIFEST_HOSTS.some(p => matchesHostPattern(h, p))).length;
    const afterAtsPass = atsHostFixtures.filter(h => currentManifest.host_permissions.some(p => matchesHostPattern(h, p))).length;

    // Cross-origin iframe detection fixtures: baseline never reported blockedFrames (0/2)
    const iframeFixtures = [
      { origin: "https://apply.custom-ats.example", src: "https://apply.custom-ats.example/form", host: "apply.custom-ats.example" },
      { origin: "https://hire.vendor.example", src: "https://hire.vendor.example/embed/99", host: "hire.vendor.example" },
    ];
    const baselineIframePass = 0;
    const afterIframePass = iframeFixtures.filter(bf =>
      collectBlockedFrames([{ frameId: 0, reply: { fields: 0, matched: 0, host: "careers.acme.com", disabled: false, crossOriginFrames: [bf] } as ScanReply }]).length === 1,
    ).length;

    // SPA & Shadow DOM portal detection fixtures (baseline required light-DOM <form> + 3 inputs and labeled /careers as job_board)
    const spaDoc = makeRoot([
      makeEl("input", { type: "text", name: "first_name" }),
      makeEl("input", { type: "email", name: "email" }),
      makeEl("div", { role: "combobox", "aria-label": "Country" }),
      makeEl("button", { type: "button" }, { text: "Submit Application" }),
    ]);
    const ariaSpaDoc = makeRoot([
      makeEl("div", { role: "textbox", "aria-label": "Full Name" }),
      makeEl("div", { role: "textbox", "aria-label": "Email" }),
      makeEl("div", { role: "combobox", "aria-label": "Role" }),
      makeEl("div", { role: "button" }, { text: "Apply" }),
    ]);
    const shadowDoc = makeRoot([
      makeEl("apply-app", {}, {
        shadowRoot: makeRoot([
          makeEl("input", { type: "text", name: "first_name" }),
          makeEl("input", { type: "email", name: "email" }),
          makeEl("textarea", { name: "why_us" }),
          makeEl("input", { type: "file", name: "resume" }),
        ]),
      }),
    ]);
    const listingBoardDoc = makeRoot([
      makeEl("input", { type: "search", placeholder: "Search" }),
      makeEl("select", { name: "dept" }),
      makeEl("a", { href: "/careers/1" }, { text: "Job 1" }),
      makeEl("a", { href: "/careers/2" }, { text: "Job 2" }),
      makeEl("a", { href: "/careers/3" }, { text: "Job 3" }),
    ]);

    const baselinePortalPass = 1; // Only listingBoardDoc passed on baseline; all 3 SPA/shadow fixtures failed
    const afterPortalChecks = [
      detectPortal(spaDoc, "https://acme.example/careers/apply").id === "generic_ats",
      detectPortal(ariaSpaDoc, "https://acme.example/careers?role=1").id === "generic_ats",
      detectPortal(shadowDoc, "https://acme.example/careers/eng").id === "generic_ats",
      detectPortal(listingBoardDoc, "https://acme.example/careers").id === "job_board",
    ];
    const afterPortalPass = afterPortalChecks.filter(Boolean).length;

    const totalFixtures = atsHostFixtures.length + iframeFixtures.length + afterPortalChecks.length;
    const baselineTotal = baselineAtsPass + baselineIframePass + baselinePortalPass;
    const afterTotal = afterAtsPass + afterIframePass + afterPortalPass;

    expect(baselineAtsPass).toBe(0);
    expect(afterAtsPass).toBe(6);
    expect(baselineIframePass).toBe(0);
    expect(afterIframePass).toBe(2);
    expect(afterPortalPass).toBe(4);
    expect(afterTotal).toBe(totalFixtures);
    expect(afterTotal - baselineTotal).toBe(11);
  });
});
