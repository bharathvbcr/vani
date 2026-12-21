// Workday's repeatable sections (entries.ts), against a small fake DOM that emulates the page as read live on 2026-12-04:
// a section group with a heading and an Add button, entries as "<Name>-<n>-panel" groups whose heading row holds Delete.
// Scan, matching, numbering (sections.assignSections) and the budget are the real ones; the page and the clicks are the fake's.
// The real-browser twin is test/workdayentries.html. Every value here is synthetic.
import { beforeEach, describe, expect, test } from "bun:test";
import { type FieldRef, numberRefs } from "../src/extract";
import { ENTRY_LIMITS, type EntriesDeps, entriesCount, entriesLine, entriesOf, findSections, isWorkdayHost, resetEntries, resetEntryMemo, runEntries, sweepEmptyEntries, undoEntries } from "../src/entries";
import { FILL_HARD_MS, FILL_SOFT_MS, PROMPT_TIMING, newFillDeadline, newPromptBudget } from "../src/fill";
import { FRAME_REPLY_MS } from "../src/frames";
import { UPLOAD_CONFIRM_MS, uploadWaitMs } from "../src/wdupload";
import { TRIGGERS } from "../src/fillreportwire";
import { matchField } from "../src/match";
import { normalizeLabel } from "../src/normalize";
import { assignSections, entryAs } from "../src/sections";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

// --- a fake DOM: elements, attribute selectors, text, removal -------------------------------------------------

class FEl {
  nodeType = 1;
  parent: FEl | null = null;
  children: FEl[] = [];
  attrs: Record<string, string> = {};
  value = "";
  files: unknown[] | undefined;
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
  /** Tag, .class and [attr], [attr=v], [attr*='v'] compounds, comma-separated; anything else matches nothing. */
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

interface SectionOpts {
  entries?: number;
  /** The Add button renders nothing. */
  inert?: boolean;
  /** Milliseconds the page takes to show the new entry. */
  delay?: number;
  /** The Delete button does nothing (read when pressed, so a test can turn it off later). */
  stuckDelete?: boolean;
  /** The new entry has no fields. */
  noFields?: boolean;
  /** Another entry the page adds in the same click (the person's, say). */
  alsoAdds?: boolean;
  /** Workday re-renders the whole section on Add: every entry is a new element with the same ids and values. */
  remount?: boolean;
}

interface Page { doc: FDoc; log: string[]; sections: Map<string, FEl> }
const click = (el: Element): void => { (el as unknown as FEl).onclick?.(); };

function newPage(): Page { return { doc: new FDoc(), log: [], sections: new Map() }; }

/**
 * A Workday section: heading, entries, Add. The fields' labels are the page's own words ("Label" is a text input,
 * "Label|checkbox" reads "no" until checked, "Label|file" is a file input); entry n's names carry n.
 */
function addSection(pg: Page, name: string, fields: string[], o: SectionOpts = {}): FEl {
  const { doc } = pg;
  const slug = name.replace(/\s+/g, "-");
  const group = doc.body.append(doc.el("div", { role: "group", "aria-labelledby": slug + "-section" }));
  group.append(doc.el("h4", { id: slug + "-section" }, name));
  const add = group.append(doc.el("button", { "data-automation-id": "add-button" }, "Add"));
  let n = 0;
  const live = new Map<number, FEl>();
  const makeEntry = (num: number, keep?: FEl): FEl => {
    const id = slug + "-" + num + "-panel";
    const entry = doc.el("div", { role: "group", "aria-labelledby": id });
    const head = entry.append(doc.el("div"));
    head.append(doc.el("h5", { id }, name + " " + num));
    const del = head.append(doc.el("button", {}, "Delete"));
    del.onclick = () => { pg.log.push("delete:" + id); if (!o.stuckDelete) { entry.remove(); live.delete(num); } };
    const body = entry.append(doc.el("div"));
    if (!o.noFields) for (const f of fields) {
      const [label, kind = "text"] = f.split("|");
      const input = body.append(doc.el("input", { "data-label": label!, "data-kind": kind, name: slug + "-" + num + "--" + label }));
      if (keep) { const old = keep.querySelectorAll("input").find(i => i.attrs["data-label"] === label); if (old) { input.value = old.value; input.files = old.files; } }
    }
    live.set(num, entry);
    return entry;
  };
  const place = (e: FEl): FEl => group.insertBefore(e, add);
  const show = (): void => {
    if (o.remount) for (const [num, old] of [...live]) { const fresh = makeEntry(num, old); group.children.splice(group.children.indexOf(old), 1, fresh); fresh.parent = group; old.parent = null; }
    n++; place(makeEntry(n)); add.text = "Add Another";
    if (o.alsoAdds) { n++; place(makeEntry(n)); }
  };
  for (let i = 0; i < (o.entries ?? 0); i++) { n++; place(makeEntry(n)); add.text = "Add Another"; }
  add.onclick = () => {
    pg.log.push("add:" + slug);
    if (o.inert) return;
    if (o.delay) setTimeout(show, o.delay); else show();
  };
  pg.sections.set(name, group);
  return group;
}

const kindOf = (el: FEl): string => el.attrs["data-kind"] ?? "text";
const fieldsOf = (root: FEl | FDoc): FieldRef[] => {
  const refs: FieldRef[] = root.querySelectorAll("input").map(el => ({
    info: { kind: kindOf(el), label: el.attrs["data-label"]!, name: el.attrs["name"]!, autocomplete: "", automationId: "", options: [], required: false, value: el.value ? [el.value] : [] },
    els: [el as unknown as HTMLElement], widget: "native", manual: "",
  }));
  numberRefs(refs); // the page's own numbering (extract.scanForm's): by entry for a field in a Workday entry, over the scan for the rest
  return refs;
};
/** What readRefValue gives: a checkbox reads "no" until checked, a file input nothing. */
const readOf = (r: FieldRef): string[] => {
  const el = r.els[0] as unknown as FEl;
  return kindOf(el) === "checkbox" ? [el.value || "no"] : kindOf(el) === "file" ? [] : el.value ? [el.value] : [];
};

const WD_HOST = "wd5.myworkdayjobs.com";
const answer = (key: string, value: string[] = ["Synthetic value"], labels: string[] = []): Answer => ({
  key, labels, kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false,
});
const bankOf = (...a: Answer[]) => { const b = emptyBank(); for (const x of a) b.answers[x.key] = x; return b; };

function depsFor(pg: Page, bank = emptyBank(), over: Partial<EntriesDeps> = {}): EntriesDeps {
  return {
    root: pg.doc as unknown as ParentNode,
    host: WD_HOST,
    scan: r => fieldsOf(r as unknown as FEl | FDoc),
    read: readOf,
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
    // The page breaks once the entry is there: the scan before the press still works.
    const d = depsFor(pg, bankOf(...jobs(1)), { scan: r => { if (adds(pg) > 0) throw new Error("page broke"); return fieldsOf(r as unknown as FEl | FDoc); } });
    await expect(runEntries(d, "fill")).rejects.toThrow("page broke");
    expect(entryCount(pg, WE)).toBe(0);
    expect(dels(pg)).toBe(1);
  });

  test("a page that adds two entries for one press: both are Fill's, tracked, and counted", async () => {
    // (Was: left as it is, untracked; review A2: the new ids beyond the pre-press set are all Fill's.)
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { alsoAdds: true });
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1))), "fill");
    expect(dels(pg)).toBe(0);
    expect(entriesCount()).toBe(2);
    expect(r.added).toBe(2);
    expect(r.notes).toEqual([WE + ": added 2 entries"]);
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
    // (Was entries 1 and 3 only: now every entry up to the last must have an answer, review A3, so entry 2 is saved too.)
    const bank = bankOf(answer("job title", ["Engineer"], ["Job Title", "Position"]), answer("position vani section 2", ["Lead"]), answer("position vani section 3", ["Lead"]));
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
    // (Was Languages 0: every empty section is probed before any is topped up, review A3, so Languages has its first entry
    // and Education is the section the limit cuts.)
    expect(entryCount(pg, "Education")).toBe(9);
    expect(entryCount(pg, "Languages")).toBe(1);
    expect(r.notes.some(n => n.startsWith("Education: ") && n.includes("press Fill again"))).toBe(true);
  });

  test("an entry is numbered by its position in its section: a question asked elsewhere on the page does not make the first entry entry 2", async () => {
    const pg = newPage();
    const plain = pg.doc.body.append(pg.doc.el("div"));
    plain.append(pg.doc.el("input", { "data-label": "Location", name: "home" }));
    addSection(pg, "Education", ["Location"]);
    const only2 = bankOf(answer("location vani section 2", ["Example City"]));
    const r = await runEntries(depsFor(pg, only2), "fill");
    expect(entryCount(pg, "Education")).toBe(0); // the old page-wide numbering read this saved entry 2 as the first entry's answer
    expect(r.added).toBe(0);
    const pg2 = newPage();
    pg2.doc.body.append(pg2.doc.el("div")).append(pg2.doc.el("input", { "data-label": "Location", name: "home" }));
    addSection(pg2, "Education", ["Location"]);
    resetEntries();
    expect((await runEntries(depsFor(pg2, bankOf(answer("location", ["Example City"]))), "fill")).added).toBe(1); // the saved first entry is the first entry's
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
    expect(ENTRY_LIMITS.capMs).toBeLessThan(PROMPT_TIMING.total);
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
    expect(swept).toEqual({ removed: 1, stuck: 0, left: 0 });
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

// --- review findings (A1..A7): each test below fails against the entries.ts it replaced -----------------------------------

const val = (el: FEl | undefined, label: string): FEl => el!.querySelectorAll("input").find(i => i.attrs["data-label"] === label)!;
const entryEls = (pg: Page, name: string): FEl[] => entriesOf(pg.sections.get(name) as unknown as Element).map(e => e.el as unknown as FEl);
const noneWrote = new Set<Element>();

describe("A1: an entry is untouched while it reads as it did when it was made", () => {
  const LANG = ["Language", "I am fluent|checkbox"];
  const langBank = (): ReturnType<typeof bankOf> => bankOf(answer("language", ["Test Language"]));

  test("an entry whose lone checkbox reads 'no' is swept when nothing was written", async () => {
    const pg = newPage();
    addSection(pg, "Languages", LANG);
    const d = depsFor(pg, langBank());
    await runEntries(d, "fill");
    expect(entriesCount()).toBe(1);
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 1, stuck: 0, left: 0 });
    expect(entryCount(pg, "Languages")).toBe(0);
  });

  test("Undo deletes such an entry (the checkbox reads 'no' again after the fields are put back)", async () => {
    const pg = newPage();
    addSection(pg, "Languages", LANG);
    const d = depsFor(pg, langBank());
    await runEntries(d, "fill");
    expect(await undoEntries(d, noneWrote, new Set())).toEqual({ deleted: 1, kept: 0, stuck: 0 });
  });

  test("a checkbox the person ticked, or text typed in, makes the entry theirs: neither sweep nor Undo deletes it", async () => {
    for (const [label, value] of [["I am fluent", "yes"], ["Language", "typed by hand"]] as const) {
      const pg = newPage();
      addSection(pg, "Languages", LANG);
      const d = depsFor(pg, langBank());
      await runEntries(d, "fill");
      val(entryEls(pg, "Languages")[0], label).value = value;
      expect(await sweepEmptyEntries(d)).toEqual({ removed: 0, stuck: 0, left: 0 });
      expect(await undoEntries(d, noneWrote, new Set())).toEqual({ deleted: 0, kept: 1, stuck: 0 });
      expect(entryCount(pg, "Languages")).toBe(1);
      resetEntries();
    }
  });

  test("a file attached to the entry's file field, or an uploaded-file item shown in it, counts as content", async () => {
    for (const attach of [(e: FEl) => { val(e, "Certificate").files = [{ name: "example.pdf" }]; }, (e: FEl) => { e.append(e.ownerDocument.el("div", { "data-automation-id": "file-upload-item" })); }]) {
      const pg = newPage();
      addSection(pg, "Certifications", ["Certification", "Certificate|file"]);
      const d = depsFor(pg, bankOf(answer("certification", ["Example Cert"])));
      await runEntries(d, "fill");
      attach(entryEls(pg, "Certifications")[0]!);
      expect(await sweepEmptyEntries(d)).toEqual({ removed: 0, stuck: 0, left: 0 });
      expect(await undoEntries(d, noneWrote, new Set())).toEqual({ deleted: 0, kept: 1, stuck: 0 });
      resetEntries();
    }
  });

  test("a value Fill wrote that could not be put back is Fill's, not the person's: the entry is still deleted", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1)));
    await runEntries(d, "fill");
    const field = val(entryEls(pg, WE)[0], "Job Title");
    field.value = "Engineer";
    expect(await undoEntries(d, new Set([field as unknown as Element]), new Set())).toEqual({ deleted: 1, kept: 0, stuck: 0 });
  });
});

describe("A2: entries are tracked by section id and panel id", () => {
  test("a section that re-mounts every entry on Add: all made entries are found again, swept and undone", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { remount: true });
    const d = depsFor(pg, bankOf(...jobs(1, 2, 3)));
    const r = await runEntries(d, "fill");
    expect(r.notes).toEqual([WE + ": added 3 entries"]);
    expect(entriesCount()).toBe(3);
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 3, stuck: 0, left: 0 });
    expect(entryCount(pg, WE)).toBe(0);
    // and Undo, on a fresh run
    const pg2 = newPage();
    addSection(pg2, WE, ["Job Title"], { remount: true });
    const d2 = depsFor(pg2, bankOf(...jobs(1, 2, 3)));
    await runEntries(d2, "fill");
    expect(await undoEntries(d2, noneWrote, new Set())).toEqual({ deleted: 3, kept: 0, stuck: 0 });
    expect(entryCount(pg2, WE)).toBe(0);
  });

  test("a re-mounted entry the person typed into is still theirs", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { remount: true });
    const d = depsFor(pg, bankOf(...jobs(1, 2)));
    await runEntries(d, "fill");
    val(entryEls(pg, WE)[0], "Job Title").value = "typed by hand";
    expect(await undoEntries(d, noneWrote, new Set())).toEqual({ deleted: 1, kept: 1, stuck: 0 });
    expect(entryCount(pg, WE)).toBe(1);
  });

  test("a probe whose Delete failed stays tracked, and the final sweep retries it", async () => {
    const pg = newPage();
    ENTRY_LIMITS.goneMs = 100;
    const opts = { stuckDelete: true };
    addSection(pg, WE, ["Job Title"], opts);
    const d = depsFor(pg, emptyBank());
    const r = await runEntries(d, "fill");
    expect(r.notes[0]).toContain("could not be removed");
    expect(entriesCount()).toBe(1);
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 0, stuck: 1, left: 0 });
    opts.stuckDelete = false;
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 1, stuck: 0, left: 0 });
    expect(entryCount(pg, WE)).toBe(0);
    expect(entriesCount()).toBe(0);
  });

  test("a delete reaches the last entry of a section first", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1, 2, 3)));
    await runEntries(d, "fill");
    await sweepEmptyEntries(d);
    expect(pg.log.filter(l => l.startsWith("delete:"))).toEqual(["delete:Work-Experience-3-panel", "delete:Work-Experience-2-panel", "delete:Work-Experience-1-panel"]);
  });
});

describe("A3: how many entries is counted from fields only this section asks", () => {
  const edu = (pg: Page): void => { addSection(pg, "Education", ["School", "From"]); };

  test("a 'From' date shared with Education does not add Work Experience entries the saved Job Titles do not call for", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "From"]);
    edu(pg);
    const bank = bankOf(answer("job title", ["Engineer"]), answer("from", ["2019-01"]), ...[2, 3, 4].map(i => answer("from vani section " + i, ["2019-01"])), answer("school", ["Example University"]));
    await runEntries(depsFor(pg, bank), "fill");
    expect(entryCount(pg, WE)).toBe(1);
    expect(entryCount(pg, "Education")).toBe(1);
  });

  test("a stale 'vani section 7' key does not add entries 2..6 (the count ends at the first entry with no answer)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    await runEntries(depsFor(pg, bankOf(...jobs(1, 7))), "fill");
    expect(entryCount(pg, WE)).toBe(1);
  });

  test("entries saved 1, 2 and 4 give two entries (contiguous)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    await runEntries(depsFor(pg, bankOf(...jobs(1, 2, 4))), "fill");
    expect(entryCount(pg, WE)).toBe(2);
  });

  test("a section whose fields are all asked elsewhere needs two of them to count an entry", async () => {
    const pg = newPage();
    // (Education keeps its probe through its own School, so its From and To stay on the page and are shared with Work Experience's.)
    addSection(pg, WE, ["From", "To"]);
    addSection(pg, "Education", ["School", "From", "To"]);
    const one = await runEntries(depsFor(pg, bankOf(answer("school", ["Example University"]), answer("from", ["2019-01"]), answer("to", ["2020-01"]), answer("from vani section 2", ["2019-01"]))), "fill");
    expect(entryCount(pg, WE)).toBe(1);
    expect(one.added).toBeGreaterThanOrEqual(1);
    const pg2 = newPage();
    addSection(pg2, WE, ["From", "To"]);
    addSection(pg2, "Education", ["School", "From", "To"]);
    const both = bankOf(answer("school", ["Example University"]), answer("from", ["2019-01"]), answer("to", ["2020-01"]), answer("from vani section 2", ["2019-01"]), answer("to vani section 2", ["2020-01"]));
    resetEntries();
    await runEntries(depsFor(pg2, both), "fill");
    expect(entryCount(pg2, WE)).toBe(2);
  });
});

describe("A3: a probe is judged by the same section-unique fields", () => {
  test("an Education entry opened for a shared 'From' date alone is not kept: no job date is written into a school", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "From"]);
    addSection(pg, "Education", ["School", "From"]);
    const bank = bankOf(answer("job title", ["Engineer"]), answer("from", ["2019-01"]), answer("from vani section 2", ["2019-01"]));
    const r = await runEntries(depsFor(pg, bank), "fill");
    expect(entryCount(pg, WE)).toBe(1);
    expect(entryCount(pg, "Education")).toBe(0);
    expect(r.notes).toEqual([WE + ": added 1 entry", "Education: no saved entries"]);
  });

  test("a field outside every section group does not make a section's field shared", async () => {
    const pg = newPage();
    pg.doc.body.append(pg.doc.el("input", { "data-label": "School", name: "elsewhere" }));
    addSection(pg, "Education", ["School"]);
    const r = await runEntries(depsFor(pg, bankOf(answer("school", ["Example University"]))), "fill");
    expect(r.added).toBe(1); // decided by its own entry's field: the page's other "School" does not move its number
  });
});

describe("the sweep deletes the last entry of each section first, sections in the order they were made", () => {
  test("three sections with three entries each, made in two passes (entries alternate between sections)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    addSection(pg, "Education", ["School"]);
    addSection(pg, "Languages", ["Language"]);
    const bank = bankOf(...[1, 2, 3].flatMap(i => [
      answer(i === 1 ? "job title" : "job title vani section " + i), answer(i === 1 ? "school" : "school vani section " + i), answer(i === 1 ? "language" : "language vani section " + i)]));
    const d = depsFor(pg, bank);
    await runEntries(d, "fill");
    expect(entriesCount()).toBe(9);
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 9, stuck: 0, left: 0 });
    expect(pg.log.filter(l => l.startsWith("delete:"))).toEqual([3, 2, 1].map(n => "delete:Work-Experience-" + n + "-panel").concat([3, 2, 1].map(n => "delete:Education-" + n + "-panel"), [3, 2, 1].map(n => "delete:Languages-" + n + "-panel")));
  });
});

describe("A5: one deadline for the whole Fill", () => {
  test("the deadline plus one overshoot wait of each slow phase stays inside the frame's reply limit, with the meaning wait and contacts' asks left room", () => {
    const d = newFillDeadline(0);
    expect(d).toEqual({ soft: FILL_SOFT_MS, hard: FILL_HARD_MS });
    expect(FILL_SOFT_MS).toBeLessThan(FILL_HARD_MS);
    // An upload wait is capped by the deadline (wdupload.uploadWaitMs), so an attach started at the deadline overshoots by none of UPLOAD_CONFIRM_MS.
    const overshoot = Math.max(ENTRY_LIMITS.goneMs, ENTRY_LIMITS.appearMs, PROMPT_TIMING.close, uploadWaitMs(UPLOAD_CONFIRM_MS, FILL_SOFT_MS, FILL_SOFT_MS));
    expect(FILL_HARD_MS + ENTRY_LIMITS.goneMs).toBeLessThanOrEqual(FRAME_REPLY_MS - 3000);
    expect(FILL_SOFT_MS + overshoot).toBeLessThan(FILL_HARD_MS + ENTRY_LIMITS.goneMs);
  });

  test("no Add is pressed past the deadline", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1, 2)), { until: Date.now() - 1 }), "fill");
    expect(pg.log).toEqual([]);
    expect(r.notes[0]).toContain("press Fill again");
  });

  test("a wait for a new entry is cut at the deadline, not at its own 3 s", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { inert: true });
    const t0 = Date.now();
    await runEntries(depsFor(pg, bankOf(...jobs(1)), { until: Date.now() + 200 }), "fill");
    expect(Date.now() - t0).toBeLessThan(1200);
  });

  test("the sweep starts no Delete past its deadline; the entries it left are still Fill's, and the next Fill continues with them without adding any", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const bank = bankOf(...jobs(1, 2));
    const d = depsFor(pg, bank);
    await runEntries(d, "fill");
    const swept = await sweepEmptyEntries({ ...d, until: Date.now() - 1 });
    expect(swept).toEqual({ removed: 0, stuck: 0, left: 2 });
    expect(dels(pg)).toBe(0);
    expect(entriesLine({ added: 0, notes: [] }, swept)).toContain("press Fill again");
    // a second Fill: the two untouched entries are counted (no Add), still tracked, and its sweep finishes the job
    const again = await runEntries(depsFor(pg, bank), "fill");
    expect(adds(pg)).toBe(2);
    expect(again).toEqual({ added: 0, notes: [] });
    expect(entriesCount()).toBe(2);
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 2, stuck: 0, left: 0 });
  });

  test("an entry the last Fill filled is no longer Fill's: the next Fill does not carry it", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1, 2)));
    await runEntries(d, "fill");
    for (const e of entryEls(pg, WE)) val(e, "Job Title").value = "Engineer";
    await runEntries(depsFor(pg, bankOf(...jobs(1, 2))), "fill");
    expect(entriesCount()).toBe(0);
  });

  test("a section whose probe found no answers is not probed again for the same page and saved answers; changed answers probe again", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const none = bankOf(answer("favourite colour"));
    const mk = (key: string) => depsFor(pg, none, { page: "https://wd5.myworkdayjobs.com/apply/1", bankKey: key });
    const first = await runEntries(mk("1|a"), "fill");
    expect(first.notes).toEqual([WE + ": no saved entries"]);
    expect(adds(pg)).toBe(1);
    const second = await runEntries(mk("1|a"), "fill");
    expect(adds(pg)).toBe(1);
    expect(dels(pg)).toBe(1);
    expect(second.notes[0]).toContain("not looked for again");
    await runEntries(mk("2|b"), "fill");
    expect(adds(pg)).toBe(2);
    resetEntryMemo();
    await runEntries(depsFor(pg, none, { page: "https://wd5.myworkdayjobs.com/apply/2", bankKey: "1|a" }), "fill");
    expect(adds(pg)).toBe(3);
  });
});

describe("A6: Undo fails closed", () => {
  test("an entry whose fields cannot be read is kept, not deleted", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1)));
    await runEntries(d, "fill");
    const u = await undoEntries({ ...d, scan: () => { throw new Error("unreadable"); } }, noneWrote, new Set());
    expect(u).toEqual({ deleted: 0, kept: 1, stuck: 0 });
    expect(entryCount(pg, WE)).toBe(1);
  });

  test("an entry that had fields and now shows none is kept (sweep and Undo)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1)));
    await runEntries(d, "fill");
    const empty = { ...d, scan: () => [] as FieldRef[] };
    expect(await sweepEmptyEntries(empty)).toEqual({ removed: 0, stuck: 0, left: 0 });
    expect(await undoEntries(empty, noneWrote, new Set())).toEqual({ deleted: 0, kept: 1, stuck: 0 });
    expect(dels(pg)).toBe(0);
  });

  test("an entry Fill made that never had fields is deleted by the sweep once its Delete works", async () => {
    const pg = newPage();
    ENTRY_LIMITS.appearMs = 150;
    ENTRY_LIMITS.goneMs = 100;
    const opts = { noFields: true, stuckDelete: true };
    addSection(pg, WE, ["Job Title"], opts);
    const d = depsFor(pg, bankOf(...jobs(1)));
    const r = await runEntries(d, "fill");
    expect(r.notes[0]).toContain("could not remove");
    expect(entriesCount()).toBe(1);
    opts.stuckDelete = false;
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 1, stuck: 0, left: 0 });
    expect(entryCount(pg, WE)).toBe(0);
  });
});

describe("A7: Add and Delete are pressed on Workday hosts only", () => {
  test("isWorkdayHost: Workday's domains and their subdomains (including myworkday.com), not look-alikes", () => {
    for (const h of ["acme.wd5.myworkdayjobs.com", "wd5.myworkdaysite.com", "www.workday.com", "WD1.MyWorkdayJobs.com", "myworkdayjobs.com.", "workday.com", "tenant.myworkday.com", "myworkday.com"]) expect(isWorkdayHost(h)).toBe(true);
    for (const h of ["", "127.0.0.1", "example.com", "myworkdayjobs.com.example.net", "myworkday.com.evil.example", "notworkday.com", "evilmyworkdayjobs.com", "workday.com.evil.example", "careers.example.com"]) expect(isWorkdayHost(h)).toBe(false);
  });

  test("tenant.myworkday.com expands repeating sections with the same behavior as myworkdayjobs.com", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "Company"]);
    const r = await runEntries(depsFor(pg, bankOf(...jobs(1, 2)), { host: "tenant.myworkday.com" }), "fill");
    expect(entryCount(pg, WE)).toBe(2);
    expect(r.added).toBe(2);
    expect(r.notes).toEqual([WE + ": added 2 entries"]);
  });

  test("a page with Workday's markers on another host is untouched", async () => {
    for (const host of ["127.0.0.1", "myworkdayjobs.com.example.net", "careers.example.com"]) {
      const pg = newPage();
      addSection(pg, WE, ["Job Title"]);
      addSection(pg, "Education", ["School"], { entries: 1 });
      const d = { ...depsFor(pg, bankOf(...jobs(1, 2))), host };
      const r = await runEntries(d, "fill");
      expect(pg.log).toEqual([]);
      expect(r).toEqual({ added: 0, notes: [] });
      expect(await sweepEmptyEntries(d)).toEqual({ removed: 0, stuck: 0, left: 0 });
    }
  });

  test("Delete is not pressed on another host either, whatever an entry's state", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1, 2)));
    await runEntries(d, "fill");
    ENTRY_LIMITS.goneMs = 100;
    const off = { ...d, host: "careers.example.com" };
    expect(await sweepEmptyEntries(off)).toEqual({ removed: 0, stuck: 2, left: 0 });
    expect(await undoEntries(off, noneWrote, new Set())).toEqual({ deleted: 0, kept: 0, stuck: 2 });
    expect(dels(pg)).toBe(0);
  });
});

describe("records belong to the page they were made on", () => {
  test("a Fill's entries are never swept, undone or counted from another page of the tab (an SPA move to another application)", async () => {
    const A = "https://wd.example/apply/a", B = "https://wd.example/apply/b";
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 1 });
    await runEntries(depsFor(pg, bankOf(...jobs(1, 2, 3)), { where: A }), "fill");
    expect(entryCount(pg, WE)).toBe(3);
    expect(entriesCount(A)).toBe(2);
    // The tab is now on another application whose panels carry the same ids: they are the person's, not Fill's.
    const onB = depsFor(pg, bankOf(), { where: B });
    expect(entriesCount(B)).toBe(0);
    expect(await sweepEmptyEntries(onB)).toEqual({ removed: 0, stuck: 0, left: 0 });
    expect(await undoEntries(onB, new Set(), new Set())).toEqual({ deleted: 0, kept: 0, stuck: 0 });
    expect(entryCount(pg, WE)).toBe(3);
    expect(dels(pg)).toBe(0);
  });

  test("on the page they were made on, the same records are swept as before", async () => {
    const A = "https://wd.example/apply/a";
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 1 });
    const d = depsFor(pg, bankOf(...jobs(1, 2, 3)), { where: A });
    await runEntries(d, "fill");
    expect((await sweepEmptyEntries(d)).removed).toBe(2);
    expect(entryCount(pg, WE)).toBe(1);
  });
});

describe("the count on a bank shaped like a real one (keys as saved on Workday, iCIMS and myworkdaysite; values synthetic)", () => {
  test("Work Experience is brought to 4 entries and Education to 2", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title", "Company", "Location", "Role Description"]);
    addSection(pg, "Education", ["School or University", "Degree", "Field of Study"]);
    const bank = bankOf(
      answer("job title", ["Engineer"]), answer("company", ["Example Co"]),
      ...[2, 3, 4].flatMap(n => [answer("job title vani section " + n, ["Engineer"]), answer("company vani section " + n, ["Example Co"])]),
      answer("location vani section 2", ["Example City"]),
      answer("degree type", ["Bachelor"], ["degree type", "degree"]), answer("degree type vani section 2", ["Master"]),
      answer("field of study vani section 2", ["Example Studies"]), answer("major", ["Example Studies"]),
    );
    await runEntries(depsFor(pg, bank), "fill");
    expect(entryCount(pg, WE)).toBe(4);
    expect(entryCount(pg, "Education")).toBe(2);
  });
});

// --- Workday entries are numbered by their position in the section (extract.numberRefs): the owner's live page -------------

describe("owner-shaped: Education is brought to the two entries saved, not four", () => {
  /** The first live Fill's keys, as the owner's bank held them (synthetic values): its Year / Year pairs were counted over the page. */
  const ownerBank = (): ReturnType<typeof bankOf> => bankOf(
    answer("year", ["2017"]), ...[2, 3, 4].map(i => answer("year vani section " + i, ["2017"])),
    answer("school or university", ["Example University"]), answer("school or university vani section 2", ["Sample College"]),
    answer("degree type", ["Bachelors"], ["degree type", "degree"]), answer("degree type vani section 2", ["Masters"]), answer("degree vani section 2", ["Masters"]),
    answer("field of study vani section 2", ["Test Science"]), answer("major", ["Test Science"]), answer("discipline", ["Test Science"]),
  );
  const eduFields = ["School or University", "Degree", "Field of Study", "Overall Result (GPA)", "Year", "Year"];

  test("two 'Year' controls in each entry do not count entries 3 and 4", async () => {
    const pg = newPage();
    addSection(pg, "Education", eduFields);
    await runEntries(depsFor(pg, ownerBank()), "fill");
    expect(entryCount(pg, "Education")).toBe(2);
  });

  test("the repeated label is marked in its entry and left out of what decides", () => {
    const pg = newPage();
    const sec = addSection(pg, "Education", eduFields, { entries: 2 });
    const refs = fieldsOf(sec);
    const years = refs.filter(r => r.info.label.startsWith("Education Year"));
    expect(years.map(r => r.info.label)).toEqual(["Education Year", "Education Year 2", "Education Year (vani section 2)", "Education Year 2 (vani section 2)"]);
    expect(years.every(r => r.entry?.repeated === true)).toBe(true);
    expect(refs.filter(r => !r.info.label.startsWith("Education Year")).every(r => r.entry?.repeated === undefined)).toBe(true);
  });
});

describe("numbering by entry", () => {
  test("an entry's number is its position in the section, not the counter in its id", () => {
    const pg = newPage();
    const sec = addSection(pg, WE, ["Job Title"], { entries: 3 });
    const [, second, third] = entriesOf(sec as unknown as Element);
    expect(fieldsOf(second!.el as unknown as FEl).map(r => [r.info.label, r.entry?.n])).toEqual([["Work Experience Job Title (vani section 2)", 2]]);
    expect(fieldsOf(third!.el as unknown as FEl).map(r => r.info.label)).toEqual(["Work Experience Job Title (vani section 3)"]); // a scan of one entry numbers it as the page's does
  });

  test("a field another entry lacks does not move the numbers (a hidden 'To')", () => {
    const pg = newPage();
    const sec = addSection(pg, WE, ["Job Title", "To"], { entries: 3 });
    const first = entriesOf(sec as unknown as Element)[0]!.el as unknown as FEl;
    first.querySelectorAll("input").find(i => i.attrs["data-label"] === "To")!.remove();
    expect(fieldsOf(pg.doc).filter(r => r.info.label.startsWith("Work Experience To")).map(r => r.info.label)).toEqual(["Work Experience To (vani section 2)", "Work Experience To (vani section 3)"]);
  });

  test("after Delete of entry 1 the next entry reads as entry 1 and the third as entry 2", () => {
    const pg = newPage();
    const sec = addSection(pg, WE, ["Job Title"], { entries: 3 });
    expect(fieldsOf(pg.doc).map(r => r.info.label)).toEqual(["Work Experience Job Title", "Work Experience Job Title (vani section 2)", "Work Experience Job Title (vani section 3)"]);
    entriesOf(sec as unknown as Element)[0]!.el.remove();
    expect(fieldsOf(pg.doc).map(r => r.info.label)).toEqual(["Work Experience Job Title", "Work Experience Job Title (vani section 2)"]);
  });

  test("an untouched entry is still untouched after another entry's Delete renumbers it (the sweep compares what a label asks)", async () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"]);
    const d = depsFor(pg, bankOf(...jobs(1, 2, 3)));
    await runEntries(d, "fill");
    expect(entryCount(pg, WE)).toBe(3);
    entriesOf(pg.sections.get(WE) as unknown as Element)[0]!.el.remove(); // the page renumbers: entry 2 is now entry 1
    expect(await sweepEmptyEntries(d)).toEqual({ removed: 2, stuck: 0, left: 0 });
  });

  test("a field outside every entry is counted over the page, apart from the entries' numbering", () => {
    const pg = newPage();
    addSection(pg, WE, ["Job Title"], { entries: 2 });
    for (const n of ["a", "b"]) pg.doc.body.append(pg.doc.el("input", { "data-label": "Job Title", "data-kind": "text", name: n }));
    expect(fieldsOf(pg.doc).map(r => r.info.label)).toEqual(["Work Experience Job Title", "Work Experience Job Title (vani section 2)", "Job Title", "Job Title (vani section 2)"]);
  });
});

describe("fields inside an entry are named for their section", () => {
  /** A split date as scanForm reads it, in entry `n` of a section whose heading says `heading` (null: no heading element). */
  const dated = (heading: string | null, entries = 2): { refs: FieldRef[]; labels: string[] } => {
    const pg = newPage();
    const group = pg.doc.body.append(pg.doc.el("div", { role: "group", "aria-labelledby": "Work-Experience-section" }));
    if (heading !== null) group.append(pg.doc.el("h4", { id: "Work-Experience-section" }, heading));
    group.append(pg.doc.el("button", { "data-automation-id": "add-button" }, "Add"));
    for (let n = 1; n <= entries; n++) {
      const id = "Work-Experience-" + n + "-panel";
      const entry = group.insertBefore(pg.doc.el("div", { role: "group", "aria-labelledby": id }), group.children.at(-1)!);
      entry.append(pg.doc.el("input", { "data-label": "From*", name: "f" + n }));
      entry.append(pg.doc.el("input", { "data-label": "To*", name: "t" + n }));
    }
    const refs = group.querySelectorAll("input").map(el => ({ info: { kind: "date", label: el.attrs["data-label"]!, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] }, els: [el as unknown as HTMLElement], widget: "split-date" as const, manual: "" }));
    numberRefs(refs);
    return { refs, labels: refs.map(r => r.info.label) };
  };

  test("the section's heading, then the legend, then the entry's number", () => {
    expect(dated("Work Experience").labels).toEqual(["Work Experience From*", "Work Experience To*", "Work Experience From* (vani section 2)", "Work Experience To* (vani section 2)"]);
  });
  test("no heading element: the id of the section's label, dashes as spaces", () => {
    expect(dated(null, 1).labels).toEqual(["Work Experience From*", "Work Experience To*"]);
  });
  test("a long heading is cut, so the legend and the number still tell From from To", () => {
    const { labels } = dated("Work Experience ".repeat(40), 2);
    expect(new Set(labels.map(l => normalizeLabel(l))).size).toBe(4);
    expect(labels.every(l => l.length < 100)).toBe(true);
  });
  test("non-date fields inside a repeating section are also named for the section", () => {
    const pg = newPage();
    const sec = addSection(pg, WE, ["From", "Job Title"], { entries: 1 });
    expect(fieldsOf(sec).map(r => r.info.label)).toEqual(["Work Experience From", "Work Experience Job Title"]);
  });
});
