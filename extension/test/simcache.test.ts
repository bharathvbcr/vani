import { describe, expect, test } from "bun:test";
import { SIMILAR_CACHE_MAX_CHARS, createSimilarCache } from "../src/simcache";

const ran = (n: number) => ({ available: true, split: 1, private: false, pairs: [], n });
const req = (...texts: string[]) => ({ texts, split: 1, minCos: 0.95, private: false });

describe("similar cache", () => {
  test("keeps the first reply and answers an identical request with it", () => {
    const c = createSimilarCache(() => 0);
    c.set(req("a", "b"), ran(1));
    expect(c.get(req("a", "b"))).toEqual(ran(1));
    expect(c.get(req("a", "c"))).toBeUndefined();
    expect(c.get({ ...req("a", "b"), minCos: 0.9 })).toBeUndefined();
    expect(c.get({ ...req("a", "b"), split: 2 })).toBeUndefined();
  });

  test("texts are not joined into a key: [ab, c] and [a, bc] are different requests", () => {
    const c = createSimilarCache(() => 0);
    c.set(req("ab", "c"), ran(1));
    expect(c.get(req("a", "bc"))).toBeUndefined();
  });

  test("a private request is neither stored nor answered", () => {
    const c = createSimilarCache(() => 0);
    c.set({ ...req("a", "b"), private: true }, ran(1));
    expect(c.size).toBe(0);
    c.set(req("a", "b"), ran(2));
    expect(c.get({ ...req("a", "b"), private: true })).toBeUndefined();
  });

  test("only a reading that ran is stored", () => {
    const c = createSimilarCache(() => 0);
    for (const bad of [{ error: "x" }, { available: false }, { available: true, error: "x" }, null, undefined, "x", [], 3]) c.set(req("a", "b"), bad);
    expect(c.size).toBe(0);
  });

  test("the entry bound holds and drops the least recently used", () => {
    const c = createSimilarCache(() => 0, 3);
    c.set(req("1", "x"), ran(1)); c.set(req("2", "x"), ran(2)); c.set(req("3", "x"), ran(3));
    expect(c.get(req("1", "x"))).toEqual(ran(1)); // 1 is now the newest, 2 the oldest
    c.set(req("4", "x"), ran(4));
    expect(c.size).toBe(3);
    expect(c.get(req("2", "x"))).toBeUndefined();
    expect(c.get(req("1", "x"))).toEqual(ran(1));
    expect(c.get(req("4", "x"))).toEqual(ran(4));
  });

  test("the default bound is 64 entries", () => {
    const c = createSimilarCache(() => 0);
    for (let i = 0; i < 200; i++) c.set(req("t" + i, "x"), ran(i));
    expect(c.size).toBe(64);
  });

  test("an entry expires at the TTL", () => {
    let t = 1000;
    const c = createSimilarCache(() => t, 8, 500);
    c.set(req("a", "b"), ran(1));
    t = 1499;
    expect(c.get(req("a", "b"))).toEqual(ran(1));
    t = 1500;
    expect(c.get(req("a", "b"))).toBeUndefined();
    expect(c.size).toBe(0);
  });

  test("a request with more label text than the cap is not kept", () => {
    const c = createSimilarCache(() => 0);
    c.set(req("x".repeat(SIMILAR_CACHE_MAX_CHARS), "y"), ran(1));
    expect(c.size).toBe(0);
  });
});
