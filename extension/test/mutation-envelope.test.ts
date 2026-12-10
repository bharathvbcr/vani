// Unit and integration tests for the shared RPC result envelope (BankErrorCode, MutationReply),
// background mutation error classification, bgChecked(), and the persistent #mutation-error-bar.
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  BANK_ERROR_CODES,
  BankMutationError,
  type BankErrorCode,
  classifyBankError,
  isBankErrorCode,
  unwrapMutationReply,
} from "../src/messages";
import { bankErrorMessage } from "../src/home";
import { BankUnreachableError } from "../src/store";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

describe("BankErrorCode classification and plain-language copy", () => {
  test("classifyBankError maps storage, quota, unreachable, not_found, and unknown errors accurately", () => {
    expect(classifyBankError(new BankUnreachableError("Mac app unreachable: host not found"))).toBe("host_unreachable");
    expect(classifyBankError(new Error("native messaging failed"))).toBe("host_unreachable");
    expect(classifyBankError(new Error("timed out"))).toBe("host_unreachable");

    const quota = new Error("QUOTA_BYTES quota exceeded");
    quota.name = "QuotaExceededError";
    expect(classifyBankError(quota)).toBe("quota_exceeded");
    expect(classifyBankError(new Error("answer bank is 1024 KB, over the 512 KB limit"))).toBe("quota_exceeded");
    expect(classifyBankError(new Error("disk full"))).toBe("quota_exceeded");

    const notFound = new Error("answer not found");
    notFound.name = "NotFoundError";
    expect(classifyBankError(notFound)).toBe("not_found");
    expect(classifyBankError(new Error("key does not exist"))).toBe("not_found");

    expect(classifyBankError(new Error("storage is read-only"))).toBe("storage_error");
    expect(classifyBankError(new Error("answer bank changed concurrently; try again"))).toBe("storage_error");

    expect(classifyBankError(new Error("something weird happened"))).toBe("unknown");
    expect(classifyBankError(null)).toBe("unknown");
  });

  test("bankErrorMessage maps every BankErrorCode to plain user copy without stack traces or exception names", () => {
    for (const code of BANK_ERROR_CODES) {
      expect(isBankErrorCode(code)).toBe(true);
      const plain = bankErrorMessage(code);
      expect(plain.length).toBeGreaterThan(10);
      expect(plain).not.toMatch(/Error:|Exception|stack|at \w+\s*\(/);
      const withAction = bankErrorMessage(code, "save your edit");
      expect(withAction).toStartWith("Could not save your edit.");
      expect(withAction).toContain(plain);
    }
    expect(isBankErrorCode("bogus_code")).toBe(false);
  });

  test("unwrapMutationReply throws BankMutationError on { ok: false }, { error }, undefined, and null", () => {
    expect(() => unwrapMutationReply(undefined)).toThrow(BankMutationError);
    expect(() => unwrapMutationReply(null)).toThrow(BankMutationError);
    expect(() => unwrapMutationReply("oops")).toThrow(BankMutationError);

    try {
      unwrapMutationReply({ ok: false, code: "quota_exceeded", error: "QuotaExceededError: full" });
      expect.unreachable("should throw");
    } catch (e) {
      expect(e).toBeInstanceOf(BankMutationError);
      expect((e as BankMutationError).code).toBe("quota_exceeded");
      expect((e as BankMutationError).detail).toBe("QuotaExceededError: full");
    }

    try {
      unwrapMutationReply({ error: "Mac app unreachable: disconnected" });
      expect.unreachable("should throw");
    } catch (e) {
      expect(e).toBeInstanceOf(BankMutationError);
      expect((e as BankMutationError).code).toBe("host_unreachable");
    }

    expect(unwrapMutationReply<{ ok: true }>({ ok: true })).toEqual({ ok: true });
  });
});

describe("background bank mutation error envelopes", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, browser: g.browser };
  let listener: Listener | undefined;
  let local: Record<string, unknown> = {};
  let localSetError: Error | null = null;

  beforeAll(async () => {
    const EXT = "chrome-extension://mutationtestextensionxxxxxxxxxxxx/";
    g.browser = undefined;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendNativeMessage(_app: string, _m: object, cb: (r: unknown) => void) {
          const runtime = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
          runtime.lastError = { message: "host not found" };
          cb(undefined);
          runtime.lastError = undefined;
        },
        connectNative() { throw new Error("no host"); },
        getURL: (p: string) => EXT + p,
        lastError: undefined,
      },
      storage: {
        local: {
          get: async (k: string | string[]) =>
            Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
          set: async (items: Record<string, unknown>) => {
            if (localSetError) throw localSetError;
            local = { ...local, ...items };
          },
          remove: async (k: string | string[]) => {
            for (const x of Array.isArray(k) ? k : [k]) delete local[x];
          },
        },
        session: undefined,
      },
      tabs: {
        onUpdated: { addListener() {} },
        onRemoved: { addListener() {} },
        query: async () => [],
        get: async () => { throw new Error("no tab"); },
        sendMessage: async () => undefined,
      },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: { addListener() {} } },
    };
    await import(`../src/background.ts?mutation-env-${Date.now()}`);
  });

  afterAll(() => {
    g.chrome = saved.chrome;
    g.browser = saved.browser;
  });

  afterEach(() => {
    local = {};
    localSetError = null;
  });

  async function ask(msg: unknown): Promise<Record<string, unknown>> {
    let out: unknown;
    let done = () => {};
    const p = new Promise<void>(r => { done = r; });
    listener!(msg, {}, r => { out = r; done(); });
    await Promise.race([p, new Promise(r => setTimeout(r, 2000))]);
    return out as Record<string, unknown>;
  }

  function seedBank(key = "city", val = "Austin"): void {
    const b = emptyBank();
    b.answers[key] = {
      key,
      labels: [key],
      kind: "text",
      value: [val],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: "2026-05-01T00:00:00Z",
      review: false,
    };
    local.vaniBank = b;
  }

  test("setSettings, deleteAnswer, and editAnswer return { ok: false, code, error } on quota_exceeded", async () => {
    seedBank();
    const err = new Error("QUOTA_BYTES quota exceeded");
    err.name = "QuotaExceededError";
    localSetError = err;

    for (const msg of [
      { type: "setSettings", settings: { captureSelfId: true } },
      { type: "deleteAnswer", key: "city" },
      { type: "editAnswer", key: "city", value: ["Boston"], review: false },
    ]) {
      const reply = await ask(msg);
      expect(reply.ok).toBe(false);
      expect(reply.code).toBe("quota_exceeded");
      expect(typeof reply.error).toBe("string");
      expect((reply.error as string).length).toBeGreaterThan(0);
    }
  });

  test("setSettings, deleteAnswer, and editAnswer classify storage_error when local.set rejects", async () => {
    seedBank();
    localSetError = new Error("storage is read-only");

    for (const msg of [
      { type: "setSettings", settings: { disabledHosts: ["jobs.example"] } },
      { type: "deleteAnswer", key: "city" },
      { type: "editAnswer", key: "city", value: ["Seattle"] },
    ]) {
      const reply = await ask(msg);
      expect(reply.ok).toBe(false);
      expect(reply.code).toBe("storage_error");
      expect(typeof reply.error).toBe("string");
    }
  });

  test("editAnswer returns { ok: false, code: 'not_found', error } when key does not exist", async () => {
    seedBank("city", "Austin");
    const reply = await ask({ type: "editAnswer", key: "nonexistent_key", value: ["X"] });
    expect(reply).toMatchObject({ ok: false, code: "not_found" });
    expect(typeof reply.error).toBe("string");
  });

  test("replaceBank returns { ok: false, code, error } on malformed JSON or storage failure", async () => {
    const bad = await ask({ type: "replaceBank", json: "{not-json" });
    expect(bad.ok).toBe(false);
    expect(isBankErrorCode(bad.code)).toBe(true);
    expect(typeof bad.error).toBe("string");

    localSetError = new Error("storage is locked");
    const locked = await ask({ type: "replaceBank", json: JSON.stringify(emptyBank()) });
    expect(locked).toMatchObject({ ok: false, code: "storage_error" });
  });
});

describe("popup bgChecked(), modal/toggle recovery, and persistent #mutation-error-bar", () => {
  type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
  const g = globalThis as Record<string, unknown>;
  const KEYS = ["chrome", "document", "window", "browser", "navigator", "confirm", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
  const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
  let seq = 0;

  afterEach(() => {
    for (const k of KEYS) g[k] = saved[k];
  });

  const settle = async (n = 25): Promise<void> => {
    for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
  };

  function makeBank(): Bank {
    const b = emptyBank();
    const ans: Answer = {
      key: "city",
      labels: ["City"],
      kind: "text",
      value: ["Austin"],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 2,
      updatedAt: "2026-05-01T00:00:00Z",
      review: false,
    };
    b.answers.city = ans;
    return b;
  }

  async function bootPopup(onSend: (msg: Any) => Promise<unknown>) {
    const fakePage = createFakePage("https://jobs.example/apply", [], null);
    const byId = new Map<string, Any>();
    const makeEl = (tag = "div"): Any => {
      const node = fakePage.doc.createElement(tag) as Any;
      node.value = "";
      node.checked = false;
      node.hidden = false;
      node.disabled = false;
      const kids: Any[] = [];
      Object.defineProperty(node, "children", { get: () => kids });
      node.append = (...items: Any[]) => {
        for (const item of items) kids.push(item);
      };
      const classes = new Set<string>();
      node.classList = {
        add: (c: string) => classes.add(c),
        remove: (c: string) => classes.delete(c),
        contains: (c: string) => classes.has(c),
        toggle: (c: string, force?: boolean) => {
          if (force === undefined) {
            if (classes.has(c)) classes.delete(c);
            else classes.add(c);
          } else if (force) classes.add(c);
          else classes.delete(c);
        },
      };
      return node;
    };
    const el = (sel: string): Any => {
      let e = byId.get(sel);
      if (!e) {
        e = makeEl("div");
        byId.set(sel, e);
      }
      return e;
    };

    // Wire modal cards and setting rows so closest() and querySelector() work cleanly
    const editModal = el("#modal-edit");
    const editCard = makeEl("div");
    editModal.querySelector = (s: string) => (s === ".modal-card" ? editCard : null);

    const addModal = el("#modal-add");
    const addCard = makeEl("div");
    addModal.querySelector = (s: string) => (s === ".modal-card" ? addCard : null);

    const selfIdRow = makeEl("div");
    el("#selfid").closest = (s: string) => (s === ".setting-row" ? selfIdRow : null);
    const disabledRow = makeEl("div");
    el("#disabled").closest = (s: string) => (s === ".setting-row" ? disabledRow : null);

    el("#mutation-error-bar").hidden = true;

    g.document = {
      ...fakePage.doc,
      createElement: (tag: string) => makeEl(tag),
      querySelector: el,
      querySelectorAll: () => [],
      getElementById: el,
      body: el("body"),
      documentElement: el("html"),
      addEventListener() {},
    };
    g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
    g.browser = undefined;
    g.confirm = () => true;
    g.navigator = { clipboard: { writeText: async () => undefined } };
    for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
      g[name] = class {};
    }

    let bank = makeBank();
    g.chrome = {
      runtime: {
        sendMessage: (m: Any) => {
          if (m.type === "getBank") return Promise.resolve({ bank, mode: "browser", note: null });
          if (m.type === "frames") return Promise.resolve({ frames: [0] });
          if (m.type === "contacts") return Promise.resolve({ keys: [] });
          if (m.type === "appliedPending") return Promise.resolve({ offer: null });
          if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
          return onSend(m);
        },
        getURL: (p: string) => "chrome-extension://x/" + p,
        getManifest: () => ({ version: "1.0.0" }),
      },
      tabs: {
        query: () => Promise.resolve([{ id: 1, url: "https://jobs.example/apply" }]),
        sendMessage: (_id: number, m: Any) => {
          if (m.type === "scan") {
            return Promise.resolve({
              fields: 0,
              matched: 0,
              host: "jobs.example",
              disabled: false,
              portal: { id: "general", name: "General", badge: "", isJobBoard: false },
            });
          }
          return Promise.resolve({ ok: true });
        },
      },
      storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
      scripting: { executeScript: async () => [] },
    };

    const mod = await import(`../src/popup.ts?mutation-popup-${++seq}`);
    await settle();
    return {
      mod,
      el,
      editCard,
      addCard,
      selfIdRow,
      disabledRow,
      setBank: (b: Bank) => { bank = b; },
    };
  }

  test("bgChecked rejects with BankMutationError on { ok: false }, { error }, undefined, and transport rejections", async () => {
    let nextReply: () => Promise<unknown> = async () => ({ ok: true });
    const { mod } = await bootPopup(() => nextReply());

    nextReply = async () => ({ ok: false, code: "host_unreachable", error: "Mac app unreachable" });
    await expect(mod.bgChecked({ type: "deleteAnswer", key: "city" })).rejects.toMatchObject({
      name: "BankMutationError",
      code: "host_unreachable",
    });

    nextReply = async () => ({ error: "storage is read-only" });
    await expect(mod.bgChecked({ type: "deleteAnswer", key: "city" })).rejects.toMatchObject({
      name: "BankMutationError",
      code: "storage_error",
    });

    nextReply = async () => undefined;
    await expect(mod.bgChecked({ type: "deleteAnswer", key: "city" })).rejects.toMatchObject({
      name: "BankMutationError",
      code: "unknown",
    });

    nextReply = async () => Promise.reject(new Error("Could not establish connection"));
    await expect(mod.bgChecked({ type: "deleteAnswer", key: "city" })).rejects.toMatchObject({
      name: "BankMutationError",
      code: "host_unreachable",
    });
  });

  test("failed editAnswer keeps #modal-edit open with user text intact, highlights card, skips toast, and Retry succeeds", async () => {
    let attempts = 0;
    const { el, editCard } = await bootPopup(async m => {
      if (m.type === "editAnswer") {
        attempts++;
        if (attempts === 1) return { ok: false, code: "host_unreachable" as BankErrorCode, error: "Mac app unreachable" };
        return { ok: true };
      }
      return { ok: true };
    });

    // Click Edit on the rendered row to open #modal-edit
    const tbody = el("#answers");
    const row = tbody.children[0];
    const actionsCell = row.children[3];
    const editBtn = actionsCell.children[1];
    editBtn.onclick();

    expect(el("#modal-edit").hidden).toBe(false);
    el("#edit-value").value = "San Francisco";

    await el("#modal-edit-save").onclick();
    expect(attempts).toBe(1);
    expect(el("#modal-edit").hidden).toBe(false);
    expect(el("#edit-value").value).toBe("San Francisco");
    expect(editCard.classList.contains("has-error")).toBe(true);
    expect(el("#toast").textContent).not.toBe("Answer updated.");
    expect(el("#mutation-error-bar").hidden).toBe(false);
    expect(el("#mutation-error-text").textContent).toContain("Mac app is unreachable");

    // Click Retry -> succeeds, closes modal, clears error bar, shows toast
    await el("#mutation-error-retry").onclick();
    expect(attempts).toBe(2);
    expect(el("#modal-edit").hidden).toBe(true);
    expect(editCard.classList.contains("has-error")).toBe(false);
    expect(el("#mutation-error-bar").hidden).toBe(true);
    expect(el("#toast").textContent).toBe("Answer updated.");
  });

  test("failed deleteAnswer keeps row, fires no 'Answer deleted.' toast, and Retry replays delete", async () => {
    let attempts = 0;
    const { el } = await bootPopup(async m => {
      if (m.type === "deleteAnswer") {
        attempts++;
        if (attempts === 1) return { ok: false, code: "storage_error" as BankErrorCode, error: "storage is read-only" };
        return { ok: true };
      }
      return { ok: true };
    });

    const tbody = el("#answers");
    const delBtn = tbody.children[0].children[3].children[2];
    await delBtn.onclick();

    expect(attempts).toBe(1);
    expect(el("#toast").textContent).not.toBe("Answer deleted.");
    expect(el("#mutation-error-bar").hidden).toBe(false);
    expect(el("#mutation-error-text").textContent).toContain("storage");

    await el("#mutation-error-retry").onclick();
    expect(attempts).toBe(2);
    expect(el("#mutation-error-bar").hidden).toBe(true);
    expect(el("#toast").textContent).toBe("Answer deleted.");
  });

  test("failed setSettings reverts #selfid and #disabled, highlights .setting-row, and Retry replays toggle", async () => {
    let selfIdAttempts = 0;
    let disabledAttempts = 0;
    const { el, selfIdRow, disabledRow } = await bootPopup(async m => {
      if (m.type === "setSettings" && "captureSelfId" in m.settings) {
        selfIdAttempts++;
        if (selfIdAttempts === 1) return { ok: false, code: "quota_exceeded" as BankErrorCode, error: "QuotaExceededError" };
        return { ok: true };
      }
      if (m.type === "setSettings" && "disabledHosts" in m.settings) {
        disabledAttempts++;
        if (disabledAttempts === 1) return { ok: false, code: "storage_error" as BankErrorCode, error: "storage locked" };
        return { ok: true };
      }
      return { ok: true };
    });

    // Toggle #selfid on -> fails -> reverts to false, highlights row, shows error bar
    el("#selfid").checked = true;
    await el("#selfid").onchange();
    expect(selfIdAttempts).toBe(1);
    expect(el("#selfid").checked).toBe(false);
    expect(selfIdRow.classList.contains("setting-error")).toBe(true);
    expect(el("#mutation-error-bar").hidden).toBe(false);
    expect(el("#mutation-error-text").textContent).toContain("privacy setting");

    // Retry #selfid -> succeeds and clears error bar & row highlight
    await el("#mutation-error-retry").onclick();
    expect(selfIdAttempts).toBe(2);
    expect(selfIdRow.classList.contains("setting-error")).toBe(false);
    expect(el("#mutation-error-bar").hidden).toBe(true);

    // Toggle #disabled on -> fails -> reverts to false, highlights row, shows error bar
    el("#disabled").checked = true;
    await el("#disabled").onchange();
    expect(disabledAttempts).toBe(1);
    expect(el("#disabled").checked).toBe(false);
    expect(disabledRow.classList.contains("setting-error")).toBe(true);
    expect(el("#mutation-error-bar").hidden).toBe(false);

    // Dismiss button hides the error bar
    el("#mutation-error-dismiss").onclick();
    expect(el("#mutation-error-bar").hidden).toBe(true);
  });

  test("#mutation-error-bar is placed directly below .nav-tabs and above #tab-page in popup.html", () => {
    const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
    const navEnd = html.indexOf("</nav>");
    const barPos = html.indexOf('id="mutation-error-bar"');
    const tabPagePos = html.indexOf('id="tab-page"');
    expect(navEnd).toBeGreaterThan(-1);
    expect(barPos).toBeGreaterThan(navEnd);
    expect(tabPagePos).toBeGreaterThan(barPos);
    expect(html).toContain('id="mutation-error-bar" role="alert" hidden');
    expect(html).toContain('id="mutation-error-retry"');
    expect(html).toContain('id="mutation-error-dismiss"');
  });
});
