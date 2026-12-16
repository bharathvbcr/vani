// Unit tests for session-backed fill leases: persistence across worker restarts,
// heartbeat renewal, stale fillId rejection, liveness probe renewal/expiry,
// serialized concurrent claims, in-memory fallback, and privacy invariants.
import { describe, expect, test } from "bun:test";
import {
  FILL_GATE_TTL_MS,
  FILL_LEASE_MAX_MS,
  type FillLeaseRecord,
  type FillLeaseStoreBacking,
  createFillLeaseStore,
} from "../src/filllease";

function memoryBacking(delayMs = 0): { backing: FillLeaseStoreBacking; data: () => Record<string, FillLeaseRecord> } {
  let stored: Record<string, FillLeaseRecord> = {};
  const wait = () => (delayMs > 0 ? new Promise(r => setTimeout(r, delayMs)) : Promise.resolve());
  return {
    backing: {
      load: async () => {
        await wait();
        return structuredClone(stored);
      },
      save: async entries => {
        await wait();
        stored = structuredClone(entries);
      },
    },
    data: () => stored,
  };
}

describe("createFillLeaseStore", () => {
  test("a lease renewed forever by a hung frame still ends at its hard bound", async () => {
    let t = 1_000;
    const { backing } = memoryBacking();
    const leases = createFillLeaseStore({ store: backing, now: () => t });
    const c1 = await leases.claim(4);
    expect(c1.ok).toBe(true);
    if (!c1.ok) return;
    await leases.arm(4, c1.fillId, [0]);
    await leases.seal(4, c1.fillId);
    // The frame heartbeats and answers stillFilling with shown: true every 30 s and never settles.
    while (t < 1_000 + FILL_LEASE_MAX_MS + 60_000) {
      t += 30_000;
      await leases.heartbeat(4, 0, c1.fillId);
      await leases.applyProbe(4, c1.fillId, { settleIds: [], renewIds: [0], unresponsiveIds: [] });
    }
    const lease = await leases.get(4);
    expect(lease === null || lease.frames["0"]! <= 1_000 + FILL_LEASE_MAX_MS).toBe(true);
    const c2 = await leases.claim(4);
    expect(c2.ok).toBe(true);
    if (c2.ok) expect(c2.fillId).not.toBe(c1.fillId);
  });

  // PR #587 review: arm is the restart-visible record of the frames a Fill is handed to. If the session store cannot save it,
  // arm fails (and dispatchFill asks no frame) instead of leaving the frames only in this worker's memory.
  test("arm fails closed when the session store cannot save the armed frames", async () => {
    const { backing } = memoryBacking();
    let failSave = false;
    const flaky: FillLeaseStoreBacking = { load: backing.load, save: async e => { if (failSave) throw new Error("quota"); await backing.save(e); } };
    const leases = createFillLeaseStore({ store: flaky, now: () => 1_000 });
    const c = await leases.claim(5);
    expect(c.ok).toBe(true);
    if (!c.ok) return;
    failSave = true;
    await expect(leases.arm(5, c.fillId, [0, 2])).rejects.toThrow();
    failSave = false;
    await leases.arm(5, c.fillId, [0, 2]);
    expect(Object.keys((await leases.get(5))?.frames ?? {}).sort()).toEqual(["0", "2"]);
  });

  test("falls back cleanly to in-memory storage when no session store is provided", async () => {
    const t = 1_000;
    const leases = createFillLeaseStore({ now: () => t });
    const c1 = await leases.claim(7);
    expect(c1.ok).toBe(true);
    if (!c1.ok) return;
    await leases.arm(7, c1.fillId, [0, 2]);
    await leases.seal(7, c1.fillId);

    const c2 = await leases.claim(7);
    expect(c2.ok).toBe(false);

    expect(await leases.settle(7, 0, c1.fillId)).toBe(true);
    expect(await leases.get(7)).not.toBeNull();
    expect(await leases.settle(7, 2, c1.fillId)).toBe(true);
    expect(await leases.get(7)).toBeNull();

    const c3 = await leases.claim(7);
    expect(c3.ok).toBe(true);
  });

  test("heartbeat extends lease past 120 s TTL and rejects mismatched fillId or unknown frame", async () => {
    let t = 10_000;
    const { backing } = memoryBacking();
    const leases = createFillLeaseStore({ store: backing, now: () => t });

    const c1 = await leases.claim(3);
    expect(c1.ok).toBe(true);
    if (!c1.ok) return;
    await leases.arm(3, c1.fillId, [0, 5]);
    await leases.seal(3, c1.fillId);

    // Advance 90 s and renew frame 5 with matching fillId.
    t += 90_000;
    expect(await leases.heartbeat(3, 5, "wrong-fill-id")).toBe(false);
    expect(await leases.heartbeat(3, 99, c1.fillId)).toBe(false);
    expect(await leases.heartbeat(3, 5, c1.fillId)).toBe(true);

    // Advance another 60 s (total 150 s > 120 s TTL): frame 0 is past expiry, frame 5 is still within its renewed window.
    t += 60_000;
    await leases.applyProbe(3, c1.fillId, { settleIds: [], renewIds: [], unresponsiveIds: [0, 5] });
    const after = await leases.get(3);
    expect(after).not.toBeNull();
    expect(Object.keys(after!.frames)).toEqual(["5"]);
    expect(after!.frames["5"]).toBe(10_000 + 90_000 + FILL_GATE_TTL_MS);
  });

  test("stale fillSettled with old fillId cannot clear a newer fill lease on the same tab", async () => {
    const t = 5_000;
    const { backing } = memoryBacking();
    const leases = createFillLeaseStore({ store: backing, now: () => t });

    const c1 = await leases.claim(11);
    expect(c1.ok).toBe(true);
    if (!c1.ok) return;
    await leases.arm(11, c1.fillId, [0]);
    await leases.seal(11, c1.fillId);

    // Simulate reload/clear and a fresh fill on the same tab.
    await leases.clear(11);
    const c2 = await leases.claim(11);
    expect(c2.ok).toBe(true);
    if (!c2.ok) return;
    expect(c2.fillId).not.toBe(c1.fillId);
    await leases.arm(11, c2.fillId, [0]);
    await leases.seal(11, c2.fillId);

    // Delayed fillSettled from c1 must be ignored.
    expect(await leases.settle(11, 0, c1.fillId)).toBe(false);
    expect((await leases.get(11))?.fillId).toBe(c2.fillId);

    // Matching fillSettled from c2 clears the lease.
    expect(await leases.settle(11, 0, c2.fillId)).toBe(true);
    expect(await leases.get(11)).toBeNull();
  });

  test("survives simulated MV3 service worker restart via shared session storage", async () => {
    let t = 20_000;
    const { backing, data } = memoryBacking();
    const worker1 = createFillLeaseStore({ store: backing, now: () => t });

    const c1 = await worker1.claim(42);
    expect(c1.ok).toBe(true);
    if (!c1.ok) return;
    await worker1.arm(42, c1.fillId, [0, 5]);
    await worker1.seal(42, c1.fillId);

    // Verify privacy: only tabId key, fillId, sealed, timestamps, and frameId->expiry are persisted.
    const raw = data()["42"]!;
    expect(Object.keys(raw).sort()).toEqual(["createdAt", "fillId", "frames", "sealed", "updatedAt"]);
    expect(Object.keys(raw.frames).sort()).toEqual(["0", "5"]);

    // Worker 2 starts fresh with empty in-memory maps but the same chrome.storage.session backing.
    const worker2 = createFillLeaseStore({ store: backing, now: () => t });
    const c2 = await worker2.claim(42);
    expect(c2.ok).toBe(false);
    if (c2.ok) return;
    expect(c2.inProcessActive).toBe(false);
    expect(c2.lease.fillId).toBe(c1.fillId);

    // Heartbeat from frame 5 reaches worker 2 and renews the lease.
    t += 30_000;
    expect(await worker2.heartbeat(42, 5, c1.fillId)).toBe(true);

    // Probe with shown: true renews frame 0 past TTL; unresponsive past TTL settles it.
    t += FILL_GATE_TTL_MS;
    await worker2.applyProbe(42, c1.fillId, { settleIds: [], renewIds: [0], unresponsiveIds: [5] });
    const afterRenew = await worker2.get(42);
    expect(afterRenew).not.toBeNull();
    expect(Object.keys(afterRenew!.frames)).toEqual(["0"]);
  });

  test("serializes concurrent claims during async session storage reads without double-claiming", async () => {
    const { backing } = memoryBacking(10);
    const leases = createFillLeaseStore({ store: backing });

    const [a, b, c] = await Promise.all([leases.claim(9), leases.claim(9), leases.claim(9)]);
    const winners = [a, b, c].filter(r => r.ok);
    const losers = [a, b, c].filter(r => !r.ok);
    expect(winners.length).toBe(1);
    expect(losers.length).toBe(2);
    for (const l of losers) {
      if (!l.ok) expect(l.inProcessActive).toBe(true);
    }
  });
});
