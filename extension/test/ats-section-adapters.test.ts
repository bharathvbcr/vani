// Tests for per-ATS repeating-section adapters (Workday including myworkday.com, Greenhouse,
// Lever, Ashby, iCIMS, SuccessFactors, SmartRecruiters): host classification, empty-section
// probing, top-up, untouched-entry sweep, Undo, canDelete guard, and non-ATS zero-click guard.
// Synthetic values only.
import { beforeEach, describe, expect, test } from "bun:test";
import { type FieldRef, numberRefs } from "../src/extract";
import {
  ENTRY_LIMITS,
  type EntriesDeps,
  type SectionAdapter,
  adapterForHost,
  entriesCount,
  findSections,
  isWorkdayHost,
  resetEntries,
  resetEntryMemo,
  runEntries,
  sweepEmptyEntries,
  undoEntries,
} from "../src/entries";
import { newPromptBudget } from "../src/fill";
import { matchField } from "../src/match";
import { greenhouseAdapter } from "../src/sectionadapters";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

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
  remove(): void {
    if (this.parent) {
      this.parent.children = this.parent.children.filter(c => c !== this);
      this.parent = null;
    }
  }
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
    const walk = (el: FEl): void => { for (const c of el.children) { if (c.matches(sel)) out.push(c); walk(c); } };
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

interface PortalSpec {
  name: string;
  host: string;
  secAttrs: (slug: string) => Record<string, string>;
  entryAttrs: (slug: string, n: number) => Record<string, string>;
  addAttrs: Record<string, string>;
  delAttrs: Record<string, string>;
}

const PORTALS: readonly PortalSpec[] = [
  {
    name: "Greenhouse",
    host: "job-boards.greenhouse.io",
    secAttrs: slug => ({ class: slug === "Education" ? "education--container" : "employment--container", id: `${slug}-sec` }),
    entryAttrs: (slug, n) => ({ class: slug === "Education" ? "education--form" : "employment--form", id: `${slug}-entry-${n}` }),
    addAttrs: { class: "add-another-button" },
    delAttrs: { class: "remove-employment", "data-qa": "remove-entry" },
  },
  {
    name: "Lever",
    host: "jobs.lever.co",
    secAttrs: slug => ({ class: "lever-repeatable-section", "data-qa": "repeatable-section", id: `${slug}-sec` }),
    entryAttrs: (slug, n) => ({ class: "lever-repeatable-entry", "data-qa": "repeatable-entry", id: `${slug}-entry-${n}` }),
    addAttrs: { "data-qa": "add-entry" },
    delAttrs: { "data-qa": "remove-entry" },
  },
  {
    name: "Ashby",
    host: "jobs.ashbyhq.com",
    secAttrs: slug => ({ "data-ashby-repeatable-section": slug, id: `${slug}-sec` }),
    entryAttrs: (slug, n) => ({ "data-ashby-repeatable-entry": `${slug}-${n}`, id: `${slug}-entry-${n}` }),
    addAttrs: { "data-ashby-add-entry": "true" },
    delAttrs: { "data-ashby-remove-entry": "true" },
  },
  {
    name: "iCIMS",
    host: "careers-acme.icims.com",
    secAttrs: slug => ({ class: "iCIMS_RepeatableSection", id: `${slug}-sec` }),
    entryAttrs: (slug, n) => ({ class: "iCIMS_RepeatableEntry", id: `${slug}-entry-${n}` }),
    addAttrs: { class: "iCIMS_AddMoreButton" },
    delAttrs: { class: "iCIMS_RemoveButton" },
  },
  {
    name: "SuccessFactors",
    host: "career4.successfactors.com",
    secAttrs: slug => ({ class: "rcmBackgroundSection", id: `${slug}-sec` }),
    entryAttrs: (slug, n) => ({ class: "rcmBackgroundEntry", id: `${slug}-entry-${n}` }),
    addAttrs: { class: "rcmAddBackgroundButton" },
    delAttrs: { class: "rcmDeleteBackgroundButton" },
  },
  {
    name: "SmartRecruiters",
    host: "jobs.smartrecruiters.com",
    secAttrs: slug => ({ "data-test": slug === "Education" ? "education-section" : "experience-section", id: `${slug}-sec` }),
    entryAttrs: (slug, n) => ({ "data-test": slug === "Education" ? "education-entry" : "experience-entry", id: `${slug}-entry-${n}` }),
    addAttrs: { "data-test": "add-entry" },
    delAttrs: { "data-test": "delete-entry" },
  },
];

function buildPortalSection(
  doc: FDoc,
  log: string[],
  spec: PortalSpec,
  heading: string,
  fields: string[],
  initialEntries = 0,
): FEl {
  const slug = heading.replace(/\s+/g, "-");
  const sec = doc.body.append(doc.el("section", spec.secAttrs(slug)));
  sec.append(doc.el("h3", {}, heading));
  const addBtn = sec.append(doc.el("button", spec.addAttrs, "Add"));
  let seq = 0;

  const makeEntry = (): FEl => {
    seq++;
    const num = seq;
    const entry = doc.el("div", spec.entryAttrs(slug, num));
    const delBtn = entry.append(doc.el("button", spec.delAttrs, "Remove"));
    delBtn.onclick = () => { log.push(`delete:${slug}:${num}`); entry.remove(); };
    for (const f of fields) {
      const [label, kind = "text"] = f.split("|");
      entry.append(doc.el("input", { "data-label": label!, "data-kind": kind, name: `${slug}_${num}_${label}` }));
    }
    return entry;
  };

  for (let i = 0; i < initialEntries; i++) sec.insertBefore(makeEntry(), addBtn);
  addBtn.onclick = () => { log.push(`add:${slug}`); sec.insertBefore(makeEntry(), addBtn); };
  return sec;
}

function buildWorkdaySection(doc: FDoc, log: string[], heading: string, fields: string[], initialEntries = 0): FEl {
  const slug = heading.replace(/\s+/g, "-");
  const sec = doc.body.append(doc.el("div", { role: "group", "aria-labelledby": `${slug}-section` }));
  sec.append(doc.el("h4", { id: `${slug}-section` }, heading));
  const addBtn = sec.append(doc.el("button", { "data-automation-id": "add-button" }, "Add"));
  let seq = 0;
  const makeEntry = (): FEl => {
    seq++;
    const id = `${slug}-${seq}-panel`;
    const entry = doc.el("div", { role: "group", "aria-labelledby": id });
    const head = entry.append(doc.el("div"));
    head.append(doc.el("h5", { id }, `${heading} ${seq}`));
    const delBtn = head.append(doc.el("button", {}, "Delete"));
    delBtn.onclick = () => { log.push(`delete:${id}`); entry.remove(); };
    for (const f of fields) {
      const [label, kind = "text"] = f.split("|");
      entry.append(doc.el("input", { "data-label": label!, "data-kind": kind, name: `${slug}_${seq}_${label}` }));
    }
    return entry;
  };
  for (let i = 0; i < initialEntries; i++) sec.insertBefore(makeEntry(), addBtn);
  addBtn.onclick = () => { log.push(`add:${slug}`); sec.insertBefore(makeEntry(), addBtn); };
  return sec;
}

const scanFDoc = (root: FEl | FDoc): FieldRef[] => {
  const refs: FieldRef[] = root.querySelectorAll("input").map(el => ({
    info: {
      kind: (el.attrs["data-kind"] ?? "text") as FieldInfo["kind"],
      label: el.attrs["data-label"] ?? "",
      name: el.attrs["name"] ?? "",
      autocomplete: "",
      automationId: "",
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

const ans = (key: string, value: string, kind: FieldInfo["kind"] = "text"): Answer => ({
  key,
  labels: [key],
  kind,
  value: [value],
  sensitivity: "standard",
  signatures: [],
  uses: 1,
  fills: 0,
  updatedAt: "2026-06-01T00:00:00Z",
  review: false,
});

const bankOf = (...items: Answer[]) => {
  const b = emptyBank();
  for (const a of items) b.answers[a.key] = a;
  return b;
};

const makeDeps = (doc: FDoc, host: string, bank = emptyBank(), over: Partial<EntriesDeps> = {}): EntriesDeps => ({
  root: doc as unknown as ParentNode,
  host,
  scan: r => scanFDoc(r as unknown as FEl | FDoc),
  read: r => {
    const el = r.els[0] as unknown as FEl;
    return el.value ? [el.value] : [];
  },
  click: el => { (el as unknown as FEl).onclick?.(); },
  usable: info => matchField(info, bank, host, Date.now(), null) !== null,
  budget: newPromptBudget(),
  ...over,
});

const savedLimits = { ...ENTRY_LIMITS };
beforeEach(() => {
  resetEntries();
  resetEntryMemo();
  Object.assign(ENTRY_LIMITS, savedLimits);
});

describe("myworkday.com host classification and expansion", () => {
  test("classifyHost recognizes tenant.myworkday.com and myworkday.com as Workday", () => {
    for (const h of ["tenant.myworkday.com", "myworkday.com", "acme.wd5.myworkdayjobs.com", "wd5.myworkdaysite.com"]) {
      expect(isWorkdayHost(h)).toBe(true);
      expect(adapterForHost(h)?.host).toBe("workday");
    }
    for (const h of ["myworkday.com.evil.example", "notmyworkday.com", "careers.example.com", ""]) {
      expect(isWorkdayHost(h)).toBe(false);
    }
  });

  test("tenant.myworkday.com expands, sweeps, and rolls back repeating sections identically to myworkdayjobs.com", async () => {
    const doc = new FDoc();
    const log: string[] = [];
    buildWorkdaySection(doc, log, "Work Experience", ["Job Title", "Location"]);
    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
    );
    const deps = makeDeps(doc, "tenant.myworkday.com", bank);

    const res = await runEntries(deps, "fill");
    expect(res.added).toBe(2);
    expect(entriesCount()).toBe(2);

    // Fill entry 1 so sweep removes only untouched entry 2.
    const refs = scanFDoc(doc);
    (refs[0]!.els[0] as unknown as FEl).value = "Engineer";
    const swept = await sweepEmptyEntries(deps);
    expect(swept).toEqual({ removed: 1, stuck: 0, left: 0 });
    expect(entriesCount()).toBe(1);

    // Undo deletes entry 1 when it was written by Fill.
    const wrote = new Set<Element>([refs[0]!.els[0]!]);
    const undone = await undoEntries(deps, wrote, new Set());
    expect(undone).toEqual({ deleted: 1, kept: 0, stuck: 0 });
    expect(entriesCount()).toBe(0);
  });
});

for (const portal of PORTALS) {
  describe(`${portal.name} (${portal.host}) SectionAdapter`, () => {
    test("probes empty sections: keeps section with saved answers and deletes section without saved answers", async () => {
      const doc = new FDoc();
      const log: string[] = [];
      const work = buildPortalSection(doc, log, portal, "Work Experience", ["Job Title", "Location", "Description"]);
      const edu = buildPortalSection(doc, log, portal, "Education", ["School", "Location", "Description"]);
      const adapter = adapterForHost(portal.host)!;
      expect(adapter.host).toBe(portal.name.toLowerCase());
      expect(findSections(doc as unknown as ParentNode, portal.host).map(s => s.name)).toEqual(["Work Experience", "Education"]);

      const bank = bankOf(
        ans("work experience job title", "Staff Engineer"),
        ans("work experience location", "Austin, TX"),
        ans("work experience description", "Distributed systems"),
      );
      const res = await runEntries(makeDeps(doc, portal.host, bank), "fill");
      expect(res.added).toBe(1);
      expect(adapter.entriesOf(work as unknown as Element).length).toBe(1);
      expect(adapter.entriesOf(edu as unknown as Element).length).toBe(0);
      expect(log).toContain("add:Work-Experience");
      expect(log).toContain("add:Education");
      expect(log).toContain("delete:Education:1");
    });

    test("tops up from 1 existing entry to saved bank count, sweeps untouched entries, and rolls back on Undo", async () => {
      const doc = new FDoc();
      const log: string[] = [];
      const work = buildPortalSection(doc, log, portal, "Work Experience", ["Job Title", "Location"], 1);
      const adapter = adapterForHost(portal.host)!;

      const bank = bankOf(
        ans("work experience job title", "Engineer"),
        ans("work experience job title vani section 2", "Senior Engineer"),
        ans("work experience job title vani section 3", "Staff Engineer"),
      );
      const deps = makeDeps(doc, portal.host, bank);

      const res = await runEntries(deps, "fill");
      expect(res.added).toBe(2);
      expect(adapter.entriesOf(work as unknown as Element).length).toBe(3);
      expect(entriesCount()).toBe(2);

      // Simulate Fill writing entry 2 while entry 3 remains untouched -> sweep removes entry 3.
      const refs = scanFDoc(doc);
      const entry2Input = refs.find(r => r.info.label === "Work Experience Job Title (vani section 2)")!.els[0]!;
      (entry2Input as unknown as FEl).value = "Senior Engineer";
      const swept = await sweepEmptyEntries(deps);
      expect(swept).toEqual({ removed: 1, stuck: 0, left: 0 });
      expect(adapter.entriesOf(work as unknown as Element).length).toBe(2);

      // Undo removes entry 2 (Fill-created & Fill-written) and leaves pre-existing entry 1 intact.
      const undone = await undoEntries(deps, new Set<Element>([entry2Input]), new Set());
      expect(undone).toEqual({ deleted: 1, kept: 0, stuck: 0 });
      expect(adapter.entriesOf(work as unknown as Element).length).toBe(1);
    });

    test("Undo preserves Fill-created entry if the user edited it", async () => {
      const doc = new FDoc();
      const log: string[] = [];
      const work = buildPortalSection(doc, log, portal, "Work Experience", ["Job Title"], 1);
      const adapter = adapterForHost(portal.host)!;

      const bank = bankOf(
        ans("work experience job title", "Engineer"),
        ans("work experience job title vani section 2", "Senior Engineer"),
      );
      const deps = makeDeps(doc, portal.host, bank);
      await runEntries(deps, "fill");
      expect(adapter.entriesOf(work as unknown as Element).length).toBe(2);

      const refs = scanFDoc(doc);
      const entry2Input = refs.find(r => r.info.label === "Work Experience Job Title (vani section 2)")!.els[0]!;
      (entry2Input as unknown as FEl).value = "User Edited Title";
      const undone = await undoEntries(deps, new Set<Element>([entry2Input]), new Set<Element>([entry2Input]));
      expect(undone).toEqual({ deleted: 0, kept: 1, stuck: 0 });
      expect(adapter.entriesOf(work as unknown as Element).length).toBe(2);
    });
  });
}

describe("safety guardrails", () => {
  test("adapter with canDelete=false skips probing empty sections so no unremovable entry is created", async () => {
    const doc = new FDoc();
    const log: string[] = [];
    const gh = PORTALS[0]!;
    const sec = buildPortalSection(doc, log, gh, "Work Experience", ["Job Title"]);
    const noDeleteAdapter: SectionAdapter = { ...greenhouseAdapter, canDelete: false, deleteButton: () => null };
    const bank = bankOf(ans("work experience job title", "Engineer"));

    const res = await runEntries(makeDeps(doc, gh.host, bank, { adapter: noDeleteAdapter }), "fill");
    expect(res).toEqual({ added: 0, notes: [] });
    expect(log).toEqual([]);
    expect(greenhouseAdapter.entriesOf(sec as unknown as Element).length).toBe(0);
  });

  test("non-ATS and unregistered hosts record zero DOM clicks during runEntries", async () => {
    for (const host of ["careers.example.com", "example.com", "127.0.0.1", "acme.bamboohr.com", "acme.taleo.net"]) {
      const doc = new FDoc();
      const log: string[] = [];
      buildPortalSection(doc, log, PORTALS[0]!, "Work Experience", ["Job Title"], 1);
      buildWorkdaySection(doc, log, "Education", ["School"], 1);
      const bank = bankOf(
        ans("work experience job title", "Engineer"),
        ans("work experience job title vani section 2", "Senior Engineer"),
        ans("education school", "State Univ"),
        ans("education school vani section 2", "Tech Univ"),
      );
      const res = await runEntries(makeDeps(doc, host, bank), "fill");
      expect(res).toEqual({ added: 0, notes: [] });
      expect(log).toEqual([]);
    }
  });

  test("non-fill triggers record zero DOM clicks on registered ATS hosts", async () => {
    const doc = new FDoc();
    const log: string[] = [];
    buildPortalSection(doc, log, PORTALS[0]!, "Work Experience", ["Job Title"], 1);
    const bank = bankOf(
      ans("work experience job title", "Engineer"),
      ans("work experience job title vani section 2", "Senior Engineer"),
    );
    const res = await runEntries(makeDeps(doc, PORTALS[0]!.host, bank), "audit");
    expect(res).toEqual({ added: 0, notes: [] });
    expect(log).toEqual([]);
  });
});
