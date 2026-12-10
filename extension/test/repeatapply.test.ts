// The repeat-apply notice: parsed defensively off the host's jobFind reply, drawn as a passive note,
// and never in the way of Fill. No DOM and no chrome. How the card is drawn is pinned in content-ui.test.ts.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createRepeatNote, parseFindRepeatApply, parseRepeatApply } from "../src/repeatapply";
import { createNoticeStack } from "../src/pageui";
import { parseFindRow } from "../src/jobrow";

const NOTE = {
  count: 2,
  window_days: 60,
  latest_key: "ab:acme:2",
  latest_title: "Staff Data Engineer",
  latest_at: "2026-10-13T12:00:00Z",
  text: "You applied to 2 other roles at Acme in the last 60 days (most recent: Staff Data Engineer, 2026-10-13). Some application systems silently reject a repeat application to one company.",
};

const GOLDEN = JSON.parse(readFileSync(join(import.meta.dir, "../../internal/jobview/testdata/rows.golden.json"), "utf8")) as { rows: Array<Record<string, unknown>> };

describe("parsing the note", () => {
  test("a well-formed note is read", () => {
    expect(parseRepeatApply(NOTE)).toEqual({ count: 2, windowDays: 60, latestTitle: "Staff Data Engineer", latestAt: "2026-10-13T12:00:00Z", text: NOTE.text });
  });

  test("a malformed note shows nothing", () => {
    for (const bad of [null, undefined, [], "x", 3, {}, { ...NOTE, text: "" }, { ...NOTE, text: 5 }, { ...NOTE, count: 0 }, { ...NOTE, count: -1 }, { ...NOTE, count: 1.5 },
      { ...NOTE, count: "2" }, { ...NOTE, window_days: 0 }, { ...NOTE, window_days: 99999 }, { ...NOTE, count: NaN }, { ...NOTE, text: "   \n\u0000 " }]) {
      expect(parseRepeatApply(bad)).toBeNull();
    }
  });

  test("text off the wire is cleaned and bounded", () => {
    const n = parseRepeatApply({ ...NOTE, text: "a\u001b[31m\nb" + "z".repeat(2000), latest_title: "t".repeat(900) });
    expect(n).not.toBeNull();
    expect(n!.text).not.toMatch(/[\u0000-\u001f]/);
    expect(n!.text.length).toBeLessThanOrEqual(600);
    expect(n!.latestTitle.length).toBeLessThanOrEqual(200);
  });

  test("the reply's note is read from job.repeatApply, and only for a found job", () => {
    expect(parseFindRepeatApply({ found: true, job: { key: "k", repeatApply: NOTE } })?.count).toBe(2);
    expect(parseFindRepeatApply({ found: false, job: { key: "k", repeatApply: NOTE } })).toBeNull();
    expect(parseFindRepeatApply({ found: true })).toBeNull();
    expect(parseFindRepeatApply(undefined)).toBeNull();
    // An older vani (no field) and the old reply shape give no notice.
    expect(parseFindRepeatApply({ found: true, job: { key: "k", row: GOLDEN.rows[0] } })).toBeNull();
  });
});

describe("old and new replies", () => {
  test("a reply without the note parses exactly as before", () => {
    const row = GOLDEN.rows[0]!;
    expect(parseFindRow({ found: true, job: { key: "k", row } })).toEqual({ row });
    expect(parseFindRow({ found: true, job: { key: "k" } })).toEqual({ row: null });
    expect("repeatApply" in (parseFindRow({ found: true, job: { key: "k", row } }) as object)).toBe(false);
  });

  test("the note rides beside the row, and beside no row", () => {
    const row = GOLDEN.rows[0]!;
    const withRow = parseFindRow({ found: true, job: { key: "k", row, repeatApply: NOTE } });
    expect("row" in withRow && withRow.row).toEqual(row);
    expect("repeatApply" in withRow && withRow.repeatApply?.count).toBe(2);
    const noRow = parseFindRow({ found: true, job: { key: "k", repeatApply: NOTE } });
    expect("row" in noRow && noRow.row).toBeNull();
    expect("repeatApply" in noRow && noRow.repeatApply?.windowDays).toBe(60);
  });

  test("a malformed note leaves the row as it was", () => {
    const row = GOLDEN.rows[0]!;
    expect(parseFindRow({ found: true, job: { key: "k", row, repeatApply: { count: "many" } } })).toEqual({ row });
  });
});

// The notice is a passive drawer in the panel. It must stay out of the way of filling a form: fill()
// never reads it, awaits it or branches on it, and the one place it is drawn is the scan's panel update.
describe("it never blocks Fill", () => {
  const content = readFileSync(join(import.meta.dir, "../src/content-core.ts"), "utf8");
  function between(start: string, end: string): string {
    const a = content.indexOf(start);
    const b = content.indexOf(end, a + start.length);
    if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
    return content.slice(a, b);
  }

  test("fill() does not touch the notice or the cached note", () => {
    const fill = between("async function fill(", "// --- floating panel");
    for (const word of ["showRepeat", "repeatCard", "repeatApply", "vaniRepeatApply", "repeatDismissedFor"]) expect(fill).not.toContain(word);
  });

  test("the Fill button is wired straight to fill(), with no check of the notice in front of it", () => {
    const line = content.split("\n").find(l => l.includes("onFill:"))!;
    expect(line).toContain("void fill()");
    expect(line).not.toContain("repeat");
  });

  test("the notice is drawn from the scan reply only, and the scan does not wait on it", () => {
    // showRepeat is called from the scan's panel update (scheduleScan) and from its own Dismiss button, and nowhere else.
    const draw = between("async function scheduleScan(", "/** The repeat-apply note");
    const own = between("function showRepeat(", "\n}\n");
    const rest = content.replace(draw, "").replace(own, "");
    expect(rest).not.toMatch(/showRepeat\(/);
    expect(draw).toContain("showRepeat(note, location.href)");
    const scanFn = between("async function scan(", "/** Watches the page");
    // The note is read from the answer the relevance lookup already fetched; no extra await, no throw.
    expect(scanFn).toContain("vaniRepeatApply()");
    expect(scanFn).not.toMatch(/await[^\n]*repeat/i);
  });
});

// The card over the page kit: the slice of a DOM it uses is faked (bun has none), the way pageui.test.ts does it.
class FakeNode {
  attrs = new Map<string, string>();
  children: FakeNode[] = [];
  listeners = new Map<string, Array<(e: unknown) => void>>();
  parent: FakeNode | null = null;
  own = "";
  constructor(public tagName: string) {}
  get isConnected(): boolean { let n: FakeNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
  get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.own = v; this.children = []; }
  setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
  removeAttribute(k: string): void { this.attrs.delete(k); }
  getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
  append(...nodes: FakeNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
  remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
  addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
  click(): void { for (const f of this.listeners.get("click") ?? []) f({}); }
  walk(): FakeNode[] { return [this, ...this.children.flatMap(c => c.walk())]; }
}
function kit() {
  const root = new FakeNode("#document-root");
  const layer = new FakeNode("div");
  root.append(layer);
  const doc = { createElement: (t: string) => new FakeNode(t), createElementNS: (_ns: string, t: string) => new FakeNode(t) } as unknown as Document;
  const stack = createNoticeStack(() => layer as unknown as HTMLElement);
  return { layer, stack, note: createRepeatNote(doc, stack) };
}
const dismiss = (n: FakeNode): FakeNode => n.walk().find(x => x.tagName === "button" && x.textContent === "Dismiss")!;

describe("the repeat-apply card", () => {
  test("a note is one card holding its text as text", () => {
    const { layer, note } = kit();
    note.show({ text: NOTE.text }, "https://x.example/a");
    expect(layer.children).toHaveLength(1);
    expect(layer.textContent).toContain("You applied to 2 other roles at Acme");
    expect(layer.walk().some(n => n.tagName === "img")).toBe(false);
  });

  test("text that looks like markup stays text", () => {
    const { layer, note } = kit();
    note.show({ text: "<img src=x onerror=alert(1)>" }, "https://x.example/a");
    expect(layer.walk().map(n => n.tagName).filter(t => t === "img")).toEqual([]);
    expect(layer.textContent).toContain("<img src=x onerror=alert(1)>");
  });

  test("no note, or one with no text, clears the card", () => {
    const { layer, note } = kit();
    note.show({ text: "Applied lately." }, "https://x.example/a");
    note.show(undefined, "https://x.example/a");
    expect(layer.children).toHaveLength(0);
    note.show({ text: "Applied lately." }, "https://x.example/a");
    note.show({ text: "" }, "https://x.example/a");
    expect(layer.children).toHaveLength(0);
  });

  test("showing it again does not stack copies, and changed text replaces the card", () => {
    const { layer, note } = kit();
    for (let i = 0; i < 5; i++) note.show({ text: "Applied lately." }, "https://x.example/a");
    expect(layer.children).toHaveLength(1);
    note.show({ text: "Applied twice lately." }, "https://x.example/a");
    expect(layer.children).toHaveLength(1);
    expect(layer.textContent).toContain("Applied twice lately.");
  });

  test("a card the page removed is put back by the next scan", () => {
    const { layer, note } = kit();
    note.show({ text: "Applied lately." }, "https://x.example/a");
    layer.children[0]!.remove();
    note.show({ text: "Applied lately." }, "https://x.example/a");
    expect(layer.children).toHaveLength(1);
  });

  test("dismissing hides it for that page across rescans, and not for another page", () => {
    const { layer, note } = kit();
    const note1 = { text: "Applied lately." };
    note.show(note1, "https://x.example/a");
    dismiss(layer).click();
    expect(layer.children).toHaveLength(0);
    note.show(note1, "https://x.example/a"); // a page-activity rescan
    expect(layer.children).toHaveLength(0);
    note.show(note1, "https://x.example/b");
    expect(layer.children).toHaveLength(1);
  });
});

describe("the notice stack", () => {
  test("a key keeps one card, a second put replaces it, null clears it, and keys are independent", () => {
    const { layer, stack } = kit();
    const card = (t: string) => { const n = new FakeNode("div"); n.textContent = t; return n as unknown as HTMLElement; };
    stack.put("a", card("one"));
    stack.put("b", card("other"));
    stack.put("a", card("two"));
    expect(layer.children.map(c => c.textContent).sort()).toEqual(["other", "two"]);
    expect(stack.has("a")).toBe(true);
    stack.put("a", null);
    expect(stack.has("a")).toBe(false);
    expect(layer.children.map(c => c.textContent)).toEqual(["other"]);
    stack.put("never", null); // clearing a key never put is a no-op
    expect(layer.children).toHaveLength(1);
  });
});
