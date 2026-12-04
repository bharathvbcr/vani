// In-browser checks for Workday's repeatable sections, run by opening test/workdayentries.html (a synthetic page that behaves as a
// live My Experience step was observed to; invented values only). Real scan, matching, entries phase, fill and undo: the
// fake-DOM twin is workdayentries.test.ts. Writes PASS/FAIL lines into #results and sets document.title.
import { readRefValue, scanForm } from "../src/extract";
import { ENTRY_LIMITS, type EntryOps, entriesCount, entriesOf, findSections, resetEntries, runEntries, undoEntries } from "../src/entries";
import { beginFill, fillAll, filledElements, newPromptBudget, realClick, undoFill } from "../src/fill";
import { matchField } from "../src/match";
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

async function main(): Promise<void> {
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
