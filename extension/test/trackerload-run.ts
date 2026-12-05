// Helper for trackerload.test.ts (not collected: no .test.). Run as its own `bun` process because it replaces
// ../src/extract's form scan with a fake one, which must not leak into other test files. Prints one JSON line.
// A load event does not bubble: the tracker hears every image, script and stylesheet only because it listens in the
// capture phase on the document, so the events here carry the loaded element as composedPath()[0], as the browser's do.
import { mock } from "bun:test";
import { emptyBank } from "../src/types";

const real = await import("../src/extract");
const info = (label: string) => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: ["blue"] });
const FIELD_EL = { nodeType: 1, localName: "input" };
mock.module("../src/extract", () => ({ ...real, readRefValue: (r: { info: { value: string[] } }) => r.info.value, scanForm: () => ({ roots: [], refs: ["A", "B", "C"].map(l => ({ info: info(l), els: [FIELD_EL], widget: "native", manual: "" })) }) }));
(globalThis as Record<string, unknown>).MutationObserver = class { observe() {} disconnect() {} };
const { createTracker } = await import("../src/tracker");

type Fake = { nodeType: number; localName: string };
function target() {
  const l = new Map<string, Array<(e: Event) => void>>();
  return {
    addEventListener(t: string, f: (e: Event) => void) { l.set(t, [...(l.get(t) ?? []), f]); },
    removeEventListener() {},
    fire(t: string, path: Fake[] = []) { const e = Object.assign(new Event(t), { composedPath: () => path }); for (const f of l.get(t) ?? []) f(e); },
  };
}
const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));
const el = (localName: string): Fake => ({ nodeType: 1, localName });

function make() {
  const reads: unknown[][] = [];
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", commitMs: 10, isTrusted: () => true,
    getBank: async (...args: unknown[]) => { reads.push(args); return emptyBank(); },
    send: async f => ({ added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
  });
  return { doc, t, reads };
}

const out: Record<string, unknown> = {};
{ // A page still loading: images, scripts and stylesheets finish one after another.
  const r = make();
  for (let i = 0; i < 30; i++) for (const tag of ["img", "script", "link", "video", "audio", "source", "object", "embed"]) r.doc.fire("load", [el(tag)]);
  await sleep(150);
  out.resources = r.reads.length;
  r.t.dispose();
}
{ // An event with no path names no frame.
  const r = make();
  r.doc.fire("load", []);
  await sleep(100);
  out.noPath = r.reads.length;
  r.t.dispose();
}
for (const tag of ["iframe", "frame"]) {
  const r = make();
  r.doc.fire("load", [el(tag)]);
  await sleep(100);
  out[tag] = r.reads.length;
  out[tag + "Args"] = r.reads[0];
  r.t.dispose();
}
{ // A burst of frames, with resources between them, is one read.
  const r = make();
  for (let i = 0; i < 20; i++) { r.doc.fire("load", [el("iframe")]); r.doc.fire("load", [el("img")]); }
  await sleep(150);
  out.burst = r.reads.length;
  r.t.dispose();
}
{ // The commit after a change reads the cached bank; an explicit Save asks for a current one.
  const r = make();
  r.doc.fire("change", [FIELD_EL]);
  await sleep(100);
  out.changeArgs = r.reads.map(a => a[0] === true);
  r.reads.length = 0;
  await r.t.flush("Save", true).catch(() => undefined);
  out.flushReads = r.reads.length;
  out.flushFresh = r.reads.map(a => a[0]);
  r.t.dispose();
}
console.log(JSON.stringify(out));
