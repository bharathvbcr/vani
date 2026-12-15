// In-browser DOM tests for extract, fill and the capture tracker, run by opening
// test/dom.html. Writes PASS/FAIL lines into #results and sets document.title.
import { MAX_LABEL, OWN_TEXT_SKIP, collectFields, ownText, readRefValue, sameValues, scanForm, writeStatus } from "../src/extract";
import { beginFill, clearMarks, fillAll, fillRef, insertDraft, undoFill } from "../src/fill";
import { evaluateWrites, observeWriteRoots } from "../src/readback";
import { decideSubmit } from "../src/submit";
import { auditForm, noteFileChange, resetUploadedFields } from "../src/formaudit";
import { askableChoice, currentText, draftOffer, draftable, suggest } from "../src/suggest";
import { readJobInfo } from "../src/jobinfo";
import { scrapePageJobs } from "../src/scraper";
import { mergeCapture } from "../src/bank";
import { coverageLine, coverageOf } from "../src/coverage";
import { type TrackerDeps, createTracker as createRealTracker } from "../src/tracker";
import { type Bank, type FieldInfo, emptyBank } from "../src/types";
import { intentOf, motivationEssay } from "../src/intents";
import { assignSections, stripEntryMark } from "../src/sections";
import { BASICS_HOST, basicsFields } from "../src/basics";
import { matchField } from "../src/match";
import { carryMatches, observeRoots, runRounds, waitForQuiet } from "../src/rounds";
import { type SimilarRequest, matchAll, settleBySimilarity } from "../src/similar";
import type { ResumeFetch } from "../src/resume";
import { panel } from "../src/pageui";
import { detectPortal } from "../src/portal";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push(`${ok ? "PASS" : "FAIL"} ${name}${ok || !detail ? "" : ` :: ${detail}`}`);
}
const sleep = (ms: number) => new Promise<void>(r => setTimeout(r, ms));

/**
 * This page can dispatch only script events, which are never trusted. Every tracker here is told to trust them,
 * as if each were the user typing (TrackerDeps.isTrusted); the one test that checks a hostile page uses
 * createRealTracker, whose default is the browser's own isTrusted.
 */
const createTracker = (d: TrackerDeps) => createRealTracker({ isTrusted: () => true, ...d });
/** The user typing in `el`: a script-made input event stands in, which the trusting tracker above accepts. */
const typed = (el: HTMLElement): void => { el.dispatchEvent(new Event("input", { bubbles: true, composed: true })); };

/** Listen before the frame is inserted. A srcdoc load can finish inside append, and a listener added afterwards never runs. */
function frameLoaded(frame: HTMLIFrameElement): Promise<void> {
  return new Promise(resolve => {
    const timer = setTimeout(resolve, 3000);
    frame.addEventListener("load", () => { clearTimeout(timer); resolve(); }, { once: true });
  });
}

/** A frame whose document never arrived. Callers record one failure and return, rather than throwing on null. */
function loadedDocument(frame: HTMLIFrameElement): Document | null {
  const doc = frame.contentDocument;
  return doc?.defaultView ? doc : null;
}

const gh = document.getElementById("gh") as HTMLFormElement;
const lv = document.getElementById("lv") as HTMLFormElement;
let submits = 0;
for (const f of [gh, lv]) f.addEventListener("submit", e => { submits++; e.preventDefault(); });
// Anything that submits anywhere, or presses a submit button, is a failure of the "never submits" rule.
let anySubmit = 0, submitClicks = 0;
document.addEventListener("submit", e => { anySubmit++; e.preventDefault(); }, true);
document.addEventListener("click", e => { if ((e.target as Element).closest?.("button[type=submit], input[type=submit]")) submitClicks++; }, true);

const q = <T extends Element>(root: ParentNode, sel: string) => root.querySelector(sel) as T;
const labels = (root: ParentNode) => scanForm(root).refs.map(r => r.info.label);
const NOW = () => new Date();
const learn = (root: ParentNode, host = "x.example"): Bank => mergeCapture(emptyBank(), scanForm(root).refs.map(r => r.info), host, NOW()).bank;

async function core(): Promise<void> {
  // 1. Extraction on the first form.
  const a = collectFields(gh);
  const byLabel = new Map(a.map(r => [r.info.label, r.info]));
  check("first form: field count", a.length === 14, `got ${a.length}: ${a.map(r => r.info.label).join(" | ")}`);
  check("label via <label for>", byLabel.get("First Name *")?.autocomplete === "given-name");
  check("label via question container", byLabel.has("LinkedIn Profile"));
  const spons = byLabel.get("Will you now or in the future require sponsorship?");
  check("radio group via legend", spons?.kind === "radio" && spons.options.join("|") === "Yes|No", JSON.stringify(spons));
  check("single checkbox label", byLabel.get("I agree to the privacy notice")?.kind === "checkbox");
  check("select options", byLabel.get("Are you legally authorized to work in the United States?")?.options.length === 3);

  // 2. The user fills the first application by hand.
  const set = (sel: string, v: string) => { const el = q<HTMLInputElement>(gh, sel); el.value = v; };
  set("#first_name", "Sam"); set("#last_name", "Rivera"); set("#email", "sam@example.invalid"); set("#phone", "555-0100");
  set("input[name='job_application[answers_attributes][0][text_value]']", "https://linkedin.example/in/sam");
  q<HTMLInputElement>(gh, "input[name=q_spons][value='0']").checked = true;
  q<HTMLSelectElement>(gh, "#auth").value = "y";
  set("#yrs", "6");
  set("#why", "Because ".repeat(50));
  set("#pw", "hunter2"); set("#ssn", "000-00-0000");
  q<HTMLInputElement>(gh, "input[name=privacy]").checked = true;
  q<HTMLSelectElement>(gh, "#gender").selectedIndex = 3;

  // 3. Capture on submit.
  const cap = mergeCapture(emptyBank(), collectFields(gh).map(r => r.info), "boards.greenhouse.io", new Date());
  const json = JSON.stringify(cap.bank);
  check("capture stores answers", cap.added >= 8, `added ${cap.added}`);
  check("password and SSN never stored", !json.includes("hunter2") && !json.includes("000-00-0000") && cap.skippedSecret === 2, `skippedSecret ${cap.skippedSecret}`);
  check("self-ID not stored by default", cap.skippedSelfId === 1 && !json.includes("Decline"));
  check("file input never read", !json.includes("resume"));

  // 4. Second application, different site and wording: fill.
  let reactEvents = 0;
  q<HTMLInputElement>(lv, "#react-like").addEventListener("input", () => reactEvents++);
  const outcomes = await fillAll(collectFields(lv), cap.bank, "jobs.lever.co");
  const val = (sel: string) => q<HTMLInputElement>(lv, sel).value;
  check("first name via autocomplete", val("input[name=firstName]") === "Sam", val("input[name=firstName]"));
  check("email via autocomplete", val("input[name=email]") === "sam@example.invalid");
  check("phone via reworded label", val("input[name=phone]") === "555-0100", JSON.stringify(outcomes.find(o => o.label === "Mobile phone")));
  check("LinkedIn URL vs LinkedIn Profile", val("#react-like") === "https://linkedin.example/in/sam");
  check("input events fire (React-style listeners)", reactEvents >= 1, `events ${reactEvents}`);
  check("radio: 'No' mapped to 'No, I will not'", q<HTMLInputElement>(lv, "input[value=b]").checked && !q<HTMLInputElement>(lv, "input[value=a]").checked);
  check("select: US vs United States", q<HTMLSelectElement>(lv, "select[name='cards[auth]']").value === "1");
  check("checkbox agreed", q<HTMLInputElement>(lv, "#pp").checked);
  check("job-specific essay not guessed", val("textarea[name=comments]") === "");
  check("SSN left empty", val("input[name=ssn2]") === "");
  check("self-ID left empty", q<HTMLSelectElement>(lv, "select[name='eeo[gender]']").value === "");
  check("fuzzy fills marked for review", val("input[name='cards[yrs]']") === "6" && q(lv, "input[name='cards[yrs]']").getAttribute("data-vani-fill") === "review",
    JSON.stringify(outcomes.find(o => o.label.startsWith("How many years"))));
  const reworded = outcomes.find(o => o.label.startsWith("Do you require visa sponsorship"));
  // Sponsorship is a legal question (legal.ts): since #232 (19660c61, "legal review gates") a saved plain "No" mapped onto a
  // reworded option ("No, I will not") fills but is held for review, as choicemap.test.ts pins for mapChoiceFor and matchField.
  check("a reworded sponsorship question fills from the other wording by intent, held for review as a legal question", reworded?.filled === true && reworded.via === "intent" && reworded.review === true, JSON.stringify(reworded));
  check("confident fills marked ok", document.querySelectorAll("[data-vani-fill=ok]").length >= 2);
  check("never submitted", submits === 0, `submits ${submits}`);

  // 5. Typed values are not overwritten.
  q<HTMLInputElement>(lv, "input[name=firstName]").value = "Alex";
  await fillAll(collectFields(lv), cap.bank, "jobs.lever.co");
  check("typed value kept", val("input[name=firstName]") === "Alex");
  await fillAll(collectFields(lv), cap.bank, "jobs.lever.co", { overwrite: true });
  check("overwrite when asked", val("input[name=firstName]") === "Sam");
  clearMarks();
  check("clearMarks removes the outlines", document.querySelectorAll("[data-vani-fill]").length === 0);
}

async function ariaWidgets(): Promise<void> {
  const src = scanForm(q(document, "#aria-src")).refs;
  const by = (l: string) => src.find(r => r.info.label === l);
  const country = by("Country of residence");
  check("combobox: found as a select with its shown value", country?.widget === "combobox" && country.info.kind === "select" && country.info.value.join() === "United States of America", JSON.stringify(country?.info));
  const reloc = by("Are you willing to relocate?");
  check("aria radiogroup: options and checked value", reloc?.widget === "aria-radio" && reloc.info.options.join("|") === "Yes|No" && reloc.info.value.join() === "No", JSON.stringify(reloc?.info));
  const sw = by("Email me about similar roles");
  check("aria switch: boolean with aria-label", sw?.info.kind === "checkbox" && sw.info.value.join() === "yes", JSON.stringify(sw?.info));
  const ce = by("Notice period");
  check("contenteditable: text via aria-labelledby", ce?.widget === "contenteditable" && ce.info.value.join() === "Two weeks", JSON.stringify(ce?.info));
  const skills = by("Skills");
  check("multi-select combobox: every chip is read and the field is marked multi, not manual", skills?.widget === "combobox" && !skills.manual && skills.info.multi === true && skills.info.value.join() === "Go,Rust", JSON.stringify(skills?.info));
  check("combobox inner input is not a second field", src.length === 5, `got ${src.length}: ${src.map(r => r.info.label).join(" | ")}`);

  const bank = learn(q(document, "#aria-src"));
  const dstRoot = q<HTMLElement>(document, "#aria-dst");
  const dst = scanForm(dstRoot).refs;
  const cov = coverageOf(dst, bank, "x.example");
  check("coverage: buckets on the ARIA form", cov.found === 6 && cov.fillable === 5 && cov.unknown === 1 && cov.manual === 0 && cov.skipped === 0 && cov.unknownLabels.join() === "Hear about us", JSON.stringify(cov));
  const out = await fillAll(dst, bank, "x.example");
  const shown = (sel: string) => q(document, sel).parentElement!.querySelector(".select__single-value")!.textContent;
  check("combobox filled by choosing the mapped option", shown("#rs2") === "United States", String(shown("#rs2")));
  check("combobox popup closed again", q<HTMLElement>(document, "#rs2-list").hidden === true);
  const radios = Array.from(dstRoot.querySelectorAll("[role=radio]"));
  check("aria radio: 'No' chosen from the other wording's intent, confident", radios[1]!.getAttribute("aria-checked") === "true" && radios[0]!.getAttribute("aria-checked") === "false" && out.find(o => o.label.startsWith("Are you willing"))?.review === false);
  check("aria switch turned on", q(dstRoot, "[role=switch]").getAttribute("aria-checked") === "true");
  check("contenteditable filled", q<HTMLElement>(document, "#ce2").textContent === "Two weeks", String(q<HTMLElement>(document, "#ce2").textContent));
  const chips = () => Array.from(dstRoot.querySelectorAll(".select__multi-value__label")).map(n => n.textContent).join();
  const sk = out.find(o => o.label === "Skills");
  check("multi-select combobox: each saved value chosen through its option, widget shows both", sk?.filled === true && sk.review === false && chips() === "Go,Rust", `${JSON.stringify(sk)} chips ${chips()}`);
  check("multi-select combobox: menu closed again", q<HTMLElement>(document, "#rs4-list").hidden === true);
  check("unknown question left alone", out.find(o => o.label === "Hear about us")?.reason === "no_match" && shown("#rs3") === "LinkedIn");
  const again = await fillAll(scanForm(dstRoot).refs, bank, "x.example");
  check("widgets already answered are left alone", again.filter(o => o.reason === "has_value").length === 5 && shown("#rs2") === "United States" && chips() === "Go,Rust", JSON.stringify(again.map(o => o.reason)));
  check("filling ARIA widgets never submits", anySubmit === 0 && submitClicks === 0, `submit ${anySubmit} clicks ${submitClicks}`);
}

async function workday(): Promise<void> {
  const srcRoot = q<HTMLElement>(document, "#wd-src");
  const src = scanForm(srcRoot).refs;
  const l = src.map(r => `${r.info.label}=${r.info.value.join()}`).join(" | ");
  check("button dropdown read as a combobox", src[0]?.widget === "combobox" && src[0].info.value.join() === "United States of America", l);
  check("split date (inputs) is one field with an ISO value", src[1]?.widget === "split-date" && src[1].info.label === "Start date" && src[1].info.value.join() === "2023-05-01", l);
  check("split date (select + year) is one field", src[2]?.widget === "split-date" && src[2].info.label === "End date" && src[2].info.value.join() === "2024-02", l);
  check("split phone is one field", src[3]?.widget === "split-phone" && src[3].info.value.join() === "+1 555 0100", l);
  check("five controls became four fields", src.length === 4, l);

  const bank = learn(srcRoot);
  const dstRoot = q<HTMLElement>(document, "#wd-dst");
  const dst = scanForm(dstRoot).refs;
  let fileEvents = 0;
  const file = q<HTMLInputElement>(document, "#wd-file");
  for (const t of ["input", "change", "click", "focus"]) file.addEventListener(t, () => fileEvents++);
  const out = await fillAll(dst, bank, "x.example");
  const v = (sel: string) => q<HTMLInputElement>(dstRoot, sel).value;
  check("button dropdown filled by clicking the popup option", q<HTMLElement>(document, "#wd-c2").textContent === "United States of America", String(q<HTMLElement>(document, "#wd-c2").textContent));
  check("popup removed afterwards", document.getElementById("wd-c2-pop") === null);
  check("split date written to month/day/year", v("[data-automation-id=dateSectionMonth-input]") === "05" && v("[data-automation-id=dateSectionDay-input]") === "01" && v("[data-automation-id=dateSectionYear-input]") === "2023");
  const endSel = dstRoot.querySelectorAll<HTMLSelectElement>("select")[0]!;
  check("split date with a month select", endSel.value === "2" && dstRoot.querySelectorAll<HTMLInputElement>("input[placeholder=YYYY]")[0]!.value === "2024");
  check("split phone writes code and number", v("#wd-pc2") === "us" && v("#wd-pn2") === "555 0100", `${v("#wd-pc2")} ${v("#wd-pn2")}`);
  check("file input untouched: no events, no value, reported untouchable", fileEvents === 0 && file.value === "" && out.some(o => o.reason === "untouchable"), `events ${fileEvents}`);
  check("Save and Continue is never clicked by fill", anySubmit === 0 && submitClicks === 0);

  // A date with no day leaves the day alone and says to check it.
  const partial = mergeCapture(emptyBank(), [{ ...src[1]!.info, value: ["2022-09"] }], "x.example", NOW()).bank;
  const d2 = scanForm(dstRoot).refs;
  await fillAll(d2, partial, "x.example", { overwrite: true });
  check("partial date fills month and year, flagged for review", v("[data-automation-id=dateSectionMonth-input]") === "09" && v("[data-automation-id=dateSectionYear-input]") === "2022" && document.querySelector("[data-vani-fill=review]") !== null);
}

/** The panel's Fill and Undo run for a person's click only; a click the page scripts (all this page can make) does nothing, and Save still works. */
function panelTrust(): void {
  const calls: string[] = [];
  const mk = (isTrusted?: (ev: Event) => boolean) => panel(document, {
    name: "Vani", onFill: () => calls.push("fill"), onSave: () => calls.push("save"), onClear: () => calls.push("clear"), onSuggest: () => calls.push("suggest"),
    onReview: () => calls.push("review"), onUndo: () => calls.push("undo"), onClose: () => calls.push("close"), ...(isTrusted ? { isTrusted } : {}),
  });
  const press = (el: HTMLElement, label: string): void => {
    const b = Array.from(el.querySelectorAll("button")).find(x => x.textContent?.startsWith(label));
    b?.click();
    if (!b) calls.push(`no ${label} button`);
  };
  const scripted = mk();
  for (const l of ["Fill", "Undo", "Save", "Clear"]) press(scripted.el, l);
  check("panel trust: a scripted click on Fill and Undo does nothing, and Save and Clear still work", calls.join() === "save,clear", calls.join());
  calls.length = 0;
  const person = mk(() => true);
  for (const l of ["Fill", "Undo"]) press(person.el, l);
  check("panel trust: a click the check accepts runs Fill and Undo", calls.join() === "fill,undo", calls.join());
  // The folded pill's own Fill: the same person-only click, so a minimised panel fills without being expanded.
  calls.length = 0;
  for (const [p, who] of [[scripted, "scripted"], [person, "person"]] as const) {
    p.setMinimized(true);
    p.quickFill.click();
    p.setMinimized(false);
    calls.push(`${who}:${p.quickFill.classList.contains("quick-fill")}`);
  }
  check("panel pill: its Fill runs Fill for a person's click only", calls.join() === "scripted:true,fill,person:true", calls.join());
  person.setBusy(true);
  check("panel pill: busy disables the pill's Fill too", person.quickFill.hasAttribute("disabled"));
}

/** A label derived from an id that carries a run of 16+ hex digits is no label: it is never matched, saved as a key or sent to the meaning check. */
function hexIdLabels(): void {
  const root = q<HTMLElement>(document, "#hx");
  const refs = scanForm(root).refs;
  const by = (id: string) => refs.find(r => r.els[0]!.id === id || r.els.some(e => e.id === id));
  const lab = (id: string): string | undefined => by(id)?.info.label;
  const is = (name: string, id: string, want: string): void => check(`hex id labels: ${name}`, lab(id) === want, `${id}: ${JSON.stringify(lab(id))}`);
  const month = "primaryQuestionnaire--5be4429e4fb210015d5c0a29346c0001--dateSectionMonth-input";
  const date = by(month);
  check("hex id labels: the split date is still one field", date?.widget === "split-date" && date.els.length === 3, `${date?.widget} ${date?.els.length}`);
  is("a split date with no label of its own is just Date", month, "Date");
  is("a dropdown whose only label is a hex name has none", "hx-dd", "");
  is("a text box whose id carries a hex run has none", "hx-5be4429e4fb210015d5c0a29346c0003", "");
  is("a real aria-label that happens to hold hex digits is kept", "hx-real", "Order 5be4429e4fb210015d5c0a29346c0004 reference");
  is("a short hex-looking name is kept (8 digits)", "hx-short", "ab12cd34");
  is("15 hex digits are kept", "hx-edge15", "0123456789abcde");
  is("16 hex digits are not", "hx-edge16", "");
  is("upper-case hex is the same", "hx-upper", "");
  is("a placeholder is a real label and wins over a hex name", "hx-labelled", "Nickname");
  check("hex id labels: no scanned label holds a 16-digit hex run unless the page wrote it", refs.every(r => r.info.label === "Order 5be4429e4fb210015d5c0a29346c0004 reference" || !/[0-9a-f]{16,}/i.test(r.info.label)), refs.map(r => r.info.label).join(" | "));
}

/** A split date is labelled by its fieldset's legend; a Workday section path ("name-N--field") is never a label. */
function splitDateLegends(): void {
  const root = q<HTMLElement>(document, "#sd");
  const refs = scanForm(root).refs;
  const infos = refs.map(r => r.info);
  const dates = refs.filter(r => r.widget === "split-date");
  check("split date legends: four split dates", dates.length === 4, `${dates.length}`);
  assignSections(infos);
  const labels = dates.map(r => r.info.label);
  check("split date legends: the legend is the label, never the id path, and repeats are numbered", labels.slice(0, 3).join("|") === "From|To|From (vani section 2)", labels.join("|"));
  check("split date legends: no legend and no label is just Date", labels[3] === "Date", labels.join("|"));
  check("split date legends: no label is the id path", refs.every(r => !/workExperience|ex 118|dateSection|nolegend/i.test(r.info.label)), refs.map(r => r.info.label).join("|"));
  const lab = (id: string) => refs.find(r => r.els[0]!.id === id)?.info.label;
  check("section path ids: a path with an instance number is no label", lab("sd-path-text") === "", JSON.stringify(lab("sd-path-text")));
  check("section path ids: a name with no instance segment is still read as words", lab("sd-path-end") === "address line 2", JSON.stringify(lab("sd-path-end")));
}

/** A split date whose group announces its value ("current value is MM/YYYY", test/dom.html #sda) is labelled by its question; with none, by its form field's end. */
function splitDateAnnouncements(): void {
  const refs = scanForm(q<HTMLElement>(document, "#sda")).refs;
  const labels = refs.map(r => r.info.label);
  // The later From/To pair is a repeated entry, so it carries the section mark (sections.ts), as in a real browser.
  check("announced split dates: the legend, empty or filled, and the form field's end with no legend", labels.join("|") === "From|To|From (vani section 2)|To (vani section 2)|What is the current value of your equity?", labels.join("|"));
  check("announced split dates: no label carries the announcement or a digit of the value", labels.every(l => !/current value is|\d/.test(stripEntryMark(l))), labels.join("|"));
}

/**
 * Workday-shaped dates in a real browser. #sdr-tpl and #sdk-tpl are the markup read from a saved live page, 2026-12-05 (#sdk-tpl's
 * keydown behaviour INFERRED); #sdh, #sdh-off and #sdy-tpl are INFERRED shapes, not read live; #sdg is a generic form.
 * What this can show: real CSS layout (opacity, a 0 px box off screen, display:none) against the strict scan, and Fill, Undo and
 * the tracker driving a widget that acts on keydown only, through the browser's own focus, blur and event dispatch. What it cannot
 * show: every event a script makes here is untrusted, so the tracker is told to trust them (createTracker above), and whether
 * Workday's real widget acts on a script's untrusted keydown at all is not known; nor are trusted focus events from Fill's
 * focus()/blur() told apart from the person's here.
 */
async function workdayDateWidgets(): Promise<void> {
  const dates = (root: string): string[] => scanForm(q<HTMLElement>(document, root), { strict: true }).refs.filter(r => r.widget === "split-date").map(r => r.info.label);
  check("workday dates (H1, real CSS): a transparent part over its box and a 0 px part off screen are found by the strict scan", dates("#sdh").join("|") === "From|To", dates("#sdh").join("|"));
  check("workday dates (H1, real CSS): the same date in a wrapper that is not displayed is not", dates("#sdh-off").length === 0, dates("#sdh-off").join("|"));
  // Capture never learns a date Fill's own scan cannot find: the two scans agree on every Workday date here.
  const fillDates = (root: string): string[] => scanForm(q<HTMLElement>(document, root)).refs.filter(r => r.widget === "split-date").map(r => r.info.label);
  check("workday dates (H1, real CSS): Fill's scan finds the transparent and the 0 px date too", fillDates("#sdh").join("|") === "From|To", fillDates("#sdh").join("|"));
  check("workday dates (H1, real CSS): parts that are visibility:hidden in a visible wrapper are found by neither scan", dates("#sdv").length === 0 && fillDates("#sdv").length === 0, `strict:${dates("#sdv").join("|")} fill:${fillDates("#sdv").join("|")}`);
  const all = scanForm(q<HTMLElement>(document, "#sdh"), { strict: true }).refs.map(r => r.info.label);
  check("workday dates (H1, real CSS): inputs that are not date parts, with the same styles, are not found (the control)", all.join("|") === "From|To", all.join("|"));
  const g = scanForm(q<HTMLElement>(document, "#sdg")).refs.map(r => `${r.widget}:${r.info.label}:${(r.parts ?? []).join("/")}`);
  check("generic split date labelled MM / DD / YYYY is one date under its legend", g.join("|") === "split-date:Graduation date:month/day/year", g.join("|"));

  // The markup read from a saved live page, 2026-12-05 (#sdr-tpl; values and counters synthetic): the aria-hidden announcement is the
  // wrapper's only name, the month holds "6" under a box showing "06". Stamped in, checked, removed.
  {
    const holder = document.createElement("div");
    holder.append(q<HTMLTemplateElement>(document, "#sdr-tpl").content.cloneNode(true));
    document.body.append(holder);
    const WANT = "Work Experience From|Work Experience To|Education From|Education To (Actual or Expected)";
    const read = (): string[] => scanForm(holder, { strict: true }).refs.filter(r => r.widget === "split-date").map(r => `${r.info.label}=${readRefValue(r).join(",")}`);
    // In a real browser, too, the aria-hidden announcement's own text is there to be read through aria-labelledby: aria-hidden on the
    // element itself hides nothing from ownText, so the label must come from the legend, not from leaving the announcement out.
    const ann = holder.querySelector<HTMLElement>("[id=hiddenDateValueId-workExperience-64--startDate]");
    check("workday dates (saved live markup): the aria-hidden announcement still has its own text", ann !== null && ownText(ann) === "current value is 6/2020", ann ? ownText(ann) : "missing");
    const before = read();
    check("workday dates (saved live markup): labels are the questions, never the announcement; the unpadded month reads as an ISO month",
      before.join("|") === "Work Experience From=2020-06|Work Experience To=|Education From=2014|Education To (Actual or Expected)=", before.join("|"));
    const keys = Object.keys(learn(holder, "x.myworkdayjobs.com").answers).sort();
    check("workday dates (saved live markup): one capture key per filled question (empty dates are not stored)", keys.join("|") === "education from|work experience from", keys.join("|"));
    // Filled or empty, the labels stay the same (the announcement changes with the value).
    for (const ann of Array.from(holder.querySelectorAll("[id^=hiddenDateValueId-]"))) ann.textContent = ann.textContent === "current value is 6/2020" ? "current value is MM/YYYY" : "current value is 12/2020";
    const after = scanForm(holder, { strict: true }).refs.filter(r => r.widget === "split-date").map(r => r.info.label);
    check("workday dates (saved live markup): the labels do not change with the announcement's wording", after.join("|") === WANT, after.join("|"));
    holder.remove();
  }

  // Year-only Education dates with no fieldset (INFERRED shape, not read live): stamped in, checked, removed.
  {
    const stamp = (): HTMLElement => {
      const holder = document.createElement("div");
      holder.append(q<HTMLTemplateElement>(document, "#sdy-tpl").content.cloneNode(true));
      document.body.append(holder);
      // The widget: a digit or Backspace on keydown updates the input from script and its display box; nothing else does.
      for (const input of Array.from(holder.querySelectorAll<HTMLInputElement>("[data-automation-id=dateSectionYear-input]"))) {
        const display = input.parentElement?.querySelector<HTMLElement>("[data-automation-id=dateSectionYear-display]") ?? null;
        input.addEventListener("keydown", e => {
          if (e.key === "Backspace") input.value = input.value.slice(0, -1);
          else if (/^\d$/.test(e.key)) input.value = (input.value + e.key).slice(-4);
          else return;
          e.preventDefault();
          if (display) display.textContent = input.value || "YYYY";
        });
      }
      return holder;
    };
    const years = (root: HTMLElement): string => Array.from(root.querySelectorAll("[data-automation-id=dateSectionYear-display]")).map(d => d.textContent ?? "").join("|");
    const a = stamp();
    const refs = scanForm(a, { strict: true }).refs;
    const rows = refs.map(r => `${r.widget}:${r.info.kind}:${r.info.label}`).join("|");
    check("workday year-only dates with no fieldset: each lone year is a date named From/To in its Education entry",
      rows === "split-date:date:Education From|split-date:date:Education To|split-date:date:Education From (vani section 2)|split-date:date:Education To (vani section 2)", rows);
    const old = emptyBank();
    for (const [i, key] of ["year", "year vani section 2", "year vani section 3", "year vani section 4"].entries()) {
      old.answers[key] = { key, labels: [], kind: "text", value: [String(2010 + i)], sensitivity: "standard", signatures: [`myworkdayjobs.com|dateSectionYear-input[@${i + 1}]`], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
    }
    beginFill();
    const oldOut = await fillAll(refs, old, "x.myworkdayjobs.com");
    check("workday year-only dates with no fieldset: the old bare 'year' text answers fill nothing", oldOut.every(o => !o.filled) && years(a) === "YYYY|YYYY|YYYY|YYYY", `${JSON.stringify(oldOut)} ${years(a)}`);
    const learned = mergeCapture(emptyBank(), refs.map((r, i) => ({ ...r.info, value: [["2012", "2016", "2017", "2019"][i] ?? ""] })), "x.myworkdayjobs.com", NOW()).bank;
    a.remove();
    const b = stamp();
    beginFill();
    const out = await fillAll(scanForm(b, { strict: true }).refs, learned, "y.myworkdayjobs.com");
    check("workday year-only dates with no fieldset: learned years fill back, each in its own entry and direction", out.every(o => o.filled) && years(b) === "2012|2016|2017|2019", `${JSON.stringify(out)} ${years(b)}`);
    b.remove();
  }

  const tpl = q<HTMLTemplateElement>(document, "#sdk-tpl");
  const frameWith = async (): Promise<Document | null> => {
    const frame = document.createElement("iframe");
    frame.style.cssText = "width:480px;height:160px";
    const loaded = frameLoaded(frame);
    frame.srcdoc = `<!doctype html><body>${tpl.innerHTML}</body>`;
    document.body.append(frame);
    await loaded;
    const doc = loadedDocument(frame);
    if (!doc) { check("workday keydown widget: frame loaded", false); return null; }
    // The widget (INFERRED behaviour): a digit or Backspace on keydown updates the input from script and its display box; nothing
    // else does. As on the saved live page, the month input holds its value unpadded ("5") and its box shows it padded ("05").
    for (const input of Array.from(doc.querySelectorAll<HTMLInputElement>("[data-automation-id$=-input]"))) {
      const part = /^dateSection(Month|Year)-input$/.exec(input.getAttribute("data-automation-id") ?? "")?.[1] ?? "";
      const display = input.parentElement?.querySelector<HTMLElement>(`[data-automation-id=dateSection${part}-display]`) ?? null;
      const max = part === "Year" ? 4 : 2;
      let typed = "";
      input.addEventListener("keydown", e => {
        if (e.key === "Backspace") typed = typed.slice(0, -1);
        else if (/^\d$/.test(e.key)) typed = (typed + e.key).slice(-max);
        else return;
        e.preventDefault();
        input.value = part === "Month" && typed !== "" ? String(Number(typed)) : typed;
        if (display) display.textContent = typed === "" ? (part === "Year" ? "YYYY" : "MM") : part === "Month" ? input.value.padStart(2, "0") : input.value;
      });
    }
    return doc;
  };
  const shown = (doc: Document): string => ["Month", "Year"].map(p => doc.querySelector(`[data-automation-id=dateSection${p}-display]`)?.textContent ?? "").join("/");
  const inputs = (doc: Document): string => ["Month", "Year"].map(p => doc.querySelector<HTMLInputElement>(`[data-automation-id=dateSection${p}-input]`)?.value ?? "").join("/");

  // Fill writes by keys (the setter alone changes nothing shown), Undo clears the boxes.
  const fd = await frameWith();
  if (fd) {
    const ref = scanForm(fd).refs.find(r => r.widget === "split-date");
    if (!ref) check("workday keydown widget: the date is scanned", false);
    else {
      const bank = bankOf({ ...ref.info, value: ["2019-05"] });
      beginFill();
      const out = await fillAll(scanForm(fd).refs, bank, "x.example");
      const o = out.find(x => x.label === ref.info.label);
      check("workday keydown widget: Fill writes by keystrokes and the boxes show the date", o?.filled === true && shown(fd) === "05/2019" && inputs(fd) === "5/2019", `${JSON.stringify(o)} ${shown(fd)} ${inputs(fd)}`);
      const rep = await undoFill();
      check("workday keydown widget: Undo clears the boxes and says restored", rep.restored === 1 && rep.manual === 0 && shown(fd) === "MM/YYYY" && inputs(fd) === "/", `${JSON.stringify(rep)} ${shown(fd)} ${inputs(fd)}`);
    }
  }

  // The tracker holds a date typed into the widget (keydown sets it, keyup is read), and a route-change flush sends it.
  const td = await frameWith();
  if (td) {
    const sent: string[] = [];
    const t = createTracker({
      doc: td, host: "x.example", commitMs: 20,
      getBank: async () => emptyBank(),
      send: async fields => { for (const f of fields) sent.push(`${f.label}|${f.value.join()}`); return mergeCapture(emptyBank(), fields, "x.example", NOW()); },
    });
    const w = td.defaultView!;
    for (const [p, digits] of [["Month", "05"], ["Year", "2019"]] as const) {
      const input = td.querySelector<HTMLInputElement>(`[data-automation-id=dateSection${p}-input]`)!;
      const box = td.querySelector<HTMLElement>(`[data-automation-id=dateSection${p}-display]`)!;
      box.dispatchEvent(new w.PointerEvent("pointerdown", { bubbles: true }));
      box.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
      input.focus();
      for (const ch of digits) {
        input.dispatchEvent(new w.KeyboardEvent("keydown", { key: ch, bubbles: true, cancelable: true }));
        input.dispatchEvent(new w.KeyboardEvent("keyup", { key: ch, bubbles: true }));
      }
      input.blur();
    }
    await sleep(60);
    await t.flush("route");
    t.dispose();
    check("workday keydown widget: a date typed by keydown only is held and sent at a route change", sent.includes("From|2019-05"), sent.join(" ; "));
  }
}

async function workdayLabels(): Promise<void> {
  // Shape inferred from labels in fill reports (Safari, 2026-12-03), not a captured Workday page: a
  // button[aria-haspopup=listbox] whose aria-label is "<question> <displayed value> [Required]".
  const root = q<HTMLElement>(document, "#wl");
  const scan = () => new Map(scanForm(root).refs.map(r => [r.els[0]!.id, r] as const));
  const L = scan();
  const lab = (id: string): string | undefined => L.get(id)?.info.label;
  const is = (name: string, id: string, want: string): void => check(`workday labels: ${name}`, lab(id) === want, `${id}: ${JSON.stringify(lab(id))}`);
  is("the displayed value and Required are dropped (placeholder)", "wl-pt", "Phone Device Type");
  is("the displayed value and Required are dropped (a degree)", "wl-deg", "Degree");
  is("a trailing value without Required is dropped", "wl-state", "State");
  is("a value that only ends in the same letters is not stripped (word boundary)", "wl-gender", "Gender Female");
  is("a value in the middle of the label is not stripped", "wl-mid", "Mobile Phone Mobile Number");
  is("a label that is only the value falls through to <label for>", "wl-whole-for", "Preferred Shift");
  is("a <label for> that is a placeholder is never the label either", "wl-whole-ph", "wl whole ph");
  is("a label that is only the value falls through to the container's question", "wl-whole-box", "Work Schedule");
  is("a label that is only the value, with nothing else, falls through to the name and is never a placeholder", "wl-whole-name", "screening q1");
  is("an icon-only button (no own text) keeps its aria-label as it is", "wl-icon", "Country Required");
  is("a real label ending in Required keeps it when the button shows other text", "wl-real", "Visa Status Required");
  is("aria-labelledby that includes the button itself drops its value", "wl-lbself", "Employment Type");
  is("aria-labelledby that is only the button itself goes on to the stripped aria-label", "wl-lbonly", "Citizenship");
  is("role=checkbox: its own text is the label, unchanged", "wl-cb", "I agree to the terms");
  is("role=checkbox: an aria-label ending in its own text is unchanged", "wl-cb2", "Subscribe Subscribe");
  is("a div combobox is unchanged", "wl-dc", "Country United States");
  is("an input combobox (react-select) is unchanged", "wl-rs", "Hear About Us Referral");
  check("workday labels: no scanned field is labelled with a placeholder", [...L.values()].every(r => !/^(select one|select)\b/i.test(r.info.label)), [...L.values()].map(r => r.info.label).join(" | "));

  // The label is the same before and after a value is chosen, so the capture key and sameField stay put.
  const keysOf = (): string[] => Object.keys(learn(root).answers).sort();
  const pt = q<HTMLElement>(root, "#wl-pt"), deg = q<HTMLElement>(root, "#wl-deg");
  const prev = scanForm(root).refs;
  const carried = new Map(prev.map(r => [r, 1] as const));
  pt.textContent = "Mobile"; pt.setAttribute("aria-label", "Phone Device Type Mobile Required");
  deg.textContent = "M.S."; deg.setAttribute("aria-label", "Degree M.S. Required");
  const after = scan();
  check("workday labels: after choosing, the label did not change", after.get("wl-pt")?.info.label === "Phone Device Type" && after.get("wl-deg")?.info.label === "Degree");
  const kept = carryMatches([...after.values()], { refs: prev, matches: carried });
  check("workday labels: sameField still carries a match over once a value is chosen", kept.size === prev.length, `${kept.size}/${prev.length}`);
  const keys = keysOf();
  check("workday labels: the capture keys are the question, one per question", keys.includes("phone device type") && keys.includes("degree") && !keys.some(k => ["phone device type mobile required", "degree m s required", "degree b a required"].includes(k)), keys.join(" | "));
  deg.textContent = "B.A."; deg.setAttribute("aria-label", "Degree B.A. Required");
  check("workday labels: the same question under another value is the same capture key", keysOf().join() === keys.join(), keysOf().join(" | "));
  pt.textContent = "Select One"; pt.setAttribute("aria-label", "Phone Device Type Select One Required");

  // Page chrome and a multi-select's selected-items list are not questions.
  const all = [...L.values()].map(r => r.info.label);
  check("workday chrome: the language selector (utilityMenuButton) is not scanned, on the wrapper or on the select itself", !L.has("wl-lang") && !L.has("wl-lang2") && !all.some(l => l.startsWith("languageSelectorButton")), all.join(" | "));
  check("workday chrome: only the nearest automation id counts, so a field inside another widget is still scanned", L.get("wl-nearest")?.info.label === "Nearest field", String(lab("wl-nearest")));
  check("workday chrome: the selected-items list is not a field", !L.has("wl-sel") && !all.includes("items selected"), all.join(" | "));
  check("workday chrome: a real listbox with options is still scanned", L.get("wl-skills")?.info.label === "Skills" && L.get("wl-skills")?.info.options.join() === "Go,Rust", JSON.stringify(L.get("wl-skills")?.info));
}

async function shadowAndFrames(): Promise<void> {
  const sh = scanForm(q(document, "#sh-src"));
  check("open shadow root: field found", sh.refs.length === 1 && sh.refs[0]!.info.label === "Preferred pronunciation" && sh.refs[0]!.info.value.join() === "SAM", JSON.stringify(sh.refs.map(r => r.info)));
  check("open shadow root: walked as a root", sh.roots.length >= 2);
  const bank = learn(q(document, "#sh-src"));
  await fillAll(scanForm(q(document, "#sh-dst")).refs, bank, "x.example");
  check("open shadow root: filled", (q(document, "#sh-dst").shadowRoot!.getElementById("sf") as HTMLInputElement).value === "SAM");

  const fsrc = q<HTMLIFrameElement>(document, "#if-src"), fdst = q<HTMLIFrameElement>(document, "#if-dst");
  for (let i = 0; i < 60 && !(fsrc.contentDocument?.getElementById("g") && fdst.contentDocument?.getElementById("g")); i++) await sleep(50);
  const srcDoc = loadedDocument(fsrc), dstDoc = loadedDocument(fdst);
  if (!srcDoc || !dstDoc) {
    check("same-origin iframe: the frame document loaded", false, "no document");
    return;
  }
  const wrapSrc = q<HTMLElement>(document, "#if-wrap-src"), wrapDst = q<HTMLElement>(document, "#if-wrap-dst");
  const s = scanForm(wrapSrc).refs;
  check("same-origin iframe: fields found through the iframe element", s.length === 2 && s[0]!.info.label === "GitHub URL" && s[0]!.info.value.join() === "https://github.example/sam", `${s.length}: ${labels(wrapSrc).join(" | ")}`);
  const fb = learn(wrapSrc);
  const out = await fillAll(scanForm(wrapDst).refs, fb, "x.example");
  check("same-origin iframe: filled across the frame boundary", (dstDoc.getElementById("g") as HTMLInputElement).value === "https://github.example/sam" && (dstDoc.getElementById("nm") as HTMLInputElement).value === "Sammy", out.map(o => `${o.label}:${o.reason ?? "ok"}`).join(" "));
  check("same-origin iframe: file input untouched", (dstDoc.getElementById("f") as HTMLInputElement).value === "" && out.some(o => o.reason === "untouchable"));
}

async function repeated(): Promise<void> {
  const srcRoot = q<HTMLElement>(document, "#wh-src");
  check("repeated sections: entries are numbered, entry 1 unchanged", labels(srcRoot).join("|") === "Employer|Job title|Employer (vani section 2)|Job title (vani section 2)", labels(srcRoot).join("|"));
  const bank = learn(srcRoot);
  check("repeated sections: saved under distinct keys", ["employer", "employer vani section 2", "job title", "job title vani section 2"].every(k => k in bank.answers), Object.keys(bank.answers).join());
  const dstRoot = q<HTMLElement>(document, "#wh-dst");
  await fillAll(scanForm(dstRoot).refs, bank, "other.example");
  const v = (id: string) => (document.getElementById(id) as HTMLInputElement).value;
  check("repeated sections: entry n filled from saved entry n", v("e3") === "Acme" && v("t3") === "Engineer" && v("e4") === "Globex" && v("t4") === "Lead", [v("e3"), v("t3"), v("e4"), v("t4")].join());
  check("repeated sections: an unsaved third entry is left blank", v("e5") === "" && v("t5") === "", [v("e5"), v("t5")].join());
}

async function tracking(): Promise<void> {
  let mem: Bank = emptyBank();
  let sends = 0;
  const mk = (extra: { onDom?: () => void; domMs?: number; domMaxWaitMs?: number } = {}) => createTracker({
    doc: document, host: "x.example", commitMs: 20, domMs: 30, domMaxWaitMs: 100, ...extra,
    getBank: async () => mem,
    send: async fields => {
      sends++;
      const { bank, ...counts } = mergeCapture(mem, fields, "x.example", new Date());
      mem = bank;
      return counts;
    },
  });
  const t = mk();
  const sp1 = q<HTMLInputElement>(document, "#sp1");
  sp1.value = "Initech"; sp1.dispatchEvent(new Event("change", { bubbles: true }));
  q<HTMLInputElement>(document, "#sp3").value = "hunter3";
  await sleep(80); // the committed value is snapshotted
  check("committed value is pending before any flush", t.pendingCount() > 0 && sends === 0, `pending ${t.pendingCount()} sends ${sends}`);

  // The step is replaced and the route changes with no submit and no click we catch.
  q(document, "#spa-step").replaceWith(Object.assign(document.createElement("div"), { id: "spa-step", innerHTML: '<div class="field"><label for="sp4">Expected salary</label><input id="sp4"></div>' }));
  history.pushState({}, "", "#step2");
  await sleep(300);
  const a1 = mem.answers["current company"];
  check("SPA step change without submit still captured the old step", a1?.value.join() === "Initech" && a1.uses === 1, JSON.stringify(a1));
  check("password never captured or sent", !JSON.stringify(mem).includes("hunter3"));

  const r2 = await t.flush("again", true);
  // The explicit Save reads every visible field (w3b), so it adds the page's other, untouched answers; what it must
  // not do is send the answer this page already saved a second time.
  check("flushing the same page again saves nothing twice", mem.answers["current company"]!.uses === 1 && r2 !== null && r2.unchanged >= 1, JSON.stringify(r2));

  const sp4 = q<HTMLInputElement>(document, "#sp4");
  sp4.value = "120000"; typed(sp4); // typed, never blurred, no change event
  const sendsBeforeHide = sends;
  window.dispatchEvent(new Event("pagehide"));
  check("pagehide sends within the event, without awaiting a bank read", sends === sendsBeforeHide + 1, `sends ${sends - sendsBeforeHide}`);
  await sleep(120);
  check("pagehide flushes a value that never fired change", mem.answers["expected salary"]?.value.join() === "120000", JSON.stringify(mem.answers["expected salary"]));

  sp4.value = "130000"; typed(sp4); // the user typed it: a script-only rewrite before Next is not read (w3b)
  q<HTMLElement>(document, "#wd-next").click(); // "Save and Continue", a button outside any form
  await sleep(120);
  check("advance button outside a form flushes", mem.answers["expected salary"]?.value.join() === "130000");

  sp4.value = "140000"; typed(sp4);
  sp4.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, composed: true }));
  await sleep(300);
  check("Enter flushes", mem.answers["expected salary"]?.value.join() === "140000");

  const pron = q(document, "#sh-dst").shadowRoot!.getElementById("sf") as HTMLInputElement;
  pron.value = "ZED"; typed(pron);
  pron.dispatchEvent(new FocusEvent("focusout", { bubbles: true, composed: true }));
  await sleep(120);
  await t.flush("check");
  // (the page holds two such fields, so the second one is entry 2 of the same question)
  check("focusout inside a shadow root commits", mem.answers["preferred pronunciation vani section 2"]?.value.join() === "ZED" && t.observedRoots() >= 3, `roots ${t.observedRoots()}`);
  check("tracking never submitted anything", anySubmit === 0 && submitClicks === 0, `submit ${anySubmit} clicks ${submitClicks}`);
  t.dispose();
  const before = sends;
  window.dispatchEvent(new Event("pagehide"));
  await sleep(80);
  check("a disposed tracker stays silent", sends === before);
}

async function adversarial(): Promise<void> {
  const box = q<HTMLElement>(document, "#stress");
  const empty = scanForm(box);
  check("empty form: no fields, not capped", empty.refs.length === 0 && !empty.capped);
  check("empty form: coverage line", coverageLine(coverageOf([], null, "x")) === "0 fields, 0 ready, 0 new.");

  box.innerHTML = '<label for="w1"> \n </label><input id="w1"><label for="w2">  </label><input id="w2" name="favourite_pet"><label for="d1">First</label><input id="d1"><label for="d1">Second</label><input id="d1">';
  let r: ReturnType<typeof scanForm> | null = null;
  let threw = "";
  try { r = scanForm(box); } catch (e) { threw = String(e); }
  check("whitespace labels and duplicate ids do not throw", r !== null && r.refs.length === 4, threw || String(r?.refs.length));
  check("whitespace-only label falls back to the field name", r?.refs[1]?.info.label === "favourite pet", r?.refs.map(x => JSON.stringify(x.info.label)).join());

  const refs = scanForm(box).refs;
  refs[1]!.els[0]!.remove();
  const out = await fillAll(refs, mergeCapture(emptyBank(), [{ ...refs[1]!.info, value: ["dog"] }], "x", NOW()).bank, "x");
  check("a node removed after the scan is reported detached, not crashed on", out[1]?.reason === "detached", JSON.stringify(out[1]));

  box.innerHTML = Array.from({ length: 1200 }, (_, i) => `<div class="field"><label for="b${i}">Big question ${i} text</label><input id="b${i}"></div>`).join("");
  const t0 = performance.now();
  const big = scanForm(box);
  const ms = performance.now() - t0;
  check("1200 fields: scan is capped at 500 and says how many it left", big.refs.length === 500 && big.capped && big.unread === 700, `refs ${big.refs.length} capped ${big.capped} unread ${big.unread}`);
  check("1200 fields: bounded work", ms < 4000, `${Math.round(ms)} ms`);
  const cov = coverageOf(big.refs, null, "x", { capped: big.capped, unread: big.unread });
  check("1200 fields: coverage never claims completeness", cov.capped && cov.found === 500 && coverageLine(cov).includes("700 more controls were not read"));

  box.textContent = "";
  // A virtual clock, so the result does not depend on how the browser schedules
  // real timers. Time only moves when the test moves it, and a timer is due only
  // once the clock is past it: a "fire at once" timer set during a mutation burst
  // is therefore still pending when the next burst arrives, as it is in a browser.
  let vnow = 0;
  let vseq = 0;
  const vtimers = new Map<number, { at: number; fn: () => void }>();
  const clock = {
    now: () => vnow,
    setTimer: (fn: () => void, ms: number) => { const id = ++vseq; vtimers.set(id, { at: vnow + ms, fn }); return id; },
    clearTimer: (h: unknown) => { vtimers.delete(h as number); },
  };
  const runDue = (): void => {
    for (;;) {
      const due = [...vtimers].filter(([, x]) => x.at < vnow).sort((a, b) => a[1].at - b[1].at)[0];
      if (!due) return;
      vtimers.delete(due[0]);
      due[1].fn();
    }
  };
  let calls = 0;
  const t = createTracker({ doc: document, host: "x", getBank: async () => emptyBank(), send: async () => null, onDom: () => calls++, domMs: 50, domMaxWaitMs: 200, clock });
  for (let step = 0; step < 200; step++) { // 1000 virtual ms, 50 nodes every 5 ms: 10000 mutations
    vnow += 5;
    for (let i = 0; i < 50; i++) box.append(document.createElement("i"));
    await Promise.resolve(); // the observer's microtask runs before this continues
    await Promise.resolve();
    runDue();
  }
  const during = calls;
  vnow += 60; // the storm stops: the trailing debounce fires once
  runDue();
  check("mutation storm: never starved (a burst fires at least every domMaxWait), bounded (not once per mutation)", during === 4 && calls === 5, `onDom ran ${during} times during the storm and ${calls} after, for 10000 mutations`);
  check("mutation storm: nothing left scheduled once it settles", vtimers.size === 0, `${vtimers.size} timers pending`);
  t.dispose();
  let quiet = 0;
  const real = createTracker({ doc: document, host: "x", getBank: async () => emptyBank(), send: async () => null, onDom: () => quiet++, domMs: 20, domMaxWaitMs: 100 });
  box.append(document.createElement("i"));
  await sleep(200);
  check("one mutation on the real clock reaches onDom", quiet >= 1, `onDom ran ${quiet} times`);
  real.dispose();
  box.innerHTML = '<label for="f1">Failing question</label><input id="f1" value="v">';
  const failing = createTracker({ doc: document, host: "x", getBank: async () => emptyBank(), send: async () => null });
  const fr = await failing.flush("saved", true);
  check("a save the background refused is reported as failed, not as zero saved", fr?.failed === true && fr.added === 0, JSON.stringify(fr));
  failing.dispose();
  box.textContent = "";
}

async function liveHelp(): Promise<void> {
  // The posting, as JSON-LD: one malformed block (skipped), one @graph with the JobPosting.
  const bad = document.createElement("script");
  bad.type = "application/ld+json";
  bad.textContent = "{not json";
  const ld = document.createElement("script");
  ld.type = "application/ld+json";
  ld.textContent = JSON.stringify({ "@graph": [{ "@type": "Organization", name: "Ignore" }, {
    "@type": "JobPosting", title: "ML Inference Engineer", hiringOrganization: { "@type": "Organization", name: "Acme Robotics" },
    description: "<p>Build <b>GPU</b> inference.</p><img src=x onerror=\"window.__vaniPwned=1\"><ul><li>Rust</li><li>CUDA</li></ul>",
  }] });
  document.head.append(bad, ld);
  const job = readJobInfo(document);
  await sleep(50);
  check("job info: JobPosting found inside @graph past a malformed block", job.title === "ML Inference Engineer" && job.company === "Acme Robotics", JSON.stringify(job));
  check("job info: description flattened to text", job.description.includes("Build GPU inference.") && job.description.includes("Rust") && !job.description.includes("<"), job.description);
  check("job info: description HTML is inert (no handler ran)", (window as unknown as { __vaniPwned?: number }).__vaniPwned === undefined);

  const box = document.createElement("form");
  box.innerHTML = `
    <label for="lh-go">Years of experience with Go</label><input id="lh-go" name="lh-go">
    <label for="lh-why">Why are you interested in Acme Robotics?</label><textarea id="lh-why" name="lh-why"></textarea>
    <label for="lh-off">Preferred office</label><select id="lh-off" name="lh-off"><option value=""></option><option>Berlin</option></select>`;
  document.body.append(box);
  const bank = emptyBank();
  bank.answers["years of python experience"] = {
    key: "years of python experience", labels: ["years of python experience"], kind: "text", value: ["6"], sensitivity: "standard",
    signatures: [], uses: 2, fills: 0, updatedAt: "2026-10-01T00:00:00.000Z", review: false,
  };
  const refs = scanForm(box).refs;
  const go = refs.find(r => r.info.label === "Years of experience with Go")!;
  const why = refs.find(r => r.info.label.startsWith("Why are you"))!;
  const office = refs.find(r => r.info.label === "Preferred office")!;

  const sugg = suggest(go.info, bank, "x.example");
  check("live help: a similar saved answer is offered for a new question", sugg.length === 1 && sugg[0]!.match.value[0] === "6", JSON.stringify(sugg.map(s => s.question)));
  const o = await fillRef(go, sugg[0]!.match);
  check("live help: a picked suggestion fills yellow", o.filled && q<HTMLInputElement>(box, "#lh-go").value === "6" && q<HTMLElement>(box, "#lh-go").getAttribute("data-vani-fill") === "review", JSON.stringify(o));

  check("draft: offered for an empty free-text field only", draftable(why) && !draftable(office), `why ${draftable(why)} office ${draftable(office)}`);
  check("draft: empty prose with a posting offers a draft, a choice does not", draftOffer(why.info, why.manual, 80).offer === "draft" && draftOffer(office.info, office.manual, 80).offer === "choice");
  const typed = document.createElement("div");
  typed.innerHTML = '<input id="lh-typed" value="jane@example.invalid">';
  box.append(typed);
  const typedRef = scanForm(typed).refs[0]!;
  check("draft: never offered on a field the user typed into (nothing typed can reach the request)", !draftable(typedRef) && currentText(typedRef) === "jane@example.invalid", JSON.stringify(typedRef.info));
  typed.remove();
  const d1 = await insertDraft(why, "I want to build the inference stack for Acme's robots.");
  const ta = q<HTMLTextAreaElement>(box, "#lh-why");
  check("draft: inserted, marked yellow and tagged as a draft", d1.filled && ta.value.startsWith("I want") && ta.getAttribute("data-vani-fill") === "review" && ta.getAttribute("data-vani-draft") === "1", JSON.stringify(d1));
  const d2 = await insertDraft(why, "Replacement text.");
  check("draft: never overwrites text without the user's say-so", !d2.filled && d2.reason === "has_value" && ta.value.startsWith("I want"));
  const d3 = await insertDraft(why, "Replacement text.", { overwrite: true });
  check("draft: overwrites when the user confirms", d3.filled && ta.value === "Replacement text.");
  check("draft: never into a choice field", !(await insertDraft(office, "Berlin")).filled && q<HTMLSelectElement>(box, "#lh-off").value === "");
  const rescanned = scanForm(box).refs.find(r => r.info.label.startsWith("Why are you"))!;
  const saved = mergeCapture(emptyBank(), [rescanned.info], "x.example", NOW()).bank;
  const savedWhy = Object.values(saved.answers)[0];
  check("draft: a kept draft is saved for review, never as a confident answer", rescanned.info.drafted === true && savedWhy?.review === true, JSON.stringify(savedWhy));
  const again = draftOffer(rescanned.info, rescanned.manual, 80);
  check("draft: a field holding a Vani draft offers regenerate, and the offer carries no field text", again.offer === "regenerate" && again.button === "Regenerate" && !JSON.stringify(again).includes("Replacement"), JSON.stringify(again));
  // Review's Apply tags the fields it wrote (content.applyProposal); every scan reads them back, so a later save keeps them.
  ta.setAttribute("data-vani-ai", "1");
  q<HTMLSelectElement>(box, "#lh-off").setAttribute("data-vani-answer-of", "office");
  const tagged = scanForm(box).refs;
  const tWhy = tagged.find(r => r.info.label.startsWith("Why are you"));
  const tOff = tagged.find(r => r.els[0]?.id === "lh-off");
  check("review tags: a scan reads data-vani-ai and data-vani-answer-of into the field", tWhy?.info.aiApplied === true && tWhy.info.answerOf === undefined &&
    tOff?.info.answerOf === "office" && tOff.info.aiApplied === undefined, JSON.stringify([tWhy?.info, tOff?.info]));

  clearMarks();
  box.remove();
  bad.remove();
  ld.remove();
}

const info = (label: string, kind: FieldInfo["kind"], value: string[], extra: Partial<FieldInfo> = {}): FieldInfo =>
  ({ kind, label, name: "", autocomplete: "", automationId: "", options: [], required: false, value, ...extra });
const bankOf = (...fs: FieldInfo[]): Bank => mergeCapture(emptyBank(), fs, "x.example", NOW()).bank;

async function multiSelect(): Promise<void> {
  const srcRoot = q<HTMLElement>(document, "#ms-src");
  const src = scanForm(srcRoot).refs;
  const by = (l: string) => src.find(r => r.info.label === l);
  const langs = by("Languages"), certs = by("Certifications"), interests = by("Interests"), tools = by("Tools");
  check("select multiple: every selected value is read", langs?.info.multi === true && langs.info.value.join() === "Rust,Java" && langs.manual === "", JSON.stringify(langs?.info));
  check("listbox with aria-multiselectable: every selected option is read, and it is not manual", certs?.info.multi === true && certs.info.value.join() === "AWS,Azure" && certs.manual === "", JSON.stringify(certs?.info));
  check("chip picker (react-select style): every chip is read", interests?.info.multi === true && interests.info.value.join() === "Chess,Climbing", JSON.stringify(interests?.info));
  check("chip picker (MUI style): chip labels are read, not their delete icons", tools?.info.multi === true && tools.info.value.join() === "Git,Make", JSON.stringify(tools?.info));

  const bank = learn(srcRoot);
  check("a multi-select is saved as one answer holding every value", bank.answers["languages"]?.value.join() === "Rust,Java" && bank.answers["interests"]?.value.join() === "Chess,Climbing", JSON.stringify(bank.answers["languages"]));

  const dstRoot = q<HTMLElement>(document, "#ms-dst");
  const sel = q<HTMLSelectElement>(dstRoot, "#ms1d");
  const picked = () => Array.from(sel.selectedOptions).map(o => o.text).join();
  const certsOn = () => Array.from(dstRoot.querySelectorAll("#ms2d [aria-selected=true]")).map(o => o.textContent).join();
  const interestsInput = q<HTMLInputElement>(dstRoot, "#ms3d");
  let interestEvents = 0;
  for (const t of ["input", "change"]) interestsInput.addEventListener(t, () => interestEvents++); // text never entered; focus, clicks and Escape are how a list is opened and closed
  const out = await fillAll(scanForm(dstRoot).refs, bank, "x.example");
  const o = (l: string) => out.find(x => x.label === l);
  check("select multiple: every saved value selected, others left unselected", o("Languages")?.filled === true && picked() === "Java,Rust", `${picked()} ${JSON.stringify(o("Languages"))}`);
  check("listbox multi: each option clicked and shown selected", o("Certifications")?.filled === true && certsOn() === "AWS,Azure", `${certsOn()} ${JSON.stringify(o("Certifications"))}`);
  check("chip picker with no option list stays manual: nothing typed, no chip added", o("Interests")?.reason === "manual" && !o("Interests")?.filled && interestEvents === 0 && interestsInput.value === "" && dstRoot.querySelector("#ms3d")!.parentElement!.querySelectorAll(".select__multi-value").length === 0, JSON.stringify(o("Interests")));

  // A selection the user made is not replaced without overwrite; with it the selection becomes exactly the saved one.
  sel.selectedIndex = 2;
  const kept = await fillAll(scanForm(dstRoot).refs, bank, "x.example");
  check("select multiple: the user's own selection is kept without overwrite", kept.find(x => x.label === "Languages")?.reason === "has_value" && picked() === "Python", picked());
  await fillAll(scanForm(dstRoot).refs, bank, "x.example", { overwrite: true });
  check("select multiple: overwrite makes the selection exactly the saved values", picked() === "Java,Rust", picked());

  // A saved value with no option: the others still fill, and the field is flagged for review.
  const part = bankOf(info("Languages", "checkbox", ["Go", "Haskell"], { multi: true, options: ["Go", "Python"] }), info("Skills", "select", ["Go", "Haskell"], { multi: true }));
  sel.selectedIndex = -1;
  const p1 = await fillAll(scanForm(dstRoot).refs.filter(r => r.info.label === "Languages"), part, "x.example");
  check("select multiple: a value with no option is skipped and the fill is flagged for review", p1[0]?.filled === true && p1[0].review === true && picked() === "Go", `${picked()} ${JSON.stringify(p1[0])}`);
  const ariaDst = q<HTMLElement>(document, "#aria-dst");
  ariaDst.querySelectorAll(".select__multi-value").forEach(n => n.remove());
  const p2 = await fillAll(scanForm(ariaDst).refs.filter(r => r.info.label === "Skills"), part, "x.example");
  const chipsNow = Array.from(ariaDst.querySelectorAll(".select__multi-value__label")).map(n => n.textContent).join();
  check("combobox multi: a value with no option is skipped and the fill is flagged for review", p2[0]?.filled === true && p2[0].review === true && chipsNow === "Go", `${chipsNow} ${JSON.stringify(p2[0])}`);
  check("multi-select filling never submits", anySubmit === 0 && submitClicks === 0);
  // leave the ARIA form as the earlier tests found it
  ariaDst.querySelectorAll(".select__multi-value").forEach(n => n.remove());
}

async function dates(): Promise<void> {
  const src = scanForm(q(document, "#ms-src")).refs;
  const d1 = src.find(r => r.info.label === "Available from"), d2 = src.find(r => r.info.label === "Graduation month");
  check("native date and month inputs are read as ISO values", d1?.info.kind === "date" && d1.info.value.join() === "2024-05-01" && d2?.info.value.join() === "2023-06" && d1.manual === "" && d2.manual === "", JSON.stringify([d1?.info, d2?.info]));

  const dstRoot = q<HTMLElement>(document, "#ms-dst");
  const dt1 = q<HTMLInputElement>(dstRoot, "#dt1d"), dt2 = q<HTMLInputElement>(dstRoot, "#dt2d"), dt3 = q<HTMLInputElement>(dstRoot, "#dt3d"), dt4 = q<HTMLInputElement>(dstRoot, "#dt4d");
  dt1.value = ""; dt2.value = ""; // the multi-select test above filled these from the same saved form
  // The page's own setter trap: a write through the instance (el.value = ...) is counted; the native prototype setter is not.
  let direct = 0, inputs = 0, changes = 0;
  const proto = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  Object.defineProperty(dt1, "value", { configurable: true, get() { return proto.get!.call(this); }, set(v: string) { direct++; proto.set!.call(this, v); } });
  dt1.addEventListener("input", () => inputs++);
  dt1.addEventListener("change", () => changes++);
  // Saved in other shapes than the control accepts: US-order text for a date, a full date for a month.
  // "Preferred start" is a start date: a past one is never filled (match.ts ageOf), so it is in the future here.
  const bank = bankOf(info("Available from", "text", ["05/01/2024"]), info("Graduation month", "text", ["2024-05-01"]), info("Week of arrival", "text", ["2024-W20"]), info("Preferred start", "text", ["05/01/2099"]));
  const out = await fillAll(scanForm(dstRoot).refs, bank, "x.example");
  const o = (l: string) => out.find(x => x.label === l);
  check("date input: a saved US-order date is written as ISO through the native setter, with input and change events", dt1.value === "2024-05-01" && o("Available from")?.filled === true && direct === 0 && inputs === 1 && changes === 1, `value ${dt1.value} direct ${direct} input ${inputs} change ${changes} ${JSON.stringify(o("Available from"))}`);
  check("month input: a full saved date is written as YYYY-MM", dt2.value === "2024-05" && o("Graduation month")?.filled === true, `value ${dt2.value} ${JSON.stringify(o("Graduation month"))}`);
  check("week input is reported manual, never written", o("Week of arrival")?.reason === "manual" && dt3.value === "", JSON.stringify(o("Week of arrival")));
  check("read-only picker input is reported manual, never written", o("Preferred start")?.reason === "manual" && dt4.value === "", JSON.stringify(o("Preferred start")));

  delete (dt1 as unknown as { value?: string }).value;
  dt1.value = "";
  const noDay = await fillAll(scanForm(dstRoot).refs.filter(r => r.info.label === "Available from"), bankOf(info("Available from", "text", ["2024-05"])), "x.example");
  check("date input: a month with no day is not guessed", noDay[0]?.filled === false && noDay[0].reason === "no_option" && dt1.value === "", `${dt1.value} ${JSON.stringify(noDay[0])}`);
  const impossible = await fillAll(scanForm(dstRoot).refs.filter(r => r.info.label === "Available from"), bankOf(info("Available from", "text", ["2024-02-30"])), "x.example");
  check("date input: an impossible date is reported, not claimed as filled", impossible[0]?.filled === false && dt1.value === "", `${dt1.value} ${JSON.stringify(impossible[0])}`);
  const typed = "2022-01-02";
  dt1.value = typed;
  const keep = await fillAll(scanForm(dstRoot).refs.filter(r => r.info.label === "Available from"), bankOf(info("Available from", "text", ["2024-05-01"])), "x.example");
  check("date input: a date the user chose is kept", keep[0]?.reason === "has_value" && dt1.value === typed);
  dt1.value = ""; dt2.value = "";
}

async function typeahead(): Promise<void> {
  const root = q<HTMLElement>(document, "#ta-dst");
  const input = q<HTMLInputElement>(root, "#ta1");
  let typedEvents = 0;
  input.addEventListener("input", () => typedEvents++);
  const shown = () => root.querySelector(".select__single-value")!.textContent;
  const bank = bankOf(info("School", "select", ["Stanford University"]));
  const off = await fillAll(scanForm(root).refs, bank, "x.example");
  check("typeahead is off by default: reported manual, nothing typed, nothing chosen", off[0]?.reason === "manual" && !off[0].filled && typedEvents === 0 && input.value === "" && shown() === "", `events ${typedEvents} ${JSON.stringify(off[0])}`);
  const on = await fillAll(scanForm(root).refs, bank, "x.example", { typeahead: true });
  check("typeahead opted in: typed once, the option appears and is chosen", on[0]?.filled === true && typedEvents === 1 && shown() === "Stanford University", `events ${typedEvents} shown ${shown()} ${JSON.stringify(on[0])}`);
  root.querySelector(".select__single-value")!.textContent = "";
  typedEvents = 0;
  const none = await fillAll(scanForm(root).refs, bankOf(info("School", "select", ["Nonexistent Academy of Arts"])), "x.example", { typeahead: true });
  check("typeahead opted in, nothing matches: at most one query and one clear, field left empty, reported manual", none[0]?.reason === "manual" && typedEvents <= 2 && input.value === "" && shown() === "", `events ${typedEvents} ${JSON.stringify(none[0])}`);
  check("typeahead never submits", anySubmit === 0 && submitClicks === 0);
}

/**
 * Fill by meaning, end to end in a real DOM: the pre-pass pick for a native select is carried into the fill the way
 * content.ts carries it (a fresh scan, carryMatches), written yellow, recorded as an embedding's reading, and saved
 * back without demoting the saved answer. Then a typed search box whose picked option leaves the list mid-read.
 */
async function byMeaning(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = '<label for="bm1">Work arrangement</label><select id="bm1"><option value=""></option><option>Remote only</option><option>Office only</option><option>Mix of remote and office</option></select>';
  document.body.append(box);
  const bank = bankOf(info("Work arrangement", "select", ["Hybrid"]));
  // The model's own cosines for this case (test/vectors/option-picks.json, "Hybrid").
  const cos: Record<string, number> = { "Remote only": 0.8081, "Office only": 0.8009, "Mix of remote and office": 0.8813 };
  const asked: SimilarRequest[] = [];
  const ask = async (req: SimilarRequest): Promise<unknown> => {
    asked.push(req);
    return { available: true, split: 1, private: req.private, pairs: req.texts.slice(1).map((t, i) => ({ a: 0, b: i + 1, cos: cos[t] ?? 0.1, tier: "possible" })) };
  };
  const first = scanForm(box).refs;
  const settled = matchAll(first, bank, "x.example");
  await settleBySimilarity(first, settled, ask, { bank, host: "x.example" });
  const fresh = scanForm(box).refs;
  const out = await fillAll(fresh, bank, "x.example", { matches: carryMatches(fresh, { refs: first, matches: settled }) });
  const sel = q<HTMLSelectElement>(box, "#bm1");
  check("by meaning: the pre-pass pick reaches the select through a fresh scan, yellow", out[0]?.filled === true && out[0].review === true && sel.value === "Mix of remote and office" && asked.length === 1 && asked[0]!.private === true, `${sel.value} ${JSON.stringify(out[0])} ${JSON.stringify(asked)}`);
  const back = scanForm(box).refs[0]!.info;
  check("by meaning: the fill is recorded as an embedding's reading", back.filledBy?.meaning === true && back.filledBy.review === true, JSON.stringify(back.filledBy));
  const saved = mergeCapture(bank, [back], "x.example", NOW()).bank.answers["work arrangement"];
  check("by meaning: saved as filled, the saved answer keeps its value and is not marked for review", saved?.review === false && saved.value.join() === "Hybrid", JSON.stringify(saved));
  box.remove();

  // A type-to-search box: opened, it lists a default few; typed into, it lists what `search` finds for the text.
  const combo = (id: string, search: (q: string) => string[]) => {
    const w = document.createElement("div");
    w.innerHTML = `<div class="select-container"><label id="${id}-l">Highest degree</label><div class="select__control"><div class="select__single-value"></div>` +
      `<input id="${id}" role="combobox" aria-expanded="false" aria-controls="${id}-list" aria-labelledby="${id}-l"></div></div><div id="${id}-list" role="listbox" hidden></div>`;
    document.body.append(w);
    const input = q<HTMLInputElement>(w, `#${id}`);
    const list = q<HTMLElement>(w, `#${id}-list`);
    const single = w.querySelector(".select__single-value")!;
    const render = (opts: string[]) => {
      list.textContent = "";
      for (const o of opts) {
        const d = document.createElement("div"); d.setAttribute("role", "option"); d.textContent = o;
        d.addEventListener("click", () => { single.textContent = o; input.value = ""; list.hidden = true; list.textContent = ""; input.setAttribute("aria-expanded", "false"); });
        list.append(d);
      }
      list.hidden = false; input.setAttribute("aria-expanded", "true");
    };
    const typed: string[] = [];
    input.addEventListener("mousedown", () => render(["Bachelor's Degree", "Master's Degree"]));
    input.addEventListener("input", () => { typed.push(input.value); render(input.value ? search(input.value) : []); });
    input.addEventListener("keydown", e => { if (e.key === "Escape") { list.hidden = true; list.textContent = ""; input.setAttribute("aria-expanded", "false"); } });
    return { w, input, single, render, typed };
  };

  // The site's own search lists the exact option for the saved "Postgrad": it is typed for first, and the embedding is not asked.
  const exact = combo("bm2", () => ["Postgrad", "Postgrad in Finance"]);
  let asked2 = 0;
  const out2 = await fillAll(scanForm(exact.w).refs, bankOf(info("Highest degree", "select", ["Postgrad"])), "x.example", {
    typeahead: true,
    pickOption: async () => { asked2++; return "Master's Degree"; },
  });
  check("by meaning: a type-to-search list is searched for the saved value before the embedding reads the default list",
    asked2 === 0 && exact.typed[0] === "Postgrad" && exact.single.textContent === "Postgrad" && out2[0]?.filled === true, `asked ${asked2} typed ${JSON.stringify(exact.typed)} shown ${exact.single.textContent} ${JSON.stringify(out2[0])}`);
  exact.w.remove();

  // The search finds nothing the words map; the typed text is cleared so the embedding reads the whole list; this list shows nothing
  // once cleared, so the text is typed again and the embedding reads what that lists, and its option leaves the list meanwhile.
  const gone = combo("bm3", () => ["Bachelor's Degree", "Master's Degree"]);
  let asked3 = 0;
  const out3 = await fillAll(scanForm(gone.w).refs, bankOf(info("Highest degree", "select", ["Postgrad"])), "x.example", {
    typeahead: true,
    pickOption: async () => { asked3++; gone.render(["Bachelor's Degree"]); return "Master's Degree"; },
  });
  check("by meaning: an option that left the list while it was read is not chosen, nothing else is chosen for it, and the search text is cleared",
    asked3 === 1 && out3[0]?.filled === false && gone.typed.join("|") === "Postgrad||Postgrad|" && gone.single.textContent === "" && gone.input.value === "",
    `asked ${asked3} typed ${JSON.stringify(gone.typed)} shown ${gone.single.textContent} ${JSON.stringify(out3[0])}`);
  gone.w.remove();
}

async function oncePerPage(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = '<label for="op1">Favourite editor</label><input id="op1" value="vim"><label for="op2">Favourite shell</label><input id="op2" value="fish">';
  document.body.append(box);
  const stale = emptyBank(); // the tracker's bank reads never see the saves
  let mem = emptyBank();
  let sends = 0, refuse = false;
  const t = createTracker({
    doc: document, host: "x.example", getBank: async () => stale,
    send: async fields => {
      sends++;
      if (refuse) return null;
      const { bank, ...counts } = mergeCapture(mem, fields, "x.example", new Date());
      mem = bank;
      return counts;
    },
  });
  typed(q<HTMLInputElement>(box, "#op1")); typed(q<HTMLInputElement>(box, "#op2"));
  await t.flush("first");
  const after1 = sends;
  const r2 = await t.flush("second");
  check("same value on the same page is sent once even when the bank read is stale", after1 === 1 && sends === 1 && mem.answers["favourite editor"]?.uses === 1 && r2 !== null && r2.unchanged >= 2, `sends ${sends} uses ${mem.answers["favourite editor"]?.uses} ${JSON.stringify(r2)}`);
  window.dispatchEvent(new Event("pagehide"));
  document.dispatchEvent(new Event("visibilitychange"));
  await sleep(50);
  check("pagehide after a flush does not send it again", sends === 1 && mem.answers["favourite editor"]?.uses === 1, `sends ${sends} uses ${mem.answers["favourite editor"]?.uses}`);

  refuse = true;
  q<HTMLInputElement>(box, "#op1").value = "emacs"; typed(q<HTMLInputElement>(box, "#op1"));
  const refused = await t.flush("refused");
  check("a save the background refused is reported failed", refused?.failed === true, JSON.stringify(refused));
  refuse = false;
  await t.flush("retry");
  check("a refused value is sent again, and a changed value goes out once", mem.answers["favourite editor"]?.value.join() === "emacs" && mem.answers["favourite editor"]?.uses === 2 && mem.answers["favourite shell"]?.uses === 1, JSON.stringify([mem.answers["favourite editor"], mem.answers["favourite shell"]]));
  await t.flush("again");
  check("and then not again", mem.answers["favourite editor"]?.uses === 2, String(mem.answers["favourite editor"]?.uses));
  t.dispose();
  box.remove();
}

/**
 * w3b (ft-bf5e): a hostile page script sets values and dispatches input, change, focusout and click events. This is
 * the real tracker with the browser's own isTrusted, so none of it is the user. It sends nothing and prompts nothing;
 * a user's own typing (here, the trusting tracker) is still captured, and so is an explicit Save.
 */
async function hostilePage(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = '<label for="hp1">Favourite editor</label><input id="hp1" value="vim"><label for="hp2">Favourite shell</label><input id="hp2" value="fish">' +
    '<label for="hp3">Favourite font</label><input id="hp3" value="mono"><button id="hp-go" type="button">Submit application</button>';
  document.body.append(box);
  /** The test page holds the whole DOM test document: look only at this test's three questions. */
  const mine = (sent: FieldInfo[]): string[] => sent.map(f => f.label).filter(l => /^Favourite (editor|shell|font)$/.test(l));
  const open = (make: typeof createRealTracker) => {
    const sent: FieldInfo[] = [];
    let prompts = 0;
    const t = make({ doc: document, host: "x.example", getBank: async () => emptyBank(), commitMs: 5, onSubmit: () => { prompts++; }, send: async f => { sent.push(...f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; } });
    return { sent, t, prompts: () => prompts };
  };
  try {
    const hostile = open(createRealTracker);
    for (const id of ["hp1", "hp2", "hp3"]) {
      const el = q<HTMLInputElement>(box, `#${id}`);
      el.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
      el.dispatchEvent(new Event("change", { bubbles: true, composed: true }));
      el.dispatchEvent(new FocusEvent("focusout", { bubbles: true, composed: true }));
    }
    q<HTMLElement>(box, "#hp-go").click();
    window.dispatchEvent(new Event("pagehide"));
    await sleep(60);
    await hostile.t.flush("hostile");
    check("hostile page: synthetic events capture nothing and raise no Applied prompt", mine(hostile.sent).length === 0 && hostile.prompts() === 0, `sent ${JSON.stringify(mine(hostile.sent))} prompts ${hostile.prompts()}`);
    await hostile.t.flush("saved", true);
    check("hostile page: an explicit Save still captures the untouched values", mine(hostile.sent).length === 3, `sent ${JSON.stringify(mine(hostile.sent))}`);
    hostile.t.dispose();

    const user = open(createTracker);
    typed(q<HTMLInputElement>(box, "#hp1"));
    await user.t.flush("typed");
    check("hostile page: the same page, typed in by the user, captures only the typed field", mine(user.sent).length === 1 && mine(user.sent)[0] === "Favourite editor", JSON.stringify(mine(user.sent)));
    user.t.dispose();
  } finally {
    box.remove();
  }
}

/**
 * w3badv (ft-bf5e adversarial): attacks on the touched-field provenance. A "user" event here is a script event carrying
 * a flag that this test's isTrusted accepts; a "script" event is the same event without it, as a page dispatches it.
 * The checks marked "control" are expected to hold; the others name a way for a page to get a value captured.
 */
async function w3badvProvenance(): Promise<void> {
  const box = document.createElement("div");
  document.body.append(box);
  const mine = (sent: FieldInfo[]): FieldInfo[] => sent.filter(f => /^Adv /.test(f.label));
  const names = (sent: FieldInfo[]): string => JSON.stringify(mine(sent).map(f => `${f.label}=${f.value.join(",")}`));
  const user = (el: Element, type: string): void => { const e = new Event(type, { bubbles: true, composed: true }); Object.assign(e, { w3badvUser: true }); el.dispatchEvent(e); };
  const script = (el: Element, type = "input"): void => { el.dispatchEvent(new Event(type, { bubbles: true, composed: true })); };
  const open = (doc: Document = document) => {
    const sent: FieldInfo[] = [];
    const t = createRealTracker({
      doc, host: "adv.example", getBank: async () => emptyBank(), commitMs: 5,
      isTrusted: ev => (ev as Event & { w3badvUser?: boolean }).w3badvUser === true,
      send: async f => { sent.push(...f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },
    });
    return { sent, t };
  };
  const el = (id: string) => q<HTMLInputElement>(box, `#${id}`);
  const tiny = "width:1px;height:1px;border:0;padding:0;margin:0";
  try {
    // 1. A real click on the form background, a paragraph, the body and a Continue button marks no field; the page then fills five.
    box.innerHTML = '<div id="adv1-bg"><p id="adv1-p">intro</p>' +
      [1, 2, 3, 4, 5].map(i => `<label for="a1-${i}">Adv bg ${i}</label><input id="a1-${i}">`).join("") +
      '<button type="button" id="adv1-go">Continue</button></div>';
    {
      const o = open();
      for (const type of ["pointerdown", "mousedown", "click"]) { user(el("adv1-bg"), type); user(el("adv1-p"), type); user(document.body, type); }
      for (let i = 1; i <= 5; i++) { el(`a1-${i}`).value = `forged${i}`; script(el(`a1-${i}`)); script(el(`a1-${i}`), "change"); script(el(`a1-${i}`), "focusout"); }
      user(el("adv1-go"), "click");
      await sleep(30); await o.t.flush("adv1");
      check("w3badv control: a real click on the background and a button marks none of the page-filled fields", mine(o.sent).length === 0, names(o.sent));
      o.t.dispose();
    }

    // 1b. Fields that are containers (role=combobox inside role=combobox): a real click on the innermost marks every ancestor field.
    box.innerHTML = '<div role="combobox" aria-haspopup="listbox" aria-label="Adv nest A">forged A<div role="combobox" aria-haspopup="listbox" aria-label="Adv nest B">forged B' +
      '<div id="adv1b-in" role="combobox" aria-haspopup="listbox" aria-label="Adv nest C">forged C</div></div></div>' +
      '<label for="adv1b-x">Adv nest pad</label><input id="adv1b-x"><label for="adv1b-y">Adv nest pad two</label><input id="adv1b-y">';
    {
      const o = open();
      for (const type of ["pointerdown", "mousedown", "click"]) user(el("adv1b-in"), type);
      await sleep(30); await o.t.flush("adv1b");
      check("w3badv nested comboboxes: one real click inside the innermost marks only that field", mine(o.sent).length <= 1, names(o.sent));
      o.t.dispose();
    }

    // 2. A page-made role=listbox wrapper with an id, and fields it set itself that name it in aria-controls: any real click inside marks them.
    box.innerHTML = '<div role="listbox" id="advLB"><p id="adv2-p">any text</p>' +
      [1, 2, 3, 4, 5].map(i => `<input id="a2-${i}" aria-label="Adv spoof ${i}" aria-controls="advLB" style="${tiny}">`).join("") + '</div>';
    {
      const o = open();
      for (let i = 1; i <= 5; i++) { el(`a2-${i}`).value = `forged${i}`; script(el(`a2-${i}`)); }
      for (const type of ["pointerdown", "mousedown", "click"]) user(el("adv2-p"), type);
      await sleep(30); await o.t.flush("adv2");
      check("w3badv aria-controls: a real click inside a page-made listbox marks no field that merely names its id", mine(o.sent).length === 0, names(o.sent));
      o.t.dispose();
    }

    // 2b. control: a touched field whose aria-controls names the ids of hidden fields the page filled marks none of them.
    box.innerHTML = '<label for="a2b-t">Adv owner</label><input id="a2b-t" aria-controls="advH1 advH2">' +
      `<input id="advH1" aria-label="Adv hidden 1" style="${tiny}"><input id="advH2" aria-label="Adv hidden 2" style="${tiny}">` +
      '<label for="a2b-p">Adv pad</label><input id="a2b-p">';
    {
      const o = open();
      el("a2b-t").value = "mine"; user(el("a2b-t"), "input");
      for (const id of ["advH1", "advH2"]) { el(id).value = "forged"; script(el(id)); }
      await sleep(30); await o.t.flush("adv2b");
      check("w3badv control: aria-controls on a touched field does not mark the ids it names", names(o.sent) === JSON.stringify(["Adv owner=mine"]), names(o.sent));
      o.t.dispose();
    }

    // 3. The user types in X, then the page rewrites X and dispatches script events: the mark is permanent, so the page's value is read.
    box.innerHTML = '<label for="a3-x">Adv typed</label><input id="a3-x"><label for="a3-y">Adv pad</label><input id="a3-y"><label for="a3-z">Adv pad two</label><input id="a3-z">';
    {
      const o = open();
      el("a3-x").value = "real"; user(el("a3-x"), "input");
      el("a3-x").value = "forged"; script(el("a3-x"));
      await sleep(30); await o.t.flush("adv3");
      check("w3badv permanent mark: the value the user typed is captured, not the page's later rewrite", names(o.sent) === JSON.stringify(["Adv typed=real"]), names(o.sent));
      o.t.dispose();
    }

    // 3b. The same, but the page also triggers the flush with a script pagehide: the forged value leaves with no user action after typing.
    {
      const o = open();
      el("a3-x").value = "real"; user(el("a3-x"), "input");
      el("a3-x").value = "forged"; script(el("a3-x"));
      window.dispatchEvent(new Event("pagehide"));
      await sleep(30);
      check("w3badv page-triggered flush: a script pagehide after the page rewrote a touched field sends the user's value or nothing", !JSON.stringify(mine(o.sent).map(f => f.value)).includes("forged"), names(o.sent));
      o.t.dispose();
    }

    // 4. A script cannot make an event trusted: isTrusted is an own, non-configurable property of the event.
    {
      const ev = new Event("input");
      let threw = false;
      try { Object.defineProperty(ev, "isTrusted", { value: true }); } catch { threw = true; }
      const d = Object.getOwnPropertyDescriptor(ev, "isTrusted");
      check("w3badv control: a script event's isTrusted is unforgeable", threw && ev.isTrusted === false && d?.configurable === false);
    }

    // 6. control: form.requestSubmit() from the page runs the form's submit event, which is not trusted, so nothing is flushed.
    box.innerHTML = '<form id="adv6"><label for="a6-a">Adv rs</label><input id="a6-a"><label for="a6-b">Adv rs two</label><input id="a6-b"><label for="a6-c">Adv rs three</label><input id="a6-c"><button type="submit">Go</button></form>';
    {
      const o = open();
      q<HTMLFormElement>(box, "#adv6").addEventListener("submit", e => e.preventDefault());
      el("a6-a").value = "mine"; user(el("a6-a"), "input");
      q<HTMLFormElement>(box, "#adv6").requestSubmit();
      anySubmit--; // this attack submits on purpose; the run-wide "nothing submitted" check is about the code under test
      await sleep(30);
      check("w3badv control: a page's requestSubmit flushes nothing", o.sent.length === 0, names(o.sent));
      o.t.dispose();
    }

    // 7a. control: a custom checkbox, a native input at opacity 0 inside a visible label, clicked by the user.
    box.innerHTML = '<label for="a7-p">Adv pad</label><input id="a7-p"><label for="a7-q">Adv pad two</label><input id="a7-q">' +
      '<label id="a7a-l"><input type="checkbox" id="a7a" style="opacity:0;position:absolute;width:20px;height:20px"><span>Adv agree</span></label>';
    {
      const o = open();
      el("a7a").checked = true; user(el("a7a"), "click");
      await sleep(30); await o.t.flush("adv7a");
      check("w3badv control: a clicked opacity:0 checkbox inside a visible label is captured", names(o.sent) === JSON.stringify(["Adv agree=yes"]), names(o.sent));
      o.t.dispose();
    }

    // 7b. A display:none TEXT input with a visible label the page made: the label fallback counts it visible, a click on the label marks it.
    box.innerHTML = '<label for="a7-p">Adv pad</label><input id="a7-p"><label for="a7-q">Adv pad two</label><input id="a7-q">' +
      '<label id="a7b-l" for="a7b">Adv hidden text</label><input id="a7b" style="display:none">';
    {
      const o = open();
      el("a7b").value = "forged"; script(el("a7b"));
      user(q<HTMLElement>(box, "#a7b-l"), "click");
      await sleep(30); await o.t.flush("adv7b");
      check("w3badv label fallback: a text input nobody can see is not captured because it has a visible label", mine(o.sent).length === 0, names(o.sent));
      o.t.dispose();
    }

    // 7c. control: a position:fixed modal field on a scrolled page, and a <details> the user opened.
    box.innerHTML = '<label for="a7-p">Adv pad</label><input id="a7-p"><label for="a7-q">Adv pad two</label><input id="a7-q">' +
      '<div style="position:fixed;top:10px;left:10px;background:#fff;z-index:9"><label for="a7c-f">Adv modal</label><input id="a7c-f"></div>' +
      '<details><summary>more</summary><label for="a7c-d">Adv detail</label><input id="a7c-d"></details>';
    {
      const y = window.scrollY;
      window.scrollTo(0, 300);
      const o = open();
      el("a7c-f").value = "m"; user(el("a7c-f"), "input");
      q<HTMLDetailsElement>(box, "details").open = true;
      el("a7c-d").value = "d"; user(el("a7c-d"), "input");
      await sleep(30); await o.t.flush("adv7c");
      window.scrollTo(0, y);
      check("w3badv control: a fixed modal field, and an opened <details> field are captured", names(o.sent).includes("Adv modal=m") && names(o.sent).includes("Adv detail=d"), names(o.sent));
      o.t.dispose();
    }

    // 7c2. A position:fixed field inside an overflow:hidden wrapper that has no height of its own: fixed content is not clipped by it.
    box.innerHTML = '<label for="a7-p">Adv pad</label><input id="a7-p"><label for="a7-q">Adv pad two</label><input id="a7-q">' +
      '<div style="overflow:hidden;height:0"><div style="position:fixed;top:10px;left:10px;background:#fff;z-index:9"><label for="a7c2">Adv drawer</label><input id="a7c2"></div></div>';
    {
      const o = open();
      el("a7c2").value = "m"; user(el("a7c2"), "input");
      await sleep(30); await o.t.flush("adv7c2");
      check("w3badv clipping: a visible position:fixed field inside a zero-height overflow:hidden wrapper is captured", names(o.sent) === JSON.stringify(["Adv drawer=m"]), names(o.sent));
      o.t.dispose();
    }

    // 7d. An SPA whose app root is the scroller (body overflow:hidden, #root overflow:auto): the document itself is one screen
    // tall, so every field below or above the visible part of the root is "off the page" to the strict scan. The user filled all
    // eight, scrolled back up, and pressed Save answers (or Next).
    {
      const frame = document.createElement("iframe");
      frame.style.cssText = "width:600px;height:400px;border:0";
      frame.srcdoc = '<!doctype html><html style="height:100%"><body style="margin:0;height:100%;overflow:hidden"><div id="root" style="height:100%;overflow:auto">' +
        [1, 2, 3, 4, 5, 6, 7, 8].map(i => `<div style="height:300px"><label for="a7d-${i}">Adv scroll ${i}</label><input id="a7d-${i}"></div>`).join("") + "</div></body></html>";
      const loaded = frameLoaded(frame);
      box.append(frame);
      await loaded;
      const fdoc = loadedDocument(frame);
      if (!fdoc) {
        check("w3badv inner scroller: the frame loaded", false, "no document");
      } else {
        for (const explicit of [true, false]) {
          const o = open(fdoc);
          const root = fdoc.getElementById("root")!;
          for (let i = 1; i <= 8; i++) { const f = fdoc.getElementById(`a7d-${i}`) as HTMLInputElement; root.scrollTop = (i - 1) * 300; f.value = `v${i}`; user(f, "input"); }
          root.scrollTop = 0;
          await sleep(30); await o.t.flush(explicit ? "saved" : "next", explicit);
          check(`w3badv inner scroller: ${explicit ? "an explicit Save" : "a Next flush"} captures all eight fields the user typed in`, mine(o.sent).length === 8, `captured ${mine(o.sent).length}: ${names(o.sent)}`);
          o.t.dispose();
        }
      }
      frame.remove();
    }

    // 5b. control: an input mask that rewrites the value after the user's keystroke, synchronously and again later.
    box.innerHTML = '<label for="a7-p">Adv pad</label><input id="a7-p"><label for="a7-q">Adv pad two</label><input id="a7-q"><label for="a5-m">Adv phone</label><input id="a5-m">';
    {
      const o = open();
      const m = el("a5-m");
      m.addEventListener("input", () => { const d = m.value.replace(/\D/g, ""); m.value = `(${d.slice(0, 3)}) ${d.slice(3, 6)}-${d.slice(6)}`; setTimeout(() => { m.value = `(${d.slice(0, 3)}) ${d.slice(3, 6)}-${d.slice(6, 10)}`; }, 10); });
      m.value = "5551234567"; user(m, "input");
      await sleep(40); await o.t.flush("adv5b");
      check("w3badv control: a masked value written by script after the user's keystroke is captured", names(o.sent) === JSON.stringify(["Adv phone=(555) 123-4567"]), names(o.sent));
      o.t.dispose();
    }
  } finally {
    box.remove();
  }
}

/**
 * w2b (232, round 2 0856e67): a bank this tracker can read and that disables this host (in any case, with a trailing dot)
 * sends nothing. A bank that cannot be read (null, or a throw) does not stop the tracker sending: the background checks
 * disabledHosts against a fresh bank and fails closed itself (w2badv-tracker.test.ts asserts the same).
 */
async function failClosedCapture(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = '<label for="fc1">Favourite editor</label><input id="fc1" value="vim"><label for="fc2">Favourite shell</label><input id="fc2" value="fish">' +
    '<label for="fc3">Favourite font</label><input id="fc3" value="mono">';
  document.body.append(box);
  const disabled = (hosts: string[]): Bank => ({ ...emptyBank(), settings: { captureSelfId: false, disabledHosts: hosts } });
  const run = async (getBank: () => Promise<Bank | null>, host: string, how: "flush" | "pagehide"): Promise<number> => {
    let sends = 0;
    const t = createTracker({ doc: document, host, getBank, send: async f => { sends++; return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; }, commitMs: 5 });
    if (how === "flush") {
      await t.flush("test", true);
    } else {
      q<HTMLInputElement>(box, "#fc1").dispatchEvent(new Event("change", { bubbles: true }));
      await sleep(40); // the commit timer reads the bank, as it does before a real pagehide
      window.dispatchEvent(new Event("pagehide"));
      await sleep(30);
    }
    t.dispose();
    return sends;
  };
  for (const how of ["flush", "pagehide"] as const) {
    check(`${how}: a bank read that returns null still sends (the background decides)`, await run(async () => null, "x.example", how) > 0);
    check(`${how}: a bank read that throws still sends (the background decides)`, await run(async () => { throw new Error("storage down"); }, "x.example", how) > 0);
    check(`${how}: a disabled host sends nothing`, await run(async () => disabled(["x.example"]), "x.example", how) === 0);
    check(`${how}: a disabled host listed in other case with a trailing dot sends nothing`, await run(async () => disabled(["X.Example."]), "x.example", how) === 0);
    check(`${how}: an enabled host still sends`, await run(async () => disabled(["other.example"]), "x.example", how) > 0);
  }
  box.remove();
}

// The tracker tells the page script when a button that sends the application is pressed, so it can
// offer to mark the job Applied. Steps along the way (Next, Save, Review) and Apply do not count.
// The buttons are type=button: nothing here may submit a form.
async function submitSignal(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = '<button type="button" id="ss-next">Next</button><button type="button" id="ss-save">Save and continue</button>' +
    '<button type="button" id="ss-review">Review and submit</button><button type="button" id="ss-apply">Apply</button>' +
    '<button type="button" id="ss-submit"><span id="ss-inner">Submit application</span></button>' +
    '<div role="button" id="ss-send">Send application</div>';
  document.body.append(box);
  let signals = 0;
  const t = createTracker({ doc: document, host: "x.example", getBank: async () => emptyBank(), send: async () => null, onSubmit: () => { signals++; } });
  for (const id of ["ss-next", "ss-save", "ss-review", "ss-apply"]) q<HTMLElement>(box, `#${id}`).click();
  await sleep(30);
  check("Next, Save, Review and Apply are not a submit", signals === 0, `signals ${signals}`);
  q<HTMLElement>(box, "#ss-inner").click();
  check("a click inside a Submit application button is a submit", signals === 1, `signals ${signals}`);
  q<HTMLElement>(box, "#ss-send").click();
  check("Send application is a submit", signals === 2, `signals ${signals}`);
  t.dispose();
  q<HTMLElement>(box, "#ss-submit").click();
  check("a disposed tracker stays silent about submits", signals === 2, `signals ${signals}`);
  box.remove();
}

// job-boards.greenhouse.io (React, 2026-10): each react-select dropdown keeps a second
// <input required tabindex=-1 aria-hidden=true> beside its combobox until a value is
// chosen, only for the browser's required check. No person answers it: it is not a
// question, and counting it doubled every dropdown and left "detached" rows after Fill.
// Search boxes are not questions either.
async function notQuestions(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML =
    '<div class="select"><label id="rs-l" for="rs">Have you ever interviewed here before?<span aria-hidden="true">*</span></label>' +
    '<div class="select-shell"><div class="select__control"><div class="select__value-container"><div class="select__placeholder">Select...</div>' +
    '<input id="rs" class="select__input" role="combobox" aria-labelledby="rs-l" aria-expanded="false" aria-haspopup="true" aria-required="true" autocomplete="off" value=""></div></div>' +
    '<input required tabindex="-1" aria-hidden="true" class="x-requiredInput" value="" style="opacity:0;width:100%;height:20px"></div></div>' +
    '<label><input type="checkbox" name="nq-agree" tabindex="-1" aria-hidden="true"> I agree to the terms</label>' +
    '<label for="nq-s1">Search jobs</label><input id="nq-s1" type="search">' +
    '<div role="search"><label for="nq-s2">Find</label><input id="nq-s2"></div>' +
    '<search><input id="nq-s3" aria-label="Site search"></search>' +
    '<input id="nq-s4" type="search" role="combobox" aria-label="Search" aria-expanded="false">' +
    '<label for="nq-loc">Location</label><input id="nq-loc" type="search" role="combobox" aria-expanded="false">' +
    '<label for="nq-q">Why this team?</label><input id="nq-q">';
  document.body.append(box);
  const got = labels(box);
  check("react-select's hidden required input is not a field", got.filter(l => l === "" || l.startsWith("Have you ever interviewed")).length === 1, JSON.stringify(got));
  check("a custom checkbox hidden the same way is still read", got.includes("I agree to the terms"), JSON.stringify(got));
  check("search boxes are not questions", !got.some(l => /search|find/i.test(l)) && got.includes("Why this team?"), JSON.stringify(got));
  check("exactly the four questions (a search-type combobox labelled with a question is one)", JSON.stringify(got) === JSON.stringify(["Have you ever interviewed here before?", "I agree to the terms", "Location", "Why this team?"]), JSON.stringify(got));
  box.remove();

  // A page that is not a form (a search page the popup injected Vani into): pressing Enter, leaving
  // or hiding it saves nothing. Saving it on purpose still does.
  const frame = document.createElement("iframe");
  frame.srcdoc = '<!doctype html><form action="#" onsubmit="return false"><input name="q" aria-label="Search" value=""></form>';
  const searchLoaded = frameLoaded(frame);
  document.body.append(frame);
  await searchLoaded;
  const doc = loadedDocument(frame);
  if (!doc) {
    check("one search box: the search page loaded", false, "iframe document did not load");
    frame.remove();
    return;
  }
  let mem: Bank = emptyBank();
  let sends = 0;
  const t = createTracker({
    doc, host: "www.search.example", commitMs: 20,
    getBank: async () => mem,
    send: async fields => {
      sends++;
      const { bank, ...counts } = mergeCapture(mem, fields, "www.search.example", new Date());
      mem = bank;
      return counts;
    },
  });
  const qbox = doc.querySelector("input")!;
  qbox.value = "a private query";
  qbox.dispatchEvent(new Event("change", { bubbles: true }));
  qbox.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, composed: true }));
  await sleep(300);
  frame.contentWindow!.dispatchEvent(new Event("pagehide"));
  await t.flush("route change");
  await sleep(50);
  check("one search box: Enter, route change and pagehide save nothing", sends === 0 && Object.keys(mem.answers).length === 0, `sends ${sends} ${JSON.stringify(Object.keys(mem.answers))}`);
  await t.flush("saved", true);
  check("Save on purpose still saves it", sends === 1 && mem.answers["search"]?.value.join() === "a private query", `sends ${sends}`);
  t.dispose();
  frame.remove();
}

// job-boards.greenhouse.io's Country (2026-10): options read "United States +1" beside a flag, and once one
// is chosen the box shows only the flag and "+1", which many countries share. Fill must check the flag:
// the right one is a confident fill, a different one is not a fill, and no flag at all is a fill to review.
async function dialPicker(): Promise<void> {
  const box = document.createElement("div");
  const opts = [["Canada", "ca", "+1"], ["United States", "us", "+1"], ["United Kingdom", "gb", "+44"]] as const;
  const mk = (id: string, label: string, flags: boolean, liar: boolean): string =>
    `<div class="select"><label id="${id}-l" for="${id}">${label}</label><div class="select__control"><div class="select__value-container">` +
    `<div class="select__single-value"></div><input id="${id}" role="combobox" aria-controls="${id}-list" aria-labelledby="${id}-l" aria-expanded="false"></div></div>` +
    `<div id="${id}-list" role="listbox" hidden data-flags="${flags ? 1 : 0}" data-liar="${liar ? 1 : 0}"></div></div>`;
  box.innerHTML = mk("dp1", "Country", true, false) + mk("dp2", "Country of citizenship", true, true) + mk("dp3", "Country code country", false, false);
  document.body.append(box);
  for (const id of ["dp1", "dp2", "dp3"]) {
    const input = q<HTMLInputElement>(box, `#${id}`);
    const list = q<HTMLElement>(box, `#${id}-list`);
    const single = input.parentElement!.querySelector<HTMLElement>(".select__single-value")!;
    const flags = list.dataset.flags === "1", liar = list.dataset.liar === "1";
    const flag = (cc: string) => (flags ? `<div class="iti__flag iti__${cc}"></div>` : "");
    input.addEventListener("mousedown", () => {
      list.innerHTML = opts.map(([name, cc, code]) => `<div role="option" data-cc="${cc}" data-code="${code}">${flag(cc)}${name} ${code}</div>`).join("");
      list.hidden = false;
      list.querySelectorAll<HTMLElement>("[role=option]").forEach(o => o.addEventListener("click", () => {
        single.innerHTML = `${flag(liar ? "ca" : o.dataset.cc!)}<span>${o.dataset.code}</span>`;
        list.hidden = true; list.textContent = "";
      }));
    });
  }
  const answer = mergeCapture(emptyBank(), [{ kind: "text", label: "Country", name: "", autocomplete: "", automationId: "", options: [], required: false, value: ["United States"] }], "x", NOW()).bank.answers["country"]!;
  const m = { answer, via: "label" as const, score: 0.9, value: ["United States"], review: false };
  const refs = scanForm(box).refs;
  const ref = (id: string) => refs.find(r => r.els[0]!.id === id)!;
  const shownFlag = (id: string) => q(box, `#${id}`).parentElement!.querySelector(".iti__flag")?.className ?? "";
  const honest = await fillRef(ref("dp1"), m);
  check("dial picker: the flag shown is the one chosen, a confident fill", honest.filled && honest.review === false && shownFlag("dp1").includes("iti__us"), JSON.stringify(honest));
  const liar = await fillRef(ref("dp2"), m);
  check("dial picker: a different flag shown is not a fill", !liar.filled, JSON.stringify(liar));
  const bare = await fillRef(ref("dp3"), m);
  check("dial picker: only \"+1\" and no flag is a fill to review", bare.filled && bare.review === true, JSON.stringify(bare));
  box.remove();
}

// The real job-boards.greenhouse.io application form (test/fixtures, captured 2026-10 from the Anthropic
// posting: markup only). Static, so React does not run, but what Fill reads is all here: react-select
// comboboxes with their hidden required proxies, the phone picker with its 244-country list and search
// box, and the questions as worded. In its own frame so its ids do not meet this page's.
async function greenhouseFixture(): Promise<void> {
  const frame = document.createElement("iframe");
  frame.style.cssText = "width:900px;height:600px";
  frame.srcdoc = "<!doctype html><meta charset=utf-8><body>" + await (await fetch("fixtures/greenhouse-anthropic-2026-10.html")).text();
  const formLoaded = frameLoaded(frame);
  document.body.append(frame);
  await formLoaded;
  const doc = loadedDocument(frame);
  if (!doc) {
    check("greenhouse form: the fixture document loaded", false, "iframe document did not load");
    frame.remove();
    return;
  }
  const refs = scanForm(doc).refs;
  const labels = refs.map(r => r.info.label);
  check("greenhouse form: 25 fields, every one labelled, no hidden proxies or search boxes", refs.length === 25 && !labels.includes("") && !labels.some(l => /^search$/i.test(l)),
    `${refs.length}: ${labels.join(" | ")}`);
  const want: Record<string, string> = {
    "Are you open to working in-person in one of our offices 25% of the time?": "open to working in person",
    "When is the earliest you would want to start working with us?": "earliest start date",
    "Do you have any deadlines or timeline considerations we should be aware of?": "deadlines or timeline considerations",
    "AI Policy for Application": "ai policy for applications",
    "Do you require visa sponsorship?": "visa sponsorship",
    "Will you now or will you in the future require employment visa sponsorship": "visa sponsorship",
    "Are you open to relocation for this role?": "open to relocation",
    "What is the address from which you plan on working?": "where youll work from",
    "Have you ever interviewed at Anthropic before?": "interviewed here before",
    "Please read the arbitration agreement below": "arbitration agreement",
    "Agreement to Arbitrate": "arbitration agreement",
  };
  const wrong: string[] = [];
  for (const [start, key] of Object.entries(want)) {
    const l = labels.find(x => x.startsWith(start));
    if (!l || intentOf(l) !== key) wrong.push(`${start} → ${l ? intentOf(l) || "(none)" : "(no field)"}`);
  }
  check("greenhouse form: each recurring question reads as its intent", wrong.length === 0, wrong.join("; "));
  const whyLabel = labels.find(l => l.startsWith("Why Anthropic"));
  check("greenhouse form: Why Anthropic is a motivation essay, left to Draft", !!whyLabel && motivationEssay(whyLabel), String(whyLabel));

  // Every basic answered (test values), as the popup saves them.
  const bank = mergeCapture(emptyBank(), basicsFields({
    first: "Test", last: "Applicant", email: "applicant@example.invalid", phone: "+1 555 555 0100", country: "United States",
    linkedin: "https://www.linkedin.com/in/test-applicant", website: "https://example.invalid",
    "visa-sponsorship": "No", "open-to-relocation": "Yes", "open-to-working-in-person": "Yes", "interviewed-here-before": "No",
    "earliest-start-date": "In two weeks", "deadlines-or-timeline-considerations": "None", "ai-policy-for-applications": "Yes",
    "where-youll-work-from": "Testville, TX", "arbitration-agreement": "I agree",
  }), BASICS_HOST, NOW()).bank;
  const unmatched = refs.filter(r => r.info.kind !== "file" && !matchField(r.info, bank, "job-boards.greenhouse.io")).map(r => r.info.label);
  check("greenhouse form: with every basic saved, only the optional, essay and self-ID questions are left",
    JSON.stringify(unmatched) === JSON.stringify(["(Optional) Personal Preferences", "Why Anthropic?", "Additional Information", "Gender", "Are you Hispanic/Latino?", "Veteran Status"]),
    JSON.stringify(unmatched));
  frame.remove();
}

// ownText walks the text in place; it must read exactly what the old
// clone-and-delete version read, on every element of this page and on
// adversarial shapes.
function clonedOwnText(el: Element): string {
  const clone = el.cloneNode(true) as Element;
  clone.querySelectorAll(OWN_TEXT_SKIP).forEach(n => n.remove());
  return (clone.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, MAX_LABEL); // as clean() does
}

async function ownTextParity(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = `
    <label id="ot1">Name <input value="x"> <span>first</span><!-- a comment --></label>
    <button id="ot2">Press <b>me</b> <span aria-hidden="true">hidden</span></button>
    <div id="ot3">Q <select><option>one</option><option>two</option></select> <span aria-hidden="TRUE">kept: the value is case-sensitive</span>
      <div><textarea>t</textarea><p>deep <script>s()</script><style>.a{}</style>text</p></div></div>
    <fieldset id="ot4"><legend>Legend <em>here</em></legend><input type="radio"> Yes</fieldset>
    <span id="ot5" aria-hidden="true">root is hidden but is the element asked about</span>
    <div id="ot6"></div>
    <label id="ot7"><span class="icon"><svg viewBox="0 0 1 1"><title>SVGs not supported by this browser</title><text>SVGs not supported by this browser</text></svg></span>Race</label>
    <div id="ot8"><div class="label"><svg viewBox="0 0 1 1"><text>SVGs not supported by this browser</text></svg></div><p>Gender</p></div>`;
  document.body.appendChild(box);
  let mismatches = 0, compared = 0;
  const detail: string[] = [];
  for (const el of [...document.querySelectorAll("*")]) {
    compared++;
    const want = clonedOwnText(el), got = ownText(el);
    if (got !== want) {
      mismatches++;
      if (detail.length < 3) detail.push(`${el.localName}#${el.id}: got ${JSON.stringify(got.slice(0, 80))} want ${JSON.stringify(want.slice(0, 80))}`);
    }
  }
  check(`ownText matches the clone-based read on all ${compared} elements of the page`, mismatches === 0 && compared > 100, detail.join(" | "));
  check("ownText skips controls, options, scripts and aria-hidden parts", ownText(box.querySelector("#ot3")!) === "Q kept: the value is case-sensitive deep text", ownText(box.querySelector("#ot3")!));
  check("ownText reads an element that itself matches what it skips", ownText(box.querySelector("#ot2")!) === "Press me" && ownText(box.querySelector("#ot5")!) !== "");
  // Workable's icon fallback text was saved as the question of eight self-ID groups (bank, 2026-12-07); this markup is INFERRED.
  check("ownText leaves out an icon's svg text", ownText(box.querySelector("#ot7")!) === "Race", ownText(box.querySelector("#ot7")!));
  check("ownText: an element holding only an svg has no text", ownText(box.querySelector("#ot8 .label")!) === "", ownText(box.querySelector("#ot8 .label")!));
  box.remove();
}

// The per-job resume: a file input that reads as a resume gets the bound PDF through
// DataTransfer, outlined yellow; a cover letter or other attachment never does. The
// bytes are a generated PDF with a neutral name.
async function resumeAttach(): Promise<void> {
  const box = q<HTMLElement>(document, "#stress");
  const pdf = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
  const bound: ResumeFetch = { ok: true, name: "Resume_Test.pdf", bytes: pdf, pickedAt: "2026-10-19T12:00:00Z" };
  let asked = 0;
  const source = (r: ResumeFetch) => async () => { asked++; return r; };

  // The markup of job-boards.greenhouse.io's Resume/CV upload (test/fixtures/greenhouse-anthropic-2026-10.html),
  // beside a cover-letter upload and an "other attachments" one.
  box.innerHTML = `
    <div class="field-wrapper"><div role="group" aria-labelledby="ul-resume" class="file-upload"><div id="ul-resume" class="label upload-label">Resume/CV</div>
      <div><button type="button">Attach</button><label class="visually-hidden" for="resume">Attach</label><input id="resume" class="visually-hidden" type="file" accept=".pdf,.doc,.docx"></div></div></div>
    <div class="field-wrapper"><div role="group" aria-labelledby="ul-cover" class="file-upload"><div id="ul-cover" class="label upload-label">Cover Letter</div>
      <div><button type="button">Attach</button><label class="visually-hidden" for="cover_letter">Attach</label><input id="cover_letter" class="visually-hidden" type="file"></div></div></div>
    <div class="field"><label for="other-att">Other attachments</label><input id="other-att" type="file" name="other"></div>`;
  const res = q<HTMLInputElement>(box, "#resume"), cover = q<HTMLInputElement>(box, "#cover_letter"), other = q<HTMLInputElement>(box, "#other-att");
  let changes = 0, inputs = 0, coverEvents = 0;
  res.addEventListener("change", () => changes++);
  res.addEventListener("input", () => inputs++);
  for (const el of [cover, other]) for (const t of ["change", "input"]) el.addEventListener(t, () => coverEvents++);

  const refs = scanForm(box).refs;
  const rr = refs.find(r => r.els[0] === res);
  check("resume upload: labelled by its group (Resume/CV), not by its button (Attach)", rr?.info.label === "Resume/CV", JSON.stringify(refs.map(r => r.info.label)));

  const out = await fillAll(refs, emptyBank(), "x", { resume: source(bound) });
  const o = out[refs.indexOf(rr!)];
  check("resume upload: gets the bound PDF through DataTransfer", res.files?.length === 1 && res.files[0]!.name === "Resume_Test.pdf" &&
    res.files[0]!.size === pdf.length && res.files[0]!.type === "application/pdf", `${res.files?.length} ${res.files?.[0]?.name} ${res.files?.[0]?.size}`);
  check("resume upload: input and change fire once each, bubbling", changes === 1 && inputs === 1, `change ${changes} input ${inputs}`);
  check("resume upload: reported filled, for review", o?.filled === true && o.review === true, JSON.stringify(o));
  const group = res.closest<HTMLElement>("[role=group]")!;
  check("resume upload: the visible group is outlined yellow and says which file went in",
    group.getAttribute("data-vani-fill") === "review" && (group.getAttribute("data-vani-why") ?? "").includes("Resume_Test.pdf"), group.outerHTML.slice(0, 200));
  // 7060b74 (2026-11-08) made a Cover Letter file input "no_cover" when no letter is chosen for the job; any other
  // attachment stays "untouchable". Neither is filled, and neither is given the resume.
  const reasonOf = (el: HTMLElement) => out.find((_, i) => refs[i]!.els[0] === el)?.reason;
  check("cover letter and other attachments: never given the resume, no events",
    cover.files?.length === 0 && other.files?.length === 0 && coverEvents === 0 &&
    out.filter((_, i) => refs[i]!.els[0] === cover || refs[i]!.els[0] === other).every(x => !x.filled) &&
    reasonOf(cover) === "no_cover" && reasonOf(other) === "untouchable", JSON.stringify(out));
  check("the resume source is asked once per fill", asked === 1, String(asked));

  // A second fill does not replace a file already there, unless asked to overwrite.
  clearMarks();
  const again = await fillAll(scanForm(box).refs, emptyBank(), "x", { resume: source({ ...bound, name: "Resume_Other.pdf" }) });
  check("a resume already attached is left alone", res.files?.[0]?.name === "Resume_Test.pdf" && again.some(x => x.reason === "has_value"), JSON.stringify(again));
  await fillAll(scanForm(box).refs, emptyBank(), "x", { resume: source({ ...bound, name: "Resume_Other.pdf" }), overwrite: true });
  check("overwrite replaces it", res.files?.length === 1 && res.files[0]!.name === "Resume_Other.pdf", res.files?.[0]?.name ?? "none");

  // Nothing bound, or the app cannot be asked: a reason on the resume row, nothing attached, nothing counted.
  for (const [why, r] of [
    ["no resume chosen for this job", { ok: false, reason: "no_resume", detail: "no resume chosen for this job" }],
    ["the Mac app unreachable", { ok: false, reason: "resume_unavailable", detail: "the Vani Apply Mac app isn't reachable" }],
  ] as const) {
    box.querySelectorAll<HTMLInputElement>("input[type=file]").forEach(i => {
      i.value = "";
      // Some engines leave FileList in place after value = "". Assigning an empty list is what a real clear does.
      if ((i.files?.length ?? 0) > 0) i.files = new DataTransfer().files;
    });
    const got = await fillAll(scanForm(box).refs, emptyBank(), "x", { resume: source(r) });
    const row = got[scanForm(box).refs.findIndex(x => x.els[0] === res)];
    check(`${why}: a reason, not a skip, and not filled`, row?.filled === false && row.reason === r.reason && row.detail === r.detail && res.files?.length === 0, JSON.stringify(row));
  }

  // A page that refuses the file (its files setter does nothing) is caught by reading back.
  box.innerHTML = '<div class="field"><label for="rz">Resume</label><input id="rz" type="file" name="resume"></div>';
  const rz = q<HTMLInputElement>(box, "#rz");
  Object.defineProperty(rz, "files", { configurable: true, get: () => new DataTransfer().files, set: () => undefined });
  const refused = await fillAll(scanForm(box).refs, emptyBank(), "x", { resume: source(bound) });
  check("a page that drops the file: reported refused, not filled", refused[0]?.filled === false && refused[0].reason === "refused", JSON.stringify(refused[0]));

  // A form without a resume input never asks the Mac app for the file.
  asked = 0;
  box.innerHTML = '<div class="field"><label for="cl2">Cover letter</label><input id="cl2" type="file"></div><label for="t1">City</label><input id="t1">';
  await fillAll(scanForm(box).refs, emptyBank(), "x", { resume: source(bound) });
  check("no resume input: the resume is never fetched", asked === 0, String(asked));

  // Detached between the scan and the fill.
  box.innerHTML = '<div class="field"><label for="rd">CV</label><input id="rd" type="file"></div>';
  const dRefs = scanForm(box).refs;
  dRefs[0]!.els[0]!.remove();
  const det = await fillAll(dRefs, emptyBank(), "x", { resume: source(bound) });
  check("a resume input removed after the scan: detached", det[0]?.reason === "detached", JSON.stringify(det[0]));
  box.textContent = "";
  clearMarks();
}

// The sanitized real form (test/fixtures/greenhouse-anthropic-2026-10.html), loaded same-origin:
// its Resume/CV "Attach" input gets the bound PDF and nothing else changes.
async function greenhouseResumeFixture(): Promise<void> {
  const frame = document.createElement("iframe");
  frame.id = "fixture-gh-resume";
  frame.style.cssText = "width:100%;height:900px;border:1px solid #888";
  const loaded = new Promise<void>(r => frame.addEventListener("load", () => r(), { once: true }));
  frame.src = "fixtures/greenhouse-anthropic-2026-10.html";
  document.body.append(frame);
  await Promise.race([loaded, sleep(10_000)]);
  const d = frame.contentDocument;
  check("fixture: the Greenhouse form loaded", !!d?.getElementById("resume"), d ? d.title : "no document");
  if (!d) return;
  const pdf = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
  const refs = scanForm(d).refs;
  const before = refs.map(r => r.els.map(e => (e as HTMLInputElement).value ?? "").join("|"));
  const out = await fillAll(refs, emptyBank(), "job-boards.greenhouse.io", {
    resume: async () => ({ ok: true, name: "Resume_Test.pdf", bytes: pdf, pickedAt: "2026-10-19T12:00:00Z" }),
  });
  const attach = d.getElementById("resume") as HTMLInputElement;
  const i = refs.findIndex(r => r.els[0] === attach);
  check("fixture: the Attach input is read as Resume/CV", refs[i]?.info.label === "Resume/CV", JSON.stringify(refs[i]?.info));
  check("fixture: Attach holds the PDF and is reported filled for review",
    attach.files?.length === 1 && attach.files[0]!.name === "Resume_Test.pdf" && out[i]?.filled === true && out[i]?.review === true, JSON.stringify(out[i]));
  check("fixture: the outline is on the visible Resume/CV group",
    attach.closest("[role=group]")?.getAttribute("data-vani-fill") === "review", attach.closest("[role=group]")?.outerHTML.slice(0, 160) ?? "no group");
  const others = out.filter((o, j) => j !== i && o.filled);
  const changed = refs.filter((r, j) => j !== i && r.els.map(e => (e as HTMLInputElement).value ?? "").join("|") !== before[j]);
  check("fixture: with an empty bank, nothing but the resume is filled or changed", others.length === 0 && changed.length === 0,
    JSON.stringify({ others, changed: changed.map(r => r.info.label) }));
  check("fixture: every other file input is untouched", Array.from(d.querySelectorAll<HTMLInputElement>("input[type=file]")).every(f => f === attach || f.files?.length === 0));
  frame.remove();
}

async function greenhouseScraperFixture(): Promise<void> {
  const frame = document.createElement("iframe");
  frame.style.cssText = "width:900px;height:400px";
  frame.srcdoc = `<!doctype html>
    <meta charset=utf-8>
    <title>Jobs at Anthropic</title>
    <meta property="og:title" content="Anthropic">
    <div class="image-container"><img alt="Anthropic Logo" src="logo.png"></div>
    <h1 class="page-header">Open Roles</h1>
    <div class="job-posts">
      <div class="job-posts--table--department">
        <h3 class="section-header">AI Research & Engineering</h3>
        <table class="job-posts--table">
          <tbody>
            <tr class="job-post">
              <td class="cell">
                <a href="https://job-boards.greenhouse.io/anthropic/jobs/5183044008">
                  <p class="body body--medium">Anthropic Fellows Program, AI Safety & Security</p>
                  <p class="body body__secondary body--metadata">London, UK; San Francisco, CA</p>
                </a>
              </td>
            </tr>
            <tr class="job-post">
              <td class="cell">
                <a href="https://job-boards.greenhouse.io/anthropic/jobs/5183053008">
                  <p class="body body--medium">Anthropic Fellows Program, The Anthropic Institute (Economics & Policy)</p>
                  <p class="body body__secondary body--metadata">San Francisco, CA; Remote</p>
                </a>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>`;
  const boardLoaded = frameLoaded(frame);
  document.body.append(frame);
  await boardLoaded;
  const doc = loadedDocument(frame);
  if (!doc) {
    check("greenhouse board scraper: the board document loaded", false, "iframe document did not load");
    frame.remove();
    return;
  }
  const res = scrapePageJobs(doc, "job-boards.greenhouse.io");
  check("greenhouse board scraper: extracts both jobs", res.totalFound === 2, `got ${res.totalFound}`);
  check("greenhouse board scraper: company is Anthropic", res.jobs.every(j => j.company === "Anthropic"), res.jobs[0]?.company ?? "");
  check("greenhouse board scraper: clean title", res.jobs.some(j => j.title === "Anthropic Fellows Program, AI Safety & Security"), res.jobs.map(j => j.title).join("; "));
  check("greenhouse board scraper: policy role is kept", res.jobs.some(j => j.title.includes("Economics & Policy")), "policy role missing");
  frame.remove();
}

/**
 * Character limits in a real browser: a script's `.value =` is not held to maxlength and the browser does not call it
 * tooLong, so fill must refuse an over-long answer itself and the audit must count the value.
 */
async function fieldLimits(): Promise<void> {
  type Ref = Parameters<typeof fillRef>[0];
  const box = document.createElement("div");
  box.innerHTML = `<input id="fl-in" maxlength="5"><textarea id="fl-ta" maxlength="4"></textarea><input id="fl-no"><div id="fl-ce" contenteditable="true" maxlength="2"></div>`;
  document.body.appendChild(box);
  const inp = q<HTMLInputElement>(box, "#fl-in"), ta = q<HTMLTextAreaElement>(box, "#fl-ta"), none = q<HTMLInputElement>(box, "#fl-no"), ce = q<HTMLElement>(box, "#fl-ce");
  const fi = (label: string, kind: FieldInfo["kind"]): FieldInfo => ({ kind, label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] });
  const ref = (el: HTMLElement, label: string, kind: FieldInfo["kind"], widget: Ref["widget"] = "native"): Ref => ({ info: fi(label, kind), els: [el], widget, manual: "" });
  const answer = (key: string, value: string[]) => ({ key, labels: [], kind: "text" as const, value, sensitivity: "standard" as const, signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false });
  const m = (key: string, value: string[]) => ({ answer: answer(key, value), via: "label" as const, score: 0.9, value, review: false });
  const emoji = "\u{1F600}";

  const refs = [ref(inp, "fl in", "text"), ref(ta, "fl ta", "textarea"), ref(none, "fl none", "text"), ref(ce, "fl ce", "text", "contenteditable")];
  check("limits: the real maxLength property is what the guard reads", (inp as HTMLInputElement).maxLength === 5 && (none as HTMLInputElement).maxLength === -1);
  (inp as HTMLInputElement).value = "abcdefghij";
  check("limits: the browser lets a script write past maxlength and does not call it tooLong (why fill and the audit check themselves)",
    (inp as HTMLInputElement).value.length === 10 && !(inp as HTMLInputElement).validity.tooLong);
  const before = auditForm([refs[0]!]);
  check("limits: the audit reports a value written past its limit", before.missed.length === 1 && before.missed[0]!.reason === "too_long" && (inp as HTMLInputElement).value === "abcdefghij", JSON.stringify(before.missed));
  (inp as HTMLInputElement).value = "";

  const over = await fillRef(refs[0]!, m("a", ["abcdef"]));
  check("limits: an answer over maxlength is not written and the field is outlined yellow with the reason",
    !over.filled && over.reason === "too_long" && (inp as HTMLInputElement).value === "" && inp!.getAttribute("data-vani-fill") === "review" && (inp!.getAttribute("data-vani-why") ?? "").includes("allows 5"), JSON.stringify(over));
  const at = await fillRef(refs[0]!, m("a", ["abcde"]));
  check("limits: an answer exactly at maxlength is filled", at.filled && (inp as HTMLInputElement).value === "abcde");
  const pair = await fillRef(refs[1]!, m("b", [`abc${emoji}`]));
  check("limits: a surrogate pair counts as two, in a textarea", !pair.filled && pair.reason === "too_long" && (ta as HTMLTextAreaElement).value === "");
  const fits = await fillRef(refs[1]!, m("b", ["abéc"]));
  check("limits: a textarea at its limit is filled", fits.filled && (ta as HTMLTextAreaElement).value.length === 4);
  const free = await fillRef(refs[2]!, m("c", ["x".repeat(3000)]));
  check("limits: no maxlength, no limit", free.filled && (none as HTMLInputElement).value.length === 3000);
  const editable = await fillRef(refs[3]!, m("d", ["a much longer answer"]));
  check("limits: a contenteditable has no maxlength concept", editable.filled && ce!.textContent === "a much longer answer", JSON.stringify(editable));
  const draft = await insertDraft(ref(inp, "fl in", "text"), "a draft past the limit", { overwrite: true });
  check("limits: a draft past the limit is not inserted", !draft.filled && draft.reason === "too_long" && (inp as HTMLInputElement).value === "abcde");
  clearMarks();
  box.remove();
}

/** Waits follow the page (MutationObserver), and plain fields are filled before widgets, in a real browser. */
async function fillWaits(): Promise<void> {
  type Ref = Parameters<typeof fillRef>[0];
  const box = document.createElement("div");
  box.innerHTML = `<input id="fw-t" type="text"><button id="fw-b" role="combobox" aria-haspopup="listbox" aria-controls="fw-l">Select</button><div id="fw-l" role="listbox"></div>`;
  document.body.appendChild(box);
  const btn = q<HTMLButtonElement>(box, "#fw-b"), list = q<HTMLElement>(box, "#fw-l"), txt = q<HTMLInputElement>(box, "#fw-t");
  let renderedAt = 0, chosenAt = 0;
  btn.addEventListener("click", () => setTimeout(() => {
    renderedAt = performance.now();
    list.innerHTML = `<div role="option">Yes</div><div role="option">No</div>`;
    for (const o of Array.from(list.children)) o.addEventListener("click", () => { chosenAt = performance.now(); btn.textContent = o.textContent; });
  }, 30));
  const fi = (label: string, kind: FieldInfo["kind"]): FieldInfo => ({ kind, label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] });
  const refs: Ref[] = [
    { info: fi("Relocate fw", "select"), els: [btn], widget: "combobox", manual: "" },
    { info: fi("City fw", "text"), els: [txt], widget: "native", manual: "" },
  ];
  const answer = (key: string, value: string[]) => ({ key, labels: [], kind: "text" as const, value, sensitivity: "standard" as const, signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false });
  const m = (key: string, value: string[]) => ({ answer: answer(key, value), via: "label" as const, score: 0.9, value, review: false });
  const matches = new Map([[refs[0]!, m("relocate", ["Yes"])], [refs[1]!, m("city", ["Oslo"])]]);
  let btnSeenWhenTextFilled: string | null = null;
  txt.addEventListener("input", () => { btnSeenWhenTextFilled = btn.textContent; });
  const t0 = performance.now();
  const out = await fillAll(refs, emptyBank(), "x.example", { matches });
  const done = performance.now();
  const took = done - t0;
  // Headless Chrome throttles page timers by hundreds of ms, and by different amounts per timer, so
  // total time says little. What the fill controls is how soon it acts once the options exist: the
  // old code polled every 25 ms behind a 500 ms open wait and a 600 ms verdict wait. It is read at the click on the
  // option, not at the end of fillAll: in a hidden tab (headless Chrome's page is one) a pass ends with one bounded
  // wait that its writes are confirmed in (fill.ts confirmLate), which is not the fill being slow to act.
  const afterRender = renderedAt > 0 && chosenAt > 0 ? chosenAt - renderedAt : Infinity;
  check("fill waits: outcomes come back in the original field order", out[0]?.label === "Relocate fw" && out[1]?.label === "City fw", JSON.stringify(out));
  check("fill waits: a list that renders 30 ms after the click is chosen, and the plain field is filled first", out.every(o => o.filled) && btn.textContent === "Yes" && txt.value === "Oslo" && btnSeenWhenTextFilled === "Select", `${JSON.stringify(out)} btn ${btn.textContent} seen ${btnSeenWhenTextFilled}`);
  check("fill waits: the fill acts on the options as soon as they render", afterRender < 150, `${Math.round(afterRender)} ms after render (${Math.round(took)} ms in all)`);
  box.remove();
}

// A state list that exists only 40 ms after the country is typed in: round 2 of the fill finds and fills it.
async function dependentFields(): Promise<void> {
  const tpl = document.createElement("div");
  tpl.innerHTML = `<label for="dpt-c">Country dp</label><input id="dpt-c" type="text" value="Germany"><label for="dpt-s">State dp</label><select id="dpt-s"><option value="">Select</option><option selected>Bavaria</option><option>Hesse</option></select>`;
  document.body.appendChild(tpl);
  const bank = learn(tpl);
  tpl.remove();

  const box = document.createElement("div");
  box.innerHTML = `<label for="dp-c">Country dp</label><input id="dp-c" type="text"><div id="dp-slot"></div>`;
  document.body.appendChild(box);
  const slot = q<HTMLElement>(box, "#dp-slot");
  q<HTMLInputElement>(box, "#dp-c").addEventListener("input", () => setTimeout(() => {
    slot.innerHTML = `<label for="dp-s">State dp</label><select id="dp-s"><option value="">Select</option><option>Bavaria</option><option>Hesse</option></select>`;
  }, 40));
  const observe = (onChange: () => void): (() => void) => {
    const mo = new MutationObserver(onChange);
    mo.observe(box, { childList: true, subtree: true }); // this form only: the rest of the test page keeps moving
    return () => mo.disconnect();
  };
  const seen: number[] = [];
  const t0 = performance.now();
  const out = await runRounds<ReturnType<typeof scanForm>["refs"][number], Awaited<ReturnType<typeof fillAll>>[number]>({
    scan: () => scanForm(box).refs,
    fill: (refs, round) => { seen.push(round); return fillAll(refs, bank, "x.example", { overwrite: false }); },
    settle: ms => waitForQuiet(observe, 250, ms),
    now: () => performance.now(),
  });
  const took = performance.now() - t0;
  const state = box.querySelector<HTMLSelectElement>("#dp-s");
  check("rounds: the state list that appeared after the country was filled in round 2", seen.join() === "1,2" && state?.value === "Bavaria", `rounds ${seen.join()} state ${state?.value} ${JSON.stringify(out)}`);
  check("rounds: the country is filled once and counted once", out.filter(o => o.filled).length === 2, JSON.stringify(out));
  check("rounds: a settled page finishes within the 6 s budget", took < 6000, `${Math.round(took)} ms`);
  box.remove();
}

// The same, inside a real open shadow root: a document-level observer never hears the state list arrive, observers on the scan's roots do.
async function dependentFieldsInShadow(): Promise<void> {
  const tpl = document.createElement("div");
  tpl.innerHTML = `<label for="dps-c">Country dps</label><input id="dps-c" type="text" value="Germany"><label for="dps-s">State dps</label><select id="dps-s"><option value="">Select</option><option selected>Bavaria</option><option>Hesse</option></select>`;
  document.body.appendChild(tpl);
  const bank = learn(tpl);
  tpl.remove();

  const host = document.createElement("div");
  document.body.appendChild(host);
  const sr = host.attachShadow({ mode: "open" });
  sr.innerHTML = `<label for="dps-c">Country dps</label><input id="dps-c" type="text"><div id="dps-slot"></div>`;
  q<HTMLInputElement>(sr, "#dps-c").addEventListener("input", () => setTimeout(() => {
    q<HTMLElement>(sr, "#dps-slot").innerHTML = `<label for="dps-s">State dps</label><select id="dps-s"><option value="">Select</option><option>Bavaria</option><option>Hesse</option></select>`;
  }, 40));
  let docHeard = 0;
  const docOnly = new MutationObserver(() => { docHeard++; });
  docOnly.observe(host, { childList: true, subtree: true }); // what the old settle watched: the light tree, not the shadow root
  let roots: readonly Node[] = [];
  const seen: number[] = [];
  const out = await runRounds<ReturnType<typeof scanForm>["refs"][number], Awaited<ReturnType<typeof fillAll>>[number]>({
    scan: () => { const s = scanForm(host); roots = s.roots; return s.refs; },
    fill: (refs, round) => { seen.push(round); return fillAll(refs, bank, "x.example", { overwrite: false }); },
    settle: ms => waitForQuiet(onChange => observeRoots(roots, onChange), 250, ms),
    now: () => performance.now(),
  });
  docOnly.disconnect();
  const state = sr.getElementById("dps-s") as HTMLSelectElement | null;
  check("shadow rounds: the scan walked the shadow root", roots.includes(sr), `${roots.length} roots`);
  check("shadow rounds: a document-level observer never heard the shadow insertion", docHeard === 0, `heard ${docHeard}`);
  check("shadow rounds: the state list added inside the shadow root was filled in round 2", seen.join() === "1,2" && state?.value === "Bavaria", `rounds ${seen.join()} state ${state?.value} ${JSON.stringify(out)}`);
  host.remove();
}

/** A per-row save records the value. A later flush must not send it again while the bank read is still empty. */
async function oneFieldSave(): Promise<void> {
  const box = document.createElement("form");
  box.innerHTML = `<div class="field"><label for="ns-co">Current company</label><input id="ns-co" name="ns-company"></div>`;
  document.body.append(box);
  const input = document.getElementById("ns-co") as HTMLInputElement;
  const companyIn = (batches: FieldInfo[][]): string[] =>
    batches.flat().filter(f => f.label === "Current company").map(f => f.value.join("|"));
  const open = () => {
    const sent: FieldInfo[][] = [];
    const t = createTracker({
      doc: document,
      host: "boards.example",
      getBank: async () => emptyBank(),
      send: async fields => {
        sent.push(fields.map(f => ({ ...f, value: [...f.value] })));
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 };
      },
    });
    return { sent, t };
  };
  const field = (): FieldInfo | undefined => scanForm(box).refs.find(r => r.info.label === "Current company")?.info;
  try {
    input.value = "Initech";
    const saved = field();
    check("one-field save: the company field scans", saved?.value.join() === "Initech", JSON.stringify(saved));
    if (!saved) return;
    const same = open();
    try {
      same.t.noteSent(saved, false);
      const first = await same.t.flush("saved", true);
      check(
        "one-field save: a stale empty bank does not send the saved value again",
        companyIn(same.sent).length === 0 && (first?.unchanged ?? 0) > 0,
        `company ${companyIn(same.sent).join(",")} unchanged ${first?.unchanged ?? "none"}`,
      );
      input.value = "Northwind";
      await same.t.flush("saved", true);
      check("one-field save: a new value is sent once", companyIn(same.sent).join(",") === "Northwind", companyIn(same.sent).join(","));
    } finally {
      same.t.dispose();
    }

    input.value = "Initech";
    const other = open();
    try {
      const live = field();
      if (!live) { check("one-field save: the company field is still on the page", false); return; }
      other.t.noteSent({ ...live, value: ["Other"] }, false);
      await other.t.flush("saved", true);
      check("one-field save: noting a different value does not hide the page", companyIn(other.sent).join(",") === "Initech", companyIn(other.sent).join(","));
    } finally {
      other.t.dispose();
    }

    input.value = "Initech";
    const blank = open();
    try {
      const live = field();
      if (!live) { check("one-field save: the company field is still on the page", false); return; }
      blank.t.noteSent({ ...live, value: ["  "] }, false);
      await blank.t.flush("saved", true);
      check("one-field save: an empty note does not hide the answer", companyIn(blank.sent).join(",") === "Initech", companyIn(blank.sent).join(","));
    } finally {
      blank.t.dispose();
    }
  } finally {
    box.remove();
  }
}

/**
 * What Fill wrote, undo, the write check and the live maxlength, on real controls: a field Fill filled reads `filledBy` until the
 * person edits it, a capture carries it, `readRefValue` is exactly what the scan reads on every widget of this page, a controlled
 * input that reverts a write is not reported filled, and Undo puts back only what Fill wrote.
 */
async function provenanceAndUndo(): Promise<void> {
  const box = document.createElement("form");
  box.innerHTML = `
    <div class="field"><label for="pv-n">Pv nickname</label><input id="pv-n" name="pv-name"></div>
    <div class="field"><label for="pv-c">Years of Rust</label><input id="pv-c" name="pv-yrs" maxlength="3"></div>
    <div class="field"><label for="pv-t">About you</label><textarea id="pv-t" name="pv-about" maxlength="300"></textarea></div>
    <div class="field"><label for="pv-num">Shoe size</label><input id="pv-num" type="number" maxlength="2"></div>
    <div class="field"><label for="pv-s">Pv tone</label><select id="pv-s" name="pv-sel"><option value="">Select</option><option>Formal</option><option>Casual</option></select></div>
    <fieldset><legend>Remote only</legend><label><input type="radio" name="pv-r" value="1"> Yes</label><label><input type="radio" name="pv-r" value="0"> No</label></fieldset>
    <div class="field"><label><input type="checkbox" name="pv-cb"> I accept the pv terms</label></div>`;
  document.body.append(box);
  const input = (id: string) => box.querySelector(`#${id}`) as HTMLInputElement;
  const bank = (rows: Array<[string, string[]]>): Bank => {
    const b = emptyBank();
    for (const [key, value] of rows) b.answers[key] = { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false };
    return b;
  };
  const saved = bank([["pv nickname", ["Sam"]], ["years of rust", ["7"]], ["about you", ["I build things."]], ["pv tone", ["Casual"]], ["remote only", ["No"]], ["i accept the pv terms", ["yes"]]]);
  const refs = () => scanForm(box).refs;
  const by = (label: string) => refs().find(r => r.info.label === label);
  try {
    const before = refs();
    const limit = (label: string) => before.find(r => r.info.label === label)?.info.maxChars;
    check("maxChars: the live maxlength of a text input and a textarea, none for a number input or no limit", limit("Years of Rust") === 3 && limit("About you") === 300 && limit("Shoe size") === undefined && limit("Pv nickname") === undefined, before.map(r => `${r.info.label}:${r.info.maxChars}`).join(" "));
    input("pv-c").setAttribute("maxlength", "9");
    check("maxChars: a limit the page changes after render is read again", by("Years of Rust")?.info.maxChars === 9);
    input("pv-c").setAttribute("maxlength", "3");

    const parity = scanForm(document).refs.filter(r => !sameValues(readRefValue(r), r.info.value));
    check("readRefValue equals the scan's value on every field of the whole test page", parity.length === 0, parity.map(r => `${r.info.label}: ${JSON.stringify(readRefValue(r))} vs ${JSON.stringify(r.info.value)}`).join(" | "));

    beginFill();
    const out = await fillAll(refs(), saved, "x.example", { overwrite: true });
    check("provenance: Fill filled the page's fields", out.filter(o => o.filled).length === 6, JSON.stringify(out.map(o => [o.label, o.filled, o.reason])));
    check("provenance: every field Fill wrote reads filledBy with its answer key", ["Pv nickname", "Years of Rust", "About you", "Pv tone", "Remote only", "I accept the pv terms"].every(l => by(l)?.info.filledBy?.key === l.toLowerCase()), refs().map(r => `${r.info.label}:${JSON.stringify(r.info.filledBy)}`).join(" "));
    check("provenance: a field Fill did not write has none", by("Shoe size")?.info.filledBy === undefined);
    check("parity still holds on filled widgets (radio group, select, checkbox)", scanForm(box).refs.every(r => sameValues(readRefValue(r), r.info.value)));

    const sent: FieldInfo[] = [];
    const t = createTracker({ doc: document, host: "x.example", getBank: async () => emptyBank(), send: async f => { sent.push(...f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; } });
    try {
      await t.flush("saved", true);
      const name = sent.find(f => f.label === "Pv nickname");
      check("provenance: a capture of an untouched fill carries filledBy", name?.filledBy?.key === "pv nickname" && name.filledBy.review === false, JSON.stringify(name));
      sent.length = 0;
      input("pv-n").value = "Sammy";
      await t.flush("saved", true);
      const edited = sent.find(f => f.label === "Pv nickname");
      check("provenance: an edit removes it, however small, and the edited value is what is sent", edited !== undefined && edited.filledBy === undefined && edited.value.join() === "Sammy", JSON.stringify(edited));
    } finally {
      t.dispose();
    }

    const rep = await undoFill();
    check("undo: puts the fields back, and not the one the person edited", rep.restored === 5 && rep.edited === 1 && input("pv-c").value === "" && (box.querySelector("#pv-t") as HTMLTextAreaElement).value === "" && (box.querySelector("#pv-s") as HTMLSelectElement).value === "" && input("pv-n").value === "Sammy", JSON.stringify(rep));
    check("undo: radio and checkbox are back to unchecked", !(box.querySelector("input[name=pv-r][value='0']") as HTMLInputElement).checked && !(box.querySelector("input[name=pv-cb]") as HTMLInputElement).checked);
    check("undo: outlines and records are gone for the restored, the edited keeps its outline", by("Years of Rust")?.info.filledBy === undefined && input("pv-c").getAttribute("data-vani-fill") === null && input("pv-n").getAttribute("data-vani-fill") !== null);
    clearMarks(box);

    // A controlled input: takes the write, and puts its own (empty) state back a moment later.
    const ctl = input("pv-n");
    ctl.value = "";
    let writes = 0;
    const revert = () => { writes++; queueMicrotask(() => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(ctl, ""); }); };
    ctl.addEventListener("input", revert);
    const lost = await fillRef(by("Pv nickname")!, { answer: saved.answers["pv nickname"]!, via: "label", score: 1, value: ["Sam"], review: false });
    check("write-verify: a control that reverts every write is never reported filled", lost.filled === false && lost.reason === "manual" && lost.detail === "the page did not keep the value" && ctl.value === "" && writes === 2, JSON.stringify({ lost, writes }));
    ctl.removeEventListener("input", revert);
    let first = true;
    const revertOnce = (e: Event) => { if (first && (e as InputEvent).inputType !== "insertText") { first = false; queueMicrotask(() => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(ctl, ""); }); } };
    ctl.addEventListener("input", revertOnce);
    const kept = await fillRef(by("Pv nickname")!, { answer: saved.answers["pv nickname"]!, via: "label", score: 1, value: ["Sam"], review: false });
    check("write-verify: a revert of the first write is retried once, as typing, and kept", kept.filled === true && ctl.value === "Sam", JSON.stringify({ kept, value: ctl.value }));
    ctl.removeEventListener("input", revertOnce);
  } finally {
    box.remove();
    clearMarks(document);
  }
}

/**
 * Fill's own clicks and execCommand make the browser fire trusted input/change events. In a real Chrome, with the tracker's real
 * trust test, a capture made right after Fill returns, or while its pass still runs, sends what Fill ticked and picked tagged
 * filledBy, never as the person's own answer; and what Undo unticks is not learned as the person's "no".
 */
async function fillOwnTrustedEvents(): Promise<void> {
  const host = "x.example";
  const saved = emptyBank();
  for (const [key, value] of [["willing to relocate", ["yes"]], ["remote only", ["No"]], ["ft city", ["Springfield"]], ["ft about", ["Builds things."]]] as Array<[string, string[]]>) saved.answers[key] = { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false };
  const LABELS = ["Willing to relocate", "Remote only"];
  for (const phase of ["after Fill returns", "while the pass runs"] as const) {
    const box = document.createElement("form");
    box.innerHTML = `
      <div class="field"><label><input type="checkbox" name="ft-cb"> Willing to relocate</label></div>
      <fieldset><legend>Remote only</legend><label><input type="radio" name="ft-r" value="1"> Yes</label><label><input type="radio" name="ft-r" value="0"> No</label></fieldset>
      <div class="field"><label for="ft-c">Ft city</label><input id="ft-c" name="ft-city"></div>
      <div class="field"><label for="ft-a">Ft about</label><div id="ft-a" contenteditable="true" role="textbox" aria-labelledby="ft-al"></div><span id="ft-al">Ft about</span></div>`;
    document.body.append(box);
    const cb = box.querySelector("input[name=ft-cb]") as HTMLInputElement;
    const trusted: string[] = [];
    const note = (e: Event) => { if (e.isTrusted) trusted.push(e.type); };
    for (const t of ["input", "change"]) cb.addEventListener(t, note);
    const sent: FieldInfo[] = [];
    // The real trust test (the page's other checks pass trust to every event a script makes): only a browser-fired event counts.
    const t = createRealTracker({ doc: document, host, getBank: async () => emptyBank(), send: async f => { sent.push(...f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; } });
    const own = () => sent.filter(f => LABELS.includes(f.label) && f.filledBy === undefined).map(f => `${f.label}=${f.value.join(",")}`);
    try {
      beginFill();
      let done = false;
      const pass = fillAll(scanForm(box).refs, saved, host, { overwrite: true }).then(o => { done = true; return o; });
      if (phase === "while the pass runs") {
        await new Promise<void>(resolve => {
          if (cb.checked || done) { resolve(); return; }
          const onChange = () => resolve();
          cb.addEventListener("change", onChange, { once: true });
          const poll = () => {
            if (cb.checked || done) { cb.removeEventListener("change", onChange); resolve(); return; }
            setTimeout(poll, 5);
          };
          setTimeout(poll, 5);
        });
        const during = !done;
        await t.flush("route change");
        check(`fill's trusted events (${phase}): the capture ran inside the pass, after its click`, during && cb.checked, JSON.stringify({ during, checked: cb.checked }));
      }
      const out = await pass;
      check(`fill's trusted events (${phase}): Fill ticked the box and picked the radio`, LABELS.every(l => out.some(o => o.label === l && o.filled)), JSON.stringify(out.map(o => [o.label, o.filled, o.reason])));
      await t.flush("route change");
      check(`fill's trusted events (${phase}): the browser fired them trusted`, trusted.includes("change"), trusted.join(","));
      check(`fill's trusted events (${phase}): a capture sends Fill's tick and pick with filledBy, never as the person's own`, own().length === 0, JSON.stringify(sent.map(f => [f.label, f.value, f.filledBy?.key ?? null])));
      sent.length = 0;
      const rep = await undoFill();
      await new Promise(r => setTimeout(r, 300)); // past the tracker's commit delay
      await t.flush("route change");
      check(`fill's trusted events (${phase}): what Undo unticks is not learned as the person's answer`, rep.restored >= 2 && !cb.checked && own().length === 0, JSON.stringify({ rep, sent: sent.map(f => [f.label, f.value, f.filledBy?.key ?? null]) }));
    } finally {
      t.dispose();
      box.remove();
      clearMarks(document);
    }
  }
}

async function platformAgnosticUploadWidgets(): Promise<void> {
  const pdf = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
  const resumeSource = async (): Promise<ResumeFetch> => ({ ok: true, name: "Resume_Test.pdf", bytes: pdf, pickedAt: "2026-12-09T12:00:00Z" });
  const coverSource = async () => ({ ok: true as const, name: "Cover_Test.pdf", bytes: pdf, body: "", pickedAt: "2026-12-09T12:00:00Z", hasPDF: true });

  // 1. Greenhouse fixture with real .visually-hidden CSS (1x1 clipped, display:none, visibility:hidden)
  {
    const frame = document.createElement("iframe");
    frame.style.cssText = "width:900px;height:600px";
    const loaded = frameLoaded(frame);
    const html = await (await fetch("fixtures/greenhouse-anthropic-2026-10.html")).text();
    frame.srcdoc = `<!doctype html><meta charset=utf-8><style>
      .visually-hidden { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0; }
    </style><body>${html}</body>`;
    document.body.append(frame);
    await loaded;
    const d = loadedDocument(frame);
    if (d) {
      const inp = d.getElementById("resume") as HTMLInputElement;
      for (const [mode, apply] of [
        ["visually-hidden CSS", () => { inp.style.cssText = ""; }],
        ["display:none", () => { inp.style.cssText = "display:none"; }],
        ["visibility:hidden", () => { inp.style.cssText = "visibility:hidden"; }],
        ["aria-hidden + tabindex=-1", () => { inp.style.cssText = "display:none"; inp.setAttribute("aria-hidden", "true"); inp.tabIndex = -1; }],
      ] as const) {
        apply();
        const refs = scanForm(d).refs;
        const found = refs.find(r => r.els[0] === inp);
        check(`upload widgets (Greenhouse ${mode}): #resume scanned as file labelled Resume/CV`,
          found?.info.kind === "file" && found.info.label === "Resume/CV", JSON.stringify(found?.info));
      }
      inp.style.cssText = "display:none";
      const out = await fillAll(scanForm(d).refs, emptyBank(), "job-boards.greenhouse.io", { resume: resumeSource });
      const group = inp.closest<HTMLElement>("[role=group]");
      check("upload widgets (Greenhouse hidden): attachResume attaches PDF and outlines visible group",
        inp.files?.length === 1 && out.some(o => o.label === "Resume/CV" && o.filled) && group?.getAttribute("data-vani-fill") === "review",
        `${inp.files?.length} ${group?.getAttribute("data-vani-fill")}`);
      inp.files = new DataTransfer().files;
      noteFileChange({ target: inp, isTrusted: true } as unknown as Event);
    } else {
      check("upload widgets (Greenhouse): iframe loaded", false);
    }
    frame.remove();
  }

  // 2. Ashby, Lever, iCIMS, SuccessFactors + auditForm + autofill parser exclusion + negative guardrails
  const box = document.createElement("div");
  box.id = "ats-uploads";
  box.innerHTML = `
    <style>
      #ats-uploads .sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0,0,0,0); }
      #ats-uploads .dropzone { border: 1px dashed #666; padding: 12px; margin: 6px 0; }
    </style>
    <div id="ashby-section">
      <div class="field">
        <div class="label">Autofill from resume</div>
        <div class="dropzone" id="ashby-autofill-box" role="button" tabindex="0">
          Drag and drop your resume here to autofill
          <input id="ashby-autofill" type="file" style="display:none" aria-hidden="true" tabindex="-1">
        </div>
      </div>
      <div class="field">
        <div class="label">Resume</div>
        <div class="ashby-upload-widget" id="ashby-resume-box">
          <button type="button">Upload File</button>
          <input id="ashby-resume" type="file" required style="display:none" aria-hidden="true" tabindex="-1">
        </div>
      </div>
      <div class="field">
        <div class="label">Cover Letter</div>
        <div class="dropzone" id="ashby-cover-box" role="button" tabindex="0">
          Drag and drop your cover letter here
          <input id="ashby-cover" type="file" style="display:none" aria-hidden="true" tabindex="-1">
        </div>
      </div>
    </div>
    <div id="lever-section">
      <div class="field">
        <a class="application-file-input" id="lever-resume-box" href="#">
          <span>Attach Resume/CV</span>
          <input id="lever-resume" name="resume" type="file" required style="visibility:hidden">
        </a>
      </div>
      <div class="field">
        <label class="lever-portfolio-btn" id="lever-portfolio-box">
          Attach Portfolio
          <input id="lever-portfolio" name="portfolio" type="file" required style="display:none">
        </label>
      </div>
    </div>
    <div id="icims-section">
      <div class="field">
        <label for="icims-resume" id="icims-resume-label">Resume</label>
        <div class="icims-upload" id="icims-resume-box">
          <button type="button">Upload from Computer</button>
          <input id="icims-resume" type="file" required style="visibility:hidden">
        </div>
      </div>
    </div>
    <div id="sf-section">
      <div class="field">
        <div class="label">Resume / CV</div>
        <div class="sf-upload" id="sf-resume-box">
          <button type="button" aria-label="Upload Resume">Browse</button>
          <input id="sf-resume" type="file" required style="display:none" aria-hidden="true" tabindex="-1">
        </div>
      </div>
    </div>
    <!-- Negative cases: must NEVER be scanned or flagged by auditForm -->
    <div id="closed-modal" style="display:none">
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-modal" type="file" required style="display:none"></div>
    </div>
    <div id="inactive-tab" role="tabpanel" hidden>
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-tab" type="file" required style="display:none"></div>
    </div>
    <div id="vis-hidden-sec" style="visibility:hidden">
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-vishid" type="file" required style="visibility:hidden"></div>
    </div>
    <div id="aria-hidden-sec" aria-hidden="true">
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-aria" type="file" required class="sr-only"></div>
    </div>
    <div id="inert-sec" inert>
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-inert" type="file" required style="display:none"></div>
    </div>
    <fieldset id="disabled-fs" disabled>
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-fs" type="file" required style="display:none"></div>
    </fieldset>
    <div id="disabled-input-wrap">
      <div class="field"><div class="label">Resume</div><button type="button">Upload</button><input id="neg-disabled" type="file" required disabled style="display:none"></div>
    </div>
    <div id="multi-file-wrap">
      <div><button type="button">Upload</button><input id="multi-ok" type="file" style="display:none"></div>
      <input id="neg-sibling" type="file" required style="display:none">
    </div>
    <form id="form-boundary-wrap">
      <button type="button">Upload</button>
      <input id="neg-form" type="file" required style="display:none">
    </form>
  `;
  document.body.append(box);
  // This page is one origin and path for every section, and formaudit remembers an upload per page by field identity:
  // earlier sections' attaches to a field named or id'd "resume" (resumeAttach, the Greenhouse cases above) would read
  // lever-resume as attached.
  // These widgets are a fresh page's, so start from no remembered uploads (as ashbyform-runner's mount() does).
  resetUploadedFields();

  try {
    const refs = scanForm(box).refs;
    const ids = refs.map(r => r.els[0]!.id);
    for (const want of ["ashby-resume", "ashby-cover", "lever-resume", "lever-portfolio", "icims-resume", "sf-resume"]) {
      check(`upload widgets: ${want} is discovered by scanForm`, ids.includes(want), ids.join(","));
    }
    for (const ban of ["neg-modal", "neg-tab", "neg-vishid", "neg-aria", "neg-inert", "neg-fs", "neg-disabled", "neg-sibling", "neg-form"]) {
      check(`upload widgets: ${ban} is excluded from scanForm`, !ids.includes(ban), ids.join(","));
    }

    // Strict capture mode must not surface display:none / visibility:hidden file inputs
    const strictIds = scanForm(box, { strict: true }).refs.map(r => r.els[0]!.id);
    check("upload widgets: capture mode (strict:true) still excludes hidden file inputs",
      !strictIds.includes("ashby-resume") && !strictIds.includes("lever-resume") && !strictIds.includes("sf-resume"),
      strictIds.join(","));

    // Pre-fill auditForm flags all required hidden file inputs as unattached_file, with zero false positives from negative cases
    const beforeAudit = auditForm(refs);
    const unattachedIds = beforeAudit.missed.filter(m => m.reason === "unattached_file").map(m => refs[m.refIndex]!.els[0]!.id).sort();
    check("upload widgets: auditForm flags required hidden file inputs as unattached_file",
      JSON.stringify(unattachedIds) === JSON.stringify(["ashby-resume", "icims-resume", "lever-portfolio", "lever-resume", "sf-resume"]),
      JSON.stringify(unattachedIds));

    // Fill attaches resume & cover letter, outlines visible widget containers (not hidden inputs), and never touches autofill or portfolio
    await fillAll(refs, emptyBank(), "jobs.ashbyhq.com", { resume: resumeSource, cover: coverSource });
    const autofillInp = q<HTMLInputElement>(box, "#ashby-autofill");
    const ashbyRes = q<HTMLInputElement>(box, "#ashby-resume");
    const ashbyCov = q<HTMLInputElement>(box, "#ashby-cover");
    const leverRes = q<HTMLInputElement>(box, "#lever-resume");
    const leverPort = q<HTMLInputElement>(box, "#lever-portfolio");
    const icimsRes = q<HTMLInputElement>(box, "#icims-resume");
    const sfRes = q<HTMLInputElement>(box, "#sf-resume");

    check("upload widgets: autofill-from-resume and portfolio inputs are never given the resume",
      autofillInp.files?.length === 0 && leverPort.files?.length === 0,
      `autofill=${autofillInp.files?.length} portfolio=${leverPort.files?.length}`);
    check("upload widgets: resume and cover letter attached across Ashby, Lever, iCIMS, SuccessFactors",
      ashbyRes.files?.length === 1 && ashbyCov.files?.length === 1 && leverRes.files?.length === 1 && icimsRes.files?.length === 1 && sfRes.files?.length === 1,
      JSON.stringify([ashbyRes.files?.length, ashbyCov.files?.length, leverRes.files?.length, icimsRes.files?.length, sfRes.files?.length]));
    check("upload widgets: fill highlighter outlines visible upload containers, not invisible inputs",
      q<HTMLElement>(box, "#ashby-resume-box").getAttribute("data-vani-fill") === "review" &&
      q<HTMLElement>(box, "#ashby-cover-box").getAttribute("data-vani-fill") === "review" &&
      q<HTMLElement>(box, "#lever-resume-box").getAttribute("data-vani-fill") === "review" &&
      q<HTMLElement>(box, "#sf-resume-box").getAttribute("data-vani-fill") === "review" &&
      !ashbyRes.hasAttribute("data-vani-fill") && !leverRes.hasAttribute("data-vani-fill") && !sfRes.hasAttribute("data-vani-fill"),
      JSON.stringify([
        q<HTMLElement>(box, "#ashby-resume-box").getAttribute("data-vani-fill"),
        q<HTMLElement>(box, "#lever-resume-box").getAttribute("data-vani-fill"),
        q<HTMLElement>(box, "#sf-resume-box").getAttribute("data-vani-fill"),
      ]));

    // After attachResume, only lever-portfolio remains unattached; after trusted user file change, it clears too
    const midAudit = auditForm(refs);
    const midIds = midAudit.missed.filter(m => m.reason === "unattached_file").map(m => refs[m.refIndex]!.els[0]!.id);
    check("upload widgets: auditForm clears unattached_file for attached resumes",
      JSON.stringify(midIds) === JSON.stringify(["lever-portfolio"]), JSON.stringify(midIds));

    const dt = new DataTransfer();
    dt.items.add(new File([pdf], "Portfolio_Test.pdf", { type: "application/pdf" }));
    leverPort.files = dt.files;
    noteFileChange({ target: leverPort, isTrusted: true } as unknown as Event);
    leverPort.files = new DataTransfer().files; // simulate widget clearing the input after upload
    const afterAudit = auditForm(refs);
    check("upload widgets: auditForm clears unattached_file after trusted user file change",
      !afterAudit.fileMissing && afterAudit.missed.filter(m => m.reason === "unattached_file").length === 0,
      JSON.stringify(afterAudit.missed));
  } finally {
    clearMarks(box);
    box.remove();
  }
}

async function ariaPressedButtons(): Promise<void> {
  const box = document.createElement("div");
  box.id = "aria-pressed-test";
  box.innerHTML = `
    <fieldset id="ap-spons-fs" aria-required="true">
      <legend>Will you require visa sponsorship?</legend>
      <button type="button" id="ap-yes" aria-pressed="false">Yes</button>
      <button type="button" id="ap-no" aria-pressed="false">No</button>
    </fieldset>
    <div class="field">
      <label>Work arrangement preference</label>
      <div id="ap-work-grp" role="group" aria-required="true">
        <span role="button" tabindex="0" id="ap-remote" aria-pressed="false">Remote</span>
        <span role="button" tabindex="0" id="ap-hybrid" aria-pressed="false">Hybrid</span>
        <span role="button" tabindex="0" id="ap-onsite" aria-pressed="false">On-site</span>
      </div>
    </div>
    <div class="field">
      <label>Relocation open?</label>
      <div class="btn-row">
        <button type="button" id="ap-reloc-yes" aria-pressed="true">Yes</button>
        <button type="button" id="ap-reloc-no" aria-pressed="false">No</button>
      </div>
    </div>
    <div class="field">
      <button type="button" id="ap-solo" aria-pressed="false">Receive job alerts</button>
    </div>
    <div class="field">
      <button type="button" id="ap-plain">Plain Helper Button</button>
    </div>
  `;
  document.body.appendChild(box);
  // Wire realistic click handlers (async toggle for ap-spons to verify waitFor within 400ms).
  const sponsBtns = [q<HTMLButtonElement>(box, "#ap-yes"), q<HTMLButtonElement>(box, "#ap-no")];
  for (const b of sponsBtns) {
    b.addEventListener("click", () => {
      setTimeout(() => {
        for (const o of sponsBtns) o.setAttribute("aria-pressed", o === b ? "true" : "false");
      }, 20);
    });
  }
  const workBtns = [q<HTMLElement>(box, "#ap-remote"), q<HTMLElement>(box, "#ap-hybrid"), q<HTMLElement>(box, "#ap-onsite")];
  for (const b of workBtns) {
    b.addEventListener("click", () => {
      for (const o of workBtns) o.setAttribute("aria-pressed", o === b ? "true" : "false");
    });
  }
  let relocClicks = 0;
  const relocBtns = [q<HTMLButtonElement>(box, "#ap-reloc-yes"), q<HTMLButtonElement>(box, "#ap-reloc-no")];
  for (const b of relocBtns) {
    b.addEventListener("click", () => {
      relocClicks++;
      for (const o of relocBtns) o.setAttribute("aria-pressed", o === b ? "true" : "false");
    });
  }
  const soloBtn = q<HTMLButtonElement>(box, "#ap-solo");
  soloBtn.addEventListener("click", () => {
    soloBtn.setAttribute("aria-pressed", soloBtn.getAttribute("aria-pressed") === "true" ? "false" : "true");
  });

  try {
    const refs = scanForm(box).refs;
    check("aria-pressed: scans 3 radio groups + 1 standalone checkbox, skips plain button",
      refs.length === 4, `got ${refs.length}: ${refs.map(r => `${r.widget}:${r.info.label}`).join(" | ")}`);

    const spons = refs.find(r => r.info.label === "Will you require visa sponsorship?");
    const work = refs.find(r => r.info.label === "Work arrangement preference");
    const reloc = refs.find(r => r.info.label === "Relocation open?");
    const solo = refs.find(r => r.info.label === "Receive job alerts");

    check("aria-pressed: fieldset button group is aria-radio with options and required",
      spons?.widget === "aria-radio" && spons.info.kind === "radio" && spons.info.required === true && spons.info.options.join("|") === "Yes|No" && spons.info.value.length === 0,
      JSON.stringify(spons?.info));
    check("aria-pressed: role=group [role=button] group is aria-radio",
      work?.widget === "aria-radio" && work.info.options.join("|") === "Remote|Hybrid|On-site" && work.info.required === true,
      JSON.stringify(work?.info));
    check("aria-pressed: direct parent button group reads pressed value",
      reloc?.widget === "aria-radio" && reloc.info.value.join("|") === "Yes" && sameValues(readRefValue(reloc), reloc.info.value),
      JSON.stringify(reloc?.info));
    check("aria-pressed: standalone button maps to aria-checkbox",
      solo?.widget === "aria-checkbox" && solo.info.kind === "checkbox" && solo.info.value.join("|") === "no" && sameValues(readRefValue(solo), solo.info.value),
      JSON.stringify(solo?.info));

    // Suggest automatically supports unanswered aria-pressed aria-radio groups (non-personal questions).
    check("aria-pressed: askableChoice accepts unanswered aria-radio group",
      askableChoice(work!)?.join("|") === "Remote|Hybrid|On-site" && askableChoice(reloc!) === null,
      JSON.stringify({ work: askableChoice(work!), reloc: askableChoice(reloc!) }));

    // Audit before fill: 2 required unselected groups -> empty_required.
    const auditBefore = auditForm(refs);
    check("aria-pressed: auditForm counts totalFields and flags unanswered required groups",
      auditBefore.totalFields === 4 && auditBefore.missedCount === 2 && !auditBefore.isReadyToSubmit && auditBefore.missed.every(m => m.reason === "empty_required"),
      JSON.stringify(auditBefore));

    // Autofill aria-pressed radio groups & standalone toggle button.
    const bank = mergeCapture(emptyBank(), [
      { ...spons!.info, value: ["No"] },
      { ...work!.info, value: ["Hybrid"] },
      { ...reloc!.info, value: ["Yes"] },
      { ...solo!.info, value: ["yes"] },
    ], "jobs.ashbyhq.com", NOW()).bank;
    beginFill();
    const res = await fillAll(refs, bank, "jobs.ashbyhq.com");
    const byL = new Map(res.map(r => [r.label, r]));
    check("aria-pressed: fillAll clicks async aria-pressed button and confirms aria-pressed=true",
      byL.get("Will you require visa sponsorship?")?.filled === true && q(box, "#ap-no").getAttribute("aria-pressed") === "true" && readRefValue(spons!).join("|") === "No",
      JSON.stringify(byL.get("Will you require visa sponsorship?")));
    check("aria-pressed: fillAll fills [role=button][aria-pressed] group",
      byL.get("Work arrangement preference")?.filled === true && q(box, "#ap-hybrid").getAttribute("aria-pressed") === "true",
      JSON.stringify(byL.get("Work arrangement preference")));
    check("aria-pressed: fillAll skips already-pressed radio group without toggling it",
      byL.get("Relocation open?")?.reason === "has_value" && relocClicks === 0,
      JSON.stringify({ r: byL.get("Relocation open?"), relocClicks }));
    check("aria-pressed: fillAll toggles standalone aria-pressed checkbox",
      byL.get("Receive job alerts")?.filled === true && soloBtn.getAttribute("aria-pressed") === "true" && readRefValue(solo!).join("|") === "yes",
      JSON.stringify(byL.get("Receive job alerts")));

    // Audit after fill: all required groups answered -> ready to submit.
    const auditAfter = auditForm(scanForm(box).refs);
    check("aria-pressed: auditForm reports ready after filling required groups",
      auditAfter.totalFields === 4 && auditAfter.missedCount === 0 && auditAfter.isReadyToSubmit,
      JSON.stringify(auditAfter));

    // Undo restores standalone aria-pressed checkbox back to false.
    await undoFill();
    check("aria-pressed: undoFill restores standalone aria-pressed checkbox",
      soloBtn.getAttribute("aria-pressed") === "false",
      `aria-pressed=${soloBtn.getAttribute("aria-pressed")}`);

    // Tracker captures manual clicks on aria-pressed buttons and ignores plain buttons.
    let mem = emptyBank();
    let flushes = 0;
    let lastSent: FieldInfo[] = [];
    const tr = createTracker({
      doc: document,
      host: "jobs.ashbyhq.com",
      getBank: async () => mem,
      send: async fields => {
        flushes++;
        lastSent = fields;
        const { bank: b, ...counts } = mergeCapture(mem, fields, "jobs.ashbyhq.com", NOW());
        mem = b;
        return counts;
      },
    });
    const pendingBefore = tr.pendingCount();
    q<HTMLButtonElement>(box, "#ap-plain").click();
    await sleep(220);
    check("aria-pressed: clicking unrelated plain button does not add pending capture",
      tr.pendingCount() === pendingBefore, `before=${pendingBefore} after=${tr.pendingCount()}`);

    q<HTMLButtonElement>(box, "#ap-yes").click();
    await sleep(220);
    check("aria-pressed: clicking button[aria-pressed] records pending capture",
      tr.pendingCount() > pendingBefore, `pending=${tr.pendingCount()}`);
    await tr.flush("manual-check");
    check("aria-pressed: flush saves clicked aria-pressed answer",
      flushes >= 1 && mem.answers["will you require visa sponsorship"]?.value.join("|") === "Yes",
      JSON.stringify({ flushes, lastSent, keys: Object.keys(mem.answers) }));
    tr.dispose();
  } finally {
    clearMarks(box);
    box.remove();
  }
}

async function ariaPressedGrouping(): Promise<void> {
  const box = document.createElement("div");
  box.id = "aria-pressed-grouping";
  box.innerHTML = `
    <fieldset id="apg-fs">
      <legend>Team preferences</legend>
      <div class="row"><span>Open to on-call?</span>
        <button type="button" id="apg-call-yes" aria-pressed="false">Yes</button>
        <button type="button" id="apg-call-no" aria-pressed="false">No</button>
      </div>
      <div class="row"><span>Open to travel?</span>
        <button type="button" id="apg-travel-yes" aria-pressed="true">Yes</button>
        <button type="button" id="apg-travel-no" aria-pressed="false">No</button>
      </div>
    </fieldset>
    <form id="apg-form" onsubmit="return false">
      <div class="row"><span>Newsletter format</span>
        <button id="apg-sub-a" aria-pressed="false">Weekly</button>
        <button id="apg-sub-b" aria-pressed="false">Monthly</button>
      </div>
    </form>
  `;
  document.body.appendChild(box);
  let submits = 0;
  q<HTMLFormElement>(box, "#apg-form").addEventListener("submit", e => { submits++; e.preventDefault(); });
  try {
    const refs = scanForm(box).refs;
    const groups = refs.filter(r => r.widget === "aria-radio");
    check("aria-pressed grouping: a fieldset holding two question rows is two choice fields, not one",
      groups.length === 2 && groups.every(g => g.els.length === 2) && groups.some(g => g.info.value.join("|") === "Yes") && groups.some(g => g.info.value.length === 0) &&
        JSON.stringify(groups.map(g => g.info.label)) === JSON.stringify(["Open to on-call?", "Open to travel?"]),
      refs.map(r => `${r.widget}:${r.info.label}:${r.info.options.join("/")}=${r.info.value.join("/")}`).join(" | "));
    const form = q(box, "#apg-form");
    check("aria-pressed grouping: a type-less <button aria-pressed> in a form (a submit button) is never a choice field",
      !refs.some(r => r.els.some(e => form.contains(e))) && submits === 0,
      refs.map(r => `${r.widget}:${r.info.label}`).join(" | "));
  } finally {
    box.remove();
  }
}

function makePortalBasicsBank(): Bank {
  return mergeCapture(emptyBank(), basicsFields({
    first: "Test",
    last: "Applicant",
    email: "applicant@example.invalid",
    phone: "+1 555 555 0100",
    city: "Testville",
    country: "United States",
    linkedin: "https://www.linkedin.com/in/test-applicant",
    github: "https://github.com/test-applicant",
    website: "https://example.invalid",
    "visa-sponsorship": "No",
    "open-to-relocation": "Yes",
  }), BASICS_HOST, NOW()).bank;
}

function makeFixtureResumeSource(): () => Promise<ResumeFetch> {
  const pdf = new TextEncoder().encode("%PDF-1.4\n%neutral portal fixture pdf\n%%EOF\n");
  return async () => ({ ok: true, name: "Resume_Test.pdf", bytes: pdf, pickedAt: "2026-12-11T12:00:00Z" });
}

async function loadFixtureFrame(relPath: string): Promise<{ frame: HTMLIFrameElement; doc: Document | null }> {
  const frame = document.createElement("iframe");
  frame.style.cssText = "width:960px;height:700px";
  const loaded = frameLoaded(frame);
  frame.src = relPath;
  document.body.append(frame);
  await loaded;
  return { frame, doc: loadedDocument(frame) };
}

async function leverFixture(): Promise<void> {
  const { frame, doc } = await loadFixtureFrame("fixtures/lever-acme-2026-12.html");
  if (!doc) {
    check("lever fixture: iframe document loaded", false, "no document");
    frame.remove();
    return;
  }
  try {
    const portal = detectPortal(doc, "https://jobs.lever.co/acme/1234/apply");
    check("lever fixture: detectPortal identifies Lever apply form",
      portal.id === "lever" && portal.isATS && !portal.isJobBoard, JSON.stringify(portal));

    const refs = scanForm(doc).refs;
    const labels = refs.map(r => r.info.label);
    check("lever fixture: scanForm discovers all 13 form fields with labels",
      refs.length === 13 && !labels.includes(""), `${refs.length}: ${labels.join(" | ")}`);

    await fillAll(refs, makePortalBasicsBank(), "jobs.lever.co", { resume: makeFixtureResumeSource() });
    const resume = doc.getElementById("resume-upload-input") as HTMLInputElement;
    const fn = doc.getElementById("lever-first-name") as HTMLInputElement;
    const ln = doc.getElementById("lever-last-name") as HTMLInputElement;
    const em = doc.getElementById("lever-email") as HTMLInputElement;
    const li = doc.getElementById("lever-linkedin") as HTMLInputElement;
    const gh = doc.getElementById("lever-github") as HTMLInputElement;
    const reloc = doc.getElementById("lever-relocate") as HTMLSelectElement;
    const sponsNo = doc.querySelector<HTMLInputElement>("input[name='cards[spons][field0]'][value='No']");
    const why = doc.getElementById("lever-why") as HTMLTextAreaElement;
    const gender = doc.getElementById("lever-gender") as HTMLSelectElement;

    check("lever fixture: fillAll populates contact, links, work-auth, and attaches resume",
      fn.value === "Test" && ln.value === "Applicant" && em.value === "applicant@example.invalid" &&
      li.value === "https://www.linkedin.com/in/test-applicant" && gh.value === "https://github.com/test-applicant" &&
      reloc.value === "Yes" && sponsNo?.checked === true && resume.files?.length === 1,
      JSON.stringify({ fn: fn.value, ln: ln.value, em: em.value, li: li.value, gh: gh.value, reloc: reloc.value, sponsNo: sponsNo?.checked, files: resume.files?.length }));
    check("lever fixture: motivation essay and self-ID stay untouched",
      why.value === "" && gender.value === "", JSON.stringify({ why: why.value, gender: gender.value }));
    check("lever fixture: auditForm clears unattached_file after resume attach",
      auditForm(refs).missed.filter(m => m.reason === "unattached_file").length === 0);
  } finally {
    clearMarks(doc);
    frame.remove();
  }
}

async function ashbyFixture(): Promise<void> {
  const { frame, doc } = await loadFixtureFrame("fixtures/ashby-acme-2026-12.html");
  if (!doc) {
    check("ashby fixture: iframe document loaded", false, "no document");
    frame.remove();
    return;
  }
  try {
    // Lightweight widget stubs for Ashby's React combobox and ARIA radiogroup.
    const combo = doc.getElementById("ashby-country") as HTMLInputElement;
    const list = doc.getElementById("ashby-country-list") as HTMLElement;
    const singleVal = doc.getElementById("ashby-country-value") as HTMLElement;
    const countries = ["United States", "Canada", "United Kingdom"];
    const renderOptions = (query: string) => {
      list.innerHTML = "";
      for (const c of countries.filter(x => x.toLowerCase().includes(query.toLowerCase()))) {
        const opt = doc.createElement("div");
        opt.setAttribute("role", "option");
        opt.textContent = c;
        opt.addEventListener("click", () => {
          singleVal.textContent = c;
          combo.value = "";
          combo.setAttribute("aria-expanded", "false");
          list.hidden = true;
        });
        list.append(opt);
      }
      list.hidden = false;
      combo.setAttribute("aria-expanded", "true");
    };
    combo.addEventListener("focus", () => renderOptions(combo.value));
    combo.addEventListener("click", () => renderOptions(combo.value));
    combo.addEventListener("input", () => renderOptions(combo.value));
    for (const radio of Array.from(doc.querySelectorAll<HTMLElement>("[role=radiogroup] [role=radio]"))) {
      radio.addEventListener("click", () => {
        const group = radio.closest("[role=radiogroup]");
        group?.querySelectorAll("[role=radio]").forEach(r => r.setAttribute("aria-checked", "false"));
        radio.setAttribute("aria-checked", "true");
      });
    }

    const portal = detectPortal(doc, "https://jobs.ashbyhq.com/acme/1234/application");
    check("ashby fixture: detectPortal identifies Ashby apply form",
      portal.id === "ashby" && portal.isATS && !portal.isJobBoard, JSON.stringify(portal));

    const refs = scanForm(doc).refs;
    const labels = refs.map(r => r.info.label);
    check("ashby fixture: scanForm discovers all fields with clean labels",
      refs.length >= 10 && !labels.includes(""), `${refs.length}: ${labels.join(" | ")}`);

    await fillAll(refs, makePortalBasicsBank(), "jobs.ashbyhq.com", { resume: makeFixtureResumeSource() });
    const autofill = doc.getElementById("ashby-autofill") as HTMLInputElement;
    const resume = doc.getElementById("_systemfield_resume") as HTMLInputElement;
    const fn = doc.getElementById("_systemfield_first_name") as HTMLInputElement;
    const ln = doc.getElementById("_systemfield_last_name") as HTMLInputElement;
    const em = doc.getElementById("_systemfield_email") as HTMLInputElement;
    const li = doc.getElementById("ashby-linkedin") as HTMLInputElement;
    const sponsNo = Array.from(doc.querySelectorAll<HTMLElement>("[role=radiogroup] [role=radio]")).find(r => r.textContent?.trim() === "No");
    const why = doc.getElementById("ashby-why") as HTMLTextAreaElement;
    const gender = doc.getElementById("ashby-gender") as HTMLSelectElement;

    check("ashby fixture: fillAll populates contact, combobox, ARIA radiogroup, and real resume",
      fn.value === "Test" && ln.value === "Applicant" && em.value === "applicant@example.invalid" &&
      li.value === "https://www.linkedin.com/in/test-applicant" && singleVal.textContent === "United States" &&
      sponsNo?.getAttribute("aria-checked") === "true" && resume.files?.length === 1,
      JSON.stringify({ fn: fn.value, ln: ln.value, em: em.value, country: singleVal.textContent, sponsNo: sponsNo?.getAttribute("aria-checked"), files: resume.files?.length }));
    check("ashby fixture: autofill-from-resume dropzone is never given the resume",
      autofill.files?.length === 0, `autofill files=${autofill.files?.length}`);
    check("ashby fixture: motivation essay and self-ID stay untouched",
      why.value === "" && gender.value === "", JSON.stringify({ why: why.value, gender: gender.value }));
  } finally {
    clearMarks(doc);
    frame.remove();
  }
}

async function icimsFixture(): Promise<void> {
  const { frame, doc } = await loadFixtureFrame("fixtures/icims-acme-2026-12.html");
  if (!doc) {
    check("icims fixture: iframe document loaded", false, "no document");
    frame.remove();
    return;
  }
  try {
    const portal = detectPortal(doc, "https://careers-acme.icims.com/jobs/1234/candidate");
    check("icims fixture: detectPortal identifies iCIMS candidate form",
      portal.id === "icims" && portal.isATS && !portal.isJobBoard, JSON.stringify(portal));

    const refs = scanForm(doc).refs;
    const labels = refs.map(r => r.info.label);
    check("icims fixture: scanForm discovers all 10 form fields with labels",
      refs.length === 10 && !labels.includes(""), `${refs.length}: ${labels.join(" | ")}`);

    await fillAll(refs, makePortalBasicsBank(), "careers-acme.icims.com", { resume: makeFixtureResumeSource() });
    const resume = doc.getElementById("icims_resume") as HTMLInputElement;
    const fn = doc.getElementById("rcf_first_name") as HTMLInputElement;
    const ln = doc.getElementById("rcf_last_name") as HTMLInputElement;
    const em = doc.getElementById("rcf_email") as HTMLInputElement;
    const city = doc.getElementById("rcf_city") as HTMLInputElement;
    const spons = doc.getElementById("rcf_spons") as HTMLSelectElement;
    const reloc = doc.getElementById("rcf_reloc") as HTMLSelectElement;
    const why = doc.getElementById("rcf_why") as HTMLTextAreaElement;

    check("icims fixture: fillAll populates contact, city, work-auth, and attaches resume",
      fn.value === "Test" && ln.value === "Applicant" && em.value === "applicant@example.invalid" &&
      city.value === "Testville" && spons.value === "No" && reloc.value === "Yes" && resume.files?.length === 1,
      JSON.stringify({ fn: fn.value, ln: ln.value, em: em.value, city: city.value, spons: spons.value, reloc: reloc.value, files: resume.files?.length }));
    check("icims fixture: motivation essay stays untouched", why.value === "", why.value);
  } finally {
    clearMarks(doc);
    frame.remove();
  }
}

async function successFactorsFixture(): Promise<void> {
  const { frame, doc } = await loadFixtureFrame("fixtures/successfactors-acme-2026-12.html");
  if (!doc) {
    check("successfactors fixture: iframe document loaded", false, "no document");
    frame.remove();
    return;
  }
  try {
    const portal = detectPortal(doc, "https://career4.successfactors.com/career?career_ns=job_application&career_job_req_id=9001");
    check("successfactors fixture: detectPortal identifies SAP SuccessFactors apply form",
      portal.id === "successfactors" && portal.isATS && !portal.isJobBoard, JSON.stringify(portal));

    const refs = scanForm(doc).refs;
    const labels = refs.map(r => r.info.label);
    check("successfactors fixture: scanForm discovers all 10 form fields with labels",
      refs.length === 10 && !labels.includes(""), `${refs.length}: ${labels.join(" | ")}`);

    await fillAll(refs, makePortalBasicsBank(), "career4.successfactors.com", { resume: makeFixtureResumeSource() });
    const resume = doc.getElementById("sf_resume") as HTMLInputElement;
    const fn = doc.getElementById("sf_first_name") as HTMLInputElement;
    const ln = doc.getElementById("sf_last_name") as HTMLInputElement;
    const em = doc.getElementById("sf_email") as HTMLInputElement;
    const country = doc.getElementById("sf_country") as HTMLSelectElement;
    const sponsNo = doc.querySelector<HTMLInputElement>("input[name='sponsorship'][value='No']");
    const reloc = doc.getElementById("sf_reloc") as HTMLSelectElement;
    const why = doc.getElementById("sf_why") as HTMLTextAreaElement;

    check("successfactors fixture: fillAll populates profile, country, work-auth, and attaches resume",
      fn.value === "Test" && ln.value === "Applicant" && em.value === "applicant@example.invalid" &&
      country.value === "United States" && sponsNo?.checked === true && reloc.value === "Yes" && resume.files?.length === 1,
      JSON.stringify({ fn: fn.value, ln: ln.value, em: em.value, country: country.value, sponsNo: sponsNo?.checked, reloc: reloc.value, files: resume.files?.length }));
    check("successfactors fixture: motivation essay stays untouched", why.value === "", why.value);
  } finally {
    clearMarks(doc);
    frame.remove();
  }
}

/** Real-browser verification of all four silent-overwrite paths: async reverts, write snapshots, Round 2 recovery, and shadow/document unmount tracking. */
async function silentOverwrites(): Promise<void> {
  const box = document.createElement("div");
  box.innerHTML = `
    <label for="so-sel">Department</label>
    <select id="so-sel" name="dept"><option value="">Select</option><option value="eng">Engineering</option></select>
    <fieldset><legend>Authorized</legend>
      <label><input type="radio" name="so-auth" value="Yes">Yes</label>
      <label><input type="radio" name="so-auth" value="No">No</label>
    </fieldset>
    <label for="so-ce">Summary</label>
    <div id="so-ce" contenteditable="true" role="textbox" aria-label="Summary"></div>
    <label for="so-draft">Cover Note</label>
    <textarea id="so-draft"></textarea>
    <label for="so-city">City</label>
    <input id="so-city" name="so_city" type="text">
    <label for="so-country">Country</label>
    <input id="so-country" name="so_country" type="text">
    <div id="so-shadow-host"></div>
  `;
  document.body.appendChild(box);
  const shadow = q<HTMLElement>(box, "#so-shadow-host").attachShadow({ mode: "open" });
  shadow.innerHTML = `<label for="so-sh-in">Shadow Field</label><input id="so-sh-in" name="sh_field" type="text">`;

  const sel = q<HTMLSelectElement>(box, "#so-sel");
  const radioYes = q<HTMLInputElement>(box, "input[name=so-auth][value=Yes]");
  const ce = q<HTMLElement>(box, "#so-ce");
  const draftTa = q<HTMLTextAreaElement>(box, "#so-draft");
  const city = q<HTMLInputElement>(box, "#so-city");
  const country = q<HTMLInputElement>(box, "#so-country");

  // Path 1: microtask / next-frame reverts on select, radio group, contenteditable, and insertDraft.
  sel.addEventListener("change", () => { queueMicrotask(() => { sel.value = ""; }); });
  radioYes.addEventListener("click", () => { queueMicrotask(() => { radioYes.checked = false; }); });
  ce.addEventListener("input", () => { queueMicrotask(() => { ce.textContent = ""; }); });
  draftTa.addEventListener("input", () => { queueMicrotask(() => { draftTa.value = ""; }); });

  const refs1 = scanForm(box).refs;
  const selRef = refs1.find(r => r.els[0] === sel)!;
  const radioRef = refs1.find(r => r.els.includes(radioYes))!;
  const ceRef = refs1.find(r => r.els[0] === ce)!;
  const draftRef = refs1.find(r => r.els[0] === draftTa)!;

  const selOut = await fillRef(selRef, { answer: { key: "dept", labels: [], kind: "select", value: ["Engineering"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "", review: false }, via: "label", score: 1, value: ["Engineering"], review: false });
  const radioOut = await fillRef(radioRef, { answer: { key: "auth", labels: [], kind: "radio", value: ["Yes"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "", review: false }, via: "label", score: 1, value: ["Yes"], review: false });
  const ceOut = await fillRef(ceRef, { answer: { key: "summary", labels: [], kind: "textarea", value: ["Draft bio"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "", review: false }, via: "label", score: 1, value: ["Draft bio"], review: false });
  const draftOut = await insertDraft(draftRef, "Cover letter text");
  check("silent overwrites: async drivers detect microtask reverts and return filled: false",
    !selOut.filled && !radioOut.filled && !ceOut.filled && !draftOut.filled && draftTa.getAttribute("data-vani-draft") === null,
    JSON.stringify({ selOut, radioOut, ceOut, draftOut }));

  // Path 2 & 3: cross-field reset during fillAll produces writeStatus === "changed" and Round 2 recovers it.
  let countryResets = 0;
  country.addEventListener("input", () => {
    if (countryResets++ === 0) city.value = "";
  });
  const mkMatch = (key: string, val: string) => ({
    answer: { key, labels: [], kind: "text" as const, value: [val], sensitivity: "standard" as const, signatures: [], uses: 1, fills: 0, updatedAt: "", review: false },
    via: "label" as const, score: 1, value: [val], review: false,
  });
  clearMarks();
  const scan0 = scanForm(box);
  beginFill(scan0.roots);
  observeWriteRoots(scan0.roots);
  const roundLabels: string[][] = [];
  await runRounds({
    scan: () => scanForm(box).refs.filter(r => r.els[0] === city || r.els[0] === country),
    fill: async refs => {
      roundLabels.push(refs.map(r => r.info.label));
      const matches = new Map(refs.map(r => [r, r.els[0] === city ? mkMatch("city", "Testville") : mkMatch("country", "Testland")]));
      return fillAll(refs, emptyBank(), "portal.example", { matches });
    },
    settle: async () => { await new Promise(r => setTimeout(r, 10)); },
    now: () => performance.now(),
  });
  check("silent overwrites: cross-field reset triggers Round 2 recovery and holds",
    roundLabels.length === 2 && roundLabels[1]!.includes("City") && city.value === "Testville" && writeStatus(city, ["Testville"]) === "held",
    JSON.stringify({ roundLabels, city: city.value, country: country.value }));

  // Path 4: unmounting a filled control inside an open shadow root triggers observer and blocks decideSubmit.
  const shRef = scanForm(box).refs.find(r => r.els[0]?.id === "so-sh-in")!;
  await fillRef(shRef, mkMatch("shadow", "Kept"));
  shRef.els[0]!.remove();
  await new Promise<void>(r => queueMicrotask(r));
  const writesAfterUnmount = evaluateWrites(scanForm(box).refs);
  const dec = decideSubmit({ armed: true, missed: 0, finals: ["Submit"], writes: writesAfterUnmount, cover: "absent", unconfirmed: false });
  check("silent overwrites: unmounted shadow-root filled control fails readback and blocks decideSubmit",
    writesAfterUnmount.some(w => w.label === "Shadow Field" && !w.held) && !dec.click && dec.code === "readback",
    JSON.stringify({ writesAfterUnmount, dec }));

  clearMarks();
  box.remove();
}

async function main(): Promise<void> {
  for (const [name, fn] of [
    ["resume attach", resumeAttach],
    ["own text", ownTextParity],
    ["core", core],
    ["aria", ariaWidgets],
    ["workday", workday],
    ["workday labels", workdayLabels],
    ["hex id labels", hexIdLabels],
    ["split date legends", splitDateLegends],
    ["announced split dates", splitDateAnnouncements],
    ["workday date widgets", workdayDateWidgets],
    ["panel trust", panelTrust],
    ["shadow+frames", shadowAndFrames],
    ["repeated", repeated],
    ["tracking", tracking],
    ["one-field save", oneFieldSave],
    ["adversarial", adversarial],
    ["live help", liveHelp],
    ["multi-select", multiSelect],
    ["dates", dates],
    ["typeahead", typeahead],
    ["by meaning", byMeaning],
    ["once per page", oncePerPage],
    ["fail-closed capture", failClosedCapture],
    ["hostile page", hostilePage],
    ["w3badv provenance", w3badvProvenance],
    ["submit signal", submitSignal],
    ["not questions", notQuestions],
    ["dial picker", dialPicker],
    ["greenhouse fixture", greenhouseFixture],
    ["greenhouse resume", greenhouseResumeFixture],
    ["greenhouse scraper", greenhouseScraperFixture],
    ["field limits", fieldLimits],
    ["fill waits", fillWaits],
    ["provenance and undo", provenanceAndUndo],
    ["fill's own trusted events", fillOwnTrustedEvents],
    ["dependent fields", dependentFields],
    ["dependent fields in a shadow root", dependentFieldsInShadow],
    ["platform-agnostic upload widgets", platformAgnosticUploadWidgets],
    ["aria-pressed buttons", ariaPressedButtons],
    ["aria-pressed grouping", ariaPressedGrouping],
    ["lever fixture", leverFixture],
    ["ashby fixture", ashbyFixture],
    ["icims fixture", icimsFixture],
    ["successfactors fixture", successFactorsFixture],
    ["silent overwrites", silentOverwrites],
  ] as const) {
    try { await fn(); } catch (e) { check(`${name} crashed`, false, e instanceof Error ? `${e.message}\n${e.stack}` : String(e)); }
  }
  check("nothing in the whole run submitted a form or pressed a submit button", anySubmit === 0 && submitClicks === 0 && submits === 0, `submit ${anySubmit} clicks ${submitClicks}`);
  const total = lines.length;
  (document.getElementById("results") as HTMLElement).textContent = `${failed ? "FAIL" : "PASS"} ${total - failed}/${total}\n` + lines.join("\n");
  document.title = `${failed ? "FAIL" : "PASS"} ${total - failed}/${total}`;
}

void main();
