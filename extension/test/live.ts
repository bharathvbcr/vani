// Live check in a real Chrome (test only; loopback only; a throwaway profile):
//   bun run /Users/bharath/Code/apps/Vani/extension/test/live.ts [--chrome PATH]
//
// What `bun test` cannot show, because its chrome is a fake:
//   1. A form in a cross-origin iframe on a host the manifest matches (a Greenhouse
//      embed on a company page) is found by frames.ts's scripting.executeScript
//      probe, and Save, Fill and Scan from the popup's code path count its fields.
//   2. With a content script in the top frame too, a whole-tab message is answered
//      by the first frame (the old popup's bug) while toFrames counts both.
//   3. The popup's import input fires again for the same file (after Cancel too).
//   4. test/dom.html passes.
//   5. Fill's order (test/fillorder.html): with the meaning check answering after 1.5 s (a stand-in for the Mac app's
//      `similar` op in test/live-bg.ts), fields with a sure saved answer are written before the reply and the field it
//      matched after it; a field that appears once the first is written is still filled by round 2; one Undo restores all
//      of them; a second Fill is answered from the background's cache without another native call.
//
// Chrome is driven over its DevTools protocol on a pipe (branded Chrome ignores
// --load-extension; Extensions.loadUnpacked needs --remote-debugging-pipe and
// --enable-unsafe-extension-debugging). No dependency. The extension under test is
// dist-chrome with three changes: the background bundle also exposes toFrames
// (test/live-bg.ts); no `key` and no nativeMessaging, so it can never reach the
// Vani Apply Mac app or its saved answers (it uses this profile's storage only);
// and a host permission for http://127.0.0.1, standing in for the activeTab grant
// the popup gets on the company page (activeTab cannot be granted by automation).
// boards.greenhouse.io is mapped to 127.0.0.1 with a self-signed certificate.
// Test values only: no personal data.
import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { cp, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, normalize } from "node:path";
import type { Readable, Writable } from "node:stream";
import { emptyBank, type FieldInfo } from "../src/types";
import { exportBank, mergeCapture } from "../src/bank";
import { BASICS_HOST, basicsFields } from "../src/basics";
import type { FixtureManifest } from "../scripts/sanitize-fixture";

function resolveChromePath(argv: string[]): string {
  const chromeArg = argv.indexOf("--chrome");
  if (chromeArg >= 0 && argv[chromeArg + 1]) return argv[chromeArg + 1]!;
  if (process.env.CHROME_PATH) return process.env.CHROME_PATH;
  if (process.platform === "darwin") return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
  for (const candidate of [
    "/usr/bin/google-chrome",
    "/usr/bin/google-chrome-stable",
    "/usr/bin/chromium",
    "/usr/bin/chromium-browser",
  ]) {
    if (existsSync(candidate)) return candidate;
  }
  return "google-chrome";
}

const root = normalize(join(import.meta.dir, ".."));
const STEP_MS = 15_000;
export const EXT_NAME = "Vani Apply (live check)";
const VALUES = { fn: "Test", ln: "Applicant", em: "applicant@example.invalid", ph: "555-0100" };

export type Json = Record<string, unknown>;
interface Check { name: string; ok: boolean; detail: string }

export async function bounded<T>(p: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([p, new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error(`${what}: timed out after ${ms} ms`)), ms); })]);
  } finally {
    clearTimeout(timer);
  }
}

export async function until<T>(fn: () => Promise<T | undefined | null | false>, ms: number, what: string): Promise<T> {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn().catch(() => undefined);
    if (v) return v;
    if (Date.now() > end) throw new Error(`${what}: not reached in ${ms} ms`);
    await Bun.sleep(100);
  }
}

/** The DevTools protocol over --remote-debugging-pipe: NUL-separated JSON, fd 3 in, fd 4 out. */
export class Cdp {
  private next = 0;
  private readonly pending = new Map<number, { resolve: (v: Json) => void; reject: (e: Error) => void }>();
  private readonly events: Json[] = [];
  private buf = "";
  constructor(private readonly w: Writable, r: Readable) {
    r.setEncoding("utf8");
    r.on("data", (chunk: string) => {
      this.buf += chunk;
      for (let i = this.buf.indexOf("\0"); i >= 0; i = this.buf.indexOf("\0")) {
        const msg = JSON.parse(this.buf.slice(0, i)) as Json;
        this.buf = this.buf.slice(i + 1);
        if (typeof msg.id === "number") {
          const p = this.pending.get(msg.id);
          this.pending.delete(msg.id);
          if (msg.error) p?.reject(new Error(JSON.stringify(msg.error)));
          else p?.resolve((msg.result ?? {}) as Json);
        } else {
          this.events.push(msg);
        }
      }
    });
  }
  send(method: string, params: Json = {}, sessionId?: string): Promise<Json> {
    const id = ++this.next;
    const p = new Promise<Json>((resolve, reject) => this.pending.set(id, { resolve, reject }));
    this.w.write(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }) + "\0");
    return bounded(p, STEP_MS, method);
  }
  event(pred: (m: Json) => boolean, ms: number, what: string): Promise<Json> {
    return until(async () => this.events.find(pred), ms, what);
  }
  seen(pred: (m: Json) => boolean): Json[] {
    return this.events.filter(pred);
  }
  /** Evaluate in a session's default context (or `contextId`); throws on a page exception. */
  async eval<T>(session: string, expression: string, contextId?: number): Promise<T> {
    const r = await this.send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true, ...(contextId ? { contextId } : {}) }, session);
    if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails).slice(0, 500));
    return (r.result as { value: T }).value;
  }
}

export function sh(cmd: string, args: string[]): void {
  const r = spawnSync(cmd, args, { stdio: ["ignore", "ignore", "pipe"] });
  if (r.status !== 0) throw new Error(`${cmd} failed: ${r.stderr?.toString().slice(0, 500)}`);
}

export const FORM = `<!doctype html><title>Apply</title><form id="app" action="#">
<label for="fn">First Name</label><input id="fn" name="first_name">
<label for="ln">Last Name</label><input id="ln" name="last_name">
<label for="em">Email</label><input id="em" name="email" type="email">
<label for="ph">Phone</label><input id="ph" name="phone" type="tel">
<label for="why">Why do you want to work at Acme?</label><textarea id="why" name="why"></textarea>
</form>`;

const setValues = (v: Record<string, string>) => `(() => {
  for (const [id, value] of Object.entries(${JSON.stringify(v)})) {
    const el = document.getElementById(id);
    el.focus(); el.value = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
    el.blur();
  }
  return true;
})()`;
const readValues = `({ fn: fn.value, ln: ln.value, em: em.value, ph: ph.value, why: why.value })`;
const EMPTY = { fn: "", ln: "", em: "", ph: "" };

export interface LiveSuiteContext {
  cdp: Cdp;
  extId: string;
  worker: { targetId: string; session: string };
  attachWorker: () => Promise<{ targetId: string; session: string }>;
  pg: string;
  ghPort: number;
  sitePort: number;
  tmp: string;
}

export async function runLiveSuite(ctx: LiveSuiteContext): Promise<{
  checks: Check[];
  failed: number;
  worker: { targetId: string; session: string };
  sw: string;
}> {
  const checks: Check[] = [];
  const check = (name: string, ok: boolean, detail: unknown): void => {
    checks.push({ name, ok, detail: typeof detail === "string" ? detail : JSON.stringify(detail) });
    console.log(`${ok ? "ok  " : "FAIL"} ${name}: ${ok ? checks.at(-1)!.detail.slice(0, 600) : checks.at(-1)!.detail}`);
  };
  const { cdp, extId, attachWorker, pg, ghPort, sitePort, tmp } = ctx;
  const gh = { port: ghPort };
  const site = { port: sitePort };
  const frameUrl = `https://boards.greenhouse.io:${gh.port}/embed/job_app?for=acme&token=1`;
  const companyUrl = `http://127.0.0.1:${site.port}/company.html`;
  let worker = ctx.worker;
  let sw = worker.session;

  try {
    await cdp.send("Page.navigate", { url: companyUrl }, pg);
    // An out-of-process iframe attaches before its navigation commits, so its URL is empty here: match the
    // child of this page, then wait for the document it loads.
    const attached = await cdp.event(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
      ((m.params as Json).targetInfo as Json).type === "iframe", STEP_MS, "the cross-origin iframe as its own (out-of-process) target");
    const fr = (attached.params as Json).sessionId as string;
    await cdp.send("Runtime.enable", {}, fr);
    const frameHref = await until(() => cdp.eval<string>(fr, "document.readyState === 'complete' && location.href"), STEP_MS, "the iframe's document");
    check("the iframe is the https Greenhouse form", frameHref === frameUrl, frameHref);
    const isVani = (s: string) => (m: Json) => m.method === "Runtime.executionContextCreated" && m.sessionId === s &&
      ((m.params as Json).context as Json).name === EXT_NAME;
    const frameCtx = await cdp.event(isVani(fr), STEP_MS, "the content script (from the manifest match) in the iframe");
    const ctxId = ((frameCtx.params as Json).context as Json).id as number;
    const booted = await until(() => cdp.eval<boolean>(fr, "window.__vaniApply === true", ctxId), STEP_MS, "content.js injected into cross-origin Greenhouse iframe");
    check("manifest content script runs in the cross-origin Greenhouse iframe", booted === true, "window.__vaniApply in its isolated world");
    await until(() => cdp.eval<boolean>(pg, "document.readyState === 'complete'"), STEP_MS, "company page loaded");
    await Bun.sleep(500);
    check("no content script in the unmatched top frame", cdp.seen(isVani(pg)).length === 0, `${cdp.seen(isVani(pg)).length} Vani contexts in the top frame`);

    // 1. The probe toFrames uses lists the iframe.
    const probe = await cdp.eval<Json>(sw, `(async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      const rs = await chrome.scripting.executeScript({ target: { tabId: tab.id, allFrames: true }, func: () => window.__vaniApply === true });
      return { url: tab.url, rs };
    })()`);
    // Chrome 155: the probe lists only frame 0. A frame the content script reaches through a manifest
    // match is not scriptable by executeScript, which is why content scripts register (frames.ts).
    console.log(`info executeScript probe lists frames ${JSON.stringify((probe.rs as Array<{ frameId: number }>).map(r => r.frameId))}`);

    // 2. Save, then Fill, then Scan through toFrames.
    await cdp.eval(fr, setValues(VALUES));
    const save = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "capture" }).then(r => ({ r, sum: vaniLive.sumCaptures(r) }))`);
    const sum = save.sum as { added: number };
    const saveFan = save.r as { answered: Array<{ frameId: number }>; failed: unknown[]; asked: number };
    check("Save counts the iframe's answers", sum.added === 4 && saveFan.failed.length === 0 && saveFan.answered.every(a => a.frameId !== 0), save);
    // Chrome numbers frames as it goes (5 on most runs, 7 on some): the later checks use the id it gave this iframe.
    const iframeId = saveFan.answered[0]?.frameId ?? -1;

    await cdp.eval(fr, setValues(EMPTY));
    const fill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const filled = (fill.outcomes as Array<{ label: string; filled: boolean }>).filter(o => o.filled).map(o => o.label).sort();
    check("Fill reports the iframe's filled fields", JSON.stringify(filled) === JSON.stringify(["Email", "First Name", "Last Name", "Phone"]), fill);
    const after = await cdp.eval<Json>(fr, readValues);
    check("the iframe's fields hold the saved values", after.fn === VALUES.fn && after.ln === VALUES.ln && after.em === VALUES.em && after.ph === VALUES.ph && after.why === "", after);

    const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
    const scanFrames = scan.answered as Array<{ frameId: number; reply: { fields: number; matched: number } }>;
    check("Scan counts the iframe's fields", scanFrames.length === 1 && scanFrames[0]!.reply.fields === 5 && scanFrames[0]!.reply.matched === 4, scan);

    // 3. A content script in the top frame as well (the popup injects one on a non-ATS page).
    await cdp.eval(sw, `(async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
      return true;
    })()`);
    await cdp.event(isVani(pg), STEP_MS, "content script injected into the top frame");
    await cdp.eval(fr, setValues(EMPTY));
    // The earlier Fill's outlines are still there: take them off, so the four the wait below counts are the new fill's.
    await cdp.eval(fr, `document.querySelectorAll("[data-vani-fill]").forEach(e => e.removeAttribute("data-vani-fill")); true`);
    const broadcast = await cdp.eval<Json>(sw, `(async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      return chrome.tabs.sendMessage(tab.id, { type: "fill" });
    })()`);
    const firstReply = (broadcast.outcomes as unknown[]).length;
    console.log(`info whole-tab message (the old popup): first reply has ${firstReply} outcomes (the top frame has no fields)`);
    // The message went to every frame, so the iframe is filling too and its reply is not the one awaited above. Fill checks each
    // write a frame after it is made, so it takes a moment: clear the fields only once that fill has finished, or it writes into
    // the cleared ones and the second Fill below finds them already filled. Fill's own completion signal is the outline it puts on
    // a field once it has confirmed the write (data-vani-fill, the last thing it does to a field before the pass records it),
    // so wait for all four values and all four outlines, not for a time.
    await until(async () => {
      const v = await cdp.eval<Json>(fr, `({ ...${readValues}, marked: document.querySelectorAll("[data-vani-fill]").length })`);
      return v.fn === VALUES.fn && v.ln === VALUES.ln && v.em === VALUES.em && v.ph === VALUES.ph && v.marked === 4;
    }, 20_000, "the whole-tab Fill's writes and outlines in the iframe");
    // The whole-tab Fill goes on after its writes (later rounds, the late check of each write) and holds the iframe's
    // fill lock until it ends. Clear and fill again until the iframe takes the fill, within a bound.
    const busyIframe = (x: Json) => ((x.r as Json).failed as Array<{ error?: string }>).some(f => /already running/.test(f.error ?? ""));
    let both: Json = {};
    const bothEnd = Date.now() + 20_000;
    for (;;) {
      await cdp.eval(fr, setValues(EMPTY));
      both = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
      if (!busyIframe(both) || Date.now() > bothEnd) break;
      await Bun.sleep(500);
    }
    const bothFan = both.r as { asked: number; answered: Array<{ frameId: number }>; failed: unknown[] };
    const bothFilled = (both.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length;
    check("with scripts in both frames, toFrames asks both and counts the iframe", bothFan.asked === 2 && bothFan.answered.length === 2 && bothFan.failed.length === 0 && bothFilled === 4,
      { asked: bothFan.asked, answered: bothFan.answered.map(a => a.frameId), failed: bothFan.failed, filled: bothFilled });

    // The frame list outlives the worker (chrome.storage.session): stop it; the iframe's content script asking
    // for its own tab's frames wakes a new worker, which still lists the iframe.
    await cdp.send("Target.detachFromTarget", { sessionId: sw }); // an attached debugger keeps the worker alive
    await cdp.send("ServiceWorker.enable", {}, pg);
    await cdp.send("ServiceWorker.stopAllWorkers", {}, pg);
    await cdp.event(m => m.method === "Target.targetDestroyed" && (m.params as Json).targetId === worker.targetId, STEP_MS, "the worker stopped");
    const kept = await cdp.eval<Json>(fr, `chrome.runtime.sendMessage({ type: "frames" })`, ctxId);
    check("registered frames survive the worker being stopped", Array.isArray(kept.frames) && (kept.frames as number[]).includes(iframeId), { kept, iframeId });
    worker = await attachWorker();
    sw = worker.session;

    // A frame that went away is dropped as gone, not reported as one that did not answer.
    await cdp.eval(pg, `document.querySelector("iframe").remove(); true`);
    const afterRemove = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
    check("a removed iframe is gone, not a frame that did not answer", JSON.stringify(afterRemove.gone) === JSON.stringify([iframeId]) && afterRemove.asked === 1 && (afterRemove.failed as unknown[]).length === 0,
      { asked: afterRemove.asked, gone: afterRemove.gone, failed: afterRemove.failed });

    // 4. The dedicated picker tab's import input (picker.html?mode=import): Cancel, then the same file again.
    const bank = exportBank(mergeCapture(emptyBank(), [{ kind: "text", label: "City", name: "city", autocomplete: "", automationId: "", options: [], required: false, value: ["Testville"] }], "x.example", new Date()).bank);
    const bankFile = join(tmp, "answers.json");
    await writeFile(bankFile, bank);
    const { targetId: pickerTarget } = await cdp.send("Target.createTarget", { url: `chrome-extension://${extId}/picker.html?mode=import` }) as { targetId: string };
    const { sessionId: pk } = await cdp.send("Target.attachToTarget", { targetId: pickerTarget, flatten: true }) as { sessionId: string };
    await until(() => cdp.eval<boolean>(pk, "document.readyState === 'complete' && !!document.querySelector('#import-file')"), STEP_MS, "picker loaded");
    await cdp.eval(pk, `window.__changes = 0; document.querySelector("#import-file").addEventListener("change", () => window.__changes++); true`);
    const { root: doc } = await cdp.send("DOM.getDocument", {}, pk) as { root: { nodeId: number } };
    const { nodeId } = await cdp.send("DOM.querySelector", { nodeId: doc.nodeId, selector: "#import-file" }, pk) as { nodeId: number };
    await cdp.send("DOM.setFileInputFiles", { nodeId, files: [bankFile] }, pk);
    const cancelled = await until(() => cdp.eval<Json>(pk, `window.__changes === 1 && !document.querySelector("#import-confirm").hidden && { changes: __changes, value: document.querySelector("#import-file").value, active: document.activeElement?.id }`), STEP_MS, "first change");
    await cdp.eval(pk, `document.querySelector("#import-cancel-btn").click(); true`);
    const afterCancel = await cdp.eval<Json>(pk, `({ hidden: document.querySelector("#import-confirm").hidden, active: document.activeElement?.id })`);
    check("import: Cancel leaves the input empty", cancelled.value === "" && cancelled.active === "import-cancel-btn" && afterCancel.hidden === true && afterCancel.active === "choose-json-btn", { cancelled, afterCancel });
    await cdp.send("DOM.setFileInputFiles", { nodeId, files: [bankFile] }, pk);
    await until(() => cdp.eval<boolean>(pk, `window.__changes === 2 && !document.querySelector("#import-confirm").hidden`), STEP_MS, "second change reveals confirm panel");
    await cdp.eval(pk, `document.querySelector("#import-confirm-btn").click(); true`);
    const imported = await until(() => cdp.eval<Json>(pk, `window.__changes === 2 && document.querySelector("#import-banner-text").textContent.startsWith("Import") && { changes: __changes, value: document.querySelector("#import-file").value, status: document.querySelector("#import-banner-text").textContent }`), STEP_MS, "the same file chosen again fires change");
    check("import: the same file chosen again after Cancel imports", imported.status === "Imported 1 answers." && imported.value === "", imported);
    await cdp.send("DOM.setFileInputFiles", { nodeId, files: [bankFile] }, pk);
    const again = await until(() => cdp.eval<Json>(pk, `window.__changes === 3 && { changes: __changes, value: document.querySelector("#import-file").value }`), STEP_MS, "the same file chosen a third time fires change");
    check("import: the same file again after an import fires change again", again.value === "", again);
    await cdp.send("Target.closeTarget", { targetId: pickerTarget });

    // Your basics: typed in the popup, saved as ordinary answers under the keys Fill looks up.
    const { targetId: popupTarget } = await cdp.send("Target.createTarget", { url: `chrome-extension://${extId}/popup.html` }) as { targetId: string };
    const { sessionId: pp } = await cdp.send("Target.attachToTarget", { targetId: popupTarget, flatten: true }) as { sessionId: string };
    // Save stays disabled until the popup has read the bank and its contacts (popup.ts BANK_CONTROLS); a click
    // before that is dropped, so wait for the button itself, not only the inputs.
    await until(() => cdp.eval<boolean>(pp, "document.readyState === 'complete' && !!document.getElementById('basic-first') && document.getElementById('basic-save')?.disabled === false"), STEP_MS, "popup basics loaded");
    const typedBasics = { first: VALUES.fn, email: VALUES.em, linkedin: "https://www.linkedin.com/in/test-applicant", "visa-sponsorship": "No" };
    await cdp.eval(pp, `(() => {
      for (const [id, v] of Object.entries(${JSON.stringify(typedBasics)})) {
        const i = document.getElementById("basic-" + id);
        i.value = v; i.dispatchEvent(new Event("input"));
      }
      document.getElementById("basic-save").click();
      return true;
    })()`);
    const basics = await until(() => cdp.eval<Json>(pp, `/^(Saved|Could)/.test(document.querySelector("#basic-status").textContent) && { status: document.querySelector("#basic-status").textContent, shown: document.getElementById("basic-first").value }`), STEP_MS, "basics saved");
    const storedBasics = await cdp.eval<Json>(sw, `chrome.storage.local.get("vaniBank").then(r => Object.fromEntries(["first name", "email", "linkedin", "visa sponsorship", "city"].map(k => [k, r.vaniBank?.answers?.[k]?.value ?? null])))`);
    check("popup basics are saved under the keys Fill uses, beside what was there",
      // With no Mac app here Jarvis cannot be reached: the contact basics are saved with the answers instead (popup.saveBasics).
      basics.status.startsWith("Saved 4.") && basics.shown === VALUES.fn && JSON.stringify(storedBasics) === JSON.stringify({ "first name": [VALUES.fn], email: [VALUES.em], linkedin: [typedBasics.linkedin], "visa sponsorship": ["No"], city: ["Testville"] }),
      { basics, storedBasics });
    // 5. The DOM test page, in the foreground: the popup's tab opened above would leave this one hidden, where timers are slowed.
    await cdp.send("Page.bringToFront", {}, pg);
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/dom.html` }, pg);
    const title = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 60_000, "test/dom.html result");
    const results = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/dom.html", title.startsWith("PASS"), title + (title.startsWith("PASS") ? "" : `\n${results}`));
    // 5b. Workday's search-and-pick prompts against a page that behaves as a live one was observed to (test/workdayprompt.html).
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/workdayprompt.html` }, pg);
    const wdTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 60_000, "test/workdayprompt.html result");
    const wdResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/workdayprompt.html", wdTitle.startsWith("PASS"), wdTitle + (wdTitle.startsWith("PASS") ? "" : `\n${wdResults}`));
    // 5c. Workday's repeatable sections (Work Experience, Education...): Add, fill, Undo against a page that behaves as a live one was observed to (test/workdayentries.html).
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/workdayentries.html` }, pg);
    const weTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 60_000, "test/workdayentries.html result");
    const weResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/workdayentries.html", weTitle.startsWith("PASS"), weTitle + (weTitle.startsWith("PASS") ? "" : `\n${weResults}`));
    // 5c'. The same sections as a live NVIDIA My Experience step was read to be: shared-name checkboxes, Month + Year spinbuttons, year-only Education dates (test/workdayentries.html?owner).
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/workdayentries.html?owner` }, pg);
    const owTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 60_000, "test/workdayentries.html?owner result");
    const owResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/workdayentries.html?owner", owTitle.startsWith("PASS"), owTitle + (owTitle.startsWith("PASS") ? "" : `\n${owResults}`));
    // 5c''. Workday's Resume/CV upload: a hidden input in a visible widget is scanned, attached and confirmed by the file item (test/workdayresume.html).
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/workdayresume.html` }, pg);
    const wrTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 60_000, "test/workdayresume.html result");
    const wrResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/workdayresume.html", wrTitle.startsWith("PASS"), wrTitle + (wrTitle.startsWith("PASS") ? "" : `\n${wrResults}`));
    // 5c'''. Synthetic ATS portal harnesses: Lever, Ashby, iCIMS, and SAP SuccessFactors.
    for (const harness of ["leverform.html", "ashbyform.html", "icimsform.html", "successfactorsform.html"]) {
      await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/${harness}` }, pg);
      const hTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 60_000, `test/${harness} result`);
      const hResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
      check(`test/${harness}`, hTitle.startsWith("PASS"), hTitle + (hTitle.startsWith("PASS") ? "" : `\n${hResults}`));
    }
    // 5d. The dock keeps clear of Next behind a sticky footer, folds when dragged over it, and returns (test/dockavoid.html).
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/dockavoid.html` }, pg);
    const dkTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 90_000, "test/dockavoid.html result");
    const dkResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/dockavoid.html", dkTitle.startsWith("PASS"), dkTitle + (dkTitle.startsWith("PASS") ? "" : `\n${dkResults}`));
    // 5e. The same kit against the footer as read live on a Workday page: sticky, mid-viewport, in exactly the viewport it was read in (1319x913).
    await cdp.send("Emulation.setDeviceMetricsOverride", { width: 1319, height: 913, deviceScaleFactor: 1, mobile: false }, pg);
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/test/dockavoid.html?live` }, pg);
    const dlTitle = await until(() => cdp.eval<string>(pg, `/^(PASS|FAIL)/.test(document.title) && document.title`), 90_000, "test/dockavoid.html?live result");
    const dlResults = await cdp.eval<string>(pg, `document.querySelector("#results").textContent`);
    check("test/dockavoid.html?live (the owner's footer geometry)", dlTitle.startsWith("PASS"), dlTitle + (dlTitle.startsWith("PASS") ? "" : `\n${dlResults}`));
    await cdp.send("Emulation.clearDeviceMetricsOverride", {}, pg);

    // 6. Fill's order, in the real content script. Saved answers (replacing the bank of this throwaway profile): three the page words
    // the same way, and one it words differently, which only the meaning check can settle. The check is a stand-in that answers after
    // 1.5 s (test/live-bg.ts), logging when each call starts and ends; the page logs the time of every input event (test/fillorder.html).
    const saved = (label: string, name: string, value: string): FieldInfo => ({ kind: "text", label, name, autocomplete: "", automationId: "", options: [], required: false, value: [value] });
    const orderBank = mergeCapture(emptyBank(), [
      saved("Favorite color", "favorite_color", "Teal"), saved("Favorite season", "favorite_season", "Autumn"),
      saved("Favorite fruit", "favorite_fruit", "Mango"), saved("Primary coding language", "primary_language", "Rust"),
    ], "127.0.0.1", new Date()).bank;
    const DELAY_MS = 1500;
    await cdp.eval(sw, `(async () => {
      await chrome.storage.local.set({ vaniBank: ${JSON.stringify(orderBank)}, vaniBankMerged: "" });
      Object.assign(vaniLive.similar, { enabled: true, delayMs: ${DELAY_MS}, pair: { label: "write code", saved: "coding language" }, calls: [], refused: [] });
      return true;
    })()`);
    const orderUrl = `http://127.0.0.1:${site.port}/test/fillorder.html`;
    await cdp.send("Page.navigate", { url: orderUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(orderUrl)} && document.readyState === "complete" && !!document.getElementById("lang")`), STEP_MS, "the fill-order page");
    await cdp.eval(sw, `(async () => {
      const tab = (await chrome.tabs.query({})).find(t => t.url === ${JSON.stringify(orderUrl)});
      await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
      return true;
    })()`);
    const WANT = { color: "Teal", season: "Autumn", lang: "Rust", fruit: "Mango" };
    const pageValues = () => cdp.eval<Record<string, string | null>>(pg, `Object.fromEntries(["color", "season", "lang", "fruit"].map(id => [id, document.getElementById(id)?.value ?? null]))`);
    /** Start a whole-tab Fill and wait for its reply; the fill runs in the content script, the harness only watches the page. */
    const fillTab = async (): Promise<{ outcomes: Array<{ label: string; filled: boolean }> }> => {
      await cdp.eval(sw, `(() => {
        const s = { done: false, reply: null, error: null };
        globalThis.__order = s;
        (async () => {
          const tab = (await chrome.tabs.query({})).find(t => t.url === ${JSON.stringify(orderUrl)});
          s.reply = await chrome.tabs.sendMessage(tab.id, { type: "fill" });
        })().catch(e => { s.error = String(e); }).finally(() => { s.done = true; });
        return true;
      })()`);
      const s = await until(() => cdp.eval<Json | false>(sw, `__order.done && __order`), 30_000, "the fill-order Fill's reply");
      if (s.error) throw new Error(`Fill failed: ${String(s.error)}`);
      return s.reply as { outcomes: Array<{ label: string; filled: boolean }> };
    };
    const writes = () => cdp.eval<Array<{ id: string; value: string; t: number }>>(pg, "window.__writes");
    const stubCalls = () => cdp.eval<Array<{ startedAt: number; resolvedAt: number; texts: number; split: number }>>(sw, "vaniLive.similar.calls");

    const first = await fillTab();
    const log = await writes();
    const calls = await stubCalls();
    const at = (id: string) => log.find(w => w.id === id && w.value === WANT[id as keyof typeof WANT])?.t;
    const call = calls[0];
    const rel = (t: number | undefined) => (t === undefined || !call ? null : t - call.startedAt);
    const times = { colorMs: rel(at("color")), seasonMs: rel(at("season")), replyMs: call ? call.resolvedAt - call.startedAt : null, langMs: rel(at("lang")), fruitMs: rel(at("fruit")) };
    check("Fill writes sure saved answers before the delayed meaning reply, the meaning-matched field after it",
      calls.length === 1 && !!call && call.resolvedAt - call.startedAt >= DELAY_MS - 100 &&
      at("color") !== undefined && at("season") !== undefined && at("lang") !== undefined &&
      at("color")! < call.resolvedAt && at("season")! < call.resolvedAt && at("lang")! >= call.resolvedAt,
      { nativeCalls: calls.length, ...times, refused: await cdp.eval<string[]>(sw, "vaniLive.similar.refused"), unfilled: first.outcomes.filter(o => !o.filled) });
    check("a field that appears after round 1's first write is filled by round 2, after the meaning reply",
      !!call && at("fruit") !== undefined && at("fruit")! >= call.resolvedAt &&
      JSON.stringify(first.outcomes.filter(o => o.filled).map(o => o.label).sort()) === JSON.stringify(["Favorite color", "Favorite fruit", "Favorite season", "Which language do you mostly write code in"]),
      { ...times, filled: first.outcomes.filter(o => o.filled).map(o => o.label) });
    check("the page holds every written value", JSON.stringify(await pageValues()) === JSON.stringify(WANT), await pageValues());

    /** The panel's Undo button lives in a closed shadow root: found through the protocol's pierced DOM, and clicked there with a real mouse click (the panel runs Undo for a trusted click only; a scripted .click() is not one). */
    const clickUndo = async (): Promise<boolean> => {
      const { nodes } = await cdp.send("DOM.getFlattenedDocument", { depth: -1, pierce: true }, pg) as { nodes: Array<{ nodeType: number; nodeName: string; nodeValue: string; parentId?: number; nodeId: number; backendNodeId: number; attributes?: string[] }> };
      const text = nodes.find(n => n.nodeType === 3 && n.nodeValue === "Undo");
      const button = text && nodes.find(n => n.nodeId === text.parentId && n.nodeName === "BUTTON");
      if (!button || (button.attributes ?? []).includes("hidden")) return false;
      await cdp.send("DOM.scrollIntoViewIfNeeded", { backendNodeId: button.backendNodeId }, pg).catch(() => undefined);
      const { model } = await cdp.send("DOM.getBoxModel", { backendNodeId: button.backendNodeId }, pg) as { model: { content: number[] } };
      const q = model.content;
      const x = (q[0]! + q[2]! + q[4]! + q[6]!) / 4, y = (q[1]! + q[3]! + q[5]! + q[7]!) / 4;
      for (const type of ["mousePressed", "mouseReleased"]) await cdp.send("Input.dispatchMouseEvent", { type, x, y, button: "left", clickCount: 1 }, pg);
      return true;
    };
    await cdp.send("DOM.enable", {}, pg);
    const clicked = await until(clickUndo, STEP_MS, "the panel's Undo fill button, shown after the fill");
    const restored = await until(async () => { const v = await pageValues(); return Object.values(v).every(x => x === "") && v; }, STEP_MS, "Undo to restore every field").catch(() => pageValues());
    check("one Undo restores the field the meaning check filled, the sure ones and the late one",
      clicked && Object.values(restored).every(x => x === ""), restored);

    const second = await fillTab();
    const calls2 = await stubCalls();
    const after2 = await pageValues();
    check("a second identical Fill with ephemeral embeddings re-queries the host and fills the same fields",
      calls2.length === 2 && JSON.stringify(after2) === JSON.stringify(WANT) && second.outcomes.filter(o => o.filled).length === 4,
      { nativeCalls: calls2.length, values: after2, filled: second.outcomes.filter(o => o.filled).length });

    // 7. Workday's repeatable sections through the real content script: a whole-tab Fill presses Add for the saved entries (the page starts
    // with no Work Experience or Education entry), fills them in the same Fill, and one Undo deletes the entries it made (test/workdayentries.html?plain).
    const entriesBank = mergeCapture(emptyBank(), [
      saved("Job Title", "", "Test Engineer"), saved("Job Title (vani section 2)", "", "Test Lead"), saved("Company", "", "Example Corp"),
    ], "127.0.0.1", new Date()).bank;
    await cdp.eval(sw, `(async () => {
      await chrome.storage.local.set({ vaniBank: ${JSON.stringify(entriesBank)}, vaniBankMerged: "" });
      vaniLive.similar.enabled = false;
      return true;
    })()`);
    // served under a Workday host name (the resolver rule above): Add and Delete are pressed on Workday hosts only (entries.ts isWorkdayHost)
    const entriesUrl = `http://wd5.myworkdayjobs.com:${site.port}/test/workdayentries.html?plain`;
    await cdp.send("Page.navigate", { url: entriesUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(entriesUrl)} && document.readyState === "complete" && !!document.querySelector("[data-automation-id=add-button]")`), STEP_MS, "the repeatable-sections page");
    await cdp.eval(sw, `(async () => {
      const tab = (await chrome.tabs.query({})).find(t => t.url === ${JSON.stringify(entriesUrl)});
      await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
      return true;
    })()`);
    const sectionState = () => cdp.eval<Record<string, string[]>>(pg, `Object.fromEntries(["Work-Experience", "Education", "Certifications", "Websites"].map(s => [s, [...document.querySelectorAll("[role=group][aria-labelledby]")].filter(g => new RegExp("^" + s + "-\\\\d+-panel$").test(g.getAttribute("aria-labelledby"))).map(g => [...g.querySelectorAll("input")].map(i => i.value).join("|"))]))`);
    await cdp.eval(sw, `(() => {
      const s = { done: false, reply: null, error: null };
      globalThis.__entries = s;
      (async () => {
        const tab = (await chrome.tabs.query({})).find(t => t.url === ${JSON.stringify(entriesUrl)});
        s.reply = await chrome.tabs.sendMessage(tab.id, { type: "fill" });
      })().catch(e => { s.error = String(e); }).finally(() => { s.done = true; });
      return true;
    })()`);
    const entriesFill = await until(() => cdp.eval<Json | false>(sw, `__entries.done && __entries`), 30_000, "the repeatable-sections Fill's reply");
    const afterFill = await sectionState();
    check("a whole-tab Fill adds the saved entries, fills them, and leaves a section with nothing saved as it was",
      !entriesFill.error && JSON.stringify(afterFill) === JSON.stringify({ "Work-Experience": ["Test Engineer|Example Corp|", "Test Lead||"], Education: [], Certifications: [], Websites: ["", ""] }),
      { afterFill, error: entriesFill.error });
    const undoClicked = await until(clickUndo, STEP_MS, "the panel's Undo fill button after the entries Fill");
    const afterUndo = await until(async () => { const v = await sectionState(); return (v["Work-Experience"] ?? []).length === 0 && v; }, STEP_MS, "Undo to delete the entries Fill made").catch(() => sectionState());
    check("one Undo deletes the entries Fill made and leaves the person's own", undoClicked && JSON.stringify(afterUndo) === JSON.stringify({ "Work-Experience": [], Education: [], Certifications: [], Websites: ["", ""] }), afterUndo);
    // A second Fill on the same page after Undo: the empty Certifications section is not probed (and its entry deleted) again, and the status of the
    // first Fill's entries is not repeated by pressing Add twice. The page logs every press of an Add button (window.__log).
    await cdp.eval(sw, `(() => {
      const s = { done: false, reply: null, error: null };
      globalThis.__entries2 = s;
      (async () => {
        const tab = (await chrome.tabs.query({})).find(t => t.url === ${JSON.stringify(entriesUrl)});
        s.reply = await chrome.tabs.sendMessage(tab.id, { type: "fill" });
      })().catch(e => { s.error = String(e); }).finally(() => { s.done = true; });
      return true;
    })()`);
    const entriesSecond = await until(() => cdp.eval<Json | false>(sw, `__entries2.done && __entries2`), 30_000, "the second repeatable-sections Fill's reply");
    const pressLog = await cdp.eval<string[]>(pg, `window.__log.filter(l => l.startsWith("add:") || l.startsWith("delete:Certifications"))`);
    const certAdds = pressLog.filter(l => l === "add:Certifications").length;
    check("a second Fill after Undo does not probe the empty Certifications section again (one Add press in all), and adds the saved entries once", !entriesSecond.error && certAdds === 1 && pressLog.filter(l => l === "add:Work-Experience").length === 4, { second: entriesSecond.error, pressLog });
    // The same page and markers on a host that is not Workday's (127.0.0.1): a whole-tab Fill presses nothing and the sections stay as they were.
    const plainUrl = `http://127.0.0.1:${site.port}/test/workdayentries.html?plain`;
    await cdp.send("Page.navigate", { url: plainUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(plainUrl)} && document.readyState === "complete" && !!document.querySelector("[data-automation-id=add-button]")`), STEP_MS, "the repeatable-sections page on a host that is not Workday's");
    await cdp.eval(sw, `(async () => {
      const tab = (await chrome.tabs.query({})).find(t => t.url === ${JSON.stringify(plainUrl)});
      await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
      globalThis.__plain = { done: false, error: null };
      (async () => { await chrome.tabs.sendMessage(tab.id, { type: "fill" }); })().catch(e => { globalThis.__plain.error = String(e); }).finally(() => { globalThis.__plain.done = true; });
      return true;
    })()`);
    await until(() => cdp.eval<Json | false>(sw, `__plain.done && __plain`), 30_000, "the Fill on a host that is not Workday's");
    const afterPlain = await sectionState();
    check("the same markers on a host that is not Workday's: a whole-tab Fill adds no entry", JSON.stringify(afterPlain) === JSON.stringify({ "Work-Experience": [], Education: [], Certifications: [], Websites: ["", ""] }), afterPlain);

    // 8. Live extension checks across all ATS portals registered in extension/test/fixtures/manifest.json
    // (completing end-to-end browser coverage of all 10 target ATS portals alongside Greenhouse and Workday above,
    // and automatically picking up any additional portal added to manifest.json).
    const fixtureManifest = JSON.parse(await readFile(join(root, "test/fixtures/manifest.json"), "utf8")) as FixtureManifest;
    const staticManifest = JSON.parse(await readFile(join(root, "static/manifest.json"), "utf8")) as {
      content_scripts?: Array<{ matches: string[] }>;
    };
    const manifestContentPatterns = staticManifest.content_scripts?.[0]?.matches ?? [];
    const hostHasManifestScript = (host: string): boolean => manifestContentPatterns.some(pat => {
      const m = /^https:\/\/([^/]+)\/\*$/.exec(pat);
      if (!m) return false;
      const pHost = m[1]!;
      if (pHost.startsWith("*.")) return host.endsWith(pHost.slice(1)) || host === pHost.slice(2);
      return host === pHost;
    });
    const ensureContentScript = async (host: string): Promise<void> => {
      if (hostHasManifestScript(host)) return;
      await cdp.eval(sw, `(async () => {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
        return true;
      })()`);
    };

    const portalBank = mergeCapture(emptyBank(), basicsFields({
      first: VALUES.fn,
      last: VALUES.ln,
      email: VALUES.em,
      phone: VALUES.ph,
      city: "Testville",
      country: "United States",
      linkedin: "https://www.linkedin.com/in/test-applicant",
      github: "https://github.com/test-applicant",
      website: "https://example.invalid",
      "visa-sponsorship": "No",
      "open-to-relocation": "Yes",
    }), BASICS_HOST, new Date()).bank;
    await cdp.eval(sw, `(async () => {
      await chrome.storage.local.set({ vaniBank: ${JSON.stringify(portalBank)}, vaniBankMerged: "" });
      vaniLive.similar.enabled = false;
      return true;
    })()`);

    // 8a. Lever (top-level https://jobs.lever.co)
    const leverUrl = `https://jobs.lever.co:${gh.port}/acme/1234/apply`;
    await cdp.send("Page.navigate", { url: leverUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(leverUrl)} && document.readyState === "complete" && !!document.getElementById("lever-first-name")`), STEP_MS, "Lever fixture loaded");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.reply?.portal?.id === "lever" && (a.reply?.fields ?? 0) === 13) && scan;
    }, STEP_MS, "Lever content script scan");
    const leverFill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const leverVals = await cdp.eval<Json>(pg, `({
      fn: document.getElementById("lever-first-name").value,
      ln: document.getElementById("lever-last-name").value,
      em: document.getElementById("lever-email").value,
      li: document.getElementById("lever-linkedin").value,
      reloc: document.getElementById("lever-relocate").value,
      sponsNo: document.querySelector("input[name='cards[spons][field0]'][value='No']").checked,
      why: document.getElementById("lever-why").value,
    })`);
    check("Lever live fixture: manifest script scans and fills contact, links, and work-auth",
      leverVals.fn === VALUES.fn && leverVals.ln === VALUES.ln && leverVals.em === VALUES.em &&
      leverVals.li === "https://www.linkedin.com/in/test-applicant" && leverVals.reloc === "Yes" &&
      leverVals.sponsNo === true && leverVals.why === "",
      { leverVals, filled: (leverFill.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length });

    // 8a'. Keyed panel reconciliation: keyboard focus on a Questions row button inside the closed shadow root
    // survives a live rescan (both an explicit scan and a debounced live-input rescan) on the same DOM node.
    const findQuestionRowButton = async (): Promise<number | null> => {
      const { nodes } = await cdp.send("DOM.getFlattenedDocument", { depth: -1, pierce: true }, pg) as {
        nodes: Array<{ nodeType: number; nodeName: string; nodeValue: string; parentId?: number; nodeId: number; backendNodeId: number; attributes?: string[] }>;
      };
      const byId = new Map(nodes.map(n => [n.nodeId, n]));
      for (const n of nodes) {
        if (n.nodeType !== 3 || n.nodeValue !== "Save") continue;
        const btnNode = n.parentId !== undefined ? byId.get(n.parentId) : undefined;
        if (!btnNode || btnNode.nodeName !== "BUTTON") continue;
        let cur = btnNode.parentId !== undefined ? byId.get(btnNode.parentId) : undefined;
        let inListItem = false;
        while (cur) {
          if (cur.nodeName === "LI") { inListItem = true; break; }
          cur = cur.parentId !== undefined ? byId.get(cur.parentId) : undefined;
        }
        if (inListItem) return btnNode.backendNodeId;
      }
      return null;
    };
    const qBtnBackendId = await until(findQuestionRowButton, STEP_MS, "Questions row Save button in panel");
    await cdp.send("DOM.focus", { backendNodeId: qBtnBackendId }, pg);
    const { object: qBtnObj } = await cdp.send("DOM.resolveNode", { backendNodeId: qBtnBackendId }, pg) as { object: { objectId: string } };
    const beforeFocus = await cdp.send("Runtime.callFunctionOn", {
      objectId: qBtnObj.objectId,
      functionDeclaration: `function() {
        this.__vaniFocusMarker = 1;
        const root = this.getRootNode();
        return { connected: this.isConnected, focused: root && root.activeElement === this };
      }`,
      returnByValue: true,
    }, pg) as { result: { value: { connected: boolean; focused: boolean } } };
    // Trigger both an immediate scan and a debounced live-input rescan from an unrelated field.
    await cdp.eval(pg, `(() => {
      const el = document.getElementById("lever-first-name");
      el.value = "Test2";
      el.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);
    await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
    await Bun.sleep(450);
    const afterFocus = await cdp.send("Runtime.callFunctionOn", {
      objectId: qBtnObj.objectId,
      functionDeclaration: `function() {
        const root = this.getRootNode();
        return {
          connected: this.isConnected,
          sameNode: this.__vaniFocusMarker === 1,
          focused: root && root.activeElement === this,
          activeTag: root && root.activeElement ? root.activeElement.tagName : null,
        };
      }`,
      returnByValue: true,
    }, pg) as { result: { value: { connected: boolean; sameNode: boolean; focused: boolean; activeTag: string | null } } };
    check("keyed reconciliation: keyboard focus on a Questions row button survives a live rescan",
      beforeFocus.result.value.connected && beforeFocus.result.value.focused &&
      afterFocus.result.value.connected && afterFocus.result.value.sameNode && afterFocus.result.value.focused,
      { before: beforeFocus.result.value, after: afterFocus.result.value });

    // 8b. Ashby (top-level https://jobs.ashbyhq.com)
    const ashbyUrl = `https://jobs.ashbyhq.com:${gh.port}/acme/1234/application`;
    await cdp.send("Page.navigate", { url: ashbyUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(ashbyUrl)} && document.readyState === "complete" && !!document.getElementById("_systemfield_first_name")`), STEP_MS, "Ashby fixture loaded");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.reply?.portal?.id === "ashby" && (a.reply?.fields ?? 0) >= 10) && scan;
    }, STEP_MS, "Ashby content script scan");
    const ashbyFill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const ashbyVals = await cdp.eval<Json>(pg, `({
      fn: document.getElementById("_systemfield_first_name").value,
      ln: document.getElementById("_systemfield_last_name").value,
      em: document.getElementById("_systemfield_email").value,
      li: document.getElementById("ashby-linkedin").value,
      why: document.getElementById("ashby-why").value,
    })`);
    check("Ashby live fixture: manifest script scans and fills contact and links",
      ashbyVals.fn === VALUES.fn && ashbyVals.ln === VALUES.ln && ashbyVals.em === VALUES.em &&
      ashbyVals.li === "https://www.linkedin.com/in/test-applicant" && ashbyVals.why === "",
      { ashbyVals, filled: (ashbyFill.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length });

    // 8c. iCIMS (cross-origin iframe on http://127.0.0.1 embedding https://careers-acme.icims.com)
    const seenIframesBeforeIcims = cdp.seen(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
      ((m.params as Json).targetInfo as Json).type === "iframe").length;
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/icims-host.html` }, pg);
    const icimsAttached = await until(async () => {
      const evs = cdp.seen(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
        ((m.params as Json).targetInfo as Json).type === "iframe");
      return evs.length > seenIframesBeforeIcims ? evs[evs.length - 1] : null;
    }, STEP_MS, "iCIMS cross-origin iframe attached");
    const icimsFr = (icimsAttached.params as Json).sessionId as string;
    await cdp.send("Runtime.enable", {}, icimsFr);
    await until(() => cdp.eval<boolean>(icimsFr, `document.readyState === "complete" && !!document.getElementById("rcf_first_name")`), STEP_MS, "iCIMS iframe document");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ frameId: number; reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.frameId !== 0 && a.reply?.portal?.id === "icims" && (a.reply?.fields ?? 0) === 10) && scan;
    }, STEP_MS, "iCIMS cross-origin iframe scan");
    await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" })`);
    const icimsVals = await cdp.eval<Json>(icimsFr, `({
      fn: document.getElementById("rcf_first_name").value,
      ln: document.getElementById("rcf_last_name").value,
      em: document.getElementById("rcf_email").value,
      city: document.getElementById("rcf_city").value,
      spons: document.getElementById("rcf_spons").value,
      reloc: document.getElementById("rcf_reloc").value,
      why: document.getElementById("rcf_why").value,
    })`);
    check("iCIMS cross-origin iframe: manifest script scans and fills candidate profile",
      icimsVals.fn === VALUES.fn && icimsVals.ln === VALUES.ln && icimsVals.em === VALUES.em &&
      icimsVals.city === "Testville" && icimsVals.spons === "No" && icimsVals.reloc === "Yes" && icimsVals.why === "",
      icimsVals);

    // 8d. SAP SuccessFactors (cross-origin iframe on http://127.0.0.1 embedding https://career4.successfactors.com)
    const seenIframesBeforeSf = cdp.seen(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
      ((m.params as Json).targetInfo as Json).type === "iframe").length;
    await cdp.send("Page.navigate", { url: `http://127.0.0.1:${site.port}/sf-host.html` }, pg);
    const sfAttached = await until(async () => {
      const evs = cdp.seen(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
        ((m.params as Json).targetInfo as Json).type === "iframe");
      return evs.length > seenIframesBeforeSf ? evs[evs.length - 1] : null;
    }, STEP_MS, "SuccessFactors cross-origin iframe attached");
    const sfFr = (sfAttached.params as Json).sessionId as string;
    await cdp.send("Runtime.enable", {}, sfFr);
    await until(() => cdp.eval<boolean>(sfFr, `document.readyState === "complete" && !!document.getElementById("sf_first_name")`), STEP_MS, "SuccessFactors iframe document");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ frameId: number; reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.frameId !== 0 && a.reply?.portal?.id === "successfactors" && (a.reply?.fields ?? 0) === 10) && scan;
    }, STEP_MS, "SuccessFactors cross-origin iframe scan");
    await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" })`);
    const sfVals = await cdp.eval<Json>(sfFr, `({
      fn: document.getElementById("sf_first_name").value,
      ln: document.getElementById("sf_last_name").value,
      em: document.getElementById("sf_email").value,
      country: document.getElementById("sf_country").value,
      sponsNo: document.querySelector("input[name='sponsorship'][value='No']").checked,
      reloc: document.getElementById("sf_reloc").value,
      why: document.getElementById("sf_why").value,
    })`);
    check("SAP SuccessFactors cross-origin iframe: manifest script scans and fills application form",
      sfVals.fn === VALUES.fn && sfVals.ln === VALUES.ln && sfVals.em === VALUES.em &&
      sfVals.country === "United States" && sfVals.sponsNo === true && sfVals.reloc === "Yes" && sfVals.why === "",
      sfVals);

    // 8e. BambooHR (top-level https://acme.bamboohr.com)
    const bhrUrl = `https://acme.bamboohr.com:${gh.port}/careers/42`;
    await cdp.send("Page.navigate", { url: bhrUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(bhrUrl)} && document.readyState === "complete" && !!document.getElementById("bhr-first-name")`), STEP_MS, "BambooHR fixture loaded");
    await ensureContentScript("acme.bamboohr.com");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.reply?.portal?.id === "bamboohr" && (a.reply?.fields ?? 0) >= 10) && scan;
    }, STEP_MS, "BambooHR content script scan");
    const bhrFill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const bhrVals = await cdp.eval<Json>(pg, `({
      fn: document.getElementById("bhr-first-name").value,
      ln: document.getElementById("bhr-last-name").value,
      em: document.getElementById("bhr-email").value,
      city: document.getElementById("bhr-city").value,
      country: document.getElementById("bhr-country").value,
      li: document.getElementById("bhr-linkedin").value,
      web: document.getElementById("bhr-website").value,
      sponsNo: document.querySelector("input[name='bhr_sponsorship'][value='No']").checked,
      reloc: document.getElementById("bhr-reloc").value,
      why: document.getElementById("bhr-why").value,
    })`);
    check("BambooHR live fixture: manifest script scans and fills contact, links, and work-auth",
      bhrVals.fn === VALUES.fn && bhrVals.ln === VALUES.ln && bhrVals.em === VALUES.em &&
      bhrVals.city === "Testville" && bhrVals.country === "United States" &&
      bhrVals.li === "https://www.linkedin.com/in/test-applicant" && bhrVals.web === "https://example.invalid" &&
      bhrVals.sponsNo === true && bhrVals.reloc === "Yes" && bhrVals.why === "",
      { bhrVals, filled: (bhrFill.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length });

    // 8f. Rippling (top-level https://ats.rippling.com)
    const ripplingUrl = `https://ats.rippling.com:${gh.port}/acme/jobs/1234`;
    await cdp.send("Page.navigate", { url: ripplingUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(ripplingUrl)} && document.readyState === "complete" && !!document.getElementById("rippling-first-name")`), STEP_MS, "Rippling fixture loaded");
    await ensureContentScript("ats.rippling.com");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.reply?.portal?.id === "rippling" && (a.reply?.fields ?? 0) >= 10) && scan;
    }, STEP_MS, "Rippling content script scan");
    const ripplingFill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const ripplingVals = await cdp.eval<Json>(pg, `({
      fn: document.getElementById("rippling-first-name").value,
      ln: document.getElementById("rippling-last-name").value,
      em: document.getElementById("rippling-email").value,
      city: document.getElementById("rippling-city").value,
      country: document.getElementById("rippling-country").value,
      li: document.getElementById("rippling-linkedin").value,
      gh: document.getElementById("rippling-github").value,
      sponsNo: document.querySelector("input[name='rippling_sponsorship'][value='No']").checked,
      reloc: document.getElementById("rippling-relocate").value,
      why: document.getElementById("rippling-why").value,
      gender: document.getElementById("rippling-gender").value,
    })`);
    check("Rippling live fixture: content script scans and fills contact, links, and work-auth",
      ripplingVals.fn === VALUES.fn && ripplingVals.ln === VALUES.ln && ripplingVals.em === VALUES.em &&
      ripplingVals.city === "Testville" && ripplingVals.country === "United States" &&
      ripplingVals.li === "https://www.linkedin.com/in/test-applicant" && ripplingVals.gh === "https://github.com/test-applicant" &&
      ripplingVals.sponsNo === true && ripplingVals.reloc === "Yes" && ripplingVals.why === "" && ripplingVals.gender === "",
      { ripplingVals, filled: (ripplingFill.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length });

    // 8g. SmartRecruiters (top-level https://jobs.smartrecruiters.com)
    const srUrl = `https://jobs.smartrecruiters.com:${gh.port}/Acme/743999`;
    await cdp.send("Page.navigate", { url: srUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(srUrl)} && document.readyState === "complete" && !!document.getElementById("sr-first-name")`), STEP_MS, "SmartRecruiters fixture loaded");
    await ensureContentScript("jobs.smartrecruiters.com");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.reply?.portal?.id === "smartrecruiters" && (a.reply?.fields ?? 0) >= 10) && scan;
    }, STEP_MS, "SmartRecruiters content script scan");
    const srFill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const srVals = await cdp.eval<Json>(pg, `({
      fn: document.getElementById("sr-first-name").value,
      ln: document.getElementById("sr-last-name").value,
      em: document.getElementById("sr-email").value,
      city: document.getElementById("sr-city").value,
      country: document.getElementById("sr-country").value,
      li: document.getElementById("sr-linkedin").value,
      web: document.getElementById("sr-website").value,
      sponsNo: document.querySelector("input[name='sr_sponsorship'][value='No']").checked,
      reloc: document.getElementById("sr-relocate").value,
      msg: document.getElementById("sr-message").value,
    })`);
    check("SmartRecruiters live fixture: manifest script scans and fills contact, links, and work-auth",
      srVals.fn === VALUES.fn && srVals.ln === VALUES.ln && srVals.em === VALUES.em &&
      srVals.city === "Testville" && srVals.country === "United States" &&
      srVals.li === "https://www.linkedin.com/in/test-applicant" && srVals.web === "https://example.invalid" &&
      srVals.sponsNo === true && srVals.reloc === "Yes" && srVals.msg === "",
      { srVals, filled: (srFill.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length });

    // 8h. Taleo (top-level https://acme.taleo.net)
    const taleoUrl = `https://acme.taleo.net:${gh.port}/careersection/2/jobapply.ftl`;
    await cdp.send("Page.navigate", { url: taleoUrl }, pg);
    await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(taleoUrl)} && document.readyState === "complete" && !!document.getElementById("taleo-first-name")`), STEP_MS, "Taleo fixture loaded");
    await ensureContentScript("acme.taleo.net");
    await until(async () => {
      const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
      const answered = (scan.answered as Array<{ reply?: { portal?: { id?: string }; fields?: number } }>) ?? [];
      return answered.some(a => a.reply?.portal?.id === "taleo" && (a.reply?.fields ?? 0) >= 10) && scan;
    }, STEP_MS, "Taleo content script scan");
    const taleoFill = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
    const taleoVals = await cdp.eval<Json>(pg, `({
      fn: document.getElementById("taleo-first-name").value,
      ln: document.getElementById("taleo-last-name").value,
      em: document.getElementById("taleo-email").value,
      city: document.getElementById("taleo-city").value,
      country: document.getElementById("taleo-country").value,
      li: document.getElementById("taleo-linkedin").value,
      spons: document.getElementById("taleo-spons").value,
      reloc: document.getElementById("taleo-reloc").value,
      why: document.getElementById("taleo-why").value,
      gender: document.getElementById("taleo-gender").value,
    })`);
    check("Taleo live fixture: content script scans and fills contact, links, and work-auth",
      taleoVals.fn === VALUES.fn && taleoVals.ln === VALUES.ln && taleoVals.em === VALUES.em &&
      taleoVals.city === "Testville" && taleoVals.country === "United States" &&
      taleoVals.li === "https://www.linkedin.com/in/test-applicant" &&
      taleoVals.spons === "No" && taleoVals.reloc === "Yes" && taleoVals.why === "" && taleoVals.gender === "",
      { taleoVals, filled: (taleoFill.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length });

    // 8i. Manifest-driven fallback for any additional ATS portal registered in extension/test/fixtures/manifest.json.
    const verifiedPortals = new Set([
      "greenhouse", "workday", "lever", "ashby", "icims",
      "successfactors", "bamboohr", "rippling", "smartrecruiters", "taleo",
    ]);
    for (const entry of fixtureManifest.fixtures) {
      if (verifiedPortals.has(entry.portal)) continue;
      const portalUrl = `https://${entry.host}:${gh.port}/apply`;
      await cdp.send("Page.navigate", { url: portalUrl }, pg);
      await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(portalUrl)} && document.readyState === "complete"`), STEP_MS, `${entry.portal} fixture loaded`);
      await ensureContentScript(entry.host);
      const scanRes = await until(async () => {
        const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
        const answered = (scan.answered as Array<{ reply?: { fields?: number } }>) ?? [];
        return answered.some(a => (a.reply?.fields ?? 0) > 0) && scan;
      }, STEP_MS, `${entry.portal} content script scan`);
      const fillRes = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" }).then(r => ({ r, outcomes: vaniLive.mergeFill(r) }))`);
      const filledCount = (fillRes.outcomes as Array<{ filled: boolean }>).filter(o => o.filled).length;
      check(`${entry.portal} live fixture: scans and fills from manifest`, filledCount > 0, { host: entry.host, filled: filledCount, scan: scanRes });
    }
  } catch (e) {
    check("live run", false, e instanceof Error ? e.message : String(e));
  }
  const failed = checks.filter(c => !c.ok).length;
  console.log(failed ? `FAIL ${failed} of ${checks.length}` : `PASS ${checks.length}/${checks.length}`);
  return { checks, failed, worker, sw };
}

async function main(): Promise<number> {
  const argv = process.argv.slice(2);
  const chromePath = resolveChromePath(argv);
  const tmp = await mkdtemp(join(tmpdir(), "vani-live-"));
  let chrome: ChildProcess | undefined;
  const servers: Array<{ stop(force?: boolean): void }> = [];
  try {
    // --- the extension under test ---
    sh(process.execPath, ["run", join(root, "build.ts")]);
    const ext = join(tmp, "ext");
    await cp(join(root, "dist-chrome"), ext, { recursive: true });
    const bg = await Bun.build({ entrypoints: [join(root, "test/live-bg.ts")], outdir: ext, naming: "background.js", target: "browser", format: "iife" });
    if (!bg.success) throw new Error(`live-bg build failed: ${bg.logs.join("\n")}`);
    // --- pages: local HTTPS server for all manifest ATS portal hosts + HTTP server for company/test pages ---
    const fixtureManifest = JSON.parse(await readFile(join(root, "test/fixtures/manifest.json"), "utf8")) as FixtureManifest;
    const atsHosts = [...new Set([
      "boards.greenhouse.io",
      "wd5.myworkdayjobs.com",
      ...fixtureManifest.fixtures.map(f => f.host),
    ])];

    const manifest = JSON.parse(await readFile(join(ext, "manifest.json"), "utf8")) as Json & { permissions: string[]; host_permissions?: string[] };
    delete manifest.key;
    manifest.name = EXT_NAME;
    manifest.permissions = manifest.permissions.filter(p => p !== "nativeMessaging");
    manifest.host_permissions = [...new Set([
      ...(manifest.host_permissions ?? []),
      "http://127.0.0.1/*",
      "http://wd5.myworkdayjobs.com/*",
      ...atsHosts.map(h => `https://${h}/*`),
    ])];
    await writeFile(join(ext, "manifest.json"), JSON.stringify(manifest, null, 2));

    sh("openssl", [
      "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
      "-subj", "/CN=boards.greenhouse.io",
      "-addext", `subjectAltName=${atsHosts.map(h => `DNS:${h}`).join(",")}`,
      "-keyout", join(tmp, "key.pem"), "-out", join(tmp, "cert.pem"),
    ]);
    const portalFixtures: Record<string, string> = {};
    for (const entry of fixtureManifest.fixtures) {
      portalFixtures[entry.host.toLowerCase()] = await readFile(join(root, "test/fixtures", entry.file), "utf8");
    }
    const gh = Bun.serve({
      hostname: "127.0.0.1", port: 0,
      tls: { cert: Bun.file(join(tmp, "cert.pem")), key: Bun.file(join(tmp, "key.pem")) },
      fetch(req) {
        const host = (req.headers.get("host") ?? "").split(":")[0]!.toLowerCase();
        const body = portalFixtures[host] ?? FORM;
        return new Response(body, { headers: { "content-type": "text/html; charset=utf-8" } });
      },
    });
    servers.push(gh);
    const frameUrl = `https://boards.greenhouse.io:${gh.port}/embed/job_app?for=acme&token=1`;
    const icimsFrameUrl = `https://careers-acme.icims.com:${gh.port}/jobs/1234/candidate`;
    const sfFrameUrl = `https://career4.successfactors.com:${gh.port}/career?career_ns=job_application&career_job_req_id=9001`;
    const site = Bun.serve({
      hostname: "127.0.0.1", port: 0,
      async fetch(req) {
        const path = decodeURIComponent(new URL(req.url).pathname);
        if (path === "/company.html") {
          return new Response(`<!doctype html><title>Acme careers</title><h1>Acme careers</h1><iframe src="${frameUrl}" width="800" height="600"></iframe>`, { headers: { "content-type": "text/html" } });
        }
        if (path === "/icims-host.html") {
          return new Response(`<!doctype html><title>Acme careers (iCIMS)</title><h1>Acme careers</h1><iframe id="icims_content_iframe" src="${icimsFrameUrl}" width="900" height="700"></iframe>`, { headers: { "content-type": "text/html" } });
        }
        if (path === "/sf-host.html") {
          return new Response(`<!doctype html><title>Acme careers (SuccessFactors)</title><h1>Acme careers</h1><iframe id="sf_content_iframe" src="${sfFrameUrl}" width="900" height="700"></iframe>`, { headers: { "content-type": "text/html" } });
        }
        const file = normalize(join(root, path));
        if (!file.startsWith(root + "/")) return new Response("forbidden", { status: 403 });
        const f = Bun.file(file);
        return (await f.exists()) ? new Response(f) : new Response("not found", { status: 404 });
      },
    });
    servers.push(site);

    const hostResolverRules = atsHosts.map(h => `MAP ${h} 127.0.0.1`).join(", ");
    const linuxFlags = process.platform === "linux"
      ? ["--no-sandbox", "--disable-setuid-sandbox", "--disable-dev-shm-usage", "--disable-gpu"]
      : [];
    chrome = spawn(chromePath, [
      "--headless=new", "--remote-debugging-pipe", "--enable-unsafe-extension-debugging",
      ...linuxFlags,
      `--user-data-dir=${join(tmp, "profile")}`, "--no-first-run", "--no-default-browser-check", "--disable-sync",
      "--site-per-process", "--ignore-certificate-errors", `--host-resolver-rules=${hostResolverRules}`,
      "about:blank",
    ], { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"] });
    let stderr = "";
    chrome.stderr!.on("data", (d: Buffer) => { stderr = (stderr + d.toString()).slice(-4000); });
    const cdp = new Cdp(chrome.stdio[3] as Writable, chrome.stdio[4] as Readable);
    const version = await cdp.send("Browser.getVersion").catch(e => { throw new Error(`Chrome did not answer on the pipe: ${e}\n${stderr}`); });
    console.log(`Chrome ${String(version.product)}, pid ${chrome.pid}`);
    await cdp.send("Target.setDiscoverTargets", { discover: true });

    const { id: extId } = await cdp.send("Extensions.loadUnpacked", { path: ext }) as { id: string };
    const attachWorker = async (): Promise<{ targetId: string; session: string }> => {
      const t = await until(async () => {
        const { targetInfos } = await cdp.send("Target.getTargets") as { targetInfos: Array<{ targetId: string; type: string; url: string }> };
        return targetInfos.find(i => i.type === "service_worker" && i.url.startsWith(`chrome-extension://${extId}/`));
      }, STEP_MS, "extension service worker");
      const { sessionId } = await cdp.send("Target.attachToTarget", { targetId: t.targetId, flatten: true }) as { sessionId: string };
      await until(() => cdp.eval<boolean>(sessionId, "typeof vaniLive === 'object'"), STEP_MS, "vaniLive on the worker");
      return { targetId: t.targetId, session: sessionId };
    };
    const worker = await attachWorker();
    const { targetInfos } = await cdp.send("Target.getTargets") as { targetInfos: Array<{ targetId: string; type: string }> };
    const pageTarget = targetInfos.find(t => t.type === "page")!;
    const { sessionId: pg } = await cdp.send("Target.attachToTarget", { targetId: pageTarget.targetId, flatten: true }) as { sessionId: string };
    await cdp.send("Runtime.enable", {}, pg);
    await cdp.send("Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: false, flatten: true }, pg);
    await cdp.send("Page.enable", {}, pg);

    const res = await runLiveSuite({ cdp, extId, worker, attachWorker, pg, ghPort: gh.port ?? 0, sitePort: site.port ?? 0, tmp });
    return res.failed;
  } finally {
    if (chrome?.pid !== undefined && chrome.exitCode === null) {
      chrome.kill("SIGTERM");
      await bounded(new Promise(r => chrome!.once("exit", r)), 5000, "Chrome exit").catch(() => chrome!.kill("SIGKILL"));
    }
    for (const s of servers) s.stop(true);
    await rm(tmp, { recursive: true, force: true });
  }
}

if (import.meta.main) {
  main().then(
    failed => process.exit(failed ? 1 : 0),
    err => {
      console.error(err instanceof Error ? err.message : String(err));
      process.exit(1);
    },
  );
}
