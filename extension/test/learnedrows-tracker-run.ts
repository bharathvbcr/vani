// Helper for learnedrows-tracker.test.ts (not collected: no .test.). Run as its own `bun` process because it replaces
// ../src/extract with a fake form scan, which must not leak into other test files. Prints one JSON line: for each scenario,
// the labels the tracker's onLearned was called with ("-" when it was not called).
import { mock } from "bun:test";
import type { FieldInfo } from "../src/types";
import { emptyBank } from "../src/types";

const mk = (label: string, value: string, over: Partial<FieldInfo> = {}): FieldInfo => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [value], ...over });
const infos: FieldInfo[] = [
  mk("Favourite colour", "blue"),
  mk("Favourite editor", "vim"),
  mk("Account password", "s3cret-pass", { kind: "password" }),
  mk("Notes drafted by a model", "a draft", { drafted: true }),
];
const els = infos.map((_, i) => ({ nodeType: 1, id: "e" + i }));
const real = await import("../src/extract");
mock.module("../src/extract", () => ({
  ...real,
  readRefValue: (r: { info: FieldInfo }) => r.info.value,
  scanForm: () => ({ roots: [], refs: infos.map((info, i) => ({ info, els: [els[i]], widget: "native", manual: "" })) }),
}));
(globalThis as Record<string, unknown>).MutationObserver = class { observe() {} disconnect() {} };
const { createTracker } = await import("../src/tracker");

function target() {
  const l = new Map<string, Array<(e: Event) => void>>();
  return {
    addEventListener(t: string, f: (e: Event) => void) { l.set(t, [...(l.get(t) ?? []), f]); },
    removeEventListener() {},
    fire(t: string, el: object) { const e = Object.assign(new Event(t), { composedPath: () => [el] }); for (const f of l.get(t) ?? []) f(e); },
  };
}

type Reply = Record<string, unknown>;
async function scenario(reply: Reply | null, onLearned: (f: readonly FieldInfo[]) => void, touched: number[] = [0, 1, 2, 3]): Promise<boolean> {
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", getBank: async () => emptyBank(), isTrusted: () => true,
    send: async () => reply as never, onLearned, commitMs: 10,
  });
  for (const i of touched) doc.fire("change", els[i]!);
  let threw = false;
  try { await t.flush("saved"); } catch { threw = true; }
  t.dispose();
  return threw;
}

const counts = { added: 2, updated: 0, skippedSecret: 1, skippedSelfId: 0, skippedEmpty: 0 };
const out: Record<string, unknown> = {};
const grab = (name: string) => (f: readonly FieldInfo[]) => { out[name] = f.map(x => x.label); };

await scenario(counts, grab("saved"));
await scenario({ ...counts, added: 0, updated: 1 }, grab("updated"));
await scenario({ ...counts, added: 0, updated: 0 }, grab("nothingStored"));
await scenario({ error: "capture is turned off for this site" }, grab("refused"));
await scenario(null, grab("failed"));
await scenario({ ...counts, skippedFull: 1 }, grab("bankFull"));
out.throwingCallbackBreaksFlush = await scenario(counts, () => { throw new Error("report failed"); });
out.onlySecretTouched = "none";
await scenario(counts, grab("onlySecret"), [2]);
console.log(JSON.stringify(out));
