// Portal-agnostic section adapters, read-only structural container fallback, section-scoped keys,
// and v1 bank backward compatibility tests. All values are synthetic.
import { beforeEach, describe, expect, test } from "bun:test";
import { answerKey, mergeCapture, ownerIndex } from "../src/bank";
import { ENTRY_LIMITS, type EntriesDeps, resetEntries, resetEntryMemo, runEntries, sweepEmptyEntries, undoEntries } from "../src/entries";
import { type FieldRef, numberRefs } from "../src/extract";
import { newPromptBudget } from "../src/fill";
import { CONFIDENT, matchField } from "../src/match";
import { normalizeLabel } from "../src/normalize";
import {
  VERIFIED_ADAPTERS,
  adapterForHost,
  ashbyAdapter,
  detectPanel,
  greenhouseAdapter,
  icimsAdapter,
  smartRecruitersAdapter,
  structuralAdapter,
  workdayAdapter,
} from "../src/sectionadapters";
import { sectionOf, unprefixSectionLabel } from "../src/sections";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

// --- lightweight fake DOM (same contract as workdayentries.test.ts) ------------------------------

class FEl {
  nodeType = 1;
  parent: FEl | null = null;
  children: FEl[] = [];
  attrs: Record<string, string> = {};
  value = "";
  onclick: (() => void) | null = null;
  constructor(public ownerDocument: FDoc, public localName: string, attrs: Record<string, string> = {}, public text = "") {
    this.attrs = { ...attrs };
  }
  get parentElement(): FEl | null { return this.parent; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  get isConnected(): boolean { let n: FEl = this; while (n.parent) n = n.parent; return n === this.ownerDocument.body; }
  append(c: FEl): FEl { c.parent = this; this.children.push(c); return c; }
  insertBefore(c: FEl, ref: FEl): FEl { c.parent = this; this.children.splice(this.children.indexOf(ref), 0, c); return c; }
  remove(): void { if (this.parent) { this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; } }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  hasAttribute(n: string): boolean { return n in this.attrs; }
  contains(o: FEl | null): boolean { for (let n = o; n; n = n.parent) if (n === this) return true; return false; }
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
  querySelectorAll(sel: string): FEl[] {
    const out: FEl[] = [];
    const walk = (el: FEl): void => {
      for (const c of el.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

class FDoc {
  nodeType = 9;
  body: FEl = new FEl(this, "body");
  el(tag: string, attrs: Record<string, string> = {}, text = ""): FEl { return new FEl(this, tag, attrs, text); }
  querySelectorAll(sel: string): FEl[] { return this.body.querySelectorAll(sel); }
}

const click = (el: Element): void => { (el as unknown as FEl).onclick?.(); };

const fieldsOf = (root: FEl | FDoc): FieldRef[] => {
  const refs: FieldRef[] = root.querySelectorAll("input").map(el => ({
    info: {
      kind: (el.attrs["data-kind"] as FieldInfo["kind"]) ?? "text",
      label: el.attrs["data-label"] ?? "",
      name: el.attrs["name"] ?? "",
      autocomplete: el.attrs["autocomplete"] ?? "",
      automationId: el.attrs["data-automation-id"] ?? "",
      options: [],
      required: false,
      value: el.value ? [el.value] : [],
    },
    els: [el as unknown as HTMLElement],
    widget: "native",
    manual: "",
  }));
  numberRefs(refs);
  return refs;
};

const readOf = (r: FieldRef): string[] => {
  const el = r.els[0] as unknown as FEl;
  return el.value ? [el.value] : [];
};

const answer = (key: string, value: string[] = ["Synthetic"], labels: string[] = []): Answer => ({
  key,
  labels,
  kind: "text",
  value,
  sensitivity: "standard",
  signatures: [],
  uses: 1,
  fills: 0,
  updatedAt: "2026-01-01T00:00:00.000Z",
  review: false,
});

const bankOf = (...as: Answer[]) => {
  const b = emptyBank();
  for (const a of as) b.answers[a.key] = a;
  return b;
};

const field = (p: Partial<FieldInfo>): FieldInfo => ({
  kind: "text",
  label: "",
  name: "",
  autocomplete: "",
  automationId: "",
  options: [],
  required: false,
  value: [],
  ...p,
});

function depsFor(doc: FDoc, host: string, bank = emptyBank(), over: Partial<EntriesDeps> = {}): EntriesDeps {
  return {
    root: doc as unknown as ParentNode,
    host,
    scan: r => fieldsOf(r as unknown as FEl | FDoc),
    read: readOf,
    click,
    usable: info => matchField(info, bank, host, Date.now(), null) !== null,
    budget: newPromptBudget(),
    ...over,
  };
}

// --- Portal DOM builders -------------------------------------------------------------------------

interface PortalPage {
  doc: FDoc;
  log: string[];
  sections: Map<string, FEl>;
}

function buildGreenhousePage(specs: Array<{ id: string; heading: string; entryClass: string; fields: string[]; initial?: number }>): PortalPage {
  const doc = new FDoc();
  const log: string[] = [];
  const sections = new Map<string, FEl>();
  for (const s of specs) {
    const sec = doc.body.append(doc.el("div", { id: s.id }));
    sec.append(doc.el("h3", {}, s.heading));
    const addBtn = sec.append(doc.el("a", { id: "add_" + s.entryClass, role: "button", class: "add-another" }, "Add another"));
    let seq = 0;
    const addEntry = () => {
      seq++;
      const entry = doc.el("div", { class: s.entryClass, "data-entry-id": `${s.id}-e-${seq}` });
      const rm = entry.append(doc.el("button", { class: "remove-entry", "data-qa": "remove-" + s.entryClass }, "Remove"));
      rm.onclick = () => { log.push(`delete:${s.id}:${seq}`); entry.remove(); };
      for (const lbl of s.fields) {
        entry.append(doc.el("input", { "data-label": lbl, name: `${s.entryClass}[${seq}][${lbl.toLowerCase()}]` }));
      }
      sec.insertBefore(entry, addBtn);
    };
    for (let i = 0; i < (s.initial ?? 0); i++) addEntry();
    addBtn.onclick = () => { log.push(`add:${s.id}`); addEntry(); };
    sections.set(s.id, sec);
  }
  return { doc, log, sections };
}

function buildAshbyPage(specs: Array<{ key: string; heading: string; fields: string[]; initial?: number }>): PortalPage {
  const doc = new FDoc();
  const log: string[] = [];
  const sections = new Map<string, FEl>();
  for (const s of specs) {
    const sec = doc.body.append(doc.el("div", { "data-ashby-section": s.key, class: "ashby-application-form-section" }));
    sec.append(doc.el("h2", {}, s.heading));
    const addBtn = sec.append(doc.el("button", { "data-testid": `add-entry-${s.key}` }, "+ Add Entry"));
    let seq = 0;
    const addEntry = () => {
      seq++;
      const entry = doc.el("div", { "data-ashby-entry": "true", "data-entry-id": `ashby-${s.key}-${seq}`, class: "ashby-application-form-entry" });
      const rm = entry.append(doc.el("button", { "data-testid": `remove-entry-${seq}`, "aria-label": "Remove entry" }, "Remove"));
      rm.onclick = () => { log.push(`delete:${s.key}:${seq}`); entry.remove(); };
      for (const lbl of s.fields) {
        entry.append(doc.el("input", { "data-label": lbl, name: `${s.key}_${seq}_${lbl}` }));
      }
      sec.insertBefore(entry, addBtn);
    };
    for (let i = 0; i < (s.initial ?? 0); i++) addEntry();
    addBtn.onclick = () => { log.push(`add:${s.key}`); addEntry(); };
    sections.set(s.key, sec);
  }
  return { doc, log, sections };
}

function buildSmartRecruitersPage(specs: Array<{ testId: string; entryTestId: string; heading: string; fields: string[]; initial?: number }>): PortalPage {
  const doc = new FDoc();
  const log: string[] = [];
  const sections = new Map<string, FEl>();
  for (const s of specs) {
    const sec = doc.body.append(doc.el("section", { "data-test": s.testId }));
    sec.append(doc.el("h3", {}, s.heading));
    const addBtn = sec.append(doc.el("button", { "data-test": `add-${s.testId.replace(/-section$/, "")}` }, "Add"));
    let seq = 0;
    const addEntry = () => {
      seq++;
      const entry = doc.el("div", { "data-test": s.entryTestId, "data-entry-id": `sr-${s.testId}-${seq}` });
      const rm = entry.append(doc.el("button", { "data-test": "delete-entry" }, "Delete"));
      rm.onclick = () => { log.push(`delete:${s.testId}:${seq}`); entry.remove(); };
      for (const lbl of s.fields) {
        entry.append(doc.el("input", { "data-label": lbl, name: `${s.testId}_${seq}_${lbl}` }));
      }
      sec.insertBefore(entry, addBtn);
    };
    for (let i = 0; i < (s.initial ?? 0); i++) addEntry();
    addBtn.onclick = () => { log.push(`add:${s.testId}`); addEntry(); };
    sections.set(s.testId, sec);
  }
  return { doc, log, sections };
}

function buildIcimsPage(specs: Array<{ id: string; heading: string; fields: string[]; initial?: number }>): PortalPage {
  const doc = new FDoc();
  const log: string[] = [];
  const sections = new Map<string, FEl>();
  for (const s of specs) {
    const sec = doc.body.append(doc.el("div", { id: s.id, class: "iCIMS_FieldCollection" }));
    sec.append(doc.el("h4", {}, s.heading));
    const addBtn = sec.append(doc.el("button", { class: "iCIMS_AddButton", id: `${s.id}_AddButton` }, "Add More"));
    let seq = 0;
    const addEntry = () => {
      seq++;
      const entry = doc.el("div", { id: `iCIMS_Entry_${s.id}_${seq}`, class: "iCIMS_FieldCollectionEntry" });
      const rm = entry.append(doc.el("button", { class: "iCIMS_RemoveButton", id: `${s.id}_Remove_${seq}` }, "Remove"));
      rm.onclick = () => { log.push(`delete:${s.id}:${seq}`); entry.remove(); };
      for (const lbl of s.fields) {
        entry.append(doc.el("input", { "data-label": lbl, name: `${s.id}_${seq}_${lbl}` }));
      }
      sec.insertBefore(entry, addBtn);
    };
    for (let i = 0; i < (s.initial ?? 0); i++) addEntry();
    addBtn.onclick = () => { log.push(`add:${s.id}`); addEntry(); };
    sections.set(s.id, sec);
  }
  return { doc, log, sections };
}

beforeEach(() => {
  resetEntries();
  resetEntryMemo();
  ENTRY_LIMITS.appearMs = 500;
  ENTRY_LIMITS.goneMs = 500;
});

// --- 1. Host matching & registry -----------------------------------------------------------------

describe("section adapter registry and strict host matching", () => {
  test("verified adapters match their official domains and subdomains, rejecting look-alikes", () => {
    const cases: Array<{ adapter: typeof workdayAdapter; good: string[]; bad: string[] }> = [
      {
        adapter: workdayAdapter,
        good: ["wd5.myworkdayjobs.com", "wd1.myworkdaysite.com", "workday.com", "MYWORKDAYJOBS.COM."],
        bad: ["", "myworkdayjobs.com.evil.example", "evilworkday.com", "127.0.0.1"],
      },
      {
        adapter: greenhouseAdapter,
        good: ["boards.greenhouse.io", "job-boards.greenhouse.io", "greenhouse.io"],
        bad: ["", "greenhouse.io.evil.example", "mygreenhouse.io", "careers.example.com"],
      },
      {
        adapter: ashbyAdapter,
        good: ["jobs.ashbyhq.com", "ashbyhq.com"],
        bad: ["", "ashbyhq.com.example.net", "fakeashbyhq.com"],
      },
      {
        adapter: smartRecruitersAdapter,
        good: ["jobs.smartrecruiters.com", "smartrecruiters.com"],
        bad: ["", "smartrecruiters.com.evil.example", "not-smartrecruiters.com"],
      },
      {
        adapter: icimsAdapter,
        good: ["careers-acme.icims.com", "icims.com"],
        bad: ["", "icims.com.example.org", "fakeicims.com"],
      },
    ];
    for (const c of cases) {
      expect(c.adapter.canMutate).toBe(true);
      for (const h of c.good) expect(adapterForHost(h)).toBe(c.adapter);
      for (const h of c.bad) expect(adapterForHost(h)).toBe(structuralAdapter);
    }
    expect(VERIFIED_ADAPTERS.length).toBe(5);
    expect(structuralAdapter.canMutate).toBe(false);
  });
});

// --- 2. Verified ATS adapters: discovery, entries, Add/Delete, runEntries lifecycle --------------

describe("Greenhouse adapter", () => {
  test("detects sections, enumerates entries in document order, locates Add/Delete, and runs probe + top-up + undo", async () => {
    const pg = buildGreenhousePage([
      { id: "employment_section", heading: "Employment", entryClass: "employment", fields: ["Job Title", "Company", "Location"] },
      { id: "education_section", heading: "Education", entryClass: "education", fields: ["School", "Degree", "Location"] },
    ]);
    const host = "boards.greenhouse.io";
    const secs = greenhouseAdapter.findSections(pg.doc as unknown as ParentNode);
    expect(secs.map(s => [s.id, s.name])).toEqual([["employment_section", "Employment"], ["education_section", "Education"]]);
    expect(greenhouseAdapter.addButton(secs[0]!.el)).not.toBeNull();

    const bank = bankOf(
      answer("job title", ["Engineer"]),
      answer("job title vani section 2", ["Senior Engineer"]),
      answer("company", ["Acme"]),
      answer("company vani section 2", ["Beta"]),
    );
    const d = depsFor(pg.doc, host, bank);
    const res = await runEntries(d, "fill");
    expect(res.added).toBe(2);
    expect(greenhouseAdapter.entriesOf(secs[0]!.el).length).toBe(2);
    // Education probe found no saved answers and was cleanly rolled back.
    expect(greenhouseAdapter.entriesOf(secs[1]!.el).length).toBe(0);
    expect(pg.log.some(x => x.startsWith("delete:education_section:"))).toBe(true);

    // Undo removes the 2 Fill-added Employment entries.
    const undone = await undoEntries(d, new Set(), new Set());
    expect(undone).toEqual({ deleted: 2, kept: 0, stuck: 0 });
    expect(greenhouseAdapter.entriesOf(secs[0]!.el).length).toBe(0);
  });
});

describe("Ashby adapter", () => {
  test("detects sections, expands entries on Fill, ignores non-fill trigger, and sweeps untouched entries", async () => {
    const pg = buildAshbyPage([
      { key: "work-experience", heading: "Work Experience", fields: ["Job Title", "Description"] },
      { key: "education", heading: "Education", fields: ["School", "Description"] },
    ]);
    const host = "jobs.ashbyhq.com";
    const bank = bankOf(
      answer("job title", ["Staff Engineer"]),
      answer("job title vani section 2", ["Engineer"]),
      answer("school", ["State University"]),
    );
    const d = depsFor(pg.doc, host, bank);
    // Non-fill trigger must never click Add.
    const stepRes = await runEntries(d, "step");
    expect(stepRes).toEqual({ added: 0, notes: [] });
    expect(pg.log).toEqual([]);

    const fillRes = await runEntries(d, "fill");
    expect(fillRes.added).toBe(3);
    const secs = ashbyAdapter.findSections(pg.doc as unknown as ParentNode);
    expect(ashbyAdapter.entriesOf(secs[0]!.el).length).toBe(2);
    expect(ashbyAdapter.entriesOf(secs[1]!.el).length).toBe(1);
    expect(ashbyAdapter.deleteButton(ashbyAdapter.entriesOf(secs[0]!.el)[0]!.el)).not.toBeNull();

    const swept = await sweepEmptyEntries(d);
    expect(swept).toEqual({ removed: 3, stuck: 0, left: 0 });
  });
});

describe("SmartRecruiters adapter", () => {
  test("detects sections, enumerates entries in document order, and expands to saved entry count", async () => {
    const pg = buildSmartRecruitersPage([
      { testId: "experience-section", entryTestId: "experience-entry", heading: "Experience", fields: ["Job Title", "Location"], initial: 1 },
      { testId: "education-section", entryTestId: "education-entry", heading: "Education", fields: ["School", "Location"] },
    ]);
    const host = "jobs.smartrecruiters.com";
    const bank = bankOf(
      answer("job title", ["Lead Engineer"]),
      answer("job title vani section 2", ["Engineer"]),
      answer("job title vani section 3", ["Intern"]),
    );
    const secs = smartRecruitersAdapter.findSections(pg.doc as unknown as ParentNode);
    expect(secs.map(s => s.name)).toEqual(["Experience", "Education"]);
    expect(smartRecruitersAdapter.entriesOf(secs[0]!.el).length).toBe(1);

    const res = await runEntries(depsFor(pg.doc, host, bank), "fill");
    expect(res.added).toBe(2);
    expect(smartRecruitersAdapter.entriesOf(secs[0]!.el).length).toBe(3);
    expect(smartRecruitersAdapter.entriesOf(secs[1]!.el).length).toBe(0);
  });
});

describe("iCIMS adapter", () => {
  test("detects field collections, enumerates entries in document order, and expands/rolls back cleanly", async () => {
    const pg = buildIcimsPage([
      { id: "iCIMS_Section_Work", heading: "Work History", fields: ["Job Title", "Company"] },
      { id: "iCIMS_Section_Edu", heading: "Education", fields: ["School", "Degree"] },
    ]);
    const host = "careers-acme.icims.com";
    const bank = bankOf(
      answer("job title", ["Architect"]),
      answer("job title vani section 2", ["Developer"]),
    );
    const secs = icimsAdapter.findSections(pg.doc as unknown as ParentNode);
    expect(secs.map(s => s.name)).toEqual(["Work History", "Education"]);
    expect(icimsAdapter.addButton(secs[0]!.el)).not.toBeNull();

    const res = await runEntries(depsFor(pg.doc, host, bank), "fill");
    expect(res.added).toBe(2);
    expect(icimsAdapter.entriesOf(secs[0]!.el).length).toBe(2);
    expect(icimsAdapter.entriesOf(secs[1]!.el).length).toBe(0);
    expect(icimsAdapter.deleteButton(icimsAdapter.entriesOf(secs[0]!.el)[0]!.el)).not.toBeNull();
  });
});

// --- 3. Unknown portals: read-only structural container fallback ---------------------------------

describe("unknown portal read-only structural fallback", () => {
  test("never clicks Add or Delete buttons on unknown portals", async () => {
    const doc = new FDoc();
    const log: string[] = [];
    const sec = doc.body.append(doc.el("section", { id: "work-history" }));
    sec.append(doc.el("h3", {}, "Work History"));
    const add = sec.append(doc.el("button", {}, "Add Job"));
    add.onclick = () => log.push("add-clicked");
    for (let i = 1; i <= 2; i++) {
      const card = sec.insertBefore(doc.el("div", { class: "job-card" }), add);
      card.append(doc.el("input", { "data-label": "Job Title", name: `jobs[${i}].title` }));
      const del = card.append(doc.el("button", {}, "Delete"));
      del.onclick = () => log.push("delete-clicked");
    }

    const host = "careers.unknown-company.example";
    const adapter = adapterForHost(host);
    expect(adapter).toBe(structuralAdapter);
    expect(adapter.canMutate).toBe(false);
    expect(adapter.addButton(sec as unknown as Element)).toBeNull();
    expect(adapter.deleteButton(sec.children[1]! as unknown as HTMLElement)).toBeNull();

    const bank = bankOf(
      answer("job title", ["Engineer"]),
      answer("job title vani section 2", ["Senior Engineer"]),
      answer("job title vani section 3", ["Staff Engineer"]),
    );
    const d = depsFor(doc, host, bank);
    expect(await runEntries(d, "fill")).toEqual({ added: 0, notes: [] });
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 0, stuck: 0, left: 0 });
    expect(await undoEntries(d, new Set(), new Set())).toEqual({ deleted: 0, kept: 0, stuck: 0 });
    expect(log).toEqual([]);
  });

  test("assigns stable entry ordinals when a conditional field hides in entry 1", () => {
    const doc = new FDoc();
    const sec = doc.body.append(doc.el("section", { id: "work-history" }));
    sec.append(doc.el("h3", {}, "Work History"));

    // Entry 1: "Current role" is checked, so End Date is hidden.
    const e1 = sec.append(doc.el("div", { class: "job-card" }));
    e1.append(doc.el("input", { "data-label": "Job Title", name: "jobs[0].title" }));
    e1.append(doc.el("input", { "data-label": "Company", name: "jobs[0].company" }));

    // Entry 2: has End Date.
    const e2 = sec.append(doc.el("div", { class: "job-card" }));
    e2.append(doc.el("input", { "data-label": "Job Title", name: "jobs[1].title" }));
    e2.append(doc.el("input", { "data-label": "Company", name: "jobs[1].company" }));
    e2.append(doc.el("input", { "data-label": "End Date", name: "jobs[1].endDate" }));

    // Entry 3: has End Date.
    const e3 = sec.append(doc.el("div", { class: "job-card" }));
    e3.append(doc.el("input", { "data-label": "Job Title", name: "jobs[2].title" }));
    e3.append(doc.el("input", { "data-label": "Company", name: "jobs[2].company" }));
    e3.append(doc.el("input", { "data-label": "End Date", name: "jobs[2].endDate" }));

    const refs = fieldsOf(doc);
    const endDates = refs.filter(r => r.info.label.includes("End Date"));
    // Entry 2 keeps index 2 and Entry 3 keeps index 3 (never shifted to 1 and 2).
    expect(endDates.map(r => [r.info.label, r.entry?.n])).toEqual([
      ["Work History End Date (vani section 2)", 2],
      ["Work History End Date (vani section 3)", 3],
    ]);
    const titles = refs.filter(r => r.info.label.includes("Job Title"));
    expect(titles.map(r => r.info.label)).toEqual([
      "Job Title",
      "Job Title (vani section 2)",
      "Job Title (vani section 3)",
    ]);
  });

  test("does not group unrelated sibling single-field wrappers as repeating entries", () => {
    const doc = new FDoc();
    const form = doc.body.append(doc.el("form"));
    const f1 = form.append(doc.el("div", { class: "field" }));
    const i1 = f1.append(doc.el("input", { "data-label": "First Name", name: "first_name" }));
    const f2 = form.append(doc.el("div", { class: "field" }));
    const i2 = f2.append(doc.el("input", { "data-label": "Last Name", name: "last_name" }));

    expect(detectPanel(i1 as unknown as Element)).toBeNull();
    expect(detectPanel(i2 as unknown as Element)).toBeNull();
  });
});

// --- 4. Section-scoped keys & cross-section isolation --------------------------------------------

describe("section-scoped keys prevent cross-section green mis-fills", () => {
  function makeWorkdayTwoSections(weFields: string[], eduFields: string[], entries = 2): FDoc {
    const doc = new FDoc();
    const addWdSec = (name: string, fields: string[]) => {
      const slug = name.replace(/\s+/g, "-");
      const group = doc.body.append(doc.el("div", { role: "group", "aria-labelledby": slug + "-section" }));
      group.append(doc.el("h4", { id: slug + "-section" }, name));
      for (let n = 1; n <= entries; n++) {
        const pid = `${slug}-${n}-panel`;
        const entry = group.append(doc.el("div", { role: "group", "aria-labelledby": pid }));
        const head = entry.append(doc.el("div"));
        head.append(doc.el("h5", { id: pid }, `${name} ${n}`));
        for (const lbl of fields) {
          entry.append(doc.el("input", { "data-label": lbl, name: `${slug}-${n}--${lbl}` }));
        }
      }
      group.append(doc.el("button", { "data-automation-id": "add-button" }, "Add Another"));
    };
    addWdSec("Work Experience", weFields);
    addWdSec("Education", eduFields);
    return doc;
  }

  test("Location and Description inside Work Experience and Education produce distinct bank keys", () => {
    const doc = makeWorkdayTwoSections(["Job Title", "Location", "Description"], ["School", "Location", "Description"], 2);
    const refs = fieldsOf(doc);
    const keys = refs.map(r => answerKey(r.info));
    expect(keys).toEqual([
      "job title",
      "work experience location",
      "work experience description",
      "job title vani section 2",
      "work experience location vani section 2",
      "work experience description vani section 2",
      "school",
      "education location",
      "education description",
      "school vani section 2",
      "education location vani section 2",
      "education description vani section 2",
    ]);
    // All 12 keys are distinct.
    expect(new Set(keys).size).toBe(12);
  });

  test("Work Experience Location never mis-fills green into Education Location (and vice versa)", () => {
    const doc = makeWorkdayTwoSections(["Job Title", "Location", "Description"], ["School", "Location", "Description"], 1);
    const refs = fieldsOf(doc);
    const weLoc = refs.find(r => r.info.label === "Work Experience Location")!.info;
    const weDesc = refs.find(r => r.info.label === "Work Experience Description")!.info;
    const eduLoc = refs.find(r => r.info.label === "Education Location")!.info;
    const eduDesc = refs.find(r => r.info.label === "Education Description")!.info;

    const bank = bankOf(
      answer("work experience location", ["San Francisco, CA"]),
      answer("work experience description", ["Built distributed systems"]),
    );

    const mWeLoc = matchField(weLoc, bank, "acme.wd5.myworkdayjobs.com");
    expect(mWeLoc?.value).toEqual(["San Francisco, CA"]);
    expect(mWeLoc?.review).toBe(false);
    expect(mWeLoc!.score).toBeGreaterThanOrEqual(CONFIDENT);

    const mWeDesc = matchField(weDesc, bank, "acme.wd5.myworkdayjobs.com");
    expect(mWeDesc?.value).toEqual(["Built distributed systems"]);
    expect(mWeDesc?.review).toBe(false);

    // Education Location and Description must NOT match Work Experience answers at all.
    expect(matchField(eduLoc, bank, "acme.wd5.myworkdayjobs.com")).toBeNull();
    expect(matchField(eduDesc, bank, "acme.wd5.myworkdayjobs.com")).toBeNull();
  });

  test("long section names respect MAX_SECTION_NAME and never truncate (vani section N)", () => {
    const doc = new FDoc();
    const longHeading = "Professional Work Experience And Employment History Details For Applicants";
    const group = doc.body.append(doc.el("div", { role: "group", "aria-labelledby": "Long-section" }));
    group.append(doc.el("h4", { id: "Long-section" }, longHeading));
    for (let n = 1; n <= 2; n++) {
      const pid = `Long-${n}-panel`;
      const entry = group.append(doc.el("div", { role: "group", "aria-labelledby": pid }));
      entry.append(doc.el("input", { "data-label": "Location", name: `loc_${n}` }));
    }
    const refs = fieldsOf(doc);
    const second = refs[1]!;
    expect(sectionOf(normalizeLabel(second.info.label))).toBe(2);
    expect(second.info.sectionName!.length).toBeLessThanOrEqual(40);
    expect(normalizeLabel(second.info.label).endsWith("vani section 2")).toBe(true);
  });
});

// --- 5. Backward compatibility with v1 Bank ------------------------------------------------------

describe("v1 bank backward compatibility for legacy unprefixed answers", () => {
  const NOW = new Date("2026-12-09T12:00:00Z");

  test("legacy unprefixed answers offer yellow review suggestions for section-scoped fields", () => {
    const bank = bankOf(
      answer("location", ["Austin, TX"]),
      answer("location vani section 2", ["Seattle, WA"]),
      answer("description", ["Legacy summary text"]),
    );
    expect(bank.version).toBe(1);

    const m1 = matchField(field({ label: "Work Experience Location", sectionName: "work experience" }), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime());
    expect(m1?.value).toEqual(["Austin, TX"]);
    expect(m1?.review).toBe(true);
    expect(m1!.score).toBeLessThan(CONFIDENT);

    const m2 = matchField(field({ label: "Work Experience Location (vani section 2)", sectionName: "work experience" }), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime());
    expect(m2?.value).toEqual(["Seattle, WA"]);
    expect(m2?.review).toBe(true);
    expect(m2!.score).toBeLessThan(CONFIDENT);

    // Also works without runtime sectionName via known section prefix detection.
    const m3 = matchField(field({ label: "Education Description" }), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime());
    expect(m3?.value).toEqual(["Legacy summary text"]);
    expect(m3?.review).toBe(true);
    expect(m3!.score).toBeLessThan(CONFIDENT);
  });

  test("section-scoped answers outrank legacy unprefixed answers and fill green", () => {
    const bank = bankOf(
      answer("location", ["Legacy City"]),
      answer("work experience location", ["San Francisco, CA"]),
    );
    const mWe = matchField(field({ label: "Work Experience Location", sectionName: "work experience" }), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime());
    expect(mWe?.value).toEqual(["San Francisco, CA"]);
    expect(mWe?.review).toBe(false);
    expect(mWe!.score).toBeGreaterThanOrEqual(CONFIDENT);

    // Education still falls back to legacy at yellow review without touching Work Experience's answer.
    const mEdu = matchField(field({ label: "Education Location", sectionName: "education" }), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime());
    expect(mEdu?.value).toEqual(["Legacy City"]);
    expect(mEdu?.review).toBe(true);
    expect(mEdu!.score).toBeLessThan(CONFIDENT);
  });

  test("saving section-scoped answers creates distinct keys without overwriting legacy unprefixed or other-section answers", () => {
    const bank = bankOf(answer("location", ["Legacy City"]));
    const owners = ownerIndex(bank.answers);
    // ownerIndex does not claim legacy unprefixed "location" as owner of "Work Experience Location".
    expect(owners.find(field({ label: "Work Experience Location", sectionName: "work experience" }), "standard")).toBeUndefined();

    const afterWe = mergeCapture(
      bank,
      [field({ label: "Work Experience Location", sectionName: "work experience", value: ["San Francisco, CA"] })],
      "acme.wd5.myworkdayjobs.com",
      NOW,
    ).bank;
    expect(afterWe.version).toBe(1);
    expect(afterWe.answers["work experience location"]?.value).toEqual(["San Francisco, CA"]);
    expect(afterWe.answers["location"]?.value).toEqual(["Legacy City"]);

    const afterEdu = mergeCapture(
      afterWe,
      [field({ label: "Education Location", sectionName: "education", value: ["Boston, MA"] })],
      "acme.wd5.myworkdayjobs.com",
      NOW,
    ).bank;
    expect(afterEdu.answers["work experience location"]?.value).toEqual(["San Francisco, CA"]);
    expect(afterEdu.answers["education location"]?.value).toEqual(["Boston, MA"]);
    expect(afterEdu.answers["location"]?.value).toEqual(["Legacy City"]);

    // ownerIndex now finds the exact section-scoped owner first.
    const owners2 = ownerIndex(afterEdu.answers);
    expect(owners2.find(field({ label: "Work Experience Location", sectionName: "work experience" }), "standard")?.key).toBe("work experience location");
    expect(owners2.find(field({ label: "Education Location", sectionName: "education" }), "standard")?.key).toBe("education location");
  });

  test("unprefixSectionLabel decomposes both explicit sectionName and known prefixes", () => {
    expect(unprefixSectionLabel("work experience location")).toEqual({ section: "work experience", unprefixed: "location" });
    expect(unprefixSectionLabel("work experience location vani section 2")).toEqual({ section: "work experience", unprefixed: "location vani section 2" });
    expect(unprefixSectionLabel("military service location", "Military Service")).toEqual({ section: "military service", unprefixed: "location" });
    expect(unprefixSectionLabel("job title")).toBeNull();
  });
});
