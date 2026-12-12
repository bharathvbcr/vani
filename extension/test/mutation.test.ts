import { describe, expect, test } from "bun:test";
import { DEFAULT_MUTATION_ERROR, parseMutationReply, runMutation } from "../src/mutation";

describe("parseMutationReply", () => {
  test("accepts well-formed success replies", () => {
    const ok = parseMutationReply<{ ok: boolean }>({ ok: true });
    expect(ok).toEqual({ ok: true, data: { ok: true } });

    const cap = parseMutationReply<{ added: number; updated: number }>({ added: 1, updated: 0 });
    expect(cap).toEqual({ ok: true, data: { added: 1, updated: 0 } });
  });

  test("treats { error } replies as typed failures with friendlyError line and raw detail", () => {
    const r = parseMutationReply({ error: "storage full" }, "Could not save changes.");
    expect(r.ok).toBe(false);
    if (!r.ok) {
      expect(r.raw).toBe("storage full");
      expect(r.error.line).toBe("Could not save changes.");
      expect(r.error.detail).toBe("storage full");
    }
  });

  test("maps known chrome runtime error strings through friendlyError", () => {
    const r = parseMutationReply({ error: "Extension context invalidated." }, "Fallback");
    expect(r.ok).toBe(false);
    if (!r.ok) {
      expect(r.error.line).toContain("extension was updated");
      expect(r.error.detail).toBe("Extension context invalidated.");
    }
  });

  test("treats { error: '' } and { ok: true, error: 'boom' } as failures", () => {
    const emptyErr = parseMutationReply({ error: "" }, "Save failed.");
    expect(emptyErr.ok).toBe(false);
    if (!emptyErr.ok) {
      expect(emptyErr.error.line).toBe("Save failed.");
      expect(emptyErr.error.detail).toBe("");
    }

    const both = parseMutationReply({ ok: true, error: "conflict" }, "Save failed.");
    expect(both.ok).toBe(false);
    if (!both.ok) {
      expect(both.raw).toBe("conflict");
      expect(both.error.detail).toBe("conflict");
    }
  });

  test("treats { ok: false } as a typed failure", () => {
    const r = parseMutationReply({ ok: false }, "Could not delete.");
    expect(r.ok).toBe(false);
    if (!r.ok) {
      expect(r.error.line).toBe("Could not delete.");
    }
  });

  test("treats undefined, null, primitives, and arrays as missing-reply failures", () => {
    for (const bad of [undefined, null, false, true, 0, "ok", ["ok"]]) {
      const r = parseMutationReply(bad);
      expect(r.ok).toBe(false);
      if (!r.ok) {
        expect(r.error.line).toBe(DEFAULT_MUTATION_ERROR);
      }
    }
  });

  test("bounds oversized error details and survives hostile toString", () => {
    const huge = parseMutationReply({ error: "x".repeat(5000) });
    expect(huge.ok).toBe(false);
    if (!huge.ok) expect(huge.error.detail.length).toBe(300);

    const hostile = { toString() { throw new Error("boom"); } };
    const r = parseMutationReply({ error: hostile });
    expect(r.ok).toBe(false);
    if (!r.ok) expect(r.error.line).toBe(DEFAULT_MUTATION_ERROR);
  });
});

describe("runMutation", () => {
  test("returns ok when the call resolves with a valid reply", async () => {
    const r = await runMutation<{ ok: boolean }>(async () => ({ ok: true }));
    expect(r).toEqual({ ok: true, data: { ok: true } });
  });

  test("returns structured failure when the promise rejects", async () => {
    const r = await runMutation(async () => {
      throw new Error("The message port closed before a response was received.");
    }, "Could not save.");
    expect(r.ok).toBe(false);
    if (!r.ok) {
      expect(r.error.line).toContain("extension was updated");
      expect(r.error.detail).toContain("message port closed");
    }
  });

  test("returns structured failure when the promise rejects with a non-Error value", async () => {
    const r = await runMutation(async () => {
      throw "disk read-only";
    }, "Could not save.");
    expect(r.ok).toBe(false);
    if (!r.ok) {
      expect(r.raw).toBe("disk read-only");
      expect(r.error.line).toBe("Could not save.");
      expect(r.error.detail).toBe("disk read-only");
    }
  });

  test("returns structured failure when the call resolves to undefined or { error }", async () => {
    const undef = await runMutation(async () => undefined, "Could not save.");
    expect(undef.ok).toBe(false);

    const err = await runMutation(async () => ({ error: "storage full" }), "Could not save.");
    expect(err.ok).toBe(false);
    if (!err.ok) {
      expect(err.raw).toBe("storage full");
      expect(err.error.detail).toBe("storage full");
    }
  });
});
