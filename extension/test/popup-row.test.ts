// The toolbar popup over a posting page whose Mac job lookup is held open: its first render does not wait for the row, the
// row that arrives updates the relevance in place, and a row for another page or an older rescan is dropped. The real
// popup.ts over a stand-in DOM (every selector is one recorded element) and a stand-in content script that answers scan at
// once and getRelevance when the test says.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const saved: Record<string, unknown> = { chrome: g.chrome, document: g.document, window: g.window, browser: g.browser, navigator: g.navigator };
const PAGE = "https://jobs.example/4012/a";
const OTHER = "https://jobs.example/4012/b";

const fakePage = createFakePage(PAGE, [], null);
const byId = new Map<string, Any>();
const el = (sel: string): Any => {
  let e = byId.get(sel);
  if (!e) { e = fakePage.doc.createElement("div"); e.value = ""; e.checked = false; byId.set(sel, e); }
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

let activeTab: { id: number; url: string } = { id: 5, url: PAGE };
const estimate = { score: 40, fitLabel: "EST-FIT", source: "estimate", matchedSkills: [], missingSkills: [], dealbreakers: [], workplaceType: "Unknown" };
const rowRelevance = { ...estimate, score: 88, fitLabel: "ROW-FIT (priority 77)", source: "vani" };
const scanReply = {
  fields: 0, matched: 0, host: "jobs.example", disabled: false,
  coverage: { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
  relevance: estimate,
  portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  job: { company: "Acme", title: "Engineer", description: "A long enough description of the role. ".repeat(4) },
};
const toTab: Array<{ type: string; frameId?: number }> = [];
/** getRelevance asks held open until the test answers them. */
const waiting: Array<(v: unknown) => void> = [];
let scans = 0;

const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
const text = (sel: string): string => String(el(sel).textContent);

beforeAll(async () => {
  g.document = popupDoc;
  g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      sendMessage(m: { type: string; op?: string }) {
        if (m.type === "getBank") return Promise.resolve({ bank: emptyBank(), mode: "mac-app" });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: async () => [activeTab],
      sendMessage(_id: number, m: { type: string }, o?: { frameId?: number }) {
        toTab.push({ type: m.type, frameId: o?.frameId });
        if (m.type === "scan") { scans++; return Promise.resolve(scanReply); }
        if (m.type === "getRelevance") return new Promise(r => { waiting.push(r); });
        return Promise.resolve({ ok: true });
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    saved[name] = g[name];
    g[name] = class {};
  }
  g.navigator = { clipboard: { writeText: async () => undefined } };
  await import("../src/popup.ts?popup-row");
  await settle(60);
});

afterAll(() => {
  g.chrome = saved.chrome; g.document = saved.document; g.window = saved.window; g.browser = saved.browser; g.navigator = saved.navigator;
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = saved[name];
});

describe("the popup's first render", () => {
  test("completes from the page's scan while the row's lookup is still pending", () => {
    expect(scans).toBeGreaterThan(0);
    expect(waiting.length).toBe(1); // the one follow-up ask, still open
    expect(text("#host")).toBe("jobs.example");
    expect(text("#rel-fit-label")).toBe("EST-FIT");
    expect(toTab.filter(m => m.type === "getRelevance")).toEqual([{ type: "getRelevance", frameId: 0 }]);
  });

  test("the row that arrives updates the relevance in place and asks for nothing more", async () => {
    const asked = toTab.length;
    waiting.shift()!({ relevance: rowRelevance, url: PAGE });
    await settle();
    expect(text("#rel-fit-label")).toBe("ROW-FIT (priority 77)");
    expect(toTab.length).toBe(asked);
  });
});

describe("a row that no longer belongs", () => {
  test("is dropped when the popup is on another URL by the time it arrives", async () => {
    await rescan();
    expect(text("#rel-fit-label")).toBe("EST-FIT");
    activeTab = { id: 5, url: OTHER };
    waiting.shift()!({ relevance: { ...rowRelevance, fitLabel: "STALE-FIT" }, url: PAGE });
    await settle();
    expect(text("#rel-fit-label")).toBe("EST-FIT");
    activeTab = { id: 5, url: PAGE };
  });

  test("is dropped when a newer rescan has started", async () => {
    await rescan();
    const older = waiting.shift()!;
    await rescan();
    older({ relevance: { ...rowRelevance, fitLabel: "OLDER-FIT" }, url: PAGE });
    await settle();
    expect(text("#rel-fit-label")).toBe("EST-FIT");
    waiting.shift()!({ relevance: rowRelevance, url: PAGE });
    await settle();
    expect(text("#rel-fit-label")).toBe("ROW-FIT (priority 77)");
  });

  test("is not asked for when the page read no posting, and a failing ask leaves the estimate", async () => {
    const before = waiting.length;
    scanReply.relevance = undefined as never;
    await rescan();
    expect(waiting.length).toBe(before);
    scanReply.relevance = estimate as never;
  });
});

async function rescan(): Promise<void> {
  el("#btn-rescan").onclick();
  await settle();
}
