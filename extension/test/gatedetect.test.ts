import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { detectGate, findSignInInputs } from "../src/gatedetect";

interface MockNode {
  tagName: string;
  attrs: Record<string, string>;
  style: Record<string, string>;
  children: MockNode[];
  parentElement: MockNode | null;
  textContent: string;
  innerText?: string;
  disabled: boolean;
  readOnly: boolean;
  value: string;
  type: string;
  id: string;
  name: string;
  contentDocument?: Document | null;
  ownerDocument?: Document;
  getAttribute(k: string): string | null;
  hasAttribute(k: string): boolean;
  closest(sel: string): MockNode | null;
  querySelector(sel: string): MockNode | null;
  querySelectorAll(sel: string): MockNode[];
  matches(sel: string): boolean;
}

function makeEl(
  tag: string,
  attrs: Record<string, string> = {},
  opts: { text?: string; style?: Record<string, string>; children?: MockNode[]; contentDocument?: Document | null } = {},
): MockNode {
  const normalized: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) normalized[k.toLowerCase()] = v;
  const node: MockNode = {
    tagName: tag.toUpperCase(),
    attrs: normalized,
    style: { ...(opts.style ?? {}) },
    children: [],
    parentElement: null,
    textContent: opts.text ?? "",
    disabled: "disabled" in normalized,
    readOnly: "readonly" in normalized,
    value: normalized.value ?? "",
    type: normalized.type ?? (tag.toLowerCase() === "input" ? "text" : ""),
    id: normalized.id ?? "",
    name: normalized.name ?? "",
    ...(opts.contentDocument !== undefined ? { contentDocument: opts.contentDocument } : {}),
    getAttribute(k: string) {
      const v = normalized[k.toLowerCase()];
      return v === undefined ? null : v;
    },
    hasAttribute(k: string) {
      return k.toLowerCase() in normalized;
    },
    matches(sel: string) {
      return matchesSingle(node, sel);
    },
    closest(sel: string) {
      let cur: MockNode | null = node;
      while (cur) {
        if (matchesSelectorList(cur, sel)) return cur;
        cur = cur.parentElement;
      }
      return null;
    },
    querySelector(sel: string) {
      return findAll(node, sel)[0] ?? null;
    },
    querySelectorAll(sel: string) {
      return findAll(node, sel);
    },
  };
  for (const c of opts.children ?? []) {
    c.parentElement = node;
    node.children.push(c);
  }
  return node;
}

function matchesSingle(el: MockNode, rawSel: string): boolean {
  const s = rawSel.trim();
  if (!s) return false;
  if (s === "iframe" || s === "input" || s === "button" || s === "form" || s === "label" || s === "h1" || s === "h2" || s === "h3" || s === "legend") {
    return el.tagName === s.toUpperCase();
  }
  if (s.startsWith(".")) {
    const cls = (el.getAttribute("class") ?? "").split(/\s+/);
    return cls.includes(s.slice(1));
  }
  // tag[attr='val'] or [attr='val'] or tag[attr] or [attr*='val' i]
  const m = /^([a-z0-9]*)((?:\[[^\]]+\])+)$/i.exec(s);
  if (m) {
    const [, tag, attrPart] = m;
    if (tag && el.tagName !== tag.toUpperCase()) return false;
    const parts = attrPart!.match(/\[[^\]]+\]/g) ?? [];
    for (const p of parts) {
      const inner = p.slice(1, -1).trim();
      const eq = /^([a-z0-9_-]+)\s*(\*?=)\s*['"]([^'"]*)['"](?:\s+i)?$/i.exec(inner);
      if (eq) {
        const [, attr, op, val] = eq;
        const actual = el.getAttribute(attr!) ?? "";
        if (op === "*=") {
          if (!actual.toLowerCase().includes(val!.toLowerCase())) return false;
        } else if (actual.toLowerCase() !== val!.toLowerCase()) {
          return false;
        }
      } else if (!el.hasAttribute(inner)) {
        return false;
      }
    }
    return true;
  }
  if (s === "input:not([type])") {
    return el.tagName === "INPUT" && !el.hasAttribute("type");
  }
  return false;
}

function matchesSelectorList(el: MockNode, sel: string): boolean {
  return sel.split(",").some(part => matchesSingle(el, part));
}

function walk(root: MockNode, out: MockNode[]): void {
  for (const c of root.children) {
    out.push(c);
    walk(c, out);
  }
}

function findAll(root: MockNode, sel: string): MockNode[] {
  const all: MockNode[] = [];
  walk(root, all);
  return all.filter(n => matchesSelectorList(n, sel));
}

function makeDoc(children: MockNode[], origin = "https://acme.myworkdayjobs.com"): Document {
  const body = makeEl("body", {}, { children });
  const doc: any = {
    body,
    documentElement: body,
    location: { origin, href: `${origin}/apply` },
    defaultView: {
      location: { origin, href: `${origin}/apply` },
      getComputedStyle: (el: MockNode) => ({
        display: el.style.display ?? "block",
        visibility: el.style.visibility ?? "visible",
      }),
    },
    querySelector: (sel: string) => findAll(body, sel)[0] ?? null,
    querySelectorAll: (sel: string) => findAll(body, sel),
  };
  const all: MockNode[] = [body];
  walk(body, all);
  for (const n of all) n.ownerDocument = doc;
  return doc as Document;
}

/** Lightweight attribute/tag parser for verifying synthetic HTML fixtures without external DOM deps. */
function parseFixtureHtml(html: string, origin = "https://acme.myworkdayjobs.com"): Document {
  const rootChildren: MockNode[] = [];
  const stack: MockNode[] = [];
  const tagRe = /<\/?([a-zA-Z][a-zA-Z0-9]*)([^>]*)>|([^<]+)/g;
  const voidTags = new Set(["input", "br", "hr", "img", "meta", "link"]);
  let match: RegExpExecArray | null;
  while ((match = tagRe.exec(html)) !== null) {
    if (match[3]) {
      const txt = match[3].replace(/\s+/g, " ").trim();
      if (txt && stack.length > 0) {
        const top = stack[stack.length - 1]!;
        top.textContent = top.textContent ? `${top.textContent} ${txt}` : txt;
      }
      continue;
    }
    const raw = match[0];
    const tag = match[1]!.toLowerCase();
    const attrStr = match[2] ?? "";
    if (raw.startsWith("</")) {
      while (stack.length > 0 && stack[stack.length - 1]!.tagName.toLowerCase() !== tag) stack.pop();
      if (stack.length > 0) stack.pop();
      continue;
    }
    if (tag === "html" || tag === "head" || tag === "body" || tag === "title") continue;
    const attrs: Record<string, string> = {};
    const style: Record<string, string> = {};
    const attrRe = /([a-zA-Z0-9_-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
    let am: RegExpExecArray | null;
    while ((am = attrRe.exec(attrStr)) !== null) {
      const k = am[1]!.toLowerCase();
      const v = am[2] ?? am[3] ?? am[4] ?? "";
      attrs[k] = v;
      if (k === "style") {
        for (const decl of v.split(";")) {
          const [prop, val] = decl.split(":").map(s => s.trim());
          if (prop && val) style[prop] = val;
        }
      }
    }
    const node = makeEl(tag, attrs, { style });
    if (stack.length > 0) {
      const parent = stack[stack.length - 1]!;
      node.parentElement = parent;
      parent.children.push(node);
    } else {
      rootChildren.push(node);
    }
    if (!voidTags.has(tag) && !raw.endsWith("/>")) stack.push(node);
  }
  return makeDoc(rootChildren, origin);
}

describe("detectGate: CAPTCHA widgets", () => {
  test("detects reCAPTCHA iframe", () => {
    const doc = makeDoc([
      makeEl("iframe", { src: "https://www.google.com/recaptcha/api2/anchor?k=test", title: "reCAPTCHA" }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("captcha");
  });

  test("detects hCaptcha iframe", () => {
    const doc = makeDoc([
      makeEl("iframe", { src: "https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html" }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("captcha");
  });

  test("detects Cloudflare Turnstile iframe", () => {
    const doc = makeDoc([
      makeEl("iframe", { src: "https://challenges.cloudflare.com/turnstile/v0/api.js", title: "Widget containing a Cloudflare security challenge" }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("captcha");
  });

  test("detects CAPTCHA widget inside same-origin iframe", () => {
    const inner = makeDoc([
      makeEl("iframe", { src: "https://challenges.cloudflare.com/turnstile/v0/g/123" }),
    ]);
    const outer = makeDoc([
      makeEl("iframe", { src: "https://acme.myworkdayjobs.com/embed" }, { contentDocument: inner }),
    ]);
    expect(detectGate(outer)?.blocker).toBe("captcha");
  });

  test("ignores hidden CAPTCHA iframe with no response textarea", () => {
    const doc = makeDoc([
      makeEl("iframe", { src: "https://www.google.com/recaptcha/api2/anchor" }, { style: { display: "none" } }),
    ]);
    expect(detectGate(doc)).toBeNull();
  });
});

describe("detectGate: MFA prompts", () => {
  test("detects autocomplete='one-time-code' input", () => {
    const doc = makeDoc([
      makeEl("input", { type: "text", autocomplete: "one-time-code", name: "code" }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("mfa");
  });

  test("detects verification code dialog", () => {
    const doc = makeDoc([
      makeEl("div", { role: "dialog", "aria-modal": "true" }, {
        text: "Two-factor verification code required",
        children: [makeEl("input", { type: "text", name: "digits" })],
      }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("mfa");
  });

  test("does not false-positive on postal code, zip code, or referral code inputs", () => {
    const doc = makeDoc([
      makeEl("input", { type: "text", name: "postal_code", "aria-label": "Postal Code" }),
      makeEl("input", { type: "text", name: "zip_code", "aria-label": "ZIP Code" }),
      makeEl("input", { type: "text", name: "referral_code", "aria-label": "Referral Code" }),
      makeEl("button", { type: "submit" }, { text: "Submit Application" }),
    ]);
    expect(detectGate(doc)).toBeNull();
  });
});

describe("detectGate: ATS sign-in walls", () => {
  test("detects visible password input paired with Sign In button", () => {
    const doc = makeDoc([
      makeEl("form", { action: "/login" }, {
        children: [
          makeEl("input", { type: "email", name: "email", autocomplete: "username" }),
          makeEl("input", { type: "password", name: "password", autocomplete: "current-password" }),
          makeEl("button", { type: "submit" }, { text: "Sign In" }),
        ],
      }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("signin");
  });

  test("ignores hidden password input", () => {
    const doc = makeDoc([
      makeEl("input", { type: "password", name: "password" }, { style: { display: "none" } }),
      makeEl("button", { type: "submit" }, { text: "Sign In" }),
    ]);
    expect(detectGate(doc)).toBeNull();
  });

  test("prioritizes CAPTCHA over MFA and sign-in", () => {
    const doc = makeDoc([
      makeEl("input", { type: "password", name: "password" }),
      makeEl("input", { type: "text", autocomplete: "one-time-code" }),
      makeEl("iframe", { src: "https://hcaptcha.com/challenge" }),
      makeEl("button", { type: "submit" }, { text: "Sign In" }),
    ]);
    expect(detectGate(doc)?.blocker).toBe("captcha");
  });
});

describe("findSignInInputs: exact origin verification", () => {
  test("returns verified username and password inputs on exact origin match", () => {
    const doc = makeDoc([
      makeEl("form", { action: "/signin" }, {
        children: [
          makeEl("input", { type: "email", name: "email", autocomplete: "username" }),
          makeEl("input", { type: "password", name: "password", autocomplete: "current-password" }),
        ],
      }),
    ], "https://acme.myworkdayjobs.com");
    const found = findSignInInputs(doc, "https://acme.myworkdayjobs.com");
    expect(found).not.toBeNull();
    expect(found?.origin).toBe("https://acme.myworkdayjobs.com");
    expect(found?.username?.name).toBe("email");
    expect(found?.password.name).toBe("password");
  });

  test("fails closed when expectedOrigin does not match document origin", () => {
    const doc = makeDoc([
      makeEl("input", { type: "password", name: "password" }),
    ], "https://evil.example.test");
    expect(findSignInInputs(doc, "https://acme.myworkdayjobs.com")).toBeNull();
  });
});

describe("synthetic gate fixtures", () => {
  const fixturesDir = join(import.meta.dir, "fixtures");

  test("catches gate-signin-acme-2026-12.html as signin", () => {
    const html = readFileSync(join(fixturesDir, "gate-signin-acme-2026-12.html"), "utf8");
    const doc = parseFixtureHtml(html);
    expect(detectGate(doc)?.blocker).toBe("signin");
  });

  test("catches gate-mfa-acme-2026-12.html as mfa", () => {
    const html = readFileSync(join(fixturesDir, "gate-mfa-acme-2026-12.html"), "utf8");
    const doc = parseFixtureHtml(html);
    expect(detectGate(doc)?.blocker).toBe("mfa");
  });

  test("catches gate-captcha-acme-2026-12.html as captcha", () => {
    const html = readFileSync(join(fixturesDir, "gate-captcha-acme-2026-12.html"), "utf8");
    const doc = parseFixtureHtml(html);
    expect(detectGate(doc)?.blocker).toBe("captcha");
  });

  test("zero false positives on existing standard ATS fixtures", () => {
    const manifest = JSON.parse(readFileSync(join(fixturesDir, "manifest.json"), "utf8")) as {
      fixtures: Array<{ file: string; host: string }>;
    };
    for (const f of manifest.fixtures) {
      const html = readFileSync(join(fixturesDir, f.file), "utf8");
      const doc = parseFixtureHtml(html, `https://${f.host}`);
      expect({ file: f.file, gate: detectGate(doc) }).toEqual({ file: f.file, gate: null });
    }
  });
});
