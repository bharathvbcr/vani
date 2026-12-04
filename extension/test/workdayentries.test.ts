// Workday's repeatable sections (entries.ts), against a small fake DOM that emulates the page as read live on 2026-12-04:
// a section group with a heading and an Add button, entries as "<Name>-<n>-panel" groups whose heading row holds Delete.
// Scan, matching, numbering (sections.assignSections) and the budget are the real ones; the page and the clicks are the fake's.
// The real-browser twin is test/workdayentries.html. Every value here is synthetic.
import { beforeEach, describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import { ENTRY_LIMITS, type EntriesDeps, entriesCount, entriesLine, entriesOf, findSections, resetEntries, runEntries, sweepEmptyEntries, undoEntries } from "../src/entries";
import { PROMPT_TIMING, newPromptBudget } from "../src/fill";
import { FRAME_REPLY_MS } from "../src/frames";
import { TRIGGERS } from "../src/fillreportwire";
import { matchField } from "../src/match";
import { assignSections, entryAs } from "../src/sections";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

// --- a fake DOM: elements, attribute selectors, text, removal -------------------------------------------------

class FEl {
  nodeType = 1;
  parent: FEl | null = null;
  children: FEl[] = [];
  attrs: Record<string, string> = {};
  value = "";
  onclick: (() => void) | null = null;
  constructor(public ownerDocument: FDoc, public localName: string, attrs: Record<string, string> = {}, public text = "") { this.attrs = { ...attrs }; }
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
    return sel.split(",").some(part => {
      const tag = /^[a-z][\w-]*/i.exec(part.trim())?.[0];
      if (tag && tag !== this.localName) return false;
      return [...part.matchAll(/\[([\w-]+)(?:=([^\]]+))?\]/g)].every(m => (m[2] === undefined ? m[1]! in this.attrs : this.attrs[m[1]!] === m[2]));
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

interface SectionOpts {
  entries?: number;
  /** The Add button renders nothing. */
  inert?: boolean;
  /** Milliseconds the page takes to show the new entry. */
  delay?: number;
  /** The Delete button does nothing. */
  stuckDelete?: boolean;
  /** The new entry has no fields. */
  noFields?: boolean;
  /** Another entry the page adds in the same click (the person's, say). */
  alsoAdds?: boolean;
}

interface Page { doc: FDoc; log: string[]; sections: Map<string, FEl> }
const click = (el: Element): void => { (el as unknown as FEl).onclick?.(); };

function newPage(): Page { return { doc: new FDoc(), log: [], sections: new Map() }; }

/** A Workday section: heading, entries, Add. The fields' labels are the page's own words; entry n's names carry n. */
function addSection(pg: Page, name: string, fields: string[], o: SectionOpts = {}): FEl {
  const { doc } = pg;
  const slug = name.replace(/\s+/g, "-");
  const group = doc.body.append(doc.el("div", { role: "group", "aria-labelledby": slug + "-section" }));
  group.append(doc.el("h4", { id: slug + "-section" }, name));
  const add = group.append(doc.el("button", { "data-automation-id": "add-button" }, "Add"));
  let n = 0;
  const makeEntry = (): FEl => {
    n++;
    const id = slug + "-" + n + "-panel";
    const entry = doc.el("div", { role: "group", "aria-labelledby": id });
    const head = entry.append(doc.el("div"));
    head.append(doc.el("h5", { id }, name + " " + n));
    const del = head.append(doc.el("button", {}, "Delete"));
    del.onclick = () => { pg.log.push("delete:" + id); if (!o.stuckDelete) entry.remove(); };
    const body = entry.append(doc.el("div"));
    if (!o.noFields) for (const f of fields) body.append(doc.el("input", { "data-label": f, name: slug + "-" + n + "--" + f }));
    return entry;
  };
  const show = (): void => { group.insertBefore(makeEntry(), add); add.text = "Add Another"; if (o.alsoAdds) group.insertBefore(makeEntry(), add); };
  for (let i = 0; i < (o.entries ?? 0); i++) { group.insertBefore(makeEntry(), add); add.text = "Add Another"; }
  add.onclick = () => {
    pg.log.push("add:" + slug);
    if (o.inert) return;
    if (o.delay) setTimeout(show, o.delay); else show();
  };
  pg.sections.set(name, group);
  return group;
}

const fieldsOf = (root: FEl | FDoc): FieldRef[] => {
  const refs: FieldRef[] = root.querySelectorAll("input").map(el => ({
    info: { kind: "text", label: el.attrs["data-label"]!, name: el.attrs["name"]!, autocomplete: "", automationId: "", options: [], required: false, value: el.value ? [el.value] : [] },
    els: [el as unknown as HTMLElement], widget: "native", manual: "",
  }));
  assignSections(refs.map(r => r.info)); // the page's own numbering, over whatever the scan covers
  return refs;
};

const answer = (key: string, value: string[] = ["Synthetic value"], labels: string[] = []): Answer => ({
  key, labels, kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false,
});
const bankOf = (...a: Answer[]) => { const b = emptyBank(); for (const x of a) b.answers[x.key] = x; return b; };

function depsFor(pg: Page, bank = emptyBank(), over: Partial<EntriesDeps> = {}): EntriesDeps {
  return {
    root: pg.doc as unknown as ParentNode,
    scan: r => fieldsOf(r as unknown as FEl | FDoc),
    read: r => ((r.els[0] as unknown as FEl).value ? [(r.els[0] as unknown as FEl).value] : []),
    click: el => click(el),
    usable: (info: FieldInfo) => matchField(info, bank, "wd.example", Date.now(), null) !== null,
    budget: newPromptBudget(),
    ...over,
  };
}
const entryCount = (pg: Page, name: string): number => entriesOf(pg.sections.get(name) as unknown as Element).length;
const adds = (pg: Page): number => pg.log.filter(l => l.startsWith("add:")).length;
const dels = (pg: Page): number => pg.log.filter(l => l.startsWith("delete:")).length;

const saved = { ...ENTRY_LIMITS };
beforeEach(() => { resetEntries(); Object.assign(ENTRY_LIMITS, saved); });

const WE = "Work Experience";
const jobs = (...n: number[]): Answer[] => n.map(i => answer(i === 1 ? "job title" : `job title vani section ${i}`, ["Engineer"]));

describe("detection", () => {
  test("a section is a labelled group with an add-button; its entries are the -<n>-panel groups", () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 2 });
    addSection(pg, "Education", ["School"]);
    const secs = findSections(pg.doc as unknown as ParentNode);
    expect(secs.map(s => s.name)).toEqual([WE, "Education"]);
    expect(entryCount(pg, WE)).toBe(2);
    expect(entryCount(pg, "Education")).toBe(0);
  });

  test("a group without Workday's markers is no section", () => {
    const pg = newPage();
    const g = pg.doc.body.append(pg.doc.el("div", { role: "group", "aria-labelledby": "other" }));
    g.append(pg.doc.el("button", { "data-automation-id": "add-button" }, "Add"));
    const h = pg.doc.body.append(pg.doc.el("div", { role: "group", "aria-labelledby": "Websites-section" })); // no add-button
    h.append(pg.doc.el("h4", { id: "Websites-section" }, "Websites"));
    expect(findSections(pg.doc as unknown as ParentNode)).toEqual([]);
  });
});

describe("a probe for a section with no entry", () => {
  test("keeps the entry when a field of it has a saved answer (and the same page with none is the next test's control)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "Company"]);
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(adds(pg)).toBe(1);
    expect(dels(pg)).toBe(0);
    expect(entryCount(pg, WE)).toBe(1);
    expect(r.added).toBe(1);
    expect(r.notes).toEqual([WE + ": added 1 entry"]);
    expect(entriesCount()).toBe(1);
  });

  test("deletes the entry it made when no field has a saved answer, and says so", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "Company"]);
    const r = await runEntries(depsFor(pg, bankOf(answer("favourite colour"))), "fill");
    expect(pg.log).toEqual(["add:Work-Experience", "delete:Work-Experience-1-panel"]);
    expect(entryCount(pg, WE)).toBe(0);
    expect(r.added).toBe(0);
    expect(r.notes).toEqual([WE + ": no saved entries"]);
    expect(entriesCount()).toBe(0);
  });

  test("a Delete that does nothing: the entry stays, and the note says to delete it by hand", async () => {
    const pg = newPage();
    ENTRY_LIMITS.goneMs = 120;
    addSection(pg, WE, ["Job Title"], { stuckDelete: true });
    const r = await runEntries(depsFor(pg, emptyBank()), "fill");
    expect(dels(pg)).toBe(1);
    expect(entryCount(pg, WE)).toBe(1);
    expect(r.notes[0]).toContain("could not be removed: delete it by hand");
  });

  test("an Add that renders nothing: nothing is left behind and the note says so (timeout)", async () => {
    const pg = newPage();
    ENTRY_LIMITS.appearMs = 150;
    addSection(pg, WE, ["Job Title"], { inert: true });
    const t0 = Date.now();
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(Date.now() - t0).toBeLessThan(1500);
    expect(adds(pg)).toBe(1);
    expect(dels(pg)).toBe(0);
    expect(entryCount(pg, WE)).toBe(0);
    expect(r.notes[0]).toContain("did not show a new entry");
  });

  test("an entry that shows no fields is taken out again", async () => {
    const pg = newPage();
    ENTRY_LIMITS.appearMs = 150;
    addSection(pg, WE, ["Job Title"], { noFields: true });
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(entryCount(pg, WE)).toBe(0);
    expect(dels(pg)).toBe(1);
    expect(r.notes[0]).toContain("did not show the new entry's fields");
  });

  test("a page that shows the entry late is waited for", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { delay: 250 });
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(entryCount(pg, WE)).toBe(1);
    expect(r.added).toBe(1);
  });

  test("an error while waiting does not leave the entry it made", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1)), { scan: () => { throw new Error("page broke"); } });
    await expect(runEntries(d, "fill")).rejects.toThrow("page broke");
    expect(entryCount(pg, WE)).toBe(0);
    expect(dels(pg)).toBe(1);
  });

  test("a page that adds two entries for one press is left as it is, not guessed at", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { alsoAdds: true });
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(dels(pg)).toBe(0);
    expect(entriesCount()).toBe(0);
    expect(r.notes[0]).toContain("more than one entry");
  });
});

describe("the Add button is found by its automation id, whatever its text", () => {
  test("'Add', 'Add Another', 'Add more' and an icon-only button are all pressed, for k=0 and for k>0", async () => {
    for (const text of ["Add", "Add Another", "Add more", ""]) {
      for (const start of [0, 1]) {
        const pg = newPage();
        const g = addSection(pg, WE, ["Job Title"], { entries: start });
        g.querySelectorAll("button").find(b => b.attrs["data-automation-id"] === "add-button")!.text = text;
        await runEntries(depsFor(pg, bankOf(...jobs(1, 2, 3))), "fill");
        expect(entryCount(pg, WE)).toBe(3);
        expect(adds(pg)).toBe(3 - start);
        resetEntries();
      }
    }
  });
});

describe("how many entries", () => {
  test("entries 2..4 saved as 'vani section n' give four entries, one press each", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "Company"]);
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1, 2, 3, 4))), "fill");
    expect(entryCount(pg, WE)).toBe(4);
    expect(adds(pg)).toBe(4);
    expect(r.added).toBe(4);
    expect(r.notes).toEqual([WE + ": added 4 entries"]);
  });

  test("with only entry 1 saved there is exactly one press (the numbered label, not entry 1's id, is asked)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(adds(pg)).toBe(1);
  });

  test("an entry saved under another wording of the question counts (a borrowed reading)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const bank = bankOf(answer("job title", ["Engineer"], ["Job Title", "Position"]), answer("position vani section 3", ["Lead"]));
    await runEntries(depsFor(pg, bank), "fill");
    expect(entryCount(pg, WE)).toBe(3);
  });

  test("the entries already on the page are counted: a second Fill duplicates nothing", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 2 });
    const bank = bankOf(...jobs(1, 2, 3, 4));
    const first = await runEntries(depsFor(pg, bank), "fill");
    expect(entryCount(pg, WE)).toBe(4);
    expect(adds(pg)).toBe(2);
    expect(first.added).toBe(2);
    const second = await runEntries(depsFor(pg, bank), "fill");
    expect(entryCount(pg, WE)).toBe(4);
    expect(adds(pg)).toBe(2);
    expect(second).toEqual({ added: 0, notes: [] });
  });

  test("a person's own entries are never removed, even with nothing saved for the section", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 3 });
    const r = await runEntries(depsFor(pg, emptyBank()), "fill");
    expect(pg.log).toEqual([]);
    expect(entryCount(pg, WE)).toBe(3);
    expect(r.notes).toEqual([]);
  });

  test("saved entries past ten stop at ten", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    await runEntries(depsFor(pg, bankOf(...jobs(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13))), "fill");
    expect(entryCount(pg, WE)).toBe(ENTRY_LIMITS.perSection);
    expect(adds(pg)).toBe(10);
  });

  test("twenty presses in one Fill, over every section; the rest says to press Fill again", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    addSection(pg, "Education", ["School"]);
    addSection(pg, "Languages", ["Language"]);
    const bank = bankOf(...[1, 2, 3, 4, 5, 6, 7, 8, 9, 10].flatMap(i => [
      answer(i === 1 ? "job title" : `job title vani section ${i}`), answer(i === 1 ? "school" : `school vani section ${i}`), answer(i === 1 ? "language" : `language vani section ${i}`)]));
    const r = await runEntries(depsFor(pg, bank), "fill");
    expect(adds(pg)).toBe(ENTRY_LIMITS.adds);
    expect(entryCount(pg, WE)).toBe(10);
    expect(entryCount(pg, "Education")).toBe(10);
    expect(entryCount(pg, "Languages")).toBe(0);
    expect(r.notes.some(n => n.startsWith("Languages: ") && n.includes("press Fill again"))).toBe(true);
  });

  test("entries are numbered over the whole page: a question another part of the page already asked is entry 2 here", async () => {
    const pg = newPage();
    const plain = pg.doc.body.append(pg.doc.el("div"));
    plain.append(pg.doc.el("input", { "data-label": "Location", name: "home" }));
    addSection(pg, "Education", ["Location"]);
    const only2 = bankOf(answer("location vani section 2", ["Example City"]));
    const r = await runEntries(depsFor(pg, only2), "fill");
    expect(entryCount(pg, "Education")).toBe(1);
    expect(r.added).toBe(1);
  });
});

describe("when and what", () => {
  test("only a Fill the person started presses Add: every other trigger, the step audit included, presses nothing", async () => {
    for (const trigger of TRIGGERS.filter(t => t !== "fill")) {
      const pg = newPage();
      addSection(pg, WE, ["Job Title"]);
      const r = await runEntries(depsFor(pg, bankOf(...jobs(1, 2))), trigger);
      expect(pg.log).toEqual([]);
      expect(r).toEqual({ added: 0, notes: [] });
    }
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    await runEntries(depsFor(pg, bankOf(...jobs(1, 2))), "fill"); // the control: the same page, the same bank
    expect(adds(pg)).toBe(2);
  });

  test("a generic 'Add another' on another site is never pressed", async () => {
    const pg = newPage();
    const form = pg.doc.body.append(pg.doc.el("div", { role: "group", "aria-labelledby": "refs" }));
    form.append(pg.doc.el("h4", { id: "refs" }, "References"));
    form.append(pg.doc.el("input", { "data-label": "Job Title", name: "t" }));
    const b = form.append(pg.doc.el("button", {}, "Add another"));
    b.onclick = () => pg.log.push("clicked");
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1, 2))), "fill");
    expect(pg.log).toEqual([]);
    expect(r.added).toBe(0);
  });

  test("a disabled Add is not pressed", async () => {
    const pg = newPage();
    const g = addSection(pg, WE, ["Job Title"]);
    g.querySelectorAll("button")[0]!.attrs["disabled"] = "";
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(pg.log).toEqual([]);
    expect(r.notes[0]).toContain("Add button is not available");
  });

  test("no time left in the shared budget: nothing is pressed; time spent is added to it", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const budget = newPromptBudget();
    budget.spent = PROMPT_TIMING.total;
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1)), { budget }), "fill");
    expect(pg.log).toEqual([]);
    expect(r.notes[0]).toContain("ran out of time");
    const pg2 = newPage();
    addSection(pg2, WE, ["Job Title"], { delay: 120 });
    const b2 = newPromptBudget();
    await runEntries(depsFor(pg2, bankOf(...jobs(1)), { budget: b2 }), "fill");
    expect(b2.spent).toBeGreaterThanOrEqual(100);
  });

  test("the phase and the prompts together stay inside the frame's reply limit", () => {
    // The two draw from one budget (PROMPT_TIMING.total); each may overshoot it by one wait (goneMs here, close there).
    expect(ENTRY_LIMITS.capMs).toBeLessThan(PROMPT_TIMING.total);
    expect(PROMPT_TIMING.total + Math.max(ENTRY_LIMITS.goneMs, PROMPT_TIMING.close) + 5000).toBeLessThanOrEqual(FRAME_REPLY_MS);
  });
});

describe("the sweep and Undo", () => {
  test("a made entry that Fill could not fill is removed; one holding a value is kept", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1, 2)));
    await runEntries(d, "fill");
    const entries = entriesOf(pg.sections.get(WE) as unknown as Element);
    (entries[0]!.el.querySelectorAll("input")[0] as unknown as FEl).value = "Engineer";
    const swept = await sweepEmptyEntries(d);
    expect(swept).toEqual({ removed: 1, stuck: 0 });
    expect(entryCount(pg, WE)).toBe(1);
    expect(entriesLine({ added: 0, notes: [] }, swept)).toBe(". removed 1 empty entry Fill could not fill");
  });

  test("Undo deletes the entries Fill made and only those: one the person added mid-fill stays", async () => {
    const pg = newPage();
    const g = addSection(pg, WE, ["Job Title"], { entries: 1 });
    const d = depsFor(pg, bankOf(...jobs(1, 2, 3)));
    await runEntries(d, "fill"); // entries 2 and 3 made
    expect(entryCount(pg, WE)).toBe(3);
    // the person presses Add themselves afterwards
    click(g.querySelectorAll("button").find(b => b.attrs["data-automation-id"] === "add-button")!);
    expect(entryCount(pg, WE)).toBe(4);
    const u = await undoEntries(d, new Set(), new Set());
    expect(u).toEqual({ deleted: 2, kept: 0, stuck: 0 });
    expect(entryCount(pg, WE)).toBe(2); // the one that was there, and the one the person added
    expect(entriesCount()).toBe(0);
    expect(await undoEntries(d, new Set(), new Set())).toEqual({ deleted: 0, kept: 0, stuck: 0 }); // spent
  });

  test("Undo keeps a made entry the person has typed into, and one a field of which they edited", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "Company"], { entries: 1 });
    const d = depsFor(pg, bankOf(...jobs(1, 2, 3)));
    await runEntries(d, "fill");
    const [, e2, e3] = entriesOf(pg.sections.get(WE) as unknown as Element);
    const typed = e2!.el.querySelectorAll("input")[1] as unknown as FEl; // a field Fill did not write
    typed.value = "typed by hand";
    const edited = e3!.el.querySelectorAll("input")[0] as unknown as FEl; // a field Fill wrote, changed since
    edited.value = "changed";
    const wrote = new Set<Element>([edited as unknown as Element]);
    const u = await undoEntries(d, wrote, new Set([edited as unknown as Element]));
    expect(u).toEqual({ deleted: 0, kept: 2, stuck: 0 });
    expect(entryCount(pg, WE)).toBe(3);
  });

  test("Undo whose Delete does nothing reports the entry as stuck and keeps it for another try", async () => {
    const pg = newPage();
    ENTRY_LIMITS.goneMs = 100;
    addSection(pg, WE, ["Job Title"], { entries: 1 });
    const d = depsFor(pg, bankOf(...jobs(1, 2)));
    await runEntries(d, "fill");
    // the page stops honouring Delete
    for (const b of pg.doc.querySelectorAll("button")) if (b.textContent === "Delete") b.onclick = () => undefined;
    expect(await undoEntries(d, new Set(), new Set())).toEqual({ deleted: 0, kept: 0, stuck: 1 });
    expect(entriesCount()).toBe(1);
  });

  test("an entry the page removed itself is neither deleted nor reported", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 1 });
    const d = depsFor(pg, bankOf(...jobs(1, 2)));
    await runEntries(d, "fill");
    entriesOf(pg.sections.get(WE) as unknown as Element)[1]!.el.remove();
    expect(await undoEntries(d, new Set(), new Set())).toEqual({ deleted: 0, kept: 0, stuck: 0 });
    expect(dels(pg)).toBe(0);
  });
});

describe("entryAs", () => {
  test("is what assignSections gives the n-th occurrence of the same question", () => {
    const mk = (): FieldInfo[] => [1, 2, 3].map(() => ({ kind: "text", label: "Job Title", name: "title", autocomplete: "organization-title", automationId: "jobTitle", options: [], required: false, value: [] }));
    const infos = mk();
    assignSections(infos);
    const base = mk()[0]!;
    expect(entryAs(base, 2)).toEqual(infos[1]!);
    expect(entryAs(base, 3)).toEqual(infos[2]!);
    expect(entryAs(base, 1)).toEqual(base);
  });

  test("renumbers a field that already carries a number, never doubling the marker or the suffix", () => {
    const f: FieldInfo = { kind: "text", label: "School (vani section 2)", name: "school@2", autocomplete: "", automationId: "", options: [], required: false, value: [] };
    const g = entryAs(f, 4);
    expect(g.label).toBe("School (vani section 4)");
    expect(g.name).toBe("school@4");
    expect(entryAs(f, 1).name).toBe("school");
  });
});
