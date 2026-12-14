// The toolbar popup draws before the bank read lands. The real popup.ts over a stand-in DOM (as popup-row.test.ts) and a
// background whose getBank resolves only when a test says: the shell and a loading state are on screen while the read is
// pending, every control that writes is off (and a click on it writes nothing) until a read has succeeded, a failed or
// timed-out read shows the existing error state with the controls still off, and a read that settles late (after a newer
// one, or after the popup closed) draws nothing.
import { afterEach, describe, expect, test } from "bun:test";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { type LocalArea, type Transport, createStore } from "../src/store";
import { viewSectionOrder } from "../src/home";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = ["chrome", "document", "window", "browser", "navigator", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://jobs.example/4012/a";
const LOADING = "Waiting for your saved answers to load";
const UNAVAILABLE = "Your saved answers could not be read. Re-scan to try again";
const WRITES = ["#fill", "#save", "#basic-save", "#add-btn", "#modal-add-save", "#modal-edit-save", "#disabled", "#selfid", "#export", "#import-btn"];
const WRITE_TYPES = new Set(["capture", "editAnswer", "deleteAnswer", "setSettings", "fillRun", "replaceBank", "contacts-put"]);

function answer(key: string): Answer {
  return { key, labels: [key], kind: "text", value: ["x"], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
}
function bankOf(...keys: string[]): Bank {
  const b = emptyBank();
  for (const k of keys) b.answers[k] = answer(k);
  return b;
}

interface Read { resolve: (v: unknown) => void; reject: (e: unknown) => void }
interface Env {
  el: (sel: string) => Any;
  reads: Read[];
  sent: Array<{ type: string; op?: string }>;
  fire: (type: string) => void;
  scans: () => number;
  /** The next chrome.tabs.query waits for `answerQuery` / `failQuery`. */
  holdNextQuery: () => void;
  answerQuery: (tab: { id: number; url: string }) => void;
  failQuery: (err: unknown) => void;
  /** Tab messages of this type (and background messages of this type) wait for `releaseHeld`. */
  hold: (type: string) => void;
  releaseHeld: () => void;
  /** Messages of this type that reached the tab. */
  toTab: (type: string) => number;
  /** Replace the next scan reply returned to the popup. */
  setScanReply: (reply: Record<string, unknown>) => void;
  /** Current child section IDs inside #tab-page in DOM order. */
  homeOrder: () => string[];
  /** Number of insertBefore DOM moves performed on #tab-page so far. */
  homeMoves: () => number;
}

const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
let boots = 0;

/** A popup over a fresh stand-in DOM. `getBank` is answered by `onGetBank` (default: held until the test settles it). */
async function boot(onGetBank?: () => Promise<unknown>, found = 2, contacts?: () => Promise<unknown>): Promise<Env> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const docRef: { current: Any } = { current: null };
  const makeChildAware = (node: Any, id?: string): Any => {
    if (id) node.id = id;
    node.parentElement = null;
    node.contains = (other: Any): boolean => {
      for (let cur = other; cur; cur = cur.parentElement) if (cur === node) return true;
      return false;
    };
    node.focus = (): void => {
      if (docRef.current) docRef.current.activeElement = node;
    };
    Object.defineProperty(node, "nextElementSibling", {
      configurable: true,
      get: () => {
        const p = node.parentElement;
        if (!p || !Array.isArray(p.kids)) return null;
        const idx = p.kids.indexOf(node);
        return idx >= 0 && idx + 1 < p.kids.length ? p.kids[idx + 1] : null;
      },
    });
    return node;
  };
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = makeChildAware(fakePage.doc.createElement("div"), sel.startsWith("#") ? sel.slice(1) : undefined);
      e.value = "";
      e.checked = false;
      byId.set(sel, e);
    }
    return e;
  };
  const tabPage = el("#tab-page");
  let homeMoveCount = 0;
  tabPage.insertBefore = (node: Any, ref: Any): Any => {
    homeMoveCount++;
    const prevIdx = tabPage.kids.indexOf(node);
    if (prevIdx >= 0) tabPage.kids.splice(prevIdx, 1);
    const refIdx = ref ? tabPage.kids.indexOf(ref) : -1;
    if (refIdx >= 0) tabPage.kids.splice(refIdx, 0, node);
    else tabPage.kids.push(node);
    node.parentElement = tabPage;
    // Simulate Chromium resetting activeElement to document.body when moving a subtree containing focus.
    if (docRef.current && docRef.current.activeElement && node.contains(docRef.current.activeElement)) {
      docRef.current.activeElement = docRef.current.body;
    }
    return node;
  };
  // Initial DOM order matches extension/static/popup.html before reconciliation.
  for (const id of ["status", "portal-card", "applied", "job-area", "missed-card", "home-empty-card", "form-view", "resume", "form-extra"]) {
    const child = el(`#${id}`);
    child.parentElement = tabPage;
    tabPage.kids.push(child);
  }
  const resumePick = el("#resume-pick");
  resumePick.parentElement = el("#resume");
  el("#resume").kids.push(resumePick);
  const docObj: Any = {
    ...fakePage.doc,
    activeElement: null,
    querySelector: el,
    querySelectorAll: () => [],
    getElementById: (id: string) => el(`#${id}`),
    body: el("body"),
    documentElement: el("html"),
    addEventListener() {},
  };
  docRef.current = docObj;
  g.document = docObj;
  const listeners: Record<string, Array<() => void>> = {};
  g.window = { addEventListener(t: string, fn: () => void) { (listeners[t] ??= []).push(fn); }, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  const reads: Read[] = [];
  const sent: Env["sent"] = [];
  let scans = 0;
  let holdQuery = false;
  let queryWaiter: { resolve: (v: unknown) => void; reject: (e: unknown) => void } | null = null;
  const holding = new Set<string>();
  const held: Array<() => void> = [];
  const tabCount: Record<string, number> = {};
  let scanReply: Record<string, unknown> = {
    fields: found, matched: 0, host: "jobs.example", disabled: false,
    coverage: { found, known: 0, fillable: 0, unknown: found, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: found > 0 ? ["Q one", "Q two"] : [], unknownListed: found > 0 ? 2 : 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };
  const createdTabs: string[] = [];
  g.chrome = {
    runtime: {
      sendMessage(m: { type: string; op?: string }) {
        sent.push({ type: m.type, op: m.op });
        if (m.type === "getBank") return onGetBank ? onGetBank() : new Promise((resolve, reject) => { reads.push({ resolve, reject }); });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (holding.has(m.type)) return new Promise(r => { held.push(() => r({ ok: true })); });
        if (m.type === "contacts") return contacts ? contacts() : Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        if (m.type === "capture") return Promise.resolve({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      create: async ({ url }: { url: string }) => { createdTabs.push(url); return { id: 99, url }; },
      query: () => {
        if (holdQuery) {
          holdQuery = false;
          return new Promise((resolve, reject) => { queryWaiter = { resolve, reject }; });
        }
        return Promise.resolve([{ id: 5, url: PAGE }]);
      },
      sendMessage(_id: number, m: { type: string }) {
        tabCount[m.type] = (tabCount[m.type] ?? 0) + 1;
        if (holding.has(m.type)) return new Promise(r => { held.push(() => r({ ok: true })); });
        if (m.type === "scan") { scans++; return Promise.resolve(scanReply); }
        return Promise.resolve({ ok: true });
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = class {};
  g.navigator = { clipboard: { writeText: async () => undefined } };
  await import(`../src/popup.ts?paint-${++boots}`);
  await settle();
  return {
    el, reads, sent,
    fire: t => { for (const fn of listeners[t] ?? []) fn(); },
    scans: () => scans,
    holdNextQuery: () => { holdQuery = true; },
    answerQuery: tab => queryWaiter?.resolve([tab]),
    failQuery: err => queryWaiter?.reject(err),
    hold: type => { holding.add(type); },
    releaseHeld: () => { holding.clear(); for (const r of held.splice(0)) r(); },
    toTab: type => tabCount[type] ?? 0,
    setScanReply: reply => { scanReply = reply; },
    homeOrder: () => tabPage.kids.map((k: Any) => k.id),
    homeMoves: () => homeMoveCount,
  };
}

afterEach(() => { for (const k of KEYS) g[k] = saved[k]; });

const text = (e: Env, sel: string): string => String(e.el(sel).textContent);
const writes = (e: Env): string[] => e.sent.filter(m => WRITE_TYPES.has(m.type) || (m.type === "contacts" && m.op === "put")).map(m => m.type);

describe("first paint while the bank read is pending", () => {
  test("the shell and a loading state are on screen and the page scan has already run", async () => {
    const e = await boot();
    expect(e.reads.length).toBe(1); // the read is still open
    expect(text(e, "#host")).toBe("jobs.example");
    expect(text(e, "#status")).toContain("loading your saved answers");
    expect(text(e, "#count")).toBe("Loading saved answers…");
    expect(text(e, "#storage")).toBe("Reading your saved answers…");
    expect(e.scans()).toBeGreaterThan(0); // the scan does not wait behind the read
  });

  test("the answers appear when the read lands, and nothing was drawn as empty before", async () => {
    const e = await boot();
    e.reads[0]!.resolve({ bank: bankOf("city", "email"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("2 saved answers");
    expect(text(e, "#storage")).toContain("Mac app");
  });
});

describe("controls that write wait for the first successful read", () => {
  test("are disabled with the reason, and a click writes nothing", async () => {
    const e = await boot();
    for (const sel of WRITES) {
      expect(e.el(sel).disabled).toBe(true);
      expect(e.el(sel).title).toBe(LOADING);
    }
    e.el("#add-label").value = "Portfolio";
    e.el("#add-value").value = "https://example.test";
    e.el("#basic-city").value = "Berlin";
    await e.el("#fill").onclick();
    await e.el("#save").onclick();
    await e.el("#basic-save").onclick();
    await e.el("#modal-add-save").onclick();
    await e.el("#modal-edit-save").onclick();
    await e.el("#selfid").onchange();
    await e.el("#disabled").onchange();
    await e.el("#import-btn").onclick();
    await settle();
    expect(writes(e)).toEqual([]);
    expect(e.sent.filter(m => m.type === "getBank").length).toBe(1); // no click started a refresh either
  });

  test("open once the read lands, and a write then goes through", async () => {
    const e = await boot();
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    for (const sel of WRITES) {
      if (sel === "#fill") continue; // needs a form on the page as well, which the scan found
      expect(e.el(sel).disabled).toBe(false);
    }
    expect(e.el("#fill").disabled).toBe(false);
    expect(e.el("#fill").title).not.toBe(LOADING);
    e.el("#add-label").value = "Portfolio";
    e.el("#add-value").value = "https://example.test";
    e.el("#modal-add-save").onclick();
    await settle();
    expect(writes(e)).toEqual(["capture"]);
  });
});

describe("a read that fails", () => {
  const HOME_DOWN = "your saved answers are kept by the Vani Apply Mac app, which did not answer (timed out)";

  // These pages have no form: with one, the scan's own coverage line replaces the status as it always has.
  test("a reply with an error keeps the error line, the profile hidden and the controls off", async () => {
    const e = await boot(undefined, 0);
    e.reads[0]!.resolve({ error: HOME_DOWN });
    await settle();
    expect(text(e, "#status")).toBe("Could not read your saved answers.");
    expect(e.el("#status").dataset.tone).toBe("error");
    expect(e.el("#status").title).toBe(HOME_DOWN);
    expect(e.el("#home-profile").hidden).toBe(true);
    expect(text(e, "#count")).toBe("Saved answers unavailable");
    expect(text(e, "#storage")).toContain("could not be read");
    for (const sel of WRITES) {
      expect(e.el(sel).disabled).toBe(true);
      expect(e.el(sel).title).toBe(UNAVAILABLE);
    }
    await e.el("#modal-add-save").onclick();
    expect(writes(e)).toEqual([]);
  });

  test("a re-scan that reads the bank afterwards opens the controls and replaces the unavailable text", async () => {
    const e = await boot(undefined, 0);
    e.reads[0]!.resolve({ error: HOME_DOWN });
    await settle();
    e.el("#btn-rescan").onclick();
    await settle();
    expect(text(e, "#count")).toBe("Loading saved answers…");
    expect(e.el("#add-btn").title).toBe(LOADING);
    e.reads[1]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("1 saved answers");
    expect(e.el("#add-btn").disabled).toBe(false);
    expect(e.el("#add-btn").title).not.toBe(UNAVAILABLE);
  });

  test("a rejected read reaches the popup's error state, not a spinner", async () => {
    const e = await boot();
    e.reads[0]!.reject(new Error(HOME_DOWN));
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("error");
    expect(e.el("#status").dataset.tone).toBe("error");
    expect(text(e, "#status")).not.toContain("loading your saved answers");
    expect(text(e, "#count")).toBe("Saved answers unavailable");
    for (const sel of WRITES) {
      expect(e.el(sel).disabled).toBe(true);
      expect(e.el(sel).title).toBe(UNAVAILABLE);
    }
  });

  test("the store's own timeout ends the loading state: a Mac app that never answers is the error state", async () => {
    // The real store (the one the background uses), whose Mac app answered once and then hangs; its 40 ms call bound stands for CALL_TIMEOUT_MS.
    const data: Record<string, unknown> = {};
    const local: LocalArea = { get: async k => (k in data ? { [k]: data[k] } : {}), set: async i => { Object.assign(data, i); }, remove: async k => { delete data[k]; } };
    let hung = false;
    const transport: Transport = async msg => {
      if (hung) return new Promise(() => undefined);
      const m = msg as { op?: string };
      if (m.op === "ping") return { ok: true, protocol: 1, rev: 1 };
      if (m.op === "get") return { rev: 1, bank: bankOf("city") };
      return { error: "unknown op" };
    };
    const store = createStore({ transport, local, session: null, timeoutMs: 40, modeTtlMs: 0, freshMs: 0 });
    await store.loadBank(); // the Mac app has answered: the store now fails closed
    hung = true;
    const t0 = Date.now();
    const e = await boot(() => store.loadBank().then(bank => ({ bank, mode: "mac-app" }), (err: Error) => ({ error: err.message })), 0);
    await settle(120);
    expect(Date.now() - t0).toBeLessThan(2000);
    expect(text(e, "#status")).toBe("Could not read your saved answers.");
    expect(e.el("#status").dataset.tone).toBe("error");
    expect(e.el("#status").title).toContain("Mac app");
    expect(e.el("#home-profile").hidden).toBe(true);
    expect(text(e, "#count")).toBe("Saved answers unavailable"); // neither loading for good nor "0 saved answers"
    expect(text(e, "#storage")).toContain("could not be read");
    for (const sel of WRITES) {
      expect(e.el(sel).disabled).toBe(true);
      expect(e.el(sel).title).toBe(UNAVAILABLE);
    }
  });
});

describe("a read that settles late", () => {
  test("after the popup was closed draws nothing and throws nothing", async () => {
    const unhandled: unknown[] = [];
    const onRej = (r: unknown): void => { unhandled.push(r); };
    process.on("unhandledRejection", onRej);
    try {
      const e = await boot();
      e.fire("pagehide");
      e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
      await settle();
      expect(text(e, "#count")).toBe("Loading saved answers…");
      expect(e.el("#add-btn").disabled).toBe(true);
      expect(text(e, "#tab-page")).toBe("");
      expect(e.el("#tab-page").dataset.view).toBeUndefined();
      expect(unhandled).toEqual([]);
    } finally {
      process.off("unhandledRejection", onRej);
    }
  });

  test("an older read that lands after a newer one does not paint over it", async () => {
    const e = await boot();
    e.el("#btn-rescan").onclick(); // the second refresh, while the first is open
    await settle();
    expect(e.reads.length).toBe(2);
    e.reads[1]!.resolve({ bank: bankOf("city", "email"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("2 saved answers");
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("2 saved answers");
  });

  test("an older read that lands first is dropped, and the newer one paints", async () => {
    const e = await boot();
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("Loading saved answers…"); // nothing drawn from the superseded read
    expect(e.el("#add-btn").disabled).toBe(true);
    e.reads[1]!.resolve({ bank: bankOf("city", "email", "phone"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("3 saved answers");
    expect(e.el("#add-btn").disabled).toBe(false);
  });
});

describe("a redraw never re-enables a control whose action is running", () => {
  test("Save stays disabled while it runs, after a refresh lands, and a second click starts nothing", async () => {
    const e = await boot();
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#save").disabled).toBe(false);
    e.hold("capture");
    void e.el("#save").onclick(); // the capture is now in flight
    await settle();
    expect(e.el("#save").disabled).toBe(true);
    expect(e.toTab("capture")).toBe(1);
    e.el("#btn-rescan").onclick(); // a rescan whose refresh succeeds while Save is mid-flight
    await settle();
    e.reads[1]!.resolve({ bank: bankOf("city", "email"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("2 saved answers"); // the refresh did land
    expect(e.el("#save").disabled).toBe(true);
    expect(e.el("#add-btn").disabled).toBe(false);
    e.releaseHeld();
    await settle();
    e.reads[2]!.resolve({ bank: bankOf("city", "email"), mode: "mac-app" }); // the refresh Save itself ends with
    await settle();
    expect(e.el("#save").disabled).toBe(false); // busy()'s own restore
  });

  test("Fill stays disabled while it runs and keeps its no-form rule", async () => {
    const e = await boot();
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#fill").disabled).toBe(false);
    e.hold("fillRun");
    void e.el("#fill").onclick();
    await settle();
    expect(e.el("#fill").disabled).toBe(true);
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[1]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#fill").disabled).toBe(true);
    expect(e.sent.filter(m => m.type === "fillRun").length).toBe(1);
    e.releaseHeld();
    await settle();
  });

  test("a page with no form leaves Fill off after the controls open", async () => {
    const e = await boot(undefined, 0);
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#fill").disabled).toBe(true);
    expect(e.el("#save").disabled).toBe(false);
  });
});

describe("an older rescan does not touch what a newer one owns", () => {
  test("its tab query settling late changes neither the host nor starts a read", async () => {
    const e = await boot();
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    e.holdNextQuery();
    e.el("#btn-rescan").onclick(); // older: its tab query is open
    await settle();
    const reads = e.sent.filter(m => m.type === "getBank").length;
    e.el("#btn-rescan").onclick(); // newer
    await settle();
    e.reads[1]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    const after = e.sent.filter(m => m.type === "getBank").length;
    e.answerQuery({ id: 6, url: "https://elsewhere.example/x" });
    await settle();
    expect(text(e, "#host")).toBe("jobs.example");
    expect(e.sent.filter(m => m.type === "getBank").length).toBe(after);
    expect(after).toBe(reads + 1);
  });

  test("its tab query failing late does not put an error over the newer scan", async () => {
    const e = await boot(undefined, 0);
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    e.holdNextQuery();
    e.el("#btn-rescan").onclick();
    await settle();
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[1]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    const view = e.el("#tab-page").dataset.view;
    expect(view).not.toBe("error");
    e.failQuery(new Error("tab went away"));
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe(view);
    expect(e.el("#status").dataset.tone).not.toBe("error");
  });
});

describe("the bank is not exposed before its contacts are read", () => {
  test("the Answers list stays empty and the controls off while contacts are pending", async () => {
    let release: (v: unknown) => void = () => undefined;
    const e = await boot(undefined, 0, () => new Promise(r => { release = r; }));
    e.reads[0]!.resolve({ bank: bankOf("city", "email"), mode: "mac-app" });
    await settle();
    e.el("#filter").oninput(); // the user opens or filters Answers now
    expect(e.el("#answers").kids.length).toBe(0);
    expect(text(e, "#count")).toBe("Loading saved answers…");
    expect(e.el("#add-btn").disabled).toBe(true);
    release({ keys: [] });
    await settle();
    expect(e.el("#answers").kids.length).toBe(2);
    expect(text(e, "#count")).toBe("2 saved answers");
    expect(e.el("#add-btn").disabled).toBe(false);
  });
});

describe("a superseded read that rejects", () => {
  test("is quiet: the newer refresh's view is not replaced by the older read's error", async () => {
    const e = await boot(undefined, 0);
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    e.el("#btn-rescan").onclick(); // a rescan whose read (reads[1]) is held
    await settle();
    void e.el("#selfid").onchange(); // a save-like action: setSettings, then a newer refresh (reads[2])
    await settle();
    expect(e.reads.length).toBe(3);
    e.reads[2]!.resolve({ bank: bankOf("city", "email"), mode: "mac-app" });
    await settle();
    expect(text(e, "#count")).toBe("2 saved answers");
    const view = e.el("#tab-page").dataset.view;
    e.reads[1]!.reject(new Error("Mac app unreachable: timed out")); // the older read fails afterwards
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe(view);
    expect(view).not.toBe("error");
    expect(e.el("#status").dataset.tone).not.toBe("error");
    expect(text(e, "#count")).toBe("2 saved answers");
  });

  test("a current refresh that rejects still reaches the error state", async () => {
    const e = await boot(undefined, 0);
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[1]!.reject(new Error("Mac app unreachable: timed out"));
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("error");
    expect(e.el("#status").dataset.tone).toBe("error");
  });
});

describe("Home tab DOM order reconciliation", () => {
  const emptyCoverage = { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] };

  test("reconciles #tab-page children to viewSectionOrder across views and is a no-op when already ordered", async () => {
    const e = await boot(undefined, 2);
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("form");
    expect(e.homeOrder()).toEqual([...viewSectionOrder("form")]);

    // Re-scanning into the same view performs zero DOM moves.
    const movesAfterForm = e.homeMoves();
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[1]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("form");
    expect(e.homeMoves()).toBe(movesAfterForm);

    // Transition to job view moves resume and job-area ahead of home-empty-card.
    e.setScanReply({
      fields: 0, matched: 0, host: "jobs.example", disabled: false,
      coverage: emptyCoverage,
      portal: { id: "greenhouse", name: "Greenhouse", icon: "🏢", tips: [], isJobBoard: false, isATS: true },
      job: { title: "Backend Engineer", description: "Build distributed systems in Go and TypeScript for our core platform." },
    });
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[2]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("job");
    expect(e.homeOrder()).toEqual([...viewSectionOrder("job")]);

    // Transition to disabled view puts resume above home-empty-card.
    e.setScanReply({
      fields: 0, matched: 0, host: "jobs.example", disabled: true,
      coverage: emptyCoverage,
      portal: { id: "general", name: "General", badge: "", isJobBoard: false },
    });
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[3]!.resolve({ bank: { ...bankOf("city"), settings: { captureSelfId: false, disabledHosts: ["jobs.example"] } }, mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("disabled");
    expect(e.homeOrder()).toEqual([...viewSectionOrder("disabled")]);
  });

  test("preserves keyboard focus on an active descendant when its section moves and stays visible", async () => {
    const e = await boot(undefined, 2);
    e.reads[0]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("form");

    // Focus #resume-pick inside #resume (visible in both form and job views).
    e.el("#resume").hidden = false;
    e.el("#resume-pick").focus();
    expect((g.document as Any).activeElement).toBe(e.el("#resume-pick"));

    // Transition form -> job moves #resume; focus must be restored to #resume-pick rather than body.
    e.setScanReply({
      fields: 0, matched: 0, host: "jobs.example", disabled: false,
      coverage: emptyCoverage,
      portal: { id: "greenhouse", name: "Greenhouse", icon: "🏢", tips: [], isJobBoard: false, isATS: true },
      job: { title: "Backend Engineer", description: "Build distributed systems in Go and TypeScript for our core platform." },
    });
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[1]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("job");
    expect(e.homeOrder()).toEqual([...viewSectionOrder("job")]);
    expect((g.document as Any).activeElement).toBe(e.el("#resume-pick"));

    // Transition job -> idle hides #resume via CSS; focus must not be forced back onto a hidden control.
    e.setScanReply({
      fields: 0, matched: 0, host: "jobs.example", disabled: false,
      coverage: emptyCoverage,
      portal: { id: "general", name: "General", badge: "", isJobBoard: false },
    });
    e.el("#btn-rescan").onclick();
    await settle();
    e.reads[2]!.resolve({ bank: bankOf("city"), mode: "mac-app" });
    await settle();
    expect(e.el("#tab-page").dataset.view).toBe("idle");
    expect(e.homeOrder()).toEqual([...viewSectionOrder("idle")]);
  });
});
