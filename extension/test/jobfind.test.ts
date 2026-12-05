// The shared job lookup (src/jobfind.ts): one native call per page however many ask, failures remembered with a growing, capped backoff.
import { describe, expect, test } from "bun:test";
import { FIND_FAIL_BASE_MS, FIND_FAIL_MAX_MS, FIND_MAX_PAGES, FIND_OK_TTL_MS, createFindCache, isFindFailure } from "../src/jobfind";

const URL_A = "https://jobs.example/role/1";
const GOOD = { found: true, job: { key: "k", row: null } };

function setup(reply: (n: number, url: string) => unknown | Promise<unknown> = () => GOOD) {
  let t = 1_000_000;
  const calls: string[] = [];
  const cache = createFindCache({
    now: () => t,
    native: async url => { calls.push(url); return reply(calls.length, url); },
  });
  return { cache, calls, advance: (ms: number) => { t += ms; } };
}

/** A native call that stays open until released. */
function gated() {
  const waiting: Array<(v: unknown) => void> = [];
  const s = setup(() => new Promise(r => { waiting.push(r); }));
  return { ...s, release: (v: unknown = GOOD) => { for (const r of waiting.splice(0)) r(v); } };
}

describe("one lookup per page", () => {
  test("many concurrent askers for one page share one native call and one reply", async () => {
    const { cache, calls, release } = gated();
    const asks = Array.from({ length: 12 }, (_, i) => cache.find(URL_A, i % 3 === 0 ? { fresh: true } : undefined));
    expect(calls).toEqual([URL_A]);
    release();
    const replies = await Promise.all(asks);
    expect(calls.length).toBe(1);
    expect(new Set(replies).size).toBe(1);
  });

  test("urls that differ only in tracking and fragment are one page; another page is its own lookup", async () => {
    const { cache, calls } = setup();
    await Promise.all([cache.find(URL_A), cache.find(URL_A + "?utm_source=x#apply"), cache.find("https://jobs.example/role/2")]);
    expect(calls.length).toBe(2);
  });

  test("a good reply is reused for a minute, then looked up again", async () => {
    const { cache, calls, advance } = setup();
    await cache.find(URL_A);
    advance(FIND_OK_TTL_MS - 1);
    await cache.find(URL_A);
    expect(calls.length).toBe(1);
    advance(2);
    await cache.find(URL_A);
    expect(calls.length).toBe(2);
  });

  test("fresh skips a settled reply but not a lookup in flight", async () => {
    const { cache, calls, release } = gated();
    const first = cache.find(URL_A);
    const joined = cache.find(URL_A, { fresh: true });
    expect(calls.length).toBe(1);
    release();
    await Promise.all([first, joined]);
    const again = cache.find(URL_A, { fresh: true });
    expect(calls.length).toBe(2);
    release();
    await again;
  });

  test("a native call that throws is a remembered failure, not a throw", async () => {
    const { cache, calls } = setup(() => { throw new Error("boom"); });
    expect(await cache.find(URL_A)).toMatchObject({ error: "boom", code: "unreachable" });
    await cache.find(URL_A);
    expect(calls.length).toBe(1);
  });
});

describe("failure backoff", () => {
  test("a failed lookup is not re-sent inside the backoff and is re-sent after it", async () => {
    const { cache, calls, advance } = setup(() => ({ error: "timed out", code: "agent" }));
    const first = await cache.find(URL_A);
    expect(isFindFailure(first)).toBe(true);
    advance(FIND_FAIL_BASE_MS - 1);
    expect(await cache.find(URL_A)).toBe(first);
    expect(calls.length).toBe(1);
    advance(1);
    await cache.find(URL_A);
    expect(calls.length).toBe(2);
  });

  test("repeated failures double the wait up to the cap, and one success resets it", async () => {
    let fail = true;
    const { cache, calls, advance } = setup(() => (fail ? { error: "down", code: "unreachable" } : GOOD));
    const waits: number[] = [];
    await cache.find(URL_A);
    for (let i = 0; i < 8; i++) {
      let w = 0;
      for (;;) { // the least wait after which a new call is made
        advance(1_000);
        w += 1_000;
        const n = calls.length;
        await cache.find(URL_A);
        if (calls.length > n) break;
      }
      waits.push(w);
    }
    expect(waits.slice(0, 4)).toEqual([5_000, 10_000, 20_000, 40_000]);
    expect(Math.max(...waits)).toBe(FIND_FAIL_MAX_MS);
    expect(waits.slice(-2)).toEqual([FIND_FAIL_MAX_MS, FIND_FAIL_MAX_MS]);
    fail = false;
    advance(FIND_FAIL_MAX_MS);
    await cache.find(URL_A);
    fail = true;
    advance(FIND_OK_TTL_MS);
    const n = calls.length;
    await cache.find(URL_A); // fails once more: the wait starts again at the base
    advance(FIND_FAIL_BASE_MS);
    await cache.find(URL_A);
    expect(calls.length).toBe(n + 2);
  });

  test("a non-object reply is a failure; a good reply that says no row is not", () => {
    for (const r of [undefined, null, "x", 5]) expect(isFindFailure(r)).toBe(true);
    expect(isFindFailure({ found: false })).toBe(false);
    expect(isFindFailure({ error: "x" })).toBe(true);
  });

  test("a failure of one page does not hold back another", async () => {
    const { cache, calls } = setup((_, url) => (url === URL_A ? { error: "down", code: "agent" } : GOOD));
    await cache.find(URL_A);
    expect(await cache.find("https://jobs.example/other")).toBe(GOOD);
    expect(calls.length).toBe(2);
  });
});

describe("bounds", () => {
  test("clear forgets replies, and a lookup that settles after it does not come back", async () => {
    const { cache, calls, release } = gated();
    const late = cache.find(URL_A);
    cache.clear();
    release({ stale: true });
    await late;
    const next = cache.find(URL_A);
    expect(calls.length).toBe(2);
    release();
    expect(await next).toBe(GOOD);
  });

  test("the map holds at most FIND_MAX_PAGES pages, dropping the least recently used", async () => {
    const { cache, calls } = setup();
    for (let i = 0; i < FIND_MAX_PAGES + 10; i++) await cache.find("https://jobs.example/p/" + i);
    expect(calls.length).toBe(FIND_MAX_PAGES + 10);
    await cache.find("https://jobs.example/p/" + (FIND_MAX_PAGES + 9)); // newest: still held
    expect(calls.length).toBe(FIND_MAX_PAGES + 10);
    await cache.find("https://jobs.example/p/0"); // oldest: gone
    expect(calls.length).toBe(FIND_MAX_PAGES + 11);
  });

  test("a page with no usable URL is looked up as given and still settles", async () => {
    const { cache, calls } = setup();
    await cache.find("about:blank");
    await cache.find("about:blank");
    expect(calls.length).toBe(1);
  });
});
