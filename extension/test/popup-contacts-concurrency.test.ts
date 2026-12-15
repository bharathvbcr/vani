// Regression and timing tests for bounded-concurrency popup contact calls,
// overlapping getBank + loadContacts on startup, early noJarvis abort in saveBasics,
// and 0-contact refreshes on bank-only popup mutations.
import { afterEach, describe, expect, test } from "bun:test";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { CONTACT_BY_ID, NOT_RUN_NOTE } from "../src/contacts";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = [
  "chrome", "document", "window", "browser", "navigator", "confirm",
  "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement",
];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://jobs.example/4012/a";
const WRITES = ["#fill", "#save", "#basic-save", "#add-btn", "#modal-add-save", "#modal-edit-save", "#disabled", "#selfid", "#export", "#import-btn"];
const ALL_CONTACT_KEYS = Object.values(CONTACT_BY_ID);

function answer(key: string, val = "val"): Answer {
  return { key, labels: [key], kind: "text", value: [val], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
}

function bankOf(...keys: string[]): Bank {
  const b = emptyBank();
  for (const k of keys) b.answers[k] = answer(k);
  return b;
}

const delay = (ms: number): Promise<void> => new Promise(r => setTimeout(r, ms));
const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await delay(1); };
async function waitUntil(cond: () => boolean, timeoutMs = 2000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (!cond() && Date.now() < deadline) await delay(5);
}

interface ContactMsg {
  type: "contacts";
  op: "list" | "get" | "put" | "choose" | "import";
  key?: string;
  text?: string;
}

interface Env {
  el: (sel: string) => Any;
  sent: Array<{ type: string; op?: string; key?: string; text?: string; fields?: Array<{ label: string; value: string[] }> }>;
  contactMsgs: () => Array<{ type: string; op?: string; key?: string; text?: string }>;
}

let boots = 0;

interface BootOpts {
  onGetBank?: () => Promise<unknown>;
  onContacts?: (m: ContactMsg) => Promise<unknown>;
  found?: number;
}

async function boot(opts: BootOpts = {}): Promise<Env> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const registerTree = (node: Any): void => {
    if (node && typeof node === "object" && typeof node.id === "string" && node.id) {
      byId.set(`#${node.id}`, node);
    }
    if (Array.isArray(node?.kids)) {
      for (const k of node.kids) registerTree(k);
    }
  };
  const wrapAppend = (node: Any): Any => {
    const origAppend = node.append?.bind(node);
    if (origAppend) {
      node.append = (...items: Any[]) => {
        for (const it of items) registerTree(it);
        return origAppend(...items);
      };
    }
    return node;
  };
  const origCreate = fakePage.doc.createElement.bind(fakePage.doc);
  const createElement = (tag: string): Any => {
    const n = wrapAppend(origCreate(tag));
    n.value = "";
    n.checked = false;
    n.options = [];
    n.focus = () => {};
    return n;
  };
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = createElement("div");
      if (sel.startsWith("#")) e.id = sel.slice(1);
      byId.set(sel, e);
    }
    return e;
  };
  g.document = { ...fakePage.doc, createElement, querySelector: el, querySelectorAll: () => [], getElementById: el, body: el("body"), documentElement: el("html"), addEventListener() {} };
  g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  g.confirm = () => true;
  const sent: Env["sent"] = [];
  const found = opts.found ?? 2;
  const scanReply = {
    fields: found, matched: 0, host: "jobs.example", disabled: false,
    coverage: { found, known: 0, fillable: 0, unknown: found, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: found > 0 ? ["Q one", "Q two"] : [], unknownListed: found > 0 ? 2 : 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };
  g.chrome = {
    runtime: {
      sendMessage(m: Any) {
        sent.push(m);
        if (m.type === "getBank") return opts.onGetBank ? opts.onGetBank() : Promise.resolve({ bank: bankOf("work authorization", "salary"), mode: "mac-app" });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return opts.onContacts ? opts.onContacts(m) : Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        if (m.type === "capture") return Promise.resolve({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 });
        if (m.type === "fillRun") return Promise.resolve({ answered: [{ frameId: 0, reply: { outcomes: [] } }], failed: [] });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: () => Promise.resolve([{ id: 5, url: PAGE }]),
      sendMessage(_id: number, m: { type: string }) {
        if (m.type === "scan") return Promise.resolve(scanReply);
        if (m.type === "capture") return Promise.resolve({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 });
        return Promise.resolve({ ok: true });
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = class {};
  g.navigator = { clipboard: { writeText: async () => undefined } };
  await import(`../src/popup.ts?conc-${++boots}`);
  return {
    el,
    sent,
    contactMsgs: () => sent.filter(m => m.type === "contacts"),
  };
}

afterEach(() => { for (const k of KEYS) g[k] = saved[k]; });

describe("popup startup overlaps getBank and loadContacts and fetches contacts with bounded concurrency", () => {
  test("starts getBank and contacts.list before either resolves and keeps BANK_CONTROLS locked until both finish", async () => {
    let resolveBank: (v: unknown) => void = () => {};
    let resolveList: (v: unknown) => void = () => {};
    const e = await boot({
      onGetBank: () => new Promise(r => { resolveBank = r; }),
      onContacts: m => {
        if (m.op === "list") return new Promise(r => { resolveList = r; });
        return Promise.resolve({ text: `val-${m.key}` });
      },
    });
    await settle(15);

    // Both getBank and contacts.list are in flight simultaneously before either resolves.
    expect(e.sent.some(m => m.type === "getBank")).toBe(true);
    expect(e.sent.some(m => m.type === "contacts" && m.op === "list")).toBe(true);
    for (const sel of WRITES) expect(e.el(sel).disabled).toBe(true);

    // Resolving contacts.list alone does not unlock controls while getBank is pending.
    resolveList({ keys: ["email"] });
    await settle(15);
    for (const sel of WRITES) expect(e.el(sel).disabled).toBe(true);

    // Resolving getBank unlocks controls and paints both bank and contact overlay.
    resolveBank({ bank: bankOf("work authorization"), mode: "mac-app" });
    await settle(15);
    for (const sel of WRITES) expect(e.el(sel).disabled).toBe(false);
    expect(e.el("#basic-email").value).toBe("val-email");
  });

  test("loadContacts fans out 9 contacts.get calls with concurrency 4 (fails if sequential) and beats serial wall-clock time", async () => {
    const CALL_MS = 25;
    let inFlight = 0;
    let maxInFlight = 0;
    const t0 = Date.now();
    const e = await boot({
      onContacts: async m => {
        if (m.op === "list") {
          await delay(CALL_MS);
          return { keys: ALL_CONTACT_KEYS };
        }
        if (m.op === "get") {
          inFlight++;
          if (inFlight > maxInFlight) maxInFlight = inFlight;
          await delay(CALL_MS);
          inFlight--;
          return { text: `synthetic-${m.key}` };
        }
        return {};
      },
    });
    await waitUntil(() => e.el("#add-btn").disabled === false);
    const elapsed = Date.now() - t0;

    // Must dispatch up to 4 concurrently (regression check: fails if reverted to serial 1-at-a-time).
    expect(maxInFlight).toBe(4);
    expect(e.contactMsgs().filter(m => m.op === "get").length).toBe(9);
    // Serial 1 list + 9 gets = 10 * 25ms = 250ms; 1 list + 3 waves of 4 = ~100ms.
    expect(elapsed).toBeLessThan(210);
    // All 9 contact inputs populated.
    for (const [id, key] of Object.entries(CONTACT_BY_ID)) {
      expect(e.el(`#basic-${id}`).value).toBe(`synthetic-${key}`);
    }
  });

  test("loadContacts stops on key failure, leaves contactOverlay unchanged, and reports missing executable note", async () => {
    let failGets = false;
    let getsAfterFail = 0;
    const e = await boot({
      onContacts: async m => {
        if (m.op === "list") return { keys: ALL_CONTACT_KEYS };
        if (m.op === "get") {
          if (failGets) {
            getsAfterFail++;
            await delay(10);
            if (m.key === "given_name") return { error: "bank executable is missing" };
            return { text: `new-${m.key}` };
          }
          return { text: `initial-${m.key}` };
        }
        return {};
      },
    });
    await settle(20);
    expect(e.el("#basic-email").value).toBe("initial-email");

    // Trigger rescan where the first get fails: should stop before fetching all 9 keys and keep initial overlay.
    failGets = true;
    e.el("#basic-status").textContent = "";
    e.el("#btn-rescan").onclick();
    await settle(40);

    expect(getsAfterFail).toBeLessThan(ALL_CONTACT_KEYS.length);
    expect(e.el("#basic-email").value).toBe("initial-email");
    expect(e.el("#basic-status").textContent).toBe(`${NOT_RUN_NOTE}: bank executable is missing`);
  });

  test("a superseded refresh does not paint stale contacts over a newer refresh", async () => {
    let listCount = 0;
    let releaseFirstGet: (v: unknown) => void = () => {};
    const e = await boot({
      onContacts: m => {
        if (m.op === "list") {
          listCount++;
          return Promise.resolve({ keys: ["email"] });
        }
        if (m.op === "get") {
          if (listCount === 1) return new Promise(r => { releaseFirstGet = r; });
          return Promise.resolve({ text: "fresh@example.test" });
        }
        return Promise.resolve({});
      },
    });
    await settle(15);
    // Start a newer refresh while the first refresh's contacts.get is still pending.
    e.el("#btn-rescan").onclick();
    await settle(20);
    expect(e.el("#basic-email").value).toBe("fresh@example.test");

    // Now the older refresh's contacts.get settles late: it must not overwrite the newer value.
    releaseFirstGet({ text: "stale@example.test" });
    await settle(20);
    expect(e.el("#basic-email").value).toBe("fresh@example.test");
  });
});

describe("saveBasics bounded concurrency, early noJarvis abort, and skipped post-save reload", () => {
  test("dispatches up to 4 contacts.put calls concurrently and skips loadContacts on post-save refresh when all succeed", async () => {
    const CALL_MS = 25;
    let inFlight = 0;
    let maxInFlight = 0;
    const e = await boot({
      onContacts: async m => {
        if (m.op === "list") return { keys: [] };
        if (m.op === "put") {
          inFlight++;
          if (inFlight > maxInFlight) maxInFlight = inFlight;
          await delay(CALL_MS);
          inFlight--;
          return { stored: true, status: "ok" };
        }
        return {};
      },
    });
    await settle(20);

    const contactsBeforeSave = e.contactMsgs().length;
    const banksBeforeSave = e.sent.filter(m => m.type === "getBank").length;
    const edits: Array<[string, string]> = [
      ["first", "Ada"],
      ["last", "Lovelace"],
      ["email", "ada@example.test"],
      ["phone", "555-0100"],
      ["city", "London"],
      ["country", "UK"],
    ];
    for (const [id, val] of edits) e.el(`#basic-${id}`).value = val;

    const t0 = Date.now();
    e.el("#basic-save").onclick();
    await waitUntil(() => e.sent.filter(m => m.type === "getBank").length > banksBeforeSave && e.el("#basic-save").disabled === false);
    await settle(10);
    const elapsed = Date.now() - t0;

    // Must dispatch up to 4 puts concurrently (fails if sequential).
    expect(maxInFlight).toBe(4);
    // 6 puts at 25ms: serial = 150ms, 2 waves of 4 = ~50ms.
    expect(elapsed).toBeLessThan(125);

    const duringSave = e.contactMsgs().slice(contactsBeforeSave);
    expect(duringSave.filter(m => m.op === "put").length).toBe(6);
    // All 6 puts updated contactOverlay locally -> 0 list/get calls in post-save refresh.
    expect(duringSave.filter(m => m.op === "list" || m.op === "get").length).toBe(0);
    for (const [id, val] of edits) {
      expect(e.el(`#basic-${id}`).value).toBe(val);
    }
  });

  test("aborts remaining contacts.put calls immediately on noJarvisHere(raw) and saves all edited contacts to the bank", async () => {
    const noJarvisReply = { status: "not_run", code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: false };
    const e = await boot({
      onContacts: async m => {
        if (m.op === "list") return noJarvisReply;
        if (m.op === "put") {
          await delay(10);
          return noJarvisReply;
        }
        return noJarvisReply;
      },
    });
    await settle(20);

    const contactsBeforeSave = e.contactMsgs().length;
    const banksBeforeSave = e.sent.filter(m => m.type === "getBank").length;
    const edits: Array<[string, string]> = [
      ["first", "Ada"],
      ["last", "Lovelace"],
      ["email", "ada@example.test"],
      ["phone", "555-0100"],
      ["city", "London"],
      ["country", "UK"],
    ];
    for (const [id, val] of edits) e.el(`#basic-${id}`).value = val;

    e.el("#basic-save").onclick();
    await waitUntil(() => e.sent.filter(m => m.type === "getBank").length > banksBeforeSave && e.el("#basic-save").disabled === false);
    await settle(10);

    const duringSave = e.contactMsgs().slice(contactsBeforeSave);
    const putsSent = duringSave.filter(m => m.op === "put").length;
    // First wave has at most 4 in flight; remaining puts (5 and 6) must be aborted.
    expect(putsSent).toBeGreaterThanOrEqual(1);
    expect(putsSent).toBeLessThanOrEqual(4);
    // Post-save refresh must not issue a redundant contacts.list when noJarvis is true.
    expect(duringSave.filter(m => m.op === "list").length).toBe(0);

    // All 6 contact fields fell back to capture in the answer bank without a Jarvis failure note.
    const captures = e.sent.filter(m => m.type === "capture");
    expect(captures.length).toBe(1);
    expect(captures[0]!.fields?.length).toBe(6);
    expect(String(e.el("#basic-status").textContent)).not.toContain("Jarvis could not be reached");
  });
});

describe("bank-only popup mutations make 0 contacts calls during refresh()", () => {
  test("deleteAnswer, editAnswer, add, fill, save, selfid, and disabled reuse loaded contactOverlay", async () => {
    const e = await boot({
      onGetBank: () => Promise.resolve({ bank: bankOf("work authorization", "salary"), mode: "mac-app" }),
      onContacts: async m => {
        if (m.op === "list") return { keys: ["email"] };
        if (m.op === "get") return { text: "ada@example.test" };
        return {};
      },
    });
    await settle(20);
    expect(e.el("#basic-email").value).toBe("ada@example.test");

    const contactsBefore = e.contactMsgs().length;
    const getBankBefore = e.sent.filter(m => m.type === "getBank").length;

    // 1. deleteAnswer (find Del button in rendered #answers table)
    const rows = e.el("#answers").kids as Any[];
    expect(rows.length).toBeGreaterThan(0);
    const actCell = rows[0].kids[3];
    const actionsWrap = actCell.kids[0];
    expect(actionsWrap.className).toBe("answer-actions");
    const editBtn = actionsWrap.kids[1];
    const delBtn = actionsWrap.kids[2];
    // Del asks through the in-popup confirmation dialog (#207/#47), not window.confirm: answer it.
    const deleting = delBtn.onclick();
    await settle(5);
    e.el("#modal-confirm-ok").onclick();
    await deleting;
    await settle(15);

    // 2. editAnswer
    editBtn.onclick();
    e.el("#edit-value").value = "Updated value";
    await e.el("#modal-edit-save").onclick();
    await settle(15);

    // 3. add
    e.el("#add-label").value = "Portfolio";
    e.el("#add-value").value = "https://example.test";
    await e.el("#modal-add-save").onclick();
    await settle(15);

    // 4. fill
    await e.el("#fill").onclick();
    await settle(15);

    // 5. save
    await e.el("#save").onclick();
    await settle(15);

    // 6. selfid
    e.el("#selfid").checked = true;
    await e.el("#selfid").onchange();
    await settle(15);

    // 7. disabled
    e.el("#disabled").checked = true;
    await e.el("#disabled").onchange();
    await settle(15);

    // All 7 actions triggered refresh() (7 getBank calls) with 0 contacts calls!
    expect(e.sent.filter(m => m.type === "getBank").length - getBankBefore).toBe(7);
    expect(e.contactMsgs().length - contactsBefore).toBe(0);
    // Loaded contact overlay is preserved across all 7 bank-only refreshes.
    expect(e.el("#basic-email").value).toBe("ada@example.test");
  });
});

describe("export with contacts", () => {
  test("fetches the contacts side by side, bounded at 4, and keeps every reply", async () => {
    let exporting = false;
    let inFlight = 0;
    let maxInFlight = 0;
    const e = await boot({
      onContacts: async m => {
        if (m.op === "list") return { keys: ALL_CONTACT_KEYS };
        if (m.op === "get") {
          if (!exporting) return { text: `synthetic-${m.key}` };
          inFlight++;
          if (inFlight > maxInFlight) maxInFlight = inFlight;
          await delay(15);
          inFlight--;
          return { text: `synthetic-${m.key}` };
        }
        return {};
      },
    });
    await waitUntil(() => e.el("#export").disabled === false);
    const before = e.contactMsgs().length;
    exporting = true;
    e.el("#export-include-contacts").checked = true;
    // The download step needs a real document; the contacts are fetched before it.
    await Promise.resolve(e.el("#export").onclick()).catch(() => undefined);
    const gets = e.contactMsgs().slice(before).filter(m => m.op === "get");
    expect(gets.map(m => m.key).sort()).toEqual(Object.keys((await import("../src/contacts")).ANSWER_KEY_BY_JARVIS).sort());
    expect(maxInFlight).toBe(4);
  });
});
