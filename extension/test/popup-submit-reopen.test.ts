import { afterEach, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = [
  "chrome",
  "document",
  "window",
  "browser",
  "navigator",
  "HTMLSelectElement",
  "HTMLInputElement",
  "HTMLTextAreaElement",
  "HTMLButtonElement",
  "HTMLElement",
];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));

const settle = async (n = 25): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};

let boots = 0;

async function bootPopupInstance(opts: {
  onSubmitStatus: (m: { tabId?: number; wait?: boolean; attemptId?: string }) => Promise<unknown>;
  onSubmitPage?: (m: { tabId?: number }) => Promise<unknown>;
}) {
  const fakePage = createFakePage("https://boards.greenhouse.io/acme/jobs/123", [], null);
  const byId = new Map<string, Any>();
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = fakePage.doc.createElement("div");
      e.value = "";
      e.checked = false;
      e.disabled = false;
      e.hidden = sel === "#modal-edit" || sel === "#modal-add" || sel === "#applied";
      e.focus = () => {};
      e.isConnected = true;
      byId.set(sel, e);
    }
    return e;
  };

  const docObj: Any = {
    ...fakePage.doc,
    activeElement: null,
    querySelector: (sel: string) => el(sel),
    querySelectorAll: () => [],
    getElementById: (id: string) => el(`#${id}`),
    body: el("body"),
    documentElement: el("html"),
    addEventListener() {},
  };
  g.document = docObj;

  const winListeners: Record<string, Array<(e?: Any) => void>> = {};
  g.window = {
    addEventListener(t: string, fn: (e?: Any) => void) {
      (winListeners[t] ??= []).push(fn);
    },
    location: { href: "chrome-extension://x/popup.html" },
  };
  g.browser = undefined;

  const currentTab = { id: 7, url: "https://boards.greenhouse.io/acme/jobs/123" };
  const defaultScan = {
    fields: 1,
    matched: 1,
    host: "boards.greenhouse.io",
    disabled: false,
    coverage: {
      found: 1,
      known: 1,
      fillable: 1,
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
    },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };

  g.chrome = {
    runtime: {
      sendMessage(m: Any) {
        if (m.type === "getBank") return Promise.resolve({ bank: emptyBank(), mode: "mac-app" });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "appliedSignal") return Promise.resolve({ offer: null });
        if (m.type === "resumeInfo") return Promise.resolve({ found: false });
        if (m.type === "coverInfo") return Promise.resolve({ found: false });
        if (m.type === "jobRow") return Promise.resolve({ row: null });
        if (m.type === "submitStatus") return opts.onSubmitStatus(m);
        if (m.type === "submitPage" && opts.onSubmitPage) return opts.onSubmitPage(m);
        return Promise.resolve({ ok: true, answered: [], failed: [] });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      create: async ({ url }: { url: string }) => ({ id: 99, url }),
      query: async () => [currentTab],
      sendMessage: async (_id: number, m: Any) => {
        if (m.type === "scan") return defaultScan;
        return { ok: true };
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    g[name] = class {};
  }
  g.navigator = { clipboard: { writeText: async () => undefined } };

  await import(`../src/popup.ts?reopen-${++boots}`);
  await settle();

  return {
    el,
    close() {
      for (const fn of winListeners.pagehide ?? []) fn();
    },
  };
}

afterEach(() => {
  for (const k of KEYS) g[k] = saved[k];
});

describe("popup submit state across reopen", () => {
  test("closing and reopening popup while tab is in awaiting_navigation keeps Submit locked and displays final confirmation", async () => {
    let resolveWait!: (v: unknown) => void;
    let phase: "awaiting_navigation" | "idle" = "awaiting_navigation";
    const statusCalls: Array<{ wait?: boolean; attemptId?: string }> = [];

    const onSubmitStatus = (m: { tabId?: number; wait?: boolean; attemptId?: string }) => {
      statusCalls.push({ wait: m.wait, attemptId: m.attemptId });
      if (!m.wait) {
        return Promise.resolve(
          phase === "awaiting_navigation"
            ? { phase: "awaiting_navigation", attemptId: "att-slow-1", expiresAt: Date.now() + 50_000 }
            : { phase: "idle" },
        );
      }
      return new Promise(r => { resolveWait = r; });
    };

    // First popup instance opens during awaiting_navigation, then closes.
    const first = await bootPopupInstance({ onSubmitStatus });
    expect(first.el("#submit-page").disabled).toBe(true);
    expect(first.el("#submit-page").textContent).toBe("Submitting...");
    first.close();

    // Second popup instance reopens while redirect is still in flight.
    const second = await bootPopupInstance({ onSubmitStatus });
    expect(second.el("#submit-page").disabled).toBe(true);
    expect(second.el("#submit-page").textContent).toBe("Submitting...");
    expect(statusCalls.some(c => c.wait === true && c.attemptId === "att-slow-1")).toBe(true);

    // Redirect completes and coordinator resolves { sent: true }.
    phase = "idle";
    resolveWait({ sent: true });
    await settle();

    expect(second.el("#submit-page").textContent).toBe("Submit this page");
    expect(second.el("#status").textContent).toBe(
      "Submitted. A confirmation is on the page. This does not mark the job Applied.",
    );
    second.close();
  });

  test("reopening popup when tab is unconfirmed locks Submit and displays the unconfirmed detail", async () => {
    const popup = await bootPopupInstance({
      onSubmitStatus: async () => ({
        phase: "unconfirmed",
        attemptId: "att-unconf",
        detail: "The last submit was not confirmed, so it will not be clicked again.",
      }),
    });

    expect(popup.el("#submit-page").disabled).toBe(true);
    expect(popup.el("#submit-page").textContent).toBe("Submit this page");
    expect(popup.el("#status").textContent).toBe(
      "The last submit was not confirmed, so it will not be clicked again.",
    );
    popup.close();
  });
});
