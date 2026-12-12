import { describe, expect, test } from "bun:test";
import { MAX_WIDGET_DEPTH, hasHiddenOrDisabledAncestor, uploadSeen, uploadWidget } from "../src/wdupload";

class Node {
  nodeType = 1;
  parentElement: Node | null = null;
  children: Node[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  isConnected = true;
  rendered = true;
  rect = { width: 100, height: 32 };
  disabled = false;
  inert = false;
  labels?: Node[];
  constructor(public ownerDocument: Doc, public localName: string, public text = "") {}
  get id(): string { return this.attrs["id"] ?? ""; }
  set id(v: string) { this.attrs["id"] = v; }
  get type(): string { return this.attrs["type"] ?? (this.localName === "input" ? "text" : ""); }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  append(...kids: Node[]): this {
    for (const c of kids) {
      c.parentElement = this;
      this.children.push(c);
    }
    return this;
  }
  getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
  setAttribute(k: string, v: string): void { this.attrs[k] = v; }
  hasAttribute(k: string): boolean { return k in this.attrs; }
  contains(other: Node): boolean {
    for (let n: Node | null = other; n; n = n.parentElement) if (n === this) return true;
    return false;
  }
  getRootNode(): Doc { return this.ownerDocument; }
  getClientRects(): unknown[] { return this.rendered ? [this.rect] : []; }
  getBoundingClientRect(): { width: number; height: number } { return this.rendered ? this.rect : { width: 0, height: 0 }; }
  matches(sel: string): boolean {
    return sel.split(",").map(s => s.trim()).some(part => matchSimple(this, part));
  }
  closest(sel: string): Node | null {
    for (let n: Node | null = this; n; n = n.parentElement) if (n.matches(sel)) return n;
    return null;
  }
  querySelector(sel: string): Node | null { return this.querySelectorAll(sel)[0] ?? null; }
  querySelectorAll(sel: string): Node[] {
    const out: Node[] = [];
    const walk = (n: Node): void => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

function matchSimple(n: Node, part: string): boolean {
  if (part === "[tabindex]:not([tabindex='-1'])") {
    return n.hasAttribute("tabindex") && n.getAttribute("tabindex") !== "-1";
  }
  const tagMatch = /^([a-z]+)/i.exec(part);
  if (tagMatch && n.localName !== tagMatch[1]!.toLowerCase()) return false;
  const attrRe = /\[([a-z-]+)(?:=(['"]?)([^'"\]]*)\2)?\]/gi;
  let m: RegExpExecArray | null;
  while ((m = attrRe.exec(part)) !== null) {
    const [, key, , val] = m;
    if (val === undefined) {
      if (!n.hasAttribute(key!)) return false;
    } else if (n.getAttribute(key!) !== val) {
      return false;
    }
  }
  return true;
}

class Doc {
  nodeType = 9;
  body: Node;
  defaultView = {
    getComputedStyle: (n: Node) => ({
      display: n.style.display ?? (n.hasAttribute("hidden") ? "none" : "block"),
      visibility: n.style.visibility ?? "visible",
      opacity: n.style.opacity ?? "1",
      clip: n.style.clip ?? "auto",
      clipPath: n.style.clipPath ?? "none",
      overflow: n.style.overflow ?? "visible",
    }),
  };
  constructor() { this.body = new Node(this, "body"); }
  el(tag: string, attrs: Record<string, string> = {}, text = ""): Node {
    const n = new Node(this, tag, text);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  }
  querySelectorAll(sel: string): Node[] { return this.body.querySelectorAll(sel); }
}

function fileInput(doc: Doc, attrs: Record<string, string> = {}, rendered = false): Node {
  const inp = doc.el("input", { type: "file", ...attrs });
  inp.rendered = rendered;
  if (!rendered) inp.style.display = "none";
  return inp;
}

describe("platform-agnostic uploadWidget detector", () => {
  test("Greenhouse: visually-hidden label + hidden input beside visible Attach button resolves to role=group", () => {
    const doc = new Doc();
    const group = doc.el("div", { role: "group", class: "file-upload" });
    const wrapper = doc.el("div", { class: "file-upload__wrapper" });
    const btnContainer = doc.el("div", { class: "button-container" });
    const secBtn = doc.el("div", { class: "secondary-button" });
    const inner = doc.el("div");
    const btn = doc.el("button", { type: "button", class: "btn" }, "Attach");
    const hiddenLabel = doc.el("label", { for: "resume", class: "visually-hidden" }, "Attach");
    hiddenLabel.rect = { width: 1, height: 1 };
    hiddenLabel.style.overflow = "hidden";
    hiddenLabel.style.clip = "rect(0px, 0px, 0px, 0px)";
    const inp = fileInput(doc, { id: "resume", class: "visually-hidden" }, false);
    inp.labels = [hiddenLabel];
    inner.append(btn, hiddenLabel, inp);
    secBtn.append(inner);
    btnContainer.append(secBtn);
    wrapper.append(btnContainer);
    group.append(wrapper);
    doc.body.append(group);

    expect(uploadWidget(inp as unknown as Element)).toBe(group as unknown as HTMLElement);
    expect(uploadSeen(inp as unknown as Element)).toBe(true);
  });

  test("Ashby: display:none + aria-hidden + tabindex=-1 behind Upload File button or dropzone", () => {
    const doc = new Doc();
    const box = doc.el("div", { class: "ashby-upload-box" });
    const btn = doc.el("button", { type: "button" }, "Upload File");
    const inp = fileInput(doc, { "aria-hidden": "true", tabindex: "-1" }, false);
    box.append(btn, inp);
    doc.body.append(box);

    expect(uploadWidget(inp as unknown as Element)).toBe(box as unknown as HTMLElement);
    expect(uploadSeen(inp as unknown as Element)).toBe(true);

    const drop = doc.el("div", { role: "button", tabindex: "0" }, "Drag and drop your resume here");
    const inp2 = fileInput(doc, { "aria-hidden": "true", tabindex: "-1" }, false);
    drop.append(inp2);
    doc.body.append(drop);
    expect(uploadWidget(inp2 as unknown as Element)).toBe(drop as unknown as HTMLElement);
  });

  test("Lever: visibility:hidden input inside visible anchor trigger", () => {
    const doc = new Doc();
    const link = doc.el("a", { class: "application-file-input", href: "#" }, "Attach Resume/CV");
    const inp = fileInput(doc, { name: "resume" }, true);
    inp.style.visibility = "hidden";
    link.append(inp);
    doc.body.append(link);

    expect(uploadWidget(inp as unknown as Element)).toBe(link as unknown as HTMLElement);
    expect(uploadSeen(inp as unknown as Element)).toBe(true);
  });

  test("iCIMS: visibility:hidden input with visible associated <label>", () => {
    const doc = new Doc();
    const wrap = doc.el("div", { class: "icims-upload" });
    const lab = doc.el("label", { for: "icims-resume" }, "Upload from Computer");
    const inp = fileInput(doc, { id: "icims-resume" }, true);
    inp.style.visibility = "hidden";
    inp.labels = [lab];
    wrap.append(lab, inp);
    doc.body.append(wrap);

    expect(uploadWidget(inp as unknown as Element)).toBe(lab as unknown as HTMLElement);
    expect(uploadSeen(inp as unknown as Element)).toBe(true);
  });

  test("SuccessFactors: aria-hidden + tabindex=-1 behind Browse button", () => {
    const doc = new Doc();
    const wrap = doc.el("div", { class: "sf-upload" });
    const btn = doc.el("button", { type: "button", "aria-label": "Upload Resume" }, "Browse");
    const inp = fileInput(doc, { "aria-hidden": "true", tabindex: "-1" }, false);
    wrap.append(btn, inp);
    doc.body.append(wrap);

    expect(uploadWidget(inp as unknown as Element)).toBe(wrap as unknown as HTMLElement);
  });

  test("Workday: explicit data-automation-id container is recognized", () => {
    const doc = new Doc();
    const group = doc.el("div", { role: "group", "aria-labelledby": "Resume/CV-section" });
    const wd = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
    const pick = doc.el("button", { type: "button", "data-automation-id": "select-files" }, "Select files");
    const inp = fileInput(doc, { "data-automation-id": "file-upload-input-ref" }, false);
    wd.append(pick, inp);
    group.append(wd);
    doc.body.append(group);

    expect(uploadWidget(inp as unknown as Element)).toBe(group as unknown as HTMLElement);
    expect(uploadSeen(inp as unknown as Element)).toBe(true);
  });

  test("excludes disabled inputs, disabled fieldsets, inert subtrees, and hidden ancestors", () => {
    // disabled input
    {
      const doc = new Doc();
      const wrap = doc.el("div");
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, { disabled: "" }, false);
      inp.disabled = true;
      wrap.append(btn, inp);
      doc.body.append(wrap);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // disabled fieldset
    {
      const doc = new Doc();
      const fs = doc.el("fieldset", { disabled: "" });
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, {}, false);
      fs.append(btn, inp);
      doc.body.append(fs);
      expect(hasHiddenOrDisabledAncestor(inp as unknown as Element)).toBe(true);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // inert subtree
    {
      const doc = new Doc();
      const modal = doc.el("div", { inert: "" });
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, {}, false);
      modal.append(btn, inp);
      doc.body.append(modal);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // display:none ancestor (closed modal)
    {
      const doc = new Doc();
      const modal = doc.el("div", { class: "modal" });
      modal.style.display = "none";
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, {}, false);
      modal.append(btn, inp);
      doc.body.append(modal);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // visibility:hidden ancestor
    {
      const doc = new Doc();
      const sec = doc.el("div");
      sec.style.visibility = "hidden";
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, {}, false);
      sec.append(btn, inp);
      doc.body.append(sec);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // aria-hidden="true" ancestor
    {
      const doc = new Doc();
      const sec = doc.el("div", { "aria-hidden": "true" });
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, {}, false);
      sec.append(btn, inp);
      doc.body.append(sec);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // hidden attribute ancestor (inactive tab)
    {
      const doc = new Doc();
      const tab = doc.el("div", { role: "tabpanel", hidden: "" });
      const btn = doc.el("button", { type: "button" }, "Upload");
      const inp = fileInput(doc, {}, false);
      tab.append(btn, inp);
      doc.body.append(tab);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
  });

  test("stops at form boundaries, multi-file containers, and MAX_WIDGET_DEPTH", () => {
    // form boundary
    {
      const doc = new Doc();
      const form = doc.el("form");
      const btn = doc.el("button", { type: "button" }, "Attach");
      const inp = fileInput(doc, {}, false);
      form.append(btn, inp);
      doc.body.append(form);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // multi-file container: one visible button must not expose an unrelated hidden input
    {
      const doc = new Doc();
      const section = doc.el("div", { class: "uploads" });
      const box1 = doc.el("div");
      const btn1 = doc.el("button", { type: "button" }, "Upload Resume");
      const inp1 = fileInput(doc, { id: "r1" }, false);
      box1.append(btn1, inp1);
      const stray = fileInput(doc, { id: "stray" }, false);
      section.append(box1, stray);
      doc.body.append(section);
      expect(uploadWidget(inp1 as unknown as Element)).toBe(box1 as unknown as HTMLElement);
      expect(uploadWidget(stray as unknown as Element)).toBeNull();
    }
    // depth > MAX_WIDGET_DEPTH (5)
    {
      const doc = new Doc();
      const outer = doc.el("div");
      const btn = doc.el("button", { type: "button" }, "Upload");
      let cur = outer;
      for (let i = 0; i < MAX_WIDGET_DEPTH; i++) {
        const next = doc.el("div");
        cur.append(next);
        cur = next;
      }
      const inp = fileInput(doc, {}, false);
      cur.append(inp);
      outer.append(btn);
      doc.body.append(outer);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
    // unrelated submit button or external link does not expose a hidden file input
    {
      const doc = new Doc();
      const wrap = doc.el("div");
      const submit = doc.el("button", { type: "submit" }, "Submit application");
      const help = doc.el("a", { href: "https://example.com/privacy" }, "Privacy policy");
      const inp = fileInput(doc, {}, false);
      wrap.append(submit, help, inp);
      doc.body.append(wrap);
      expect(uploadWidget(inp as unknown as Element)).toBeNull();
    }
  });
});

describe("uploadWidget: a form's submit button is never an upload trigger", () => {
  const build = (btnAttrs: Record<string, string>, inForm: boolean) => {
    const doc = new Doc();
    const field = doc.el("div", { class: "field" });
    const btn = doc.el("button", btnAttrs, "Upload application");
    const inp = fileInput(doc, {}, false);
    field.append(btn, inp);
    if (inForm) doc.body.append(doc.el("form").append(field));
    else doc.body.append(field);
    return { inp, field };
  };

  test("a button with no type, or an invalid one, inside a form submits it: the dormant input stays out", () => {
    expect(uploadWidget(build({}, true).inp as unknown as Element)).toBeNull();
    expect(uploadWidget(build({ type: "bogus" }, true).inp as unknown as Element)).toBeNull();
    expect(uploadWidget(build({ type: "submit" }, true).inp as unknown as Element)).toBeNull();
    expect(uploadWidget(build({ type: "reset" }, false).inp as unknown as Element)).toBeNull();
  });

  test("an explicit type=button upload control stays eligible, in or out of a form", () => {
    const a = build({ type: "button" }, true);
    expect(uploadWidget(a.inp as unknown as Element)).toBe(a.field as unknown as HTMLElement);
    const b = build({}, false);
    expect(uploadWidget(b.inp as unknown as Element)).toBe(b.field as unknown as HTMLElement);
  });
});
