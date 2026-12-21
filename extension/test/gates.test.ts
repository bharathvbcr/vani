import { describe, expect, test } from "bun:test";
import { challengeHandoffText, createChallengeHandoff, detectChallengeGate, type ChallengeGate } from "../src/gates";
import { aggregateFormAudits, auditForm } from "../src/formaudit";

class MockEl {
  nodeType = 1;
  tagName: string;
  attrs: Record<string, string>;
  children: MockEl[] = [];
  parentElement: MockEl | null = null;
  shadowRoot: MockShadowRoot | null = null;
  textContent: string;
  ownerDocument: MockDoc;

  constructor(doc: MockDoc, tag: string, attrs: Record<string, string> = {}, text = "") {
    this.ownerDocument = doc;
    this.tagName = tag.toUpperCase();
    this.attrs = { ...attrs };
    this.textContent = text;
  }

  get className(): string { return this.attrs.class ?? ""; }
  get src(): string { return this.attrs.src ?? ""; }
  get type(): string { return this.attrs.type ?? ""; }
  getAttribute(name: string): string | null { return name in this.attrs ? this.attrs[name]! : null; }
  hasAttribute(name: string): boolean { return name in this.attrs; }
  setAttribute(name: string, val: string): void { this.attrs[name] = val; }
  getRootNode(): MockDoc | MockShadowRoot {
    let cur: MockEl | null = this;
    while (cur.parentElement) cur = cur.parentElement;
    return cur._root ?? this.ownerDocument;
  }
  _root?: MockShadowRoot;

  append(...kids: MockEl[]): this {
    for (const k of kids) {
      k.parentElement = this;
      if (this._root) k._root = this._root;
      this.children.push(k);
    }
    return this;
  }

  attachOpenShadow(): MockShadowRoot {
    this.shadowRoot = new MockShadowRoot(this);
    return this.shadowRoot;
  }

  walk(): MockEl[] {
    const out: MockEl[] = [];
    const visit = (n: MockEl) => {
      out.push(n);
      for (const c of n.children) visit(c);
    };
    for (const c of this.children) visit(c);
    return out;
  }

  querySelectorAll(sel: string): MockEl[] {
    return matchAll(this.walk(), sel);
  }
}

class MockShadowRoot {
  nodeType = 11;
  mode = "open" as const;
  children: MockEl[] = [];
  constructor(public host: MockEl) {}
  append(...kids: MockEl[]): this {
    for (const k of kids) {
      k._root = this;
      this.children.push(k);
    }
    return this;
  }
  querySelectorAll(sel: string): MockEl[] {
    const out: MockEl[] = [];
    const visit = (n: MockEl) => {
      out.push(n);
      for (const c of n.children) visit(c);
    };
    for (const c of this.children) visit(c);
    return matchAll(out, sel);
  }
}

class MockDoc {
  nodeType = 9;
  defaultView = null;
  body: MockEl;
  constructor() {
    this.body = new MockEl(this, "body");
  }
  el(tag: string, attrs: Record<string, string> = {}, text = ""): MockEl {
    return new MockEl(this, tag, attrs, text);
  }
  querySelectorAll(sel: string): MockEl[] {
    return this.body.querySelectorAll(sel);
  }
}

function matchesSimple(el: MockEl, rawSel: string): boolean {
  const s = rawSel.trim();
  if (s === "*") return true;
  if (s.startsWith(".")) {
    const cls = s.slice(1);
    return (el.attrs.class ?? "").split(/\s+/).includes(cls);
  }
  const attrContains = /^\[([a-z-]+)\*=['"]([^'"]+)['"](?:\s+i)?\]$/i.exec(s);
  if (attrContains) {
    const v = (el.attrs[attrContains[1]!] ?? "").toLowerCase();
    return v.includes(attrContains[2]!.toLowerCase());
  }
  const attrEq = /^\[([a-z-]+)=['"]([^'"]+)['"]\]$/i.exec(s);
  if (attrEq) {
    return (el.attrs[attrEq[1]!] ?? "") === attrEq[2]!;
  }
  if (s === "dialog[open]") {
    return el.tagName === "DIALOG" && el.hasAttribute("open");
  }
  return el.tagName === s.toUpperCase();
}

function matchAll(els: MockEl[], selector: string): MockEl[] {
  const parts = selector.split(",").map(p => p.trim()).filter(Boolean);
  return els.filter(el => parts.some(p => matchesSimple(el, p)));
}

function asDoc(d: MockDoc): Document {
  return d as unknown as Document;
}

describe("detectChallengeGate", () => {
  test("detects active reCAPTCHA bframe challenge iframe", () => {
    const d = new MockDoc();
    d.body.append(
      d.el("input", { name: "email", type: "email" }),
      d.el("iframe", { src: "https://www.google.com/recaptcha/api2/bframe?hl=en&k=abc", title: "recaptcha challenge expires in two minutes" }),
    );
    const gate = detectChallengeGate(asDoc(d));
    expect(gate).not.toBeNull();
    expect(gate?.kind).toBe("captcha");
    expect(gate?.provider).toBe("recaptcha");
  });

  test("detects visible interactive reCAPTCHA anchor iframe and .g-recaptcha container", () => {
    const d1 = new MockDoc();
    d1.body.append(d1.el("iframe", { src: "https://www.google.com/recaptcha/api2/anchor?k=abc&size=normal", title: "reCAPTCHA" }));
    expect(detectChallengeGate(asDoc(d1))?.provider).toBe("recaptcha");

    const d2 = new MockDoc();
    d2.body.append(d2.el("div", { class: "g-recaptcha", "data-sitekey": "abc" }));
    expect(detectChallengeGate(asDoc(d2))?.provider).toBe("recaptcha");
  });

  test("ignores passive invisible reCAPTCHA badges, scripts, and hidden iframes", () => {
    const d = new MockDoc();
    const badge = d.el("div", { class: "grecaptcha-badge" }).append(
      d.el("iframe", { src: "https://www.google.com/recaptcha/api2/anchor?k=abc&size=invisible", title: "reCAPTCHA" }),
    );
    d.body.append(
      d.el("script", { src: "https://www.google.com/recaptcha/api.js?render=explicit" }),
      d.el("textarea", { name: "g-recaptcha-response", style: "display:none" }),
      badge,
      d.el("div", { class: "g-recaptcha", "data-size": "invisible", "data-sitekey": "abc" }),
      d.el("iframe", { src: "https://www.google.com/recaptcha/api2/bframe?k=abc", style: "display:none" }),
      d.el("iframe", { src: "https://www.google.com/recaptcha/api2/bframe?k=abc", "aria-hidden": "true" }),
      d.el("iframe", { src: "https://www.google.com/recaptcha/api2/bframe?k=abc", width: "0", height: "0" }),
    );
    expect(detectChallengeGate(asDoc(d))).toBeNull();
  });

  test("detects hCaptcha iframe and container while ignoring invisible hCaptcha", () => {
    const d1 = new MockDoc();
    d1.body.append(d1.el("iframe", { src: "https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html" }));
    expect(detectChallengeGate(asDoc(d1))?.provider).toBe("hcaptcha");

    const d2 = new MockDoc();
    d2.body.append(
      d2.el("div", { class: "h-captcha", "data-size": "invisible" }),
      d2.el("iframe", { src: "https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html?size=invisible" }),
    );
    expect(detectChallengeGate(asDoc(d2))).toBeNull();
  });

  test("detects Cloudflare Turnstile iframe and container", () => {
    const d1 = new MockDoc();
    d1.body.append(d1.el("iframe", { src: "https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/b/turnstile/if/ov2/0/abc" }));
    expect(detectChallengeGate(asDoc(d1))?.provider).toBe("turnstile");

    const d2 = new MockDoc();
    d2.body.append(d2.el("div", { class: "cf-turnstile", "data-sitekey": "0x4AAA" }));
    expect(detectChallengeGate(asDoc(d2))?.provider).toBe("turnstile");
  });

  test("detects Arkose Labs and FunCaptcha iframes and containers", () => {
    const d1 = new MockDoc();
    d1.body.append(d1.el("iframe", { src: "https://client-api.arkoselabs.com/fc/gc/?token=123" }));
    expect(detectChallengeGate(asDoc(d1))?.provider).toBe("arkose");

    const d2 = new MockDoc();
    d2.body.append(d2.el("div", { id: "FunCaptcha" }));
    expect(detectChallengeGate(asDoc(d2))?.provider).toBe("arkose");
  });

  test("detects autocomplete=one-time-code inputs and ignores hidden ones", () => {
    const d1 = new MockDoc();
    d1.body.append(d1.el("input", { type: "text", autocomplete: "one-time-code", name: "code" }));
    const g1 = detectChallengeGate(asDoc(d1));
    expect(g1?.kind).toBe("mfa");
    expect(g1?.provider).toBe("otp");

    const d2 = new MockDoc();
    d2.body.append(d2.el("input", { type: "text", autocomplete: "one-time-code", style: "display:none" }));
    expect(detectChallengeGate(asDoc(d2))).toBeNull();
  });

  test("detects multi-digit OTP input groups and visible MFA modals", () => {
    const dDigits = new MockDoc();
    const group = dDigits.el("div", { class: "code-group" });
    for (let i = 0; i < 6; i++) group.append(dDigits.el("input", { type: "text", maxlength: "1", inputmode: "numeric" }));
    dDigits.body.append(group);
    const gDigits = detectChallengeGate(asDoc(dDigits));
    expect(gDigits?.kind).toBe("mfa");
    expect(gDigits?.provider).toBe("otp");

    const dModal = new MockDoc();
    dModal.body.append(
      dModal.el("div", { role: "dialog", "aria-modal": "true" }, "Two-Factor Authentication. Enter the verification code sent to your email."),
    );
    const gModal = detectChallengeGate(asDoc(dModal));
    expect(gModal?.kind).toBe("mfa");
    expect(gModal?.provider).toBe("mfa_modal");
  });

  test("does not false-positive on normal job application fields like postal or referral code", () => {
    const d = new MockDoc();
    d.body.append(
      d.el("h1", {}, "Software Engineer Application"),
      d.el("input", { type: "text", name: "postal_code", placeholder: "Zip code" }),
      d.el("input", { type: "text", name: "country_code", placeholder: "Country code" }),
      d.el("input", { type: "text", name: "referral_code", placeholder: "Referral code" }),
      d.el("input", { type: "text", name: "full_name", placeholder: "Full Name" }),
    );
    expect(detectChallengeGate(asDoc(d))).toBeNull();
  });

  test("detects challenge widgets inside open shadow roots", () => {
    const d = new MockDoc();
    const host = d.el("div", { id: "host" });
    const sr = host.attachOpenShadow();
    sr.append(d.el("iframe", { src: "https://challenges.cloudflare.com/turnstile/v0/widget" }));
    d.body.append(host);
    const gate = detectChallengeGate(asDoc(d));
    expect(gate?.kind).toBe("captcha");
    expect(gate?.provider).toBe("turnstile");
  });
});

describe("createChallengeHandoff", () => {
  test("shows notice on gate, auto-clears via DOM mutation observer, and handles trusted resume", async () => {
    let activeGate: ChallengeGate | null = {
      kind: "captcha",
      provider: "turnstile",
      label: "CAPTCHA (Cloudflare Turnstile)",
      description: "Complete the Cloudflare Turnstile challenge on this page before continuing.",
    };
    const shown: string[] = [];
    let hiddenCount = 0;
    let clearedCount = 0;
    let stillActiveCount = 0;
    let triggerMutation: (() => void) | null = null;
    let disconnected = false;
    let resumeHandler: (() => void) | null = null;

    const handoff = createChallengeHandoff({
      detect: () => activeGate,
      observe: (_roots, onChange) => {
        disconnected = false;
        triggerMutation = onChange;
        return () => { disconnected = true; triggerMutation = null; };
      },
      showNotice: (gate, onResume) => {
        shown.push(challengeHandoffText(gate));
        resumeHandler = onResume;
      },
      hideNotice: () => { hiddenCount++; },
      onCleared: () => { clearedCount++; },
      onStillActive: () => { stillActiveCount++; },
      debounceMs: 5,
    });

    handoff.sync(activeGate, []);
    expect(handoff.active()?.provider).toBe("turnstile");
    expect(shown.length).toBe(1);
    expect(shown[0]).toContain("CAPTCHA");

    // Clicking resume while gate is still present keeps pause active.
    expect(handoff.resume()).toBe(false);
    expect(stillActiveCount).toBe(1);
    expect(clearedCount).toBe(0);

    // Gate disappears from DOM -> mutation observer auto-clears pause.
    activeGate = null;
    triggerMutation?.();
    await new Promise(r => setTimeout(r, 25));
    expect(handoff.active()).toBeNull();
    expect(disconnected).toBe(true);
    expect(clearedCount).toBe(1);
    expect(hiddenCount).toBe(1);

    // Re-trigger with MFA gate, then clear via trusted resume callback.
    activeGate = {
      kind: "mfa",
      provider: "otp",
      label: "MFA verification",
      description: "Complete the multi-factor verification prompt on this page before continuing.",
    };
    handoff.sync(activeGate, []);
    expect(handoff.active()?.kind).toBe("mfa");
    activeGate = null;
    resumeHandler?.();
    expect(handoff.active()).toBeNull();
    expect(clearedCount).toBe(2);
  });
});

describe("aggregateFormAudits", () => {
  test("preserves challenge_gate blockers across frames and keeps isReadyToSubmit false", () => {
    const topAudit = auditForm([], null);
    expect(topAudit.isReadyToSubmit).toBe(true);

    const frameGate: ChallengeGate = {
      kind: "captcha",
      provider: "hcaptcha",
      label: "CAPTCHA (hCaptcha)",
      description: "Complete the hCaptcha challenge on this page before continuing.",
    };
    const childAudit = auditForm([], frameGate);
    expect(childAudit.isReadyToSubmit).toBe(false);
    expect(childAudit.missed[0]?.reason).toBe("challenge_gate");

    const merged = aggregateFormAudits([
      { frameId: 0, audit: topAudit },
      { frameId: 12, audit: childAudit },
    ]);
    expect(merged.isReadyToSubmit).toBe(false);
    expect(merged.missedCount).toBe(1);
    expect(merged.challengeGate?.provider).toBe("hcaptcha");
    expect(merged.missed[0]?.reason).toBe("challenge_gate");
    expect(merged.missed[0]?.frameId).toBe(12);
  });
});
