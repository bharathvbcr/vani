// In-popup confirmation modal (#modal-confirm) for answer deletion and bank import:
// zero window.confirm() calls, pre-validation with parseBank(), keyboard accessibility
// (role=alertdialog, aria-modal, initial focus on Cancel, Escape dismissal, focus return).
import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { MAX_BANK_BYTES, exportBank } from "../src/bank";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = [
  "chrome", "document", "window", "browser", "navigator", "confirm",
  "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement",
];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://jobs.example/4012/a";

const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
const ts = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");

function makeAnswer(key: string, value = "Sample", sensitivity: Answer["sensitivity"] = "standard"): Answer {
  return {
    key,
    labels: [key],
    kind: "text",
    value: [value],
    sensitivity,
    signatures: [],
    uses: 1,
    fills: 1,
    updatedAt: "2026-05-01T00:00:00Z",
    review: false,
  };
}

function bankWith(entries: Answer[]): Bank {
  const b = emptyBank();
  for (const a of entries) b.answers[a.key] = a;
  return b;
}

const settle = async (n = 25): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};

let boots = 0;

interface Env {
  el: (sel: string) => Any;
  sent: Array<Record<string, unknown>>;
  focused: () => Any;
  dispatchKey: (key: string, opts?: { shiftKey?: boolean }) => { defaultPrevented: boolean };
  confirmCalls: () => number;
}

async function bootPopup(initialBank: Bank): Promise<Env> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  let activeEl: Any = null;
  const openDialogs = new Set<Any>();

  const enhance = (node: Any): Any => {
    node.focus = () => { activeEl = node; };
    node.isConnected = true;
    return node;
  };

  const origCreate = fakePage.doc.createElement.bind(fakePage.doc);
  const docCreate = (tag: string): Any => enhance(origCreate(tag));

  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = docCreate("div");
      e.value = "";
      e.checked = false;
      if (sel === "#modal-confirm" || sel === "#modal-edit" || sel === "#modal-add") {
        // A native <dialog>: showModal()/close() toggle open, and the browser fires "cancel" on Escape.
        e.hidden = true;
        e.open = false;
        const dl = new Map<string, Set<(ev: Any) => void>>();
        e.addEventListener = (type: string, fn: (ev: Any) => void) => {
          let set = dl.get(type);
          if (!set) { set = new Set(); dl.set(type, set); }
          set.add(fn);
        };
        e.removeEventListener = (type: string, fn: (ev: Any) => void) => { dl.get(type)?.delete(fn); };
        e.dispatchLocal = (type: string, ev: Any) => { for (const fn of [...(dl.get(type) ?? [])]) fn(ev); };
        e.showModal = () => { e.open = true; e.hidden = false; };
        e.close = () => { e.open = false; e.hidden = true; };
        openDialogs.add(e);
      }
      byId.set(sel, e);
    }
    return e;
  };

  g.document = {
    ...fakePage.doc,
    createElement: docCreate,
    querySelector: el,
    querySelectorAll: () => [],
    getElementById: el,
    body: el("body"),
    documentElement: el("html"),
    get activeElement() { return activeEl; },
    addEventListener() {},
  };

  const winListeners = new Map<string, Set<(e: Any) => void>>();
  g.window = {
    addEventListener(type: string, fn: (e: Any) => void) {
      let set = winListeners.get(type);
      if (!set) { set = new Set(); winListeners.set(type, set); }
      set.add(fn);
    },
    removeEventListener(type: string, fn: (e: Any) => void) {
      winListeners.get(type)?.delete(fn);
    },
    location: { href: "chrome-extension://x/popup.html" },
  };
  g.browser = undefined;

  let confirmCount = 0;
  g.confirm = () => { confirmCount++; throw new Error("window.confirm must never be called"); };

  const sent: Array<Record<string, unknown>> = [];
  const scanReply = {
    fields: 0, matched: 0, host: "jobs.example", disabled: false,
    coverage: {
      found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0,
      capped: false, unread: 0, unknownLabels: [], unknownListed: 0,
      questions: [], manualLabels: [], manualQuestions: [], held: [],
    },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };

  g.chrome = {
    runtime: {
      sendMessage(m: Record<string, unknown>) {
        sent.push(m);
        if (m.type === "getBank") return Promise.resolve({ bank: initialBank, mode: "local", note: "" });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        if (m.type === "replaceBank") return Promise.resolve({ ok: true, answers: 1, droppedSecret: 0 });
        if (m.type === "deleteAnswer") return Promise.resolve({ ok: true });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: () => Promise.resolve([{ id: 5, url: PAGE }]),
      sendMessage: () => Promise.resolve(scanReply),
    },
    storage: {
      local: { get: () => Promise.resolve({}), set: () => Promise.resolve() },
    },
  };

  const FakeNode = el("__ctor").constructor;
  g.HTMLElement = FakeNode;
  g.HTMLSelectElement = FakeNode;
  g.HTMLInputElement = FakeNode;
  g.HTMLTextAreaElement = FakeNode;
  g.HTMLButtonElement = FakeNode;

  await import(`../src/popup.ts?confirm=${++boots}`);
  await settle();

  return {
    el,
    sent,
    focused: () => activeEl,
    confirmCalls: () => confirmCount,
    dispatchKey(key: string, opts?: { shiftKey?: boolean }) {
      const ev = {
        key,
        code: key,
        altKey: false,
        shiftKey: !!opts?.shiftKey,
        defaultPrevented: false,
        preventDefault() { this.defaultPrevented = true; },
        stopPropagation() {},
      };
      for (const fn of [...(winListeners.get("keydown") ?? [])]) fn(ev);
      if (key === "Escape") {
        for (const d of openDialogs) if (d.open) d.dispatchLocal("cancel", ev);
      }
      return ev;
    },
  };
}

afterEach(() => {
  for (const k of KEYS) {
    if (saved[k] === undefined) delete g[k];
    else g[k] = saved[k];
  }
});

describe("in-popup confirmation modal (#modal-confirm)", () => {
  test("popup.html defines #modal-confirm with alertdialog semantics and popup.ts has zero confirm() calls", () => {
    expect(html).toContain('id="modal-confirm"');
    expect(html).toContain('role="alertdialog"');
    expect(html).toContain('aria-modal="true"');
    expect(html).toContain('aria-labelledby="modal-confirm-title"');
    expect(html).toContain('aria-describedby="modal-confirm-body"');
    expect(html).toContain('id="modal-confirm-cancel"');
    expect(html).toContain('id="modal-confirm-ok"');
    expect(ts).not.toMatch(/\bconfirm\s*\(/);
  });

  test("deleting an answer opens #modal-confirm with the key (never value), focuses Cancel, and supports Escape + Confirm", async () => {
    const env = await bootPopup(bankWith([
      makeAnswer("preferred pronoun", "SUPER-SECRET-SELF-ID", "self_id"),
    ]));
    const tbody = env.el("#answers");
    const row = tbody.kids[0];
    expect(row).toBeDefined();
    const actionsTd = row.kids[3];
    const delBtn = actionsTd.kids[2];
    expect(delBtn.textContent).toBe("Del");

    // Clicking Del opens #modal-confirm without calling window.confirm().
    const deletePromise = delBtn.onclick();
    await settle(5);
    expect(env.confirmCalls()).toBe(0);
    expect(env.el("#modal-confirm").hidden).toBe(false);
    expect(env.el("#modal-confirm-ok").textContent).toBe("Forget Answer");
    expect(env.el("#modal-confirm-ok").className).toBe("danger");
    expect(env.el("#modal-confirm-body").textContent).toContain("preferred pronoun");
    expect(env.el("#modal-confirm-body").textContent).not.toContain("SUPER-SECRET-SELF-ID");
    expect(env.focused()).toBe(env.el("#modal-confirm-cancel"));

    // Pressing Escape cancels without deleting and returns focus to Del.
    const ev = env.dispatchKey("Escape");
    expect(ev.defaultPrevented).toBe(true);
    await deletePromise;
    expect(env.el("#modal-confirm").hidden).toBe(true);
    expect(env.focused()).toBe(delBtn);
    expect(env.sent.some(m => m.type === "deleteAnswer")).toBe(false);

    // Re-open and confirm deletion.
    const confirmPromise = delBtn.onclick();
    await settle(5);
    expect(env.el("#modal-confirm").hidden).toBe(false);
    env.el("#modal-confirm-ok").onclick();
    await confirmPromise;
    expect(env.el("#modal-confirm").hidden).toBe(true);
    expect(env.sent.some(m => m.type === "deleteAnswer" && m.key === "preferred pronoun")).toBe(true);
  });

  test("importing a malformed or oversized file shows an error immediately without opening #modal-confirm", async () => {
    const env = await bootPopup(bankWith([makeAnswer("first name", "Sample")]));
    const importInput = env.el("#import");

    // Malformed JSON
    await importInput.onchange({
      target: {
        files: [{ name: "bad.json", size: 12, text: async () => "{not-json" }],
        value: "C:\\fakepath\\bad.json",
      },
    });
    expect(env.el("#modal-confirm").hidden).toBe(true);
    expect(env.el("#status").textContent).toContain("Import refused:");
    expect(env.sent.some(m => m.type === "replaceBank")).toBe(false);

    // Oversized file (refused before reading body)
    let readCalled = false;
    await importInput.onchange({
      target: {
        files: [{ name: "huge.json", size: MAX_BANK_BYTES + 1, text: async () => { readCalled = true; return "{}"; } }],
        value: "C:\\fakepath\\huge.json",
      },
    });
    expect(readCalled).toBe(false);
    expect(env.el("#modal-confirm").hidden).toBe(true);
    expect(env.el("#status").textContent).toContain("Import refused:");
    expect(env.sent.some(m => m.type === "replaceBank")).toBe(false);
  });

  test("importing a valid file pre-validates counts, opens #modal-confirm, cancels cleanly, and commits on confirm", async () => {
    const env = await bootPopup(bankWith([
      makeAnswer("first name", "Sample"),
      makeAnswer("last name", "Example"),
    ]));
    const importInput = env.el("#import");
    const incomingJson = exportBank(bankWith([
      makeAnswer("city", "London"),
      makeAnswer("passport number", "X9999999"),
    ]));

    // Open modal on valid file
    const firstAttempt = importInput.onchange({
      target: {
        files: [{ name: "backup.json", size: incomingJson.length, text: async () => incomingJson }],
        value: "C:\\fakepath\\backup.json",
      },
    });
    await settle(5);
    expect(env.confirmCalls()).toBe(0);
    expect(env.el("#modal-confirm").hidden).toBe(false);
    expect(env.focused()).toBe(env.el("#modal-confirm-cancel"));
    const bodyText = env.el("#modal-confirm-body").textContent;
    expect(bodyText).toContain("backup.json");
    expect(bodyText).toContain("1 answer");
    expect(bodyText).toContain("2 current answers");
    expect(bodyText).toContain("1 secret-looking entry will be dropped");
    expect(bodyText).not.toContain("X9999999");

    // Cancel returns focus to #import-btn and does not call replaceBank
    env.el("#modal-confirm-cancel").onclick();
    await firstAttempt;
    expect(env.el("#modal-confirm").hidden).toBe(true);
    expect(env.focused()).toBe(env.el("#import-btn"));
    expect(env.sent.some(m => m.type === "replaceBank")).toBe(false);

    // Confirm calls replaceBank
    const secondAttempt = importInput.onchange({
      target: {
        files: [{ name: "backup.json", size: incomingJson.length, text: async () => incomingJson }],
        value: "C:\\fakepath\\backup.json",
      },
    });
    await settle(5);
    env.el("#modal-confirm-ok").onclick();
    await secondAttempt;
    expect(env.el("#modal-confirm").hidden).toBe(true);
    expect(env.sent.some(m => m.type === "replaceBank")).toBe(true);
  });
});
