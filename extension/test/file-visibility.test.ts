// Unit tests for generalized file-input ancestor visibility passthrough and requiredProxy exemption (extract.ts).
import { describe, expect, test } from "bun:test";
import { scanForm, visibleForCapture } from "../src/extract";

type StyleProps = {
  display?: string;
  visibility?: string;
  overflowX?: string;
  overflowY?: string;
  position?: string;
  clipPath?: string;
  transform?: string;
  translate?: string;
};

interface MockEl {
  nodeType: number;
  localName: string;
  id: string;
  name: string;
  type: string;
  disabled: boolean;
  readOnly: boolean;
  required: boolean;
  tabIndex: number;
  value: string;
  isConnected: boolean;
  parentElement: MockEl | null;
  children: MockEl[];
  attrs: Record<string, string>;
  rects: unknown[];
  style: StyleProps;
  textContent: string;
  ownerDocument: MockDoc;
  shadowRoot: null;
  labels: MockEl[];
  getAttribute(k: string): string | null;
  hasAttribute(k: string): boolean;
  getRootNode(): MockDoc;
  getClientRects(): unknown[];
  getBoundingClientRect(): { left: number; top: number; right: number; bottom: number; width: number; height: number };
  checkVisibility?: () => boolean;
  matches(sel: string): boolean;
  closest(sel: string): MockEl | null;
  querySelector(sel: string): MockEl | null;
  querySelectorAll(sel: string): MockEl[];
  append(...kids: MockEl[]): void;
}

interface MockDoc {
  nodeType: number;
  body: MockEl;
  documentElement: MockEl;
  defaultView: {
    scrollX: number;
    scrollY: number;
    getComputedStyle(el: MockEl): Required<StyleProps>;
  };
  getElementById(id: string): MockEl | null;
  querySelectorAll(sel: string): MockEl[];
  createTreeWalker(root: MockEl): { nextNode(): null };
}

function makeDoc(): MockDoc {
  const doc = {
    nodeType: 9,
    body: null as unknown as MockEl,
    documentElement: null as unknown as MockEl,
    defaultView: {
      scrollX: 0,
      scrollY: 0,
      getComputedStyle(el: MockEl): Required<StyleProps> {
        return {
          display: el.style.display ?? "block",
          visibility: el.style.visibility ?? "visible",
          overflowX: el.style.overflowX ?? "visible",
          overflowY: el.style.overflowY ?? "visible",
          position: el.style.position ?? "static",
          clipPath: el.style.clipPath ?? "none",
          transform: el.style.transform ?? "none",
          translate: el.style.translate ?? "none",
        };
      },
    },
    getElementById(id: string): MockEl | null {
      return doc.body.querySelectorAll("*").find(n => n.id === id) ?? null;
    },
    querySelectorAll(sel: string): MockEl[] {
      return doc.body.querySelectorAll(sel);
    },
    createTreeWalker(): { nextNode(): null } {
      return { nextNode: () => null };
    },
  };
  doc.documentElement = makeEl(doc, "html");
  doc.body = makeEl(doc, "body");
  doc.documentElement.append(doc.body);
  return doc;
}

function matchesSimple(el: MockEl, sel: string): boolean {
  if (sel === "*") return true;
  for (const part of sel.split(",").map(s => s.trim())) {
    if (part === el.localName) return true;
    const attrEq = /^\[([a-z-]+)=(?:'([^']*)'|"([^"]*)"|([^\]]+))\]$/.exec(part);
    if (attrEq) {
      const val = attrEq[2] ?? attrEq[3] ?? attrEq[4] ?? "";
      if (el.getAttribute(attrEq[1]!) === val) return true;
    }
    const attrHas = /^\[([a-z-]+)\]$/.exec(part);
    if (attrHas && el.hasAttribute(attrHas[1]!)) return true;
  }
  return false;
}

function makeEl(
  doc: MockDoc,
  localName: string,
  opts: {
    id?: string;
    name?: string;
    type?: string;
    disabled?: boolean;
    tabIndex?: number;
    attrs?: Record<string, string>;
    rects?: unknown[];
    style?: StyleProps;
    text?: string;
  } = {},
): MockEl {
  const attrs = { ...(opts.attrs ?? {}) };
  if (opts.id) attrs["id"] = opts.id;
  if (opts.name) attrs["name"] = opts.name;
  const el: MockEl = {
    nodeType: 1,
    localName,
    id: opts.id ?? "",
    name: opts.name ?? "",
    type: opts.type ?? (localName === "input" ? "text" : ""),
    disabled: opts.disabled ?? false,
    readOnly: false,
    required: false,
    tabIndex: opts.tabIndex ?? 0,
    value: "",
    isConnected: true,
    parentElement: null,
    children: [],
    attrs,
    rects: opts.rects ?? [{}],
    style: opts.style ?? {},
    textContent: opts.text ?? "",
    ownerDocument: doc,
    shadowRoot: null,
    labels: [],
    getAttribute(k: string): string | null { return this.attrs[k] ?? null; },
    hasAttribute(k: string): boolean { return Object.prototype.hasOwnProperty.call(this.attrs, k); },
    getRootNode(): MockDoc { return this.ownerDocument; },
    getClientRects(): unknown[] {
      // Mirrors browser layout: any display:none ancestor clears client rects on descendants.
      for (let cur: MockEl | null = this; cur; cur = cur.parentElement) {
        if (cur.style.display === "none") return [];
      }
      return this.rects;
    },
    getBoundingClientRect() {
      const has = this.getClientRects().length > 0;
      return has ? { left: 10, top: 10, right: 110, bottom: 40, width: 100, height: 30 } : { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
    },
    checkVisibility() {
      return this.getClientRects().length > 0 && this.style.visibility !== "hidden";
    },
    matches(sel: string): boolean { return matchesSimple(this, sel); },
    closest(sel: string): MockEl | null {
      for (let cur: MockEl | null = this; cur; cur = cur.parentElement) {
        if (cur.matches(sel)) return cur;
      }
      return null;
    },
    querySelector(sel: string): MockEl | null { return this.querySelectorAll(sel)[0] ?? null; },
    querySelectorAll(sel: string): MockEl[] {
      const out: MockEl[] = [];
      const walk = (node: MockEl): void => {
        for (const c of node.children) {
          if (c.matches(sel)) out.push(c);
          walk(c);
        }
      };
      walk(this);
      return out;
    },
    append(...kids: MockEl[]): void {
      for (const k of kids) {
        k.parentElement = this;
        this.children.push(k);
      }
    },
  };
  return el;
}

describe("file-input ancestor visibility passthrough", () => {
  test("allows display:none file input inside a visible wrapper (1, 2, and 3 levels up)", () => {
    for (const depth of [1, 2, 3]) {
      const doc = makeDoc();
      const visibleWrapper = makeEl(doc, "div");
      doc.body.append(visibleWrapper);
      let cur = visibleWrapper;
      for (let i = 1; i < depth; i++) {
        // Intermediate wrapper with zero rects (e.g. inline/collapsed) but not display:none.
        const mid = makeEl(doc, "div", { rects: [] });
        cur.append(mid);
        cur = mid;
      }
      const file = makeEl(doc, "input", {
        id: "resume",
        type: "file",
        attrs: { "aria-label": "Resume/CV" },
        style: { display: "none" },
        rects: [],
      });
      cur.append(file);

      const refs = scanForm(doc as unknown as Document).refs;
      expect(refs.length, `depth=${depth}`).toBe(1);
      expect(refs[0]!.info.kind).toBe("file");
      expect(refs[0]!.info.label).toBe("Resume/CV");
      // Strict capture visibility must still reject hidden file inputs.
      expect(visibleForCapture(file as unknown as HTMLElement)).toBe(false);
    }
  });

  test("rejects hidden file input when visible ancestor is more than 3 levels up", () => {
    const doc = makeDoc();
    const visibleWrapper = makeEl(doc, "div");
    doc.body.append(visibleWrapper);
    let cur = visibleWrapper;
    for (let i = 0; i < 3; i++) {
      const mid = makeEl(doc, "div", { rects: [] });
      cur.append(mid);
      cur = mid;
    }
    const file = makeEl(doc, "input", {
      id: "resume",
      type: "file",
      attrs: { "aria-label": "Resume/CV" },
      style: { display: "none" },
      rects: [],
    });
    cur.append(file);

    expect(scanForm(doc as unknown as Document).refs).toHaveLength(0);
  });

  test("allows visibility:hidden file input inside a visible wrapper", () => {
    const doc = makeDoc();
    const wrapper = makeEl(doc, "div");
    const file = makeEl(doc, "input", {
      id: "resume",
      type: "file",
      attrs: { "aria-label": "Resume" },
      style: { visibility: "hidden" },
    });
    wrapper.append(file);
    doc.body.append(wrapper);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs).toHaveLength(1);
    expect(refs[0]!.info.kind).toBe("file");
    expect(refs[0]!.info.label).toBe("Resume");
    expect(visibleForCapture(file as unknown as HTMLElement)).toBe(false);
  });

  test("allows file input with aria-hidden=true and tabindex=-1 inside a visible wrapper", () => {
    const doc = makeDoc();
    const wrapper = makeEl(doc, "div");
    const file = makeEl(doc, "input", {
      id: "resume",
      type: "file",
      tabIndex: -1,
      attrs: { "aria-hidden": "true", "aria-label": "Resume" },
      style: { display: "none" },
      rects: [],
    });
    wrapper.append(file);
    doc.body.append(wrapper);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs).toHaveLength(1);
    expect(refs[0]!.info.kind).toBe("file");
    expect(refs[0]!.info.label).toBe("Resume");
  });

  test("rejects hidden file input inside a display:none wrapper or section", () => {
    const doc = makeDoc();
    const form = makeEl(doc, "form");
    const hiddenSection = makeEl(doc, "section", { style: { display: "none" } });
    const inner = makeEl(doc, "div");
    const file = makeEl(doc, "input", {
      id: "resume",
      type: "file",
      attrs: { "aria-label": "Resume" },
      style: { display: "none" },
      rects: [],
    });
    inner.append(file);
    hiddenSection.append(inner);
    form.append(hiddenSection);
    doc.body.append(form);

    expect(scanForm(doc as unknown as Document).refs).toHaveLength(0);
  });

  test("rejects disabled or aria-disabled hidden file input inside a visible wrapper", () => {
    const doc = makeDoc();
    const wrapper = makeEl(doc, "div");
    const disabledFile = makeEl(doc, "input", {
      id: "resume1",
      type: "file",
      disabled: true,
      attrs: { "aria-label": "Resume" },
      style: { display: "none" },
      rects: [],
    });
    const ariaDisabledFile = makeEl(doc, "input", {
      id: "resume2",
      type: "file",
      attrs: { "aria-label": "Resume", "aria-disabled": "true" },
      style: { visibility: "hidden" },
    });
    wrapper.append(disabledFile, ariaDisabledFile);
    doc.body.append(wrapper);

    expect(scanForm(doc as unknown as Document).refs).toHaveLength(0);
  });

  test("rejects stray hidden file input appended directly to document.body", () => {
    const doc = makeDoc();
    const stray = makeEl(doc, "input", {
      id: "stray",
      type: "file",
      attrs: { "aria-label": "Resume" },
      style: { display: "none" },
      rects: [],
    });
    doc.body.append(stray);

    expect(scanForm(doc as unknown as Document).refs).toHaveLength(0);
  });

  test("still rejects hidden non-file text inputs and aria-hidden proxy text inputs", () => {
    const doc = makeDoc();
    const wrapper = makeEl(doc, "div");
    const hiddenText = makeEl(doc, "input", {
      id: "t1",
      type: "text",
      attrs: { "aria-label": "Hidden text" },
      style: { display: "none" },
      rects: [],
    });
    const visHiddenText = makeEl(doc, "input", {
      id: "t2",
      type: "text",
      attrs: { "aria-label": "Vis hidden text" },
      style: { visibility: "hidden" },
    });
    const proxyText = makeEl(doc, "input", {
      id: "t3",
      type: "text",
      tabIndex: -1,
      attrs: { "aria-hidden": "true", "aria-label": "Required proxy" },
    });
    wrapper.append(hiddenText, visHiddenText, proxyText);
    doc.body.append(wrapper);

    expect(scanForm(doc as unknown as Document).refs).toHaveLength(0);
  });
});
