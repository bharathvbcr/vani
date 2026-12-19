import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  DIAG_CHUNK_BYTES,
  MAX_DIAG_PAYLOAD_BYTES,
  buildFieldInventory,
  chunkDiagnosticPayload,
  prestripDocument,
} from "../src/diagcapture";

interface MockAttr { name: string; value: string }

class MockNode {
  nodeType: number;
  parentNode: MockNode | null = null;
  childNodes: MockNode[] = [];
  private _text = "";
  constructor(nodeType: number, text = "") {
    this.nodeType = nodeType;
    this._text = text;
  }
  get textContent(): string {
    if (this.nodeType === 3 || this.nodeType === 8) return this._text;
    return this.childNodes.map(c => c.textContent).join("");
  }
  set textContent(v: string) {
    if (this.nodeType === 3 || this.nodeType === 8) {
      this._text = v;
    } else {
      this.childNodes = v ? [new MockNode(3, v)] : [];
      for (const c of this.childNodes) c.parentNode = this;
    }
  }
  appendChild(c: MockNode): MockNode {
    c.parentNode = this;
    this.childNodes.push(c);
    return c;
  }
  removeChild(c: MockNode): MockNode {
    const idx = this.childNodes.indexOf(c);
    if (idx >= 0) this.childNodes.splice(idx, 1);
    c.parentNode = null;
    return c;
  }
  remove(): void {
    this.parentNode?.removeChild(this);
  }
  cloneNode(deep = false): MockNode {
    const copy = new MockNode(this.nodeType, this._text);
    if (deep) for (const c of this.childNodes) copy.appendChild(c.cloneNode(true));
    return copy;
  }
}

class MockEl extends MockNode {
  tagName: string;
  attrs: Map<string, string>;
  value = "";
  defaultValue = "";
  checked = false;
  defaultChecked = false;
  selected = false;
  defaultSelected = false;
  ownerDocument: { createTreeWalker(root: MockNode, what: number): { nextNode(): MockNode | null } } | null = null;

  constructor(tag: string, attrs: Record<string, string> = {}, children: MockNode[] = []) {
    super(1);
    this.tagName = tag.toUpperCase();
    this.attrs = new Map(Object.entries(attrs));
    if ("value" in attrs) this.value = this.defaultValue = attrs.value!;
    if ("checked" in attrs) this.checked = this.defaultChecked = true;
    if ("selected" in attrs) this.selected = this.defaultSelected = true;
    for (const c of children) this.appendChild(c);
  }
  get attributes(): MockAttr[] {
    return [...this.attrs.entries()].map(([name, value]) => ({ name, value }));
  }
  getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
  removeAttribute(k: string): void { this.attrs.delete(k); }
  override cloneNode(deep = false): MockEl {
    const copy = new MockEl(this.tagName.toLowerCase(), Object.fromEntries(this.attrs.entries()));
    copy.value = this.value;
    copy.defaultValue = this.defaultValue;
    copy.checked = this.checked;
    copy.defaultChecked = this.defaultChecked;
    copy.selected = this.selected;
    copy.defaultSelected = this.defaultSelected;
    copy.ownerDocument = this.ownerDocument;
    if (deep) for (const c of this.childNodes) copy.appendChild(c.cloneNode(true));
    return copy;
  }
  private descendants(): MockEl[] {
    const out: MockEl[] = [];
    const walk = (n: MockNode) => {
      for (const c of n.childNodes) {
        if (c instanceof MockEl) { out.push(c); walk(c); }
      }
    };
    walk(this);
    return out;
  }
  querySelectorAll(sel: string): MockEl[] {
    const all = this.descendants();
    if (sel === "*") return all;
    const parts = sel.split(",").map(s => s.trim());
    return all.filter(el => parts.some(p => matchesSimple(el, p)));
  }
  get outerHTML(): string {
    const tag = this.tagName.toLowerCase();
    const attrStr = [...this.attrs.entries()].map(([k, v]) => ` ${k}="${v}"`).join("");
    const inner = this.childNodes.map(c => {
      if (c instanceof MockEl) return c.outerHTML;
      if (c.nodeType === 8) return `<!--${c.textContent}-->`;
      return c.textContent;
    }).join("");
    return `<${tag}${attrStr}>${inner}</${tag}>`;
  }
}

function matchesSimple(el: MockEl, sel: string): boolean {
  const tag = el.tagName.toLowerCase();
  if (/^[a-z]+$/.test(sel)) return tag === sel;
  if (sel === "[data-automation-id='selectedItem']") return el.getAttribute("data-automation-id") === "selectedItem";
  if (sel === "[data-automation-id='selectedItemList'] li") {
    return tag === "li" && (el.parentNode instanceof MockEl) && el.parentNode.getAttribute("data-automation-id") === "selectedItemList";
  }
  if (sel === "button[aria-haspopup='listbox']") return tag === "button" && el.getAttribute("aria-haspopup") === "listbox";
  if (sel === "[role='combobox']") return el.getAttribute("role") === "combobox";
  if (sel === "[role='option'][aria-selected='true']") return el.getAttribute("role") === "option" && el.getAttribute("aria-selected") === "true";
  return false;
}

function makeDoc(root: MockEl): Document {
  const doc = {
    documentElement: root,
    createTreeWalker(start: MockNode, what: number) {
      const nodes: MockNode[] = [];
      const walk = (n: MockNode) => {
        for (const c of n.childNodes) {
          if (what === 128 && c.nodeType === 8) nodes.push(c);
          walk(c);
        }
      };
      walk(start);
      let idx = 0;
      return { nextNode: () => (idx < nodes.length ? nodes[idx++]! : null) };
    },
  };
  const setOwner = (n: MockNode) => {
    if (n instanceof MockEl) n.ownerDocument = doc;
    for (const c of n.childNodes) setOwner(c);
  };
  setOwner(root);
  return doc as unknown as Document;
}

describe("prestripDocument", () => {
  test("strips scripts, comments, handlers, values, selections, and choice button text without mutating live DOM", () => {
    const input = new MockEl("input", { id: "first", name: "firstName", value: "Alex", onclick: "track()" });
    const area = new MockEl("textarea", { id: "bio" }, [new MockNode(3, "My private cover note")]);
    const opt = new MockEl("option", { value: "MS", selected: "" }, [new MockNode(3, "Master of Science")]);
    const chk = new MockEl("input", { id: "agree", type: "checkbox", checked: "", "aria-checked": "true" });
    const btn = new MockEl("button", { id: "country", "aria-haspopup": "listbox", "data-automation-id": "countryDropdown" }, [
      new MockNode(3, "United States of America"),
    ]);
    const chipList = new MockEl("ul", { "data-automation-id": "selectedItemList" }, [
      new MockEl("li", { "data-automation-id": "selectedItem" }, [new MockNode(3, "Private Selected Chip")]),
    ]);
    const form = new MockEl("form", { action: "javascript:alert(1)" }, [
      new MockEl("label", { for: "first" }, [new MockNode(3, "First Name")]),
      input,
      area,
      new MockEl("select", { id: "degree" }, [opt]),
      chk,
      btn,
      chipList,
      new MockEl("iframe", { src: "https://tracker.example.test" }),
    ]);
    const body = new MockEl("body", { onload: "evil()" }, [
      new MockNode(8, "private comment"),
      form,
    ]);
    const head = new MockEl("head", {}, [
      new MockEl("script", {}, [new MockNode(3, 'window.__secret = "SHOULD_BE_REMOVED";')]),
    ]);
    const htmlEl = new MockEl("html", {}, [head, body]);
    const doc = makeDoc(htmlEl);

    const stripped = prestripDocument(doc);

    // Live DOM is untouched.
    expect(input.value).toBe("Alex");
    expect(area.textContent).toBe("My private cover note");
    expect(opt.selected).toBe(true);

    // Stripped HTML removes active content and applicant values.
    expect(stripped).not.toContain("<script");
    expect(stripped).not.toContain("SHOULD_BE_REMOVED");
    expect(stripped).not.toContain("<iframe");
    expect(stripped).not.toContain("private comment");
    expect(stripped).not.toContain("onload");
    expect(stripped).not.toContain("onclick");
    expect(stripped).not.toContain("javascript:");
    expect(stripped).not.toContain("Alex");
    expect(stripped).not.toContain("My private cover note");
    expect(stripped).not.toContain("Private Selected Chip");
    expect(stripped).not.toContain("United States of America");
    expect(stripped).not.toContain("aria-checked");
    expect(stripped).not.toMatch(/<option[^>]*\bselected\b/);

    // Structural ATS labels and attributes remain intact for replay.
    expect(stripped).toContain("First Name");
    expect(stripped).toContain('data-automation-id="countryDropdown"');
    expect(stripped).toContain('data-automation-id="selectedItemList"');
    expect(stripped).toContain("Master of Science");
  });
});

describe("buildFieldInventory", () => {
  test("emits value-free DiagnosticFieldRow entries and scrubs contact tokens from labels", () => {
    const rows = buildFieldInventory(
      [
        {
          info: {
            kind: "email",
            label: "Confirm email for alex.synthetic@example.test",
            name: "email",
            automationId: "input-email",
            autocomplete: "email",
            options: [],
            required: true,
          },
          widget: "native",
        },
        {
          info: {
            kind: "select",
            label: "Work Authorization",
            name: "work_auth",
            automationId: "workAuth",
            autocomplete: "",
            options: ["Yes", "No"],
            required: false,
          },
          widget: "workday-listbox",
        },
      ],
      () => "standard",
    );

    expect(rows).toEqual([
      {
        kind: "email",
        widget: "native",
        cls: "standard",
        label: "Confirm email for [redacted]",
        name: "email",
        automationId: "input-email",
        autocomplete: "email",
        required: true,
        options: 0,
      },
      {
        kind: "select",
        widget: "workday-listbox",
        cls: "standard",
        label: "Work Authorization",
        name: "work_auth",
        automationId: "workAuth",
        autocomplete: "",
        required: false,
        options: 2,
      },
    ]);
  });
});

describe("chunkDiagnosticPayload", () => {
  test("returns a single chunk when under limit and round-trips multi-chunk UTF-8 payloads", () => {
    expect(chunkDiagnosticPayload('{"version":1}', DIAG_CHUNK_BYTES)).toEqual(['{"version":1}']);

    const unit = "a\u00e9\ud83d\ude80";
    const big = unit.repeat(60);
    const chunks = chunkDiagnosticPayload(big, 64);
    expect(chunks.length).toBeGreaterThan(1);
    const enc = new TextEncoder();
    for (const c of chunks) {
      expect(enc.encode(c).byteLength).toBeLessThanOrEqual(64);
    }
    expect(chunks.join("")).toBe(big);
    expect(() => chunkDiagnosticPayload(unit.repeat(200), 64)).toThrow(/too many chunks/);
  });

  test("rejects payloads above MAX_DIAG_PAYLOAD_BYTES", () => {
    const huge = "x".repeat(MAX_DIAG_PAYLOAD_BYTES + 1);
    expect(() => chunkDiagnosticPayload(huge)).toThrow();
  });
});

describe("popup support card markup", () => {
  test("includes opt-in Export diagnostic bundle button and status region", () => {
    const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
    expect(html).toContain('id="support-export-bundle"');
    expect(html).toContain('id="support-export-status"');
    expect(html).toContain("Export diagnostic bundle");
  });
});
