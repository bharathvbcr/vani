// In-browser checks for the ATS upload adapter registry across Workday, Greenhouse, Ashby, Lever,
// iCIMS, and SuccessFactors. Exercises real scanForm, fillAll, auditForm, display:none,
// visibility:hidden, aria-hidden="true" tabindex="-1", disabled triggers, non-resume filtering,
// async upload confirmation, duplicate-send prevention, and the real Greenhouse fixture.
import { scanForm, type FieldRef } from "../src/extract";
import { fillAll, beginFill, clearMarks, type FillOutcome } from "../src/fill";
import { auditForm } from "../src/formaudit";
import { isResumeField, type ResumeFetch } from "../src/resume";
import { emptyBank } from "../src/types";
import { matchUploadAdapter, resetUploadsSent, uploadItems, uploadSeen } from "../src/uploadadapters";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const J = (v: unknown): string => JSON.stringify(v);
const PDF = new TextEncoder().encode("%PDF-1.4\n%synthetic ats test\n%%EOF\n");
const NAME = "Resume_ATS_Test.pdf";
const good: ResumeFetch = { ok: true, name: NAME, bytes: PDF, pickedAt: "2026-12-09T12:00:00Z" };

type HideMode = "display-none" | "visibility-hidden" | "aria-hidden";

interface AtsSpec {
  id: string;
  host: string;
  mount(container: HTMLElement, hideMode: HideMode, opts?: { disabledTrigger?: boolean; label?: string; idSuffix?: string }): {
    input: HTMLInputElement;
    trigger: HTMLElement;
    changes: () => number;
  };
}

function applyHide(input: HTMLInputElement, mode: HideMode): void {
  if (mode === "display-none") {
    input.style.display = "none";
  } else if (mode === "visibility-hidden") {
    input.style.visibility = "hidden";
    input.style.width = "1px";
    input.style.height = "1px";
  } else {
    input.setAttribute("aria-hidden", "true");
    input.tabIndex = -1;
    input.style.opacity = "0";
    input.style.width = "1px";
    input.style.height = "1px";
  }
}

const ATS_SPECS: AtsSpec[] = [
  {
    id: "workday",
    host: "wd5.myworkdayjobs.com",
    mount(container, hideMode, opts) {
      const label = opts?.label ?? "Resume/CV";
      const sfx = opts?.idSuffix ?? "wd";
      container.innerHTML = `<div role="group" aria-labelledby="lbl-${sfx}"><h4 id="lbl-${sfx}">${label}</h4>
        <div data-automation-id="attachments-FileUpload"><div data-automation-id="file-upload-drop-zone" style="border:1px dashed #888;padding:6px">
        <button type="button" data-automation-id="select-files">Select files</button></div>
        <input type="file" data-automation-id="file-upload-input-ref" id="in-${sfx}" required></div>
        <div data-automation-id="file-upload-items"></div></div>`;
      const input = container.querySelector("input") as HTMLInputElement;
      const trigger = container.querySelector("button") as HTMLButtonElement;
      applyHide(input, hideMode);
      if (opts?.disabledTrigger) {
        trigger.disabled = true;
        container.querySelector("[data-automation-id='file-upload-drop-zone']")!.setAttribute("aria-disabled", "true");
        container.querySelector("[data-automation-id='attachments-FileUpload']")!.setAttribute("aria-disabled", "true");
      }
      let ch = 0;
      input.addEventListener("change", () => {
        ch++;
        const name = input.files?.[0]?.name;
        if (!name) return;
        setTimeout(() => {
          const item = document.createElement("div");
          item.setAttribute("data-automation-id", "file-upload-item");
          item.textContent = name;
          container.querySelector("[data-automation-id='file-upload-items']")!.append(item);
          input.value = "";
        }, 60);
      });
      return { input, trigger, changes: () => ch };
    },
  },
  {
    id: "greenhouse",
    host: "job-boards.greenhouse.io",
    mount(container, hideMode, opts) {
      const label = opts?.label ?? "Resume/CV";
      const sfx = opts?.idSuffix ?? "gh";
      container.innerHTML = `<div class="field-wrapper"><div role="group" aria-labelledby="lbl-${sfx}" class="file-upload">
        <div id="lbl-${sfx}" class="label upload-label">${label}</div>
        <div class="file-upload__wrapper"><div class="button-container"><div class="secondary-button"><div>
        <button type="button" class="btn btn--rounded">Attach</button>
        <input id="in-${sfx}" type="file" required></div></div>
        <div class="secondary-button"><button type="button" class="btn" data-testid="resume-dropbox">Dropbox</button></div>
        </div><div class="gh-items"></div></div></div></div>`;
      const input = container.querySelector("input") as HTMLInputElement;
      const trigger = container.querySelector("button") as HTMLButtonElement;
      applyHide(input, hideMode);
      if (opts?.disabledTrigger) trigger.disabled = true;
      let ch = 0;
      input.addEventListener("change", () => {
        ch++;
        const name = input.files?.[0]?.name;
        if (!name) return;
        setTimeout(() => {
          const item = document.createElement("div");
          item.className = "file-upload__filename";
          item.textContent = name;
          container.querySelector(".gh-items")!.append(item);
          input.value = "";
        }, 60);
      });
      return { input, trigger, changes: () => ch };
    },
  },
  {
    id: "ashby",
    host: "jobs.ashbyhq.com",
    mount(container, hideMode, opts) {
      const label = opts?.label ?? "Resume";
      const sfx = opts?.idSuffix ?? "ashby";
      container.innerHTML = `<div class="ashby-application-form-field-entry">
        <label for="in-${sfx}">${label}</label>
        <div class="ashby-file-upload"><button type="button">Upload File</button>
        <input id="in-${sfx}" type="file" required></div>
        <div class="ashby-items"></div></div>`;
      const input = container.querySelector("input") as HTMLInputElement;
      const trigger = container.querySelector("button") as HTMLButtonElement;
      applyHide(input, hideMode);
      if (opts?.disabledTrigger) trigger.disabled = true;
      let ch = 0;
      input.addEventListener("change", () => {
        ch++;
        const name = input.files?.[0]?.name;
        if (!name) return;
        setTimeout(() => {
          const item = document.createElement("div");
          item.className = "ashby-file-upload-item";
          item.textContent = name;
          container.querySelector(".ashby-items")!.append(item);
          input.value = "";
        }, 60);
      });
      return { input, trigger, changes: () => ch };
    },
  },
  {
    id: "lever",
    host: "jobs.lever.co",
    mount(container, hideMode, opts) {
      const label = opts?.label ?? "Resume/CV";
      const sfx = opts?.idSuffix ?? "lever";
      container.innerHTML = `<div class="application-field">
        <label for="in-${sfx}">${label}</label>
        <div class="application-upload">
          <button type="button" class="postings-btn visible-resume-upload">Attach Resume/CV</button>
          <input id="in-${sfx}" class="application-file-input" type="file" required>
          <div class="resume-upload-success" style="display:none"><span class="filename"></span></div>
        </div></div>`;
      const input = container.querySelector("input") as HTMLInputElement;
      const trigger = container.querySelector("button") as HTMLButtonElement;
      applyHide(input, hideMode);
      if (opts?.disabledTrigger) trigger.disabled = true;
      let ch = 0;
      input.addEventListener("change", () => {
        ch++;
        const name = input.files?.[0]?.name;
        if (!name) return;
        setTimeout(() => {
          const success = container.querySelector(".resume-upload-success") as HTMLElement;
          success.querySelector(".filename")!.textContent = name;
          success.style.display = "block";
          input.value = "";
        }, 60);
      });
      return { input, trigger, changes: () => ch };
    },
  },
  {
    id: "icims",
    host: "careers-example.icims.com",
    mount(container, hideMode, opts) {
      const label = opts?.label ?? "Resume";
      const sfx = opts?.idSuffix ?? "icims";
      container.innerHTML = `<div class="iCIMS_FileUpload" role="group" aria-labelledby="lbl-${sfx}">
        <span id="lbl-${sfx}">${label}</span>
        <button type="button" class="iCIMS_Button">Upload Resume</button>
        <input id="in-${sfx}" type="file" required>
        <div class="icims-items"></div></div>`;
      const input = container.querySelector("input") as HTMLInputElement;
      const trigger = container.querySelector("button") as HTMLButtonElement;
      applyHide(input, hideMode);
      if (opts?.disabledTrigger) trigger.disabled = true;
      let ch = 0;
      input.addEventListener("change", () => {
        ch++;
        const name = input.files?.[0]?.name;
        if (!name) return;
        setTimeout(() => {
          const item = document.createElement("span");
          item.className = "iCIMS_UploadedFile";
          item.textContent = name;
          container.querySelector(".icims-items")!.append(item);
          input.value = "";
        }, 60);
      });
      return { input, trigger, changes: () => ch };
    },
  },
  {
    id: "successfactors",
    host: "career.successfactors.com",
    mount(container, hideMode, opts) {
      const label = opts?.label ?? "Resume/CV";
      const sfx = opts?.idSuffix ?? "sf";
      container.innerHTML = `<div class="sapMUploadCollection" role="group" aria-labelledby="lbl-${sfx}">
        <span id="lbl-${sfx}">${label}</span>
        <div class="sapUiFup"><button type="button" class="sapMBtn">Upload</button>
        <input id="in-${sfx}" type="file" required></div>
        <div class="sf-items"></div></div>`;
      const input = container.querySelector("input") as HTMLInputElement;
      const trigger = container.querySelector("button") as HTMLButtonElement;
      applyHide(input, hideMode);
      if (opts?.disabledTrigger) trigger.disabled = true;
      let ch = 0;
      input.addEventListener("change", () => {
        ch++;
        const name = input.files?.[0]?.name;
        if (!name) return;
        setTimeout(() => {
          const item = document.createElement("div");
          item.className = "sapMUCItem";
          item.textContent = name;
          container.querySelector(".sf-items")!.append(item);
          input.value = "";
        }, 60);
      });
      return { input, trigger, changes: () => ch };
    },
  },
];

async function main(): Promise<void> {
  const stage = document.getElementById("stage")!;
  const modes: HideMode[] = ["display-none", "visibility-hidden", "aria-hidden"];

  for (const spec of ATS_SPECS) {
    // 1. All 3 hiding styles detected by scanForm + adapter registry
    for (const mode of modes) {
      resetUploadsSent();
      clearMarks();
      stage.innerHTML = "";
      const { input } = spec.mount(stage, mode, { idSuffix: `${spec.id}-${mode}` });
      const matched = matchUploadAdapter(input);
      const refs = scanForm(stage).refs.filter(r => r.info.kind === "file");
      check(
        `${spec.id} (${mode}): adapter resolved & scanForm detects hidden resume input`,
        matched?.adapter.id === spec.id && uploadSeen(input) && refs.length === 1 && refs[0]!.els[0] === input && isResumeField(refs[0]!.info),
        `adapter=${matched?.adapter.id} seen=${uploadSeen(input)} refs=${J(refs.map(r => r.info.label))}`,
      );
    }

    // 2. Disabled trigger keeps hidden input unseen
    resetUploadsSent();
    stage.innerHTML = "";
    const dis = spec.mount(stage, "display-none", { disabledTrigger: true, idSuffix: `${spec.id}-dis` });
    const disRefs = scanForm(stage).refs.filter(r => r.info.kind === "file");
    check(`${spec.id}: disabled trigger hides file input from scanForm`, !uploadSeen(dis.input) && disRefs.length === 0, `seen=${uploadSeen(dis.input)} refs=${disRefs.length}`);

    // 3. Non-resume/non-cover hidden upload (Transcript) stays hidden
    resetUploadsSent();
    stage.innerHTML = "";
    spec.mount(stage, "display-none", { label: "Transcript", idSuffix: `${spec.id}-tr` });
    const trRefs = scanForm(stage).refs.filter(r => r.info.kind === "file");
    check(`${spec.id}: hidden Transcript upload stays unseen (no false positive)`, trRefs.length === 0, `refs=${J(trRefs.map(r => r.info.label))}`);

    // 4. Async upload confirmation, formaudit with cleared input.files, and no duplicate upload
    resetUploadsSent();
    clearMarks();
    stage.innerHTML = "";
    const live = spec.mount(stage, "visibility-hidden", { idSuffix: `${spec.id}-fill` });
    const refs: FieldRef[] = scanForm(stage).refs;
    let asked = 0;
    const src = async (): Promise<ResumeFetch> => { asked++; return good; };
    beginFill();
    const out: FillOutcome | undefined = (await fillAll(refs, emptyBank(), spec.host, { resume: src, uploadMs: 1000 }))[0];
    check(
      `${spec.id}: fillAll confirms async upload after input.files is cleared`,
      out?.filled === true && out.review === true && out.check !== true && uploadItems(live.input) === 1 && (live.input.files?.length ?? 0) === 0 && asked === 1,
      `out=${J(out)} items=${uploadItems(live.input)} files=${live.input.files?.length} asked=${asked}`,
    );

    const audit = auditForm(refs);
    check(
      `${spec.id}: auditForm confirms attachment when input.files is empty`,
      audit.fileMissing === false && audit.isReadyToSubmit === true,
      J(audit),
    );

    asked = 0;
    const again = (await fillAll(refs, emptyBank(), spec.host, { resume: src, uploadMs: 500, overwrite: true }))[0];
    check(
      `${spec.id}: repeated Fill with overwrite leaves uploaded file alone (no duplicate upload)`,
      again?.reason === "has_value" && asked === 0 && live.changes() === 1,
      `again=${J(again)} asked=${asked} changes=${live.changes()}`,
    );
  }

  // 5. Stray hidden inputs outside any registered ATS widget stay hidden
  stage.innerHTML = `
    <div class="custom-portal"><button type="button">Attach</button><input type="file" id="stray-disp" style="display:none"></div>
    <div class="custom-portal"><button type="button">Attach</button><input type="file" id="stray-vis" style="visibility:hidden;width:1px;height:1px"></div>
    <div class="custom-portal"><button type="button">Attach</button><input type="file" id="stray-aria" aria-hidden="true" tabindex="-1"></div>
  `;
  const strayRefs = scanForm(stage).refs.filter(r => r.info.kind === "file");
  check("non-ATS widgets: stray hidden file inputs produce zero false positives", strayRefs.length === 0, J(strayRefs.map(r => r.info.label)));

  // 6. Real Greenhouse fixture (fixtures/greenhouse-anthropic-2026-10.html)
  const frame = document.createElement("iframe");
  frame.style.cssText = "width:100%;height:400px;border:1px solid #ccc";
  const loaded = new Promise<void>(r => frame.addEventListener("load", () => r(), { once: true }));
  frame.src = "fixtures/greenhouse-anthropic-2026-10.html";
  document.body.append(frame);
  await loaded;
  const d = frame.contentDocument!;
  const ghInput = d.getElementById("resume") as HTMLInputElement;
  ghInput.style.display = "none"; // simulate display:none hiding on real Greenhouse fixture
  const ghMatched = matchUploadAdapter(ghInput);
  const ghRefs = scanForm(d).refs.filter(r => r.els[0] === ghInput);
  check(
    "greenhouse real fixture: resolves greenhouse adapter and scans hidden #resume as Resume/CV",
    ghMatched?.adapter.id === "greenhouse" && ghRefs.length === 1 && ghRefs[0]!.info.label === "Resume/CV" && isResumeField(ghRefs[0]!.info),
    `adapter=${ghMatched?.adapter.id} label=${ghRefs[0]?.info.label}`,
  );
  frame.remove();
}

main().catch(e => { check("atsupload page ran to the end", false, String(e && (e as Error).stack || e)); }).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " ats upload checks";
});
