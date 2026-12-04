// "learned" rows: the tracker tells the page which answers a capture newly saved or changed (the scenarios live in
// learnedrows-tracker-run.ts, run in its own bun process because it fakes the form scan).
import { describe, expect, test } from "bun:test";
import { join } from "node:path";

describe("tracker onLearned", () => {
  test("only a save that stored answers reports them, and only answers of the person's own", async () => {
    const p = Bun.spawn([process.execPath, "run", join(import.meta.dir, "learnedrows-tracker-run.ts")], { stdout: "pipe", stderr: "pipe" });
    const [text, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
    expect(await p.exited, err).toBe(0);
    const got = JSON.parse(text.trim().split("\n").pop() ?? "{}") as Record<string, unknown>;
    // The password (a secret, sent empty) and the model draft (saved for review only) are not the person's answers.
    expect(got.saved).toEqual(["Favourite colour", "Favourite editor"]);
    expect(got.updated).toEqual(["Favourite colour", "Favourite editor"]);
    // Nothing was stored, the background refused, the call failed, or the bank is full: nothing is claimed.
    expect(got.nothingStored).toBeUndefined();
    expect(got.refused).toBeUndefined();
    expect(got.failed).toBeUndefined();
    expect(got.bankFull).toBeUndefined();
    // A secret alone sends nothing (a non-explicit flush holds it back), so there is nothing to report.
    expect(got.onlySecret).toBeUndefined();
    // A reporting failure never stops the capture.
    expect(got.throwingCallbackBreaksFlush).toBe(false);
  }, 20_000);
});
