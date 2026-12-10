// The real content script on a posting page, with the Mac app's job lookup held open: the panel is drawn from the page
// alone, the row that arrives updates it in place, a row for a page left behind is dropped, and one that arrives after the
// owner closed the panel draws nothing. The page is test/fakepage.ts's minimal stand-in, and its posting id is in every URL
// the test moves to, so the posting still reads as the page's after a route change.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { closeButton, createFakePage, press } from "./fakepage";

const PAGE_A = "https://jobs.example/4012/a";
const PAGE_B = "https://jobs.example/4012/b";
const PAGE_C = "https://jobs.example/4012/c";
const PAGE_D = "https://jobs.example/4012/d";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome };
const posting = { "@type": "JobPosting", title: "Inference Engineer", identifier: "4012", description: "Build and run low latency model serving systems on GPUs. ".repeat(6), hiringOrganization: { name: "Acme" } };
const page = createFakePage(PAGE_A, ["Preferred name", "Email address", "Phone number"], posting);
const sent: Array<{ type?: string; url?: string }> = [];
/** jobRow asks held open until the test answers them, in the order asked. */
const rowWaiting: Array<{ url: string; reply: (v: unknown) => void }> = [];
let listener: Listener | undefined;

const row = (label: string, note?: string) => ({
  row: { v: 1, key: "gh:acme:1", title: "Inference Engineer", company: "Acme", status: "digested", status_label: "New", relevance: 88, priority: 77, fit: "strong_fit", fit_label: label, similar: 0 },
  ...(note ? { repeatApply: { count: 2, windowDays: 30, latestTitle: "Other", latestAt: "2026-01-01", text: note } } : {}),
});

const asks = (type: string) => sent.filter(m => m.type === type);
const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
const shown = (s: string): boolean => page.texts.some(t => t.includes(s));

function popupScan(): Promise<{ relevance?: { source?: string; fitLabel?: string } }> {
  return new Promise(resolve => { listener!({ type: "scan" }, {}, r => resolve(r as never)); });
}

beforeAll(async () => {
  page.install();
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendMessage(msg: { type?: string; url?: string }) {
        sent.push(msg);
        if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
        if (msg.type === "jobRow") return new Promise(resolve => { rowWaiting.push({ url: msg.url!, reply: resolve }); });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content.ts?row-pending");
  await settle();
});

afterAll(() => { page.restore(); g.chrome = saved.chrome; });

describe("the panel does not wait on the job lookup", () => {
  test("it is drawn while the one jobRow is still pending", () => {
    expect(listener).toBeDefined();
    expect(asks("jobRow").length).toBe(1);
    expect(rowWaiting.length).toBe(1);
    expect(page.mounted.length).toBeGreaterThan(0);
    expect(shown("Questions")).toBe(true);
  });

  test("scans while it is pending send no second lookup, and the popup's scan does not wait for the row either", async () => {
    let answered = false;
    void popupScan().then(() => { answered = true; });
    await settle();
    expect(answered).toBe(true);
    expect(asks("jobRow").length).toBe(1);
  });

  test("the row that arrives updates the bar and the note in place, and starts no new lookup", async () => {
    expect(shown("MY-FIT")).toBe(false);
    rowWaiting.shift()!.reply(row("MY-FIT", "You applied to Acme twice lately."));
    await settle();
    expect(shown("MY-FIT (priority 77)")).toBe(true);
    expect(shown("You applied to Acme twice lately.")).toBe(true);
    expect(asks("jobRow").length).toBe(1);
    const reply = await popupScan();
    expect(reply.relevance?.source).toBe("vani");
    await settle(60);
    expect(asks("jobRow").length).toBe(1);
  });
});

describe("a row for a page that was left", () => {
  test("is dropped: nothing of it is drawn, and it starts no lookup", async () => {
    page.view.location.href = PAGE_B;
    const stale = popupScan();
    await settle();
    expect(asks("jobRow").length).toBe(2);
    page.view.location.href = PAGE_C;
    const current = popupScan();
    await settle();
    expect(asks("jobRow").length).toBe(3);
    const [forB, forC] = rowWaiting.splice(0);
    expect([forB!.url, forC!.url]).toEqual([PAGE_B, PAGE_C]);
    forB!.reply(row("LATE-B"));
    const lateScan = await stale;
    await settle();
    expect(shown("LATE-B")).toBe(false);
    expect(lateScan.relevance?.fitLabel ?? "").not.toContain("LATE-B");
    expect(asks("jobRow").length).toBe(3);
    forC!.reply(row("ROW-C"));
    await current;
    await settle();
    expect(shown("ROW-C (priority 77)")).toBe(true);
    expect(asks("jobRow").length).toBe(3);
  });
});

describe("a closed panel", () => {
  test("draws nothing when the row arrives", async () => {
    press(closeButton(page));
    page.view.location.href = PAGE_D;
    const scan = popupScan();
    await settle();
    expect(asks("jobRow").length).toBe(4);
    rowWaiting.shift()!.reply(row("ROW-D"));
    await scan;
    await settle();
    expect(shown("ROW-D")).toBe(false);
    expect(asks("jobRow").length).toBe(4);
  });
});

function relevanceFollowUp(): Promise<{ url?: string; relevance?: { source?: string; fitLabel?: string } }> {
  return new Promise(resolve => { listener!({ type: "getRelevance" }, {}, r => resolve(r as never)); });
}

describe("the popup's follow-up for the row (getRelevance)", () => {
  test("waits for the page's row, joins the lookup the scan started, and answers with the row's relevance", async () => {
    page.view.location.href = "https://jobs.example/4012/f";
    await popupScan(); // starts the lookup and returns at once
    await settle();
    const lookups = asks("jobRow").length;
    let reply: Awaited<ReturnType<typeof relevanceFollowUp>> | undefined;
    void relevanceFollowUp().then(r => { reply = r; });
    await settle();
    expect(reply).toBeUndefined();
    expect(asks("jobRow").length).toBe(lookups);
    rowWaiting.shift()!.reply(row("FOLLOW-FIT"));
    await settle();
    expect(reply?.relevance?.source).toBe("vani");
    expect(reply?.relevance?.fitLabel).toContain("FOLLOW-FIT");
    expect(reply?.url).toBe("https://jobs.example/4012/f");
    expect(asks("jobRow").length).toBe(lookups);
  });

  test("a page that moved on while it waited gets no relevance", async () => {
    page.view.location.href = "https://jobs.example/4012/g";
    const pending = relevanceFollowUp(); // starts the lookup itself
    await settle();
    page.view.location.href = "https://jobs.example/4012/h";
    rowWaiting.shift()!.reply(row("MOVED-FIT"));
    const reply = await pending;
    expect(reply.url).toBe("https://jobs.example/4012/g");
    expect(reply.relevance).toBeUndefined();
  });

  test("with the row held it answers at once and asks for nothing", async () => {
    page.view.location.href = "https://jobs.example/4012/i";
    void popupScan();
    await settle();
    rowWaiting.shift()!.reply(row("HELD-FIT"));
    await settle();
    const lookups = asks("jobRow").length;
    expect((await relevanceFollowUp()).relevance?.fitLabel).toContain("HELD-FIT");
    expect(asks("jobRow").length).toBe(lookups);
  });
});

describe("the worker", () => {
  test("not answering leaves the estimate and is asked again on a later scan, not on every one", async () => {
    // jobRow rejects from here on: the chrome.runtime.sendMessage of a stopped worker.
    const prior = (g.chrome as { runtime: { sendMessage: (m: { type?: string; url?: string }) => unknown } }).runtime.sendMessage;
    (g.chrome as { runtime: { sendMessage: unknown } }).runtime.sendMessage = (m: { type?: string; url?: string }) => {
      if (m.type === "jobRow") { sent.push(m); return Promise.reject(new Error("worker stopped")); }
      return prior(m);
    };
    page.view.location.href = "https://jobs.example/4012/e";
    const first = await popupScan();
    expect(first.relevance?.source).not.toBe("vani");
    const n = asks("jobRow").length;
    await popupScan();
    await popupScan();
    expect(asks("jobRow").length).toBe(n);
  });
});

describe("decoupled form-page row lookups", () => {
  test("standalone /apply page with 3+ form fields and no job description calls jobRow once, keeps relevance undefined, and renders repeat-apply and form-note card", async () => {
    const p = createFakePage("https://company.example/careers/4012/apply", ["Full name", "Email address", "Phone number"], null);
    const localSent: Array<{ type?: string; url?: string }> = [];
    const localWaiting: Array<{ url: string; reply: (v: unknown) => void }> = [];
    let localListener: Listener | undefined;
    const prevChrome = g.chrome;
    p.install();
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { localListener = cb; } },
        sendMessage(msg: { type?: string; url?: string }) {
          localSent.push(msg);
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          if (msg.type === "jobRow") return new Promise(resolve => { localWaiting.push({ url: msg.url!, reply: resolve }); });
          if (msg.type === "similar") return Promise.resolve({ error: "down" });
          return Promise.resolve({ ok: true });
        },
      },
    };
    try {
      await import("../src/content.ts?standalone-apply");
      await settle();
      expect(localSent.filter(m => m.type === "jobRow").length).toBe(1);
      expect(localWaiting.length).toBe(1);

      localWaiting.shift()!.reply({
        row: null,
        repeatApply: { count: 1, windowDays: 30, latestTitle: "Staff Engineer", latestAt: "2026-01-01", text: "You applied to Company recently." },
        formNote: "Application form: 3 required questions.",
      });
      await settle();

      const reply = await new Promise<{ relevance?: unknown; repeatApply?: { text: string }; formNote?: string }>(resolve => {
        localListener!({ type: "scan" }, {}, r => resolve(r as never));
      });
      expect(reply.relevance).toBeUndefined();
      expect(reply.repeatApply?.text).toBe("You applied to Company recently.");
      expect(reply.formNote).toBe("Application form: 3 required questions.");
      expect(p.texts.some(t => t.includes("You applied to Company recently."))).toBe(true);
      expect(p.texts.some(t => t.includes("Application form: 3 required questions."))).toBe(true);
      expect(localSent.filter(m => m.type === "jobRow").length).toBe(1);
    } finally {
      p.restore();
      g.chrome = prevChrome;
    }
  });

  test("cross-origin Greenhouse embed iframe with no job description calls jobRow and displays its repeat-apply warning", async () => {
    const embedUrl = "https://boards.greenhouse.io/embed/job_app?for=acme&token=4012";
    const p = createFakePage(embedUrl, ["First Name", "Last Name", "Email"], null);
    // Simulate a cross-origin iframe: window.top !== window and accessing window.parent.document throws.
    p.view.top = {};
    p.view.parent = {
      get document() {
        throw new DOMException("Blocked a frame with origin", "SecurityError");
      },
    };
    const localSent: Array<{ type?: string; url?: string }> = [];
    const localWaiting: Array<{ url: string; reply: (v: unknown) => void }> = [];
    let localListener: Listener | undefined;
    const prevChrome = g.chrome;
    p.install();
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { localListener = cb; } },
        sendMessage(msg: { type?: string; url?: string }) {
          localSent.push(msg);
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          if (msg.type === "jobRow") return new Promise(resolve => { localWaiting.push({ url: msg.url!, reply: resolve }); });
          if (msg.type === "similar") return Promise.resolve({ error: "down" });
          return Promise.resolve({ ok: true });
        },
      },
    };
    try {
      await import("../src/content.ts?greenhouse-embed");
      await settle();
      expect(localSent.filter(m => m.type === "jobRow")).toEqual([{ type: "jobRow", url: embedUrl }]);
      expect(localWaiting.length).toBe(1);

      localWaiting.shift()!.reply({
        row: null,
        repeatApply: { count: 2, windowDays: 60, latestTitle: "ML Engineer", latestAt: "2026-01-10", text: "You applied to 2 other roles at Acme." },
      });
      await settle();

      const reply = await new Promise<{ relevance?: unknown; repeatApply?: { text: string } }>(resolve => {
        localListener!({ type: "scan" }, {}, r => resolve(r as never));
      });
      expect(reply.relevance).toBeUndefined();
      expect(reply.repeatApply?.text).toBe("You applied to 2 other roles at Acme.");
      expect(p.texts.some(t => t.includes("You applied to 2 other roles at Acme."))).toBe(true);
    } finally {
      p.restore();
      g.chrome = prevChrome;
    }
  });

  test("general non-ATS page with fewer than 3 fields and no readable job description triggers zero jobRow requests", async () => {
    const p = createFakePage("https://blog.example/post/hello", ["Search"], null);
    const localSent: Array<{ type?: string; url?: string }> = [];
    let localListener: Listener | undefined;
    const prevChrome = g.chrome;
    p.install();
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { localListener = cb; } },
        sendMessage(msg: { type?: string; url?: string }) {
          localSent.push(msg);
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          if (msg.type === "similar") return Promise.resolve({ error: "down" });
          return Promise.resolve({ ok: true });
        },
      },
    };
    try {
      await import("../src/content.ts?non-ats-page");
      await settle();
      await new Promise(resolve => { localListener!({ type: "scan" }, {}, resolve); });
      await settle();
      expect(localSent.filter(m => m.type === "jobRow").length).toBe(0);
    } finally {
      p.restore();
      g.chrome = prevChrome;
    }
  });
});
