// In-browser checks for Workday's Resume/CV and Cover Letter uploads, run by opening test/workdayresume.html (a synthetic page shaped as a
// live NVIDIA My Experience step was read to be; see that file for what is read and what is inferred). Real scan, Fill, Undo and entries
// code. Writes PASS/FAIL lines into #results and sets document.title. Every value is synthetic.
import { readRefValue, scanForm, type FieldRef } from "../src/extract";
import { ENTRY_LIMITS, type EntryOps, runEntries, sweepEmptyEntries, undoEntries } from "../src/entries";
import { PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, beginFill, fillAll, filledElements, newPromptBudget, realClick, undoFill, type FillOutcome } from "../src/fill";
import { auditForm, hasValue, resetUploadedFields } from "../src/formaudit";
import { rowsFromFill } from "../src/fillreport";
import type { CoverFetch } from "../src/cover";
import { isResumeField, type ResumeFetch } from "../src/resume";
import { emptyBank } from "../src/types";
import { resetUploadsSent } from "../src/wdupload";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const J = (v: unknown): string => JSON.stringify(v);
const page = window as unknown as { __log: string[]; __mount(mode: string): void };
// Mounting a section is a new page for the sent-file record (a fixture stands in for a navigation).
const w = { get __log(): string[] { return page.__log; }, __mount: (mode: string): void => { resetUploadedFields(); resetUploadsSent(); page.__mount(mode); } };
const sleep = (ms: number): Promise<void> => new Promise(r => setTimeout(r, ms));

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
const NAME = "Resume_Test.pdf";
const good: ResumeFetch = { ok: true, name: NAME, bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
const letter: CoverFetch = { ok: true, name: "Cover_Test.pdf", bytes: PDF, body: "", pickedAt: "2026-12-04T12:00:00Z", hasPDF: true };
let asked = 0;
const source = (r: ResumeFetch) => async (): Promise<ResumeFetch> => { asked++; return r; };
// The wait for the widget to show the file is bounded by uploadMs; a short one keeps the unconfirmed cases quick.
const FILL = { uploadMs: 700 };

const input = (dom = "resume"): HTMLInputElement => document.getElementById(dom + "-input") as HTMLInputElement;
const section = (dom = "resume"): HTMLElement => document.getElementById(dom + "-section") as HTMLElement;
const items = (dom = "resume"): number => section(dom).querySelectorAll("[data-automation-id='file-upload-item']").length;
const changes = (dom = "resume"): number => w.__log.filter(l => l.startsWith("change:" + dom + ":")).length;
const refOf = (dom: string): FieldRef[] => scanForm(document).refs.filter(r => r.els[0] === input(dom));
const resumeRefs = (): FieldRef[] => scanForm(document).refs.filter(r => r.info.kind === "file" && isResumeField(r.info));
const one = async (refs: FieldRef[], opts: Record<string, unknown>): Promise<FillOutcome | undefined> => (await fillAll(refs, emptyBank(), "wd5.myworkdayjobs.com", { ...FILL, ...opts }))[0];
const cover = (r: CoverFetch = letter) => async (): Promise<CoverFetch> => r;

async function main(): Promise<void> {
  // --- the scan: the input has no client rects, its widget does ---
  w.__mount("clean");
  check("fixture: the input has no client rects and its Select files button does", input().getClientRects().length === 0 && (document.querySelector("[data-automation-id='select-files']") as HTMLElement).getClientRects().length > 0);
  const refs = resumeRefs();
  check("scan: the hidden Workday resume input is a field labelled Resume/CV that reads as the resume", refs.length === 1 && refs[0]!.info.label === "Resume/CV" && isResumeField(refs[0]!.info), J(refs.map(r => r.info.label)));
  const files = scanForm(document).refs.filter(r => r.info.kind === "file").map(r => r.info.label).sort();
  check("scan: the Cover Letter widget is scanned too, and a hidden Workday upload for another document (Transcript) stays unseen", J(files) === J(["Cover Letter", "Resume/CV"]), J(files));
  const stray = document.createElement("input");
  stray.type = "file";
  stray.style.display = "none";
  document.body.append(stray);
  check("scan: a hidden file input outside an upload widget stays hidden", scanForm(document).refs.filter(r => r.info.kind === "file").length === 2);
  stray.remove();

  // --- clean: Fill uploads, and counts it only once the widget shows the file ---
  asked = 0;
  beginFill();
  const out = await one(resumeRefs(), { resume: source(good) });
  check("attach: filled (yellow, review, no doubt) after the widget shows the file item", out?.filled === true && out.review === true && out.check !== true && items() === 1, J(out) + " items=" + items());
  check("attach: the page saw one change with one file, and the resume was asked for once", w.__log.includes("change:resume:1") && asked === 1, J(w.__log) + " asked=" + asked);
  check("attach: marked as Vani's own for the audit and outlined", input().getAttribute("data-vani-file") === NAME + "\t" + PDF.length && section().style.outline !== "", String(input().getAttribute("data-vani-file")));

  // --- a second Fill and the offer's overwrite leave the shown file alone ---
  asked = 0;
  const again = await one(resumeRefs(), { resume: source(good) });
  const over = await one(resumeRefs(), { resume: source(good), overwrite: true });
  check("has_value: a widget that shows an uploaded file is left alone, with or without overwrite, and the resume is not even fetched", again?.reason === "has_value" && over?.reason === "has_value" && items() === 1 && asked === 0 && changes() === 1, J([again, over]) + " items=" + items() + " asked=" + asked);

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
  check("existing file: has_value, nothing attached, no second item, no change event", kept?.reason === "has_value" && !kept.filled && items() === 1 && asked === 0 && changes() === 0, J(kept) + J(w.__log));

  // --- ignore: nothing shows and the input keeps the file: sent, unconfirmed, so for review, and never sent twice ---
  w.__mount("ignore");
  asked = 0;
  const ig = await one(resumeRefs(), { resume: source(good) });
  check("unconfirmed send: filled for review with a doubt (check), not refused; the input keeps the file", ig?.filled === true && ig.review === true && ig.check === true && ig.reason === undefined && input().files?.length === 1, J(ig));
  const igRows = rowsFromFill([{ ref: resumeRefs()[0]!, outcome: ig!, round: 1, ms: 0 }], []);
  check("unconfirmed send: the report has one check row for Resume/CV and never the file name", igRows.length === 1 && igRows[0]!.reason === "check" && igRows[0]!.label === "Resume/CV" && !J(igRows).includes(NAME), J(igRows));
  asked = 0;
  const ig2 = await one(resumeRefs(), { resume: source(good) });
  const ig3 = await one(resumeRefs(), { resume: source(good), overwrite: true });
  check("second Fill and the offer's overwrite do not send again while the record stands", ig2?.reason === "has_value" && ig3?.reason === "has_value" && changes() === 1 && asked === 0, J([ig2, ig3]) + J(w.__log));

  // --- late: the item shows after the wait; the next Fill must not send a second file ---
  w.__mount("late");
  const lt = await one(resumeRefs(), { resume: source(good), uploadMs: 300 });
  check("late item: after the wait it is for review (check), not refused", lt?.filled === true && lt.check === true && items() === 0, J(lt));
  await sleep(1300);
  asked = 0;
  const lt2 = await one(resumeRefs(), { resume: source(good) });
  const lt3 = await one(resumeRefs(), { resume: source(good), overwrite: true });
  check("late item: shown by now, and the next Fill and the overwrite path leave it (one file, one change)", items() === 1 && lt2?.reason === "has_value" && lt3?.reason === "has_value" && changes() === 1 && asked === 0, J([lt2, lt3]) + J(w.__log));

  // --- another marker: a new row with an automation id and a Remove button confirms ---
  w.__mount("altmarker");
  const al = await one(resumeRefs(), { resume: source(good), uploadMs: 3000 });
  check("another marker: a new row with a Remove button confirms the upload (filled, no doubt)", al?.filled === true && al.review === true && al.check !== true && items() === 0 && section().querySelector("[data-automation-id='attachment-row']") !== null, J(al));

  // --- reject: the page emptied the input and showed nothing: refused, and a later Fill may try again ---
  w.__mount("reject");
  const rj = await one(resumeRefs(), { resume: source(good) });
  check("rejected: the input emptied and nothing new is refused (page_refused), no mark, no outline", rj?.filled === false && rj.reason === "refused" && rj.detail === PAGE_REFUSED_FILE && !input().hasAttribute("data-vani-file") && section().style.outline === "", J(rj));
  const rj2 = await one(resumeRefs(), { resume: source(good) });
  check("rejected: nothing is remembered as sent, so the next Fill tries again", rj2?.reason === "refused" && changes() === 2, J(rj2) + J(w.__log));

  // --- the deadline: the wait ends by it, and is handed to the caller's clock ---
  w.__mount("ignore");
  let excluded = 0;
  const t0 = Date.now();
  const dl = await one(resumeRefs(), { resume: source(good), uploadMs: 5000, until: Date.now() + 250, excluding: <T>(p: Promise<T>): Promise<T> => { excluded++; return p; } });
  const took = Date.now() - t0;
  check("deadline: an attach started near the deadline stops waiting by it (not the 5 s bound), still for review, and the wait is off the rounds' clock", took < 1500 && dl?.check === true && excluded === 1, "took=" + took + " excluded=" + excluded + J(dl));

  // --- the cover letter is confirmed the same way, and sharing file-upload-input-ref never collides with Resume/CV ---
  w.__mount("clean");
  const bothResume = await one(resumeRefs(), { resume: source(good) });
  const coverRefBefore = refOf("cover")[0]!;
  coverRefBefore.info.required = true;
  const auditMid = auditForm([resumeRefs()[0]!, coverRefBefore]);
  check("multi-file Workday: attaching Resume/CV leaves empty Cover Letter unattached in hasValue and auditForm",
    bothResume?.filled === true && !hasValue(coverRefBefore) && auditMid.fileMissing === true && auditMid.missed.length === 1 && auditMid.missed[0]!.label === "Cover Letter",
    J({ bothResume, auditMid }));
  const cv = await one(refOf("cover"), { cover: cover() });
  check("cover letter: filled only after the widget shows the file item (on same page after resume)", cv?.filled === true && cv.check !== true && items("cover") === 1 && items("resume") === 1, J(cv));
  const cv2 = await one(refOf("cover"), { cover: cover(), overwrite: true });
  check("cover letter: shown, so a second Fill and overwrite leave it", cv2?.reason === "has_value" && changes("cover") === 1, J(cv2));

  // --- error: spinner then error banner is refused, and removing the banner allows immediate retry ---
  w.__mount("error");
  const er1 = await one(resumeRefs(), { resume: source(good), uploadMs: 1200 });
  check("error banner: spinner is ignored and error banner is refused (never confirmed)", er1?.filled === false && er1.reason === "refused" && er1.detail === PAGE_REFUSED_FILE && items() === 0, J(er1));
  section().querySelector("[data-automation-id='errorBanner']")?.remove();
  const er2 = await one(resumeRefs(), { resume: source(good), uploadMs: 1200 });
  check("error banner: after banner disappears, retry attaches the file", er2?.filled === true && er2.check !== true && items() === 1 && changes() === 2, J(er2) + J(w.__log));

  w.__mount("ignore");
  const cu = await one(refOf("cover"), { cover: cover() });
  check("cover letter: unconfirmed is for review (check), not read back from the input as filled or refused", cu?.filled === true && cu.check === true, J(cu));
  w.__mount("reject");
  const cr = await one(refOf("cover"), { cover: cover() });
  check("cover letter: the input emptied and nothing new is refused", cr?.filled === false && cr.reason === "refused" && cr.detail === PAGE_REFUSED_COVER, J(cr));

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
