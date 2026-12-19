import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  ATS_MANIFEST_PATH,
  EXT_MANIFEST_PATH,
  GENERATED_TS_PATH,
  PRIVACY_JSON_PATH,
  loadAtsManifest,
  renderAtsHostsTs,
  renderExtManifestJson,
  renderPrivacyJson,
} from "../scripts/sync-ats-hosts.mjs";
import { ATS_MANIFEST_PATTERNS, WORKDAY_HOSTS } from "../src/ats_hosts_gen";
import { isWorkdayHost } from "../src/entries";
import { detectBlockedFrames, findVisibleCrossOriginIframes, toFrames } from "../src/frames";
import { classifyHost } from "../src/jobsites";
import { isScanReply, type ScanReply } from "../src/messages";
import { detectPortal } from "../src/portal";

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, window: g.window };
afterEach(() => {
  g.chrome = saved.chrome;
  g.window = saved.window;
});

/** A document that throws on any property access, ensuring unreadSite domains never inspect the DOM. */
const untouchable = new Proxy({}, {
  get(_t, prop) {
    throw new Error(`document must not be read on unreadSite: ${String(prop)}`);
  },
}) as unknown as Document;

interface MockEl {
  localName: string;
  tagName: string;
  shadowRoot: MockRoot | null;
  getAttribute(name: string): string | null;
  hasAttribute(name: string): boolean;
  getBoundingClientRect?: () => { width: number; height: number };
  matches(sel: string): boolean;
}

interface MockRoot {
  querySelector(sel: string): MockEl | null;
  querySelectorAll(sel: string): MockEl[];
}

function mockEl(
  tag: string,
  attrs: Record<string, string> = {},
  opts?: { shadow?: MockRoot | null; rect?: { width: number; height: number } },
): MockEl {
  const lowerTag = tag.toLowerCase();
  const lowerAttrs: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) lowerAttrs[k.toLowerCase()] = v;

  const matchesSingle = (part: string): boolean => {
    const s = part.trim();
    if (!s) return false;
    if (s === "*") return true;
    const tagAttr = /^([a-z0-9_-]+)\[([a-z0-9_-]+)(?:(\*?=)["']?([^"'\]]*)["']?)?\]$/i.exec(s);
    if (tagAttr) {
      if (lowerTag !== tagAttr[1]!.toLowerCase()) return false;
      const actual = lowerAttrs[tagAttr[2]!.toLowerCase()];
      if (actual === undefined) return false;
      if (!tagAttr[3]) return true;
      return tagAttr[3] === "=" ? actual === tagAttr[4] : actual.includes(tagAttr[4] ?? "");
    }
    const attrOnly = /^\[([a-z0-9_-]+)(?:(\*?=)["']?([^"'\]]*)["']?)?\]$/i.exec(s);
    if (attrOnly) {
      const actual = lowerAttrs[attrOnly[1]!.toLowerCase()];
      if (actual === undefined) return false;
      if (!attrOnly[2]) return true;
      return attrOnly[2] === "=" ? actual === attrOnly[3] : actual.includes(attrOnly[3] ?? "");
    }
    if (/^[a-z0-9_-]+$/i.test(s)) return lowerTag === s.toLowerCase();
    return false;
  };

  return {
    localName: lowerTag,
    tagName: lowerTag.toUpperCase(),
    shadowRoot: opts?.shadow ?? null,
    getAttribute: (name: string) => lowerAttrs[name.toLowerCase()] ?? null,
    hasAttribute: (name: string) => Object.hasOwn(lowerAttrs, name.toLowerCase()),
    ...(opts?.rect ? { getBoundingClientRect: () => opts.rect! } : {}),
    matches: (sel: string) => sel.split(",").some(matchesSingle),
  };
}

function mockRoot(els: MockEl[]): MockRoot {
  return {
    querySelector: (sel: string) => els.find(e => e.matches(sel)) ?? null,
    querySelectorAll: (sel: string) => (sel.trim() === "*" ? els : els.filter(e => e.matches(sel))),
  };
}

describe("canonical ATS host registry parity", () => {
  test("manifest.json, ats_hosts_gen.ts, and privacy-data-flows.json stay in exact sync with ats-hosts.json", () => {
    const ats = loadAtsManifest(ATS_MANIFEST_PATH);
    const actualTs = readFileSync(GENERATED_TS_PATH, "utf8");
    const actualManifest = readFileSync(EXT_MANIFEST_PATH, "utf8");
    const actualPrivacy = readFileSync(PRIVACY_JSON_PATH, "utf8");

    expect(actualTs).toBe(renderAtsHostsTs(ats));
    expect(actualManifest).toBe(renderExtManifestJson(ats, actualManifest));
    expect(actualPrivacy).toBe(renderPrivacyJson(ats, actualPrivacy));

    const extManifest = JSON.parse(actualManifest) as {
      host_permissions: string[];
      optional_host_permissions?: string[];
      content_scripts: Array<{ matches: string[] }>;
    };
    const privacy = JSON.parse(actualPrivacy) as { extensionHostPermissions: string[] };

    expect(extManifest.optional_host_permissions).toBeUndefined();
    expect(extManifest.host_permissions).toEqual(extManifest.content_scripts[0]!.matches);
    expect(extManifest.host_permissions).toEqual(privacy.extensionHostPermissions);
    expect(extManifest.host_permissions).toEqual([...ATS_MANIFEST_PATTERNS]);

    for (const required of [
      "https://*.myworkday.com/*",
      "https://*.workday.com/*",
      "https://*.taleo.net/*",
      "https://*.oraclecloud.com/*",
      "https://*.rippling-ats.com/*",
      "https://*.rippling.com/*",
    ]) {
      expect(extManifest.host_permissions).toContain(required);
    }
    expect(extManifest.host_permissions).not.toContain("https://*/*");
    expect(extManifest.host_permissions).not.toContain("<all_urls>");
  });

  test("WORKDAY_HOSTS and isWorkdayHost match myworkday.com and reject lookalike suffixes", () => {
    expect(WORKDAY_HOSTS).toContain("myworkday.com");
    for (const host of [
      "myworkday.com",
      "tenant.myworkday.com",
      "wd5.myworkday.com",
      "TENANT.MYWORKDAY.COM.",
      "acme.wd5.myworkdayjobs.com",
      "wd1.myworkdaysite.com",
      "careers.workday.com",
    ]) {
      expect(isWorkdayHost(host), `expected Workday host: ${host}`).toBe(true);
      expect(classifyHost(host), `expected classifyHost workday: ${host}`).toBe("workday");
    }
    for (const spoof of [
      "",
      "myworkday.com.evil.example",
      "evilmyworkday.com",
      "notmyworkday.com",
      "workday.com.attacker.net",
      "myworkdayjobs.com.evil.example",
    ]) {
      expect(isWorkdayHost(spoof), `expected rejected lookalike: ${spoof}`).toBe(false);
    }
  });
});

describe("cross-origin iframe discovery and blocked-frame diagnostics", () => {
  test("findVisibleCrossOriginIframes reports visible cross-origin http(s) iframes in light and shadow DOM", () => {
    const shadow = mockRoot([
      mockEl("iframe", { src: "https://shadow-ats.example/apply/9" }, { rect: { width: 600, height: 800 } }),
    ]);
    const doc = mockRoot([
      mockEl("iframe", { src: "https://apply.unlisted-ats.example/jobs/42" }, { rect: { width: 700, height: 900 } }),
      // Duplicate origin is deduplicated
      mockEl("iframe", { src: "https://apply.unlisted-ats.example/jobs/99" }, { rect: { width: 700, height: 900 } }),
      // Same-origin iframe is ignored
      mockEl("iframe", { src: "https://careers.acme.example/embed/same" }, { rect: { width: 700, height: 900 } }),
      // Hidden iframes are ignored
      mockEl("iframe", { src: "https://hidden-attr.example/f", hidden: "" }),
      mockEl("iframe", { src: "https://hidden-aria.example/f", "aria-hidden": "true" }),
      mockEl("iframe", { src: "https://hidden-css.example/f", style: "display: none" }),
      mockEl("iframe", { src: "https://zero-rect.example/f" }, { rect: { width: 0, height: 0 } }),
      // Non-http(s) URLs are ignored
      mockEl("iframe", { src: "javascript:alert(1)" }),
      mockEl("iframe", { src: "about:blank" }),
      // Unread site iframes are ignored
      mockEl("iframe", { src: "https://www.glassdoor.com/embed/1" }),
      // Shadow host containing a visible cross-origin iframe
      mockEl("career-shell", {}, { shadow }),
    ]);

    expect(findVisibleCrossOriginIframes(doc, "https://careers.acme.example/roles/eng")).toEqual([
      { origin: "https://apply.unlisted-ats.example", url: "https://apply.unlisted-ats.example/jobs/42" },
      { origin: "https://shadow-ats.example", url: "https://shadow-ats.example/apply/9" },
    ]);
  });

  test("findVisibleCrossOriginIframes never touches the document on unreadSite domains (Glassdoor, Naukri)", () => {
    expect(findVisibleCrossOriginIframes(untouchable, "https://www.glassdoor.com/Job/index.htm")).toEqual([]);
    expect(findVisibleCrossOriginIframes(untouchable, "https://www.naukri.com/software-engineer-jobs")).toEqual([]);
  });

  test("toFrames reports unscripted cross-origin iframes in blockedFrames and excludes answered origins", async () => {
    const topReply: ScanReply = {
      fields: 0,
      matched: 0,
      host: "careers.acme.example",
      origin: "https://careers.acme.example",
      disabled: false,
      crossOriginIframes: [
        { origin: "https://apply.unlisted-ats.example", url: "https://apply.unlisted-ats.example/form/1" },
        { origin: "https://boards.greenhouse.io", url: "https://boards.greenhouse.io/embed/job_app?for=acme" },
      ],
    };
    const ghReply: ScanReply = {
      fields: 5,
      matched: 4,
      host: "boards.greenhouse.io",
      origin: "https://boards.greenhouse.io",
      disabled: false,
    };

    expect(isScanReply(topReply)).toBe(true);
    expect(isScanReply({ ...topReply, crossOriginIframes: [{ origin: "javascript:alert(1)", url: "javascript:alert(1)" }] })).toBe(false);

    g.chrome = {
      tabs: {
        query: async () => [{ id: 10 }],
        sendMessage: async (_tabId: number, _msg: unknown, opts?: { frameId?: number }) => {
          if (opts?.frameId === 0) return topReply;
          if (opts?.frameId === 7) return ghReply;
          throw new Error("Receiving end does not exist.");
        },
      },
      scripting: {
        executeScript: async () => [{ frameId: 0, result: true }],
      },
    };

    // Only frame 0 answered (neither iframe has a content script) -> both origins reported as blocked.
    const onlyTop = await toFrames<ScanReply>({ type: "scan" }, { registered: async () => [0] });
    expect(onlyTop.asked).toBe(1);
    expect(onlyTop.blockedFrames).toEqual([
      { origin: "https://apply.unlisted-ats.example", url: "https://apply.unlisted-ats.example/form/1" },
      { origin: "https://boards.greenhouse.io", url: "https://boards.greenhouse.io/embed/job_app?for=acme" },
    ]);

    // Frame 7 (boards.greenhouse.io) also answered -> only the unlisted origin stays in blockedFrames.
    const withGh = await toFrames<ScanReply>({ type: "scan" }, { registered: async () => [0, 7] });
    expect(withGh.asked).toBe(2);
    expect(withGh.blockedFrames).toEqual([
      { origin: "https://apply.unlisted-ats.example", url: "https://apply.unlisted-ats.example/form/1" },
    ]);

    // When all reported origins answered, detectBlockedFrames returns empty and blockedFrames is omitted.
    expect(detectBlockedFrames([{ frameId: 0, reply: { ...topReply, crossOriginIframes: [{ origin: "https://boards.greenhouse.io", url: "https://boards.greenhouse.io/embed/job_app?for=acme" }] } }, { frameId: 7, reply: ghReply }])).toEqual([]);
  });
});

describe("form-less SPA and open shadow DOM portal detection", () => {
  test("classifies form-less SPA application pages on /careers and /jobs as generic_ats", () => {
    const reactSpa = mockRoot([
      mockEl("input", { type: "text", name: "fullName" }),
      mockEl("div", { role: "combobox" }),
      mockEl("div", { role: "textbox" }),
    ]);
    const p1 = detectPortal(reactSpa, "https://company.example/careers/apply");
    expect(p1.id).toBe("generic_ats");
    expect(p1.isATS).toBe(true);
    expect(p1.isJobBoard).toBe(false);

    const vueSpa = mockRoot([
      mockEl("input", { type: "email" }),
      mockEl("textarea"),
      mockEl("div", { contenteditable: "true" }),
    ]);
    const p2 = detectPortal(vueSpa, "https://company.example/jobs/987/apply");
    expect(p2.id).toBe("generic_ats");
    expect(p2.isATS).toBe(true);
    expect(p2.isJobBoard).toBe(false);
  });

  test("classifies open shadow DOM application portals as generic_ats and bounds deep trees", () => {
    const webComponent = mockRoot([
      mockEl("apply-form", {}, {
        shadow: mockRoot([
          mockEl("input", { type: "text" }),
          mockEl("input", { type: "email" }),
          mockEl("div", { role: "listbox" }),
        ]),
      }),
    ]);
    const p = detectPortal(webComponent, "https://company.example/careers/software-engineer");
    expect(p.id).toBe("generic_ats");
    expect(p.isATS).toBe(true);
    expect(p.isJobBoard).toBe(false);

    // Beyond MAX_PORTAL_DEPTH (6), traversal stops safely without recursing infinitely.
    let deepest = mockRoot([mockEl("input", { type: "text" }), mockEl("input", { type: "email" }), mockEl("textarea")]);
    for (let i = 0; i < 10; i++) deepest = mockRoot([mockEl("deep-host", {}, { shadow: deepest })]);
    const bounded = detectPortal(deepest, "https://company.example/careers");
    expect(bounded.id).toBe("job_board");
  });

  test("preserves job_board on listing-only /careers pages and never reads unreadSite domains", () => {
    const listingOnly = mockRoot([
      mockEl("input", { type: "search" }),
      mockEl("select"),
      mockEl("a", { href: "/job/1" }),
      mockEl("a", { href: "/job/2" }),
      mockEl("a", { href: "/job/3" }),
    ]);
    const p = detectPortal(listingOnly, "https://company.example/careers");
    expect(p.id).toBe("job_board");
    expect(p.isATS).toBe(false);

    expect(detectPortal(untouchable, "https://www.glassdoor.com/Job/jobs.htm").id).toBe("glassdoor");
    expect(detectPortal(untouchable, "https://www.naukri.com/go-jobs").id).toBe("naukri");
  });
});

describe("before/after fixture accuracy benchmark", () => {
  test("achieves 100% accuracy across all 16 ATS host, blocked-iframe, SPA, shadow DOM, and control fixtures", async () => {
    const manifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf8")) as {
      host_permissions: string[];
    };
    const hasHostPattern = (domain: string) => manifest.host_permissions.some(p => p.includes(domain));

    const atsChecks = [
      hasHostPattern("myworkday.com"),
      hasHostPattern("workday.com"),
      hasHostPattern("taleo.net"),
      hasHostPattern("oraclecloud.com"),
      hasHostPattern("rippling-ats.com"),
      hasHostPattern("rippling.com"),
      isWorkdayHost("tenant.myworkday.com"),
    ];

    g.chrome = {
      tabs: {
        query: async () => [{ id: 1 }],
        sendMessage: async (_t: number, _m: unknown, o?: { frameId?: number }) => {
          if (o?.frameId === 0) {
            return {
              fields: 0,
              matched: 0,
              host: "careers.acme.com",
              origin: "https://careers.acme.com",
              disabled: false,
              crossOriginIframes: [{ origin: "https://apply.unlisted-ats.example", url: "https://apply.unlisted-ats.example/form/1" }],
            };
          }
          throw new Error("Receiving end does not exist.");
        },
      },
      scripting: { executeScript: async () => [{ frameId: 0, result: true }] },
    };
    const fan = await toFrames<ScanReply>({ type: "scan" }, { registered: async () => [0] });
    const iframeChecks = [
      Array.isArray(fan.blockedFrames) && fan.blockedFrames.length === 1 && fan.blockedFrames[0]?.origin === "https://apply.unlisted-ats.example",
    ];

    const spaChecks = [
      detectPortal(mockRoot([mockEl("input", { type: "text" }), mockEl("div", { role: "combobox" }), mockEl("div", { role: "textbox" })]), "https://acme.example/careers/apply").id === "generic_ats",
      detectPortal(mockRoot([mockEl("input", { type: "email" }), mockEl("textarea"), mockEl("div", { contenteditable: "true" })]), "https://acme.example/jobs/123/apply").id === "generic_ats",
      detectPortal(mockRoot([mockEl("div", { role: "textbox" }), mockEl("div", { role: "listbox" }), mockEl("select")]), "https://acme.example/apply").id === "generic_ats",
    ];

    const shadowChecks = [
      detectPortal(mockRoot([mockEl("apply-widget", {}, { shadow: mockRoot([mockEl("input", { type: "text" }), mockEl("input", { type: "email" }), mockEl("textarea")]) })]), "https://acme.example/careers/apply").id === "generic_ats",
      detectPortal(mockRoot([mockEl("career-app", {}, { shadow: mockRoot([mockEl("div", { role: "textbox" }), mockEl("div", { role: "combobox" }), mockEl("select")]) })]), "https://acme.example/jobs/456").id === "generic_ats",
      detectPortal(mockRoot([mockEl("outer-shell", {}, { shadow: mockRoot([mockEl("inner-form", {}, { shadow: mockRoot([mockEl("input", { type: "text" }), mockEl("input", { type: "tel" }), mockEl("div", { contenteditable: "true" })]) })]) })]), "https://acme.example/apply").id === "generic_ats",
    ];

    const controlChecks = [
      detectPortal(mockRoot([mockEl("input", { type: "search" }), mockEl("a", { href: "/job/1" }), mockEl("a", { href: "/job/2" }), mockEl("a", { href: "/job/3" })]), "https://acme.example/careers").id === "job_board",
      isWorkdayHost("myworkday.com.evil.example") === false,
    ];

    expect(atsChecks.every(Boolean)).toBe(true);
    expect(iframeChecks.every(Boolean)).toBe(true);
    expect(spaChecks.every(Boolean)).toBe(true);
    expect(shadowChecks.every(Boolean)).toBe(true);
    expect(controlChecks.every(Boolean)).toBe(true);
  });
});
