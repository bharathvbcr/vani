import { describe, expect, test } from "bun:test";
import { type SessionMapBacking, createSessionMapStore } from "../src/sessionstore";

interface Item {
  value: string;
  expires: number;
}

describe("createSessionMapStore", () => {
  test("serves in-memory cache after save failure even when a later load succeeds with stale data", async () => {
    let clock = 1_000;
    let persisted: Record<string, Item> = {};
    let failSave = false;
    let loadCalls = 0;

    const backing: SessionMapBacking<Item> = {
      load: async () => {
        loadCalls++;
        return structuredClone(persisted);
      },
      save: async v => {
        if (failSave) throw new Error("quota exceeded");
        persisted = structuredClone(v);
      },
    };

    const store = createSessionMapStore<Item>({
      store: backing,
      maxEntries: 8,
      sanitize: raw => {
        const e = raw as Partial<Item> | null;
        return e && typeof e.value === "string" && typeof e.expires === "number" && e.expires > clock
          ? { value: e.value, expires: e.expires }
          : null;
      },
      sortKey: e => e.expires,
    });

    // Initial write succeeds and persists to backing store.
    await store.withLock(async ({ read, write }) => {
      const m = await read();
      m["7"] = { value: "first", expires: 10_000 };
      await write(m);
    });
    expect(persisted["7"]?.value).toBe("first");

    // Simulate save failure on deletion: persisted still has "7", but worker cache deleted it.
    failSave = true;
    await store.withLock(async ({ read, write }) => {
      const m = await read();
      delete m["7"];
      await write(m);
    });
    expect(persisted["7"]?.value).toBe("first");

    // Subsequent read must serve cache without calling backing.load(), so "7" is never resurrected.
    const loadsBefore = loadCalls;
    expect(await store.get("7")).toBeNull();
    expect(loadCalls).toBe(loadsBefore);

    // When a later save succeeds, unsaved resets to false and backing store catches up.
    failSave = false;
    await store.withLock(async ({ read, write }) => {
      const m = await read();
      m["8"] = { value: "second", expires: 12_000 };
      await write(m);
    });
    expect(persisted["7"]).toBeUndefined();
    expect(persisted["8"]?.value).toBe("second");

    // Reads now consult backing.load() again.
    const loadsAfterSave = loadCalls;
    expect((await store.get("8"))?.value).toBe("second");
    expect(loadCalls).toBe(loadsAfterSave + 1);

    // Expiry still filters entries even while unsaved is true.
    failSave = true;
    await store.withLock(async ({ read, write }) => {
      const m = await read();
      m["9"] = { value: "ephemeral", expires: 15_000 };
      await write(m);
    });
    clock = 15_000;
    expect(await store.get("9")).toBeNull();
  });

  test("bounds entries to maxEntries keeping highest sortKey and serializes concurrent writes", async () => {
    let persisted: Record<string, Item> = {};
    const backing: SessionMapBacking<Item> = {
      load: async () => {
        await new Promise(r => setTimeout(r, 1));
        return structuredClone(persisted);
      },
      save: async v => {
        persisted = structuredClone(v);
      },
    };
    const store = createSessionMapStore<Item>({
      store: backing,
      maxEntries: 3,
      sanitize: raw => {
        const e = raw as Partial<Item> | null;
        return e && typeof e.value === "string" && typeof e.expires === "number" ? { value: e.value, expires: e.expires } : null;
      },
      sortKey: e => e.expires,
    });

    await Promise.all([1, 2, 3, 4, 5].map(n =>
      store.withLock(async ({ read, write }) => {
        const m = await read();
        m[String(n)] = { value: `v${n}`, expires: n * 100 };
        await write(m);
      }),
    ));

    expect(await store.get("1")).toBeNull();
    expect(await store.get("2")).toBeNull();
    expect((await store.get("3"))?.value).toBe("v3");
    expect((await store.get("4"))?.value).toBe("v4");
    expect((await store.get("5"))?.value).toBe("v5");

    await store.clear();
    expect(await store.get("5")).toBeNull();
  });

  test("rank keeps every higher-ranked entry before sortKey order when trimming", async () => {
    const store = createSessionMapStore<Item>({
      maxEntries: 3,
      sanitize: raw => raw as Item,
      sortKey: e => e.expires,
      rank: e => (e.value.startsWith("keep") ? 1 : 0),
    });
    await store.withLock(async ({ read, write }) => {
      const m = await read();
      m.a = { value: "keep-old", expires: 1 };
      m.b = { value: "x", expires: 50 };
      m.c = { value: "x", expires: 60 };
      m.d = { value: "x", expires: 70 };
      await write(m);
    });
    expect((await store.get("a"))?.value).toBe("keep-old");
    expect(await store.get("b")).toBeNull();
    expect((await store.get("c"))?.expires).toBe(60);
    expect((await store.get("d"))?.expires).toBe(70);
  });
});
