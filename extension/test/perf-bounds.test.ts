import { describe, expect, test } from "bun:test";
import { scanForm } from "../src/extract";
import { postingHeaderKey, postingKey, readJobInfo } from "../src/jobinfo";
import { MAX_PRIMARY_RECT_READS, MAX_RECT_READS, scanControls } from "../src/pageui";
import { createTracker } from "../src/tracker";
import { emptyBank } from "../src/types";
import { isHiddenLive } from "../src/visibility";

// Minimal DOM helper for pure unit tests (no browser required).
type Rect = { left: number; top: number; right: number; bottom: number; width: number; height: number };

class FakeEl {
  readonly nodeType = 1;
  readonly tagName: string;
  readonly localName: string;
  readonly attrs = new Map<string, string>();
  readonly children: FakeEl[] = [];
  readonly childNodes: Array<FakeEl | { nodeType: 3; nodeValue: string; textContent: string }> = [];
  parentElement: FakeEl | null = null;
  parentNode: FakeEl | null = null;
  ownerDocument: Document | null = null;
  isConnected = true;
  scrollLeft = 0;
  scrollTop = 0;
  scrollWidth = 1280;
  clientWidth = 1280;
  scrollHeight = 800;
  clientHeight = 800;
  offsetWidth = 200;
  offsetHeight = 30;
  offsetParent: FakeEl | null = null;
  style: Record<string, string> = {};
  value = "";
  type = "";
  name = "";
  id = "";
  className = "";
  hidden = false;
  disabled = false;
  readOnly = false;
  isContentEditable = false;
  rect: Rect = { left: 10, top: 10, right: 210, bottom: 40, width: 200, height: 30 };
  rectReads = 0;

  constructor(tag: string, attrs: Record<string, string> = {}, text?: string) {
    this.tagName = tag.toUpperCase();
    this.localName = tag.toLowerCase();
    for (const [k, v] of Object.entries(attrs)) {
      this.attrs.set(k.toLowerCase(), v);
      if (k === "id") this.id = v;
      if (k === "name") this.name = v;
      if (k === "type") this.type = v;
      if (k === "class") this.className = v;
      if (k === "hidden") this.hidden = true;
    }
    if (text !== undefined) {
      this.childNodes.push({ nodeType: 3, nodeValue: text, textContent: text });
    }
  }

  append(...nodes: Array<FakeEl | string>): this {
    for (const n of nodes) {
      if (typeof n === "string") {
        this.childNodes.push({ nodeType: 3, nodeValue: n, textContent: n });
      } else {
        n.parentElement = this;
        n.parentNode = this;
        this.children.push(n);
        this.childNodes.push(n);
      }
    }
    return this;
  }

  get textContent(): string {
    return this.childNodes.map(n => (n.nodeType === 3 ? n.nodeValue : n.textContent)).join("");
  }
  set textContent(v: string) {
    this.children.length = 0;
    this.childNodes.length = 0;
    this.childNodes.push({ nodeType: 3, nodeValue: v, textContent: v });
  }

  getAttribute(k: string): string | null {
    return this.attrs.get(k.toLowerCase()) ?? null;
  }
  hasAttribute(k: string): boolean {
    return this.attrs.has(k.toLowerCase());
  }
  setAttribute(k: string, v: string): void {
    this.attrs.set(k.toLowerCase(), v);
    if (k === "id") this.id = v;
  }
  matches(sel: string): boolean {
    return sel.split(",").some(part => {
      const s = part.trim();
      if (!s) return false;
      if (s === "*") return true;
      if (/^[a-z][a-z0-9]*$/i.test(s)) {
        return this.tagName === s.toUpperCase();
      }
      if (s.startsWith("#")) return this.id === s.slice(1);
      if (s === '[role="textbox"]') return this.getAttribute("role") === "textbox";
      if (s === '[role="combobox"]') return this.getAttribute("role") === "combobox";
      if (s === '[contenteditable="true"]') return this.getAttribute("contenteditable") === "true";
      if (s === 'input:not([type="hidden"])') return this.tagName === "INPUT" && this.type !== "hidden";
      if (s.startsWith("[data-automation-id")) return this.hasAttribute("data-automation-id");
      if (s.startsWith("[")) {
        const m = /^\[([^=\]]+)(?:="([^"]*)")?\]$/.exec(s);
        if (m) {
          const val = this.getAttribute(m[1]!);
          return m[2] === undefined ? val !== null : val === m[2];
        }
      }
      return false;
    });
  }
  closest(sel: string): FakeEl | null {
    let cur: FakeEl | null = this;
    while (cur) {
      if (cur.matches(sel)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }
  contains(other: unknown): boolean {
    let cur = other as FakeEl | null;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentElement;
    }
    return false;
  }
  getBoundingClientRect(): Rect {
    this.rectReads++;
    return this.rect;
  }
  getClientRects(): Rect[] {
    return this.rect.width > 0 && this.rect.height > 0 ? [this.rect] : [];
  }
  querySelector(sel: string): FakeEl | null {
    return this.querySelectorAll(sel)[0] ?? null;
  }
  querySelectorAll(sel: string): FakeEl[] {
    const out: FakeEl[] = [];
    const walk = (n: FakeEl): void => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

function makeStyle(overrides: Partial<CSSStyleDeclaration> = {}): CSSStyleDeclaration {
  return {
    display: "block",
    visibility: "visible",
    opacity: "1",
    fontSize: "14px",
    color: "rgb(17, 17, 17)",
    backgroundColor: "rgba(0, 0, 0, 0)",
    clipPath: "none",
    clip: "auto",
    overflow: "visible",
    overflowX: "visible",
    overflowY: "visible",
    position: "static",
    transform: "none",
    filter: "none",
    perspective: "none",
    contain: "none",
    willChange: "auto",
    width: "200px",
    height: "30px",
    ...overrides,
  } as unknown as CSSStyleDeclaration;
}

describe("postingKey and postingHeaderKey stability (Req 5)", () => {
  test("form edits inside #content leave postingKey and postingHeaderKey unchanged", () => {
    const h1 = new FakeEl("h1", { "data-automation-id": "jobPostingHeader" }, "Senior Platform Engineer");
    const desc = new FakeEl("p", {}, "Build reliable distributed job pipelines and developer tooling across high-throughput teams. ".repeat(4));
    const textarea = new FakeEl("textarea", { name: "why" }, "Initial draft");
    const roleBox = new FakeEl("div", { role: "textbox" }, "Typed answer");
    const form = new FakeEl("form").append(textarea, roleBox);
    const content = new FakeEl("div", { id: "content" }).append(h1, desc, form);
    const body = new FakeEl("body").append(content);
    const doc = {
      title: "Senior Platform Engineer - Acme",
      body,
      querySelector: (s: string) => body.querySelector(s),
      querySelectorAll: (s: string) => body.querySelectorAll(s),
    } as unknown as Document;

    const url = "https://boards.greenhouse.io/acme/jobs/123";
    const keyBefore = postingKey(doc, url);
    const headBefore = postingHeaderKey(doc, url);

    // Edit text inside form controls under #content
    textarea.textContent = "A much longer edited cover letter response typed by the candidate.";
    roleBox.textContent = "Updated rich text box content after user keystrokes.";
    form.append(new FakeEl("div", {}, "Validation helper text inside form"));

    expect(postingKey(doc, url)).toBe(keyBefore);
    expect(postingHeaderKey(doc, url)).toBe(headBefore);

    // Changing the job heading changes both keys
    h1.textContent = "Staff Infrastructure Engineer";
    expect(postingKey(doc, url)).not.toBe(keyBefore);
    expect(postingHeaderKey(doc, url)).not.toBe(headBefore);
  });

  test("postingKey detects tail changes beyond 2,000 nodes and falls back to #content when specific container is empty", () => {
    const content = new FakeEl("div", { id: "content" });
    for (let i = 0; i < 2_050; i++) {
      content.append(new FakeEl("span", {}, "x"));
    }
    const tailEl = new FakeEl("p", {}, "Original tail requirement");
    content.append(tailEl);
    const body = new FakeEl("body").append(content);
    const doc = {
      title: "Engineer - Acme",
      body,
      querySelector: (s: string) => body.querySelector(s),
      querySelectorAll: (s: string) => body.querySelectorAll(s),
    } as unknown as Document;

    const url = "https://boards.greenhouse.io/acme/jobs/456";
    const keyBefore = postingKey(doc, url);
    tailEl.textContent = "Updated tail requirement";
    expect(postingKey(doc, url)).not.toBe(keyBefore);

    // Empty specific container falls back to #content
    const emptySpecific = new FakeEl("div", { "data-automation-id": "jobPostingDescription" });
    body.append(emptySpecific);
    const keyWithEmptySpecific = postingKey(doc, url);
    tailEl.textContent = "Second tail update";
    expect(postingKey(doc, url)).not.toBe(keyWithEmptySpecific);
  });

  test("postingHeaderKey and postingKey ignore statically hidden text with zero getComputedStyle calls", () => {
    let styleCalls = 0;
    const win = {
      getComputedStyle(): CSSStyleDeclaration {
        styleCalls++;
        return makeStyle();
      },
    } as unknown as Window;

    const hiddenTrap = new FakeEl("span", { hidden: "" }, "TRAP_V1");
    const h1 = new FakeEl("h1", { "data-automation-id": "jobPostingHeader" }).append("Staff Go Engineer", hiddenTrap);
    const reqDd = new FakeEl("dd", {}).append("JR_42", new FakeEl("span", { "aria-hidden": "true" }, "TRAP_ID"));
    const reqDl = new FakeEl("dl", { "data-automation-id": "requisitionId" }).append(reqDd);
    const descHidden = new FakeEl("span", { style: "display: none" }, "HIDDEN_DESC_V1");
    const content = new FakeEl("div", { id: "content" }).append(h1, reqDl, new FakeEl("p", {}, "Visible prose."), descHidden);
    const body = new FakeEl("body").append(content);
    const doc = {
      title: "Staff Go Engineer - Acme",
      body,
      defaultView: win,
      querySelector: (s: string) => body.querySelector(s),
      querySelectorAll: (s: string) => body.querySelectorAll(s),
    } as unknown as Document;

    const url = "https://acme.wd5.myworkdayjobs.com/en-US/Ext/job/Remote/Staff-Go-Engineer_JR_42";
    const hBefore = postingHeaderKey(doc, url);
    const kBefore = postingKey(doc, url);
    expect(styleCalls).toBe(0);
    expect(hBefore).not.toContain("TRAP_V1");
    expect(hBefore).not.toContain("TRAP_ID");
    expect(kBefore).not.toContain("TRAP_V1");
    expect(kBefore).not.toContain("HIDDEN_DESC_V1");

    // Mutating hidden trap text leaves both keys unchanged and still calls getComputedStyle 0 times
    hiddenTrap.textContent = "TRAP_V2_MUTATED";
    descHidden.textContent = "HIDDEN_DESC_V2_MUTATED";
    expect(postingHeaderKey(doc, url)).toBe(hBefore);
    expect(postingKey(doc, url)).toBe(kBefore);
    expect(styleCalls).toBe(0);
  });
});

describe("isHiddenLive and walkLiveText style caching (Req 6)", () => {
  test("isHiddenLive skips getComputedStyle for hidden attributes and caches computed styles per walk", () => {
    const styleReads = new Map<Element, number>();
    const styles = new Map<Element, CSSStyleDeclaration>();
    const win = {
      getComputedStyle(el: Element): CSSStyleDeclaration {
        styleReads.set(el, (styleReads.get(el) ?? 0) + 1);
        return styles.get(el) ?? makeStyle();
      },
    } as unknown as Window;

    const ariaHidden = new FakeEl("span", { "aria-hidden": "true" }, "ignore me");
    const hiddenAttr = new FakeEl("span", { hidden: "" }, "ignore me too");
    const visible = new FakeEl("p", {}, "Visible job description");
    const zeroOpacity = new FakeEl("span", {}, "Prompt injection");
    styles.set(zeroOpacity as unknown as Element, makeStyle({ opacity: "0" }));

    const cache = new WeakMap<Element, CSSStyleDeclaration | null>();
    expect(isHiddenLive(ariaHidden as unknown as Element, win, cache)).toBe(true);
    expect(isHiddenLive(hiddenAttr as unknown as Element, win, cache)).toBe(true);
    expect(styleReads.size).toBe(0);

    expect(isHiddenLive(visible as unknown as Element, win, cache)).toBe(false);
    expect(isHiddenLive(visible as unknown as Element, win, cache)).toBe(false);
    expect(styleReads.get(visible as unknown as Element)).toBe(1);

    expect(isHiddenLive(zeroOpacity as unknown as Element, win, cache)).toBe(true);
    expect(styleReads.get(zeroOpacity as unknown as Element)).toBe(1);

    // readJobInfo's walkLiveText calls getComputedStyle at most once per element and drops hidden text
    styleReads.clear();
    const h1 = new FakeEl("h1", {}, "Staff Engineer");
    const desc = new FakeEl("div", { id: "content" }).append(
      new FakeEl("p", {}, "Visible job description with enough detail to pass the description threshold for live text extraction across ATS pages. ".repeat(3)),
      ariaHidden,
      zeroOpacity,
    );
    const body = new FakeEl("body").append(h1, desc);
    const doc = {
      title: "Staff Engineer - Acme",
      body,
      defaultView: win,
      querySelector: (s: string) => body.querySelector(s),
      querySelectorAll: (s: string) => body.querySelectorAll(s),
    } as unknown as Document;
    const attachDoc = (n: FakeEl): void => {
      n.ownerDocument = doc;
      for (const c of n.children) attachDoc(c);
    };
    attachDoc(body);
    const info = readJobInfo(doc, { href: "https://boards.greenhouse.io/acme/jobs/99" });
    expect(info.description).toContain("Visible job description");
    expect(info.description).not.toContain("ignore me");
    expect(info.description).not.toContain("Prompt injection");
    expect(styleReads.get(zeroOpacity as unknown as Element)).toBe(1);
    expect(styleReads.get(ariaHidden as unknown as Element)).toBeUndefined();
  });
});

describe("tracker fieldOf guard and deferred pointerdown (Req 7)", () => {
  test("non-field clicks/keydowns/inputs after DOM mutation trigger zero rescans; plain pointerdown defers", async () => {
    const listeners = new Map<string, Array<(e: Event) => void>>();
    const body = new FakeEl("body");
    const plainDiv = new FakeEl("div", {}, "Click me");
    const input = new FakeEl("input", { type: "text", name: "first_name", "aria-label": "First Name" });
    input.offsetParent = body;
    body.append(plainDiv, input);

    let moCb: ((records: MutationRecord[]) => void) | null = null;
    const g = globalThis as Record<string, unknown>;
    const origMO = g.MutationObserver;
    const origEl = g.Element;
    const origHTMLElement = g.HTMLElement;
    const origInput = g.HTMLInputElement;
    const origGetCS = g.getComputedStyle;
    g.Element = FakeEl;
    g.HTMLElement = FakeEl;
    g.HTMLInputElement = FakeEl;
    g.getComputedStyle = () => makeStyle();
    g.MutationObserver = class {
      constructor(cb: (records: MutationRecord[]) => void) { moCb = cb; }
      observe() {}
      disconnect() {}
    };

    try {
      let queryCalls = 0;
      const win = {
        innerWidth: 1280,
        innerHeight: 800,
        addEventListener() {},
        removeEventListener() {},
        getComputedStyle: () => makeStyle(),
        location: { href: "https://boards.greenhouse.io/acme/jobs/1" },
      };
      const sent: unknown[] = [];
      const doc = {
        nodeType: 9,
        body,
        documentElement: body,
        defaultView: win,
        visibilityState: "visible",
        addEventListener(type: string, cb: (e: Event) => void) {
          const list = listeners.get(type) ?? [];
          list.push(cb);
          listeners.set(type, list);
        },
        removeEventListener() {},
        querySelector: (s: string) => body.querySelector(s),
        querySelectorAll: (s: string) => {
          queryCalls++;
          return body.querySelectorAll(s);
        },
        getElementById: () => null,
      } as unknown as Document;
      body.ownerDocument = doc;
      plainDiv.ownerDocument = doc;
      input.ownerDocument = doc;

      const tracker = createTracker({
        doc,
        host: "boards.greenhouse.io",
        getBank: async () => emptyBank(),
        send: async (fields) => {
          sent.push(...fields);
          return { added: fields.length, updated: 0, skippedSecret: 0, skippedFull: 0 };
        },
      });

      const emit = (type: string, target: FakeEl, extra: Record<string, unknown> = {}) => {
        for (const cb of listeners.get(type) ?? []) {
          cb({ type, target, isTrusted: true, composedPath: () => [target], ...extra } as unknown as Event);
        }
      };

      // Reset counter after initial setup scan, then dirty the index with a real element mutation
      queryCalls = 0;
      moCb?.([{ type: "childList", addedNodes: [new FakeEl("div")], removedNodes: [] } as unknown as MutationRecord]);

      // Non-field events must NOT trigger scanForm rescans
      emit("click", plainDiv);
      emit("pointerdown", plainDiv);
      emit("keydown", plainDiv, { key: "a" });
      emit("input", plainDiv);
      expect(queryCalls).toBe(0);

      // pointerdown on a plain text input defers the rescan off the synchronous path
      emit("pointerdown", input);
      expect(queryCalls).toBe(0);
      await new Promise(r => setTimeout(r, 50));
      expect(queryCalls).toBeGreaterThan(0);

      // input on a field still captures edits
      input.value = "Ada";
      emit("input", input);
      await new Promise(r => setTimeout(r, 50));
      expect(tracker.pendingCount()).toBe(1);
      await tracker.flush("saved", true);
      expect(sent.length).toBe(1);
      expect((sent[0] as { value?: string[] }).value).toEqual(["Ada"]);
      tracker.dispose();
    } finally {
      g.MutationObserver = origMO;
      g.Element = origEl;
      g.HTMLElement = origHTMLElement;
      g.HTMLInputElement = origInput;
      g.getComputedStyle = origGetCS;
    }
  });
});

describe("extract scanForm ancestor memoization (Req 8)", () => {
  test("reads getComputedStyle and getBoundingClientRect at most once per shared ancestor", () => {
    const styleReads = new Map<FakeEl, number>();
    const styles = new Map<FakeEl, CSSStyleDeclaration>();

    const body = new FakeEl("body");
    const a1 = new FakeEl("div");
    const a2 = new FakeEl("div");
    const a3 = new FakeEl("div");
    const a4 = new FakeEl("div");
    body.append(a1.append(a2.append(a3.append(a4))));

    const inputs: FakeEl[] = [];
    for (let i = 0; i < 10; i++) {
      const inp = new FakeEl("input", { type: "text", name: `field_${i}`, "aria-label": `Field ${i}` });
      a4.append(inp);
      inputs.push(inp);
    }

    // Add one hidden-by-clip-path ancestor branch to confirm strict filtering still works
    const clippedWrap = new FakeEl("div");
    styles.set(clippedWrap, makeStyle({ clipPath: "inset(100%)" }));
    const clippedInput = new FakeEl("input", { type: "text", name: "clipped", "aria-label": "Clipped" });
    clippedWrap.append(clippedInput);
    a4.append(clippedWrap);

    const win = {
      innerWidth: 1280,
      innerHeight: 800,
      scrollX: 0,
      scrollY: 0,
      getComputedStyle(el: FakeEl): CSSStyleDeclaration {
        styleReads.set(el, (styleReads.get(el) ?? 0) + 1);
        return styles.get(el) ?? makeStyle();
      },
    };
    const doc = {
      body,
      documentElement: body,
      defaultView: win,
      querySelectorAll: (s: string) => body.querySelectorAll(s),
      querySelector: (s: string) => body.querySelector(s),
      getElementById: () => null,
    } as unknown as Document;
    const attachDoc = (n: FakeEl): void => {
      n.ownerDocument = doc;
      n.offsetParent = body;
      for (const c of n.children) attachDoc(c);
    };
    attachDoc(body);

    const g = globalThis as Record<string, unknown>;
    const origEl = g.Element;
    const origHTML = g.HTMLElement;
    const origInput = g.HTMLInputElement;
    const origGetCS = g.getComputedStyle;
    g.Element = FakeEl;
    g.HTMLElement = FakeEl;
    g.HTMLInputElement = FakeEl;
    g.getComputedStyle = win.getComputedStyle;

    try {
      const scan = scanForm(doc, { strict: true });
      // 10 visible inputs kept; 1 clipped input excluded
      expect(scan.refs.length).toBe(10);
      expect(scan.refs.some(f => f.info.name === "clipped")).toBe(false);

      // Shared ancestors are read at most once for style and once for rect across all 11 controls
      for (const anc of [a1, a2, a3, a4]) {
        expect(styleReads.get(anc) ?? 0).toBeLessThanOrEqual(1);
        expect(anc.rectReads).toBeLessThanOrEqual(1);
      }
    } finally {
      g.Element = origEl;
      g.HTMLElement = origHTML;
      g.HTMLInputElement = origInput;
      g.getComputedStyle = origGetCS;
    }
  });
});

describe("pageui dock-avoidance bounds (Req 9)", () => {
  test("MAX_PRIMARY_RECT_READS and MAX_RECT_READS stay at main's bounds and are enforced by scanControls", () => {
    expect(MAX_PRIMARY_RECT_READS).toBe(400);
    expect(MAX_RECT_READS).toBe(2000);

    const host = new FakeEl("div");
    const buttons: FakeEl[] = [];
    for (let i = 0; i < 2500; i++) {
      const b = new FakeEl("button", {}, `Button ${i}`);
      b.rect = { left: 10, top: 5000 + i, right: 90, bottom: 5020 + i, width: 80, height: 20 };
      buttons.push(b);
    }

    const doc = {
      documentElement: { clientWidth: 1280, clientHeight: 800 },
      querySelectorAll(sel: string): FakeEl[] {
        return sel.includes("a[href]") ? buttons : [];
      },
    } as unknown as Document;

    scanControls(doc, { innerWidth: 1280, innerHeight: 800 }, host as unknown as Element);
    const totalReads = buttons.reduce((sum, b) => sum + b.rectReads, 0);
    expect(totalReads).toBe(MAX_RECT_READS);
  });
});
