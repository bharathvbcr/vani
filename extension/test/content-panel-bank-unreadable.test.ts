// A scan whose bank read failed has matched nothing, so listing every field as a new question would misreport the form.
// The panel says the saved answers could not be read instead, keeps Fill usable for a later press, and still appears only
// where it would with a readable bank. The real content script over test/fakepage.ts.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome };
const LABELS = ["Preferred name", "Email address", "Phone number"];
const NOTICE = "Vani could not read your saved answers.";
const page = createFakePage("https://forms.example/apply", [LABELS[0]!], null);
let bankReadable = false;
let listener: Listener | undefined;

const settle = async (ms: number): Promise<void> => { await new Promise(r => setTimeout(r, ms)); };
const shown = (s: string): boolean => page.texts.some(t => t.includes(s));
/** The page's own activity: an input event, which rescans after its 300 ms debounce. */
async function activity(): Promise<void> {
  for (const fn of page.docListeners.input ?? []) fn({ type: "input", target: null });
  await settle(450);
}

beforeAll(async () => {
  page.install();
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendMessage(msg: { type?: string }) {
        if (msg.type === "getBank") return Promise.resolve(bankReadable ? { bank: emptyBank() } : { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content-core.ts?bank-unreadable-panel");
  await settle(100);
});

afterAll(() => { page.restore(); g.chrome = saved.chrome; });

describe("the panel when the saved answers cannot be read", () => {
  test("a page with too few fields and no posting gets no panel, as with a readable bank", async () => {
    expect(listener).toBeDefined();
    await activity();
    expect(page.mounted.length).toBe(0);
  });

  test("a form gets the panel with the notice, not its fields listed as new questions, and Fill stays usable", async () => {
    page.setLabels(LABELS);
    await activity();
    expect(page.mounted.length).toBeGreaterThan(0);
    expect(shown(NOTICE + " Press Fill to try again.")).toBe(true);
    for (const l of LABELS) expect(shown(l)).toBe(false);
    const fill = page.made.find(e => e.localName === "button" && String(e.textContent).startsWith("Fill"));
    expect(fill).toBeDefined();
    expect(fill.disabled).toBe(false);
    expect(page.texts.filter(t => t.includes("Every detected field has a saved answer"))).toEqual([]);
  });

  test("once the bank reads again the notice gives way to the real list", async () => {
    bankReadable = true;
    await activity();
    expect(page.texts.at(-1)).not.toContain(NOTICE);
    for (const l of LABELS) expect(shown(l)).toBe(true);
  });
});
