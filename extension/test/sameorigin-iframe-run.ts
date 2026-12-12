// Helper for sameorigin-iframe.test.ts (not collected: no .test.). Runs in its own bun process
// because it mocks ../src/extract's scanForm to simulate same-origin iframe navigations and shadow roots.
import { mock } from "bun:test";
import { emptyBank } from "../src/types";
import { auditForm, hasValue, watchUploads } from "../src/formaudit";

const real = await import("../src/extract");

type Listener = (e: Event) => void;

class FakeMO {
  static active = new Set<FakeMO>();
  static totalCreated = 0;
  static totalDisconnected = 0;
  target: unknown;
  disconnected = false;
  constructor(private cb: () => void) {
    FakeMO.totalCreated++;
  }
  observe(target: unknown): void {
    this.target = target;
    FakeMO.active.add(this);
  }
  disconnect(): void {
    if (!this.disconnected) {
      this.disconnected = true;
      FakeMO.totalDisconnected++;
    }
    FakeMO.active.delete(this);
  }
  trigger(): void {
    if (!this.disconnected) this.cb();
  }
}

function makeTarget() {
  const listeners = new Map<string, Listener[]>();
  return {
    listeners,
    addEventListener(type: string, fn: Listener) {
      listeners.set(type, [...(listeners.get(type) ?? []), fn]);
    },
    removeEventListener(type: string, fn: Listener) {
      listeners.set(type, (listeners.get(type) ?? []).filter(f => f !== fn));
    },
    fire(type: string, path: unknown[] = [], extra: Record<string, unknown> = {}) {
      const ev = Object.assign(new Event(type), { composedPath: () => path, ...extra });
      for (const fn of [...(listeners.get(type) ?? [])]) fn(ev);
    },
  };
}

function makeDoc(href = "https://careers.example/apply") {
  const win = Object.assign(makeTarget(), { location: { href } });
  const doc = Object.assign(makeTarget(), {
    nodeType: 9,
    defaultView: win as unknown as Window | null,
    visibilityState: "visible",
  });
  return { doc, win };
}

function makeShadowRoot(ownerDoc: ReturnType<typeof makeDoc>["doc"]) {
  const host = { isConnected: true };
  return Object.assign(makeTarget(), {
    nodeType: 11,
    isConnected: true,
    host,
    ownerDocument: ownerDoc,
  });
}

let currentRoots: unknown[] = [];
let currentRefs: Array<{ info: Record<string, unknown>; els: unknown[]; widget: string; manual: string }> = [];

mock.module("../src/extract", () => ({
  ...real,
  readRefValue: (r: { info: { value: string[] } }) => r.info.value,
  scanForm: () => ({ roots: currentRoots, refs: currentRefs, capped: false, unread: 0, nodesCapped: false }),
}));

(globalThis as Record<string, unknown>).MutationObserver = FakeMO;

const { createTracker } = await import("../src/tracker");

function makeClock() {
  let now = 1000;
  let nextId = 1;
  const timers = new Map<number, { at: number; fn: () => void }>();
  return {
    clock: {
      now: () => now,
      setTimer: (fn: () => void, ms: number) => {
        const id = nextId++;
        timers.set(id, { at: now + ms, fn });
        return id;
      },
      clearTimer: (h: unknown) => {
        if (typeof h === "number") timers.delete(h);
      },
    },
    advance(ms: number) {
      now += ms;
      for (const [id, t] of [...timers]) {
        if (t.at <= now) {
          timers.delete(id);
          t.fn();
        }
      }
    },
  };
}

const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));
const el = (localName: string) => ({ nodeType: 1, localName });

const out: Record<string, unknown> = {};

// 1. Step 1 -> Step 2 iframe navigation triggers onDom(), invalidates index/missed, and wires the new document via onRoot.
{
  const top = makeDoc();
  const step1 = makeDoc("https://careers.example/icims/step1");
  const step2 = makeDoc("https://careers.example/icims/step2");
  const step1Input = { nodeType: 1, localName: "input", matches: () => true, closest: () => null };
  const step2Input = { nodeType: 1, localName: "input", matches: () => true, closest: () => null };
  currentRoots = [top.doc, step1.doc];
  currentRefs = [
    { info: { kind: "text", label: "First Name", name: "first", autocomplete: "", automationId: "", options: [], required: true, value: ["Ava"] }, els: [step1Input], widget: "native", manual: "" },
  ];

  const v = makeClock();
  let domCalls = 0;
  const onRootDocs: unknown[] = [];
  const t = createTracker({
    doc: top.doc as unknown as Document,
    host: "careers.example",
    commitMs: 10,
    domMs: 100,
    domMaxWaitMs: 500,
    clock: v.clock,
    isTrusted: () => true,
    onDom: () => { domCalls++; },
    onRoot: r => { onRootDocs.push(r); },
    getBank: async () => emptyBank(),
    send: async f => ({ added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
  });

  t.snapshot();
  // Touch step2Input before navigation so it would be cached in `missed` if not cleared on frame load.
  step1.doc.fire("input", [step2Input]);

  // Resource loads must NOT trigger onDom.
  for (const tag of ["img", "script", "link"]) top.doc.fire("load", [el(tag)]);
  v.advance(200);
  const domAfterResources = domCalls;

  // Navigate iframe from step 1 -> step 2 (top.location.href unchanged).
  step1.doc.defaultView = null;
  currentRoots = [top.doc, step2.doc];
  currentRefs = [
    { info: { kind: "text", label: "Work Experience", name: "exp", autocomplete: "", automationId: "", options: [], required: true, value: ["5 years"] }, els: [step2Input], widget: "native", manual: "" },
  ];

  // Fire a burst of 5 iframe loads; should coalesce into one onDom().
  for (let i = 0; i < 5; i++) top.doc.fire("load", [el("iframe")]);
  await sleep(80);
  v.advance(150);

  out.stepNav = {
    domAfterResources,
    domAfterFrameLoad: domCalls,
    wiredTop: onRootDocs.includes(top.doc),
    wiredStep1: onRootDocs.includes(step1.doc),
    wiredStep2: onRootDocs.includes(step2.doc),
    step2WiredOnce: onRootDocs.filter(d => d === step2.doc).length,
    observedRoots: t.observedRoots(),
  };
  t.dispose();
}

// 2. 75 consecutive iframe navigations keep observedRoots() constant and never hit MAX_OBSERVED_ROOTS (64).
{
  FakeMO.active.clear();
  FakeMO.totalCreated = 0;
  FakeMO.totalDisconnected = 0;

  const top = makeDoc();
  let curFrame = makeDoc("https://careers.example/icims/0");
  currentRoots = [top.doc, curFrame.doc];
  currentRefs = [];

  const v = makeClock();
  let domCalls = 0;
  const t = createTracker({
    doc: top.doc as unknown as Document,
    host: "careers.example",
    commitMs: 10,
    domMs: 50,
    domMaxWaitMs: 200,
    clock: v.clock,
    isTrusted: () => true,
    onDom: () => { domCalls++; },
    getBank: async () => emptyBank(),
    send: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
  });

  t.snapshot();
  let maxObserved = t.observedRoots();

  for (let i = 1; i <= 75; i++) {
    curFrame.doc.defaultView = null; // old iframe document unloaded
    curFrame = makeDoc(`https://careers.example/icims/${i}`);
    currentRoots = [top.doc, curFrame.doc];
    top.doc.fire("load", [el("iframe")]);
    t.snapshot();
    if (t.observedRoots() > maxObserved) maxObserved = t.observedRoots();
  }

  // Verify the 75th iframe document STILL has a live MutationObserver that fires onDom().
  v.advance(100);
  const beforeMutation = domCalls;
  const latestObserver = [...FakeMO.active].find(o => o.target === curFrame.doc);
  latestObserver?.trigger();
  v.advance(100);

  out.pruning75 = {
    observedAfter75: t.observedRoots(),
    maxObserved,
    activeMOs: FakeMO.active.size,
    disconnectedMOs: FakeMO.totalDisconnected,
    latestObserved: Boolean(latestObserver),
    domFiredOn75thMutation: domCalls > beforeMutation,
  };
  t.dispose();
}

// 3. Disconnected ShadowRoots are pruned before enforcing MAX_OBSERVED_ROOTS.
{
  FakeMO.active.clear();
  const top = makeDoc();
  let sr = makeShadowRoot(top.doc);
  currentRoots = [top.doc, sr];
  currentRefs = [];

  const t = createTracker({
    doc: top.doc as unknown as Document,
    host: "careers.example",
    isTrusted: () => true,
    getBank: async () => emptyBank(),
    send: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
  });

  t.snapshot();
  for (let i = 0; i < 70; i++) {
    sr.isConnected = false;
    sr.host.isConnected = false;
    sr = makeShadowRoot(top.doc);
    currentRoots = [top.doc, sr];
    t.snapshot();
  }

  out.shadowPruning = {
    observedAfter70: t.observedRoots(),
    activeMOs: FakeMO.active.size,
  };
  t.dispose();
}

// 4. watchUploads(doc) wired via onRoot records a trusted file change inside a same-origin iframe even after input.files is cleared.
{
  const top = makeDoc();
  const frame = makeDoc("https://careers.example/icims/upload");
  currentRoots = [top.doc, frame.doc];
  currentRefs = [];

  const t = createTracker({
    doc: top.doc as unknown as Document,
    host: "careers.example",
    isTrusted: () => true,
    onRoot: r => { if (r.nodeType === 9) watchUploads(r as Document); },
    getBank: async () => emptyBank(),
    send: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
  });

  t.snapshot();

  const fileInput = {
    tagName: "INPUT",
    type: "file",
    name: "icims_resume",
    id: "icims_resume",
    files: [{ name: "resume.pdf", size: 1234 }] as Array<{ name: string; size: number }>,
    getAttribute: (attr: string) => (attr === "data-automation-id" ? "resume-upload" : null),
    closest: () => null,
  };

  // Dispatch trusted change on iframe document while input holds the file.
  const changeHandlers = frame.doc.listeners.get("change") ?? [];
  const fakeEvent = { target: fileInput, isTrusted: true, composedPath: () => [fileInput] } as unknown as Event;
  for (const h of changeHandlers) h(fakeEvent);

  // Page widget clears input.files after uploading.
  fileInput.files = [];

  const ref = {
    info: { kind: "file", label: "Resume", name: "icims_resume", autocomplete: "", automationId: "resume-upload", options: [], required: true, value: [] },
    els: [fileInput],
    widget: "native",
    manual: "",
  } as unknown as import("../src/extract").FieldRef;

  const audit = auditForm([ref]);
  out.iframeUpload = {
    hasValueAfterClear: hasValue(ref),
    missedCount: audit.missedCount,
    fileMissing: audit.fileMissing,
  };
  t.dispose();
}

console.log(JSON.stringify(out));
