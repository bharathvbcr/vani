// Tests for section-prefixed repeating-section labels, yellow legacy fallback,
// read-only sibling container grouping on non-Workday portals, and Workday host gating.
// Synthetic values only.
import { describe, expect, test } from "bun:test";
import { type FieldRef, numberRefs } from "../src/extract";
import { answerKey } from "../src/bank";
import { CONFIDENT, matchField } from "../src/match";
import { normalizeLabel } from "../src/normalize";
import { newPromptBudget } from "../src/fill";
import { type EntriesDeps, resetEntries, runEntries } from "../src/entries";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

class FEl {
  nodeType = 1;
  parent: FEl | null = null;
  children: FEl[] = [];
  attrs: Record<string, string> = {};
  value = "";
  onclick: (() => void) | null = null;
  constructor(public localName: string, attrs: Record<string, string> = {}, public text = "") {
    this.attrs = { ...attrs };
  }
  get parentElement(): FEl | null { return this.parent; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  append(c: FEl): FEl { c.parent = this; this.children.push(c); return c; }
  remove(): void {
    if (this.parent) {
      this.parent.children = this.parent.children.filter(c => c !== this);
      this.parent = null;
    }
  }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  hasAttribute(n: string): boolean { return n in this.attrs; }
  contains(o: FEl | null): boolean {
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
  querySelectorAll(sel: string): FEl[] {
    const out: FEl[] = [];
    const walk = (el: FEl): void => { for (const c of el.children) { if (c.matches(sel)) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
}

const el = (tag: string, attrs: Record<string, string> = {}, text = ""): FEl => new FEl(tag, attrs, text);

const makeRefs = (root: FEl): FieldRef[] => {
  const refs: FieldRef[] = root.querySelectorAll("input, textarea").map(input => ({
    info: {
      kind: (input.attrs["data-kind"] ?? "text") as FieldInfo["kind"],
      label: input.attrs["data-label"] ?? "",
      name: input.attrs["name"] ?? "",
      autocomplete: "",
      automationId: input.attrs["data-automation-id"] ?? "",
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

const addWorkdaySection = (body: FEl, name: string, fields: string[], entries = 1): FEl => {
  const slug = name.replace(/\s+/g, "-");
  const sec = body.append(el("div", { role: "group", "aria-labelledby": `${slug}-section` }));
  sec.append(el("h4", { id: `${slug}-section` }, name));
  for (let n = 1; n <= entries; n++) {
    const id = `${slug}-${n}-panel`;
    const entry = sec.append(el("div", { role: "group", "aria-labelledby": id }));
    entry.append(el("h5", { id }, `${name} ${n}`));
    for (const f of fields) {
      const [label, kind = "text"] = f.split("|");
      entry.append(el("input", { "data-label": label!, "data-kind": kind, name: `${slug}-${n}--${label}` }));
    }
  }
  return sec;
};

const ans = (key: string, value: string, over: Partial<Answer> = {}): Answer => ({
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
  ...over,
});

const bankOf = (...answers: Answer[]) => {
  const b = emptyBank();
  for (const a of answers) b.answers[a.key] = a;
  return b;
};

const NOW = Date.parse("2026-06-15T12:00:00.000Z");

describe("Workday section prefixing on non-date repeating-section fields", () => {
  test("shared labels (Location, Description) in Work Experience and Education get distinct prefixed labels and bank keys", () => {
    const body = el("body");
    addWorkdaySection(body, "Work Experience", ["Job Title", "Location", "Description|textarea"], 2);
    addWorkdaySection(body, "Education", ["School", "Location", "Description|textarea"], 2);

    const refs = makeRefs(body);
    const labels = refs.map(r => r.info.label);
    const keys = refs.map(r => answerKey(r.info));

    expect(labels).toEqual([
      "Work Experience Job Title",
      "Work Experience Location",
      "Work Experience Description",
      "Work Experience Job Title (vani section 2)",
      "Work Experience Location (vani section 2)",
      "Work Experience Description (vani section 2)",
      "Education School",
      "Education Location",
      "Education Description",
      "Education School (vani section 2)",
      "Education Location (vani section 2)",
      "Education Description (vani section 2)",
    ]);
    expect(new Set(keys).size).toBe(12);
    expect(keys[1]).toBe("work experience location");
    expect(keys[7]).toBe("education location");
    expect(keys[2]).toBe("work experience description");
    expect(keys[8]).toBe("education description");
  });

  test("long section headings stay within MAX_SECTION_NAME so (vani section N) markers are not truncated", () => {
    const body = el("body");
    const longHeading = "Work Experience And Professional Employment History ".repeat(5);
    addWorkdaySection(body, longHeading, ["Location", "Description"], 2);

    const refs = makeRefs(body);
    const normKeys = refs.map(r => normalizeLabel(r.info.label));
    expect(new Set(normKeys).size).toBe(4);
    expect(normKeys[2]).toEndWith("vani section 2");
    expect(normKeys[3]).toEndWith("vani section 2");
    expect(refs[0]!.info.sectionPrefix!.length).toBeLessThanOrEqual(40);
  });

  test("does not double-prefix a field whose label already starts with the section name", () => {
    const body = el("body");
    addWorkdaySection(body, "Education", ["Education Level", "Location"], 1);
    const refs = makeRefs(body);
    expect(refs.map(r => r.info.label)).toEqual(["Education Level", "Education Location"]);
  });
});

describe("matchField section-prefixed matching and legacy unprefixed yellow fallback", () => {
  test("does not return a green 0.9 match across different Workday sections", () => {
    const body = el("body");
    addWorkdaySection(body, "Work Experience", ["Location", "Description"], 1);
    addWorkdaySection(body, "Education", ["Location", "Description"], 1);
    const refs = makeRefs(body);
    const workLoc = refs[0]!.info;
    const workDesc = refs[1]!.info;
    const eduLoc = refs[2]!.info;
    const eduDesc = refs[3]!.info;

    const bank = bankOf(
      ans("work experience location", "Austin, TX"),
      ans("work experience description", "Built distributed systems"),
    );

    const workLocMatch = matchField(workLoc, bank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(workLocMatch).not.toBeNull();
    expect(workLocMatch!.score).toBe(0.9);
    expect(workLocMatch!.review).toBe(false);
    expect(workLocMatch!.value).toEqual(["Austin, TX"]);

    const workDescMatch = matchField(workDesc, bank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(workDescMatch!.score).toBe(0.9);
    expect(workDescMatch!.review).toBe(false);

    // Education Location and Description must NOT match Work Experience's answers at green 0.9 (or at all).
    const eduLocMatch = matchField(eduLoc, bank, "acme.wd5.myworkdayjobs.com", NOW);
    const eduDescMatch = matchField(eduDesc, bank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(eduLocMatch).toBeNull();
    expect(eduDescMatch).toBeNull();
  });

  test("each Workday section fills with its own saved answer at green 0.9", () => {
    const body = el("body");
    addWorkdaySection(body, "Work Experience", ["Location", "Description"], 1);
    addWorkdaySection(body, "Education", ["Location", "Description"], 1);
    const [workLoc, workDesc, eduLoc, eduDesc] = makeRefs(body).map(r => r.info);

    const bank = bankOf(
      ans("work experience location", "Seattle, WA"),
      ans("work experience description", "Backend engineering"),
      ans("education location", "Boston, MA"),
      ans("education description", "Computer Science"),
    );

    expect(matchField(workLoc!, bank, "acme.wd5.myworkdayjobs.com", NOW)).toMatchObject({ score: 0.9, review: false, value: ["Seattle, WA"] });
    expect(matchField(workDesc!, bank, "acme.wd5.myworkdayjobs.com", NOW)).toMatchObject({ score: 0.9, review: false, value: ["Backend engineering"] });
    expect(matchField(eduLoc!, bank, "acme.wd5.myworkdayjobs.com", NOW)).toMatchObject({ score: 0.9, review: false, value: ["Boston, MA"] });
    expect(matchField(eduDesc!, bank, "acme.wd5.myworkdayjobs.com", NOW)).toMatchObject({ score: 0.9, review: false, value: ["Computer Science"] });
  });

  test("legacy unprefixed bank answers appear as yellow review candidates when no prefixed answer exists", () => {
    const body = el("body");
    addWorkdaySection(body, "Work Experience", ["Location", "Description"], 2);
    const refs = makeRefs(body);
    const loc1 = refs[0]!.info;
    const desc1 = refs[1]!.info;
    const loc2 = refs[2]!.info;

    const legacyBank = bankOf(
      ans("location", "Denver, CO"),
      ans("location vani section 2", "Chicago, IL"),
      ans("description", "Legacy role summary"),
    );

    const m1 = matchField(loc1, legacyBank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(m1).not.toBeNull();
    expect(m1!.value).toEqual(["Denver, CO"]);
    expect(m1!.review).toBe(true);
    expect(m1!.score).toBeLessThan(CONFIDENT);

    const m2 = matchField(loc2, legacyBank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(m2).not.toBeNull();
    expect(m2!.value).toEqual(["Chicago, IL"]);
    expect(m2!.review).toBe(true);
    expect(m2!.score).toBeLessThan(CONFIDENT);

    const mDesc = matchField(desc1, legacyBank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(mDesc).not.toBeNull();
    expect(mDesc!.value).toEqual(["Legacy role summary"]);
    expect(mDesc!.review).toBe(true);
    expect(mDesc!.score).toBeLessThan(CONFIDENT);
  });

  test("exact prefixed key outranks a newer legacy unprefixed key and stays green", () => {
    const body = el("body");
    addWorkdaySection(body, "Work Experience", ["Location"], 1);
    const workLoc = makeRefs(body)[0]!.info;

    const bank = bankOf(
      ans("work experience location", "Portland, OR", { updatedAt: "2026-01-01T00:00:00.000Z" }),
      ans("location", "Legacy City", { updatedAt: "2026-06-10T00:00:00.000Z" }),
    );

    const m = matchField(workLoc, bank, "acme.wd5.myworkdayjobs.com", NOW);
    expect(m).not.toBeNull();
    expect(m!.value).toEqual(["Portland, OR"]);
    expect(m!.score).toBe(0.9);
    expect(m!.review).toBe(false);
  });
});

describe("read-only DOM heuristic grouping on non-Workday portals", () => {
  test("hiding a conditional End Date in entry 1 of repeated fieldsets does not shift entry 2 End Date to index 1", () => {
    const body = el("body");
    const form = body.append(el("form"));
    const wrap = form.append(el("div", { class: "employment-list" }));

    // Entry 1: Current role checked -> End Date is hidden/absent from DOM
    const fs1 = wrap.append(el("fieldset", { class: "employment-entry" }));
    fs1.append(el("input", { "data-label": "Company", name: "emp_0_company" }));
    fs1.append(el("input", { "data-label": "Job Title", name: "emp_0_title" }));
    fs1.append(el("input", { "data-label": "Start Date", "data-kind": "date", name: "emp_0_start" }));
    fs1.append(el("input", { "data-label": "Current role", "data-kind": "checkbox", name: "emp_0_current" }));

    // Entry 2: Past role -> End Date is visible
    const fs2 = wrap.append(el("fieldset", { class: "employment-entry" }));
    fs2.append(el("input", { "data-label": "Company", name: "emp_1_company" }));
    fs2.append(el("input", { "data-label": "Job Title", name: "emp_1_title" }));
    fs2.append(el("input", { "data-label": "Start Date", "data-kind": "date", name: "emp_1_start" }));
    fs2.append(el("input", { "data-label": "End Date", "data-kind": "date", name: "emp_1_end" }));
    fs2.append(el("input", { "data-label": "Current role", "data-kind": "checkbox", name: "emp_1_current" }));

    const refs = makeRefs(body);
    expect(refs.map(r => r.info.label)).toEqual([
      "Company",
      "Job Title",
      "Start Date",
      "Current role",
      "Company (vani section 2)",
      "Job Title (vani section 2)",
      "Start Date (vani section 2)",
      "End Date (vani section 2)",
      "Current role (vani section 2)",
    ]);
  });

  test("works for repeated list items (<li>) and card <div>s with nested field wrappers", () => {
    for (const [parentTag, itemTag] of [["ul", "li"], ["div", "div"]] as const) {
      const body = el("body");
      const list = body.append(el(parentTag, { class: "entries" }));

      // Entry 1 missing End Date
      const item1 = list.append(el(itemTag, { class: "card" }));
      item1.append(el("div", { class: "row" })).append(el("input", { "data-label": "Employer" }));
      item1.append(el("div", { class: "row" })).append(el("input", { "data-label": "Role" }));

      // Entry 2 has End Date
      const item2 = list.append(el(itemTag, { class: "card" }));
      item2.append(el("div", { class: "row" })).append(el("input", { "data-label": "Employer" }));
      item2.append(el("div", { class: "row" })).append(el("input", { "data-label": "Role" }));
      item2.append(el("div", { class: "row" })).append(el("input", { "data-label": "End Date", "data-kind": "date" }));

      // Entry 3 has End Date
      const item3 = list.append(el(itemTag, { class: "card" }));
      item3.append(el("div", { class: "row" })).append(el("input", { "data-label": "Employer" }));
      item3.append(el("div", { class: "row" })).append(el("input", { "data-label": "Role" }));
      item3.append(el("div", { class: "row" })).append(el("input", { "data-label": "End Date", "data-kind": "date" }));

      const refs = makeRefs(body);
      const endDates = refs.filter(r => r.info.label.startsWith("End Date")).map(r => r.info.label);
      expect(endDates).toEqual(["End Date (vani section 2)", "End Date (vani section 3)"]);
    }
  });

  test("unrelated sibling fieldsets and single-section forms keep flat numbering", () => {
    const body = el("body");
    const form = body.append(el("form"));

    const personal = form.append(el("fieldset"));
    personal.append(el("input", { "data-label": "First Name" }));
    personal.append(el("input", { "data-label": "Last Name" }));
    personal.append(el("input", { "data-label": "Email" }));
    personal.append(el("input", { "data-label": "Location" }));

    const work = form.append(el("fieldset"));
    work.append(el("input", { "data-label": "Company" }));
    work.append(el("input", { "data-label": "Job Title" }));
    work.append(el("input", { "data-label": "Start Date" }));
    work.append(el("input", { "data-label": "Location" }));

    const refs = makeRefs(body);
    // Unrelated fieldsets must NOT be grouped as entry 1 and entry 2 (Company must stay "Company", not "(vani section 2)").
    expect(refs.map(r => r.info.label)).toEqual([
      "First Name",
      "Last Name",
      "Email",
      "Location",
      "Company",
      "Job Title",
      "Start Date",
      "Location (vani section 2)",
    ]);
  });

  test("two distinct repeated sections under the same form number independently", () => {
    const body = el("body");
    const form = body.append(el("form"));

    const w1 = form.append(el("fieldset"));
    w1.append(el("input", { "data-label": "Company" }));
    w1.append(el("input", { "data-label": "Job Title" }));

    const w2 = form.append(el("fieldset"));
    w2.append(el("input", { "data-label": "Company" }));
    w2.append(el("input", { "data-label": "Job Title" }));
    w2.append(el("input", { "data-label": "End Date", "data-kind": "date" }));

    const e1 = form.append(el("fieldset"));
    e1.append(el("input", { "data-label": "School" }));
    e1.append(el("input", { "data-label": "Degree" }));

    const e2 = form.append(el("fieldset"));
    e2.append(el("input", { "data-label": "School" }));
    e2.append(el("input", { "data-label": "Degree" }));

    const refs = makeRefs(body);
    expect(refs.map(r => r.info.label)).toEqual([
      "Company",
      "Job Title",
      "Company (vani section 2)",
      "Job Title (vani section 2)",
      "End Date (vani section 2)",
      "School",
      "Degree",
      "School (vani section 2)",
      "Degree (vani section 2)",
    ]);
  });
});

describe("heading-based sectionPrefix on non-Workday multi-section forms", () => {
  test("multi-section non-Workday form sharing Location, Description, From, and To gets distinct sectionPrefix bank keys and zero cross-section green matches", () => {
    const body = el("body");
    const form = body.append(el("form"));

    const workSec = form.append(el("section"));
    workSec.append(el("h2", {}, "Work Experience"));
    for (let i = 0; i < 2; i++) {
      const card = workSec.append(el("fieldset", { class: "entry" }));
      card.append(el("input", { "data-label": "Job Title", name: `work_${i}_title` }));
      card.append(el("input", { "data-label": "Location", name: `work_${i}_loc` }));
      card.append(el("textarea", { "data-label": "Description", "data-kind": "textarea", name: `work_${i}_desc` }));
      card.append(el("input", { "data-label": "From", "data-kind": "date", name: `work_${i}_from` }));
      card.append(el("input", { "data-label": "To", "data-kind": "date", name: `work_${i}_to` }));
    }

    const eduSec = form.append(el("section"));
    eduSec.append(el("h2", {}, "Education"));
    for (let i = 0; i < 2; i++) {
      const card = eduSec.append(el("fieldset", { class: "entry" }));
      card.append(el("input", { "data-label": "School", name: `edu_${i}_school` }));
      card.append(el("input", { "data-label": "Location", name: `edu_${i}_loc` }));
      card.append(el("textarea", { "data-label": "Description", "data-kind": "textarea", name: `edu_${i}_desc` }));
      card.append(el("input", { "data-label": "From", "data-kind": "date", name: `edu_${i}_from` }));
      card.append(el("input", { "data-label": "To", "data-kind": "date", name: `edu_${i}_to` }));
    }

    const refs = makeRefs(body);
    const keys = refs.map(r => answerKey(r.info));
    expect(new Set(keys).size).toBe(20);

    const workLoc1 = refs.find(r => r.info.name === "work_0_loc")!.info;
    const workDesc1 = refs.find(r => r.info.name === "work_0_desc")!.info;
    const workFrom1 = refs.find(r => r.info.name === "work_0_from")!.info;
    const workTo1 = refs.find(r => r.info.name === "work_0_to")!.info;
    const eduLoc1 = refs.find(r => r.info.name === "edu_0_loc")!.info;
    const eduDesc1 = refs.find(r => r.info.name === "edu_0_desc")!.info;
    const eduFrom1 = refs.find(r => r.info.name === "edu_0_from")!.info;
    const eduTo1 = refs.find(r => r.info.name === "edu_0_to")!.info;

    expect(workLoc1.sectionPrefix).toBe("Work Experience");
    expect(eduLoc1.sectionPrefix).toBe("Education");
    expect(answerKey(workLoc1)).toBe("work experience location");
    expect(answerKey(eduLoc1)).toBe("education location");
    expect(answerKey(workDesc1)).toBe("work experience description");
    expect(answerKey(eduDesc1)).toBe("education description");
    expect(answerKey(workFrom1)).toBe("work experience from");
    expect(answerKey(eduFrom1)).toBe("education from");
    expect(answerKey(workTo1)).toBe("work experience to");
    expect(answerKey(eduTo1)).toBe("education to");

    // Bank contains only Work Experience answers: Education fields must NOT get green matches.
    const workOnlyBank = bankOf(
      ans("work experience location", "Austin, TX"),
      ans("work experience description", "Built distributed systems"),
      ans("work experience from", "2021-03", { kind: "date" }),
      ans("work experience to", "2024-05", { kind: "date" }),
    );
    expect(matchField(workLoc1, workOnlyBank, "boards.greenhouse.io", NOW)).toMatchObject({ score: 0.9, review: false, value: ["Austin, TX"] });
    expect(matchField(workDesc1, workOnlyBank, "boards.greenhouse.io", NOW)).toMatchObject({ score: 0.9, review: false, value: ["Built distributed systems"] });
    expect(matchField(eduLoc1, workOnlyBank, "boards.greenhouse.io", NOW)).toBeNull();
    expect(matchField(eduDesc1, workOnlyBank, "boards.greenhouse.io", NOW)).toBeNull();

    // Legacy unprefixed answers fall back at yellow review confidence (< CONFIDENT).
    const legacyBank = bankOf(ans("location", "Denver, CO"), ans("description", "Legacy summary"));
    const legacyLoc = matchField(workLoc1, legacyBank, "boards.greenhouse.io", NOW);
    expect(legacyLoc).not.toBeNull();
    expect(legacyLoc!.review).toBe(true);
    expect(legacyLoc!.score).toBeLessThan(CONFIDENT);
  });

  test("infers sectionPrefix from legend, aria-labelledby, aria-label, and preceding h3 in flat forms, capped at 40 chars", () => {
    const body = el("body");
    const form = body.append(el("form"));

    // 1. <fieldset><legend>
    const fs = form.append(el("fieldset"));
    fs.append(el("legend", {}, "Certifications"));
    for (let i = 0; i < 2; i++) {
      const item = fs.append(el("div", { class: "cert-row" }));
      item.append(el("input", { "data-label": "Name", name: `cert_${i}_name` }));
      item.append(el("input", { "data-label": "Location", name: `cert_${i}_loc` }));
    }

    // 2. aria-labelledby
    const region = form.append(el("div", { role: "region", "aria-labelledby": "lang-hdr" }));
    region.append(el("h4", { id: "lang-hdr" }, "Languages"));
    for (let i = 0; i < 2; i++) {
      const item = region.append(el("div", { class: "lang-row" }));
      item.append(el("input", { "data-label": "Name", name: `lang_${i}_name` }));
      item.append(el("input", { "data-label": "Proficiency", name: `lang_${i}_prof` }));
    }

    // 3. aria-label (over 40 chars -> capped)
    const longName = "Professional Employment History And Prior Roles In Detail";
    const ariaSec = form.append(el("div", { "aria-label": longName }));
    for (let i = 0; i < 2; i++) {
      const item = ariaSec.append(el("div", { class: "role-row" }));
      item.append(el("input", { "data-label": "Location", name: `role_${i}_loc` }));
      item.append(el("input", { "data-label": "Description", name: `role_${i}_desc` }));
    }

    // 4. Flat form with preceding <h3> before sibling <fieldset>s
    form.append(el("h3", {}, "Education"));
    for (let i = 0; i < 2; i++) {
      const card = form.append(el("fieldset", { class: "edu-card" }));
      card.append(el("input", { "data-label": "School", name: `flat_edu_${i}_school` }));
      card.append(el("input", { "data-label": "Location", name: `flat_edu_${i}_loc` }));
    }

    const refs = makeRefs(body);
    expect(refs.find(r => r.info.name === "cert_0_loc")!.info.sectionPrefix).toBe("Certifications");
    expect(refs.find(r => r.info.name === "lang_0_name")!.info.sectionPrefix).toBe("Languages");
    const roleLoc = refs.find(r => r.info.name === "role_0_loc")!.info;
    expect(roleLoc.sectionPrefix!.length).toBeLessThanOrEqual(40);
    expect(roleLoc.sectionPrefix).toBe(longName.slice(0, 40).trim());
    expect(refs.find(r => r.info.name === "flat_edu_0_loc")!.info.sectionPrefix).toBe("Education");
  });

  test("single-entry non-Workday Work Experience and Education sections sharing Location and Description get distinct sectionPrefix keys", () => {
    const body = el("body");
    const form = body.append(el("form"));
    const workSec = form.append(el("section"));
    workSec.append(el("h2", {}, "Work Experience"));
    workSec.append(el("input", { "data-label": "Location", name: "w_loc" }));
    workSec.append(el("textarea", { "data-label": "Description", "data-kind": "textarea", name: "w_desc" }));

    const eduSec = form.append(el("section"));
    eduSec.append(el("h2", {}, "Education"));
    eduSec.append(el("input", { "data-label": "Location", name: "e_loc" }));
    eduSec.append(el("textarea", { "data-label": "Description", "data-kind": "textarea", name: "e_desc" }));

    const refs = makeRefs(body);
    expect(refs.map(r => answerKey(r.info))).toEqual([
      "work experience location",
      "work experience description",
      "education location",
      "education description",
    ]);
  });
});

describe("runEntries host gating", () => {
  test("makes zero DOM clicks on unclassified non-form hosts and unread job sites even when Add/Delete buttons exist", async () => {
    resetEntries();
    for (const host of ["careers.example.com", "www.glassdoor.com", "www.naukri.com", "127.0.0.1"]) {
      const body = el("body");
      const clicks: string[] = [];
      const sec = addWorkdaySection(body, "Work Experience", ["Job Title", "Company"], 1);
      const addBtn = sec.append(el("button", { "data-automation-id": "add-button" }, "Add"));
      addBtn.onclick = () => clicks.push("add");
      const delBtn = sec.append(el("button", {}, "Delete"));
      delBtn.onclick = () => clicks.push("delete");

      const bank = bankOf(
        ans("work experience job title", "Engineer"),
        ans("work experience job title vani section 2", "Senior Engineer"),
      );
      const deps: EntriesDeps = {
        root: body as unknown as ParentNode,
        host,
        scan: r => makeRefs(r as unknown as FEl),
        read: r => r.info.value,
        click: btn => { clicks.push("clicked"); (btn as unknown as FEl).onclick?.(); },
        usable: info => matchField(info, bank, host, NOW, null) !== null,
        budget: newPromptBudget(),
      };

      const res = await runEntries(deps, "fill");
      expect(res).toEqual({ added: 0, notes: [] });
      expect(clicks).toEqual([]);
    }
  });
});
