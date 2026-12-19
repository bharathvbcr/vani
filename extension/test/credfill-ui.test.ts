import { describe, expect, test } from "bun:test";
import { classify, untouchable } from "../src/classify";
import { fillCredentialsExplicitly } from "../src/credfill";
import { gateCard } from "../src/pageui";

class UiEl {
  nodeType = 1;
  localName: string;
  tagName: string;
  parentElement: UiEl | null = null;
  children: UiEl[] = [];
  attrs = new Map<string, string>();
  style: Record<string, string> = {};
  listeners = new Map<string, Array<(ev: unknown) => void>>();
  value = "";
  disabled = false;
  readOnly = false;
  ownText = "";
  ownerDocument: UiDoc;

  constructor(doc: UiDoc, tag: string) {
    this.ownerDocument = doc;
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
  }

  get type(): string {
    return this.attrs.get("type") ?? "";
  }

  set type(v: string) {
    this.attrs.set("type", v);
  }

  get textContent(): string {
    return this.ownText + this.children.map(c => c.textContent).join("");
  }

  set textContent(v: string) {
    this.ownText = v;
    this.children = [];
  }

  get childNodes(): UiEl[] {
    return this.children;
  }

  setAttribute(k: string, v: string): void {
    this.attrs.set(k.toLowerCase(), v);
  }

  getAttribute(k: string): string | null {
    return this.attrs.get(k.toLowerCase()) ?? null;
  }

  hasAttribute(k: string): boolean {
    return this.attrs.has(k.toLowerCase());
  }

  removeAttribute(k: string): void {
    this.attrs.delete(k.toLowerCase());
  }

  append(...els: UiEl[]): void {
    for (const el of els) {
      el.parentElement = this;
      this.children.push(el);
    }
  }

  addEventListener(type: string, fn: (ev: unknown) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
  }

  dispatchEvent(ev: { type: string; isTrusted?: boolean }): boolean {
    for (const fn of this.listeners.get(ev.type) ?? []) fn(ev);
    return true;
  }

  closest(sel: string): UiEl | null {
    let cur: UiEl | null = this;
    while (cur) {
      if (cur.localName === sel.toLowerCase()) return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  walk(): UiEl[] {
    const out: UiEl[] = [this];
    for (const c of this.children) out.push(...c.walk());
    return out;
  }

  querySelectorAll(sel: string): UiEl[] {
    const s = sel.trim().toLowerCase();
    return this.walk().slice(1).filter(el => {
      if (s === "input[type='password']") return el.localName === "input" && el.type.toLowerCase() === "password";
      return el.localName === s;
    });
  }
}

class UiDoc {
  nodeType = 9;
  location: { origin: string };
  body: UiEl;
  defaultView: {
    Event: new (type: string, init?: { bubbles?: boolean }) => { type: string };
    getComputedStyle: () => { display: string; visibility: string };
  };

  constructor(origin = "https://acme.wd5.myworkdayjobs.com") {
    this.location = { origin };
    this.body = new UiEl(this, "body");
    this.defaultView = {
      Event: class {
        constructor(public type: string) {}
      },
      getComputedStyle: () => ({ display: "block", visibility: "visible" }),
    };
  }

  createElement(tag: string): UiEl {
    return new UiEl(this, tag);
  }

  querySelectorAll(sel: string): UiEl[] {
    return this.body.querySelectorAll(sel);
  }
}

describe("standard autofill keeps password and one-time-code untouchable", () => {
  test("classify marks password and one-time-code as secret and untouchable blocks password", () => {
    expect(classify({ kind: "password", label: "Password", name: "password", autocomplete: "current-password" })).toBe("secret");
    expect(classify({ kind: "text", label: "Code", name: "otp", autocomplete: "one-time-code" })).toBe("secret");
    expect(untouchable("password")).toBe(true);
  });
});

describe("explicit origin-verified credential fill path (credfill.ts)", () => {
  function buildSignInDoc(origin = "https://acme.wd5.myworkdayjobs.com") {
    const doc = new UiDoc(origin);
    const form = doc.createElement("form");
    const email = doc.createElement("input");
    email.setAttribute("type", "email");
    email.setAttribute("name", "email");
    email.setAttribute("autocomplete", "username");
    const pw = doc.createElement("input");
    pw.setAttribute("type", "password");
    pw.setAttribute("name", "password");
    pw.setAttribute("autocomplete", "current-password");
    const submit = doc.createElement("button");
    submit.setAttribute("type", "submit");
    submit.textContent = "Sign In";
    let signInClicked = false;
    submit.addEventListener("click", () => { signInClicked = true; });
    form.append(email, pw, submit);
    doc.body.append(form);
    return { doc, email, pw, submit, wasSignInClicked: () => signInClicked };
  }

  test("refuses to fill without explicit user approval and leaves password untouched", () => {
    const { doc, email, pw, wasSignInClicked } = buildSignInDoc();
    const res = fillCredentialsExplicitly(
      doc as unknown as Document,
      "https://acme.wd5.myworkdayjobs.com",
      { origin: "https://acme.wd5.myworkdayjobs.com", username: "demo@example.invalid", password: "secret-pw" },
      { userApproved: false },
    );
    expect(res.filled).toBe(false);
    expect(res.reason).toBe("not_approved");
    expect(email.value).toBe("");
    expect(pw.value).toBe("");
    expect(wasSignInClicked()).toBe(false);
  });

  test("refuses mismatched origin and leaves password untouched", () => {
    const { doc, email, pw } = buildSignInDoc("https://phishing.example.net");
    const res = fillCredentialsExplicitly(
      doc as unknown as Document,
      "https://acme.wd5.myworkdayjobs.com",
      { origin: "https://acme.wd5.myworkdayjobs.com", username: "demo@example.invalid", password: "secret-pw" },
      { userApproved: true },
    );
    expect(res.filled).toBe(false);
    expect(res.reason).toBe("origin_mismatch");
    expect(email.value).toBe("");
    expect(pw.value).toBe("");
  });

  test("fills username and password only after explicit user approval on exact origin and never clicks Sign In", () => {
    const { doc, email, pw, wasSignInClicked } = buildSignInDoc("https://acme.wd5.myworkdayjobs.com");
    const res = fillCredentialsExplicitly(
      doc as unknown as Document,
      "https://acme.wd5.myworkdayjobs.com",
      { origin: "https://acme.wd5.myworkdayjobs.com", username: "demo@example.invalid", password: "secret-pw" },
      { userApproved: true },
    );
    expect(res).toEqual({ filled: true, usernameFilled: true, passwordFilled: true });
    expect(email.value).toBe("demo@example.invalid");
    expect(pw.value).toBe("secret-pw");
    expect(wasSignInClicked()).toBe(false);
    // Result object must never echo credential values.
    expect(JSON.stringify(res)).not.toContain("demo@example.invalid");
    expect(JSON.stringify(res)).not.toContain("secret-pw");
  });
});

describe("in-page gateCard UI (pageui.ts)", () => {
  test("requires trusted user click on Fill credentials and displays exact matched origin", () => {
    const doc = new UiDoc("https://acme.wd5.myworkdayjobs.com");
    let approved = 0;
    const card = gateCard(doc as unknown as Document, {
      blocker: "signin",
      origin: "https://acme.wd5.myworkdayjobs.com",
      credState: "ready",
      onApproveFill: () => { approved++; },
    }) as unknown as UiEl;

    expect(card.textContent).toContain("https://acme.wd5.myworkdayjobs.com");
    const buttons = card.querySelectorAll("button");
    const fillBtn = buttons.find(b => b.textContent === "Fill credentials");
    expect(fillBtn).toBeDefined();

    // Untrusted script-dispatched click MUST be ignored.
    fillBtn!.dispatchEvent({ type: "click", isTrusted: false });
    expect(approved).toBe(0);

    // Explicit trusted user click triggers approval callback.
    fillBtn!.dispatchEvent({ type: "click", isTrusted: true });
    expect(approved).toBe(1);
  });

  test("shows unlock prompt when credential vault is locked and clears passphrase input after submit", () => {
    const doc = new UiDoc("https://acme.wd5.myworkdayjobs.com");
    let receivedPass = "";
    const card = gateCard(doc as unknown as Document, {
      blocker: "signin",
      origin: "https://acme.wd5.myworkdayjobs.com",
      credState: "locked",
      onUnlock: p => { receivedPass = p; },
    }) as unknown as UiEl;

    const passInput = card.querySelectorAll("input")[0]!;
    passInput.value = "unlock-passphrase-123";
    const unlockBtn = card.querySelectorAll("button").find(b => b.textContent === "Unlock vault")!;

    // Untrusted click ignored.
    unlockBtn.dispatchEvent({ type: "click", isTrusted: false });
    expect(receivedPass).toBe("");

    // Trusted click unlocks and clears the input field.
    unlockBtn.dispatchEvent({ type: "click", isTrusted: true });
    expect(receivedPass).toBe("unlock-passphrase-123");
    expect(passInput.value).toBe("");
  });
});
