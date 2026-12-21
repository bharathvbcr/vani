import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { FakeDoc, FakeEl, FakeInput } from "./fakedom";
import {
  CREDENTIALS_KEY,
  CREDENTIALS_SESSION_KEY,
  createCredentialStore,
  normalizeOrigin,
} from "../src/credentials";
import { detectLoginForm, fillLoginForm } from "../src/login";
import { mountUi, signInPill } from "../src/pageui";
import { checkSender, checkToBackground, senderContext } from "../src/messages";
import { isEncryptedEnvelope } from "../src/vault";
import { mergeCapture, parseBank } from "../src/bank";
import { classify, untouchable } from "../src/classify";
import { emptyBank } from "../src/types";
import { buildAutofillRequest } from "../src/autofilljob";
import type { LocalArea, SessionArea } from "../src/store";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://signintestextensionidxxxxxxxxxx/";
let local: Record<string, unknown> = {};
let session: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        if (nativeReply) {
          const reply = nativeReply(m);
          if (reply !== undefined) {
            runtime.lastError = undefined;
            cb(reply);
            return;
          }
        }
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
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in session).map(x => [x, session[x]])),
        set: async (items: Record<string, unknown>) => { session = { ...session, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete session[x]; },
      },
    },
    tabs: {
      onUpdated: on,
      onRemoved: on,
      query: async () => [],
      get: async () => { throw new Error("No tab"); },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?signin-e2e");
});

afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; });
beforeEach(() => { nativeSent = []; });

async function ask(msg: unknown, sender: object = {}): Promise<Record<string, unknown>> {
  const replies: unknown[] = [];
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return (replies[0] ?? {}) as Record<string, unknown>;
}

const popup = {};
const acmePage = {
  tab: { id: 1, url: "https://acme.myworkdayjobs.com/en-US/Careers/login" },
  frameId: 0,
  url: "https://acme.myworkdayjobs.com/en-US/Careers/login",
  origin: "https://acme.myworkdayjobs.com",
};
const otherPage = {
  tab: { id: 2, url: "https://other.myworkdayjobs.com/login" },
  frameId: 0,
  url: "https://other.myworkdayjobs.com/login",
  origin: "https://other.myworkdayjobs.com",
};

function makeMemArea(opts?: { failRemove?: boolean }): { area: LocalArea & SessionArea; data: Record<string, unknown> } {
  const data: Record<string, unknown> = {};
  return {
    data,
    area: {
      async get(key: string) {
        return key in data ? { [key]: data[key] } : {};
      },
      async set(items: Record<string, unknown>) {
        Object.assign(data, items);
      },
      async remove(key: string) {
        if (opts?.failRemove) throw new Error("session remove failed");
        delete data[key];
      },
    },
  };
}

function makeTestDoc(url = "https://acme.myworkdayjobs.com/en-US/Careers/login"): FakeDoc & { location: URL; querySelector(s: string): FakeEl | null } {
  const doc = new FakeDoc() as FakeDoc & { location: URL; querySelector(s: string): FakeEl | null };
  doc.location = new URL(url);
  doc.querySelector = (s: string) => doc.body.querySelector(s);
  return doc;
}

function addEl(doc: FakeDoc, parent: FakeEl, tag: string, attrs: Record<string, string> = {}, text = ""): FakeEl {
  const el = new FakeEl(doc, tag, text);
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, v);
    if (k === "id") doc.ids.set(v, el);
  }
  parent.append(el);
  return el;
}

function addInput(doc: FakeDoc, parent: FakeEl, attrs: Record<string, string> = {}): FakeInput {
  const inp = new FakeInput(doc, () => {});
  for (const [k, v] of Object.entries(attrs)) {
    inp.setAttribute(k, v);
    if (k === "id") doc.ids.set(v, inp);
  }
  parent.append(inp);
  return inp;
}

class PillNode {
  attrs = new Map<string, string>();
  children: PillNode[] = [];
  listeners = new Map<string, Array<(e: unknown) => void>>();
  parent: PillNode | null = null;
  shadow: PillNode | null = null;
  own = "";
  disabled = false;
  constructor(public tagName: string) {}
  get isConnected(): boolean { let n: PillNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
  get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.own = v; this.children = []; }
  get className(): string { return this.attrs.get("class") ?? ""; }
  set className(v: string) { this.attrs.set("class", v); }
  setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
  removeAttribute(k: string): void { this.attrs.delete(k); }
  hasAttribute(k: string): boolean { return this.attrs.has(k); }
  getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
  append(...nodes: PillNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
  remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
  attachShadow(): PillNode { this.shadow = new PillNode("#shadow-root"); this.shadow.parent = this; return this.shadow; }
  addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
  click(isTrusted = false): void { for (const fn of this.listeners.get("click") ?? []) fn({ isTrusted }); }
}

function makePillDoc(): Document {
  const root = new PillNode("#document-root");
  const docEl = new PillNode("html");
  root.append(docEl);
  return {
    documentElement: docEl,
    body: docEl,
    createElement: (tag: string) => new PillNode(tag),
    createElementNS: (_ns: string, tag: string) => new PillNode(tag),
    addEventListener: () => {},
    removeEventListener: () => {},
  } as unknown as Document;
}

describe("unified cred* sign-in flow end to end through background.ts", () => {
  test("browser-only mode: credStatus, credUnlock, credPut, credCheckOrigin (no password), credGet, credLock, credDelete, credReset, and AI scrubbing", async () => {
    local = {};
    session = {};
    nativeReply = undefined;
    await ask({ type: "resetHome" }, popup);

    expect(await ask({ type: "credStatus" }, popup)).toEqual({
      ok: true,
      credentials: { mode: "browser", locked: true, initialized: false, migrationPending: false },
    });
    expect(await ask({ type: "credCheckOrigin" }, acmePage)).toEqual({ state: "unconfigured" });

    // Short passphrase rejected.
    expect((await ask({ type: "credUnlock", passphrase: "short" }, popup)).error).toBeDefined();

    // Initialize encrypted store under vaniCredentials.
    expect(await ask({ type: "credUnlock", passphrase: "correct-horse-battery" }, popup)).toEqual({
      ok: true,
      credentials: { mode: "browser", locked: false, initialized: true, migrationPending: false },
    });

    // Save credential from popup for exact origin.
    const testPortalSecret = "synthetic-test-fixture-value-42";
    const saved = await ask({
      type: "credPut",
      origin: "https://acme.myworkdayjobs.com",
      username: "applicant@example.test",
      password: testPortalSecret,
    }, popup);
    expect(saved).toMatchObject({ ok: true, origin: "https://acme.myworkdayjobs.com" });
    expect(isEncryptedEnvelope(local[CREDENTIALS_KEY])).toBe(true);
    expect(JSON.stringify(local)).not.toContain(testPortalSecret);
    expect(JSON.stringify(local)).not.toContain("applicant@example.test");
    expect(local.vaniBank).toBeUndefined();
    expect(session[CREDENTIALS_SESSION_KEY]).toBeDefined();

    // Passive scan via credCheckOrigin returns ready + username, never password.
    const check = await ask({ type: "credCheckOrigin" }, acmePage);
    expect(check).toEqual({ state: "ready", username: "applicant@example.test" });
    expect(JSON.stringify(check)).not.toContain(testPortalSecret);
    expect(await ask({ type: "credCheckOrigin" }, otherPage)).toEqual({ state: "none" });

    // Explicit trusted click via credGet returns exact-origin credential.
    expect(await ask({ type: "credGet" }, acmePage)).toMatchObject({
      found: true,
      origin: "https://acme.myworkdayjobs.com",
      username: "applicant@example.test",
      password: testPortalSecret,
    });
    expect(await ask({ type: "credGet" }, otherPage)).toEqual({ found: false });
    expect(await ask({ type: "credListOrigins" }, popup)).toEqual({
      ok: true,
      origins: ["https://acme.myworkdayjobs.com"],
    });

    // Outbound AI jobStart scrubs active credential secrets.
    nativeReply = m => {
      if (m.op === "ping") return undefined;
      if (m.op === "contacts") return { code: "unsupported", jarvis_owns_contacts: false };
      if (m.op === "jobStart") return { job: "j-scrub-1" };
      return { ok: true };
    };
    nativeSent = [];
    const jobReply = await ask({
      type: "jobStart",
      kind: "draft",
      request: {
        question: "Why do you want to join?",
        job: { company: "Acme", title: "Engineer", description: `Note: ${testPortalSecret} and applicant@example.test` },
      },
    }, acmePage);
    expect(jobReply).toMatchObject({ job: "j-scrub-1" });
    const jobReq = nativeSent.find(m => m.op === "jobStart");
    expect(jobReq).toBeDefined();
    expect(JSON.stringify(jobReq)).not.toContain(testPortalSecret);
    expect(JSON.stringify(jobReq)).not.toContain("applicant@example.test");
    nativeReply = undefined;

    // Lock clears session key and returns locked state on passive scan.
    expect(await ask({ type: "credLock" }, popup)).toMatchObject({
      ok: true,
      credentials: { mode: "browser", locked: true, initialized: true, migrationPending: false },
    });
    expect(session[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await ask({ type: "credCheckOrigin" }, acmePage)).toEqual({ state: "locked" });
    expect(await ask({ type: "credGet" }, acmePage)).toMatchObject({ code: "vault_locked" });

    // Wrong passphrase fails closed; right passphrase unlocks.
    expect(await ask({ type: "credUnlock", passphrase: "wrong-passphrase" }, popup)).toMatchObject({ code: "vault_decrypt_failed" });
    expect(await ask({ type: "credUnlock", passphrase: "correct-horse-battery" }, popup)).toMatchObject({
      ok: true,
      credentials: { mode: "browser", locked: false, initialized: true, migrationPending: false },
    });

    // Delete removes origin; reset deletes vaniCredentials and clears session key.
    expect(await ask({ type: "credDelete", origin: "https://acme.myworkdayjobs.com" }, popup)).toEqual({ ok: true, removed: true });
    expect(await ask({ type: "credListOrigins" }, popup)).toEqual({ ok: true, origins: [] });
    expect(await ask({ type: "credReset" }, popup)).toEqual({
      ok: true,
      credentials: { mode: "browser", locked: true, initialized: false, migrationPending: false },
    });
    expect(local[CREDENTIALS_KEY]).toBeUndefined();
    expect(session[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await ask({ type: "credCheckOrigin" }, acmePage)).toEqual({ state: "unconfigured" });
  });

  test("fail-closed revocation prevents a stale session record from unlocking after a failed session remove, and reset clears revocation", async () => {
    const localMem = makeMemArea();
    const sessionMem = makeMemArea({ failRemove: true });
    const store1 = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => { throw new Error("no native"); },
      local: localMem.area,
      session: sessionMem.area,
      iterations: 1_000,
    });
    await store1.unlock("correct-horse-battery");
    await store1.put("https://acme.myworkdayjobs.com", "applicant@example.test", "synthetic-test-value-99");

    await expect(store1.lock()).rejects.toThrow(/Could not clear credential session key/);
    expect(localMem.data["vaniCredentialsKeyRevoked"]).toBe(true);
    expect(await store1.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "locked" });

    // Even a fresh service worker instance seeing the stale session key must stay locked.
    const store2 = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => { throw new Error("no native"); },
      local: localMem.area,
      session: sessionMem.area,
      iterations: 1_000,
    });
    expect(await store2.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "locked" });

    // Reset clears vaniCredentials and revocation state so the user can start over.
    await store2.reset();
    expect(localMem.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(localMem.data["vaniCredentialsKeyRevoked"]).toBeUndefined();
    expect(await store2.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "unconfigured" });
  });

  test("normalizeOrigin accepts canonical http(s) origins only", () => {
    expect(normalizeOrigin("https://acme.myworkdayjobs.com")).toBe("https://acme.myworkdayjobs.com");
    expect(normalizeOrigin("https://acme.myworkdayjobs.com:8443")).toBe("https://acme.myworkdayjobs.com:8443");
    expect(normalizeOrigin("http://localhost:3000")).toBe("http://localhost:3000");
    expect(normalizeOrigin("javascript:alert(1)")).toBeNull();
    expect(normalizeOrigin("https://user:pass@acme.myworkdayjobs.com")).toBeNull();
    expect(normalizeOrigin("not-a-url")).toBeNull();
  });
});

describe("login form detector and dedicated sign-in writer", () => {
  test("detects 2-field Workday /login form and fills both inputs without submitting", () => {
    const doc = makeTestDoc("https://acme.myworkdayjobs.com/en-US/Careers/login");
    addEl(doc, doc.body, "h1", {}, "Sign In");
    const form = addEl(doc, doc.body, "form", { id: "wd-login" });
    addEl(doc, form, "label", { for: "email" }, "Email Address");
    const email = addInput(doc, form, { id: "email", type: "email", autocomplete: "username", "data-automation-id": "email" });
    addEl(doc, form, "label", { for: "pw" }, "Password");
    const pw = addInput(doc, form, { id: "pw", type: "password", autocomplete: "current-password", "data-automation-id": "password" });
    const submitBtn = addEl(doc, form, "button", { type: "submit", id: "submit-btn" }, "Sign In");

    let submitted = 0;
    form.on("submit", () => { submitted++; });
    submitBtn.on("click", () => { submitted++; });

    const match = detectLoginForm(doc as unknown as Document, "https://acme.myworkdayjobs.com/en-US/Careers/login");
    expect(match).not.toBeNull();
    expect(match!.fieldCount).toBe(2);
    expect(match!.emailInput).toBe(email as unknown as HTMLInputElement);
    expect(match!.passwordInput).toBe(pw as unknown as HTMLInputElement);

    const events: string[] = [];
    email.on("input", () => events.push("email:input"));
    email.on("change", () => events.push("email:change"));
    pw.on("input", () => events.push("pw:input"));
    pw.on("change", () => events.push("pw:change"));

    const testFillVal = "synthetic-test-value-1";
    const res = fillLoginForm(match!, { username: "applicant@example.test", password: testFillVal });
    expect(res).toEqual({ filledEmail: true, filledPassword: true, filledCount: 2 });
    expect(email.value).toBe("applicant@example.test");
    expect(pw.value).toBe(testFillVal);
    expect(events).toEqual(["email:input", "email:change", "pw:input", "pw:change"]);
    expect(submitted).toBe(0);
  });

  test("falls back to setTextAsTyped when a controlled input reverts on first write", () => {
    const doc = makeTestDoc("https://acme.myworkdayjobs.com/en-US/Careers/login");
    const form = addEl(doc, doc.body, "form");
    const email = addInput(doc, form, { id: "email", type: "email", autocomplete: "username" });
    const pw = addInput(doc, form, { id: "pw", type: "password", autocomplete: "current-password" });

    // Simulate a React/Vue input that ignores non-insertText input events
    const inputTypes: Array<string | undefined> = [];
    pw.on("input", e => {
      inputTypes.push(e.inputType);
      if (e.inputType !== "insertText") pw.value = "";
    });

    const match = detectLoginForm(doc as unknown as Document, "https://acme.myworkdayjobs.com/en-US/Careers/login");
    expect(match).not.toBeNull();
    const testFillVal = "synthetic-test-value-1";
    const res = fillLoginForm(match!, { username: "applicant@example.test", password: testFillVal });
    expect(res).toEqual({ filledEmail: true, filledPassword: true, filledCount: 2 });
    expect(email.value).toBe("applicant@example.test");
    expect(pw.value).toBe(testFillVal);
    expect(inputTypes).toEqual([undefined, "insertText"]);
  });

  test("detects 1-field email-first and 1-field password-only login forms", () => {
    const doc1 = makeTestDoc("https://portal.example.com/login");
    const f1 = addEl(doc1, doc1.body, "form");
    addEl(doc1, f1, "h2", {}, "Sign in to your account");
    const u = addInput(doc1, f1, { id: "u", type: "email", autocomplete: "username" });
    const m1 = detectLoginForm(doc1 as unknown as Document, "https://portal.example.com/login");
    expect(m1?.fieldCount).toBe(1);
    expect(m1?.emailInput).toBe(u as unknown as HTMLInputElement);
    expect(m1?.passwordInput).toBeNull();

    const doc2 = makeTestDoc("https://portal.example.com/login");
    const f2 = addEl(doc2, doc2.body, "form");
    addEl(doc2, f2, "h2", {}, "Enter password");
    const p = addInput(doc2, f2, { id: "p", type: "password", autocomplete: "current-password" });
    const m2 = detectLoginForm(doc2 as unknown as Document, "https://portal.example.com/login");
    expect(m2?.fieldCount).toBe(1);
    expect(m2?.emailInput).toBeNull();
    expect(m2?.passwordInput).toBe(p as unknown as HTMLInputElement);
  });

  test("excludes new-password, registration, OTP, CAPTCHA, and job search forms", () => {
    const newPw = makeTestDoc();
    const f1 = addEl(newPw, newPw.body, "form");
    addInput(newPw, f1, { type: "email" });
    addInput(newPw, f1, { type: "password", autocomplete: "new-password" });
    expect(detectLoginForm(newPw as unknown as Document)).toBeNull();

    const reg = makeTestDoc();
    const f2 = addEl(reg, reg.body, "form");
    addEl(reg, f2, "h1", {}, "Create Account");
    addInput(reg, f2, { type: "email" });
    addInput(reg, f2, { type: "password" });
    addInput(reg, f2, { type: "password", name: "confirm_password" });
    expect(detectLoginForm(reg as unknown as Document)).toBeNull();

    const otp = makeTestDoc();
    const f3 = addEl(otp, otp.body, "form");
    addEl(otp, f3, "h1", {}, "Two-Factor Verification");
    addInput(otp, f3, { type: "text", autocomplete: "one-time-code", name: "otp" });
    expect(detectLoginForm(otp as unknown as Document)).toBeNull();

    const captcha = makeTestDoc();
    const f4 = addEl(captcha, captcha.body, "form");
    addInput(captcha, f4, { type: "email" });
    addInput(captcha, f4, { type: "password" });
    addEl(captcha, f4, "div", { class: "g-recaptcha", "data-sitekey": "abc" });
    expect(detectLoginForm(captcha as unknown as Document)).toBeNull();

    const search = makeTestDoc("https://acme.myworkdayjobs.com/en-US/Careers");
    const f5 = addEl(search, search.body, "form");
    addInput(search, f5, { type: "search", name: "q", placeholder: "Search jobs" });
    expect(detectLoginForm(search as unknown as Document, "https://acme.myworkdayjobs.com/en-US/Careers")).toBeNull();
  });
});

describe("sign-in pill UI and sender-origin verification", () => {
  test("signInPill renders inside closed shadow root, hides passwords, supports optional username, and requires trusted clicks", () => {
    const doc = makePillDoc();
    const ui = mountUi(doc);
    let clicks = 0;
    const pill = signInPill(doc, {
      state: { kind: "ready", username: "applicant@example.test" },
      onAction: () => { clicks++; },
      onClose: () => {},
    });
    ui.dock.append(pill.el);

    expect(pill.el.textContent).toContain("applicant@example.test");
    // Untrusted synthetic click from page script is ignored
    (pill.action as unknown as PillNode).click(false);
    expect(clicks).toBe(0);
    // Trusted user click runs action
    (pill.action as unknown as PillNode).click(true);
    expect(clicks).toBe(1);

    // Keychain passive scan may omit username
    pill.setState({ kind: "ready" });
    expect(pill.el.textContent).toContain("Saved credential");

    pill.setState({ kind: "locked" });
    expect(pill.el.textContent).toContain("Sign-in locked");
    ui.destroy();
  });

  test("sender policy enforces browser-verified origin and blocks page access to popup store controls", () => {
    const extBase = "chrome-extension://vani-test/";
    const pageA = senderContext({ tab: { id: 1 }, frameId: 0, url: "https://a.myworkdayjobs.com/login" }, extBase);
    const popupCtx = senderContext({ url: extBase + "popup.html" }, extBase);

    expect(pageA.origin).toBe("https://a.myworkdayjobs.com");
    expect(checkSender({ type: "credCheckOrigin" }, pageA)).toBeNull();
    expect(checkSender({ type: "credGet" }, pageA)).toBeNull();
    // Page cannot spoof origin, url, or tabId on credCheckOrigin or credGet
    expect(checkSender({ type: "credCheckOrigin", origin: "https://b.myworkdayjobs.com" } as never, pageA)).not.toBeNull();
    expect(checkSender({ type: "credGet", origin: "https://b.myworkdayjobs.com" } as never, pageA)).not.toBeNull();
    expect(checkSender({ type: "credGet", url: "https://b.myworkdayjobs.com" } as never, pageA)).not.toBeNull();
    expect(checkSender({ type: "credGet", tabId: 2 } as never, pageA)).not.toBeNull();
    // Page cannot call popup-only credential store operations
    expect(checkSender({ type: "credStatus" }, pageA)).not.toBeNull();
    expect(checkSender({ type: "credReset" }, pageA)).not.toBeNull();
    expect(checkSender({ type: "credPut", origin: "https://b.myworkdayjobs.com", username: "u", password: "p" }, pageA)).not.toBeNull();
    // Popup can call store operations, not page-only credCheckOrigin
    expect(checkSender({ type: "credStatus" }, popupCtx)).toBeNull();
    expect(checkSender({ type: "credReset" }, popupCtx)).toBeNull();
    expect(checkSender({ type: "credCheckOrigin" }, popupCtx)).not.toBeNull();
    expect(checkToBackground({ type: "credPut", origin: "https://a.example", username: "u", password: "" })).toHaveProperty("error");
  });
});

describe("privacy and zero-leak guardrails", () => {
  test("passwords remain secret/untouchable across classify, mergeCapture, parseBank, and AI Review", () => {
    expect(classify({ kind: "password", label: "Password", name: "password", autocomplete: "current-password" })).toBe("secret");
    expect(untouchable("password")).toBe(true);

    const testSecretVal = "synthetic-test-fixture-value-42";
    const b = emptyBank();
    const cap = mergeCapture(b, [
      { label: "Password", name: "password", kind: "password", autocomplete: "current-password", value: [testSecretVal], options: [] },
    ], "acme.myworkdayjobs.com");
    expect(cap.skippedSecret).toBe(1);
    expect(Object.keys(cap.bank.answers)).toEqual([]);
    expect(JSON.stringify(cap.bank)).not.toContain(testSecretVal);

    const parsed = parseBank(JSON.stringify({
      version: 1,
      answers: {
        pw: { key: "pw", labels: ["Password"], kind: "password", value: [testSecretVal], sensitivity: "secret", signatures: [], uses: 1, fills: 0, updatedAt: "", review: false },
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    }));
    expect(parsed.droppedSecret).toBe(1);
    expect(JSON.stringify(parsed.bank)).not.toContain(testSecretVal);

    const reviewReq = buildAutofillRequest(
      [
        {
          info: { label: "Password", name: "password", kind: "password", autocomplete: "current-password", value: [testSecretVal], options: [] },
          current: testSecretVal,
        },
      ],
      {
        bank: emptyBank(),
        job: { company: "Acme", title: "Engineer", description: "Role" },
        host: "acme.myworkdayjobs.com",
      },
    );
    expect(JSON.stringify(reviewReq)).not.toContain(testSecretVal);
  });
});
