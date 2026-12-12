// In-browser checks for the synthetic Lever application harness (test/leverform.html).
// Drives real scanForm, fillAll, undoFill, auditForm, and detectPortal against Lever card questions,
// URL fields, hidden upload anchors, and negative visibility guardrails. Writes PASS/FAIL lines into
// #results and sets document.title. Every value is synthetic.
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
const page = window as unknown as { __log: string[]; __mount(mode: string): void };

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral lever test resume\n%%EOF\n");
const goodResume: ResumeFetch = { ok: true, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
const resumeSource = () => async (): Promise<ResumeFetch> => goodResume;

const field = (kind: FieldKind, label: string, name: string, value: string[], autocomplete = ""): FieldInfo => ({
  kind, label, name, autocomplete, automationId: "", options: [], required: false, value,
});

function testBank() {
  return mergeCapture(emptyBank(), [
    field("text", "Full name", "name", ["Test Applicant"], "name"),
    field("email", "Email", "email", ["applicant@example.invalid"], "email"),
    field("tel", "Phone", "phone", ["555-0100"], "tel"),
    field("url", "LinkedIn URL", "urls[LinkedIn]", ["https://www.linkedin.com/in/test-applicant"]),
    field("url", "GitHub URL", "urls[GitHub]", ["https://github.com/test-applicant"]),
    field("url", "Portfolio URL", "urls[Portfolio]", ["https://portfolio.example.invalid"]),
    field("radio", "Do you require visa sponsorship now or in the future?", "cards[spons]", ["No"]),
    field("select", "Are you legally authorized to work in the United States?", "cards[auth]", ["Yes"]),
    field("text", "Years of professional experience", "cards[years]", ["6"]),
  ], "jobs.lever.co", new Date()).bank;
}

async function main(): Promise<void> {
  const bank = testBank();

  // --- Mode: clean ---
  page.__mount("clean");
  const portal = detectPortal(document, "https://jobs.lever.co/examplelabs/1234/apply");
  check("portal: detects Lever application form (not job board)", portal.id === "lever" && portal.isATS && !portal.isJobBoard, J(portal));

  const initialScan = scanForm(document);
  const ids = initialScan.refs.map(r => r.els[0]?.id ?? "");
  check("guardrail: hidden modal and inert panel inputs are never scanned",
    !ids.includes("lever-neg-file") && !ids.includes("lever-neg-text") && !ids.includes("lever-neg-inert"), J(ids));

  const resumeInput = document.getElementById("lever-resume") as HTMLInputElement;
  const portfolioInput = document.getElementById("lever-portfolio") as HTMLInputElement;
  const fileRefs = initialScan.refs.filter(r => r.info.kind === "file");
  check("scan: hidden Lever resume anchor and portfolio upload are discovered, only resume reads as resume",
    fileRefs.some(r => r.els[0] === resumeInput && isResumeField(r.info)) &&
    fileRefs.some(r => r.els[0] === portfolioInput && !isResumeField(r.info)),
    J(fileRefs.map(r => [r.els[0]?.id, r.info.label, isResumeField(r.info)])));

  const beforeAudit = auditForm(initialScan.refs);
  check("audit (before fill): flags missing required fields and unattached resume, never hidden guardrails",
    !beforeAudit.isReadyToSubmit && beforeAudit.fileMissing &&
    !beforeAudit.missed.some(m => /Hidden Modal|Inert Referral/i.test(m.label)),
    J(beforeAudit));

  beginFill();
  const outcomes = await fillAll(initialScan.refs, bank, "jobs.lever.co", { resume: resumeSource() });
  const filledLabels = outcomes.filter(o => o.filled).map(o => o.label);
  check("fill (positive): fills contact, URLs, card radio/select/text, and leaves open textarea blank",
    (document.getElementById("lever-name") as HTMLInputElement).value === "Test Applicant" &&
    (document.getElementById("lever-email") as HTMLInputElement).value === "applicant@example.invalid" &&
    (document.getElementById("lever-linkedin") as HTMLInputElement).value === "https://www.linkedin.com/in/test-applicant" &&
    (document.getElementById("lever-github") as HTMLInputElement).value === "https://github.com/test-applicant" &&
    (document.getElementById("lever-auth") as HTMLSelectElement).value === "yes" &&
    (document.getElementById("lever-years") as HTMLInputElement).value === "6" &&
    (document.getElementById("lever-comments") as HTMLTextAreaElement).value === "",
    J({ filledLabels, auth: (document.getElementById("lever-auth") as HTMLSelectElement).value }));

  check("upload (hidden anchor): attaches PDF to resume anchor, renders preview, and leaves portfolio untouched",
    resumeInput.files?.length === 1 &&
    document.querySelectorAll("#lever-resume-preview .attached-document").length === 1 &&
    (portfolioInput.files?.length ?? 0) === 0 &&
    page.__log.includes("change:resume:1") &&
    !page.__log.some(l => l.startsWith("change:portfolio:")),
    J({ resumeFiles: resumeInput.files?.length, log: page.__log }));

  const afterAudit = auditForm(scanForm(document).refs);
  check("audit (after fill): form is ready to submit with 0 missed fields",
    afterAudit.isReadyToSubmit && afterAudit.missedCount === 0 && !afterAudit.fileMissing, J(afterAudit));

  // --- Undo restore path ---
  const undo = await undoFill();
  check("undo: restores filled native inputs, select, and radio group cleanly",
    undo.restored >= 8 && undo.manual === 0 &&
    (document.getElementById("lever-name") as HTMLInputElement).value === "" &&
    (document.getElementById("lever-email") as HTMLInputElement).value === "" &&
    (document.getElementById("lever-linkedin") as HTMLInputElement).value === "" &&
    (document.getElementById("lever-auth") as HTMLSelectElement).value === "" &&
    (document.getElementById("lever-years") as HTMLInputElement).value === "",
    J(undo));

  // --- Mode: existing ---
  page.__mount("existing");
  beginFill();
  const existingScan = scanForm(document);
  const existingOut = await fillAll(existingScan.refs, bank, "jobs.lever.co", { resume: resumeSource() });
  check("existing: pre-filled email and pre-attached resume are preserved (has_value)",
    (document.getElementById("lever-email") as HTMLInputElement).value === "existing@example.invalid" &&
    !page.__log.includes("change:resume:1") &&
    existingOut.some(o => o.label.toLowerCase().includes("email") && o.reason === "has_value"),
    J({ email: (document.getElementById("lever-email") as HTMLInputElement).value, log: page.__log }));

  // --- Mode: revert ---
  page.__mount("revert");
  const revertScan = scanForm(document);
  const revertAudit = auditForm(revertScan.refs);
  check("revert audit: reports invalid email and empty required fields",
    revertAudit.missed.some(m => m.reason === "invalid" && /email/i.test(m.label)) &&
    revertAudit.missed.some(m => m.reason === "empty_required"),
    J(revertAudit.missed));

  beginFill();
  await fillAll(revertScan.refs, bank, "jobs.lever.co", {});
  check("revert retry: controlled card input survives first-write revert via writeKept retry",
    page.__log.includes("revert:years") && (document.getElementById("lever-years") as HTMLInputElement).value === "6",
    J({ log: page.__log, years: (document.getElementById("lever-years") as HTMLInputElement).value }));
}

main().catch(e => {
  check("leverform runner completed without uncaught error", false, String(e && (e as Error).stack || e));
}).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " lever form checks";
});
