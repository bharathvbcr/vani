// The tracker listens for load in the capture phase on the document, which also hears every image, script and stylesheet.
// Only a frame's load is its business (it scans the frame and wires its document), and the bank read that follows
// is the cached one: a page still loading must not cost the Mac app a round trip per burst of resource loads.
import { describe, expect, test } from "bun:test";
import { join } from "node:path";

async function run(): Promise<Record<string, unknown>> {
  const p = Bun.spawn([process.execPath, "run", join(import.meta.dir, "trackerload-run.ts")], { stdout: "pipe", stderr: "pipe" });
  const [text, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
  expect(await p.exited, err).toBe(0);
  return JSON.parse(text.trim().split("\n").pop() ?? "{}") as Record<string, unknown>;
}

describe("tracker load events", () => {
  test("resource loads read no bank, a frame's load reads it once, and a burst is one read", async () => {
    const s = await run();
    expect(s.resources, "240 image, script, stylesheet, media and plugin loads").toBe(0);
    expect(s.noPath, "a load that names no element").toBe(0);
    expect(s.iframe, "an iframe finished loading").toBe(1);
    expect(s.frame, "a frame finished loading").toBe(1);
    expect(s.burst, "twenty frame loads with images between them").toBe(1);
  });

  test("the read after a frame's load is the cached one; an explicit Save reads a current bank", async () => {
    const s = await run();
    expect(s.iframeArgs, "no fresh request after a frame load").not.toContain(true);
    expect(s.changeArgs, "the commit after a change").toEqual([false]);
    expect(s.flushReads).toBeGreaterThan(0);
    expect(s.flushFresh, "Save compares against the bank as it is now").toEqual([true]);
  });

  test("detaching a ShadowRoot, pruning observers, and reattaching the same ShadowRoot re-wires listeners and captures input", async () => {
    const s = await run();
    expect(s.srWiredBeforeDetach).toBe(true);
    expect(s.srPrunedListeners).toBe(0);
    expect(s.srPrunedDisconnected).toBe(true);
    expect(s.srRewiredListeners).toBe(true);
    expect(s.srRewiredObserver).toBe(true);
    expect(s.srCapturedAfterReattach).toBe(true);
  });
});
