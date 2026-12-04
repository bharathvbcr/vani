// In-browser checks for Workday's Resume/CV upload, run by opening test/workdayresume.html (a synthetic section shaped as a live
// NVIDIA My Experience step was read to be; see that file for what is read and what is inferred). Real scan, Fill, Undo and entries
// code. Writes PASS/FAIL lines into #results and sets document.title. Every value is synthetic.
import { readRefValue, scanForm, type FieldRef } from "../src/extract";
import { ENTRY_LIMITS, type EntryOps, runEntries, sweepEmptyEntries, undoEntries } from "../src/entries";
import { PAGE_REFUSED_FILE, beginFill, fillAll, filledElements, newPromptBudget, realClick, undoFill, type FillOutcome } from "../src/fill";
import { rowsFromFill } from "../src/fillreport";
import { isResumeField, type ResumeFetch } from "../src/resume";
import { emptyBank } from "../src/types";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const J = (v: unknown): string => JSON.stringify(v);
const w = window as unknown as { __log: string[]; __mount(mode: string): void };

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
const NAME = "Resume_Test.pdf";
const good: ResumeFetch = { ok: true, name: NAME, bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
let asked = 0;
const source = (r: ResumeFetch) => async (): Promise<ResumeFetch> => { asked++; return r; };
// The wait for the widget to show the file is bounded by uploadMs; a short one keeps the "page ignores it" case quick.
const FILL = { uploadMs: 700 };

const input = (): HTMLInputElement => document.getElementById("resume-input") as HTMLInputElement;
const items = (): number => document.querySelectorAll("#resume-section [data-automation-id='file-upload-item']").length;
const resumeRefs = (): FieldRef[] => scanForm(document).refs.filter(r => r.info.kind === "file");
const one = async (refs: FieldRef[], opts: Record<string, unknown>): Promise<FillOutcome | undefined> => (await fillAll(refs, emptyBank(), "wd5.myworkdayjobs.com", { ...FILL, ...opts }))[0];

async function main(): Promise<void> {
  // --- the scan: the input has no client rects, its widget does ---
  w.__mount("clean");
  check("fixture: the input has no client rects and its Select files button does", input().getClientRects().length === 0 && (document.querySelector("[data-automation-id='select-files']") as HTMLElement).getClientRects().length > 0);
  const refs = resumeRefs();
  check("scan: the hidden Workday resume input is a field labelled Resume/CV that reads as the resume", refs.length === 1 && refs[0]!.info.label === "Resume/CV" && isResumeField(refs[0]!.info), J(refs.map(r => r.info.label)));
  const stray = document.createElement("input");
  stray.type = "file";
  stray.style.display = "none";
  document.body.append(stray);
  check("scan: a hidden file input outside an upload widget stays hidden", resumeRefs().length === 1, String(resumeRefs().length));
  stray.remove();

  // --- clean: Fill uploads, and counts it only once the widget shows the file ---
  asked = 0;
  beginFill();
  const out = await one(resumeRefs(), { resume: source(good) });
  check("attach: filled (yellow, review) only after the widget shows the file item", out?.filled === true && out.review === true && items() === 1, J(out) + " items=" + items());
  check("attach: the page saw one change with one file, and the resume was asked for once", w.__log.includes("change:1") && asked === 1, J(w.__log) + " asked=" + asked);
  const ref2 = resumeRefs()[0];
  check("attach: marked as Vani's own for the audit and outlined", input().getAttribute("data-vani-file") === NAME + "\t" + PDF.length && (document.getElementById("resume-section") as HTMLElement).style.outline !== "", String(input().getAttribute("data-vani-file")));
  void ref2;

  // --- a second Fill and the offer's overwrite leave the shown file alone ---
  asked = 0;
  const again = await one(resumeRefs(), { resume: source(good) });
  const over = await one(resumeRefs(), { resume: source(good), overwrite: true });
  check("has_value: a widget that shows an uploaded file is left alone, with or without overwrite, and the resume is not even fetched", again?.reason === "has_value" && over?.reason === "has_value" && items() === 1 && asked === 0, J([again, over]) + " items=" + items() + " asked=" + asked);

  // --- Undo and the entries code never touch the Resume/CV section ---
  const before = w.__log.length;
  const undone = await undoFill();
  const ops: EntryOps = { root: document, host: "wd5.myworkdayjobs.com", scan: r => scanForm(r).refs, read: readRefValue, click: realClick };
  ENTRY_LIMITS.appearMs = 200;
  beginFill();
  await runEntries({ ...ops, usable: () => false, budget: newPromptBudget() }, "fill");
  const swept = await sweepEmptyEntries(ops);
  const gone = await undoEntries(ops, filledElements(), new Set());
  check("undo and entries: the uploaded file is still there and no Delete was pressed", items() === 1 && !w.__log.slice(before).includes("delete-file") && undone.restored === 0 && gone.deleted === 0 && swept.removed === 0, J([undone, swept, gone]) + J(w.__log));

  // --- existing: a section that already holds a file ---
  w.__mount("existing");
  asked = 0;
  const kept = await one(resumeRefs(), { resume: source(good), overwrite: true });
  check("existing file: has_value, nothing attached, no second item, no change event", kept?.reason === "has_value" && !kept.filled && items() === 1 && asked === 0 && !w.__log.some(l => l.startsWith("change")), J(kept) + J(w.__log));

  // --- ignore: a widget that takes no notice of the change is not "filled" ---
  w.__mount("ignore");
  asked = 0;
  const ig = await one(resumeRefs(), { resume: source(good) });
  const rows = rowsFromFill([{ ref: resumeRefs()[0]!, outcome: ig!, round: 1, ms: 0 }], []);
  check("ignored change: not attached (refused, page_refused), never filled", ig?.filled === false && ig.reason === "refused" && ig.detail === PAGE_REFUSED_FILE, J(ig));
  check("ignored change: the input is emptied again, no mark, no outline, a report row names the field and never the file", (input().files?.length ?? 0) === 0 && !input().hasAttribute("data-vani-file")
    && (document.getElementById("resume-section") as HTMLElement).style.outline === "" && rows.length === 1 && rows[0]!.reason === "refused" && rows[0]!.label === "Resume/CV" && !J(rows).includes(NAME), J(rows));

  // --- the reasons for leaving it empty are reported as they are elsewhere ---
  w.__mount("clean");
  for (const [r, reason] of [[{ ok: false, reason: "no_resume", detail: "no resume chosen for this job" }, "no_resume"], [{ ok: false, reason: "resume_unavailable", detail: "the Vani Apply Mac app isn't reachable" }, "resume_unavailable"]] as const) {
    const left = await one(resumeRefs(), { resume: source(r as ResumeFetch) });
    const row = rowsFromFill([{ ref: resumeRefs()[0]!, outcome: left!, round: 1, ms: 0 }], []);
    check("left unfilled (" + reason + "): one report row for Resume/CV with that reason, nothing attached", left?.reason === reason && row.length === 1 && row[0]!.reason === reason && row[0]!.label === "Resume/CV" && items() === 0 && (input().files?.length ?? 0) === 0, J([left, row]));
  }
}

main().catch(e => { check("workday resume page ran to the end", false, String(e && (e as Error).stack || e)); }).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " workday resume checks";
});
