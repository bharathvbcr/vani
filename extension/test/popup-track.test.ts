// Popup Home tab "Track in Vani" handler: forwards description, location, and active tab title within ingest
// UTF-8 byte limits, handles blank/missing fallbacks and oversized URL rejection, and stays hidden in store builds.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  type IngestRequest,
  MAX_COMPANY,
  MAX_LOCATION,
  MAX_PAGE_TITLE,
  MAX_SNIPPET,
  MAX_TITLE,
  MAX_URL,
  ingestJobsProblem,
} from "../src/ingest";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const saved: Record<string, unknown> = {
  chrome: g.chrome,
  document: g.document,
  window: g.window,
  browser: g.browser,
  navigator: g.navigator,
  VANI_STORE_BUILD: g.VANI_STORE_BUILD,
};

const PAGE = "https://jobs.example/roles/42";
const enc = new TextEncoder();
const utf8Bytes = (s: string): number => enc.encode(s).length;

const fakePage = createFakePage(PAGE, [], null);
const byId = new Map<string, Any>();
const el = (sel: string): Any => {
  let e = byId.get(sel);
  if (!e) {
    e = fakePage.doc.createElement("div");
    e.value = "";
    e.checked = false;
    e.hidden = false;
    e.disabled = false;
    byId.set(sel, e);
  }
  return e;
};
const popupDoc: Any = {
  ...fakePage.doc,
  querySelector: el,
  querySelectorAll: () => [],
  getElementById: el,
  body: el("body"),
  documentElement: el("html"),
  addEventListener() {},
};

let activeTab: { id: number; url: string; title?: string } = {
  id: 9,
  url: `${PAGE}?utm_source=newsletter#apply`,
  title: "Staff Software Engineer — Acme Careers",
};

interface TestJob {
  company: string;
  title: string;
  description: string;
  location?: string;
}

const emptyCoverage = {
  found: 0,
  known: 0,
  fillable: 0,
  unknown: 0,
  manual: 0,
  skipped: 0,
  capped: false,
  unread: 0,
  unknownLabels: [],
  unknownListed: 0,
  questions: [],
  manualLabels: [],
  manualQuestions: [],
  held: [],
};

let currentJob: TestJob | undefined = {
  company: "  Acme Corp  ",
  title: "  Staff Software Engineer  ",
  description: "  About the role\nBuild reliable distributed systems.  ",
  location: "  San Francisco, CA  ",
};

const sentIngests: IngestRequest[] = [];

const settle = async (n = 30): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};
const text = (sel: string): string => String(el(sel).textContent);

function installMockGlobals(storeBuild: boolean): void {
  g.VANI_STORE_BUILD = storeBuild;
  g.document = popupDoc;
  g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      sendMessage(m: Record<string, unknown>) {
        if (m.type === "getBank") return Promise.resolve({ bank: emptyBank(), mode: "mac-app" });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        if (m.type === "ingestJobs") {
          sentIngests.push(m as unknown as IngestRequest);
          return Promise.resolve({ queued: 1 });
        }
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: async () => [activeTab],
      sendMessage(_id: number, m: { type: string }) {
        if (m.type === "scan") {
          let host = "";
          try { host = new URL(activeTab.url).hostname; } catch { host = ""; }
          return Promise.resolve({
            fields: 0,
            matched: 0,
            host,
            disabled: false,
            coverage: emptyCoverage,
            portal: { id: "general", name: "General", badge: "", isJobBoard: false },
            job: currentJob,
          });
        }
        if (m.type === "getRelevance") return Promise.resolve({ relevance: undefined, url: activeTab.url });
        return Promise.resolve({ ok: true });
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    if (!(name in saved)) saved[name] = g[name];
    g[name] = class {};
  }
  g.navigator = { clipboard: { writeText: async () => undefined } };
}

async function rescan(): Promise<void> {
  el("#btn-rescan").onclick();
  await settle(40);
}

async function clickTrack(): Promise<void> {
  await el("#job-track").onclick();
  await settle(20);
}

beforeAll(async () => {
  installMockGlobals(false);
  await import("../src/popup.ts?popup-track");
  await settle(60);
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.document = saved.document;
  g.window = saved.window;
  g.browser = saved.browser;
  g.navigator = saved.navigator;
  g.VANI_STORE_BUILD = saved.VANI_STORE_BUILD;
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    g[name] = saved[name];
  }
});

describe("popup Home tab Track in Vani", () => {
  test("forwards description, location, and tab title with scrubbed URL", async () => {
    sentIngests.length = 0;
    expect(el("#job-actions").hidden).toBe(false);

    await clickTrack();

    expect(sentIngests.length).toBe(1);
    const req = sentIngests[0]!;
    expect(ingestJobsProblem(req as unknown as Record<string, unknown>)).toBeNull();
    expect(req.saveSearch).toBe(false);
    expect(req.page).toEqual({
      url: PAGE,
      title: "Staff Software Engineer — Acme Careers",
    });
    expect(req.jobs).toEqual([
      {
        title: "Staff Software Engineer",
        company: "Acme Corp",
        location: "San Francisco, CA",
        url: PAGE,
        snippet: "About the role\nBuild reliable distributed systems.",
      },
    ]);
    expect(text("#status")).toContain("Vani:");
    expect(el("#job-track").disabled).toBe(false);
  });

  test("clips oversized multi-byte UTF-8 fields to ingest byte bounds", async () => {
    sentIngests.length = 0;
    const longTitle = "🚀 Senior Résumé Platform Engineer — 東京チーム ".repeat(12);
    const longCompany = "株式会社クラウド・システムズ Éclair Labs ".repeat(12);
    const multiOfficeLocation = [
      "San Francisco, CA (United States)",
      "New York, NY (United States)",
      "Seattle, WA (United States)",
      "Austin, TX (United States)",
      "London, United Kingdom",
      "München, Deutschland",
      "東京, 日本",
      "Singapore",
      "Sydney, Australia",
    ].join("; ");
    const longBoilerplate = "Welcome to Acme! We celebrate innovation across the globe. ".repeat(30);
    const longRole = `Responsibilities\n${"設計と実装を担当します — build resilient Go & TypeScript services. ".repeat(120)}`;
    const longDescription = `${longBoilerplate}\n${longRole}`;
    const longPageTitle = "🔥 Open Role — エンジニア募集 — Acme Careers ".repeat(12);

    expect(utf8Bytes(longTitle)).toBeGreaterThan(MAX_TITLE);
    expect(utf8Bytes(longCompany)).toBeGreaterThan(MAX_COMPANY);
    expect(utf8Bytes(multiOfficeLocation)).toBeGreaterThan(MAX_LOCATION);
    expect(utf8Bytes(longDescription)).toBeGreaterThan(MAX_SNIPPET);
    expect(utf8Bytes(longPageTitle)).toBeGreaterThan(MAX_PAGE_TITLE);

    activeTab = { id: 9, url: PAGE, title: longPageTitle };
    currentJob = {
      title: longTitle,
      company: longCompany,
      location: multiOfficeLocation,
      description: longDescription,
    };
    await rescan();
    await clickTrack();

    expect(sentIngests.length).toBe(1);
    const req = sentIngests[0]!;
    expect(ingestJobsProblem(req as unknown as Record<string, unknown>)).toBeNull();
    expect(utf8Bytes(req.page.title)).toBeGreaterThan(0);
    expect(utf8Bytes(req.page.title)).toBeLessThanOrEqual(MAX_PAGE_TITLE);
    expect(req.page.title.endsWith("…")).toBe(true);

    const job = req.jobs[0]!;
    expect(utf8Bytes(job.title)).toBeGreaterThan(0);
    expect(utf8Bytes(job.title)).toBeLessThanOrEqual(MAX_TITLE);
    expect(job.title.endsWith("…")).toBe(true);

    expect(utf8Bytes(job.company)).toBeGreaterThan(0);
    expect(utf8Bytes(job.company)).toBeLessThanOrEqual(MAX_COMPANY);
    expect(job.company.endsWith("…")).toBe(true);

    expect(utf8Bytes(job.location)).toBeGreaterThan(0);
    expect(utf8Bytes(job.location)).toBeLessThanOrEqual(MAX_LOCATION);
    expect(job.location).toBe("San Francisco, CA (United States) (+8 more)");

    expect(utf8Bytes(job.snippet)).toBeGreaterThan(0);
    expect(utf8Bytes(job.snippet)).toBeLessThanOrEqual(MAX_SNIPPET);
    expect(job.snippet.startsWith("Responsibilities\n")).toBe(true);
    expect(job.snippet.endsWith("…")).toBe(true);
    expect(text("#status")).toContain("Vani:");
  });

  test("clips an oversized single multi-byte location without semicolons", async () => {
    sentIngests.length = 0;
    const singleLongLocation = "東京都渋谷区道玄坂一丁目・リモート可 ".repeat(10);
    expect(utf8Bytes(singleLongLocation)).toBeGreaterThan(MAX_LOCATION);

    activeTab = { id: 9, url: PAGE, title: "Role" };
    currentJob = {
      title: "Backend Engineer",
      company: "Acme",
      location: singleLongLocation,
      description: "Build APIs.",
    };
    await rescan();
    await clickTrack();

    expect(sentIngests.length).toBe(1);
    const job = sentIngests[0]!.jobs[0]!;
    expect(utf8Bytes(job.location)).toBeGreaterThan(0);
    expect(utf8Bytes(job.location)).toBeLessThanOrEqual(MAX_LOCATION);
    expect(job.location.endsWith("…")).toBe(true);
  });

  test("sends empty strings for missing or whitespace description, location, and tab title and falls back to host for company", async () => {
    sentIngests.length = 0;
    activeTab = { id: 9, url: PAGE, title: "   " };
    currentJob = {
      title: "Platform Engineer",
      company: "   ",
      description: "  \n\t  ",
      location: "   ",
    };
    await rescan();
    await clickTrack();

    expect(sentIngests.length).toBe(1);
    expect(sentIngests[0]!.page).toEqual({ url: PAGE, title: "" });
    expect(sentIngests[0]!.jobs).toEqual([
      {
        title: "Platform Engineer",
        company: "jobs.example",
        location: "",
        url: PAGE,
        snippet: "",
      },
    ]);

    sentIngests.length = 0;
    activeTab = { id: 9, url: PAGE, title: undefined };
    currentJob = {
      title: "Platform Engineer",
      company: "",
      description: "",
    };
    await rescan();
    await clickTrack();

    expect(sentIngests.length).toBe(1);
    expect(sentIngests[0]!.page).toEqual({ url: PAGE, title: "" });
    expect(sentIngests[0]!.jobs[0]).toEqual({
      title: "Platform Engineer",
      company: "jobs.example",
      location: "",
      url: PAGE,
      snippet: "",
    });
  });

  test("hides Track in Vani when title is missing or page is not http(s)", async () => {
    activeTab = { id: 9, url: PAGE, title: "Acme" };
    currentJob = { title: "   ", company: "Acme", description: "Desc" };
    await rescan();
    expect(el("#job-actions").hidden).toBe(true);

    activeTab = { id: 9, url: "chrome://extensions", title: "Extensions" };
    currentJob = { title: "Engineer", company: "Acme", description: "Desc" };
    await rescan();
    expect(el("#job-actions").hidden).toBe(true);
  });

  test("rejects an oversized URL via prepareIngest and surfaces the error in status", async () => {
    sentIngests.length = 0;
    const hugeUrl = `https://jobs.example/roles/${"a".repeat(MAX_URL)}`;
    expect(utf8Bytes(hugeUrl)).toBeGreaterThan(MAX_URL);

    activeTab = { id: 9, url: hugeUrl, title: "Huge URL Role" };
    currentJob = {
      title: "Engineer",
      company: "Acme",
      location: "Remote",
      description: "Role description.",
    };
    await rescan();
    await clickTrack();

    expect(sentIngests.length).toBe(0);
    expect(text("#status")).toContain("Nothing to send");
    expect(el("#job-track").disabled).toBe(false);
  });
});

describe("popup Home tab Track in Vani in store build", () => {
  test("hides #job-actions when VANI_STORE_BUILD is true", async () => {
    sentIngests.length = 0;
    byId.clear();
    activeTab = { id: 9, url: PAGE, title: "Staff Software Engineer — Acme Careers" };
    currentJob = {
      title: "Staff Software Engineer",
      company: "Acme Corp",
      location: "San Francisco, CA",
      description: "Build reliable distributed systems.",
    };
    installMockGlobals(true);
    await import("../src/popup.ts?popup-track-store");
    await settle(60);

    expect(el("#job-actions").hidden).toBe(true);
    expect(byId.has("#job-track")).toBe(false);
    expect(sentIngests.length).toBe(0);
  });
});
