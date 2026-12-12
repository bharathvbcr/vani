// In-browser checks for Workday's repeatable sections, run by opening test/workdayentries.html (a synthetic page that behaves as a
// live My Experience step was observed to; invented values only). Real scan, matching, entries phase, fill and undo: the
// fake-DOM twin is workdayentries.test.ts. Writes PASS/FAIL lines into #results and sets document.title.
import { readRefValue, scanForm } from "../src/extract";
import { ENTRY_LIMITS, type EntryOps, entriesCount, entriesOf, findSections, resetEntries, runEntries, undoEntries } from "../src/entries";
import { beginFill, fillAll, filledElements, newPromptBudget, realClick, undoFill } from "../src/fill";
import { matchField } from "../src/match";
import { normalizeLabel } from "../src/normalize";
import { type Answer, emptyBank } from "../src/types";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const J = (v: unknown): string => JSON.stringify(v);
const log = (window as unknown as { __log: string[] }).__log;
const HOST = "wd.example";

const answer = (key: string, value: string): Answer => ({ key, labels: [], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false });
const bank = emptyBank();
for (const a of [
  answer("job title", "Test Engineer"), answer("job title vani section 2", "Test Lead"), answer("job title vani section 3", "Test Intern"),
  answer("company", "Example Corp"), answer("company vani section 2", "Sample Labs"),
  answer("school or university", "Example University"),
  answer("language", "Test Language A"), answer("language vani section 2", "Test Language B"), answer("language vani section 3", "Test Language C"),
]) bank.answers[a.key] = a;

const section = (name: string): HTMLElement => findSections(document).find(s => s.name === name)!.el;
const count = (name: string): number => entriesOf(section(name)).length;
const values = (name: string): string[] => entriesOf(section(name)).map(e => [...e.el.querySelectorAll("input")].map(i => i.value).join("|"));
const ops: EntryOps = { root: document, host: "wd5.myworkdayjobs.com", scan: r => scanForm(r).refs, read: readRefValue, click: realClick };
const usable = (info: Parameters<typeof matchField>[0]): boolean => matchField(info, bank, HOST, Date.now(), null) !== null;

/**
 * The page as a live My Experience step was read to be (workdayentries.html?owner): four Work Experience entries whose
 * "I currently work here" boxes all share one name, From/To as a Month + Year spinbutton pair under a legend (To leaves the
 * page while the box is ticked), and Education with a lone Year spinbutton for each date. The bank is shaped like the
 * owner's: keys the first live Fill made from the page's own labels, and the answers a person saved for entry 1 and 2.
 */
async function owner(): Promise<void> {
  const N = (xs: string[]): string[] => xs.map(normalizeLabel); // a legend's "*" is not part of the question
  const host = "wd5.myworkdayjobs.com";
  const owned = emptyBank();
  const save = (key: string, value: string[], over: Partial<Answer> = {}): void => { owned.answers[key] = { ...answer(key, value[0]!), value, ...over }; };
  save("school or university", ["Example University"]);
  save("school or university vani section 2", ["Sample College"]);
  save("degree type", ["Bachelors"], { labels: ["degree type", "degree"] });
  save("degree type vani section 2", ["Masters"]);
  save("degree vani section 2", ["Masters"]);
  save("field of study vani section 2", ["Test Science"]);
  save("major", ["Test Science"]);
  save("discipline", ["Test Science"]);
  // What the first live capture stored for the four "Year" controls: the part's own automation id, numbered over the page.
  ["year", "year vani section 2", "year vani section 3", "year vani section 4"].forEach((k, i) => save(k, ["2017"], { signatures: ["myworkdayjobs.com|dateSectionYear-input" + (i === 0 ? "" : "@" + (i + 1))] }));
  save(normalizeLabel("Education From"), ["2013"]);
  save(normalizeLabel("Education From (vani section 2)"), ["2017-09"]);
  save(normalizeLabel("Education To (Actual or Expected)"), ["2017"]);
  save(normalizeLabel("Education To (Actual or Expected) (vani section 2)"), ["2019"]);
  save(normalizeLabel("Work Experience From"), ["2016-03"]);
  save(normalizeLabel("Work Experience To"), ["2018-04"]);
  save("work experience 1", ["yes"], { kind: "checkbox", signatures: ["myworkdayjobs.com|currentlyWorkHere"] });
    const labelsIn = (name: string, kind: string): string[] => scanForm(document).refs.filter(r => r.info.kind === kind && section(name).contains(r.els[0]!)).map(r => normalizeLabel(r.info.label));
  const boxes = (): HTMLInputElement[] => [...section("Work Experience").querySelectorAll<HTMLInputElement>("input[type=checkbox]")];
  const owns = (info: Parameters<typeof matchField>[0]): boolean => matchField(info, owned, host, Date.now(), null) !== null;

  check("owner page: four Work Experience entries and no Education", count("Work Experience") === 4 && count("Education") === 0, [count("Work Experience"), count("Education")].join());
  const box = scanForm(document).refs.filter(r => r.info.kind === "checkbox");
  check("checkboxes: the four boxes that share a name are four fields, each its own label and entry number", box.length === 4 && box.every(r => r.els.length === 1 && r.info.options.length === 0)
    && J(box.map(r => r.info.label)) === J(["Work Experience I currently work here", "Work Experience I currently work here (vani section 2)", "Work Experience I currently work here (vani section 3)", "Work Experience I currently work here (vani section 4)"]), J(box.map(r => [r.info.label, r.els.length])));
  check("dates: Work Experience From/To are named for their section and numbered by entry", J(labelsIn("Work Experience", "date")) === J(N(["Work Experience From", "Work Experience To", "Work Experience From (vani section 2)", "Work Experience To (vani section 2)", "Work Experience From (vani section 3)", "Work Experience To (vani section 3)", "Work Experience From (vani section 4)", "Work Experience To (vani section 4)"])), J(labelsIn("Work Experience", "date")));

  // A saved text answer whose key only shares words with a date's label ("education to" is "education actual expected" once "to" and "or" are
  // stopwords) answers no date: the probe entry is deleted again, not kept for a date it cannot fill.
  const wordsOnly = emptyBank();
  wordsOnly.answers["education actual expected"] = { ...answer("education actual expected", "Education"), value: ["Education"] };
  beginFill();
  resetEntries();
  const probe = await runEntries({ ...ops, host, usable: info => matchField(info, wordsOnly, host, Date.now(), null) !== null, budget: newPromptBudget() }, "fill");
  check("entries: a section whose only saved answer is text sharing a date's words keeps no probe entry", count("Education") === 0 && probe.notes.includes("Education: no saved entries"), J(probe) + J(log));
  log.length = 0;

  beginFill();
  resetEntries();
  const r = await runEntries({ ...ops, host, usable: owns, budget: newPromptBudget() }, "fill");
  check("entries: Education is brought to the two entries saved, not four", count("Education") === 2 && r.added === 2 && J(log.filter(l => l.startsWith("add:"))) === J(["add:Education", "add:Education"]), J(r) + J(log));
  check("dates: Education From / To (Actual or Expected) are year-only fields named for their section, numbered by entry", J(labelsIn("Education", "date")) === J(N(["Education From", "Education To (Actual or Expected)", "Education From (vani section 2)", "Education To (Actual or Expected) (vani section 2)"])), J(labelsIn("Education", "date")));
  const edu = scanForm(document).refs.filter(x => section("Education").contains(x.els[0]!));
  check("dates: a year-only date is one split-date field of one year control", edu.filter(x => x.info.kind === "date").every(x => x.widget === "split-date" && x.els.length === 1 && J(x.parts) === J(["year"])), J(edu.map(x => [x.info.label, x.widget])));
  check("fields: Degree and Field of Study in entry 2 are numbered by entry", edu.some(x => x.info.label === "Education Degree (vani section 2)") && edu.some(x => x.info.label === "Education Field of Study (vani section 2)"), J(edu.map(x => x.info.label)));

  check("dates: From and To of an entry are told apart by their form field, not by the part's own id (every part is dateSectionYear-input)", J(edu.filter(x => x.info.kind === "date").map(x => x.info.automationId)) === J(["formField-firstYearAttended", "formField-lastYearAttended", "formField-firstYearAttended@2", "formField-lastYearAttended@2"]), J(edu.filter(x => x.info.kind === "date").map(x => x.info.automationId)));
  check("ids: a name that falls back to an id drops the page's counter, so the field has one name on every visit", J(edu.filter(x => x.info.label.startsWith("Education Field of Study")).map(x => x.info.name)) === J(["education--fieldOfStudy", "education--fieldOfStudy@2"]), J(edu.map(x => x.info.name)));

  const gradYear = scanForm(document).refs.find(x => x.els[0]!.id === "gradYear")!;
  check("dates: a year-looking control with a neighbour in its fieldset is still its own question, not the fieldset's date", gradYear.info.kind === "text" && gradYear.widget === "native" && gradYear.info.label === "Graduation year", J([gradYear.info.kind, gradYear.widget, gradYear.info.label]));

  const lone = scanForm(document).refs.find(x => x.els[0]!.id === "end-year--0")!;
  check("dates: another site's lone year-looking box in a fieldset stays a native text field with its name", lone.info.kind === "text" && lone.widget === "native" && lone.info.name === "endYear", J([lone.info.kind, lone.widget, lone.info.name]));
  const started = scanForm(document).refs.find(x => x.els[0]!.id === "startMonth")!;
  check("dates: another site's month and year keep their own automation id", started.widget === "split-date" && started.info.automationId === "startMonth", J([started.widget, started.info.automationId]));

  // The old grouped capture stored the option labels, not yes/no: such an answer is not carried to a lone box.
  const old = emptyBank();
  old.answers["work experience 1"] = { ...answer("work experience 1", "I currently work here"), value: ["I currently work here"], kind: "checkbox", signatures: ["myworkdayjobs.com|currentlyWorkHere"] };
  await fillAll(scanForm(document).refs, old, host, {});
  check("checkboxes: an old grouped answer (the option label) ticks no box", J(boxes().map(b => b.checked)) === J([false, false, false, false]), J(boxes().map(b => b.checked)));

  const out = await fillAll(scanForm(document).refs, owned, host, {});
  const years = (name: string): string[] => [...section(name).querySelectorAll<HTMLInputElement>("input[role=spinbutton]")].map(i => i.value);
  check("checkboxes: a saved tick for entry 1 ticks entry 1 and no other", J(boxes().map(b => b.checked)) === J([true, false, false, false]), J(boxes().map(b => b.checked)) + J(out.filter(o => /currently/i.test(o.label)).map(o => [o.label, o.filled, o.reason])));
  check("dates: the year-only controls are written with the year of each saved date, by entry", J(years("Education")) === J(["2013", "2017", "2017", "2019"]), J(years("Education")));
  check("dates: To of entry 1 left the page with the tick, and entry 2's keeps its number", J(labelsIn("Work Experience", "date").filter(l => /to/.test(l))) === J(N(["Work Experience To (vani section 2)", "Work Experience To (vani section 3)", "Work Experience To (vani section 4)"])), J(labelsIn("Work Experience", "date")));
  check("dates: Work Experience From of entry 1 is written as its month and year", J(years("Work Experience").slice(0, 2)) === J(["03", "2016"]), J(years("Work Experience")));

  // --- Delete renumbers: the entry after the deleted one becomes entry 1 and reads as the first entry's questions ---
  entriesOf(section("Work Experience"))[0]!.el.querySelector<HTMLElement>("button")!.click();
  await new Promise(res => setTimeout(res, 300));
  const after = scanForm(document).refs.filter(x => x.info.kind === "checkbox").map(x => x.info.label);
  check("delete: after Delete of entry 1 the boxes read as entries 1..3", count("Work Experience") === 3 && J(after) === J(["Work Experience I currently work here", "Work Experience I currently work here (vani section 2)", "Work Experience I currently work here (vani section 3)"]), J(after));
}

async function main(): Promise<void> {
  if (location.search.includes("owner")) return owner();
  check("detection: five Workday sections, the generic one is none", J(findSections(document).map(s => s.name)) === J(["Work Experience", "Education", "Certifications", "Languages", "Websites"]), J(findSections(document).map(s => s.name)));
  check("start: Websites has the person's two entries and Languages one, the others none", count("Websites") === 2 && count("Languages") === 1 && count("Work Experience") === 0 && count("Education") === 0, [count("Websites"), count("Work Experience")].join());

  // --- the entries phase ---
  beginFill();
  resetEntries();
  const budget = newPromptBudget();
  const t0 = Date.now();
  const r = await runEntries({ ...ops, usable, budget }, "fill");
  const took = Date.now() - t0;
  check("entries: three Work Experience entries (entries 1..3 saved), one Education (button 'Add more'), Languages topped up from one to three ('Add Another')", count("Work Experience") === 3 && count("Education") === 1 && count("Languages") === 3, [count("Work Experience"), count("Education")].join());
  check("entries: a section with nothing saved is probed and left as it was", count("Certifications") === 0 && J(log.filter(l => l.includes("Certifications"))) === J(["add:Certifications", "delete:Certifications-1-panel"]), J(log));
  check("entries: the person's Websites entries are untouched, the generic Add another never pressed", count("Websites") === 2 && !log.some(l => l.includes("Websites") || l === "other-add"), J(log));
  check("entries: reported as added 6 and a note for the empty section", r.added === 6 && r.notes.includes("Languages: added 2 entries") && r.notes.includes("Certifications: no saved entries") && r.notes.includes("Work Experience: added 3 entries"), J(r));
  check("entries: the Add button says Add Another, as the page's does", section("Work Experience").querySelector("button[data-automation-id=add-button]")?.textContent === "Add Another");
  check("entries: within its share of the budget, and the time is charged to the shared budget", took < ENTRY_LIMITS.capMs + ENTRY_LIMITS.goneMs && budget.spent >= 300, took + " ms, spent " + budget.spent);

  // --- the fill that follows: every entry is an ordinary field of round 1 ---
  const refs = scanForm(document).refs;
  const out = await fillAll(refs, bank, HOST, {});
  check("fill: the created entries are filled in the same Fill", J(values("Work Experience")) === J(["Test Engineer|Example Corp|", "Test Lead|Sample Labs|", "Test Intern||"]) && J(values("Education")) === J(["Example University|"]) && J(values("Languages")) === J(["Test Language A", "Test Language B", "Test Language C"]), J(values("Work Experience")) + J(values("Education")) + J(out.filter(o => !o.filled).map(o => o.reason)));
  check("fill: the person's Websites entries are not written", J(values("Websites")) === J(["", ""]), J(values("Websites")));

  // --- the step audit never presses Add ---
  const before = log.length;
  const step = await runEntries({ ...ops, usable, budget: newPromptBudget() }, "step");
  check("step audit: presses nothing", step.added === 0 && log.length === before, J(log.slice(before)));

  // --- Undo: fields first, then the entries Fill made, never one the person added ---
  section("Work Experience").querySelector<HTMLElement>("button[data-automation-id=add-button]")!.click(); // the person's own Add
  await new Promise(r => setTimeout(r, 300));
  check("person: their own entry is the fourth", count("Work Experience") === 4);
  const wrote = filledElements();
  const edited = new Set<Element>();
  const u = await undoFill(undefined, ref => { for (const e of ref.els) edited.add(e); });
  const gone = await undoEntries(ops, wrote, edited);
  check("undo: fields restored, the entries Fill made deleted, the person's own entry kept", u.restored >= 6 && gone.deleted === 6 && gone.kept === 0 && gone.stuck === 0 && count("Work Experience") === 1 && count("Education") === 0 && count("Languages") === 1 && count("Websites") === 2, J(u) + J(gone) + [count("Work Experience"), count("Education")].join());
  check("undo: nothing of Fill's is left to undo", entriesCount() === 0);
  check("undo: only Delete buttons were pressed", log.filter(l => l.startsWith("delete:")).every(l => /^delete:(Work-Experience|Education|Certifications|Languages)-\d-panel$/.test(l)), J(log));

  // --- a second Fill counts what is there (the page after Undo has the person's entry; the first Fill's entries are no longer Fill's) ---
  const refill = await runEntries({ ...ops, usable, budget: newPromptBudget() }, "fill");
  const logged = log.length;
  const again = await runEntries({ ...ops, usable, budget: newPromptBudget() }, "fill");
  check("second fill: the first adds what is missing (the person's entry is counted), the next adds and presses nothing twice", refill.added > 0 && count("Work Experience") === 3 && again.added === 0 && !log.slice(logged).some(l => l.startsWith("add:") && !l.includes("Certifications")), J(refill) + J(log.slice(logged)));

  // --- an Add the page ignores leaves nothing behind (timeout) ---
  const stuckAdd = document.createElement("div");
  stuckAdd.innerHTML = '<div role="group" aria-labelledby="Patents-section"><h4 id="Patents-section">Patents</h4><button type="button" data-automation-id="add-button">Add</button></div>';
  document.getElementById("app")!.append(stuckAdd);
  ENTRY_LIMITS.appearMs = 300;
  const lbank = { ...bank, answers: { ...bank.answers, patent: answer("patent", "Test Patent") } };
  const lr = await runEntries({ ...ops, usable: i => matchField(i, lbank, HOST, Date.now(), null) !== null, budget: newPromptBudget() }, "fill");
  check("inert Add: times out, nothing is left behind, the note says to press Fill again", entriesOf(section("Patents")).length === 0 && lr.notes.some(n => n.startsWith("Patents: ") && n.includes("press Fill again")), J(lr));
}

main().catch(e => { check("workday entries page ran to the end", false, String(e && (e as Error).stack || e)); }).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " workday entries checks";
});
