// In-browser checks for the synthetic iCIMS multi-step iframe harness (test/icimsform.html).
// Drives real scanForm, fillAll, undoFill, auditForm, and detectPortal across same-origin step iframes,
// two-level nested iframes, hidden Resume upload widgets, and hidden iframe/section negative guardrails.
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
const page = window as unknown as { __log: string[]; __mount(mode: string): Promise<void> };

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral icims test resume\n%%EOF\n");
const goodResume: ResumeFetch = { ok: true, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
const resumeSource = () => async (): Promise<ResumeFetch> => goodResume;

const field = (kind: FieldKind, label: string, name: string, value: string[], autocomplete = ""): FieldInfo => ({
  kind, label, name, autocomplete, automationId: "", options: [], required: false, value,
});

function testBank() {
  return mergeCapture(emptyBank(), [
    field("text", "First Name", "first_name", ["Test"], "given-name"),
    field("text", "Last Name", "last_name", ["Applicant"], "family-name"),
    field("email", "Email", "email", ["applicant@example.invalid"], "email"),
    field("tel", "Phone", "phone", ["555-0100"], "tel"),
    field("select", "Are you legally authorized to work in the United States?", "work_auth", ["Yes"]),
    field("text", "Years of professional experience", "years_experience", ["5"]),
    field("radio", "Do you require visa sponsorship now or in the future?", "icims_spons", ["No"]),
    field("select", "Willing to relocate?", "relocate", ["Yes"]),
  ], "careers-example.icims.com", new Date()).bank;
}

const frameDocOf = (id: string): Document => (document.getElementById(id) as HTMLIFrameElement).contentDocument!;

async function main(): Promise<void> {
  const bank = testBank();

  // --- Mode: step1 ---
  await page.__mount("step1");
  const portal = detectPortal(document, "https://careers-example.icims.com/jobs/1234/job");
  check("portal: detects iCIMS multi-step ATS", portal.id === "icims" && portal.isATS && portal.isMultiStep, J(portal));

  const step1Scan = scanForm(document);
  const step1Ids = step1Scan.refs.map(r => r.els[0]?.id ?? "");
  check("scan (step1 iframe): walks into same-origin iframe and discovers all visible fields + hidden resume",
    step1Scan.roots.length >= 2 &&
    step1Ids.includes("icims-fn") && step1Ids.includes("icims-auth") && step1Ids.includes("icims-resume"),
    J({ roots: step1Scan.roots.length, step1Ids }));

  check("guardrail (step1 iframe): visibility:hidden section and disabled fieldset inside iframe are never scanned",
    !step1Ids.includes("icims-neg-vh") && !step1Ids.includes("icims-neg-vh-file") &&
    !step1Ids.includes("icims-neg-fs-file"),
    J(step1Ids));

  const fdoc1 = frameDocOf("icims_content_iframe");
  const resumeInput = fdoc1.getElementById("icims-resume") as HTMLInputElement;
  check("scan (hidden upload): visibility:hidden Resume input inside iframe reads as resume",
    step1Scan.refs.some(r => r.els[0] === resumeInput && isResumeField(r.info)),
    J(step1Scan.refs.filter(r => r.info.kind === "file").map(r => [r.els[0]?.id, r.info.label])));

  const beforeAudit = auditForm(step1Scan.refs);
  check("audit (step1 before fill): flags missing required fields and unattached resume, never hidden guardrails",
    !beforeAudit.isReadyToSubmit && beforeAudit.fileMissing &&
    !beforeAudit.missed.some(m => /Hidden Visibility|Disabled Fieldset/i.test(m.label)),
    J(beforeAudit));

  beginFill();
  await fillAll(step1Scan.refs, bank, "careers-example.icims.com", { resume: resumeSource() });
  check("fill (step1 iframe): fills contact inputs, Work Authorization select, and attaches Resume PDF",
    (fdoc1.getElementById("icims-fn") as HTMLInputElement).value === "Test" &&
    (fdoc1.getElementById("icims-ln") as HTMLInputElement).value === "Applicant" &&
    (fdoc1.getElementById("icims-em") as HTMLInputElement).value === "applicant@example.invalid" &&
    (fdoc1.getElementById("icims-auth") as HTMLSelectElement).value === "yes" &&
    resumeInput.files?.length === 1 &&
    fdoc1.querySelectorAll("#icims-resume-preview .file-name").length === 1 &&
    page.__log.includes("change:icims-resume:1"),
    J({ fn: (fdoc1.getElementById("icims-fn") as HTMLInputElement).value, log: page.__log }));

  const afterAudit = auditForm(scanForm(document).refs);
  check("audit (step1 after fill): iframe step is ready to submit with 0 missed fields",
    afterAudit.isReadyToSubmit && afterAudit.missedCount === 0 && !afterAudit.fileMissing, J(afterAudit));

  // --- Undo restore path inside iframe ---
  const undo1 = await undoFill();
  check("undo (step1 iframe): restores filled inputs and select inside the iframe",
    undo1.restored === 5 && undo1.manual === 0 &&
    (fdoc1.getElementById("icims-fn") as HTMLInputElement).value === "" &&
    (fdoc1.getElementById("icims-auth") as HTMLSelectElement).value === "",
    J(undo1));

  // --- Mode: step2 (multi-step navigation) ---
  await page.__mount("step2");
  const step2Scan = scanForm(document);
  const fdoc2 = frameDocOf("icims_content_iframe");
  beginFill();
  await fillAll(step2Scan.refs, bank, "careers-example.icims.com", {});
  const step2Audit = auditForm(scanForm(document).refs);
  check("fill (step2 iframe): fills screening text, radio group, and relocate select cleanly",
    (fdoc2.getElementById("icims-years") as HTMLInputElement).value === "5" &&
    (fdoc2.getElementById("icims-reloc") as HTMLSelectElement).value === "yes" &&
    step2Audit.isReadyToSubmit && step2Audit.missedCount === 0,
    J({ years: (fdoc2.getElementById("icims-years") as HTMLInputElement).value, step2Audit }));

  // --- Mode: nested (two-level nested same-origin iframes) ---
  await page.__mount("nested");
  const nestedScan = scanForm(document);
  const outerDoc = frameDocOf("icims_outer_iframe");
  const innerDoc = (outerDoc.getElementById("icims_inner_iframe") as HTMLIFrameElement).contentDocument!;
  beginFill();
  await fillAll(nestedScan.refs, bank, "careers-example.icims.com", { resume: resumeSource() });
  check("nested iframes: scans, fills, and attaches resume two iframe levels deep",
    nestedScan.roots.length >= 3 &&
    (innerDoc.getElementById("icims-fn") as HTMLInputElement).value === "Test" &&
    (innerDoc.getElementById("icims-resume") as HTMLInputElement).files?.length === 1,
    J({ roots: nestedScan.roots.length, fn: (innerDoc.getElementById("icims-fn") as HTMLInputElement).value }));

  const undoNested = await undoFill();
  check("nested iframes undo: restores fields two iframe levels deep",
    undoNested.restored === 5 && (innerDoc.getElementById("icims-fn") as HTMLInputElement).value === "", J(undoNested));

  // --- Mode: hidden_frame (negative visibility guardrail) ---
  await page.__mount("hidden_frame");
  const hfScan = scanForm(document);
  const hfIds = hfScan.refs.map(r => r.els[0]?.id ?? "");
  const hfAudit = auditForm(hfScan.refs);
  check("guardrail (hidden iframe): fields inside display:none iframe are never scanned or flagged by auditForm",
    !hfIds.includes("icims-hf-text") && !hfIds.includes("icims-hf-file") &&
    !hfAudit.missed.some(m => /Hidden Frame/i.test(m.label)),
    J({ hfIds, missed: hfAudit.missed.map(m => m.label) }));
}

main().catch(e => {
  check("icimsform runner completed without uncaught error", false, String(e && (e as Error).stack || e));
}).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " icims form checks";
});
