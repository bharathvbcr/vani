// A Fill's native waits (resume, cover letter, contacts get and choose) carry the time the Fill has left, and the
// background never waits on the Mac app past it: the call is cut with the "deadline" reply, which the page reads as the
// existing did-not-run reasons. A message with no budget (the popup, the offers) keeps today's limits.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const natives: Array<{ op?: string; key?: string; request?: { op?: string } }> = [];
/** What the Mac app does with each call: a reply, "hang" (never answers) or undefined (host not found). */
let nativeReply: (m: { op?: string; key?: string }) => unknown = () => ({ found: false });
const HANG = Symbol("hang");

beforeAll(async () => {
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_a: string, m: object, cb: (r: unknown) => void) {
        natives.push(m as never);
        const r = nativeReply(m as never);
        if (r === HANG) return;
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        if (r === undefined) { runtime.lastError = { message: "host not found" }; cb(undefined); runtime.lastError = undefined; return; }
        runtime.lastError = undefined;
        cb(r);
      },
      connectNative() { throw new Error("no host"); },
      lastError: undefined,
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    tabs: { onUpdated: { addListener() {} }, onRemoved: { addListener() {} }, query: async () => [], get: async (id: number) => ({ id }), sendMessage: async () => undefined },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener() {} } },
  };
  await import("../src/background.ts?fillbudget");
});
afterAll(() => { g.chrome = savedGlobals.chrome; g.browser = savedGlobals.browser; });

/** The reply, and how long it took: a hung Mac app would otherwise hold this for the transport's own limit. */
async function ask(msg: unknown, sender: object, limit = 5000): Promise<{ reply: unknown; ms: number }> {
  let reply: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  const t0 = Date.now();
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, limit))]);
  return { reply, ms: Date.now() - t0 };
}

const page = { tab: { id: 5 }, frameId: 0, url: "https://jobs.example/apply" };
const H = "https://utaustin.wd1.myworkdayjobs.com";
const workday = { tab: { id: 6 }, frameId: 0, url: `${H}/en-US/UTstaff/job/AUSTIN%2C-TX/FDE_R_1/apply/applyManually` };
const popup = {};
const calls = (op: string) => natives.filter(n => n.op === op).length;
const contactCalls = (op: string) => natives.filter(n => n.op === "contacts" && n.request?.op === op).length;
const CUT = { code: "deadline" };
// The slack a loaded host needs between a 200 ms budget and the reply; the unbudgeted limits are 8 to 45 s.
const SLACK = 2500;

describe("a native wait made for a Fill is cut at the time the Fill has left", () => {
  test("resumeGet with a Mac app that never answers is cut at the budget, not at 10 s", async () => {
    nativeReply = () => HANG;
    natives.length = 0;
    const { reply, ms } = await ask({ type: "resumeGet", budgetMs: 200 }, page);
    expect(reply).toMatchObject(CUT);
    expect(typeof (reply as { error: unknown }).error).toBe("string");
    expect(ms).toBeGreaterThanOrEqual(150);
    expect(ms).toBeLessThan(SLACK);
    expect(calls("resumeGet")).toBe(1);
  });

  test("coverGet likewise", async () => {
    nativeReply = () => HANG;
    const { reply, ms } = await ask({ type: "coverGet", budgetMs: 200 }, page);
    expect(reply).toMatchObject(CUT);
    expect(ms).toBeLessThan(SLACK);
  });

  test("contacts get (8 s) and choose (45 s) likewise, and a cut one is not taken for a host with no Jarvis", async () => {
    nativeReply = () => HANG;
    for (const msg of [{ type: "contacts", op: "get", key: "email", budgetMs: 200 }, { type: "contacts", op: "choose", label: "Hobby", kind: "text", budgetMs: 200 }]) {
      const { reply, ms } = await ask(msg, page);
      expect(reply, JSON.stringify(msg)).toMatchObject(CUT);
      expect(ms, JSON.stringify(msg)).toBeLessThan(SLACK);
    }
    // The next get is asked of the Mac app: a cut reply is not the memo of a host that has no Jarvis.
    nativeReply = () => ({ status: "not_run", note: "the check did not run", code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: true });
    const before = contactCalls("get");
    await ask({ type: "contacts", op: "get", key: "email" }, page);
    await ask({ type: "contacts", op: "get", key: "email" }, page);
    expect(contactCalls("get") - before).toBe(2);
  });

  test("the legacy-key second fetch shares the one budget: a first answer of found:false leaves the second only what is left", async () => {
    natives.length = 0;
    nativeReply = m => (m.op === "resumeGet" && natives.filter(n => n.op === "resumeGet").length === 1 ? { found: false } : HANG);
    const { reply, ms } = await ask({ type: "resumeGet", budgetMs: 300 }, workday);
    expect(calls("resumeGet"), "the canonical key, then the key it was stored under").toBe(2);
    expect(reply).toMatchObject(CUT);
    expect(ms).toBeLessThan(SLACK);
  });

  test("the subframe relay shares it too: the page's own key, the frame's, then the tab's", async () => {
    natives.length = 0;
    nativeReply = m => (m.op === "resumeGet" && natives.filter(n => n.op === "resumeGet").length === 1 ? { found: false } : HANG);
    const frame = { tab: { id: 7, url: "https://jobs.example/apply" }, frameId: 3, url: "https://jobs.example/embed/form" };
    const { reply, ms } = await ask({ type: "resumeGet", budgetMs: 300 }, frame);
    expect(calls("resumeGet")).toBe(2);
    expect(reply).toMatchObject(CUT);
    expect(ms).toBeLessThan(SLACK);
  });

  test("subframe coverGet fallback shares the one budget too", async () => {
    natives.length = 0;
    nativeReply = m => (m.op === "coverGet" && natives.filter(n => n.op === "coverGet").length === 1 ? { found: false } : HANG);
    const frame = { tab: { id: 7, url: "https://jobs.example/apply" }, frameId: 3, url: "https://jobs.example/embed/form" };
    const { reply, ms } = await ask({ type: "coverGet", budgetMs: 300 }, frame);
    expect(calls("coverGet")).toBe(2);
    expect(reply).toMatchObject(CUT);
    expect(ms).toBeLessThan(SLACK);
  });

  test("an answer inside the budget is the answer, whatever the budget", async () => {
    nativeReply = () => ({ found: false });
    natives.length = 0;
    const { reply } = await ask({ type: "resumeGet", budgetMs: 5000 }, page);
    expect(reply).toEqual({ found: false });
    expect(calls("resumeGet")).toBe(1);
  });

  test("a message with no budget, and the popup's, keep the existing path", async () => {
    nativeReply = () => ({ found: false });
    expect((await ask({ type: "resumeGet" }, page)).reply).toEqual({ found: false });
    expect((await ask({ type: "coverGet" }, page)).reply).toEqual({ found: false });
    expect((await ask({ type: "resumeInfo", url: "https://jobs.example/apply" }, popup)).reply).toEqual({ found: false });
  });

  test("a budget that is not a finite number of at most a minute is refused, so it can shorten a wait and never lengthen it", async () => {
    natives.length = 0;
    for (const budgetMs of [0, -1, 60_001, 1e9, Infinity, NaN, "200", null, {}, [200], true]) {
      for (const msg of [{ type: "resumeGet", budgetMs }, { type: "coverGet", budgetMs }, { type: "contacts", op: "get", key: "email", budgetMs }, { type: "contacts", op: "choose", label: "Hobby", kind: "text", budgetMs }]) {
        const { reply } = await ask(msg, page);
        expect(reply, JSON.stringify(msg)).toMatchObject({ error: expect.stringContaining("malformed") });
      }
    }
    expect(natives).toEqual([]);
  });
});
