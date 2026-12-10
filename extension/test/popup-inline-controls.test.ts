import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { exportBank } from "../src/bank";
import { SENDER_POLICY, checkToBackground } from "../src/messages";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = ["chrome", "document", "window", "browser", "navigator", "confirm", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));

const settle = async (n = 25): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};

function makeAnswer(key: string, value = "val"): Answer {
  return {
    key,
    labels: [key],
    kind: "text",
    value: [value],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 2,
    updatedAt: "2026-05-01T00:00:00.000Z",
    review: false,
  };
}

let bootCounter = 0;

async function bootPopup(initialAnswers: Answer[]) {
  const bank: Bank = emptyBank();
  for (const a of initialAnswers) bank.answers[a.key] = a;

  const fakePage = createFakePage("https://jobs.example/role/1", [], null);
  const byId = new Map<string, Any>();
  const makeRealClassList = () => {
    const set = new Set<string>();
    return {
      add(...cls: string[]) { for (const c of cls) set.add(c); },
      remove(...cls: string[]) { for (const c of cls) set.delete(c); },
      toggle(c: string, force?: boolean) {
        const on = force === undefined ? !set.has(c) : force;
        if (on) set.add(c); else set.delete(c);
        return on;
      },
      contains(c: string) { return set.has(c); },
    };
  };
  const enhance = (node: Any) => {
    node.classList = makeRealClassList();
    return node;
  };
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = enhance(fakePage.doc.createElement("div"));
      e.value = "";
      e.checked = false;
      e.hidden = sel === "#import-confirm";
      byId.set(sel, e);
    }
    return e;
  };

  // Create real tab buttons so initTabs() wires them up
  const tabAnswers = fakePage.doc.createElement("button") as Any;
  tabAnswers.dataset.tab = "answers";
  const tabSettings = fakePage.doc.createElement("button") as Any;
  tabSettings.dataset.tab = "settings";

  const listeners: Record<string, Array<(ev: Any) => void>> = {};
  g.document = {
    ...fakePage.doc,
    querySelector: el,
    querySelectorAll: (sel: string) => (sel === ".tab-btn" ? [tabAnswers, tabSettings] : []),
    getElementById: el,
    body: el("body"),
    documentElement: el("html"),
    addEventListener() {},
  };
  g.window = {
    addEventListener(t: string, fn: (ev: Any) => void) { (listeners[t] ??= []).push(fn); },
    location: { href: "chrome-extension://x/popup.html" },
  };
  g.browser = undefined;
  g.HTMLSelectElement = class {};

  let confirmCalls = 0;
  g.confirm = () => { confirmCalls++; return true; };

  const sent: Array<Record<string, Any>> = [];
  g.chrome = {
    runtime: {
      sendMessage(m: Record<string, Any>) {
        sent.push(m);
        if (m.type === "getBank") {
          return Promise.resolve({ bank: structuredClone(bank), mode: "browser", note: null });
        }
        if (m.type === "deleteAnswer") {
          delete bank.answers[m.key];
          return Promise.resolve({ ok: true });
        }
        if (m.type === "restoreAnswer") {
          bank.answers[m.answer.key] = m.answer;
          return Promise.resolve({ ok: true });
        }
        if (m.type === "replaceBank") {
          const parsed = JSON.parse(m.json) as Bank;
          bank.answers = parsed.answers;
          return Promise.resolve({ ok: true, answers: Object.keys(parsed.answers).length, droppedSecret: 0 });
        }
        if (m.type === "contacts") return Promise.resolve({ error: "none", code: "unsupported", jarvis_owns_contacts: false });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: false });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "appliedPending" || m.type === "appliedSignal") return Promise.resolve({ offer: null });
        if (m.type === "resumeInfo" || m.type === "coverInfo") return Promise.resolve({ found: false });
        return Promise.resolve({ ok: true });
      },
    },
    tabs: {
      query: () => Promise.resolve([{ id: 1, url: "https://jobs.example/role/1" }]),
      sendMessage: () => Promise.resolve({
        fields: 0, matched: 0, host: "jobs.example", disabled: false,
        coverage: { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
        portal: { id: "general", name: "General", badge: "", isJobBoard: false },
      }),
    },
    storage: {
      local: { get: () => Promise.resolve({}), set: () => Promise.resolve() },
    },
  };

  await import(`../src/popup.ts?inline-test=${++bootCounter}`);
  await settle();

  const findButtons = (node: Any): Any[] => {
    const out: Any[] = [];
    if (node?.localName === "button") out.push(node);
    for (const c of node?.kids ?? []) out.push(...findButtons(c));
    return out;
  };

  return {
    el,
    bank,
    sent,
    tabAnswers,
    tabSettings,
    confirmCalls: () => confirmCalls,
    findButtons,
    pressEscape() {
      let prevented = false;
      for (const fn of listeners.keydown ?? []) {
        fn({ key: "Escape", preventDefault() { prevented = true; } });
      }
      return prevented;
    },
  };
}

afterEach(() => {
  for (const k of KEYS) {
    if (saved[k] === undefined) delete g[k];
    else g[k] = saved[k];
  }
});

describe("popup inline delete & undo toast", () => {
  test("Del toggles row to inline Confirm/Cancel with zero window.confirm() calls, and Undo restores the answer", async () => {
    const env = await bootPopup([makeAnswer("city", "Boston"), makeAnswer("state", "MA")]);
    const tbody = env.el("#answers");

    // Click Del on first row
    const delBtn = env.findButtons(tbody).find(b => b.textContent === "Del");
    expect(delBtn).toBeDefined();
    delBtn.onclick();
    expect(env.confirmCalls()).toBe(0);
    expect(env.sent.some(m => m.type === "deleteAnswer")).toBe(false);

    // Inline Confirm and Cancel appear in the row
    const rowButtons = env.findButtons(tbody);
    expect(rowButtons.some(b => b.textContent === "Confirm")).toBe(true);
    expect(rowButtons.some(b => b.textContent === "Cancel")).toBe(true);

    // Clicking Cancel restores Copy/Edit/Del
    rowButtons.find(b => b.textContent === "Cancel")!.onclick();
    expect(env.findButtons(tbody).some(b => b.textContent === "Confirm")).toBe(false);
    expect(env.sent.some(m => m.type === "deleteAnswer")).toBe(false);

    // Click Del again, then Confirm
    env.findButtons(tbody).find(b => b.textContent === "Del")!.onclick();
    await env.findButtons(tbody).find(b => b.textContent === "Confirm")!.onclick();
    await settle();

    expect(env.confirmCalls()).toBe(0);
    expect(env.sent.filter(m => m.type === "deleteAnswer").length).toBe(1);
    expect(Object.keys(env.bank.answers)).toEqual(["state"]);

    // Interactive Undo toast appears
    const toastEl = env.el("#toast");
    expect(toastEl.classList.contains("show")).toBe(true);
    expect(toastEl.classList.contains("toast-interactive")).toBe(true);
    const undoBtn = env.findButtons(toastEl).find(b => b.textContent === "Undo");
    expect(undoBtn).toBeDefined();

    // Clicking Undo restores the answer via restoreAnswer
    await undoBtn!.onclick();
    await settle();

    expect(env.sent.filter(m => m.type === "restoreAnswer").length).toBe(1);
    expect(env.bank.answers["city"]?.value).toEqual(["Boston"]);
    expect(env.el("#count").textContent).toBe("2 saved answers");
  });

  test("Escape and tab switch clear pending inline delete confirmation", async () => {
    const env = await bootPopup([makeAnswer("city", "Boston")]);
    const tbody = env.el("#answers");

    env.findButtons(tbody).find(b => b.textContent === "Del")!.onclick();
    expect(env.findButtons(tbody).some(b => b.textContent === "Confirm")).toBe(true);

    // Escape clears it
    expect(env.pressEscape()).toBe(true);
    expect(env.findButtons(tbody).some(b => b.textContent === "Confirm")).toBe(false);

    // Tab switch clears it
    env.findButtons(tbody).find(b => b.textContent === "Del")!.onclick();
    expect(env.findButtons(tbody).some(b => b.textContent === "Confirm")).toBe(true);
    env.tabSettings.onclick();
    expect(env.findButtons(tbody).some(b => b.textContent === "Confirm")).toBe(false);
  });
});

describe("popup inline import confirmation card", () => {
  test("valid JSON opens inline confirmation card with filename and counts before calling replaceBank", async () => {
    const env = await bootPopup([makeAnswer("city", "Boston")]);
    const incomingBank = emptyBank();
    incomingBank.answers["first name"] = makeAnswer("first name", "Ada");
    incomingBank.answers["last name"] = makeAnswer("last name", "Lovelace");
    const json = exportBank(incomingBank);

    const input = env.el("#import");
    input.files = [{ name: "backup.json", text: () => Promise.resolve(json) }];
    await input.onchange({ target: input });

    expect(env.confirmCalls()).toBe(0);
    expect(env.sent.some(m => m.type === "replaceBank")).toBe(false);
    expect(env.el("#import-confirm").hidden).toBe(false);
    expect(env.el("#import-confirm-file").textContent).toContain("backup.json");
    expect(env.el("#import-confirm-summary").textContent).toContain("1 current answer");
    expect(env.el("#import-confirm-summary").textContent).toContain("2 incoming answers");

    // Clicking Replace Bank commits replaceBank
    await env.el("#import-confirm-apply").onclick();
    await settle();

    expect(env.el("#import-confirm").hidden).toBe(true);
    expect(env.sent.filter(m => m.type === "replaceBank").length).toBe(1);
    expect(Object.keys(env.bank.answers).sort()).toEqual(["first name", "last name"]);
  });

  test("invalid JSON is refused client-side without opening confirmation card or calling replaceBank", async () => {
    const env = await bootPopup([makeAnswer("city", "Boston")]);
    const input = env.el("#import");
    input.files = [{ name: "broken.json", text: () => Promise.resolve("{not valid json") }];
    await input.onchange({ target: input });

    expect(env.el("#import-confirm").hidden).toBe(true);
    expect(env.sent.some(m => m.type === "replaceBank")).toBe(false);
    expect(env.el("#status").textContent).toContain("Import refused:");
  });

  test("Escape, Cancel, and tab switch clear pending inline import confirmation", async () => {
    const env = await bootPopup([makeAnswer("city", "Boston")]);
    const json = exportBank(emptyBank());
    const selectFile = async () => {
      const input = env.el("#import");
      input.files = [{ name: "empty.json", text: () => Promise.resolve(json) }];
      await input.onchange({ target: input });
    };

    await selectFile();
    expect(env.el("#import-confirm").hidden).toBe(false);
    expect(env.pressEscape()).toBe(true);
    expect(env.el("#import-confirm").hidden).toBe(true);

    await selectFile();
    expect(env.el("#import-confirm").hidden).toBe(false);
    env.el("#import-confirm-cancel").onclick();
    expect(env.el("#import-confirm").hidden).toBe(true);

    await selectFile();
    expect(env.el("#import-confirm").hidden).toBe(false);
    env.tabAnswers.onclick();
    expect(env.el("#import-confirm").hidden).toBe(true);
  });
});

describe("restoreAnswer message contract and popup.ts cleanliness", () => {
  test("restoreAnswer is popup-only and validates answer shape", () => {
    expect(SENDER_POLICY.restoreAnswer).toEqual(["popup", "extensionTab"]);
    expect("msg" in checkToBackground({ type: "restoreAnswer", answer: makeAnswer("city", "Boston") })).toBe(true);
    expect("error" in checkToBackground({ type: "restoreAnswer", answer: { key: "x" } })).toBe(true);
    expect("error" in checkToBackground({ type: "restoreAnswer", answer: { ...makeAnswer("city"), key: "__proto__" } })).toBe(true);
  });

  test("popup.ts contains zero confirm() calls", () => {
    const src = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");
    expect(src).not.toMatch(/\bconfirm\s*\(/);
  });
});
