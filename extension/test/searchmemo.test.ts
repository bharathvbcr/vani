import { describe, expect, test } from "bun:test";
import { SEARCH_MEMO_ENTRIES, SEARCH_MEMO_STRIKES, SEARCH_MEMO_TTL_MS, type SearchMemoEntry, type SearchMemoStore, createSearchMemo, searchKey } from "../src/searchmemo";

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

/** Record enough strikes to promote a field to confirmed blocked status. */
async function confirm(m: ReturnType<typeof createSearchMemo>, host: string, field: { name: string; automationId: string }): Promise<void> {
  for (let i = 0; i < SEARCH_MEMO_STRIKES; i++) await m.add(host, field);
}

describe("search box memo", () => {
  test("promotes a field over two strikes, preferring the automation id", async () => {
    expect(SEARCH_MEMO_STRIKES).toBe(2);
    const m = createSearchMemo();
    await m.add("a.example", f("loc"));
    expect(await m.has("a.example", f("loc"))).toBe(false); // provisional strike 1
    await m.add("a.example", f("loc"));
    expect(await m.has("a.example", f("loc"))).toBe(true); // confirmed strike 2
    expect(await m.has("b.example", f("loc"))).toBe(false);
    expect(await m.has("a.example", f("other"))).toBe(false);
    expect(searchKey("a.example", f("x", "auto"))).toBe(searchKey("a.example", f("y", "auto")));
  });

  test("clear removes both provisional and confirmed entries", async () => {
    const s = session();
    const m = createSearchMemo(s.store);
    await m.add("a.example", f("prov"));
    await m.clear("a.example", f("prov"));
    await m.add("a.example", f("prov"));
    expect(await m.has("a.example", f("prov"))).toBe(false); // reset back to strike 1

    await confirm(m, "a.example", f("conf"));
    expect(await m.has("a.example", f("conf"))).toBe(true);
    await m.clear("a.example", f("conf"));
    expect(await m.has("a.example", f("conf"))).toBe(false);
  });

  test("a field without a name or id, or a call without a host, is neither stored nor found", async () => {
    const m = createSearchMemo();
    await confirm(m, "a.example", f(""));
    await confirm(m, "", f("loc"));
    expect(await m.has("a.example", f(""))).toBe(false);
    expect(await m.has("", f("loc"))).toBe(false);
  });

  test("the set is bounded at 500 and drops the oldest", async () => {
    const m = createSearchMemo();
    for (let i = 0; i < SEARCH_MEMO_ENTRIES + 20; i++) await confirm(m, "a.example", f("f" + i));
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

  test("survives a restart through the session store, preserving strike counts", async () => {
    const s = session();
    await createSearchMemo(s.store).add("a.example", f("loc"));
    expect(await createSearchMemo(s.store).has("a.example", f("loc"))).toBe(false);
    await createSearchMemo(s.store).add("a.example", f("loc"));
    expect(await createSearchMemo(s.store).has("a.example", f("loc"))).toBe(true);
  });

  test("legacy 2-tuple entries load cleanly alongside new 3-tuple entries", async () => {
    const s = session();
    const t = 1_000_000;
    const legacyKey = searchKey("a.example", f("legacy"))!;
    const provKey = searchKey("a.example", f("prov"))!;
    const confKey = searchKey("a.example", f("conf"))!;
    s.poke([[legacyKey, t], [provKey, t, 1], [confKey, t, 2]]);
    const m = createSearchMemo(s.store, 500, SEARCH_MEMO_TTL_MS, () => t + 10);
    expect(await m.has("a.example", f("legacy"))).toBe(true);
    expect(await m.has("a.example", f("prov"))).toBe(false);
    expect(await m.has("a.example", f("conf"))).toBe(true);
    await m.add("a.example", f("prov"));
    expect(await m.has("a.example", f("prov"))).toBe(true);
  });

  test("a store that fails to save falls back to memory, and one that fails to load too", async () => {
    const s = session();
    const m = createSearchMemo(s.store);
    s.fail.save = true;
    await confirm(m, "a.example", f("loc"));
    expect(await m.has("a.example", f("loc"))).toBe(true);
    s.fail.save = false;
    s.fail.load = true;
    expect(await m.has("a.example", f("loc"))).toBe(true);
  });

  test("junk in the store reads as empty, and malformed entries are ignored", async () => {
    for (const junk of [
      "x", 3, { a: 1 }, null, [1, null, {}], ["k"], [["k"]], [[1, 5]], [["k", "5"]], [["k", NaN]],
      [["k", 1, 0]], [["k", 1, -1]], [["k", 1, 1.5]], [["k", 1, "2"]], [["k", 1, NaN]], [["k", 1, 2, 3]],
    ]) {
      const s = session();
      s.poke(junk);
      const m = createSearchMemo(s.store);
      expect(await m.has("a.example", f("loc"))).toBe(false);
      await confirm(m, "a.example", f("loc"));
      expect(await m.has("a.example", f("loc"))).toBe(true);
    }
  });

  test("an entry expires after 14 days, measured from when it was found", async () => {
    expect(SEARCH_MEMO_TTL_MS).toBe(14 * 24 * 3_600_000);
    let t = 1_000_000;
    const s = session();
    const m = createSearchMemo(s.store, 500, SEARCH_MEMO_TTL_MS, () => t);
    await confirm(m, "a.example", f("loc"));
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
    expect((s.held() as SearchMemoEntry[]).map(e => JSON.parse(e[0])[1])).toEqual(["renewed", "new"]);
  });

  test("expired entries are not served from memory when the store throws", async () => {
    let t = 0;
    const s = session();
    const m = createSearchMemo(s.store, 500, 1000, () => t);
    s.fail.save = true;
    await confirm(m, "a.example", f("loc"));
    t = 1000;
    expect(await m.has("a.example", f("loc"))).toBe(false);
  });
});
