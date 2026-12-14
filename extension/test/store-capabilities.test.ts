import { describe, expect, test } from "bun:test";
import { createStore, type LocalArea, type Transport } from "../src/store";

function memLocal(): LocalArea {
  const m = new Map<string, unknown>();
  return {
    async get(key) { return m.has(key) ? { [key]: m.get(key) } : {}; },
    async set(items) { for (const [k, v] of Object.entries(items)) m.set(k, v); },
    async remove(key) { m.delete(key); },
  };
}

describe("store ping appVersion and capabilities negotiation", () => {
  test("captures appVersion and capabilities from version N host", async () => {
    const transport: Transport = async (msg) => {
      const op = (msg as { op?: string }).op;
      if (op === "ping") {
        return { ok: true, protocol: 1, rev: 3, appVersion: "1.4.0", capabilities: ["chunkedGet", "patch", "keychainBroker"] };
      }
      return { rev: 3, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } };
    };
    const store = createStore({ transport, local: memLocal(), session: null });
    expect(await store.storageMode()).toBe("mac-app");
    expect(store.hostInfo()?.appVersion).toBe("1.4.0");
    expect(store.hostInfo()?.protocol).toBe(1);
    expect(store.hasCapability("chunkedGet")).toBe(true);
    expect(store.hasCapability("keychainBroker")).toBe(true);
    expect(store.hasCapability("nonexistent")).toBe(false);
  });

  test("degrades gracefully when N-1 host omits appVersion and capabilities", async () => {
    const transport: Transport = async (msg) => {
      const op = (msg as { op?: string }).op;
      if (op === "ping") return { ok: true, protocol: 1, rev: 0 };
      return { rev: 0, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } };
    };
    const store = createStore({ transport, local: memLocal(), session: null });
    expect(await store.storageMode()).toBe("mac-app");
    expect(store.hostInfo()?.appVersion).toBeNull();
    expect(store.hasCapability("chunkedGet")).toBe(false);
  });

  test("accepts forward-compatible protocol >= 1 and rejects protocol 0", async () => {
    const newerTransport: Transport = async () => ({ ok: true, protocol: 2, rev: 1, appVersion: "2.0.0", capabilities: ["patch"] });
    const newer = createStore({ transport: newerTransport, local: memLocal(), session: null });
    expect(await newer.storageMode()).toBe("mac-app");
    expect(newer.hostInfo()?.protocol).toBe(2);

    const badTransport: Transport = async () => ({ ok: true, protocol: 0, rev: 1 });
    const bad = createStore({ transport: badTransport, local: memLocal(), session: null });
    await expect(bad.storageMode()).rejects.toThrow("unsupported Mac app protocol 0");
  });

  test("clears negotiated hostInfo and capabilities when a later ping fails", async () => {
    let clock = 1000;
    let reachable = true;
    const transport: Transport = async (msg) => {
      if (!reachable) throw new Error("host disconnected");
      const op = (msg as { op?: string }).op;
      if (op === "ping") {
        return { ok: true, protocol: 1, rev: 1, appVersion: "1.4.0", capabilities: ["chunkedGet"] };
      }
      return { rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } };
    };
    const store = createStore({ transport, local: memLocal(), session: null, now: () => clock, modeTtlMs: 100 });
    expect(await store.storageMode()).toBe("mac-app");
    expect(store.hostInfo()?.appVersion).toBe("1.4.0");
    expect(store.hasCapability("chunkedGet")).toBe(true);

    // Expire ping TTL and simulate host disconnect.
    clock += 200;
    reachable = false;
    await expect(store.storageMode()).rejects.toThrow("did not answer");
    expect(store.hostInfo()).toBeNull();
    expect(store.hasCapability("chunkedGet")).toBe(false);
  });
});
