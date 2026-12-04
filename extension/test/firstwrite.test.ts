// firstWrite is the time of the first field Fill actually wrote, not the end of the pass (fillAll's onWritten hook).
import { afterAll, describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import { clearMarks, fillAll } from "../src/fill";
import { createFillTelemetry } from "../src/fillreport";
import { type Answer, type FieldInfo, type Match, emptyBank } from "../src/types";

class Ev { constructor(public type: string) {} }
class Doc {
  hidden = false;
  body = { append() {} };
  defaultView = { Event: Ev, InputEvent: Ev, HTMLInputElement: class {}, HTMLTextAreaElement: class {}, requestAnimationFrame: (cb: () => void) => { cb(); return 1; } };
}
/** A text box whose every write costs `cost` fake milliseconds. */
class Box {
  localName = "input"; type = "text"; isConnected = true; maxLength = -1;
  style: Record<string, string> = {}; attrs: Record<string, string> = {};
  ownerDocument = new Doc();
  private v = "";
  constructor(private tick: () => void) {}
  get value(): string { return this.v; }
  set value(x: string) { this.v = x; this.tick(); }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  dispatchEvent(): boolean { return true; }
  closest(): null { return null; }
  focus(): void {}
  blur(): void {}
}
const info = (label: string): FieldInfo => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] });
const answer = (key: string): Answer => ({ key, labels: [], kind: "text", value: ["ok"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false });
const match = (key: string): Match => ({ answer: answer(key), via: "label", score: 0.9, value: ["ok"], review: false });

describe("firstWrite", () => {
  afterAll(() => clearMarks({ querySelectorAll: () => [] } as unknown as ParentNode));

  test("is when the first field was written, not when the pass ended", async () => {
    let t = 0;
    const tel = createFillTelemetry(() => t);
    const refs: FieldRef[] = ["A", "B", "C"].map(l => ({ info: info(l), els: [new Box(() => { t += 100; }) as unknown as HTMLElement], widget: "native", manual: "" }));
    const matches = new Map(refs.map((r, i) => [r, match("k" + i)] as const));
    const out = await fillAll(refs, emptyBank(), "jobs.example", { matches, onField: tel.onField, onWritten: tel.onWritten });
    expect(out.map(o => o.filled)).toEqual([true, true, true]);
    const r = tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan: { fields: 3, capped: false, nodesCapped: false, unread: 0 }, personal: [] })!;
    expect(r.ms?.total).toBe(300);
    expect(r.ms?.firstWrite).toBe(100);
  });

  test("fillAll calls onWritten once, after the first filled field only; a pass that writes nothing never calls it", async () => {
    let t = 0;
    const calls: number[] = [];
    const mk = (l: string) => ({ info: info(l), els: [new Box(() => { t += 10; }) as unknown as HTMLElement], widget: "native", manual: "" }) as FieldRef;
    const [a, b, c] = [mk("A"), mk("B"), mk("C")];
    // A has no saved answer (left), B and C are written: the hook fires at B's write.
    await fillAll([a, b, c], emptyBank(), "jobs.example", { matches: new Map([[b, match("kb")], [c, match("kc")]]), onWritten: () => { calls.push(t); } });
    expect(calls).toEqual([10]);
    calls.length = 0;
    await fillAll([mk("D")], emptyBank(), "jobs.example", { onWritten: () => { calls.push(t); } });
    expect(calls).toEqual([]);
  });

  test("an onWritten that throws does not change the fill", async () => {
    const r = { info: info("A"), els: [new Box(() => undefined) as unknown as HTMLElement], widget: "native", manual: "" } as FieldRef;
    const out = await fillAll([r], emptyBank(), "jobs.example", { matches: new Map([[r, match("k")]]), onWritten: () => { throw new Error("boom"); } });
    expect(out[0]?.filled).toBe(true);
  });

  test("telemetry records only the first onWritten, and a field that did not fill leaves it 0", () => {
    let t = 0;
    const tel = createFillTelemetry(() => t);
    t = 5; tel.onWritten();
    t = 50; tel.onWritten();
    expect(tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan: { fields: 1, capped: false, nodesCapped: false, unread: 0 }, personal: [] })!.ms?.firstWrite).toBe(5);
    const none = createFillTelemetry(() => t);
    none.onField({ info: info("A"), els: [], widget: "native", manual: "" }, { label: "A", filled: true }, 1);
    expect(none.toReport({ trigger: "fill", exit: "done", portal: "other", scan: { fields: 1, capped: false, nodesCapped: false, unread: 0 }, personal: [] })!.ms?.firstWrite).toBe(0);
  });
});
