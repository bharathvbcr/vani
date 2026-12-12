import { describe, expect, test } from "bun:test";
import { join } from "node:path";

async function run(): Promise<Record<string, unknown>> {
  const p = Bun.spawn([process.execPath, "run", join(import.meta.dir, "tracker-roots-run.ts")], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [text, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
  expect(await p.exited, err).toBe(0);
  return JSON.parse(text.trim().split("\n").pop() ?? "{}") as Record<string, unknown>;
}

describe("tracker unified RootHandle lifecycle", () => {
  test("pruneObservers removes the unified RootHandle entry and reattaching the same ShadowRoot re-wires listeners and observers cleanly", async () => {
    const res = await run();

    expect(res.afterInitialWire).toEqual({
      observedRoots: 2,
      shadowActiveListeners: 16,
      shadowObserved: true,
      onRootCount: 1,
    });
    expect(res.sentAfterInitial).toEqual(["City=Seattle"]);

    // Pruning disconnects the MutationObserver, removes all listeners, and deletes the unified entry.
    expect(res.afterPrune).toEqual({
      observedRoots: 1,
      shadowActiveListeners: 0,
      shadowObserved: false,
      moDisconnected: 1,
    });

    // Reattaching the exact same ShadowRoot re-wires listeners and observers without leaking stale entries.
    expect(res.afterReattach).toEqual({
      observedRoots: 2,
      shadowActiveListeners: 16,
      shadowObserved: true,
      onRootCount: 2,
    });
    expect(res.sentAfterReattach).toEqual(["City=Seattle", "City=Boston"]);

    // Dispose cleans up both document and shadow root cleanly.
    expect(res.afterDispose).toEqual({
      observedRoots: 0,
      docActiveListeners: 0,
      shadowActiveListeners: 0,
      activeObserversSize: 0,
      moCreated: 3,
      moDisconnected: 3,
    });
  });
});
