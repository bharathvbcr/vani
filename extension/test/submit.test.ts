import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  MAX_SUBMIT_RECORDS,
  SUBMIT_PENDING_TTL_MS,
  type SubmitRecord,
  type SubmitStore,
  createSubmitTracker,
  decideSubmit,
  isNotASubmit,
  looksConfirmed,
  waitForConfirmation,
} from "../src/submit";
import { isFinalSubmit } from "../src/applied";

const ready = {
  armed: true,
  missed: 0,
  finals: ["Submit application"],
  writes: [{ label: "City", held: true }],
  cover: "absent" as const,
  unconfirmed: false,
};

describe("submit this page", () => {
  test("is off, and a miss, several controls, a mismatch, or a missing letter hold it", () => {
    expect(decideSubmit({ ...ready, armed: false }).code).toBe("off");
    expect(decideSubmit({ ...ready, missed: null }).code).toBe("audit");
    expect(decideSubmit({ ...ready, missed: 2 }).code).toBe("audit");
    expect(decideSubmit({ ...ready, finals: [] }).detail).toContain("none");
    expect(decideSubmit({ ...ready, finals: ["Submit application", "Send application"] }).detail).toContain("Submit application, Send application");
    expect(decideSubmit({ ...ready, writes: [{ label: "City", held: false }] }).code).toBe("readback");
    expect(decideSubmit({ ...ready, cover: "missing" }).code).toBe("cover");
    expect(decideSubmit(ready)).toEqual({ click: true, label: "Submit application" });
  });

  test("an unconfirmed submit is not clicked again", () => {
    const again = decideSubmit({ ...ready, unconfirmed: true });
    expect(again.click).toBe(false);
    if (!again.click) expect(again.code).toBe("unconfirmed");
  });

  test("Next, Continue, Save and Review are not submit controls", () => {
    for (const label of ["Next", "Continue", "Save", "Save and continue", "Review", "Review and submit", "Apply"]) {
      expect(isFinalSubmit(label)).toBe(false);
      expect(isNotASubmit(label) || !isFinalSubmit(label)).toBe(true);
    }
    expect(isFinalSubmit("Submit application")).toBe(true);
    expect(isFinalSubmit("Send application")).toBe(true);
  });

  test("a confirmation is visible text, and silence is not a confirmation", () => {
    expect(looksConfirmed("Thank you for your application")).toBe(true);
    expect(looksConfirmed("Your application has been submitted")).toBe(true);
    expect(looksConfirmed("")).toBe(false);
    expect(looksConfirmed("Still on the form")).toBe(false);
  });

  test("Fill, Draft and scan do not call submit", () => {
    const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
    const fill = content.slice(content.indexOf("async function performFill"), content.indexOf("function syncUndo"));
    const draft = content.slice(content.indexOf("async function startDraft"), content.indexOf("async function draftJob"));
    const scan = content.slice(content.indexOf("async function scan"), content.indexOf("function observeDom"));
    for (const block of [fill, draft, scan]) {
      expect(block).not.toContain("submitThisPage");
      expect(block).not.toContain("requestSubmit");
      expect(block).not.toContain('type: "submitPage"');
    }
    const popup = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");
    expect(popup).toContain('type: "submitPage"');
    expect(popup).toContain("armed: true");
    const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
    expect(html).toContain('id="submit-arm"');
    expect(html).toContain('id="submit-page"');
    expect(html).toMatch(/id="submit-page"[^>]*disabled/);
  });
});

describe("createSubmitTracker", () => {
  test("begin records pending, blocks duplicates, confirm clears, and unconfirmed stays locked until cleared or expired", async () => {
    let clock = 1_000_000;
    let persisted: Record<string, SubmitRecord> = {};
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t1 = createSubmitTracker({ now: () => clock, store });

    expect(await t1.begin(5, "https://a.example/apply", "https://a.example/job/1")).toEqual({ ok: true });
    // Duplicate click while pending is blocked.
    const dup = await t1.begin(5, "https://a.example/apply");
    expect(dup.ok).toBe(false);
    if (!dup.ok) expect(dup.code).toBe("unconfirmed");

    // Simulated MV3 service worker restart reads persisted state from session storage.
    const t2 = createSubmitTracker({ now: () => clock, store });
    const rec = await t2.get(5);
    expect(rec?.status).toBe("pending");
    expect(rec?.url).toBe("https://a.example/apply");

    // Confirmation atomically clears and returns the record.
    const confirmed = await t2.confirm(5);
    expect(confirmed?.url).toBe("https://a.example/apply");
    expect(await t2.get(5)).toBeNull();

    // Unconfirmed blocks duplicate clicks until cleared or TTL expires.
    expect(await t2.begin(5, "https://a.example/apply")).toEqual({ ok: true });
    await t2.markUnconfirmed(5);
    expect((await t2.begin(5, "https://a.example/apply")).ok).toBe(false);

    // TTL expiry unlocks cleanly even after a service worker restart.
    clock += SUBMIT_PENDING_TTL_MS + 1;
    const t3 = createSubmitTracker({ now: () => clock, store });
    expect(await t3.get(5)).toBeNull();
    expect(await t3.begin(5, "https://a.example/apply")).toEqual({ ok: true });
    await t3.clear(5);
    expect(await t3.get(5)).toBeNull();
  });

  test("bounded to MAX_SUBMIT_RECORDS and survives storage failure", async () => {
    let clock = 1000;
    const failingStore: SubmitStore = {
      load: async () => { throw new Error("quota"); },
      save: async () => { throw new Error("quota"); },
    };
    const t = createSubmitTracker({ now: () => ++clock, store: failingStore });
    for (let i = 1; i <= MAX_SUBMIT_RECORDS + 4; i++) {
      expect((await t.begin(i, `https://a.example/${i}`)).ok).toBe(true);
    }
    expect(await t.get(1)).toBeNull();
    expect((await t.get(MAX_SUBMIT_RECORDS + 4))?.status).toBe("pending");
  });
});

describe("createSubmitTracker review fixes (#195)", () => {
  test("a field-edit clear keeps a pending record but lifts an unconfirmed one", async () => {
    let clock = 1000;
    const t = createSubmitTracker({ now: () => clock });
    expect(await t.begin(7, "https://a.example/apply")).toEqual({ ok: true });
    await t.clear(7, { onlyUnconfirmed: true });
    expect((await t.get(7))?.status).toBe("pending");
    expect((await t.begin(7, "https://a.example/apply")).ok).toBe(false);
    await t.markUnconfirmed(7);
    await t.clear(7, { onlyUnconfirmed: true });
    expect(await t.get(7)).toBeNull();
    clock += 1;
    // A navigation or tab close still clears a pending record.
    expect(await t.begin(7, "https://a.example/apply")).toEqual({ ok: true });
    await t.clear(7);
    expect(await t.get(7)).toBeNull();
  });

  test("a failed save keeps the reservation visible even when a later load succeeds with older state", async () => {
    let persisted: Record<string, SubmitRecord> = {};
    let failSave = true;
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { if (failSave) throw new Error("quota"); persisted = structuredClone(v); },
    };
    const t = createSubmitTracker({ now: () => 1000, store });
    expect(await t.begin(3, "https://a.example/apply")).toEqual({ ok: true });
    // The store never saw the record, but the worker must not admit a second submit.
    expect((await t.begin(3, "https://a.example/apply")).ok).toBe(false);
    failSave = false;
    await t.markUnconfirmed(3);
    expect(persisted["3"]?.status).toBe("unconfirmed");
  });
});

describe("waitForConfirmation", () => {
  test("returns true immediately when confirmation text is already visible", async () => {
    const doc = { body: { innerText: "Thank you for your application!" } } as unknown as Document;
    expect(await waitForConfirmation(doc, 100)).toBe(true);
  });

  test("resolves true when confirmation text appears asynchronously via MutationObserver", async () => {
    let cb: (() => void) | undefined;
    let disconnected = false;
    const g = globalThis as Record<string, unknown>;
    const savedMO = g.MutationObserver;
    g.MutationObserver = class {
      constructor(fn: () => void) { cb = fn; }
      observe() {}
      disconnect() { disconnected = true; }
    };
    try {
      const body = { innerText: "Submitting..." };
      const doc = { body, documentElement: body } as unknown as Document;
      const p = waitForConfirmation(doc, 500);
      setTimeout(() => {
        body.innerText = "Your application has been submitted.";
        cb?.();
      }, 15);
      expect(await p).toBe(true);
      expect(disconnected).toBe(true);
    } finally {
      g.MutationObserver = savedMO;
    }
  });

  test("resolves false when timeout elapses without confirmation text", async () => {
    const doc = { body: { innerText: "Still on the form" } } as unknown as Document;
    expect(await waitForConfirmation(doc, 30, { pollMs: 10 })).toBe(false);
  });
});
