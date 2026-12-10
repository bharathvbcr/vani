import { describe, expect, test } from "bun:test";
import { SIMILAR_CACHE_MAX_CHARS, type SimilarStore, createSimilarCache } from "../src/simcache";

const ran = (n: number) => ({ available: true, split: 1, private: false, pairs: [], n });
const req = (...texts: string[]) => ({ texts, split: 1, minCos: 0.95, private: false });

describe("similar cache", () => {
  test("keeps the first reply and answers an identical request with it", async () => {
    const c = createSimilarCache(() => 0);
    await c.set(req("a", "b"), ran(1));
    expect(await c.get(req("a", "b"))).toEqual(ran(1));
    expect(await c.get(req("a", "c"))).toBeUndefined();
    expect(await c.get({ ...req("a", "b"), minCos: 0.9 })).toBeUndefined();
    expect(await c.get({ ...req("a", "b"), split: 2 })).toBeUndefined();
  });

  test("texts are not joined into a key: [ab, c] and [a, bc] are different requests", async () => {
    const c = createSimilarCache(() => 0);
    await c.set(req("ab", "c"), ran(1));
    expect(await c.get(req("a", "bc"))).toBeUndefined();
  });

  test("a private request is neither stored nor answered", async () => {
    const c = createSimilarCache(() => 0);
    await c.set({ ...req("a", "b"), private: true }, ran(1));
    expect(await c.size()).toBe(0);
    await c.set(req("a", "b"), ran(2));
    expect(await c.get({ ...req("a", "b"), private: true })).toBeUndefined();
  });

  test("only a reading that ran is stored", async () => {
    const c = createSimilarCache(() => 0);
    for (const bad of [{ error: "x" }, { available: false }, { available: true, error: "x" }, null, undefined, "x", [], 3]) await c.set(req("a", "b"), bad);
    expect(await c.size()).toBe(0);
  });

  test("the entry bound holds and drops the least recently used", async () => {
    const c = createSimilarCache(() => 0, 3);
    await c.set(req("1", "x"), ran(1)); await c.set(req("2", "x"), ran(2)); await c.set(req("3", "x"), ran(3));
    expect(await c.get(req("1", "x"))).toEqual(ran(1)); // 1 is now the newest, 2 the oldest
    await c.set(req("4", "x"), ran(4));
    expect(await c.size()).toBe(3);
    expect(await c.get(req("2", "x"))).toBeUndefined();
    expect(await c.get(req("1", "x"))).toEqual(ran(1));
    expect(await c.get(req("4", "x"))).toEqual(ran(4));
  });

  test("the default bound is 64 entries", async () => {
    const c = createSimilarCache(() => 0);
    for (let i = 0; i < 200; i++) await c.set(req("t" + i, "x"), ran(i));
    expect(await c.size()).toBe(64);
  });

  test("an entry expires at the TTL", async () => {
    let t = 1000;
    const c = createSimilarCache(() => t, 8, 500);
    await c.set(req("a", "b"), ran(1));
    t = 1499;
    expect(await c.get(req("a", "b"))).toEqual(ran(1));
    t = 1500;
    expect(await c.get(req("a", "b"))).toBeUndefined();
    expect(await c.size()).toBe(0);
  });

  test("a request with more label text than the cap is not kept", async () => {
    const c = createSimilarCache(() => 0);
    await c.set(req("x".repeat(SIMILAR_CACHE_MAX_CHARS), "y"), ran(1));
    expect(await c.size()).toBe(0);
  });
});

/** A fake chrome.storage.session: it holds structured clones, as the real one holds JSON. */
function fakeSession(): { store: SimilarStore; held: () => unknown; poke: (v: unknown) => void; fail: { load: boolean; save: boolean } } {
  let held: unknown;
  const fail = { load: false, save: false };
  return {
    fail,
    held: () => held,
    poke: v => { held = v; },
    store: {
      load: async () => { if (fail.load) throw new Error("storage gone"); return structuredClone(held); },
      save: async e => { if (fail.save) throw new Error("quota"); held = structuredClone(e); },
    },
  };
}

describe("similar cache kept in session storage", () => {
  test("survives the worker being stopped: a new cache over the same storage answers", async () => {
    const s = fakeSession();
    const first = createSimilarCache(() => 0, 8, 500, s.store);
    await first.set(req("a", "b"), ran(1));
    const restarted = createSimilarCache(() => 100, 8, 500, s.store);
    expect(await restarted.get(req("a", "b"))).toEqual(ran(1));
    expect(await restarted.get(req("a", "c"))).toBeUndefined();
  });

  test("the TTL still holds across a restart, measured from when the reply was stored", async () => {
    const s = fakeSession();
    await createSimilarCache(() => 1000, 8, 500, s.store).set(req("a", "b"), ran(1));
    expect(await createSimilarCache(() => 1499, 8, 500, s.store).get(req("a", "b"))).toEqual(ran(1));
    expect(await createSimilarCache(() => 1500, 8, 500, s.store).get(req("a", "b"))).toBeUndefined();
  });

  test("the entry bound holds in storage and a restart drops the least recently used", async () => {
    const s = fakeSession();
    const c = createSimilarCache(() => 0, 3, 500, s.store);
    for (let i = 1; i <= 5; i++) await c.set(req("t" + i, "x"), ran(i));
    expect((s.held() as unknown[]).length).toBe(3);
    const restarted = createSimilarCache(() => 0, 3, 500, s.store);
    expect(await restarted.get(req("t2", "x"))).toBeUndefined();
    expect(await restarted.get(req("t5", "x"))).toEqual(ran(5));
  });

  test("the default bound is 64 entries in storage", async () => {
    const s = fakeSession();
    const c = createSimilarCache(() => 0, undefined, undefined, s.store);
    for (let i = 0; i < 100; i++) await c.set(req("t" + i, "x"), ran(i));
    expect((s.held() as unknown[]).length).toBe(64);
  });

  test("a stored list longer than the bound is cut to it when read", async () => {
    const s = fakeSession();
    s.poke(Array.from({ length: 10 }, (_, i) => [i.toString(16).padStart(64, "0"), { reply: ran(i), at: 0 }]));
    expect(await createSimilarCache(() => 0, 4, 500, s.store).size()).toBe(4);
  });

  test("writes only 64-char SHA-256 hex keys to storage with zero raw labels or saved wordings", async () => {
    const s = fakeSession();
    const c = createSimilarCache(() => 0, 8, 500, s.store);
    await c.set(req("Unique page question wording", "Saved bank question wording"), ran(1));
    const stored = s.held() as Array<[string, unknown]>;
    expect(stored).toHaveLength(1);
    expect(stored[0]![0]).toMatch(/^[0-9a-f]{64}$/);
    const serialized = JSON.stringify(stored);
    expect(serialized).not.toContain("Unique page question wording");
    expect(serialized).not.toContain("Saved bank question wording");
    // Repeated Fill hits the cache across worker restarts with the hashed key
    const restarted = createSimilarCache(() => 100, 8, 500, s.store);
    expect(await restarted.get(req("Unique page question wording", "Saved bank question wording"))).toEqual(ran(1));
  });

  test("ignores and clears legacy plaintext JSON keys on load", async () => {
    const s = fakeSession();
    s.poke([
      [JSON.stringify([["Raw page label", "Saved wording"], 1, 0.95]), { reply: ran(1), at: 0 }],
      ["not-a-sha256-key", { reply: ran(2), at: 0 }],
      ["A".repeat(64), { reply: ran(3), at: 0 }], // uppercase hex is not a valid lowercase SHA-256 digest
    ]);
    const c = createSimilarCache(() => 0, 8, 500, s.store);
    expect(await c.size()).toBe(0);
    expect(await c.get(req("Raw page label", "Saved wording"))).toBeUndefined();
    // Legacy plaintext entries were purged from session storage on miss
    expect(s.held()).toEqual([]);
  });

  test("a private request and a reply that did not run never reach storage", async () => {
    const s = fakeSession();
    const c = createSimilarCache(() => 0, 8, 500, s.store);
    await c.set({ ...req("secret", "x"), private: true }, ran(1));
    await c.set(req("a", "b"), { error: "down" });
    await c.set(req("a", "b"), { available: false });
    await c.set(req("x".repeat(SIMILAR_CACHE_MAX_CHARS), "y"), ran(2));
    expect(s.held()).toBeUndefined();
    await c.set(req("a", "b"), ran(3));
    expect(JSON.stringify(s.held())).not.toContain("secret");
    expect(await createSimilarCache(() => 0, 8, 500, s.store).get({ ...req("a", "b"), private: true })).toBeUndefined();
  });

  test("storage that fails to load falls back to what this worker holds", async () => {
    const s = fakeSession();
    const c = createSimilarCache(() => 0, 8, 500, s.store);
    await c.set(req("a", "b"), ran(1));
    s.fail.load = true;
    expect(await c.get(req("a", "b"))).toEqual(ran(1));
    await c.set(req("c", "d"), ran(2));
    expect(await c.get(req("c", "d"))).toEqual(ran(2));
  });

  test("storage that fails to save still serves from memory, and does not throw", async () => {
    const s = fakeSession();
    s.fail.save = true;
    const c = createSimilarCache(() => 0, 8, 500, s.store);
    await c.set(req("a", "b"), ran(1));
    expect(await c.get(req("a", "b"))).toEqual(ran(1));
    expect(s.held()).toBeUndefined();
  });

  test("storage that holds junk reads as empty and is replaced by the next set", async () => {
    for (const junk of ["x", 3, { a: 1 }, [1, 2], [["k"]], [["k", null]], [["k", { reply: ran(1), at: "now" }]], [["k", { reply: { error: "x" }, at: 0 }]], [[1, { reply: ran(1), at: 0 }]]]) {
      const s = fakeSession();
      s.poke(junk);
      const c = createSimilarCache(() => 0, 8, 500, s.store);
      expect(await c.size()).toBe(0);
      await c.set(req("a", "b"), ran(1));
      expect(await c.size()).toBe(1);
    }
  });

  test("clear empties the storage too", async () => {
    const s = fakeSession();
    const c = createSimilarCache(() => 0, 8, 500, s.store);
    await c.set(req("a", "b"), ran(1));
    await c.clear();
    expect(await createSimilarCache(() => 0, 8, 500, s.store).get(req("a", "b"))).toBeUndefined();
  });

  test("two requests at once both survive (reads and saves do not interleave)", async () => {
    const s = fakeSession();
    const slow: SimilarStore = { load: async () => { await new Promise(r => setTimeout(r, 2)); return s.store.load(); }, save: async e => { await new Promise(r => setTimeout(r, 1)); await s.store.save(e); } };
    const c = createSimilarCache(() => 0, 8, 500, slow);
    await Promise.all([c.set(req("a", "1"), ran(1)), c.set(req("b", "2"), ran(2))]);
    expect(await c.size()).toBe(2);
  });
});
