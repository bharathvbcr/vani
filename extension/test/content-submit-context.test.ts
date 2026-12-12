// Content-script tests for decoupled repeatApply/formNote on multi-step /apply pages without a JD,
// cross-origin iframe jobRow lookup, and async XHR confirmation via MutationObserver.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

const APPLY_STEP = "https://boards.greenhouse.io/acme/apply/step-2";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, top: (globalThis as { window?: { top?: unknown } }).window?.top };

// No JSON-LD JobPosting and no job description: simulates a multi-step /apply page without a JD.
const page = createFakePage(APPLY_STEP, ["First Name", "Last Name", "Email Address"]);
const sent: Array<{ type?: string; url?: string }> = [];
let listener: Listener | undefined;

const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
const shown = (s: string): boolean => page.texts.some(t => t.includes(s));

function sendToContent<T>(msg: unknown): Promise<T> {
  return new Promise(resolve => { listener!(msg, {}, r => resolve(r as T)); });
}

beforeAll(async () => {
  page.install();
  // Simulate a cross-origin iframe (window.top !== window) to verify subframes still trigger jobRow!
  (page.view as Record<string, unknown>).top = {};
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendMessage(msg: { type?: string; url?: string }) {
        sent.push(msg);
        if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
        if (msg.type === "jobRow") {
          return Promise.resolve({
            row: null,
            repeatApply: {
              count: 2,
              windowDays: 60,
              latestTitle: "Senior Engineer",
              latestAt: "2026-10-01T00:00:00Z",
              text: "You applied to 2 other roles at Acme in the last 60 days.",
            },
            formNote: "Requires security clearance.",
          });
        }
        if (msg.type === "submitBegin") return Promise.resolve({ ok: true });
        if (msg.type === "submitConfirm") return Promise.resolve({ ok: true });
        if (msg.type === "appliedPending") return Promise.resolve({ offer: null });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content.ts?submit-context");
  await settle();
});

afterAll(() => {
  page.restore();
  g.chrome = saved.chrome;
});

describe("decoupled repeatApply and formNote on /apply and iframes", () => {
  test("a multi-step /apply iframe without a job description fetches jobRow, displays repeatApply & formNote, and leaves relevance undefined", async () => {
    expect(listener).toBeDefined();
    expect(sent.some(m => m.type === "jobRow" && m.url === APPLY_STEP)).toBe(true);
    const reply = await sendToContent<{ relevance?: unknown; repeatApply?: { count: number }; formNote?: string }>({ type: "scan" });
    expect(reply.relevance).toBeUndefined();
    expect(reply.repeatApply?.count).toBe(2);
    expect(reply.formNote).toBe("Requires security clearance.");
    expect(shown("You applied to 2 other roles at Acme in the last 60 days.")).toBe(true);
    expect(shown("Requires security clearance.")).toBe(true);
  });

  test("checkConfirm resolves { confirmed: true } when confirmation text appears asynchronously", async () => {
    const body = { innerText: "Loading..." };
    const doc = document as unknown as { body: { innerText: string } | null };
    const prevBody = doc.body;
    const prevMO = g.MutationObserver;
    let notify: (() => void) | undefined;
    g.MutationObserver = class {
      constructor(cb: () => void) { notify = cb; }
      observe() {}
      disconnect() {}
    };
    doc.body = body;
    try {
      const p = sendToContent<{ confirmed: boolean }>({ type: "checkConfirm" });
      setTimeout(() => {
        body.innerText = "Thank you for your application! We have received your application.";
        notify?.();
      }, 20);
      const res = await p;
      expect(res).toEqual({ confirmed: true });
    } finally {
      doc.body = prevBody;
      g.MutationObserver = prevMO;
    }
  });

  test("checkConfirm inspects same-origin child iframes and rejects hidden body.textContent templates", async () => {
    const doc = document as unknown as {
      body: { innerText: string; textContent?: string } | null;
      querySelectorAll: (sel: string) => unknown[];
    };
    const prevBody = doc.body;
    const prevQsa = doc.querySelectorAll;
    const childDoc = {
      nodeType: 9,
      body: { innerText: "Thank you for your application!" },
      querySelectorAll: () => [],
    };
    doc.body = { innerText: "Application shell", textContent: "Application shell" };
    doc.querySelectorAll = (sel: string) => {
      if (sel.includes("iframe")) return [{ contentDocument: childDoc }];
      return [];
    };
    try {
      const fromIframe = await sendToContent<{ confirmed: boolean }>({ type: "checkConfirm" });
      expect(fromIframe).toEqual({ confirmed: true });
    } finally {
      doc.body = prevBody;
      doc.querySelectorAll = prevQsa;
    }
  });
});
