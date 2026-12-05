// Helper for fillhooks.test.ts (not collected: no .test.). Run as its own `bun` process because it replaces
// ../src/extract's form scan with a fake one, which must not leak into other test files. Prints one JSON line.
// Events are real Events whose composedPath names the target, so isTrusted is false exactly as for a page
// script's dispatchEvent; `trusted` swaps in the DOM-test hook that treats them as the user's.
import { mock } from "bun:test";
import type { FieldInfo } from "../src/types";
import { emptyBank } from "../src/types";

const info = (label: string, value: string[]): FieldInfo => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value });
type Fake = Record<string, unknown> & { value: string };
let fields: Array<{ info: FieldInfo; els: Fake[]; widget: string; manual: string }> = [];
const real = await import("../src/extract");
mock.module("../src/extract", () => ({ ...real, scanForm: () => ({ roots: [], refs: fields }) }));
(globalThis as Record<string, unknown>).MutationObserver = class { observe() {} disconnect() {} };
const { createTracker } = await import("../src/tracker");

function target() {
  const l = new Map<string, Array<(e: Event) => void>>();
  return {
    addEventListener(t: string, f: (e: Event) => void) { l.set(t, [...(l.get(t) ?? []), f]); },
    removeEventListener() {},
    fire(t: string, path: Fake[] = []) { const e = Object.assign(new Event(t), { composedPath: () => path }); for (const f of l.get(t) ?? []) f(e); return e; },
  };
}
const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));
const el = (value: string): Fake => ({ nodeType: 1, localName: "input", type: "text", value, parentElement: null, getAttribute: () => null, getRootNode: () => ({}) });
const NAMES = ["Favourite colour", "Favourite editor", "Favourite shell"];

function make(trusted: boolean, onCorrection: (ref: { info: FieldInfo }) => void) {
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", getBank: async () => emptyBank(), commitMs: 10,
    ...(trusted ? { isTrusted: () => true } : {}),
    clock: { now: () => 0, setTimer: (fn, ms) => setTimeout(fn, ms), clearTimer: h => clearTimeout(h as ReturnType<typeof setTimeout>) },
    send: async f => ({ added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
    onCorrection,
  });
  return { doc, t };
}

/** A page of three plain fields; the first two hold what Fill wrote (recorded), the third is the person's own. */
function page() {
  const els = [el("teal"), el("vim"), el("zsh")];
  fields = NAMES.map((n, i) => ({ info: info(n, [els[i]!.value]), els: [els[i]!], widget: "native", manual: "" }));
  real.recordFill(fields[0]! as never, "colour", false);
  real.recordFill(fields[1]! as never, "editor", false);
  return els;
}

const out: Record<string, number> = {};
const labels = (got: string[]) => got.join("|");
// Trusted edit over a filled field: once, however many events follow.
{
  const els = page(); const got: string[] = []; const r = make(true, f => got.push(f.info.label));
  r.doc.fire("pointerdown", [els[0]!]); // a click on the field changes nothing yet
  out.afterPointer = got.length;
  els[0]!.value = "mauve";
  r.doc.fire("input", [els[0]!]); r.doc.fire("input", [els[0]!]); r.doc.fire("change", [els[0]!]); r.doc.fire("focusout", [els[0]!]);
  out.trustedEdit = got.length; out.trustedWho = labels(got) === "Favourite colour" ? 1 : 0;
  // A field Fill never wrote: the person's own typing is not a correction.
  els[2]!.value = "fish"; r.doc.fire("input", [els[2]!]);
  out.unwritten = got.length;
  // A filled field the user focused and left without changing it.
  r.doc.fire("focusout", [els[1]!]);
  out.untouchedHeld = got.length;
  r.t.dispose();
}
// The same edits by a page script (untrusted events): never a correction.
{
  const els = page(); const got: string[] = []; const r = make(false, f => got.push(f.info.label));
  els[0]!.value = "mauve";
  for (const t of ["input", "change", "focusout", "keydown", "pointerdown", "click"]) r.doc.fire(t, [els[0]!]);
  await sleep(40);
  out.untrustedEdit = got.length;
  r.t.dispose();
}
// Fill's record gone (Clear / Undo forgets it): an edit afterwards is the person's own answer.
{
  const els = page(); const got: string[] = []; const r = make(true, f => got.push(f.info.label));
  real.forgetFill(fields[0]! as never);
  els[0]!.value = "mauve"; r.doc.fire("input", [els[0]!]);
  out.afterForget = got.length;
  r.t.dispose();
}
// A user who clears a filled field has changed it too.
{
  const els = page(); const got: string[] = []; const r = make(true, f => got.push(f.info.label));
  els[1]!.value = ""; r.doc.fire("input", [els[1]!]);
  out.cleared = got.length;
  r.t.dispose();
}
// A callback that throws must not stop the capture.
{
  const els = page(); let sent = 0;
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", getBank: async () => emptyBank(), commitMs: 10, isTrusted: () => true,
    clock: { now: () => 0, setTimer: (fn, ms) => setTimeout(fn, ms), clearTimer: h => clearTimeout(h as ReturnType<typeof setTimeout>) },
    send: async f => { sent += f.length; return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },
    onCorrection: () => { throw new Error("boom"); },
  });
  els[0]!.value = "mauve"; doc.fire("input", [els[0]!]);
  await t.flush("typed");
  out.throwingStillSends = sent;
  t.dispose();
}
console.log(JSON.stringify(out));
