import { describe, expect, it } from "bun:test";
import { createStore, type LocalArea, type SessionArea } from "../src/store";
import { emptyBank } from "../src/types";

function makeArea(): LocalArea & { data: Record<string, unknown> } {
  const data: Record<string, unknown> = {};
  return {
    data,
    async get(key: string) {
      return key in data ? { [key]: data[key] } : {};
    },
    async set(items: Record<string, unknown>) {
      Object.assign(data, items);
    },
    async remove(key: string) {
      delete data[key];
    },
  };
}

describe("store lifecycle cleanup", () => {
  it("clearLocal removes vaniBank, vaniBankMerged, and vaniBankHome from local and session storage", async () => {
    const local = makeArea();
    const session: SessionArea & { data: Record<string, unknown> } = makeArea();
    local.data.vaniBank = emptyBank();
    local.data.vaniBankMerged = "abc123";
    local.data.vaniBankHome = "mac-app";
    local.data.unrelatedKey = "keep";
    session.data.vaniBank = emptyBank();
    session.data.vaniBankMerged = "abc123";
    session.data.vaniBankHome = "mac-app";

    const store = createStore({
      local,
      session,
      transport: async () => { throw new Error("offline"); },
    });

    await store.clearLocal();

    expect(local.data.vaniBank).toBeUndefined();
    expect(local.data.vaniBankMerged).toBeUndefined();
    expect(local.data.vaniBankHome).toBeUndefined();
    expect(local.data.unrelatedKey).toBe("keep");
    expect(session.data.vaniBank).toBeUndefined();
    expect(session.data.vaniBankMerged).toBeUndefined();
    expect(session.data.vaniBankHome).toBeUndefined();
    expect(await store.storageMode()).toBe("browser");
  });

  it("resetHome clears vaniBankHome from local and session storage while preserving browser bank", async () => {
    const local = makeArea();
    const session: SessionArea & { data: Record<string, unknown> } = makeArea();
    local.data.vaniBank = emptyBank();
    local.data.vaniBankHome = "mac-app";
    session.data.vaniBankHome = "mac-app";

    const store = createStore({
      local,
      session,
      transport: async () => { throw new Error("offline"); },
    });

    await store.resetHome();

    expect(local.data.vaniBankHome).toBeUndefined();
    expect(session.data.vaniBankHome).toBeUndefined();
    expect(local.data.vaniBank).toBeDefined();
    expect(await store.storageMode()).toBe("browser");
  });

  // After a migration the merged-bank digest also says "the Mac app's"; an explicit Reset Link must outrank it, or the
  // popup reports the link reset while every offline read still fails. The digest stays for migration dedupe.
  it("resetHome makes an offline install browser-only even with a migration digest left behind", async () => {
    const local = makeArea();
    const session: SessionArea & { data: Record<string, unknown> } = makeArea();
    local.data.vaniBank = emptyBank();
    local.data.vaniBankMerged = "digest-of-the-merged-bank";
    local.data.vaniBankHome = "mac-app";
    const store = createStore({ local, session, transport: async () => { throw new Error("offline"); } });
    await expect(store.storageMode()).rejects.toMatchObject({ name: "BankUnreachableError" });

    await store.resetHome();
    expect(local.data.vaniBankMerged).toBe("digest-of-the-merged-bank");
    expect(await store.storageMode()).toBe("browser");
    await store.loadBank();

    // A worker restarted after the reset reads the same.
    const restarted = createStore({ local, session, transport: async () => { throw new Error("offline"); } });
    expect(await restarted.storageMode()).toBe("browser");
  });

  it("a Mac app that answers after a reset takes the bank back, so a later outage is reported again", async () => {
    const local = makeArea();
    const session: SessionArea & { data: Record<string, unknown> } = makeArea();
    local.data.vaniBankMerged = "digest";
    local.data.vaniBankHome = "mac-app";
    let up = false;
    const transport = async (msg: object) => {
      if (!up) throw new Error("offline");
      const m = msg as Record<string, unknown>;
      if (m.op === "ping") return { ok: true, protocol: 1, rev: 0 };
      if (m.op === "get") return { rev: 0, bank: emptyBank() };
      return { ok: true };
    };
    let clock = 0;
    const store = createStore({ local, session, transport, now: () => clock });
    await store.resetHome();
    expect(await store.storageMode()).toBe("browser");
    up = true;
    clock += 60_000;
    expect(await store.storageMode()).toBe("mac-app");
    up = false;
    clock += 60_000;
    const later = createStore({ local, session, transport, now: () => clock });
    await expect(later.storageMode()).rejects.toMatchObject({ name: "BankUnreachableError" });
  });

  // A marker left in the session area still sends the next offline read to the Mac app (BankUnreachableError), so a
  // cleanup that could not remove it must say so, and a retry must be able to finish it.
  it("clearLocal and resetHome reject when the session area cannot remove a key, and a retry finishes the cleanup", async () => {
    for (const op of ["clearLocal", "resetHome"] as const) {
      const local = makeArea();
      const base = makeArea();
      let failRemove = true;
      const session: SessionArea & { data: Record<string, unknown> } = {
        ...base,
        async remove(key: string) {
          if (failRemove) throw new Error("session remove failed");
          await base.remove(key);
        },
      };
      local.data.vaniBankHome = "mac-app";
      session.data.vaniBankHome = "mac-app";
      const store = createStore({ local, session, transport: async () => { throw new Error("offline"); } });

      await expect(store[op]()).rejects.toThrow(/session remove failed.*try again/);
      expect(session.data.vaniBankHome).toBe("mac-app");
      expect(local.data.vaniBankHome).toBeUndefined(); // the other area was still cleared
      await expect(store.storageMode()).rejects.toMatchObject({ name: "BankUnreachableError" });

      failRemove = false;
      await store[op]();
      expect(session.data.vaniBankHome).toBeUndefined();
      expect(await store.storageMode()).toBe("browser");
    }
  });

  it("a session area without remove has the marker overwritten with null rather than left in place", async () => {
    for (const op of ["clearLocal", "resetHome"] as const) {
      const local = makeArea();
      const full = makeArea();
      const session: SessionArea = { get: full.get, set: full.set };
      full.data.vaniBankHome = "mac-app";
      const store = createStore({ local, session, transport: async () => { throw new Error("offline"); } });
      await store[op]();
      expect(full.data.vaniBankHome).toBeNull();
      expect(await store.storageMode()).toBe("browser");
    }
  });

  it("a local area that cannot remove a key rejects after the session area was still cleared", async () => {
    const local = makeArea();
    local.remove = async () => { throw new Error("local remove failed"); };
    const session: SessionArea & { data: Record<string, unknown> } = makeArea();
    session.data.vaniBankHome = "mac-app";
    const store = createStore({ local, session, transport: async () => { throw new Error("offline"); } });
    await expect(store.clearLocal()).rejects.toThrow(/local remove failed/);
    expect(session.data.vaniBankHome).toBeUndefined();
  });
});
