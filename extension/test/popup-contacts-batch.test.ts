// Popup contact batching and regression tests:
// - Popup startup issues 1 contacts.getAll in parallel with getBank instead of 1 list + 9 get calls.
// - saveBasics issues 1 contacts.putMany instead of M sequential puts and skips redundant contact reloads.
// - Failed keys from putMany flow through contactFallback into the answer bank with the expected status note.
// - Bank-only actions (deleteAnswer, editAnswer, add, fill, save, setSettings) issue 0 contacts calls during refresh.
// - Older hosts replying E_BAD_REQUEST / unknown op fall back cleanly to list+get and put.
// - Bank executable missing during getAll leaves contactOverlay null and displays the missing-bank note.
import { afterEach, describe, expect, test } from "bun:test";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { CONTACT_BY_ID, NOT_RUN_NOTE } from "../src/contacts";
import { checkToBackground } from "../src/messages";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = ["chrome", "document", "window", "browser", "navigator", "confirm", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://jobs.example/4012/a";

const ALL_KEYS = Object.values(CONTACT_BY_ID);
const ALL_VALUES: Record<string, string> = {
  given_name: "Ada",
  family_name: "Lovelace",
  email: "ada@example.test",
  phone: "555-0100",
  city: "London",
  country: "United Kingdom",
  linkedin: "https://linkedin.example/ada",
  github: "https://github.example/ada",
  website: "https://ada.example",
};

function answer(key: string, value = "x"): Answer {
  return { key, labels: [key], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
}

function makeBank(): Bank {
  const b = emptyBank();
  b.answers["visa sponsorship"] = answer("visa sponsorship", "No");
  return b;
}

const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
let boots = 0;

interface SentMsg { type: string; op?: string; key?: string; items?: Array<{ key: string; text: string }>; fields?: Array<{ label: string; value: string[] }> }

interface Rig {
  el: (sel: string) => Any;
  sent: SentMsg[];
  contactsSent: () => SentMsg[];
}

async function boot(opts: {
  onContacts?: (m: SentMsg) => unknown | Promise<unknown>;
  onGetBank?: () => unknown | Promise<unknown>;
} = {}): Promise<Rig> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) { e = fakePage.doc.createElement("div"); e.value = ""; e.checked = false; byId.set(sel, e); }
    return e;
  };
  const registerTree = (node: Any): void => {
    if (node?.id) byId.set(`#${node.id}`, node);
    for (const k of node?.kids ?? []) registerTree(k);
  };
  const origAppend = fakePage.doc.createElement("div").append;
  const wrapCreate = (tag: string): Any => {
    const node = fakePage.doc.createElement(tag);
    node.value = "";
    node.checked = false;
    const orig = node.append.bind(node);
    node.append = (...args: Any[]) => {
      orig(...args);
      for (const a of args) registerTree(a);
    };
    return node;
  };
  void origAppend;
  g.document = { ...fakePage.doc, createElement: wrapCreate, querySelector: el, querySelectorAll: () => [], getElementById: (id: string) => el(`#${id}`), body: el("body"), documentElement: el("html"), addEventListener() {} };
  g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  g.confirm = () => true;
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = class {};
  g.navigator = { clipboard: { writeText: async () => undefined } };

  const sent: SentMsg[] = [];
  const scanReply = {
    fields: 1, matched: 0, host: "jobs.example", disabled: false,
    coverage: { found: 1, known: 0, fillable: 0, unknown: 1, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: ["Q"], unknownListed: 1, questions: [], manualLabels: [], manualQuestions: [], held: [] },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };
  g.chrome = {
    runtime: {
      sendMessage(m: SentMsg) {
        sent.push(m);
        if (m.type === "getBank") return Promise.resolve(opts.onGetBank ? opts.onGetBank() : { bank: makeBank(), mode: "mac-app" });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return Promise.resolve(opts.onContacts ? opts.onContacts(m) : { keys: ALL_KEYS, values: ALL_VALUES });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        if (m.type === "capture") return Promise.resolve({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 });
        if (m.type === "fillRun") return Promise.resolve({ answered: [{ frameId: 0, reply: { outcomes: [{ filled: true, review: false }] } }], failed: [] });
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

  await import(`../src/popup.ts?batch-${++boots}`);
  await settle();
  return { el, sent, contactsSent: () => sent.filter(m => m.type === "contacts") };
}

afterEach(() => { for (const k of KEYS) g[k] = saved[k]; });

describe("popup contacts batching", () => {
  test("popup startup with 9 stored keys issues 1 getAll in parallel with getBank (never list+get loop)", async () => {
    let resolveBank!: (v: unknown) => void;
    const bankPromise = new Promise(r => { resolveBank = r; });
    const contactsOpsBeforeBankResolved: string[] = [];

    const rig = await boot({
      onGetBank: () => bankPromise,
      onContacts: m => {
        contactsOpsBeforeBankResolved.push(String(m.op));
        return { keys: ALL_KEYS, values: ALL_VALUES };
      },
    });
    // contacts.getAll must have already started while getBank is still pending (parallel startup).
    expect(contactsOpsBeforeBankResolved).toEqual(["getAll"]);

    resolveBank({ bank: makeBank(), mode: "mac-app" });
    await settle();

    const ops = rig.contactsSent().map(m => m.op);
    expect(ops).toEqual(["getAll"]);
    expect(ops.length).toBe(1);
    expect(rig.el("#basic-first").value).toBe("Ada");
    expect(rig.el("#basic-email").value).toBe("ada@example.test");
    expect(rig.el("#basic-website").value).toBe("https://ada.example");
  });

  test("saveBasics sends 1 putMany for multiple edited contacts and skips redundant contact reload", async () => {
    const rig = await boot({
      onContacts: m => {
        if (m.op === "getAll") return { keys: ALL_KEYS, values: ALL_VALUES };
        if (m.op === "putMany") return { stored: (m.items ?? []).map(i => i.key) };
        throw new Error(`unexpected sequential op: ${m.op}`);
      },
    });
    const before = rig.contactsSent().length;
    expect(before).toBe(1);

    rig.el("#basic-phone").value = "555-9999";
    rig.el("#basic-city").value = "Bristol";
    rig.el("#basic-website").value = "https://lovelace.example";
    rig.el("#basic-save").onclick();
    await settle();

    const after = rig.contactsSent().slice(before);
    expect(after.map(m => m.op)).toEqual(["putMany"]);
    expect(after[0]!.items).toEqual([
      { key: "phone", text: "555-9999" },
      { key: "city", text: "Bristol" },
      { key: "website", text: "https://lovelace.example" },
    ]);
    // No getAll/list/get reload after saveBasics.
    expect(after.length).toBe(1);
  });

  test("failed keys from putMany flow through contactFallback into the answer bank with status note", async () => {
    const rig = await boot({
      onContacts: m => {
        if (m.op === "getAll") return { keys: ALL_KEYS, values: ALL_VALUES };
        if (m.op === "putMany") {
          return {
            stored: ["city"],
            failed: [{ key: "phone", code: "E_JARVIS", error: "jarvis refused the input" }],
          };
        }
        return {};
      },
    });

    rig.el("#basic-phone").value = "555-7777";
    rig.el("#basic-city").value = "Oxford";
    rig.el("#basic-save").onclick();
    await settle();

    const captures = rig.sent.filter(m => m.type === "capture");
    expect(captures.length).toBe(1);
    expect(captures[0]!.fields?.map(f => f.label)).toEqual(["Phone"]);
    expect(captures[0]!.fields?.[0]?.value).toEqual(["555-7777"]);
    expect(String(rig.el("#basic-status").textContent)).toContain("1 contact value was saved with your answers");
  });

  test("non-contact bank actions (deleteAnswer, editAnswer, add, fill, save, setSettings) issue 0 contacts calls during refresh", async () => {
    const rig = await boot();
    const initial = rig.contactsSent().length;
    expect(initial).toBe(1);

    // editAnswer and deleteAnswer via the rendered answer row buttons
    const rows = rig.el("#answers").kids ?? [];
    expect(rows.length).toBeGreaterThan(0);
    const findButtons = (n: Any): Any[] => {
      const out: Any[] = [];
      if (n?.tag === "button" || n?.localName === "button") out.push(n);
      for (const k of n?.kids ?? []) out.push(...findButtons(k));
      return out;
    };
    const buttons = findButtons(rows[0]);
    const editBtn = buttons.find(b => b.textContent === "Edit");
    const delBtn = buttons.find(b => b.textContent === "Del");
    expect(editBtn).toBeDefined();
    expect(delBtn).toBeDefined();
    editBtn.onclick();
    rig.el("#edit-value").value = "Yes";
    await rig.el("#modal-edit-save").onclick();
    await settle();
    await delBtn.onclick();
    await settle();

    // add answer
    rig.el("#add-label").value = "Notice period";
    rig.el("#add-value").value = "2 weeks";
    await rig.el("#modal-add-save").onclick();
    await settle();

    // setSettings (#selfid and #disabled)
    rig.el("#selfid").checked = true;
    await rig.el("#selfid").onchange();
    await settle();
    rig.el("#disabled").checked = true;
    await rig.el("#disabled").onchange();
    await settle();

    // fill and save
    await rig.el("#fill").onclick();
    await settle();
    await rig.el("#save").onclick();
    await settle();

    expect(rig.sent.some(m => m.type === "editAnswer")).toBe(true);
    expect(rig.sent.some(m => m.type === "deleteAnswer")).toBe(true);
    expect(rig.contactsSent().length).toBe(initial);
  });

  test("putMany message schema enforces max 9 items and valid CONTACT_BY_ID catalog keys", () => {
    const nine = ALL_KEYS.map(key => ({ key, text: "v" }));
    expect("msg" in checkToBackground({ type: "contacts", op: "putMany", items: nine })).toBe(true);
    expect("error" in checkToBackground({ type: "contacts", op: "putMany", items: [...nine, { key: "email", text: "v" }] })).toBe(true);
    expect("error" in checkToBackground({ type: "contacts", op: "putMany", items: [{ key: "not_a_contact_key", text: "v" }] })).toBe(true);
    expect("error" in checkToBackground({ type: "contacts", op: "putMany", items: [{ key: "email", text: "" }] })).toBe(true);
  });

  test("older host replying E_BAD_REQUEST falls back to list+get and sequential put", async () => {
    const rig = await boot({
      onContacts: m => {
        if (m.op === "getAll" || m.op === "putMany") return { error: "unknown contacts op", code: "E_BAD_REQUEST" };
        if (m.op === "list") return { keys: ["email", "city"] };
        if (m.op === "get") return { key: m.key, text: ALL_VALUES[m.key!] };
        if (m.op === "put") return { stored: true };
        return {};
      },
    });
    expect(rig.contactsSent().map(m => m.op)).toEqual(["getAll", "list", "get", "get"]);
    expect(rig.el("#basic-email").value).toBe("ada@example.test");
    expect(rig.el("#basic-city").value).toBe("London");

    const beforeSave = rig.contactsSent().length;
    rig.el("#basic-city").value = "Cambridge";
    rig.el("#basic-phone").value = "555-0199";
    rig.el("#basic-save").onclick();
    await settle();

    expect(rig.contactsSent().slice(beforeSave).map(m => m.op)).toEqual(["putMany", "put", "put"]);
  });

  test("missing bank executable during getAll leaves overlay null and displays missing-bank note", async () => {
    const rig = await boot({
      onContacts: () => ({ error: "inputs read failed: bank executable is missing", code: "E_JARVIS" }),
    });
    expect(rig.contactsSent().map(m => m.op)).toEqual(["getAll"]);
    expect(String(rig.el("#basic-status").textContent)).toBe(`${NOT_RUN_NOTE}: bank executable is missing`);
  });
});
