import { describe, expect, test } from "bun:test";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { detectGate } from "../src/gatedetect";
import { auditForm } from "../src/formaudit";
import { decideSubmit } from "../src/submit";

/** Minimal selector-capable fake DOM for testing gatedetect.ts without a browser. */
class GateEl {
  nodeType = 1;
  localName: string;
  tagName: string;
  parentElement: GateEl | null = null;
  children: GateEl[] = [];
  attrs = new Map<string, string>();
  style: Record<string, string> = {};
  textContent = "";
  value = "";
  disabled = false;
  contentDocument: GateDoc | null = null;
  ownerDocument: GateDoc;

  constructor(doc: GateDoc, tag: string, attrs: Record<string, string> = {}, text = "") {
    this.ownerDocument = doc;
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    for (const [k, v] of Object.entries(attrs)) {
      this.attrs.set(k.toLowerCase(), v);
      if (k.toLowerCase() === "value") this.value = v;
      if (k.toLowerCase() === "disabled") this.disabled = true;
    }
    this.textContent = text;
  }

  get type(): string {
    return this.attrs.get("type") ?? "";
  }

  get hidden(): boolean {
    return this.attrs.has("hidden");
  }

  getAttribute(k: string): string | null {
    return this.attrs.get(k.toLowerCase()) ?? null;
  }

  hasAttribute(k: string): boolean {
    return this.attrs.has(k.toLowerCase());
  }

  append(...els: GateEl[]): void {
    for (const el of els) {
      el.parentElement = this;
      this.children.push(el);
    }
  }

  closest(sel: string): GateEl | null {
    let cur: GateEl | null = this;
    while (cur) {
      if (cur.matchesSimple(sel)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  walk(): GateEl[] {
    const out: GateEl[] = [this];
    for (const c of this.children) out.push(...c.walk());
    return out;
  }

  matchesSimple(sel: string): boolean {
    const s = sel.trim();
    if (!s) return false;
    if (s.includes(",")) return s.split(",").some(part => this.matchesSimple(part));
    if (s === ".g-recaptcha") return this.hasClass("g-recaptcha");
    if (s === "#g-recaptcha") return this.getAttribute("id") === "g-recaptcha";
    if (s === ".h-captcha") return this.hasClass("h-captcha");
    if (s === ".cf-turnstile") return this.hasClass("cf-turnstile");
    if (s === "input[type='password']") return this.localName === "input" && this.type.toLowerCase() === "password";
    if (s === "input[type='submit']") return this.localName === "input" && this.type.toLowerCase() === "submit";
    if (s === "[role='button']") return this.getAttribute("role") === "button";
    if (s === "a[role='button']") return this.localName === "a" && this.getAttribute("role") === "button";
    if (s === "[role='dialog']") return this.getAttribute("role") === "dialog";
    if (s === "[aria-modal='true']") return this.getAttribute("aria-modal") === "true";
    if (s === "dialog[open]") return this.localName === "dialog" && this.hasAttribute("open");
    if (s === "label[for]") return this.localName === "label" && this.hasAttribute("for");
    const attrOnly = /^\[([\w-]+)\]$/.exec(s);
    if (attrOnly) return this.hasAttribute(attrOnly[1]!);
    return this.localName === s.toLowerCase();
  }

  hasClass(cls: string): boolean {
    return (this.getAttribute("class") ?? "").split(/\s+/).includes(cls);
  }

  querySelectorAll(sel: string): GateEl[] {
    return this.walk().slice(1).filter(el => el.matchesSimple(sel));
  }
}

class GateDoc {
  nodeType = 9;
  body: GateEl;
  defaultView: { frameElement: GateEl | null; getComputedStyle: () => { display: string; visibility: string } };

  constructor(frameElement: GateEl | null = null) {
    this.body = new GateEl(this, "body");
    this.defaultView = {
      frameElement,
      getComputedStyle: () => ({ display: "block", visibility: "visible" }),
    };
  }

  el(tag: string, attrs: Record<string, string> = {}, text = ""): GateEl {
    return new GateEl(this, tag, attrs, text);
  }

  querySelectorAll(sel: string): GateEl[] {
    return this.body.querySelectorAll(sel);
  }
}

describe("gatedetect: CAPTCHA, MFA, and sign-in wall detection", () => {
  test("detects reCAPTCHA iframe and container", () => {
    const doc = new GateDoc();
    doc.body.append(
      doc.el("iframe", {
        title: "reCAPTCHA",
        src: "https://www.google.com/recaptcha/api2/anchor?k=synthetic",
      }),
    );
    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("captcha");
    expect(res.blockers).toEqual(["captcha"]);
  });

  test("detects hCaptcha iframe and widget container", () => {
    const doc = new GateDoc();
    doc.body.append(
      doc.el("div", { class: "h-captcha", "data-sitekey": "synthetic" }),
    );
    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("captcha");
  });

  test("detects Cloudflare Turnstile iframe and container", () => {
    const doc = new GateDoc();
    doc.body.append(
      doc.el("iframe", {
        src: "https://challenges.cloudflare.com/turnstile/v0/api.js",
        title: "Cloudflare challenge",
      }),
    );
    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("captcha");
  });

  test("detects CAPTCHA inside a visible same-origin iframe via iframes.ts", () => {
    const topDoc = new GateDoc();
    const frameEl = topDoc.el("iframe", { src: "/inner-application" });
    const childDoc = new GateDoc(frameEl);
    frameEl.contentDocument = childDoc;
    childDoc.body.append(childDoc.el("div", { class: "cf-turnstile" }));
    topDoc.body.append(frameEl);

    const res = detectGate(topDoc as unknown as Document);
    expect(res.blocker).toBe("captcha");
  });

  test("ignores hidden CAPTCHA containers and hidden iframes", () => {
    const doc = new GateDoc();
    const hiddenDiv = doc.el("div", { class: "g-recaptcha", hidden: "" });
    const hiddenFrame = doc.el("iframe", {
      src: "https://www.google.com/recaptcha/api2/anchor",
      "aria-hidden": "true",
    });
    hiddenFrame.style.display = "none";
    doc.body.append(hiddenDiv, hiddenFrame);

    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBeNull();
    expect(res.blockers).toEqual([]);
  });

  test("detects MFA one-time-code input", () => {
    const doc = new GateDoc();
    doc.body.append(
      doc.el("input", { type: "text", name: "code", autocomplete: "one-time-code" }),
    );
    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("mfa");
  });

  test("detects MFA verification dialog with visible input", () => {
    const doc = new GateDoc();
    const dlg = doc.el("div", { role: "dialog", "aria-modal": "true" }, "Enter the 6-digit verification code from your authenticator app.");
    dlg.append(doc.el("input", { type: "text", name: "digit_code" }));
    doc.body.append(dlg);

    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("mfa");
  });

  test("does not false-positive on postal/zip code fields", () => {
    const doc = new GateDoc();
    doc.body.append(
      doc.el("label", { for: "zip" }, "Postal code"),
      doc.el("input", { id: "zip", name: "postal_code", type: "text" }),
      doc.el("button", { type: "submit" }, "Submit Application"),
    );
    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBeNull();
  });

  test("detects ATS sign-in wall (visible password input paired with Sign In action)", () => {
    const doc = new GateDoc();
    const form = doc.el("form", { action: "/login" });
    form.append(
      doc.el("input", { type: "email", name: "email", autocomplete: "username" }),
      doc.el("input", { type: "password", name: "password", autocomplete: "current-password" }),
      doc.el("button", { type: "submit" }, "Sign In"),
    );
    doc.body.append(form);

    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("signin");
  });

  test("enforces deterministic priority order: captcha > mfa > signin", () => {
    const doc = new GateDoc();
    doc.body.append(
      doc.el("input", { type: "password", name: "pw" }),
      doc.el("button", { type: "submit" }, "Sign In"),
      doc.el("input", { type: "text", autocomplete: "one-time-code" }),
      doc.el("div", { class: "g-recaptcha" }),
    );
    const res = detectGate(doc as unknown as Document);
    expect(res.blocker).toBe("captcha");
    expect(res.blockers).toEqual(["captcha", "mfa", "signin"]);
  });

  test("synthetic gate fixture files exist and contain expected gate markup", () => {
    const gatesDir = join(import.meta.dir, "fixtures", "gates");
    const files = readdirSync(gatesDir).sort();
    expect(files).toEqual([
      "captcha-hcaptcha.html",
      "captcha-recaptcha.html",
      "captcha-turnstile.html",
      "mfa-otp.html",
      "signin-workday.html",
    ]);
    for (const f of files) {
      const html = readFileSync(join(gatesDir, f), "utf8");
      expect(html).not.toContain("<script");
    }
  });
});

describe("auditForm and decideSubmit fail closed on every active blocker", () => {
  test("auditForm sets isReadyToSubmit=false and attaches blocker even when missedCount is 0", () => {
    for (const blocker of ["captcha", "mfa", "signin"] as const) {
      const report = auditForm([], { blocker });
      expect(report.missedCount).toBe(0);
      expect(report.blocker).toBe(blocker);
      expect(report.isReadyToSubmit).toBe(false);
    }
    const clean = auditForm([]);
    expect(clean.blocker).toBeUndefined();
    expect(clean.isReadyToSubmit).toBe(true);
  });

  test("decideSubmit returns click:false with matching blocker code even when all required fields are filled", () => {
    for (const blocker of ["captcha", "mfa", "signin"] as const) {
      const decision = decideSubmit({
        armed: true,
        missed: 0,
        finals: ["Submit Application"],
        writes: [{ label: "Full Name", held: true }],
        cover: "absent",
        unconfirmed: false,
        blocker,
      });
      expect(decision.click).toBe(false);
      if (!decision.click) {
        expect(decision.code).toBe(blocker);
        expect(decision.detail.length).toBeGreaterThan(10);
      }
    }
  });

  test("decideSubmit still allows click:true when blocker is null/absent and all checks pass", () => {
    const decision = decideSubmit({
      armed: true,
      missed: 0,
      finals: ["Submit Application"],
      writes: [{ label: "Full Name", held: true }],
      cover: "absent",
      unconfirmed: false,
      blocker: null,
    });
    expect(decision).toEqual({ click: true, label: "Submit Application" });
  });
});
