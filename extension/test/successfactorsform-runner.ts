// In-browser checks for the synthetic SAP SuccessFactors harness (test/successfactorsform.html).
// Drives real scanForm, fillAll, undoFill, auditForm, and detectPortal against collapsible accordion sections,
// required dropdowns, hidden Resume upload widgets, and collapsed/inert negative visibility guardrails.
// Writes PASS/FAIL lines into #results and sets document.title. Every value is synthetic.
import { mergeCapture } from "../src/bank";
import { scanForm } from "../src/extract";
import { beginFill, fillAll, undoFill } from "../src/fill";
import { auditForm } from "../src/formaudit";
import { detectPortal } from "../src/portal";
import { isResumeField, type ResumeFetch } from "../src/resume";
import { emptyBank, type FieldInfo, type FieldKind } from "../src/types";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const J = (v: unknown): string => JSON.stringify(v);
const page = window as unknown as {
  __log: string[];
  __mount(mode: string): void;
  __toggleSection(secId: string, expand?: boolean): void;
};

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral successfactors test resume\n%%EOF\n");
const goodResume: ResumeFetch = { ok: true, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
const resumeSource = () => async (): Promise<ResumeFetch> => goodResume;

const field = (kind: FieldKind, label: string, name: string, value: string[], autocomplete = ""): FieldInfo => ({
  kind, label, name, autocomplete, automationId: "", options: [], required: false, value,
});

function testBank() {
  return mergeCapture(emptyBank(), [
    field("text", "First Name", "firstName", ["Test"], "given-name"),
    field("text", "Last Name", "lastName", ["Applicant"], "family-name"),
    field("email", "Email Address", "email", ["applicant@example.invalid"], "email"),
    field("tel", "Phone Number", "phone", ["555-0100"], "tel"),
    field("select", "Country/Region", "country", ["United States"]),
    field("select", "Are you legally authorized to work in the United States?", "workAuth", ["Yes"]),
    field("radio", "Do you require visa sponsorship now or in the future?", "sf_spons", ["No"]),
    field("url", "LinkedIn Profile", "linkedin", ["https://www.linkedin.com/in/test-applicant"]),
  ], "career4.successfactors.com", new Date()).bank;
}

async function main(): Promise<void> {
  const bank = testBank();

  // --- Mode: clean (My Information + Documents open; Additional Questions collapsed) ---
  page.__mount("clean");
  const portal = detectPortal(document, "https://career4.successfactors.com/career?career_ns=job_application");
  check("portal: detects SAP SuccessFactors multi-step ATS (not job board)",
    portal.id === "successfactors" && portal.isATS && portal.isMultiStep && !portal.isJobBoard, J(portal));

  const scan1 = scanForm(document);
  const ids1 = scan1.refs.map(r => r.els[0]?.id ?? "");
  check("guardrail (collapsed section + inert drawer): collapsed section fields and inert drawer are never scanned",
    !ids1.includes("sf-auth") && !ids1.includes("sf-linkedin") && !ids1.includes("sf-neg-inert") &&
    ids1.includes("sf-fn") && ids1.includes("sf-country") && ids1.includes("sf-resume"),
    J(ids1));

  const resumeInput = document.getElementById("sf-resume") as HTMLInputElement;
  check("scan (hidden upload): display:none SF resume input inside .sf-upload reads as resume",
    scan1.refs.some(r => r.els[0] === resumeInput && isResumeField(r.info)),
    J(scan1.refs.filter(r => r.info.kind === "file").map(r => [r.els[0]?.id, r.info.label])));

  const audit1 = auditForm(scan1.refs);
  check("audit (before fill): flags visible required fields and resume, never collapsed section fields",
    !audit1.isReadyToSubmit && audit1.fileMissing &&
    !audit1.missed.some(m => /authorized to work|sponsorship|Inert/i.test(m.label)),
    J(audit1));

  beginFill();
  await fillAll(scan1.refs, bank, "career4.successfactors.com", { resume: resumeSource() });
  check("fill (expanded sections): fills contact info, Country/Region select, and attaches Resume PDF",
    (document.getElementById("sf-fn") as HTMLInputElement).value === "Test" &&
    (document.getElementById("sf-ln") as HTMLInputElement).value === "Applicant" &&
    (document.getElementById("sf-em") as HTMLInputElement).value === "applicant@example.invalid" &&
    (document.getElementById("sf-country") as HTMLSelectElement).value === "US" &&
    resumeInput.files?.length === 1 &&
    document.querySelectorAll("#sf-resume-preview .uploaded").length === 1 &&
    page.__log.includes("change:sf-resume:1"),
    J({ country: (document.getElementById("sf-country") as HTMLSelectElement).value, log: page.__log }));

  const auditAfter1 = auditForm(scanForm(document).refs);
  check("audit (after fill): expanded sections are ready to submit",
    auditAfter1.isReadyToSubmit && auditAfter1.missedCount === 0 && !auditAfter1.fileMissing, J(auditAfter1));

  // --- Expand collapsible section dynamically, re-scan, fill, and undo ---
  page.__toggleSection("sf-sec-extra", true);
  const scanExpanded = scanForm(document);
  const idsExpanded = scanExpanded.refs.map(r => r.els[0]?.id ?? "");
  check("collapsible section: expanding Additional Questions reveals its fields to scanForm",
    idsExpanded.includes("sf-auth") && idsExpanded.includes("sf-linkedin"), J(idsExpanded));

  beginFill();
  await fillAll(scanExpanded.refs, bank, "career4.successfactors.com", { resume: resumeSource() });
  const auditExpanded = auditForm(scanForm(document).refs);
  check("fill (newly expanded section): fills Work Authorization, Sponsorship radio, and LinkedIn",
    (document.getElementById("sf-auth") as HTMLSelectElement).value === "yes" &&
    (document.getElementById("sf-linkedin") as HTMLInputElement).value === "https://www.linkedin.com/in/test-applicant" &&
    auditExpanded.isReadyToSubmit && auditExpanded.missedCount === 0,
    J({ auth: (document.getElementById("sf-auth") as HTMLSelectElement).value, auditExpanded }));

  const undoExtra = await undoFill();
  check("undo: restores only the newly filled fields from the second fill pass",
    undoExtra.restored === 3 && undoExtra.manual === 0 &&
    (document.getElementById("sf-auth") as HTMLSelectElement).value === "" &&
    (document.getElementById("sf-linkedin") as HTMLInputElement).value === "" &&
    (document.getElementById("sf-fn") as HTMLInputElement).value === "Test",
    J(undoExtra));

  // --- Mode: all_collapsed ---
  page.__mount("all_collapsed");
  const collapsedScan = scanForm(document);
  const collapsedAudit = auditForm(collapsedScan.refs);
  check("all_collapsed: 0 fields scanned and 0 missed when every accordion section is collapsed",
    collapsedScan.refs.length === 0 && collapsedAudit.missedCount === 0 && !collapsedAudit.fileMissing,
    J({ count: collapsedScan.refs.length, collapsedAudit }));

  page.__toggleSection("sf-sec-info", true);
  check("all_collapsed -> expand info: My Information fields appear after toggle",
    scanForm(document).refs.length === 5, String(scanForm(document).refs.length));

  // --- Mode: invalid_required ---
  page.__mount("invalid_required");
  const invAudit = auditForm(scanForm(document).refs);
  check("invalid_required: auditForm reports invalid email, empty required dropdowns, and unattached resume",
    invAudit.fileMissing &&
    invAudit.missed.some(m => m.reason === "invalid" && /email/i.test(m.label)) &&
    invAudit.missed.some(m => m.reason === "empty_required" && /country/i.test(m.label)) &&
    invAudit.missed.some(m => m.reason === "unattached_file"),
    J(invAudit.missed));

  // --- Mode: existing ---
  page.__mount("existing");
  beginFill();
  const exOut = await fillAll(scanForm(document).refs, bank, "career4.successfactors.com", { resume: resumeSource() });
  check("existing: preserves pre-filled First Name/Email and pre-attached resume (has_value)",
    (document.getElementById("sf-fn") as HTMLInputElement).value === "Existing" &&
    (document.getElementById("sf-em") as HTMLInputElement).value === "existing@example.invalid" &&
    !page.__log.includes("change:sf-resume:1") &&
    exOut.some(o => /first name/i.test(o.label) && o.reason === "has_value"),
    J({ fn: (document.getElementById("sf-fn") as HTMLInputElement).value, log: page.__log }));
}

main().catch(e => {
  check("successfactorsform runner completed without uncaught error", false, String(e && (e as Error).stack || e));
}).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " successfactors form checks";
});
