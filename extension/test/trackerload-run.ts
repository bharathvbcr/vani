// Helper for trackerload.test.ts (not collected: no .test.). Run as its own `bun` process because it replaces
// ../src/extract's form scan with a fake one, which must not leak into other test files. Prints one JSON line.
// A load event does not bubble: the tracker hears every image, script and stylesheet only because it listens in the
// capture phase on the document, so the events here carry the loaded element as composedPath()[0], as the browser's do.
import { mock } from "bun:test";
import { emptyBank } from "../src/types";

const real = await import("../src/extract");
const info = (label: string) => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: ["blue"] });
const FIELD_EL = { nodeType: 1, localName: "input", isConnected: true, getAttribute: () => null };
let scanRoots: unknown[] = [];
let scanValue = ["blue"];
mock.module("../src/extract", () => ({ ...real, readRefValue: () => scanValue, scanForm: () => ({ roots: scanRoots, refs: ["A", "B", "C"].map(l => ({ info: { ...info(l), value: scanValue }, els: [FIELD_EL], widget: "native", manual: "" })) }) }));
let moDisconnected = 0;
let moObserved = 0;
(globalThis as Record<string, unknown>).MutationObserver = class {
  observe() { moObserved++; }
  disconnect() { moDisconnected++; }
};
const { createTracker } = await import("../src/tracker");

type Fake = { nodeType: number; localName: string };
function target() {
  const l = new Map<string, Array<(e: Event) => void>>();
  return {
    addEventListener(t: string, f: (e: Event) => void) { l.set(t, [...(l.get(t) ?? []), f]); },
    removeEventListener(t: string, f: (e: Event) => void) { l.set(t, (l.get(t) ?? []).filter(fn => fn !== f)); },
    listenerCount(t: string) { return (l.get(t) ?? []).length; },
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
{ // Detaching a ShadowRoot, running pruneObservers(), and reattaching the same ShadowRoot re-wires listeners and captures input events.
  const sent: unknown[][] = [];
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const srHost = { isConnected: true };
  const sr = Object.assign(target(), { nodeType: 11, isConnected: true, host: srHost, ownerDocument: doc });
  scanRoots = [sr];
  scanValue = ["alpha"];
  moObserved = 0;
  moDisconnected = 0;
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", commitMs: 10, isTrusted: () => true,
    getBank: async () => emptyBank(),
    send: async f => { sent.push(f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },
  });
  // Initial scan wires sr
  await t.flush("init", true).catch(() => undefined);
  out.srWiredBeforeDetach = sr.listenerCount("input") > 0;
  const observedBefore = moObserved;
  // Detach sr and trigger pruneObservers() via frame load
  sr.isConnected = false;
  srHost.isConnected = false;
  scanRoots = [];
  doc.fire("load", [el("iframe")]);
  await sleep(80);
  out.srPrunedListeners = sr.listenerCount("input");
  out.srPrunedDisconnected = moDisconnected > 0;
  // Reattach the exact same ShadowRoot and rescan so wireRoots() runs again
  sr.isConnected = true;
  srHost.isConnected = true;
  scanRoots = [sr];
  scanValue = ["beta"];
  doc.fire("load", [el("iframe")]);
  await sleep(80);
  out.srRewiredListeners = sr.listenerCount("input") > 0;
  out.srRewiredObserver = moObserved > observedBefore;
  // Fire input/change on the reattached ShadowRoot and verify non-explicit flush captures the touched input value
  sent.length = 0;
  scanValue = ["gamma"];
  sr.fire("input", [FIELD_EL]);
  sr.fire("change", [FIELD_EL]);
  await sleep(50);
  await t.flush("after-reattach", false).catch(() => undefined);
  out.srCapturedAfterReattach = sent.flat().some(f => (f as { value?: string[] }).value?.[0] === "gamma");
  scanRoots = [];
  scanValue = ["blue"];
  t.dispose();
}
console.log(JSON.stringify(out));
