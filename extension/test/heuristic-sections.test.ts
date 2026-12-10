import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import type { Answer, Bank, FieldInfo } from "../src/types";
import type { FieldRef } from "../src/extract";
import { emptyBank } from "../src/types";
import { matchField } from "../src/match";
import {
  ENTRY_LIMITS,
  resetEntries,
  entriesCount,
  runEntries,
  sweepEmptyEntries,
  undoEntries,
  type EntriesDeps,
} from "../src/entries";
import { newPromptBudget, PROMPT_TIMING } from "../src/fill";
import {
  addButtonOf,
  deleteButtonOf,
  entriesOf,
  findAllSections,
  isAddButton,
  isDeleteButton,
  isExcludedActionButton,
  sectionHeadingOf,
} from "../src/wdsections";
import { assignSections, canonicalSection, structuredKey } from "../src/sections";

// Minimal fake DOM matching extension/test/workdayentries.test.ts so heuristic section
// detection, entry expansion, safety checks, and rollback run deterministically in bun test.
class FEl {
  readonly localName: string;
  readonly tagName: string;
  attrs: Record<string, string>;
  children: FEl[] = [];
  parentElement: FEl | null = null;
  text = "";
  value = "";
  hidden = false;
  onclick: (() => void) | null = null;
  private readonly doc: FDoc;

  constructor(doc: FDoc, tag: string, attrs: Record<string, string> = {}, text = "") {
    this.doc = doc;
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    this.attrs = { ...attrs };
    this.text = text;
  }

  get id(): string { return this.attrs["id"] ?? ""; }
  set id(v: string) { this.attrs["id"] = v; }
  get isConnected(): boolean {
    for (let p: FEl | null = this; p; p = p.parentElement) if (p === this.doc.body) return true;
    return false;
  }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(" "); }
  get firstElementChild(): FEl | null { return this.children[0] ?? null; }
  get classList() {
    const list = () => (this.attrs["class"] ?? "").split(/\s+/).filter(Boolean);
    return { contains: (c: string) => list().includes(c) };
  }

  append(c: FEl): FEl {
    if (c.parentElement) c.remove();
    c.parentElement = this;
    this.children.push(c);
    return c;
  }

  remove(): void {
    const p = this.parentElement;
    if (!p) return;
    p.children = p.children.filter(c => c !== this);
    this.parentElement = null;
  }

  getAttribute(k: string): string | null { return k in this.attrs ? this.attrs[k]! : null; }
  hasAttribute(k: string): boolean { return k in this.attrs; }
  setAttribute(k: string, v: string): void { this.attrs[k] = v; }
  removeAttribute(k: string): void { delete this.attrs[k]; }
  contains(other: unknown): boolean {
    for (let p = other as FEl | null; p; p = p.parentElement) if (p === this) return true;
    return false;
  }

  matches(sel: string): boolean {
    return sel.split(",").some(part => this.matchSimple(part.trim()));
  }

  private matchSimple(sel: string): boolean {
    if (!sel) return false;
    if (sel.includes(" ")) {
      const parts = sel.split(/\s+/);
      const last = parts.pop()!;
      if (!this.matchSimple(last)) return false;
      let cur = this.parentElement;
      const parentSel = parts.join(" ");
      while (cur) {
        if (cur.matchSimple(parentSel)) return true;
        cur = cur.parentElement;
      }
      return false;
    }
    let s = sel;
    const tagMatch = /^[a-z0-9-]+/i.exec(s);
    if (tagMatch) {
      if (this.localName !== tagMatch[0].toLowerCase()) return false;
      s = s.slice(tagMatch[0].length);
    }
    const attrRe = /\[([^\]=^$*]+)(?:([*^$]?)=["']?([^"'\]]*)["']?)?\]/g;
    let m: RegExpExecArray | null;
    while ((m = attrRe.exec(s))) {
      const [, name, op, want] = m;
      const val = this.getAttribute(name!);
      if (val === null) return false;
      if (op === undefined && want !== undefined && val !== want) return false;
      if (op === "^" && !val.startsWith(want!)) return false;
      if (op === "$" && !val.endsWith(want!)) return false;
      if (op === "*" && !val.includes(want!)) return false;
    }
    s = s.replace(attrRe, "");
    for (const cls of s.match(/\.[a-z0-9_-]+/gi) ?? []) {
      if (!this.classList.contains(cls.slice(1))) return false;
    }
    return true;
  }

  closest(sel: string): FEl | null {
    for (let p: FEl | null = this; p; p = p.parentElement) if (p.matches(sel)) return p;
    return null;
  }

  querySelectorAll(sel: string): FEl[] {
    const out: FEl[] = [];
    const walk = (n: FEl) => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }

  querySelector(sel: string): FEl | null { return this.querySelectorAll(sel)[0] ?? null; }
  click(): void { this.onclick?.(); }
  getBoundingClientRect() { return this.hidden ? { width: 0, height: 0 } : { width: 120, height: 32 }; }
}

class FDoc {
  readonly body: FEl;
  constructor() { this.body = new FEl(this, "body"); }
  el(tag: string, attrs: Record<string, string> = {}, text = ""): FEl { return new FEl(this, tag, attrs, text); }
  getElementById(id: string): FEl | null {
    return this.body.querySelectorAll("*").find(e => e.id === id) ?? null;
  }
  querySelectorAll(sel: string): FEl[] { return this.body.querySelectorAll(sel); }
  querySelector(sel: string): FEl | null { return this.body.querySelector(sel); }
}

function makeBank(entries: Array<{ section?: string; entryIndex?: number; label: string; value: string }>): Bank {
  const b = emptyBank();
  for (const e of entries) {
    const sec = canonicalSection(e.section ?? "");
    const n = e.entryIndex ?? 1;
    const key = structuredKey(sec, n, e.label);
    const ans: Answer = {
      key,
      labels: [e.label.toLowerCase()],
      kind: "text",
      value: [e.value],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: "2026-10-01T00:00:00.000Z",
      review: false,
      ...(sec ? { section: sec } : {}),
      ...(sec || n >= 2 ? { entryIndex: n } : {}),
    };
    b.answers[key] = ans;
  }
  return b;
}

function depsFor(
  doc: FDoc,
  bank: Bank,
  opts: { host?: string; href?: () => string; rollbackNavigation?: () => void } = {},
): EntriesDeps {
  const host = opts.host ?? "boards.greenhouse.io";
  const whereStr = opts.href ? opts.href() : `https://${host}/apply/123`;
  const scan = (root: ParentNode): FieldRef[] => {
    const el = root as unknown as FEl;
    const inputs = el.querySelectorAll("input, textarea, select");
    const allSections = findAllSections(doc.body as unknown as ParentNode);
    return inputs.map((inp): FieldRef => {
      const group = allSections.find(g => g.el.contains(inp as unknown as Node));
      const panels = group ? entriesOf(group.el) : [];
      const pIdx = panels.findIndex(p => p.el.contains(inp as unknown as Node));
      const sec = group ? canonicalSection(sectionHeadingOf(group.el)) : "";
      const info: FieldInfo = {
        kind: "text",
        label: inp.getAttribute("data-label") ?? inp.getAttribute("aria-label") ?? "",
        name: inp.getAttribute("name") ?? "",
        autocomplete: "",
        automationId: inp.getAttribute("data-automation-id") ?? "",
        options: [],
        required: false,
        value: inp.value ? [inp.value] : [],
      };
      if (pIdx >= 0) {
        assignSections([info], [{ n: pIdx + 1, section: sec || undefined }]);
      }
      return {
        info,
        els: [inp as unknown as HTMLElement],
        widget: "native",
        manual: "",
      };
    });
  };
  return {
    root: doc.body as unknown as ParentNode,
    host,
    budget: newPromptBudget(),
    scan,
    read: ref => {
      const inp = ref.els[0] as unknown as FEl | undefined;
      return inp?.value ? [inp.value] : [];
    },
    usable: info => matchField(info, bank, host) !== null,
    click: el => { (el as unknown as FEl).click(); },
    where: whereStr,
    href: opts.href ?? (() => whereStr),
    rollbackNavigation: opts.rollbackNavigation,
  };
}

function addEntryBlock(
  doc: FDoc,
  container: FEl,
  itemClass: string,
  fields: string[],
  deleteLabel: string,
): FEl {
  const card = container.append(doc.el("div", { class: itemClass }));
  for (const label of fields) {
    card.append(doc.el("input", { "data-label": label, name: label.toLowerCase().replace(/\s+/g, "_") }));
  }
  const del = card.append(doc.el("button", { type: "button" }, deleteLabel));
  del.onclick = () => card.remove();
  return card;
}

const SAVED_LIMITS = { ...ENTRY_LIMITS };

beforeEach(() => {
  resetEntries();
  ENTRY_LIMITS.appearMs = 150;
  ENTRY_LIMITS.goneMs = 150;
});

afterEach(() => {
  Object.assign(ENTRY_LIMITS, SAVED_LIMITS);
  resetEntries();
});

describe("Universal heuristic section detector across ATS portals", () => {
  test("Greenhouse-style repeating Education section: detects, expands from 1 to 2, and sweeps", async () => {
    const doc = new FDoc();
    const sec = doc.body.append(doc.el("section", { class: "education-section" }));
    sec.append(doc.el("h3", {}, "Education"));
    const list = sec.append(doc.el("div", { class: "education-list" }));
    addEntryBlock(doc, list, "education-entry", ["School", "Degree"], "Remove education");
    const addBtn = sec.append(doc.el("button", { type: "button" }, "Add another education"));
    addBtn.onclick = () => addEntryBlock(doc, list, "education-entry", ["School", "Degree"], "Remove education");

    const sections = findAllSections(doc.body as unknown as ParentNode);
    expect(sections.length).toBe(1);
    expect(sectionHeadingOf(sections[0]!.el)).toBe("Education");
    expect(entriesOf(sections[0]!.el).length).toBe(1);
    expect(addButtonOf(sections[0]!.el)).toBe(addBtn as unknown as HTMLButtonElement);
    expect(deleteButtonOf(entriesOf(sections[0]!.el)[0]!.el)).not.toBeNull();

    const bank = makeBank([
      { section: "education", entryIndex: 1, label: "School", value: "MIT" },
      { section: "education", entryIndex: 2, label: "School", value: "Stanford" },
    ]);
    const deps = depsFor(doc, bank, { host: "boards.greenhouse.io" });
    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(1);
    expect(entriesOf(sections[0]!.el).length).toBe(2);
    expect(entriesCount("https://boards.greenhouse.io/apply/123")).toBe(1);

    // Untouched added entry is swept cleanly.
    const swept = await sweepEmptyEntries(deps);
    expect(swept).toEqual({ removed: 1, stuck: 0, left: 0 });
    expect(entriesOf(sections[0]!.el).length).toBe(1);
  });

  test("Lever-style Employment History starting from 0 entries: probes, expands to 3, and Undo deletes Fill-made entries", async () => {
    const doc = new FDoc();
    const sec = doc.body.append(doc.el("div", { class: "application-section", role: "region", "aria-labelledby": "emp-h" }));
    sec.append(doc.el("h2", { id: "emp-h" }, "Employment History"));
    const list = sec.append(doc.el("div", { class: "employment-list" }));
    const addBtn = sec.append(doc.el("button", { type: "button" }, "+ Add Position"));
    addBtn.onclick = () => addEntryBlock(doc, list, "employment-item", ["Job Title", "Company"], "Remove");

    const bank = makeBank([
      { section: "work_experience", entryIndex: 1, label: "Job Title", value: "Staff Engineer" },
      { section: "work_experience", entryIndex: 2, label: "Job Title", value: "Senior Engineer" },
      { section: "work_experience", entryIndex: 3, label: "Job Title", value: "Software Engineer" },
    ]);
    const deps = depsFor(doc, bank, { host: "jobs.lever.co" });
    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(3);
    expect(entriesOf(sec as unknown as Element).length).toBe(3);

    const undone = await undoEntries(deps, new Set(), new Set());
    expect(undone).toEqual({ deleted: 3, kept: 0, stuck: 0 });
    expect(entriesOf(sec as unknown as Element).length).toBe(0);
  });

  test("Ashby-style fieldset/legend repeating section expands from 1 to 2", async () => {
    const doc = new FDoc();
    const fs = doc.body.append(doc.el("fieldset", {}));
    fs.append(doc.el("legend", {}, "Work Experience"));
    addEntryBlock(doc, fs, "ashby-entry", ["Company", "Role"], "Delete");
    const addBtn = fs.append(doc.el("button", { type: "button" }, "Add Experience"));
    addBtn.onclick = () => addEntryBlock(doc, fs, "ashby-entry", ["Company", "Role"], "Delete");

    const bank = makeBank([
      { section: "work_experience", entryIndex: 1, label: "Company", value: "Northwind" },
      { section: "work_experience", entryIndex: 2, label: "Company", value: "Contoso" },
    ]);
    const deps = depsFor(doc, bank, { host: "jobs.ashbyhq.com" });
    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(1);
    expect(entriesOf(fs as unknown as Element).length).toBe(2);
  });

  test("Custom HTML career form with generic Projects section expands cleanly", async () => {
    const doc = new FDoc();
    const container = doc.body.append(doc.el("div", { class: "projects-wrapper" }));
    container.append(doc.el("h3", {}, "Projects"));
    addEntryBlock(doc, container, "project-card", ["Project Name", "Project URL"], "Remove project");
    const addBtn = container.append(doc.el("button", { type: "button" }, "Add Project"));
    addBtn.onclick = () => addEntryBlock(doc, container, "project-card", ["Project Name", "Project URL"], "Remove project");

    const bank = makeBank([
      { section: "projects", entryIndex: 1, label: "Project Name", value: "Alpha" },
      { section: "projects", entryIndex: 2, label: "Project Name", value: "Beta" },
    ]);
    const deps = depsFor(doc, bank, { host: "careers.custom-company.example" });
    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(1);
    expect(entriesOf(container as unknown as Element).length).toBe(2);
  });
});

describe("Adversarial DOM safety checks", () => {
  test("Submit, Next, Continue, Save, Apply, Cancel, Upload, links, and nav/header/footer buttons are NEVER clicked", async () => {
    const doc = new FDoc();
    const clicked: string[] = [];

    const badButtons = [
      doc.el("button", { type: "submit" }, "Add"),
      doc.el("button", { type: "button" }, "Submit Application"),
      doc.el("button", { type: "button" }, "Save and Continue"),
      doc.el("button", { type: "button" }, "Next"),
      doc.el("button", { type: "button" }, "Continue"),
      doc.el("button", { type: "button" }, "Save"),
      doc.el("button", { type: "button" }, "Apply Now"),
      doc.el("button", { type: "button" }, "Cancel"),
      doc.el("button", { type: "button" }, "Upload Resume"),
      doc.el("a", { href: "/next-step", role: "button" }, "Add Experience"),
    ];

    const form = doc.body.append(doc.el("section", {}));
    form.append(doc.el("h2", {}, "Work Experience"));
    addEntryBlock(doc, form, "entry", ["Job Title"], "Delete");
    for (const b of badButtons) {
      b.onclick = () => clicked.push(b.textContent.trim());
      form.append(b);
      expect(isExcludedActionButton(b as unknown as Element)).toBe(true);
      expect(isAddButton(b as unknown as Element)).toBe(false);
    }

    // Buttons inside <nav>, <header>, <footer> are excluded even if labeled "Add".
    for (const landmark of ["nav", "header", "footer"]) {
      const lm = doc.body.append(doc.el(landmark, {}));
      const btn = lm.append(doc.el("button", { type: "button" }, "Add Experience"));
      btn.onclick = () => clicked.push(`${landmark}:Add`);
      expect(isExcludedActionButton(btn as unknown as Element)).toBe(true);
      expect(isAddButton(btn as unknown as Element)).toBe(false);
    }

    const bank = makeBank([
      { section: "work_experience", entryIndex: 1, label: "Job Title", value: "Engineer" },
      { section: "work_experience", entryIndex: 2, label: "Job Title", value: "Lead" },
    ]);
    const deps = depsFor(doc, bank, { host: "careers.adversarial.example" });
    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(0);
    expect(clicked).toEqual([]);
  });

  test("isDeleteButton excludes non-delete action buttons", () => {
    const doc = new FDoc();
    expect(isDeleteButton(doc.el("button", {}, "Delete") as unknown as Element)).toBe(true);
    expect(isDeleteButton(doc.el("button", {}, "Remove education") as unknown as Element)).toBe(true);
    expect(isDeleteButton(doc.el("button", { type: "submit" }, "Remove") as unknown as Element)).toBe(false);
    expect(isDeleteButton(doc.el("button", {}, "Cancel") as unknown as Element)).toBe(false);
    expect(isDeleteButton(doc.el("a", { href: "/delete" }, "Delete") as unknown as Element)).toBe(false);
  });

  test("Add button that fails to insert a valid sibling entry container is never claimed", async () => {
    const doc = new FDoc();
    const sec = doc.body.append(doc.el("section", {}));
    sec.append(doc.el("h3", {}, "Work Experience"));
    addEntryBlock(doc, sec, "job-entry", ["Job Title"], "Remove");
    const addBtn = sec.append(doc.el("button", { type: "button" }, "Add Experience"));
    // Clicking appends a non-entry toast notification (no form controls) instead of a sibling entry.
    addBtn.onclick = () => {
      sec.append(doc.el("div", { class: "toast" }, "Saved!"));
    };

    const bank = makeBank([
      { section: "work_experience", entryIndex: 1, label: "Job Title", value: "Engineer" },
      { section: "work_experience", entryIndex: 2, label: "Job Title", value: "Lead" },
    ]);
    const deps = depsFor(doc, bank, { host: "careers.example.com" });
    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(0);
    expect(entriesCount("https://careers.example.com/apply/123")).toBe(0);
  });

  test("Add button that triggers navigation is rolled back and aborts expansion immediately", async () => {
    const doc = new FDoc();
    const sec = doc.body.append(doc.el("section", {}));
    sec.append(doc.el("h3", {}, "Work Experience"));
    addEntryBlock(doc, sec, "job-entry", ["Job Title"], "Remove");
    let currentHref = "https://careers.example.com/apply/step-1";
    let rolledBack = 0;
    let clicks = 0;

    const addBtn = sec.append(doc.el("button", { type: "button" }, "Add Experience"));
    addBtn.onclick = () => {
      clicks++;
      currentHref = "https://careers.example.com/apply/step-2";
    };

    const bank = makeBank([
      { section: "work_experience", entryIndex: 1, label: "Job Title", value: "Engineer" },
      { section: "work_experience", entryIndex: 2, label: "Job Title", value: "Lead" },
      { section: "work_experience", entryIndex: 3, label: "Job Title", value: "Principal" },
    ]);
    const deps = depsFor(doc, bank, {
      host: "careers.example.com",
      href: () => currentHref,
      rollbackNavigation: () => {
        rolledBack++;
        currentHref = "https://careers.example.com/apply/step-1";
      },
    });
    const res = await runEntries(deps, "fill");
    expect(clicks).toBe(1);
    expect(rolledBack).toBe(1);
    expect(res.added).toBe(0);
    expect(entriesCount("https://careers.example.com/apply/step-1")).toBe(0);
    expect(res.notes.some(n => /navigation/i.test(n))).toBe(true);
  });

  test("waits respect shared PROMPT_TIMING.total budget on heuristic sections", async () => {
    const doc = new FDoc();
    const sec = doc.body.append(doc.el("section", {}));
    sec.append(doc.el("h3", {}, "Work Experience"));
    addEntryBlock(doc, sec, "job-entry", ["Job Title"], "Remove");
    let clicks = 0;
    const addBtn = sec.append(doc.el("button", { type: "button" }, "Add Experience"));
    addBtn.onclick = () => { clicks++; };

    const bank = makeBank([
      { section: "work_experience", entryIndex: 1, label: "Job Title", value: "Engineer" },
      { section: "work_experience", entryIndex: 2, label: "Job Title", value: "Lead" },
    ]);
    const deps = depsFor(doc, bank, { host: "careers.example.com" });
    deps.budget.spent = PROMPT_TIMING.total;
    const res = await runEntries(deps, "fill");
    expect(clicks).toBe(0);
    expect(res.added).toBe(0);
  });
});
