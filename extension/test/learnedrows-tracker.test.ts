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
    // Only the rows the background says it stored: one of two, or (bank full part way) the one that fit.
    expect(got.oneStored).toEqual(["Favourite editor"]);
    expect(got.bankFull).toEqual(["Favourite colour"]);
    // Nothing was stored, the background refused, the call failed, or the reply named no rows: nothing is claimed.
    expect(got.nothingStored).toBeUndefined();
    expect(got.refused).toBeUndefined();
    expect(got.failed).toBeUndefined();
    expect(got.noStoredList).toBeUndefined();
    expect(got.draftStored).toBeUndefined();
    expect(got.outOfRange).toBeUndefined();
    // A secret alone sends nothing (a non-explicit flush holds it back), so there is nothing to report.
    expect(got.onlySecret).toBeUndefined();
    // The provider's value left as it was is not theirs; the one they changed after the Apply is.
    expect(got.providerValues).toEqual(["Favourite tool changed"]);
    // A confirmation the background did not store (the answer changed meanwhile) is not replayed by an automatic capture over
    // the newer answer; the person's next explicit Save reads it against the bank as it is then (no confirmation left to make).
    expect(got.staleConfirmSends).toEqual([[true], [false]]);
    // A reporting failure never stops the capture.
    expect(got.throwingCallbackBreaksFlush).toBe(false);
  }, 20_000);
});
