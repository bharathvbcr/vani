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
  mk("Favourite tool kept", "Zqhammer"),
  mk("Favourite tool changed", "Zqwrench"),
];
// Review's Apply tags its element (extract.AI_ATTR, the value it wrote); the tracker reads the tags from there.
const aiTag: Record<number, string> = { 4: JSON.stringify(["Zqhammer"]), 5: JSON.stringify(["Zqhammer"]) };
const els = infos.map((_, i) => ({ nodeType: 1, id: "e" + i, getAttribute: (n: string) => (n === "data-vani-ai" ? aiTag[i] ?? null : null) }));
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
/** A reply naming the sent rows with these labels as stored (by their index in the batch the tracker sent). */
const storing = (counts: Reply, labels: string[]) => (sent: FieldInfo[]): Reply => ({ ...counts, stored: sent.flatMap((f, i) => labels.includes(f.label) ? [i] : []) });
async function scenario(reply: Reply | null | ((sent: FieldInfo[]) => Reply), onLearned: (f: readonly FieldInfo[]) => void, touched: number[] = [0, 1, 2, 3]): Promise<boolean> {
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", getBank: async () => emptyBank(), isTrusted: () => true,
    send: async fields => (typeof reply === "function" ? reply(fields) : reply) as never, onLearned, commitMs: 10,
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

const both = ["Favourite colour", "Favourite editor"];
await scenario(storing(counts, both), grab("saved"));
await scenario(storing({ ...counts, added: 0, updated: 2 }, both), grab("updated"));
await scenario(storing({ ...counts, added: 0, updated: 0 }, []), grab("nothingStored"));
// The background stored one of the two: only that one is claimed.
await scenario(storing({ ...counts, added: 1 }, ["Favourite editor"]), grab("oneStored"));
// A reply that does not say which rows it stored claims none.
await scenario(counts, grab("noStoredList"));
// A stored index naming the model draft still never makes it the person's answer; an index past the batch names nothing.
await scenario(storing(counts, ["Notes drafted by a model"]), grab("draftStored"));
await scenario({ ...counts, stored: [99] }, grab("outOfRange"));
await scenario({ error: "capture is turned off for this site" }, grab("refused"));
await scenario(null, grab("failed"));
// The bank filled part way: the row it did store is still claimed, the refused one is not.
await scenario(storing({ ...counts, added: 1, skippedFull: 1 }, ["Favourite colour"]), grab("bankFull"));
out.throwingCallbackBreaksFlush = await scenario(storing(counts, both), () => { throw new Error("report failed"); });
out.onlySecretTouched = "none";
await scenario(storing(counts, ["Account password"]), grab("onlySecret"), [2]);
// A value Review's provider wrote is not the person's answer; one they changed after the Apply is (bank.providerWrote).
await scenario(storing(counts, ["Favourite tool kept", "Favourite tool changed"]), grab("providerValues"), [4, 5]);
// A confirmation the background left alone (its answer changed meanwhile) is not marked sent: the next Save sends it again.
{
  const review = { ...emptyBank(), answers: { "favourite colour": { key: "favourite colour", labels: ["favourite colour"], kind: "text" as const, value: ["blue"], sensitivity: "standard" as const, signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: true } } };
  const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
  const sends: FieldInfo[][] = [];
  // The person edits the answer in the Mac app while the Save is in flight: after it, the bank holds their newer "green".
  const edited = { ...review, answers: { "favourite colour": { ...review.answers["favourite colour"], value: ["green"], review: false } } };
  let bank = review;
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example", getBank: async () => bank, isTrusted: () => true,
    send: async fields => { sends.push(fields); bank = edited; return { ...counts, added: 0, stored: [] } as never; }, commitMs: 10,
  });
  doc.fire("change", els[0]!);
  await t.flush("saved", true);
  await t.flush("route"); // an automatic capture: the declined value must not replay
  await t.flush("saved", true);
  t.dispose();
  out.staleConfirmSends = sends.map(s => s.filter(f => f.label === "Favourite colour").map(f => f.confirms !== undefined));
}
console.log(JSON.stringify(out));
