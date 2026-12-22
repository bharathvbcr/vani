// Tests for heuristic repeating-section detection and expansion on non-Workday ATS portals,
// synthetic custom career forms, empty-section probing guardrails, post-click verification,
// adversarial decoy buttons, and sweep/Undo. Synthetic values only.
import { beforeEach, describe, expect, test } from "bun:test";
import { type FieldRef, numberRefs } from "../src/extract";
import {
  ENTRY_LIMITS,
  type EntriesDeps,
  resetEntries,
  resetEntryMemo,
  runEntries,
  sweepEmptyEntries,
  undoEntries,
} from "../src/entries";
import { newPromptBudget } from "../src/fill";
import { matchField } from "../src/match";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

class HEl {
  nodeType = 1;
  parent: HEl | null = null;
  children: HEl[] = [];
  attrs: Record<string, string> = {};
  value = "";
  onclick: (() => void) | null = null;
  constructor(public doc: HDoc, public localName: string, attrs: Record<string, string> = {}, public text = "") {
    this.attrs = { ...attrs };
  }
  get parentElement(): HEl | null { return this.parent; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  get isConnected(): boolean {
    let n: HEl = this;
    while (n.parent) n = n.parent;
    return n === this.doc.body;
  }
  append(c: HEl): HEl { c.parent = this; this.children.push(c); return c; }
  insertBefore(c: HEl, ref: HEl): HEl {
    c.parent = this;
    const idx = this.children.indexOf(ref);
    if (idx < 0) this.children.push(c); else this.children.splice(idx, 0, c);
    return c;
  }
  remove(): void {
    if (this.parent) {
      this.parent.children = this.parent.children.filter(c => c !== this);
      this.parent = null;
    }
  }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  hasAttribute(n: string): boolean { return n in this.attrs; }
  contains(o: HEl | null): boolean {
    for (let n = o; n; n = n.parent) if (n === this) return true;
    return false;
  }
  matches(sel: string): boolean {
    return sel.split(",").some(raw => {
      const part = raw.trim();
      const m = /^([a-z][\w-]*)?((?:\.[\w-]+|\[[^\]]+\])*)$/i.exec(part);
      if (!m) return false;
      if (m[1] && m[1] !== this.localName) return false;
      return [...(m[2] ?? "").matchAll(/\.([\w-]+)|\[([\w-]+)(?:(\*?=)['"]?([^\]'"]*)['"]?)?\]/g)].every(x => {
        if (x[1] !== undefined) return (this.attrs["class"] ?? "").split(/\s+/).includes(x[1]);
        const have = this.attrs[x[2]!];
        if (x[3] === undefined) return have !== undefined;
        return have !== undefined && (x[3] === "=" ? have === x[4] : have.includes(x[4]!));
      });
    });
  }
  querySelectorAll(sel: string): HEl[] {
    const out: HEl[] = [];
    const walk = (el: HEl): void => {
      for (const c of el.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

class HDoc {
  nodeType = 9;
  body: HEl = new HEl(this, "body");
  el(tag: string, attrs: Record<string, string> = {}, text = ""): HEl { return new HEl(this, tag, attrs, text); }
  querySelectorAll(sel: string): HEl[] { return this.body.querySelectorAll(sel); }
}

interface HeuristicSectionOpts {
  initial?: number;
  addText?: string;
  removeText?: string | null; // null => omit Delete/Remove button
  inert?: boolean;
  opensModal?: boolean;
  noFields?: boolean;
}

function addGenericSection(
  doc: HDoc,
  parent: HEl,
  heading: string,
  fields: string[],
  log: string[],
  opts: HeuristicSectionOpts = {},
): { section: HEl; entries: () => HEl[] } {
  const sec = parent.append(doc.el("section", { class: "repeating-section" }));
  sec.append(doc.el("h2", {}, heading));
  const list = sec.append(doc.el("div", { class: "entries-list" }));
  let seq = 0;

  const makeEntry = (): HEl => {
    seq++;
    const card = doc.el("fieldset", { class: "entry-card" });
    if (!opts.noFields) {
      for (const f of fields) {
        const [lbl, kind = "text"] = f.split("|");
        card.append(doc.el("input", { "data-label": lbl!, "data-kind": kind, name: `${heading.toLowerCase().replace(/\s+/g, "_")}_${seq}_${lbl}` }));
      }
    }
    if (opts.removeText !== null) {
      const del = card.append(doc.el("button", { type: "button" }, opts.removeText ?? "Remove"));
      del.onclick = () => { log.push(`remove:${heading}:${seq}`); card.remove(); };
    }
    return card;
  };

  for (let i = 0; i < (opts.initial ?? 1); i++) list.append(makeEntry());
  const add = sec.append(doc.el("button", { type: "button" }, opts.addText ?? `Add ${heading}`));
  add.onclick = () => {
    log.push(`add:${heading}`);
    if (opts.inert) return;
    if (opts.opensModal) {
      // Simulates a modal opened outside the repeating section container.
      const modal = doc.body.append(doc.el("div", { role: "dialog", class: "modal" }));
      modal.append(doc.el("input", { "data-label": "Job Title", name: "modal_title" }));
      return;
    }
    list.append(makeEntry());
  };
  return { section: sec, entries: () => list.querySelectorAll("fieldset.entry-card") };
}

const scanDoc = (root: HEl | HDoc): FieldRef[] => {
  const refs: FieldRef[] = root.querySelectorAll("input, textarea").map(input => ({
    info: {
      kind: (input.attrs["data-kind"] ?? "text") as FieldInfo["kind"],
      label: input.attrs["data-label"] ?? "",
      name: input.attrs["name"] ?? "",
      autocomplete: "",
      automationId: "",
      options: [],
      required: false,
      value: input.value ? [input.value] : [],
    },
    els: [input as unknown as HTMLElement],
    widget: "native",
    manual: "",
  }));
  numberRefs(refs);
  return refs;
};

const ans = (key: string, value: string): Answer => ({
  key,
  labels: [key],
  kind: "text",
  value: [value],
  sensitivity: "standard",
  signatures: [],
  uses: 1,
  fills: 0,
  updatedAt: "2026-06-01T00:00:00.000Z",
  review: false,
});

const bankOf = (...answers: Answer[]) => {
  const b = emptyBank();
  for (const a of answers) b.answers[a.key] = a;
  return b;
};

const NOW = Date.parse("2026-06-15T12:00:00.000Z");

const makeDeps = (doc: HDoc, host: string, bank: ReturnType<typeof bankOf>, over: Partial<EntriesDeps> = {}): EntriesDeps => ({
  root: doc as unknown as ParentNode,
  host,
  scan: r => scanDoc(r as unknown as HEl | HDoc),
  read: r => r.info.value,
  click: el => { (el as unknown as HEl).onclick?.(); },
  usable: info => matchField(info, bank, host, NOW, null) !== null,
  budget: newPromptBudget(),
  ...over,
});

const savedLimits = { ...ENTRY_LIMITS };
beforeEach(() => {
  resetEntries();
  resetEntryMemo();
  Object.assign(ENTRY_LIMITS, savedLimits);
});

describe("heuristic repeating-section expansion on standard ATS portals and custom career forms", () => {
  test("expands Work Experience and Education across standard non-Workday ATS hosts without portal-specific selectors", async () => {
    const hosts = [
      "boards.greenhouse.io",
      "jobs.lever.co",
      "jobs.ashbyhq.com",
      "careers-acme.icims.com",
      "career4.successfactors.com",
      "jobs.smartrecruiters.com",
    ];
    const bank = bankOf(
      ans("work experience job title", "Staff Engineer"),
      ans("work experience company", "Acme Labs"),
      ans("work experience job title vani section 2", "Senior Engineer"),
      ans("work experience company vani section 2", "Beta Corp"),
      ans("work experience job title vani section 3", "Engineer"),
      ans("education school", "State University"),
      ans("education degree", "MS"),
      ans("education school vani section 2", "Tech Institute"),
      ans("education degree vani section 2", "BS"),
    );

    for (const host of hosts) {
      resetEntries();
      const doc = new HDoc();
      const form = doc.body.append(doc.el("form"));
      const log: string[] = [];
      const work = addGenericSection(doc, form, "Work Experience", ["Job Title", "Company", "Location"], log, { initial: 1, addText: "Add Experience" });
      const edu = addGenericSection(doc, form, "Education", ["School", "Degree", "Location"], log, { initial: 1, addText: "Add Education" });

      const res = await runEntries(makeDeps(doc, host, bank), "fill");
      expect(work.entries().length).toBe(3);
      expect(edu.entries().length).toBe(2);
      expect(res.added).toBe(3);
      expect(log).toEqual(["add:Work Experience", "add:Work Experience", "add:Education"]);
    }
  });

  test("expands Work Experience and Education on a synthetic custom career-form fixture (unclassified host with <form>)", async () => {
    const doc = new HDoc();
    const form = doc.body.append(doc.el("form"));
    const log: string[] = [];
    form.append(doc.el("input", { "data-label": "Full Name", name: "name" }));
    const work = addGenericSection(doc, form, "Work Experience", ["Job Title", "Company", "Location", "Description"], log, { initial: 1, addText: "+ Add Position" });
    const edu = addGenericSection(doc, form, "Education", ["School", "Location", "Description"], log, { initial: 1, addText: "Add School" });

    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
      ans("education school", "Example Univ"),
      ans("education school vani section 2", "Sample College"),
    );

    const res = await runEntries(makeDeps(doc, "careers.acme.invalid", bank), "fill");
    expect(work.entries().length).toBe(2);
    expect(edu.entries().length).toBe(2);
    expect(res.added).toBe(2);
  });

  test("sweep and Undo remove untouched heuristically added entries via their scoped Remove button", async () => {
    const doc = new HDoc();
    const form = doc.body.append(doc.el("form"));
    const log: string[] = [];
    const work = addGenericSection(doc, form, "Work Experience", ["Job Title", "Company"], log, { initial: 1, addText: "Add Experience" });
    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
    );
    const deps = makeDeps(doc, "boards.greenhouse.io", bank);
    await runEntries(deps, "fill");
    expect(work.entries().length).toBe(2);

    const swept = await sweepEmptyEntries(deps);
    expect(swept).toEqual({ removed: 1, stuck: 0, left: 0 });
    expect(work.entries().length).toBe(1);

    // Run again, fill the new entry, and Undo restores + deletes it.
    await runEntries(deps, "fill");
    expect(work.entries().length).toBe(2);
    const undone = await undoEntries(deps, new Set(), new Set());
    expect(undone).toEqual({ deleted: 1, kept: 0, stuck: 0 });
    expect(work.entries().length).toBe(1);
  });
});

describe("empty-section probing and post-click verification guardrails", () => {
  test("probes an empty allowlisted section with Delete control: keeps when saved answers exist, deletes when none exist", async () => {
    const doc = new HDoc();
    const form = doc.body.append(doc.el("form"));
    const log: string[] = [];
    const work = addGenericSection(doc, form, "Work Experience", ["Job Title", "Company"], log, { initial: 0, addText: "Add Experience" });
    const edu = addGenericSection(doc, form, "Education", ["School", "Degree"], log, { initial: 0, addText: "Add Education" });

    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
    );
    const res = await runEntries(makeDeps(doc, "jobs.lever.co", bank), "fill");
    expect(work.entries().length).toBe(2);
    expect(edu.entries().length).toBe(0);
    expect(res.added).toBe(2);
    expect(res.notes).toContain("Education: no saved entries");
  });

  test("stops after a single probe and reports a user-facing note when no Delete control can be verified", async () => {
    const doc = new HDoc();
    const form = doc.body.append(doc.el("form"));
    const log: string[] = [];
    const work = addGenericSection(doc, form, "Work Experience", ["Job Title", "Company"], log, {
      initial: 0,
      addText: "Add Experience",
      removeText: null, // no Delete/Remove button!
    });
    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
      ans("work experience job title vani section 3", "Principal Engineer"),
    );

    const res = await runEntries(makeDeps(doc, "jobs.ashbyhq.com", bank), "fill");
    expect(log).toEqual(["add:Work Experience"]);
    expect(work.entries().length).toBe(1);
    expect(res.notes.some(n => n.includes("no Delete control"))).toBe(true);
  });

  test("stops further clicks when Add opens a modal outside the section or renders no sibling entry", async () => {
    ENTRY_LIMITS.appearMs = 120;
    const doc = new HDoc();
    const form = doc.body.append(doc.el("form"));
    const log: string[] = [];
    const work = addGenericSection(doc, form, "Work Experience", ["Job Title", "Company"], log, {
      initial: 1,
      addText: "Add Experience",
      opensModal: true,
    });
    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
      ans("work experience job title vani section 3", "Staff Engineer"),
    );

    const res = await runEntries(makeDeps(doc, "boards.greenhouse.io", bank), "fill");
    expect(log).toEqual(["add:Work Experience"]); // stopped after first failed verification
    expect(work.entries().length).toBe(1);
    expect(res.added).toBe(0);
    expect(res.notes[0]).toContain("did not show a new entry");
  });
});

describe("adversarial decoy buttons record zero unintended clicks", () => {
  test("never clicks Add Attachment, Add Cover Letter, Add Resume, submit buttons, anchor links, or navigation controls", async () => {
    const doc = new HDoc();
    const form = doc.body.append(doc.el("form"));
    const decoyClicks: string[] = [];

    // Decoy sections with non-allowlisted headings and decoy Add buttons
    const attachSec = form.append(doc.el("section"));
    attachSec.append(doc.el("h2", {}, "Attachments"));
    const addAttach = attachSec.append(doc.el("button", { type: "button" }, "Add Attachment"));
    addAttach.onclick = () => decoyClicks.push("Add Attachment");
    const addCover = attachSec.append(doc.el("button", { type: "button" }, "Add Cover Letter"));
    addCover.onclick = () => decoyClicks.push("Add Cover Letter");
    const addResume = attachSec.append(doc.el("button", { type: "button" }, "Add Resume"));
    addResume.onclick = () => decoyClicks.push("Add Resume");

    // Submit button disguised as Add Experience
    const workSec = form.append(doc.el("section"));
    workSec.append(doc.el("h2", {}, "Work Experience"));
    const card = workSec.append(doc.el("fieldset"));
    card.append(doc.el("input", { "data-label": "Job Title", name: "title" }));
    card.append(doc.el("input", { "data-label": "Company", name: "company" }));
    const submitAdd = workSec.append(doc.el("button", { type: "submit" }, "Add Experience"));
    submitAdd.onclick = () => decoyClicks.push("submit:Add Experience");

    // Anchor link disguised as Add Education
    const eduSec = form.append(doc.el("section"));
    eduSec.append(doc.el("h2", {}, "Education"));
    const linkAdd = eduSec.append(doc.el("a", { href: "/add-education" }, "Add Education"));
    linkAdd.onclick = () => decoyClicks.push("link:Add Education");

    // Top-level navigation and submit controls outside repeating sections
    for (const label of ["Submit", "Next", "Cancel", "Continue", "Back", "Add"]) {
      const btn = form.append(doc.el("button", { type: label === "Submit" ? "submit" : "button" }, label));
      btn.onclick = () => decoyClicks.push(`outer:${label}`);
    }

    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
      ans("education school", "Example Univ"),
    );

    const res = await runEntries(makeDeps(doc, "boards.greenhouse.io", bank), "fill");
    expect(decoyClicks).toEqual([]);
    expect(res.added).toBe(0);
  });
});
