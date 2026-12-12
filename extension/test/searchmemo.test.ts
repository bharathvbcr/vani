import { describe, expect, test } from "bun:test";
import { SEARCH_MEMO_ENTRIES, SEARCH_MEMO_TTL_MS, type SearchMemoStore, createSearchMemo, searchKey } from "../src/searchmemo";

const f = (name: string, automationId = "") => ({ name, automationId });

function session(): { store: SearchMemoStore; held: () => unknown; poke: (v: unknown) => void; fail: { load: boolean; save: boolean } } {
  let held: unknown;
  const fail = { load: false, save: false };
  return {
    fail, held: () => held, poke: v => { held = v; },
    store: {
      load: async () => { if (fail.load) throw new Error("gone"); return structuredClone(held); },
      save: async k => { if (fail.save) throw new Error("quota"); held = structuredClone(k); },
    },
  };
}

describe("search box memo", () => {
  test("remembers per host and field, preferring the automation id", async () => {
    const m = createSearchMemo();
    await m.add("a.example", f("loc"));
    expect(await m.has("a.example", f("loc"))).toBe(true);
    expect(await m.has("b.example", f("loc"))).toBe(false);
    expect(await m.has("a.example", f("other"))).toBe(false);
    expect(searchKey("a.example", f("x", "auto"))).toBe(searchKey("a.example", f("y", "auto")));
  });

  test("a field without a name or id, or a call without a host, is neither stored nor found", async () => {
    const m = createSearchMemo();
    await m.add("a.example", f(""));
    await m.add("", f("loc"));
    expect(await m.has("a.example", f(""))).toBe(false);
    expect(await m.has("", f("loc"))).toBe(false);
  });

  test("the set is bounded at 500 and drops the oldest", async () => {
    const m = createSearchMemo();
    for (let i = 0; i < SEARCH_MEMO_ENTRIES + 20; i++) await m.add("a.example", f("f" + i));
    expect(await m.has("a.example", f("f0"))).toBe(false);
    expect(await m.has("a.example", f("f19"))).toBe(false);
    expect(await m.has("a.example", f("f20"))).toBe(true);
    expect(await m.has("a.example", f("f" + (SEARCH_MEMO_ENTRIES + 19)))).toBe(true);
  });

  test("an over-long page-controlled name is cut, so the stored key stays small", async () => {
    const s = session();
    await createSearchMemo(s.store).add("a.example", f("n".repeat(100_000)));
    expect(JSON.stringify(s.held()).length).toBeLessThan(1000);
  });

  test("survives a restart through the session store", async () => {
    const s = session();
    await createSearchMemo(s.store).add("a.example", f("loc"));
    expect(await createSearchMemo(s.store).has("a.example", f("loc"))).toBe(true);
  });

  test("a store that fails to save falls back to memory, and one that fails to load too", async () => {
    const s = session();
    const m = createSearchMemo(s.store);
    s.fail.save = true;
    await m.add("a.example", f("loc"));
    expect(await m.has("a.example", f("loc"))).toBe(true);
    s.fail.save = false;
    s.fail.load = true;
    expect(await m.has("a.example", f("loc"))).toBe(true);
  });

  test("junk in the store reads as empty, and malformed entries are ignored", async () => {
    for (const junk of ["x", 3, { a: 1 }, null, [1, null, {}], ["k"], [["k"]], [[1, 5]], [["k", "5"]], [["k", NaN]], [["k", 1, 2]]]) {
      const s = session();
      s.poke(junk);
      const m = createSearchMemo(s.store);
      expect(await m.has("a.example", f("loc"))).toBe(false);
      await m.add("a.example", f("loc"));
      expect(await m.has("a.example", f("loc"))).toBe(true);
    }
  });

  test("an entry expires after 14 days, measured from when it was found", async () => {
    expect(SEARCH_MEMO_TTL_MS).toBe(14 * 24 * 3_600_000);
    let t = 1_000_000;
    const s = session();
    const m = createSearchMemo(s.store, 500, SEARCH_MEMO_TTL_MS, () => t);
    await m.add("a.example", f("loc"));
    t += SEARCH_MEMO_TTL_MS - 1;
    expect(await createSearchMemo(s.store, 500, SEARCH_MEMO_TTL_MS, () => t).has("a.example", f("loc"))).toBe(true);
    t += 1;
    expect(await createSearchMemo(s.store, 500, SEARCH_MEMO_TTL_MS, () => t).has("a.example", f("loc"))).toBe(false);
  });

  test("a write prunes expired entries from the store, and re-finding an entry renews it", async () => {
    let t = 0;
    const s = session();
    const m = createSearchMemo(s.store, 500, 1000, () => t);
    await m.add("a.example", f("old"));
    await m.add("a.example", f("renewed"));
    t = 900;
    await m.add("a.example", f("renewed"));
    t = 1500;
    await m.add("a.example", f("new"));
    expect((s.held() as Array<[string, number]>).map(e => JSON.parse(e[0])[1])).toEqual(["renewed", "new"]);
  });

  test("expired entries are not served from memory when the store throws", async () => {
    let t = 0;
    const s = session();
    const m = createSearchMemo(s.store, 500, 1000, () => t);
    s.fail.save = true;
    await m.add("a.example", f("loc"));
    t = 1000;
    expect(await m.has("a.example", f("loc"))).toBe(false);
  });

  test("remove evicts an existing entry from memory and store without affecting others", async () => {
    const s = session();
    const m = createSearchMemo(s.store);
    await m.add("a.example", f("state"));
    await m.add("a.example", f("city"));
    expect(await m.has("a.example", f("state"))).toBe(true);
    await m.remove("a.example", f("state"));
    expect(await m.has("a.example", f("state"))).toBe(false);
    expect(await m.has("a.example", f("city"))).toBe(true);
    // Persisted across restart
    const reloaded = createSearchMemo(s.store);
    expect(await reloaded.has("a.example", f("state"))).toBe(false);
    expect(await reloaded.has("a.example", f("city"))).toBe(true);
  });

  test("remove is a no-op for missing or unkeyable fields and handles store save failures", async () => {
    const s = session();
    let saves = 0;
    const countingStore: SearchMemoStore = {
      load: () => s.store.load(),
      save: async entries => { saves++; return s.store.save(entries); },
    };
    const m = createSearchMemo(countingStore);
    await m.add("a.example", f("state"));
    const before = saves;
    await m.remove("a.example", f("missing"));
    await m.remove("a.example", f(""));
    await m.remove("", f("state"));
    expect(saves).toBe(before);

    // If save fails during remove, memory still reflects the removal
    s.fail.save = true;
    await m.remove("a.example", f("state"));
    expect(await m.has("a.example", f("state"))).toBe(false);
  });
});
