// In-browser checks for the synthetic Ashby application harness (test/ashbyform.html).
// Drives real scanForm, fillAll, undoFill, auditForm, and detectPortal against Ashby React comboboxes,
// multi-select pill inputs, hidden file uploads (with autofill-parser exclusion), and negative visibility guardrails.
// Writes PASS/FAIL lines into #results and sets document.title. Every value is synthetic.
import { mergeCapture } from "../src/bank";
import { scanForm } from "../src/extract";
import { beginFill, fillAll, undoFill } from "../src/fill";
import { auditForm, resetUploadedFields } from "../src/formaudit";
import { detectPortal } from "../src/portal";
import { isResumeField, type ResumeFetch } from "../src/resume";
import { createSearchMemo } from "../src/searchmemo";
import { emptyBank, type FieldInfo, type FieldKind } from "../src/types";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const J = (v: unknown): string => JSON.stringify(v);
const sleep = (ms: number) => new Promise<void>(r => setTimeout(r, ms));
const page = window as unknown as { __log: string[]; __mount(mode: string): void };
// Each mode is an independent page. formaudit remembers Vani's attaches per page by field identity (name "resume"), and
// undo does not forget them, so a remount would read the clean mode's upload as already attached (holdsFile: has_value).
// Reset at the mode boundary only, never between an upload and its audit.
const mount = (mode: string): void => { resetUploadedFields(); page.__mount(mode); };

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral ashby test resume\n%%EOF\n");
const goodResume: ResumeFetch = { ok: true, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
const resumeSource = () => async (): Promise<ResumeFetch> => goodResume;

const field = (kind: FieldKind, label: string, name: string, value: string[], autocomplete = ""): FieldInfo => ({
  kind, label, name, autocomplete, automationId: "", options: [], required: false, value,
});

function testBank() {
  return mergeCapture(emptyBank(), [
    field("text", "Full Name", "full_name", ["Test Applicant"], "name"),
    field("email", "Email", "email", ["applicant@example.invalid"], "email"),
    field("tel", "Phone", "phone", ["555-0100"], "tel"),
    field("select", "Work Location Preference", "work_location", ["Remote - US"]),
    field("select", "Technical Skills", "technical_skills", ["TypeScript", "Go"]),
  ], "jobs.ashbyhq.com", new Date()).bank;
}

const singleValue = (): string => (document.querySelector("#ashby-loc-vc .select__single-value")?.textContent ?? "").trim();
const pillValues = (): string[] => [...document.querySelectorAll("#ashby-skills-vc .select__multi-value__label")].map(n => (n.textContent ?? "").trim());

async function main(): Promise<void> {
  const bank = testBank();

  // --- Mode: clean ---
  mount("clean");
  const portal = detectPortal(document, "https://jobs.ashbyhq.com/examplecloud/abc-123/application");
  check("portal: detects Ashby application form (not job board)", portal.id === "ashby" && portal.isATS && !portal.isJobBoard, J(portal));

  const scan = scanForm(document);
  const ids = scan.refs.map(r => r.els[0]?.id ?? "");
  check("guardrail: hidden tabpanel and aria-hidden containers are never scanned",
    !ids.includes("ashby-neg-tab-file") && !ids.includes("ashby-neg-tab-text") && !ids.includes("ashby-neg-aria-file"), J(ids));

  const locRef = scan.refs.find(r => r.els[0]?.id === "ashby-loc");
  const skillsRef = scan.refs.find(r => r.els[0]?.id === "ashby-skills");
  check("scan: React combobox and multi-select pill input are recognized as combobox (single and multi)",
    locRef?.widget === "combobox" && locRef.info.multi !== true &&
    skillsRef?.widget === "combobox" && skillsRef.info.multi === true,
    J({ loc: locRef?.info, skills: skillsRef?.info }));

  const autofillInput = document.getElementById("ashby-autofill") as HTMLInputElement;
  const resumeInput = document.getElementById("ashby-resume") as HTMLInputElement;
  const fileRefs = scan.refs.filter(r => r.info.kind === "file");
  check("scan: Autofill-from-resume parser box is excluded from isResumeField while Resume is included",
    fileRefs.some(r => r.els[0] === resumeInput && isResumeField(r.info)) &&
    !fileRefs.some(r => r.els[0] === autofillInput && isResumeField(r.info)),
    J(fileRefs.map(r => [r.els[0]?.id, r.info.label, isResumeField(r.info)])));

  const beforeAudit = auditForm(scan.refs);
  check("audit (before fill): flags missing required fields and unattached resume, never hidden guardrails",
    !beforeAudit.isReadyToSubmit && beforeAudit.fileMissing &&
    !beforeAudit.missed.some(m => /Hidden Tab|Aria Hidden/i.test(m.label)),
    J(beforeAudit));

  beginFill();
  const outcomes = await fillAll(scan.refs, bank, "jobs.ashbyhq.com", { resume: resumeSource(), searchBoxes: createSearchMemo() });
  check("fill (positive): fills contact fields, React combobox, and multi-select pill input",
    (document.getElementById("ashby-name") as HTMLInputElement).value === "Test Applicant" &&
    (document.getElementById("ashby-email") as HTMLInputElement).value === "applicant@example.invalid" &&
    singleValue() === "Remote - US" &&
    J(pillValues()) === J(["TypeScript", "Go"]),
    J({ single: singleValue(), pills: pillValues(), outcomes: outcomes.map(o => [o.label, o.filled, o.reason]) }));

  check("upload (hidden widget): attaches PDF to Resume and never touches Autofill-from-resume parser box",
    resumeInput.files?.length === 1 &&
    (autofillInput.files?.length ?? 0) === 0 &&
    document.querySelectorAll("#ashby-resume-preview .file-preview").length === 1 &&
    page.__log.includes("change:resume:1") &&
    !page.__log.some(l => l.startsWith("change:autofill:")),
    J(page.__log));

  const afterAudit = auditForm(scanForm(document).refs);
  check("audit (after fill): form is ready to submit with 0 missed fields",
    afterAudit.isReadyToSubmit && afterAudit.missedCount === 0 && !afterAudit.fileMissing, J(afterAudit));

  // --- Undo restore path ---
  const undo = await undoFill();
  check("undo: restores native contact fields and reports clicked React comboboxes as manual",
    undo.restored === 3 && undo.manual === 2 &&
    (document.getElementById("ashby-name") as HTMLInputElement).value === "" &&
    (document.getElementById("ashby-email") as HTMLInputElement).value === "" &&
    (document.getElementById("ashby-phone") as HTMLInputElement).value === "",
    J(undo));

  // --- Mode: typeahead ---
  mount("typeahead");
  const taRef1 = scanForm(document).refs.filter(r => r.els[0]?.id === "ashby-loc");
  beginFill();
  const taOff = await fillAll(taRef1, bank, "jobs.ashbyhq.com", { typeahead: false, searchBoxes: createSearchMemo() });
  check("typeahead off: empty-until-typed combobox is not filled when typeahead is disabled",
    taOff[0]?.filled === false && singleValue() === "", J(taOff));

  const taRef2 = scanForm(document).refs.filter(r => r.els[0]?.id === "ashby-loc");
  beginFill();
  const taOn = await fillAll(taRef2, bank, "jobs.ashbyhq.com", { typeahead: true, searchBoxes: createSearchMemo() });
  check("typeahead on: types query, waits for async options, and picks Remote - US",
    taOn[0]?.filled === true && singleValue() === "Remote - US", J({ taOn, single: singleValue() }));

  // --- Mode: clear_input ---
  mount("clear_input");
  const clearRefs = scanForm(document).refs.filter(r => r.els[0]?.id === "ashby-resume");
  beginFill();
  const clearOut = await fillAll(clearRefs, bank, "jobs.ashbyhq.com", { resume: resumeSource() });
  await sleep(60);
  const clearInput = document.getElementById("ashby-resume") as HTMLInputElement;
  const clearAudit = auditForm(scanForm(document).refs.filter(r => r.els[0]?.id === "ashby-resume"));
  check("clear_input: auditForm still reports resume attached even after widget clears input.value",
    clearOut[0]?.filled === true && (clearInput.files?.length ?? 0) === 0 && !clearAudit.fileMissing && clearAudit.missedCount === 0,
    J({ clearOut, files: clearInput.files?.length, clearAudit }));

  // --- Mode: existing ---
  mount("existing");
  const existingRefs = scanForm(document).refs.filter(r => r.els[0]?.id === "ashby-loc" || r.els[0]?.id === "ashby-skills");
  beginFill();
  const existingOut = await fillAll(existingRefs, bank, "jobs.ashbyhq.com", { searchBoxes: createSearchMemo() });
  check("existing: preserves pre-selected combobox value (has_value) without overwriting",
    singleValue() === "Hybrid - New York" &&
    existingOut.some(o => o.label.includes("Work Location") && o.reason === "has_value"),
    J({ single: singleValue(), pills: pillValues(), existingOut }));
}

main().catch(e => {
  check("ashbyform runner completed without uncaught error", false, String(e && (e as Error).stack || e));
}).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " ashby form checks";
});
