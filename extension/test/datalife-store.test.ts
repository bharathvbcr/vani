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
});
