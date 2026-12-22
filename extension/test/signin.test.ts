import { describe, expect, test } from "bun:test";
import { FakeDoc, FakeEl, FakeInput } from "./fakedom";
import {
  CREDENTIALS_KEY,
  CREDENTIALS_SESSION_KEY,
  createCredentialStore,
  normalizeOrigin,
} from "../src/credentials";
import type { LocalArea, SessionArea } from "../src/store";
import { detectLoginForm, fillLoginForm } from "../src/login";
import { mountUi, signInPill } from "../src/pageui";
import { checkSender, checkToBackground, senderContext } from "../src/messages";
import { VaultDecryptionError, VaultLockedError, isEncryptedBankEnvelope } from "../src/vault";
import { mergeCapture, parseBank } from "../src/bank";
import { classify, untouchable } from "../src/classify";
import { emptyBank } from "../src/types";
import { buildAutofillRequest } from "../src/autofilljob";

// Fixtures are repeated words so that no scanner, and no reader, can take one for a real secret.
const words = (word: string): string => Array(3).fill(word).join("-");
const FAKE_PASS = words("banana");
const FAKE_PHRASE = words("melon");
const WRONG_PHRASE = words("kiwi");

function makeMemArea(opts?: { failRemove?: boolean }): { area: LocalArea & SessionArea; data: Record<string, unknown> } {
  const data: Record<string, unknown> = {};
  return {
    data,
    area: {
      async get(key: string | string[]) {
        const keys = Array.isArray(key) ? key : [key];
        return Object.fromEntries(keys.filter(k => k in data).map(k => [k, data[k]]));
      },
      async set(items: Record<string, unknown>) {
        Object.assign(data, items);
      },
      async remove(key: string | string[]) {
        if (opts?.failRemove) throw new Error("session remove failed");
        for (const k of Array.isArray(key) ? key : [key]) delete data[k];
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

describe("isolated encrypted sign-in credential store", () => {
  test("normalizeOrigin keys strictly by exact protocol, host, and port", () => {
    expect(normalizeOrigin("https://acme.myworkdayjobs.com")).toBe("https://acme.myworkdayjobs.com");
    expect(normalizeOrigin("https://acme.myworkdayjobs.com:8443")).toBe("https://acme.myworkdayjobs.com:8443");
    expect(normalizeOrigin("http://localhost:3000")).toBe("http://localhost:3000");
    expect(normalizeOrigin("https://acme.myworkdayjobs.com/en-US/Careers/login")).toBeNull();
    expect(normalizeOrigin("javascript:alert(1)")).toBeNull();
    expect(normalizeOrigin("https://user:pass@acme.myworkdayjobs.com")).toBeNull();
    expect(normalizeOrigin("not-a-url")).toBeNull();
  });

  test("encrypts credentials at rest with AES-256-GCM, caches key only in session, and enforces exact origin matching", async () => {
    const local = makeMemArea();
    const session = makeMemArea();
    const store = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => ({ error: "no native" }),
      local: local.area,
      session: session.area,
      iterations: 1_000,
    });

    expect(await store.status()).toEqual({ mode: "browser", initialized: false, locked: true, migrationPending: false });
    expect(await store.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "unconfigured" });

    await expect(store.unlock("short")).rejects.toThrow(/at least 8/);
    await store.unlock(FAKE_PHRASE);
    expect(await store.status()).toEqual({ mode: "browser", initialized: true, locked: false, migrationPending: false });

    await store.put("https://acme.myworkdayjobs.com", "applicant@example.test", FAKE_PASS);
    const summaries = await store.listSummaries();
    expect(summaries.length).toBe(1);
    expect(summaries[0]?.origin).toBe("https://acme.myworkdayjobs.com");
    expect(summaries[0]?.username).toBe("applicant@example.test");
    expect(JSON.stringify(summaries)).not.toContain(FAKE_PASS);
    expect(isEncryptedBankEnvelope(local.data[CREDENTIALS_KEY])).toBe(true);
    expect(JSON.stringify(local.data)).not.toContain(FAKE_PASS);
    expect(JSON.stringify(local.data)).not.toContain("applicant@example.test");
    expect(local.data["vaniBank"]).toBeUndefined();
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeDefined();

    // Exact origin match only
    expect(await store.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "ready", username: "applicant@example.test" });
    expect(await store.get("https://acme.myworkdayjobs.com")).toMatchObject({
      origin: "https://acme.myworkdayjobs.com",
      username: "applicant@example.test",
      password: FAKE_PASS,
    });
    expect(await store.get("http://acme.myworkdayjobs.com")).toBeNull();
    expect(await store.get("https://acme.myworkdayjobs.com:8443")).toBeNull();
    expect(await store.get("https://other.myworkdayjobs.com")).toBeNull();

    // Lock clears session key and returns no credential material
    await store.lock();
    expect(await store.status()).toEqual({ mode: "browser", initialized: true, locked: true, migrationPending: false });
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await store.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "locked" });
    await expect(store.get("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);
    await expect(store.put("https://acme.myworkdayjobs.com", "a@b.test", "pw")).rejects.toBeInstanceOf(VaultLockedError);

    // Wrong passphrase fails closed; right passphrase unlocks
    await expect(store.unlock(WRONG_PHRASE)).rejects.toBeInstanceOf(VaultDecryptionError);
    await store.unlock(FAKE_PHRASE);
    expect((await store.listSummaries()).length).toBe(1);

    // Delete and reset
    expect(await store.delete("https://acme.myworkdayjobs.com")).toEqual({ removed: true });
    expect(await store.listSummaries()).toEqual([]);
    await store.reset();
    expect(await store.status()).toEqual({ mode: "browser", initialized: false, locked: true, migrationPending: false });
    expect(local.data[CREDENTIALS_KEY]).toBeUndefined();
  });

  test("fail-closed revocation prevents a stale session record from unlocking after a failed session remove", async () => {
    const local = makeMemArea();
    const session = makeMemArea({ failRemove: true });
    const store1 = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => ({ error: "no native" }),
      local: local.area,
      session: session.area,
      iterations: 1_000,
    });
    await store1.unlock(FAKE_PHRASE);
    await store1.put("https://acme.myworkdayjobs.com", "applicant@example.test", FAKE_PASS);

    await expect(store1.lock()).rejects.toThrow(/Could not clear credential session key/);
    expect(await store1.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "locked" });

    // Even a fresh service worker instance seeing the stale session key must stay locked
    const store2 = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => ({ error: "no native" }),
      local: local.area,
      session: session.area,
      iterations: 1_000,
    });
    expect(await store2.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({ state: "locked" });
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

    const res = fillLoginForm(match!, { username: "applicant@example.test", password: FAKE_PASS });
    expect(res).toEqual({ filledEmail: true, filledPassword: true, filledCount: 2 });
    expect(email.value).toBe("applicant@example.test");
    expect(pw.value).toBe(FAKE_PASS);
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
    const res = fillLoginForm(match!, { username: "applicant@example.test", password: FAKE_PASS });
    expect(res).toEqual({ filledEmail: true, filledPassword: true, filledCount: 2 });
    expect(email.value).toBe("applicant@example.test");
    expect(pw.value).toBe(FAKE_PASS);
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
  test("signInPill renders inside closed shadow root, hides passwords, and requires trusted clicks", () => {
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

    pill.setState({ kind: "locked" });
    expect(pill.el.textContent).toContain("Sign-in locked");
    ui.destroy();
  });

  test("sender policy enforces browser-verified origin, blocks subframes, and blocks page access to popup store controls", () => {
    const extBase = "chrome-extension://vani-test/";
    const pageA = senderContext({ tab: { id: 1 }, frameId: 0, url: "https://a.myworkdayjobs.com/login" }, extBase);
    const subA = senderContext({ tab: { id: 1, url: "https://a.myworkdayjobs.com/login" }, frameId: 2, url: "https://a.myworkdayjobs.com/embed" }, extBase);
    const popup = senderContext({ url: extBase + "popup.html" }, extBase);

    expect(pageA.origin).toBe("https://a.myworkdayjobs.com");
    expect(checkSender({ type: "credCheck" }, pageA)).toBeNull();
    expect(checkSender({ type: "credGet" }, pageA)).toBeNull();
    // Subframes are refused on credCheck and credGet
    expect(checkSender({ type: "credCheck" }, subA)).not.toBeNull();
    expect(checkSender({ type: "credGet" }, subA)).not.toBeNull();
    // Page cannot spoof origin, url, or tabId on credGet/credCheck
    expect(checkSender({ type: "credGet", origin: "https://b.myworkdayjobs.com" } as never, pageA)).not.toBeNull();
    expect(checkSender({ type: "credGet", url: "https://b.myworkdayjobs.com" } as never, pageA)).not.toBeNull();
    expect(checkSender({ type: "credGet", tabId: 2 } as never, pageA)).not.toBeNull();
    // Page cannot call popup-only credential store operations
    expect(checkSender({ type: "credStatus" }, pageA)).not.toBeNull();
    expect(checkSender({ type: "credReset" }, pageA)).not.toBeNull();
    // Popup can call store operations, not top-frame-only credCheck
    expect(checkSender({ type: "credStatus" }, popup)).toBeNull();
    expect(checkSender({ type: "credCheck" }, popup)).not.toBeNull();
    expect(checkToBackground({ type: "credPut", origin: "https://a.example", username: "u", password: "" })).toHaveProperty("error");
  });
});

describe("privacy and zero-leak guardrails", () => {
  test("passwords remain secret/untouchable across classify, mergeCapture, parseBank, and AI Review", () => {
    expect(classify({ kind: "password", label: "Password", name: "password", autocomplete: "current-password" })).toBe("secret");
    expect(untouchable("password")).toBe(true);

    const b = emptyBank();
    const cap = mergeCapture(b, [
      { label: "Password", name: "password", kind: "password", autocomplete: "current-password", value: [FAKE_PASS], options: [] },
    ], "acme.myworkdayjobs.com");
    expect(cap.skippedSecret).toBe(1);
    expect(Object.keys(cap.bank.answers)).toEqual([]);
    expect(JSON.stringify(cap.bank)).not.toContain(FAKE_PASS);

    const parsed = parseBank(JSON.stringify({
      version: 1,
      answers: {
        pw: { key: "pw", labels: ["Password"], kind: "password", value: [FAKE_PASS], sensitivity: "secret", signatures: [], uses: 1, fills: 0, updatedAt: "", review: false },
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    }));
    expect(parsed.droppedSecret).toBe(1);
    expect(JSON.stringify(parsed.bank)).not.toContain(FAKE_PASS);

    const reviewReq = buildAutofillRequest(
      [
        {
          info: { label: "Password", name: "password", kind: "password", autocomplete: "current-password", value: [FAKE_PASS], options: [] },
          current: FAKE_PASS,
        },
      ],
      {
        bank: emptyBank(),
        job: { company: "Acme", title: "Engineer", description: "Role" },
        host: "acme.myworkdayjobs.com",
      },
    );
    expect(JSON.stringify(reviewReq)).not.toContain(FAKE_PASS);
  });
});
