import { describe, expect, test } from "bun:test";
import { SEARCH_MEMO_ENTRIES, type SearchMemoStore, createSearchMemo, searchKey } from "../src/searchmemo";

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

  test("junk in the store reads as empty, and non-string keys are ignored", async () => {
    for (const junk of ["x", 3, { a: 1 }, null, [1, null, {}]]) {
      const s = session();
      s.poke(junk);
      const m = createSearchMemo(s.store);
      expect(await m.has("a.example", f("loc"))).toBe(false);
      await m.add("a.example", f("loc"));
      expect(await m.has("a.example", f("loc"))).toBe(true);
    }
  });
});
