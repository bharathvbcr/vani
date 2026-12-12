// Helper for tracker-roots.test.ts (not collected: no .test.). Runs in its own bun process because it mocks ../src/extract.
import { mock } from "bun:test";
import type { FieldInfo } from "../src/types";
import { emptyBank } from "../src/types";

const info = (label: string, value: string[] = ["hello"]): FieldInfo => ({
  kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value,
});

type Fake = Record<string, unknown>;
let scanRoots: Fake[] = [];
let scanRefs: Array<{ info: FieldInfo; els: Fake[]; widget: string; manual: string }> = [];

const real = await import("../src/extract");
mock.module("../src/extract", () => ({
  ...real,
  readRefValue: (r: { info: FieldInfo }) => r.info.value,
  scanForm: () => ({ roots: scanRoots, refs: scanRefs }),
}));

let moCreated = 0;
let moDisconnected = 0;
const activeObservers = new Map<unknown, { disconnected: boolean }>();
(globalThis as Record<string, unknown>).MutationObserver = class {
  target: unknown = null;
  rec = { disconnected: false };
  constructor(_cb: () => void) { moCreated++; }
  observe(t: unknown) { this.target = t; activeObservers.set(t, this.rec); }
  disconnect() {
    if (!this.rec.disconnected) {
      this.rec.disconnected = true;
      moDisconnected++;
      if (this.target && activeObservers.get(this.target) === this.rec) activeObservers.delete(this.target);
    }
  }
};

const { createTracker } = await import("../src/tracker");

function makeTarget() {
  const listeners = new Map<string, Array<{ fn: (e: Event) => void; capture: boolean }>>();
  let added = 0;
  let removed = 0;
  return {
    added: () => added,
    removed: () => removed,
    activeCount: () => {
      let n = 0;
      for (const arr of listeners.values()) n += arr.length;
      return n;
    },
    addEventListener(type: string, fn: (e: Event) => void, capture = false) {
      added++;
      const arr = listeners.get(type) ?? [];
      arr.push({ fn, capture: !!capture });
      listeners.set(type, arr);
    },
    removeEventListener(type: string, fn: (e: Event) => void, capture = false) {
      const arr = listeners.get(type);
      if (!arr) return;
      const idx = arr.findIndex(x => x.fn === fn && x.capture === !!capture);
      if (idx >= 0) { arr.splice(idx, 1); removed++; }
    },
    fire(type: string, path: Fake[] = []) {
      const e = Object.assign(new Event(type), { composedPath: () => path });
      for (const { fn } of [...(listeners.get(type) ?? [])]) fn(e);
      return e;
    },
  };
}

const win = Object.assign(makeTarget(), { location: { href: "https://jobs.example/apply" } });
const doc = Object.assign(makeTarget(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
const host = { isConnected: true };
const shadow = Object.assign(makeTarget(), {
  nodeType: 11,
  isConnected: true,
  host,
  ownerDocument: doc,
});
const shadowInput: Fake = { nodeType: 1, name: "city", parentElement: null, getRootNode: () => shadow };
const fillerA: Fake = { nodeType: 1, name: "a", parentElement: null, getRootNode: () => doc };
const fillerB: Fake = { nodeType: 1, name: "b", parentElement: null, getRootNode: () => doc };
const fillerRefs = [
  { info: info("Filler A", [""]), els: [fillerA], widget: "native", manual: "" },
  { info: info("Filler B", [""]), els: [fillerB], widget: "native", manual: "" },
];

const sent: string[] = [];
const onRootCalls: unknown[] = [];
const tracker = createTracker({
  doc: doc as unknown as Document,
  host: "jobs.example",
  getBank: async () => emptyBank(),
  commitMs: 10,
  isTrusted: () => true,
  send: async fields => {
    sent.push(...fields.map(f => `${f.label}=${f.value.join(",")}`));
    return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 };
  },
  onRoot: r => { onRootCalls.push(r); },
});

// Phase 1: wire document + shadow root and verify capture works
scanRoots = [doc, shadow];
scanRefs = [{ info: info("City", ["Seattle"]), els: [shadowInput], widget: "native", manual: "" }, ...fillerRefs];
tracker.snapshot();
const afterInitialWire = {
  observedRoots: tracker.observedRoots(),
  shadowActiveListeners: shadow.activeCount(),
  shadowObserved: activeObservers.has(shadow),
  onRootCount: onRootCalls.filter(r => r === shadow).length,
};

shadow.fire("input", [shadowInput]);
await tracker.flush("initial");
const sentAfterInitial = [...sent];

// Phase 2: detach shadow root and trigger pruneObservers() via snapshot()
shadow.isConnected = false;
host.isConnected = false;
scanRoots = [doc];
scanRefs = [...fillerRefs];
tracker.snapshot();
const afterPrune = {
  observedRoots: tracker.observedRoots(),
  shadowActiveListeners: shadow.activeCount(),
  shadowObserved: activeObservers.has(shadow),
  moDisconnected,
};

// Phase 3: reattach the EXACT SAME ShadowRoot instance and re-scan
shadow.isConnected = true;
host.isConnected = true;
scanRoots = [doc, shadow];
scanRefs = [{ info: info("City", ["Boston"]), els: [shadowInput], widget: "native", manual: "" }, ...fillerRefs];
tracker.snapshot();
const afterReattach = {
  observedRoots: tracker.observedRoots(),
  shadowActiveListeners: shadow.activeCount(),
  shadowObserved: activeObservers.has(shadow),
  onRootCount: onRootCalls.filter(r => r === shadow).length,
};

shadow.fire("input", [shadowInput]);
await tracker.flush("reattached");
const sentAfterReattach = [...sent];

// Phase 4: dispose cleans up all remaining roots
tracker.dispose();
const afterDispose = {
  observedRoots: tracker.observedRoots(),
  docActiveListeners: doc.activeCount(),
  shadowActiveListeners: shadow.activeCount(),
  activeObserversSize: activeObservers.size,
  moCreated,
  moDisconnected,
};

console.log(JSON.stringify({
  afterInitialWire,
  sentAfterInitial,
  afterPrune,
  afterReattach,
  sentAfterReattach,
  afterDispose,
}));
