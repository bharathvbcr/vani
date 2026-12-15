import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  MAX_SUBMIT_RECORDS,
  SUBMIT_CONFIRM_TIMEOUT_MS,
  SUBMIT_PENDING_TTL_MS,
  SUBMIT_REDIRECT_WAIT_MS,
  type SubmitRecord,
  type SubmitStore,
  confirmationFromMutations,
  createSubmitTracker,
  decideSubmit,
  hasConfirmationInDom,
  isNotASubmit,
  looksConfirmed,
  looksConfirmedUrl,
  observeSubmitConfirmation,
  waitForConfirmation,
  waitForSubmitConfirmation,
  waitForSubmitConfirmationDetail,
} from "../src/submit";
import { isFinalSubmit } from "../src/applied";
import { savedForReview } from "../src/bank";
import { type FieldRef, byFill } from "../src/extract";
import { insertDraft } from "../src/fill";
import { FRAME_REPLY_MS, releaseFillClaim, tryClaimFill } from "../src/frames";
import { confirmedInDocuments, visibleText } from "../src/iframes";
import {
  DRAFT_VALUE_ATTR,
  clearDraftUserEdit,
  evaluateCoverGate,
  evaluateWrites,
  fileAttached,
  noteDraftUserEdit,
} from "../src/readback";
import { checkToBackground, checkToContent } from "../src/messages";
import { draftOffer } from "../src/suggest";
import { emptyBank, type FieldInfo } from "../src/types";
import { createFakePage } from "./fakepage";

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

    const b1 = await t1.begin(5, "https://a.example/apply", "https://a.example/job/1");
    expect(b1.ok).toBe(true);
    const id1 = b1.ok ? b1.attemptId : "";
    expect(id1.length).toBeGreaterThan(0);
    // Duplicate click while pending is blocked with code "pending" and its expiry timestamp.
    const dup = await t1.begin(5, "https://a.example/apply");
    expect(dup.ok).toBe(false);
    if (!dup.ok && dup.code !== "bad_request") {
      expect(dup.code).toBe("pending");
      expect(dup.expires).toBe(clock + SUBMIT_PENDING_TTL_MS);
    }

    // Simulated MV3 service worker restart reads persisted state from session storage.
    const t2 = createSubmitTracker({ now: () => clock, store });
    const rec = await t2.get(5);
    expect(rec?.status).toBe("pending");
    expect(rec?.attemptId).toBe(id1);
    expect(rec?.url).toBe("https://a.example/apply");
    expect(rec?.appKey).toBe("https://a.example/apply");

    // Confirmation atomically clears and returns the record when attemptId matches.
    const confirmed = await t2.confirm(5, { attemptId: id1 });
    expect(confirmed?.url).toBe("https://a.example/apply");
    expect(await t2.get(5)).toBeNull();

    // Unconfirmed blocks duplicate clicks with code "unconfirmed" and expires until cleared or TTL expires.
    const b2 = await t2.begin(5, "https://a.example/apply");
    expect(b2.ok).toBe(true);
    const id2 = b2.ok ? b2.attemptId : "";
    expect(id2).not.toBe(id1);
    expect(await t2.markUnconfirmed(5, { attemptId: id2 })).toBe(true);
    const unconf = await t2.begin(5, "https://a.example/apply");
    expect(unconf.ok).toBe(false);
    if (!unconf.ok && unconf.code !== "bad_request") {
      expect(unconf.code).toBe("unconfirmed");
      expect(unconf.expires).toBe(clock + SUBMIT_PENDING_TTL_MS);
    }

    // TTL expiry unlocks cleanly even after a service worker restart.
    clock += SUBMIT_PENDING_TTL_MS + 1;
    const t3 = createSubmitTracker({ now: () => clock, store });
    expect(await t3.get(5)).toBeNull();
    expect((await t3.begin(5, "https://a.example/apply")).ok).toBe(true);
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

  test("writing 32 newer unconfirmed records does not evict an active pending record", async () => {
    let clock = 10_000;
    const t = createSubmitTracker({ now: () => ++clock });
    expect((await t.begin(1, "https://a.example/pending")).ok).toBe(true);
    for (let i = 2; i <= MAX_SUBMIT_RECORDS + 1; i++) {
      const b = await t.begin(i, `https://a.example/u/${i}`);
      expect(b.ok).toBe(true);
      expect(await t.markUnconfirmed(i, { attemptId: b.ok ? b.attemptId : undefined })).toBe(true);
    }
    const pendingRec = await t.get(1);
    expect(pendingRec?.status).toBe("pending");
    expect(pendingRec?.url).toBe("https://a.example/pending");
    // The oldest unconfirmed record was evicted to stay within MAX_SUBMIT_RECORDS.
    expect(await t.get(2)).toBeNull();
    expect((await t.get(MAX_SUBMIT_RECORDS + 1))?.status).toBe("unconfirmed");
  });
});

describe("createSubmitTracker review fixes (#195)", () => {
  test("a field-edit clear keeps a pending record but lifts an unconfirmed one", async () => {
    let clock = 1000;
    const t = createSubmitTracker({ now: () => clock });
    const b1 = await t.begin(7, "https://a.example/apply");
    expect(b1.ok).toBe(true);
    await t.clear(7, { onlyUnconfirmed: true });
    expect((await t.get(7))?.status).toBe("pending");
    expect((await t.begin(7, "https://a.example/apply")).ok).toBe(false);
    expect(await t.markUnconfirmed(7, { attemptId: b1.ok ? b1.attemptId : undefined })).toBe(true);
    await t.clear(7, { onlyUnconfirmed: true });
    expect(await t.get(7)).toBeNull();
    clock += 1;
    // A navigation or tab close still clears a pending record.
    expect((await t.begin(7, "https://a.example/apply")).ok).toBe(true);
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
    const b = await t.begin(3, "https://a.example/apply");
    expect(b.ok).toBe(true);
    // The store never saw the record, but the worker must not admit a second submit.
    expect((await t.begin(3, "https://a.example/apply")).ok).toBe(false);
    failSave = false;
    expect(await t.markUnconfirmed(3, { attemptId: b.ok ? b.attemptId : undefined })).toBe(true);
    expect(persisted["3"]?.status).toBe("unconfirmed");
  });

  test("stores optional frameId and origin and reads legacy SubmitRecords without them", async () => {
    const clock = 10_000;
    let persisted: Record<string, SubmitRecord> = {
      // Legacy session record written before frameId/origin/attemptId existed.
      "11": {
        status: "pending",
        url: "https://legacy.example/apply",
        tabURL: "https://legacy.example/job/1",
        expires: clock + SUBMIT_PENDING_TTL_MS,
      },
    };
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t = createSubmitTracker({ now: () => clock, store });

    // Legacy record without frameId/origin deserializes cleanly.
    const legacy = await t.get(11);
    expect(legacy?.status).toBe("pending");
    expect(legacy?.url).toBe("https://legacy.example/apply");
    expect(legacy?.frameId).toBeUndefined();
    expect(legacy?.origin).toBeUndefined();

    // New record stores attemptId, frameId, origin, and appKey and preserves them across markUnconfirmed.
    const b12 = await t.begin(12, "https://embed.ats.example/apply", "https://careers.acme.com/job/1", {
      frameId: 4,
      origin: "https://embed.ats.example",
    });
    expect(b12.ok).toBe(true);
    const id12 = b12.ok ? b12.attemptId : "";
    const live = await t.get(12);
    expect(live?.attemptId).toBe(id12);
    expect(live?.frameId).toBe(4);
    expect(live?.origin).toBe("https://embed.ats.example");
    expect(live?.appKey).toBe("https://embed.ats.example/apply");

    expect(await t.markUnconfirmed(12, { attemptId: id12, frameId: 4 })).toBe(true);
    const unconfirmed = await t.get(12);
    expect(unconfirmed?.status).toBe("unconfirmed");
    expect(unconfirmed?.attemptId).toBe(id12);
    expect(unconfirmed?.frameId).toBe(4);
    expect(unconfirmed?.origin).toBe("https://embed.ats.example");
    expect(unconfirmed?.appKey).toBe("https://embed.ats.example/apply");
  });

  test("stores validated resolvedJobUrl, preserves it across markUnconfirmed, and sanitizes legacy records without it", async () => {
    const clock = 10_000;
    let persisted: Record<string, SubmitRecord> = {
      "11": {
        status: "pending",
        url: "https://legacy.example/apply/review",
        tabURL: "https://legacy.example/apply/review",
        expires: clock + SUBMIT_PENDING_TTL_MS,
      },
    };
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t = createSubmitTracker({ now: () => clock, store });

    // Legacy record without resolvedJobUrl remains valid across reload.
    const legacy = await t.get(11);
    expect(legacy?.status).toBe("pending");
    expect(legacy?.resolvedJobUrl).toBeUndefined();

    // Valid resolvedJobUrl is normalized via pageKey and preserved across markUnconfirmed.
    const b12 = await t.begin(12, "https://careers.acme.com/apply/review", "https://careers.acme.com/apply/review", {
      frameId: 0,
      origin: "https://careers.acme.com",
      resolvedJobUrl: "https://Careers.Acme.com/jobs/42/?utm=1#top",
    });
    expect(b12.ok).toBe(true);
    const id12 = b12.ok ? b12.attemptId : "";
    expect((await t.get(12))?.resolvedJobUrl).toBe("https://careers.acme.com/jobs/42");
    expect(await t.markUnconfirmed(12, { attemptId: id12, frameId: 0 })).toBe(true);
    expect((await t.get(12))?.resolvedJobUrl).toBe("https://careers.acme.com/jobs/42");

    // Non-http(s) resolvedJobUrl is ignored on begin().
    const b13 = await t.begin(13, "https://careers.acme.com/apply/review", undefined, {
      resolvedJobUrl: "javascript:alert(1)",
    });
    expect(b13.ok).toBe(true);
    expect((await t.get(13))?.resolvedJobUrl).toBeUndefined();

    // Oversized or malformed persisted resolvedJobUrl is dropped by sanitize() while legacy records survive.
    persisted["14"] = {
      status: "pending",
      url: "https://careers.acme.com/apply/review",
      resolvedJobUrl: "https://careers.acme.com/" + "a".repeat(2049),
      expires: clock + SUBMIT_PENDING_TTL_MS,
    };
    const tReload = createSubmitTracker({ now: () => clock, store });
    expect(await tReload.get(14)).toBeNull();
    expect((await tReload.get(11))?.url).toBe("https://legacy.example/apply/review");
    expect((await tReload.get(12))?.resolvedJobUrl).toBe("https://careers.acme.com/jobs/42");
  });

  test("separates redirect waitUntil from lock expires and records submitting frameId", async () => {
    let clock = 50_000;
    const t = createSubmitTracker({ now: () => clock });
    expect(SUBMIT_REDIRECT_WAIT_MS).toBeLessThan(SUBMIT_PENDING_TTL_MS);
    const b9 = await t.begin(9, "https://boards.greenhouse.io/acme/jobs/1", "https://acme.example/careers", 4);
    expect(b9.ok).toBe(true);
    const id9 = b9.ok ? b9.attemptId : "";
    const rec = await t.get(9);
    expect(rec?.status).toBe("pending");
    expect(rec?.attemptId).toBe(id9);
    expect(rec?.frameId).toBe(4);
    expect(rec?.waitUntil).toBe(clock + SUBMIT_REDIRECT_WAIT_MS);
    expect(rec?.expires).toBe(clock + SUBMIT_PENDING_TTL_MS);

    // Past the redirect wait window, the pending record is still live so checkPostRedirectConfirm can transition it.
    clock += SUBMIT_REDIRECT_WAIT_MS + 1;
    const stillLive = await t.get(9);
    expect(stillLive?.status).toBe("pending");
    expect(stillLive?.frameId).toBe(4);

    // Transitioning to unconfirmed grants a fresh lock TTL and preserves frameId.
    expect(await t.markUnconfirmed(9, { attemptId: id9, frameId: 4 })).toBe(true);
    const unconfirmed = await t.get(9);
    expect(unconfirmed?.status).toBe("unconfirmed");
    expect(unconfirmed?.frameId).toBe(4);
    expect(unconfirmed?.waitUntil).toBeUndefined();
    expect(unconfirmed?.expires).toBe(clock + SUBMIT_PENDING_TTL_MS);
  });

  test("CAS enforces attemptId and frameId on confirm, markUnconfirmed, and abort clear; markUnconfirmed never recreates cleared locks", async () => {
    let clock = 20_000;
    const t = createSubmitTracker({ now: () => clock });

    // markUnconfirmed on an empty slot is a no-op and never creates a 15 s lock.
    expect(await t.markUnconfirmed(15, { attemptId: "stale-id" })).toBe(false);
    expect(await t.get(15)).toBeNull();

    const b1 = await t.begin(15, "https://acme.wd1.myworkdayjobs.com/en-US/careers/job/NY/Eng_R1/apply", "https://acme.wd1.myworkdayjobs.com/en-US/careers/job/NY/Eng_R1", {
      frameId: 4,
      origin: "https://acme.wd1.myworkdayjobs.com",
    });
    expect(b1.ok).toBe(true);
    const id1 = b1.ok ? b1.attemptId : "";
    expect((await t.get(15))?.appKey).toBe("https://acme.wd1.myworkdayjobs.com/careers/job/Eng_R1");

    // Wrong attemptId or wrong frameId cannot abort, confirm, or markUnconfirmed.
    expect(await t.clear(15, { abort: true })).toBe(false);
    expect(await t.clear(15, { abort: true, attemptId: "wrong", frameId: 4 })).toBe(false);
    expect(await t.clear(15, { abort: true, attemptId: id1, frameId: 9 })).toBe(false);
    expect(await t.confirm(15, { attemptId: "wrong", frameId: 4 })).toBeNull();
    expect(await t.confirm(15, { attemptId: id1, frameId: 9 })).toBeNull();
    expect(await t.markUnconfirmed(15, { attemptId: "wrong", frameId: 4 })).toBe(false);
    expect(await t.markUnconfirmed(15, { attemptId: id1, frameId: 9 })).toBe(false);
    expect((await t.get(15))?.status).toBe("pending");

    // Confirm with matching attemptId clears the lock, and a late markUnconfirmed is a no-op.
    expect((await t.confirm(15, { attemptId: id1, frameId: 4 }))?.attemptId).toBe(id1);
    expect(await t.get(15)).toBeNull();
    expect(await t.markUnconfirmed(15, { attemptId: id1, frameId: 4 })).toBe(false);
    expect(await t.get(15)).toBeNull();

    // Matching abort clear releases the pending lock.
    const b2 = await t.begin(15, "https://a.example/apply", undefined, { frameId: 4 });
    expect(b2.ok).toBe(true);
    const id2 = b2.ok ? b2.attemptId : "";
    expect(await t.clear(15, { abort: true, attemptId: id2, frameId: 4 })).toBe(true);
    expect(await t.get(15)).toBeNull();
  });

  test("submit and checkConfirm message schemas reject malformed attemptId and expectedOrigin", () => {
    expect("msg" in checkToBackground({ type: "submitConfirm", attemptId: "abc-123_XYZ" })).toBe(true);
    expect("error" in checkToBackground({ type: "submitConfirm", attemptId: "" })).toBe(true);
    expect("error" in checkToBackground({ type: "submitConfirm", attemptId: "a".repeat(65) })).toBe(true);
    expect("error" in checkToBackground({ type: "submitConfirm", attemptId: "bad id!" })).toBe(true);
    expect("error" in checkToBackground({ type: "submitUnconfirmed", attemptId: 42 })).toBe(true);
    expect("error" in checkToBackground({ type: "submitClear", abort: true, attemptId: "bad/id" })).toBe(true);

    expect("msg" in checkToContent({
      type: "checkConfirm",
      attemptId: "tok-1",
      expectedOrigin: "https://boards.greenhouse.io",
    })).toBe(true);
    expect("error" in checkToContent({ type: "checkConfirm", attemptId: "bad space" })).toBe(true);
    expect("error" in checkToContent({ type: "checkConfirm", expectedOrigin: "javascript:alert(1)" })).toBe(true);
    expect("error" in checkToContent({ type: "checkConfirm", expectedOrigin: "https://a.example/with-path" })).toBe(true);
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

  test("ignores hidden templates and display:none nodes while confirming rendered text or confirmation URLs", async () => {
    const templateEl = {
      nodeType: 1,
      tagName: "TEMPLATE",
      textContent: "Thank you for your application!",
      innerText: "Thank you for your application!",
      hasAttribute: () => false,
      getAttribute: () => null,
      parentElement: null,
    };
    const hiddenDiv = {
      nodeType: 1,
      tagName: "DIV",
      textContent: "Your application has been submitted",
      innerText: "Your application has been submitted",
      hasAttribute: () => false,
      getAttribute: () => null,
      style: { display: "none" },
      parentElement: null,
    };
    const visibleP = {
      nodeType: 1,
      tagName: "P",
      textContent: "Please fix email",
      innerText: "Please fix email",
      hasAttribute: () => false,
      getAttribute: () => null,
      parentElement: null,
    };
    const docWithHidden = {
      body: {
        nodeType: 1,
        tagName: "BODY",
        childNodes: [templateEl, hiddenDiv, visibleP],
        innerText: "Thank you for your application! Please fix email",
        textContent: "Thank you for your application! Please fix email",
        hasAttribute: () => false,
        getAttribute: () => null,
        parentElement: null,
      },
      querySelectorAll: () => [],
    } as unknown as Document;

    expect(await waitForConfirmation(docWithHidden, 0, { href: () => "https://jobs.example/apply#confirmation" })).toBe(false);
    expect(await waitForConfirmation(docWithHidden, 0, { href: () => "https://jobs.example/apply/confirmation" })).toBe(true);
    expect(await waitForConfirmation(docWithHidden, 0, { href: () => "https://jobs.example/apply#!/thank-you" })).toBe(true);
  });
});

describe("async submit confirmation observer", () => {
  test("timeout is bounded well below FRAME_REPLY_MS", () => {
    expect(SUBMIT_CONFIRM_TIMEOUT_MS).toBeGreaterThan(0);
    expect(SUBMIT_CONFIRM_TIMEOUT_MS).toBeLessThan(FRAME_REPLY_MS);
  });

  test("looksConfirmedUrl matches confirmation routes and rejects normal form routes and validation hash anchors", () => {
    expect(looksConfirmedUrl("https://boards.greenhouse.io/acme/jobs/123/confirmation")).toBe(true);
    expect(looksConfirmedUrl("https://jobs.lever.co/acme/123/thanks")).toBe(true);
    expect(looksConfirmedUrl("https://jobs.ashbyhq.com/acme/123/application/submitted")).toBe(true);
    expect(looksConfirmedUrl("https://company.example/careers/thank-you")).toBe(true);
    expect(looksConfirmedUrl("https://company.example/apply#/confirmation")).toBe(true);
    expect(looksConfirmedUrl("https://company.example/apply#!/thank-you?id=42")).toBe(true);
    expect(looksConfirmedUrl("https://company.example/apply#confirmation")).toBe(false);
    expect(looksConfirmedUrl("https://company.example/apply#email-confirmation")).toBe(false);
    expect(looksConfirmedUrl("https://company.example/apply#submitted")).toBe(false);
    expect(looksConfirmedUrl("https://company.example/apply/step-2")).toBe(false);
    expect(looksConfirmedUrl("https://company.example/apply/error")).toBe(false);
    expect(looksConfirmedUrl("not a url")).toBe(false);
  });

  test("hasConfirmationInDom checks body text and ARIA live regions", () => {
    const bodyDoc = { body: { innerText: "Thank you for your application!" }, querySelectorAll: () => [] } as unknown as Document;
    expect(hasConfirmationInDom(bodyDoc)).toBe(true);

    const statusDoc = {
      body: { innerText: "Submitting..." },
      querySelectorAll: (sel: string) => (sel.includes('role="status"') ? [{ textContent: "Your application has been submitted." }] : []),
    } as unknown as Document;
    expect(hasConfirmationInDom(statusDoc)).toBe(true);

    const alertDoc = {
      body: { innerText: "Form" },
      querySelectorAll: (sel: string) => (sel.includes('role="alert"') ? [{ textContent: "We have received your application" }] : []),
    } as unknown as Document;
    expect(hasConfirmationInDom(alertDoc)).toBe(true);

    const emptyDoc = { body: { innerText: "Please fix email" }, querySelectorAll: () => [{ textContent: "Invalid email" }] } as unknown as Document;
    expect(hasConfirmationInDom(emptyDoc)).toBe(false);
  });

  test("hasConfirmationInDom ignores hidden success templates in live regions", () => {
    const region = (attrs: Record<string, string>, parent: object | null = null, style: Record<string, string> = {}) => ({
      textContent: "Thank you for your application",
      innerText: "Thank you for your application",
      hasAttribute: (n: string) => n in attrs,
      getAttribute: (n: string) => attrs[n] ?? null,
      parentElement: parent,
      ownerDocument: { defaultView: { getComputedStyle: () => style } },
      _style: style,
    });
    const docWith = (el: object) => ({ body: { innerText: "Please fix the errors below" }, querySelectorAll: () => [el] }) as unknown as Document;
    expect(hasConfirmationInDom(docWith(region({ role: "status", hidden: "" })))).toBe(false);
    expect(hasConfirmationInDom(docWith(region({ role: "status", "aria-hidden": "true" })))).toBe(false);
    expect(hasConfirmationInDom(docWith(region({ role: "status" }, null, { display: "none" })))).toBe(false);
    const hiddenParent = { hasAttribute: (n: string) => n === "hidden", getAttribute: () => null, parentElement: null };
    expect(hasConfirmationInDom(docWith(region({ role: "status" }, hiddenParent)))).toBe(false);
    // The same region, rendered, still confirms.
    expect(hasConfirmationInDom(docWith(region({ role: "status" }, null, { display: "block", visibility: "visible" })))).toBe(true);
  });

  test("hidden confirmation templates with empty innerText never produce false positive confirmations", async () => {
    const hiddenDoc = {
      body: { innerText: "", textContent: "Thank you for your application! Your application has been submitted." },
      querySelectorAll: () => [{ innerText: "", textContent: "Thank you for your application!" }],
    } as unknown as Document;

    expect(visibleText(hiddenDoc.body)).toBe("");
    expect(hasConfirmationInDom(hiddenDoc)).toBe(false);
    expect(confirmedInDocuments(hiddenDoc, [hiddenDoc], looksConfirmed)).toBe(false);
    expect(await waitForConfirmation(hiddenDoc, 0)).toBe(false);
    expect(await waitForSubmitConfirmation({ doc: hiddenDoc, startHref: "https://jobs.example/apply", href: () => "https://jobs.example/apply", timeoutMs: 0 })).toBe(false);

    // Minimal fake DOMs that omit innerText remain supported via explicit property detection.
    const minimalDoc = { body: { textContent: "Thank you for your application!" }, querySelectorAll: () => [] } as unknown as Document;
    expect(visibleText(minimalDoc.body)).toBe("Thank you for your application!");
    expect(hasConfirmationInDom(minimalDoc)).toBe(true);
    expect(confirmedInDocuments(minimalDoc, [minimalDoc], looksConfirmed)).toBe(true);
  });

  test("waitForSubmitConfirmation inspects same-origin child iframes and post-redirect confirmation URLs", async () => {
    const childDoc = {
      nodeType: 9,
      body: { innerText: "Thank you for your application!" },
      querySelectorAll: () => [],
    } as unknown as Document;
    const topDoc = {
      nodeType: 9,
      body: { innerText: "Company careers wrapper" },
      querySelectorAll: (sel: string) => (sel.includes("iframe") ? [{ contentDocument: childDoc }] : []),
    } as unknown as Document;

    expect(await waitForSubmitConfirmation({ doc: topDoc, href: () => "https://company.example/careers", timeoutMs: 0 })).toBe(true);

    // Post-redirect confirmation URL (startHref omitted) confirms even when body text is minimal.
    const blankDoc = { body: { innerText: "" }, querySelectorAll: () => [] } as unknown as Document;
    expect(await waitForSubmitConfirmation({
      doc: blankDoc,
      href: () => "https://boards.greenhouse.io/acme/jobs/123/confirmation",
      timeoutMs: 0,
    })).toBe(true);
  });

  test("waitForSubmitConfirmation ignores hidden same-origin child iframes with confirmation URLs or text", async () => {
    const confirmedChildDoc = {
      nodeType: 9,
      location: { href: "https://company.example/application/confirmation" },
      body: { innerText: "Thank you for your application!" },
      querySelectorAll: () => [],
    } as unknown as Document;

    const makeEl = (attrs: Record<string, string | null>, computed: Record<string, string> = {}, parentElement: unknown = null) => {
      const view = { getComputedStyle: () => computed };
      return {
        nodeType: 1,
        tagName: "IFRAME",
        parentElement,
        contentDocument: confirmedChildDoc,
        ownerDocument: { defaultView: view },
        hasAttribute: (k: string) => Object.hasOwn(attrs, k) && attrs[k] !== null,
        getAttribute: (k: string) => attrs[k] ?? null,
      };
    };

    const hiddenCases = [
      makeEl({ hidden: "" }),
      makeEl({ style: "display: none" }),
      makeEl({}, { display: "none" }),
      makeEl({}, { visibility: "hidden" }),
      makeEl({}, { opacity: "0" }),
      makeEl({}, {}, makeEl({ style: "display: none" })),
    ];

    for (const frame of hiddenCases) {
      const topDoc = {
        nodeType: 9,
        body: { innerText: "Application form" },
        querySelectorAll: (sel: string) => (sel.includes("iframe") ? [frame] : []),
      } as unknown as Document;
      expect(await waitForSubmitConfirmation({
        doc: topDoc,
        href: () => "https://company.example/careers/apply",
        timeoutMs: 0,
      })).toBe(false);
    }

    // A visible same-origin child iframe with confirmation URL/text still confirms.
    const visibleFrame = makeEl({}, { display: "block", visibility: "visible", opacity: "1" });
    const visibleTopDoc = {
      nodeType: 9,
      body: { innerText: "Application form" },
      querySelectorAll: (sel: string) => (sel.includes("iframe") ? [visibleFrame] : []),
    } as unknown as Document;
    expect(await waitForSubmitConfirmation({
      doc: visibleTopDoc,
      href: () => "https://company.example/careers/apply",
      timeoutMs: 0,
    })).toBe(true);
  });

  test("waitForSubmitConfirmation resolves immediately on async DOM mutation and cleans up", async () => {
    let bodyText = "Submitting...";
    const callbacks: Array<() => void> = [];
    let disconnected = false;
    class FakeMO {
      constructor(cb: () => void) { callbacks.push(cb); }
      observe(): void {}
      disconnect(): void { disconnected = true; }
    }
    const doc = {
      body: { get innerText() { return bodyText; }, get textContent() { return bodyText; } },
      querySelectorAll: () => [],
    } as unknown as Document;

    const pending = waitForSubmitConfirmation({
      doc,
      startHref: "https://jobs.example/acme/apply",
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 2000,
      pollMs: 500,
      MutationObserver: FakeMO as unknown as typeof MutationObserver,
    });

    setTimeout(() => {
      bodyText = "Thank you for your application!";
      for (const cb of callbacks) cb();
    }, 30);

    const t0 = Date.now();
    expect(await pending).toBe(true);
    expect(Date.now() - t0).toBeLessThan(500);
    expect(disconnected).toBe(true);
  });

  test("waitForSubmitConfirmation detects ARIA live region mutation", async () => {
    let liveText = "";
    const callbacks: Array<() => void> = [];
    class FakeMO {
      constructor(cb: () => void) { callbacks.push(cb); }
      observe(): void {}
      disconnect(): void {}
    }
    const doc = {
      body: { innerText: "Application form" },
      querySelectorAll: () => [{ get textContent() { return liveText; } }],
    } as unknown as Document;

    const pending = waitForSubmitConfirmation({
      doc,
      startHref: "https://jobs.example/acme/apply",
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 2000,
      pollMs: 500,
      MutationObserver: FakeMO as unknown as typeof MutationObserver,
    });

    setTimeout(() => {
      liveText = "Application received";
      for (const cb of callbacks) cb();
    }, 25);

    expect(await pending).toBe(true);
  });

  test("waitForSubmitConfirmation detects SPA confirmation route change and ignores non-confirmation routes", async () => {
    let currentHref = "https://jobs.example/acme/apply";
    const listeners = new Map<string, Set<() => void>>();
    const win = {
      location: { get href() { return currentHref; } },
      addEventListener(ev: string, fn: () => void) {
        if (!listeners.has(ev)) listeners.set(ev, new Set());
        listeners.get(ev)!.add(fn);
      },
      removeEventListener(ev: string, fn: () => void) {
        listeners.get(ev)?.delete(fn);
      },
    } as unknown as Window;
    const doc = { body: { innerText: "" }, querySelectorAll: () => [] } as unknown as Document;

    const pending = waitForSubmitConfirmation({
      doc,
      win,
      startHref: currentHref,
      timeoutMs: 2000,
      pollMs: 500,
    });

    setTimeout(() => {
      currentHref = "https://jobs.example/acme/apply/step-2";
      for (const fn of listeners.get("popstate") ?? []) fn();
    }, 20);
    setTimeout(() => {
      currentHref = "https://jobs.example/acme/apply/confirmation";
      for (const fn of listeners.get("popstate") ?? []) fn();
    }, 60);

    expect(await pending).toBe(true);
    expect(listeners.get("popstate")?.size ?? 0).toBe(0);
  });

  test("waitForSubmitConfirmation resolves false on timeout and cleans up", async () => {
    let disconnected = false;
    class FakeMO {
      observe(): void {}
      disconnect(): void { disconnected = true; }
    }
    const doc = { body: { innerText: "Validation error: email is required" }, querySelectorAll: () => [] } as unknown as Document;
    const ok = await waitForSubmitConfirmation({
      doc,
      startHref: "https://jobs.example/acme/apply",
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 60,
      pollMs: 20,
      MutationObserver: FakeMO as unknown as typeof MutationObserver,
    });
    expect(ok).toBe(false);
    expect(disconnected).toBe(true);
  });

  test("confirmationFromMutations ignores hidden templates and accepts newly added or revealed confirmation elements", () => {
    const makeEl = (
      tagName: string,
      text: string,
      opts: { attrs?: Record<string, string>; style?: Record<string, string>; parent?: object | null; childNodes?: object[] } = {},
    ) => {
      const attrs = opts.attrs ?? {};
      const style = opts.style ?? {};
      return {
        nodeType: 1,
        tagName,
        textContent: text,
        innerText: text,
        childNodes: opts.childNodes ?? [],
        hasAttribute: (k: string) => k in attrs,
        getAttribute: (k: string) => attrs[k] ?? null,
        parentElement: opts.parent ?? null,
        ownerDocument: { defaultView: { getComputedStyle: () => style } },
      };
    };

    // Hidden <template>, hidden attr, aria-hidden, and display:none nodes must be rejected.
    const tpl = makeEl("TEMPLATE", "Thank you for your application");
    const hiddenEl = makeEl("DIV", "Thank you for your application", { attrs: { hidden: "" } });
    const ariaHiddenEl = makeEl("DIV", "Thank you for your application", { attrs: { "aria-hidden": "true" } });
    const noneEl = makeEl("DIV", "Thank you for your application", { style: { display: "none" } });
    expect(confirmationFromMutations([{ type: "childList", addedNodes: [tpl, hiddenEl, ariaHiddenEl, noneEl] } as unknown as MutationRecord])).toBe(false);

    // Newly added rendered banner confirms.
    const banner = makeEl("DIV", "Thank you for your application!", { style: { display: "block" } });
    expect(confirmationFromMutations([{ type: "childList", addedNodes: [banner] } as unknown as MutationRecord])).toBe(true);

    // characterData mutation confirms only when parent element is rendered.
    const hiddenText = { nodeType: 3, textContent: "Your application has been submitted", parentElement: noneEl };
    expect(confirmationFromMutations([{ type: "characterData", target: hiddenText } as unknown as MutationRecord])).toBe(false);
    const visibleText = { nodeType: 3, textContent: "Your application has been submitted", parentElement: makeEl("P", "") };
    expect(confirmationFromMutations([{ type: "characterData", target: visibleText } as unknown as MutationRecord])).toBe(true);

    // Attribute reveal on an ancestor container (CSS class toggle) walks rendered descendants while skipping still-hidden siblings.
    const revealedChild = makeEl("P", "We have received your application", { style: { display: "block" } });
    const stillHiddenChild = makeEl("DIV", "Thank you for your application", { attrs: { hidden: "" } });
    const modal = makeEl("DIV", "", { style: { display: "block" }, childNodes: [stillHiddenChild, revealedChild] });
    expect(confirmationFromMutations([{ type: "attributes", attributeName: "class", target: modal } as unknown as MutationRecord])).toBe(true);

    // Container whose only confirmation child is still hidden does not confirm.
    const stillHiddenModal = makeEl("DIV", "", { style: { display: "block" }, childNodes: [stillHiddenChild] });
    expect(confirmationFromMutations([{ type: "attributes", attributeName: "class", target: stillHiddenModal } as unknown as MutationRecord])).toBe(false);
  });

  test("observeSubmitConfirmation ignores pre-existing body text on unrelated mutations and rejects validation hash anchors or pre-existing /confirmation routes", async () => {
    const callbacks: Array<(records?: MutationRecord[]) => void> = [];
    class RecordMO {
      constructor(cb: (records?: MutationRecord[]) => void) { callbacks.push(cb); }
      observe(): void {}
      disconnect(): void {}
      takeRecords(): MutationRecord[] { return []; }
    }

    // Document already contains pre-existing confirmation text in body before click.
    const doc = {
      body: { innerText: "Thank you for your application (example preview)" },
      querySelectorAll: () => [],
    } as unknown as Document;

    // 1. Unrelated post-click mutation + validation hash anchor (#email-confirmation) must NOT confirm.
    let href = "https://jobs.example/acme/apply";
    const obs1 = observeSubmitConfirmation({
      docs: [doc],
      startHref: href,
      href: () => href,
      timeoutMs: 50,
      pollMs: 15,
      MutationObserver: RecordMO as unknown as typeof MutationObserver,
    });
    const errorNode = {
      nodeType: 1,
      tagName: "DIV",
      textContent: "Please enter a valid email",
      innerText: "Please enter a valid email",
      hasAttribute: () => false,
      getAttribute: () => null,
      parentElement: null,
    };
    href = "https://jobs.example/acme/apply#email-confirmation";
    for (const cb of callbacks) cb([{ type: "childList", addedNodes: [errorNode] } as unknown as MutationRecord]);
    expect(await obs1.wait()).toBe(false);

    // 2. Starting on an existing /confirmation review route and changing query/hash must NOT confirm.
    callbacks.length = 0;
    let reviewHref = "https://jobs.example/acme/apply/confirmation";
    const obs2 = observeSubmitConfirmation({
      docs: [doc],
      startHref: reviewHref,
      href: () => reviewHref,
      timeoutMs: 40,
      pollMs: 15,
      MutationObserver: RecordMO as unknown as typeof MutationObserver,
    });
    reviewHref = "https://jobs.example/acme/apply/confirmation?error=missing_phone";
    expect(await obs2.wait()).toBe(false);
  });

  test("observeSubmitConfirmation detects false-to-true rendered DOM transitions across click even without MutationObserver records", async () => {
    class NoopMO {
      observe(): void {}
      disconnect(): void {}
    }

    // Document has no confirmation text before click, then renders confirmation text during/after click.
    let bodyText = "Application form";
    const doc = {
      body: { get innerText() { return bodyText; } },
      querySelectorAll: () => [],
    } as unknown as Document;

    const obs = observeSubmitConfirmation({
      docs: [doc],
      startHref: "https://jobs.example/acme/apply",
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 100,
      pollMs: 15,
      MutationObserver: NoopMO as unknown as typeof MutationObserver,
    });
    bodyText = "Thank you for your application! We have received your application.";
    expect(await obs.wait()).toBe(true);

    // Pre-existing confirmation text before click must still NOT confirm with a no-op observer.
    const preExistingObs = observeSubmitConfirmation({
      docs: [doc],
      startHref: "https://jobs.example/acme/apply",
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 40,
      pollMs: 15,
      MutationObserver: NoopMO as unknown as typeof MutationObserver,
    });
    expect(await preExistingObs.wait()).toBe(false);
  });
});

describe("submitThisPage async confirmation and unconfirmed recovery", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, HTMLElement: g.HTMLElement };
  const page = createFakePage("https://jobs.example/acme/apply", ["Full Name", "Email", "Phone"], null);
  const sent: Array<{ type?: string; url?: string; abort?: boolean }> = [];
  let listener: Listener | undefined;
  let bodyText = "Application form";
  let clickCount = 0;
  let onButtonClick: () => void = () => {};
  let submitBeginReply: () => Promise<unknown> | unknown = () => ({ ok: true });
  const moCallbacks = new Set<() => void>();

  class FakeHtmlElement {
    attrs: Record<string, string> = {};
    isConnected = true;
    constructor(public textContent: string) {}
    getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
    setAttribute(k: string, v: string): void { this.attrs[k] = v; }
    removeAttribute(k: string): void { delete this.attrs[k]; }
    click(): void { clickCount++; onButtonClick(); }
  }

  const submitButton = new FakeHtmlElement("Submit application");
  const settle = async (n = 20): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };

  function callSubmitPage(): Promise<{ sent: boolean; code?: string; detail?: string }> {
    return new Promise(resolve => {
      listener!({ type: "submitPage", armed: true }, {}, r => resolve(r as { sent: boolean; code?: string; detail?: string }));
    });
  }

  beforeAll(async () => {
    page.install();
    g.HTMLElement = FakeHtmlElement;
    page.doc.body = {
      get innerText() { return bodyText; },
      get textContent() { return bodyText; },
    };
    const origQsa = page.doc.querySelectorAll.bind(page.doc);
    page.doc.querySelectorAll = (sel: string) => {
      if (sel.includes("button")) return [submitButton];
      return origQsa(sel);
    };
    class ObservableMO {
      private cb: () => void;
      constructor(cb: () => void) { this.cb = cb; }
      observe(): void { moCallbacks.add(this.cb); }
      disconnect(): void { moCallbacks.delete(this.cb); }
    }
    page.view.MutationObserver = ObservableMO;
    g.MutationObserver = ObservableMO;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendMessage(msg: { type?: string; url?: string; abort?: boolean }) {
          sent.push(msg);
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          if (msg.type === "submitBegin") return Promise.resolve(submitBeginReply());
          if (msg.type === "appliedSignal") {
            return Promise.resolve({ offer: { key: "gh:acme:1", company: "Acme", title: "Engineer" } });
          }
          if (msg.type === "jobRow") return Promise.resolve({ row: null });
          return Promise.resolve({ ok: true });
        },
      },
    };
    await import("../src/content.ts?submit-async");
    await settle();
  });

  afterAll(() => {
    page.restore();
    g.chrome = saved.chrome;
    g.HTMLElement = saved.HTMLElement;
  });

  // With the background submit tracker (#195), a confirmed submit sends submitConfirm and the background raises the
  // Mark Applied offer (notifyAppliedAfterConfirm); the page itself sends no appliedSignal and never marks.
  test("resolves sent: true when confirmation text renders 1500 ms after click and offers Mark Applied without auto-marking", async () => {
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;
    onButtonClick = () => {
      setTimeout(() => {
        bodyText = "Thank you for your application!";
        for (const cb of [...moCallbacks]) cb();
      }, 1500);
    };

    const res = await callSubmitPage();
    await settle();
    expect(res).toEqual({ sent: true });
    expect(clickCount).toBe(1);
    expect(sent.filter(m => m.type === "submitConfirm").length).toBe(1);
    expect(sent.filter(m => m.type === "appliedMark").length).toBe(0);
  }, 10_000);

  test("returns unconfirmed on timeout, blocks immediate repeat click, and clears on field edit or route change", async () => {
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;
    onButtonClick = () => {
      bodyText = "Validation error: phone number is invalid";
      for (const cb of [...moCallbacks]) cb();
    };

    const first = await callSubmitPage();
    expect(first.sent).toBe(false);
    expect(first.code).toBe("unconfirmed");
    expect(clickCount).toBe(1);
    expect(sent.filter(m => m.type === "submitConfirm").length).toBe(0);

    // Immediate repeat click is blocked while unconfirmed.
    const blocked = await callSubmitPage();
    expect(blocked.sent).toBe(false);
    expect(blocked.code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    // Synthetic page events and events during active fills (fillClaimHeld or byFill/fillActing) must NOT clear submitUnconfirmed.
    for (const fn of page.docListeners.input ?? []) fn({ type: "input", isTrusted: false, target: {} });
    for (const fn of page.docListeners.change ?? []) fn({ type: "change", target: {} });
    expect(sent.filter(m => m.type === "submitClear").length).toBe(0);
    expect((await callSubmitPage()).code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    const trusted = (type: "input" | "change") => ({ type, isTrusted: true, target: {}, composedPath: () => [] });

    expect(tryClaimFill()).toBe(true);
    try {
      for (const fn of page.docListeners.input ?? []) fn(trusted("input"));
    } finally {
      releaseFillClaim();
    }
    expect(sent.filter(m => m.type === "submitClear").length).toBe(0);
    expect((await callSubmitPage()).code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    byFill(() => {
      for (const fn of page.docListeners.change ?? []) fn(trusted("change"));
    });
    expect(sent.filter(m => m.type === "submitClear").length).toBe(0);
    expect((await callSubmitPage()).code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    // A trusted manual edit outside active fills clears submitUnconfirmed and allows retry.
    for (const fn of page.docListeners.input ?? []) fn(trusted("input"));
    expect(sent.filter(m => m.type === "submitClear").length).toBe(1);
    onButtonClick = () => {
      setTimeout(() => {
        bodyText = "Your application has been submitted";
        for (const cb of [...moCallbacks]) cb();
      }, 30);
    };
    const retried = await callSubmitPage();
    await settle();
    expect(retried).toEqual({ sent: true });
    expect(clickCount).toBe(2);
    expect(sent.filter(m => m.type === "submitConfirm").length).toBe(1);
    expect(sent.filter(m => m.type === "appliedMark").length).toBe(0);

    // Trigger another unconfirmed submit, then clear via navigation to a new route.
    bodyText = "Application form";
    onButtonClick = () => {};
    const secondUnconfirmed = await callSubmitPage();
    expect(secondUnconfirmed.sent).toBe(false);
    expect(secondUnconfirmed.code).toBe("unconfirmed");
    expect(clickCount).toBe(3);

    page.view.location.href = "https://jobs.example/acme/apply?step=retry";
    onButtonClick = () => {
      setTimeout(() => {
        bodyText = "Application received";
        for (const cb of [...moCallbacks]) cb();
      }, 30);
    };
    const afterNav = await callSubmitPage();
    expect(afterNav).toEqual({ sent: true });
    expect(clickCount).toBe(4);
  }, 25_000);

  test("concurrent submitThisPage calls produce at most one submitBegin and one click", async () => {
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;
    submitButton.isConnected = true;
    let releaseBegin!: () => void;
    submitBeginReply = () => new Promise(resolve => { releaseBegin = () => resolve({ ok: true }); });
    onButtonClick = () => {
      // A real DOM change always queues a MutationObserver record; the submit observer counts only post-click deltas.
      bodyText = "Thank you for your application!";
      for (const cb of [...moCallbacks]) cb();
    };

    const p1 = callSubmitPage();
    await new Promise(r => setTimeout(r, 10));
    const p2 = callSubmitPage();
    const r2 = await p2;
    expect(r2.sent).toBe(false);
    expect(r2.code).toBe("pending");
    releaseBegin();
    const r1 = await p1;
    expect(r1).toEqual({ sent: true });
    expect(sent.filter(m => m.type === "submitBegin").length).toBe(1);
    expect(clickCount).toBe(1);
    submitBeginReply = () => ({ ok: true });
  });

  test("DOM mutation or URL change during submitBegin aborts before click and releases pending lock", async () => {
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;
    submitButton.isConnected = true;
    const origHref = page.view.location.href;

    // 1) Target detached during submitBegin
    submitBeginReply = () => {
      submitButton.isConnected = false;
      return { ok: true };
    };
    const detachedRes = await callSubmitPage();
    expect(detachedRes.sent).toBe(false);
    expect(detachedRes.code).toBe("controls");
    expect(clickCount).toBe(0);
    expect(sent.some(m => m.type === "submitClear" && m.abort === true)).toBe(true);

    // 2) URL changed during submitBegin
    sent.length = 0;
    submitButton.isConnected = true;
    submitBeginReply = () => {
      page.view.location.href = "https://jobs.example/acme/other-step";
      return { ok: true };
    };
    const navRes = await callSubmitPage();
    expect(navRes.sent).toBe(false);
    expect(navRes.code).toBe("controls");
    expect(clickCount).toBe(0);
    expect(sent.some(m => m.type === "submitClear" && m.abort === true)).toBe(true);

    page.view.location.href = origHref;
    submitBeginReply = () => ({ ok: true });
  });

  test("pending rejection does not set submitUnconfirmed, and local submitUnconfirmed expires after SUBMIT_PENDING_TTL_MS", async () => {
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;
    submitButton.isConnected = true;

    // Frame rejected with code: "pending" must not lock itself locally as unconfirmed.
    submitBeginReply = () => ({ ok: false, code: "pending", detail: "A submit is already in progress.", expires: Date.now() + SUBMIT_PENDING_TTL_MS });
    const pendRes = await callSubmitPage();
    expect(pendRes.sent).toBe(false);
    expect(pendRes.code).toBe("pending");
    expect(clickCount).toBe(0);

    // Once the other frame finishes, this frame can submit immediately without needing an edit.
    submitBeginReply = () => ({ ok: true });
    onButtonClick = () => { bodyText = "Thank you for your application!"; for (const cb of [...moCallbacks]) cb(); };
    const afterPend = await callSubmitPage();
    expect(afterPend).toEqual({ sent: true });
    expect(clickCount).toBe(1);

    // Rejection with code: "unconfirmed" sets local submitUnconfirmed bounded by SUBMIT_PENDING_TTL_MS,
    // which auto-expires when Date.now() >= submitUnconfirmedExpires.
    const origNow = Date.now;
    let fakeNow = origNow();
    Date.now = () => fakeNow;
    try {
      bodyText = "Application form";
      clickCount = 0;
      submitBeginReply = () => ({ ok: false, code: "unconfirmed", detail: "Unconfirmed.", expires: fakeNow + SUBMIT_PENDING_TTL_MS });
      const unconfRes = await callSubmitPage();
      expect(unconfRes.sent).toBe(false);
      expect(unconfRes.code).toBe("unconfirmed");

      // Still locked before expiry (even if background would allow it).
      submitBeginReply = () => ({ ok: true });
      const stillLocked = await callSubmitPage();
      expect(stillLocked.sent).toBe(false);
      expect(stillLocked.code).toBe("unconfirmed");
      expect(clickCount).toBe(0);

      // Advance clock past SUBMIT_PENDING_TTL_MS -> local lock auto-expires.
      fakeNow += SUBMIT_PENDING_TTL_MS;
      onButtonClick = () => { bodyText = "Thank you for your application!"; for (const cb of [...moCallbacks]) cb(); };
      const unlocked = await callSubmitPage();
      expect(unlocked).toEqual({ sent: true });
      expect(clickCount).toBe(1);
    } finally {
      Date.now = origNow;
      submitBeginReply = () => ({ ok: true });
    }
  });
});

describe("observeSubmitConfirmation baseline (integ2/ext-submit)", () => {
  // A form that already shows a confirmation phrase before the click ("You will get an email once your application
  // has been submitted") must not count as confirmed when the click only toggles a class on that form or re-renders it.
  const el = (text: string, kids: object[] = []) => {
    const node: Record<string, unknown> = {
      nodeType: 1, tagName: "DIV", textContent: text, innerText: text, childNodes: kids,
      hasAttribute: () => false, getAttribute: () => null, parentElement: null,
      ownerDocument: { defaultView: { getComputedStyle: () => ({ display: "block", visibility: "visible" }) } },
    };
    return node;
  };
  const textNode = (t: string, parent: object) => ({ nodeType: 3, textContent: t, parentElement: parent });
  function setup(bodyKids: () => object[]) {
    const callbacks: Array<(records?: MutationRecord[]) => void> = [];
    class RecordMO {
      constructor(cb: (records?: MutationRecord[]) => void) { callbacks.push(cb); }
      observe(): void {}
      disconnect(): void {}
      takeRecords(): MutationRecord[] { return []; }
    }
    const body = { nodeType: 1, tagName: "BODY", hasAttribute: () => false, getAttribute: () => null, parentElement: null,
      get childNodes() { return bodyKids(); },
      get textContent() { return ""; },
      ownerDocument: { defaultView: { getComputedStyle: () => ({ display: "block", visibility: "visible" }) } } };
    const doc = { body, querySelectorAll: () => [] } as unknown as Document;
    return { callbacks, doc, MO: RecordMO as unknown as typeof MutationObserver };
  }
  const NOTE = "We email you once your application has been submitted.";

  test("a class toggle on a form that already shows the phrase does not confirm", async () => {
    const form = el("");
    form.childNodes = [textNode(NOTE, form)];
    const { callbacks, doc, MO } = setup(() => [form]);
    const obs = observeSubmitConfirmation({ docs: [doc], startHref: "https://jobs.example/a", href: () => "https://jobs.example/a", timeoutMs: 80, pollMs: 0, MutationObserver: MO });
    for (const cb of callbacks) cb([{ type: "attributes", attributeName: "class", target: form } as unknown as MutationRecord]);
    expect(await obs.wait()).toBe(false);
  });

  test("a re-render that adds the same pre-existing phrase does not confirm", async () => {
    let form = el("");
    form.childNodes = [textNode(NOTE, form)];
    const { callbacks, doc, MO } = setup(() => [form]);
    const obs = observeSubmitConfirmation({ docs: [doc], startHref: "https://jobs.example/a", href: () => "https://jobs.example/a", timeoutMs: 80, pollMs: 0, MutationObserver: MO });
    const fresh = el("");
    fresh.childNodes = [textNode(NOTE, fresh)];
    form = fresh;
    for (const cb of callbacks) cb([{ type: "childList", addedNodes: [fresh], target: doc.body } as unknown as MutationRecord]);
    expect(await obs.wait()).toBe(false);
  });

  test("a new confirmation beside the pre-existing phrase still confirms", async () => {
    const form = el("");
    form.childNodes = [textNode(NOTE, form)];
    let kids: object[] = [form];
    const { callbacks, doc, MO } = setup(() => kids);
    const obs = observeSubmitConfirmation({ docs: [doc], startHref: "https://jobs.example/a", href: () => "https://jobs.example/a", timeoutMs: 500, pollMs: 0, MutationObserver: MO });
    const banner = el("");
    banner.childNodes = [textNode("Thank you for your application!", banner)];
    kids = [form, banner];
    for (const cb of callbacks) cb([{ type: "childList", addedNodes: [banner], target: doc.body } as unknown as MutationRecord]);
    expect(await obs.wait()).toBe(true);
  });

  test("a confirmation that replaces the pre-existing phrase confirms (same phrase count, different phrase)", async () => {
    const form = el("");
    form.childNodes = [textNode(NOTE, form)];
    let kids: object[] = [form];
    const { callbacks, doc, MO } = setup(() => kids);
    const obs = observeSubmitConfirmation({ docs: [doc], startHref: "https://jobs.example/a", href: () => "https://jobs.example/a", timeoutMs: 500, pollMs: 0, MutationObserver: MO });
    const banner = el("");
    banner.childNodes = [textNode("Thank you for your application!", banner)];
    kids = [banner];
    for (const cb of callbacks) cb([{ type: "childList", addedNodes: [banner], target: doc.body } as unknown as MutationRecord]);
    expect(await obs.wait()).toBe(true);
  });

  test("with no pre-existing phrase a revealed confirmation confirms", async () => {
    const form = el("");
    form.childNodes = [textNode("Application form", form)];
    const { callbacks, doc, MO } = setup(() => [form]);
    const obs = observeSubmitConfirmation({ docs: [doc], startHref: "https://jobs.example/a", href: () => "https://jobs.example/a", timeoutMs: 500, pollMs: 0, MutationObserver: MO });
    form.childNodes = [textNode("Your application has been submitted", form)];
    for (const cb of callbacks) cb([{ type: "characterData", target: form.childNodes[0] } as unknown as MutationRecord]);
    expect(await obs.wait()).toBe(true);
  });
});

describe("shared readback verifier (readback.ts)", () => {
  function baseInfo(overrides: Partial<FieldInfo>): FieldInfo {
    return {
      kind: "text",
      label: "Field",
      name: "",
      autocomplete: "",
      automationId: "",
      options: [],
      required: false,
      value: [],
      ...overrides,
    };
  }

  function makeEl(localName: string, init: Record<string, unknown> = {}): HTMLElement {
    const attrs: Record<string, string> = {};
    const el: Record<string, unknown> = {
      nodeType: 1,
      localName,
      isConnected: true,
      style: {},
      attrs,
      getAttribute(k: string) { return attrs[k] ?? null; },
      setAttribute(k: string, v: string) { attrs[k] = String(v); },
      removeAttribute(k: string) { delete attrs[k]; },
      hasAttribute(k: string) { return k in attrs; },
      closest: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
      parentElement: null,
    };
    Object.defineProperties(el, Object.getOwnPropertyDescriptors(init));
    return el as unknown as HTMLElement;
  }

  function makeWorkdayFileInput(opts: {
    files?: Array<{ name: string; size: number }>;
    mark?: string;
    itemCount: number;
  }): FieldRef {
    let items = opts.itemCount;
    const group = {
      querySelector: (sel: string) => (sel.includes("attachments-FileUpload") || sel.includes("select-files") ? {} : null),
      querySelectorAll: (sel: string) => (sel.includes("file-upload-item") ? Array.from({ length: items }, () => ({})) : []),
    };
    const el = makeEl("input", {
      type: "file",
      files: opts.files ?? [],
      closest: (sel: string) => (sel === "[role=group]" ? group : null),
    });
    if (opts.mark !== undefined) el.setAttribute("data-vani-file", opts.mark);
    (el as unknown as { setItemCount: (n: number) => void }).setItemCount = (n: number) => { items = n; };
    return {
      info: baseInfo({ kind: "file", label: "Cover Letter", required: true }),
      els: [el],
      widget: "native",
      manual: "",
    };
  }

  test("Workday cover-letter file input passes when files[0] matches or when cleared with matching data-vani-file and uploadItems > 0, and fails when item is removed", () => {
    const expected = { name: "Cover_Letter.pdf", size: 2048 };

    // Direct files[0] match passes both fileAttached and evaluateCoverGate
    const directRef = makeWorkdayFileInput({ files: [{ name: "Cover_Letter.pdf", size: 2048 }], itemCount: 0 });
    expect(fileAttached(directRef.els[0]!, expected)).toBe(true);
    expect(evaluateCoverGate([directRef], expected)).toBe("attached");

    // Workday clears input.files and renders file-upload-item
    const asyncRef = makeWorkdayFileInput({ files: [], mark: "Cover_Letter.pdf\t2048", itemCount: 1 });
    expect(fileAttached(asyncRef.els[0]!, expected)).toBe(true);
    expect(evaluateWrites([asyncRef], new WeakSet())).toEqual([{ label: "Cover Letter", held: true }]);
    expect(evaluateCoverGate([asyncRef], expected)).toBe("attached");

    // User removes the upload item -> uploadItems === 0 -> missing and readback held: false
    (asyncRef.els[0] as unknown as { setItemCount: (n: number) => void }).setItemCount(0);
    expect(fileAttached(asyncRef.els[0]!, expected)).toBe(false);
    expect(evaluateWrites([asyncRef], new WeakSet())).toEqual([{ label: "Cover Letter", held: false }]);
    expect(evaluateCoverGate([asyncRef], expected)).toBe("missing");

    // Mismatched file name or byte size fails evaluateCoverGate
    const wrongRef = makeWorkdayFileInput({ files: [], mark: "Resume.pdf\t2048", itemCount: 1 });
    expect(evaluateCoverGate([wrongRef], expected)).toBe("missing");
  });

  test("non-Workday fileAttached, evaluateWrites, and evaluateCoverGate reject hidden or empty previews and accept visible non-empty previews", () => {
    const expected = { name: "Cover_Letter.pdf", size: 2048 };
    const makeNonWorkdayRef = (previews: Array<{ text: string; attrs?: Record<string, string> }>): FieldRef => {
      const container: Record<string, unknown> = {
        nodeType: 1,
        localName: "div",
        parentElement: null,
        getAttribute: () => null,
        querySelectorAll(sel: string) {
          if (sel === "input[type='file']") return [el];
          if (sel.includes(".file-name")) return nodes;
          return [];
        },
      };
      const nodes = previews.map(spec => {
        const attrs: Record<string, string> = { class: "file-name", ...(spec.attrs ?? {}) };
        return {
          nodeType: 1,
          localName: "span",
          parentElement: container,
          textContent: spec.text,
          getAttribute: (k: string) => attrs[k] ?? null,
        };
      });
      const el = makeEl("input", {
        type: "file",
        files: [],
        parentElement: container,
        closest: (sel: string) => (sel.includes(".file-upload") ? container : null),
      });
      el.setAttribute("data-vani-file", "Cover_Letter.pdf\t2048");
      return {
        info: baseInfo({ kind: "file", label: "Cover Letter", required: true }),
        els: [el],
        widget: "native",
        manual: "",
      };
    };

    const hiddenRef = makeNonWorkdayRef([{ text: "Cover_Letter.pdf", attrs: { hidden: "" } }]);
    expect(fileAttached(hiddenRef.els[0]!, expected)).toBe(false);
    expect(evaluateWrites([hiddenRef], new WeakSet())).toEqual([{ label: "Cover Letter", held: false }]);
    expect(evaluateCoverGate([hiddenRef], expected)).toBe("missing");

    const placeholderRef = makeNonWorkdayRef([{ text: "No file chosen" }]);
    expect(fileAttached(placeholderRef.els[0]!, expected)).toBe(false);
    expect(evaluateWrites([placeholderRef], new WeakSet())).toEqual([{ label: "Cover Letter", held: false }]);
    expect(evaluateCoverGate([placeholderRef], expected)).toBe("missing");

    const visibleAfterHiddenRef = makeNonWorkdayRef([
      { text: "Stale.pdf", attrs: { style: "display: none" } },
      { text: "Cover_Letter.pdf" },
    ]);
    expect(fileAttached(visibleAfterHiddenRef.els[0]!, expected)).toBe(true);
    expect(evaluateWrites([visibleAfterHiddenRef], new WeakSet())).toEqual([{ label: "Cover Letter", held: true }]);
    expect(evaluateCoverGate([visibleAfterHiddenRef], expected)).toBe("attached");
  });

  test("drafted select, radio group, and ARIA choice fields use readRefValue and detect silent page resets", () => {
    // 1. Native <select>
    let selectedIndex = 1;
    const selectEl = makeEl("select", {
      multiple: false,
      options: [{ value: "", text: "Select..." }, { value: "yes", text: "Yes" }, { value: "no", text: "No" }],
      get selectedIndex() { return selectedIndex; },
      get value() { return selectedIndex === 1 ? "yes" : selectedIndex === 2 ? "no" : ""; },
    });
    selectEl.setAttribute("data-vani-draft", "1");
    selectEl.setAttribute(DRAFT_VALUE_ATTR, JSON.stringify(["Yes"]));
    const selectRef: FieldRef = {
      info: baseInfo({ kind: "select", label: "Work Authorization" }),
      els: [selectEl],
      widget: "native",
      manual: "",
    };
    expect(evaluateWrites([selectRef], new WeakSet())).toEqual([{ label: "Work Authorization", held: true }]);
    selectedIndex = 0; // silent ATS reset
    expect(evaluateWrites([selectRef], new WeakSet())).toEqual([{ label: "Work Authorization", held: false }]);

    // 2. Native radio group
    const r1 = makeEl("input", { type: "radio", checked: true, value: "Full-time", labels: [] });
    r1.setAttribute("aria-label", "Full-time");
    const r2 = makeEl("input", { type: "radio", checked: false, value: "Contract", labels: [] });
    r2.setAttribute("aria-label", "Contract");
    r1.setAttribute("data-vani-draft", "1");
    r1.setAttribute(DRAFT_VALUE_ATTR, JSON.stringify(["Full-time"]));
    const radioRef: FieldRef = {
      info: baseInfo({ kind: "radio", label: "Employment Type" }),
      els: [r1, r2],
      widget: "native",
      manual: "",
    };
    expect(evaluateWrites([radioRef], new WeakSet())).toEqual([{ label: "Employment Type", held: true }]);
    (r1 as unknown as { checked: boolean }).checked = false;
    expect(evaluateWrites([radioRef], new WeakSet())).toEqual([{ label: "Employment Type", held: false }]);
    // User switches selection to r2 -> tracked in userEdited -> held: true
    (r2 as unknown as { checked: boolean }).checked = true;
    expect(evaluateWrites([radioRef], new WeakSet([r2]))).toEqual([{ label: "Employment Type", held: true }]);

    // 3. ARIA radio group
    const a1 = makeEl("div", { textContent: "Remote" });
    a1.setAttribute("aria-label", "Remote");
    a1.setAttribute("aria-checked", "true");
    a1.setAttribute("data-vani-draft", "1");
    a1.setAttribute(DRAFT_VALUE_ATTR, JSON.stringify(["Remote"]));
    const a2 = makeEl("div", { textContent: "Onsite" });
    a2.setAttribute("aria-label", "Onsite");
    a2.setAttribute("aria-checked", "false");
    const ariaRef: FieldRef = {
      info: baseInfo({ kind: "radio", label: "Work Mode" }),
      els: [a1, a2],
      widget: "aria-radio",
      manual: "",
    };
    expect(evaluateWrites([ariaRef], new WeakSet())).toEqual([{ label: "Work Mode", held: true }]);
    a1.setAttribute("aria-checked", "false");
    a2.setAttribute("aria-checked", "true");
    expect(evaluateWrites([ariaRef], new WeakSet())).toEqual([{ label: "Work Mode", held: false }]);
  });

  test("user-edited drafted text, textarea, and contenteditable return held: true while preserving draftOffer EDITED_NOTE and savedForReview", () => {
    const ta = makeEl("textarea", { value: "Initial draft", maxLength: -1 });
    ta.setAttribute("data-vani-draft", "1");
    ta.setAttribute("data-vani-draft-text", "Initial draft");
    const taRef: FieldRef = {
      info: baseInfo({ kind: "textarea", label: "Why Acme?", value: ["Initial draft"], drafted: true, draftText: "Initial draft" }),
      els: [ta],
      widget: "native",
      manual: "",
    };

    // Untouched draft matches
    expect(evaluateWrites([taRef], new WeakSet())).toEqual([{ label: "Why Acme?", held: true }]);

    // Silent page reset without user edit fails readback
    (ta as unknown as { value: string }).value = "";
    expect(evaluateWrites([taRef], new WeakSet())).toEqual([{ label: "Why Acme?", held: false }]);

    // User edits the draft -> passes readback, keeps data-vani-draft="1" and data-vani-draft-text intact
    (ta as unknown as { value: string }).value = "My edited answer about Acme.";
    const edited = new WeakSet<Element>([ta]);
    expect(evaluateWrites([taRef], edited)).toEqual([{ label: "Why Acme?", held: true }]);
    expect(ta.getAttribute("data-vani-draft")).toBe("1");
    expect(ta.getAttribute("data-vani-draft-text")).toBe("Initial draft");

    // Suggest draftOffer still reports EDITED_NOTE and bank savedForReview stays true
    const offer = draftOffer(
      { ...taRef.info, value: ["My edited answer about Acme."], drafted: true, draftText: "Initial draft" },
      "",
      500,
    );
    expect(offer.note).toBe("You edited this draft. Nothing is replaced until you confirm.");
    expect(savedForReview({ kind: "textarea", drafted: true }, ["My edited answer about Acme."], false, false)).toBe(true);

    // Contenteditable edited via child node -> noteDraftUserEdit marks enclosing drafted host
    const ce = makeEl("div", { textContent: "Draft cover body" });
    ce.setAttribute("data-vani-draft", "1");
    ce.setAttribute("data-vani-draft-text", "Draft cover body");
    const child = makeEl("p", {
      textContent: "Edited cover body",
      closest: (sel: string) => (sel === "[data-vani-draft='1']" ? ce : null),
    });
    const ceRef: FieldRef = {
      info: baseInfo({ kind: "textarea", label: "Cover Letter Body" }),
      els: [ce],
      widget: "contenteditable",
      manual: "",
    };
    (ce as unknown as { textContent: string }).textContent = "Edited cover body";
    noteDraftUserEdit(child);
    expect(evaluateWrites([ceRef])).toEqual([{ label: "Cover Letter Body", held: true }]);

    // Re-writing via clearDraftUserEdit resets user-edited status so a later silent reset blocks again
    clearDraftUserEdit(ceRef);
    expect(evaluateWrites([ceRef])).toEqual([{ label: "Cover Letter Body", held: false }]);

    // insertDraft clears prior user-edited tracking when overwriting
    const textInput = makeEl("input", {
      type: "text",
      value: "User text",
      maxLength: -1,
      focus: () => {},
      blur: () => {},
      dispatchEvent: () => true,
      ownerDocument: { defaultView: { Event: class { constructor(public type: string) {} }, HTMLInputElement: Object } },
    });
    const textRef: FieldRef = {
      info: baseInfo({ kind: "text", label: "Short Answer" }),
      els: [textInput],
      widget: "native",
      manual: "",
    };
    noteDraftUserEdit(textInput);
    const out = insertDraft(textRef, "Fresh draft", { overwrite: true });
    expect(out.filled).toBe(true);
    expect(evaluateWrites([textRef])).toEqual([{ label: "Short Answer", held: true }]);
    (textInput as unknown as { value: string }).value = "";
    expect(evaluateWrites([textRef])).toEqual([{ label: "Short Answer", held: false }]);
  });
});

describe("observeSubmitConfirmation polls every scoped document against its baseline (integ3/ext3)", () => {
  class NoopMO {
    observe(): void {}
    disconnect(): void {}
  }
  const docWith = (get: () => string): Document => ({ body: { get innerText() { return get(); } }, querySelectorAll: () => [] }) as unknown as Document;
  const opts = (doc: Document, timeoutMs: number) => ({
    docs: [doc],
    startHref: "https://jobs.example/acme/apply",
    href: () => "https://jobs.example/acme/apply",
    timeoutMs,
    pollMs: 10,
    MutationObserver: NoopMO as unknown as typeof MutationObserver,
  });

  test("a form that already shows one phrase confirms when a second appears with no mutation record", async () => {
    let text = "Once your application has been submitted we will email you.";
    const obs = observeSubmitConfirmation(opts(docWith(() => text), 200));
    text += " Thank you for your application!";
    expect(await obs.wait()).toBe(true);
  });

  test("a confirmation that replaces the pre-existing phrase confirms with no mutation record", async () => {
    let text = "Once your application has been submitted we will email you.";
    const obs = observeSubmitConfirmation(opts(docWith(() => text), 200));
    text = "Thank you for your application!";
    expect(await obs.wait()).toBe(true);
  });

  test("the same pre-existing phrase re-rendered never confirms", async () => {
    let text = "Once your application has been submitted we will email you.";
    const obs = observeSubmitConfirmation(opts(docWith(() => text), 60));
    text = "Once your application has been submitted we will email you. Please check the phone field.";
    expect(await obs.wait()).toBe(false);
  });

  test("an empty or bodiless document never confirms", async () => {
    const bare = { body: null, querySelectorAll: () => [] } as unknown as Document;
    expect(await observeSubmitConfirmation(opts(bare, 40)).wait()).toBe(false);
    expect(await observeSubmitConfirmation(opts(docWith(() => ""), 40)).wait()).toBe(false);
  });
});

describe("confirmation traversal pruning and coalescing", () => {
  interface BenchNode {
    nodeType: number;
    tagName?: string;
    textContent: string;
    childNodes: BenchNode[];
    parentElement: BenchNode | null;
    parentNode: BenchNode | null;
    ownerDocument: { defaultView: { getComputedStyle: (el: BenchNode) => Record<string, string> } };
    hasAttribute: (k: string) => boolean;
    getAttribute: (k: string) => string | null;
    contains?: (other: BenchNode) => boolean;
  }

  function makeTreeHarness() {
    const queried = new Map<BenchNode, number>();
    let totalStyleCalls = 0;
    const styles = new Map<BenchNode, Record<string, string>>();
    const view = {
      getComputedStyle(el: BenchNode) {
        totalStyleCalls++;
        queried.set(el, (queried.get(el) ?? 0) + 1);
        return styles.get(el) ?? { display: "block", visibility: "visible" };
      },
    };
    const ownerDocument = { defaultView: view };
    const makeEl = (
      tagName: string,
      parent: BenchNode | null,
      opts: { attrs?: Record<string, string>; style?: Record<string, string> } = {},
    ): BenchNode => {
      const attrs = opts.attrs ?? {};
      const node: BenchNode = {
        nodeType: 1,
        tagName,
        textContent: "",
        childNodes: [],
        parentElement: parent,
        parentNode: parent,
        ownerDocument,
        hasAttribute: (k: string) => k in attrs,
        getAttribute: (k: string) => attrs[k] ?? null,
      };
      if (opts.style) styles.set(node, opts.style);
      if (parent) parent.childNodes.push(node);
      return node;
    };
    const makeText = (text: string, parent: BenchNode): BenchNode => {
      const node: BenchNode = {
        nodeType: 3,
        textContent: text,
        childNodes: [],
        parentElement: parent,
        parentNode: parent,
        ownerDocument,
        hasAttribute: () => false,
        getAttribute: () => null,
      };
      parent.childNodes.push(node);
      return node;
    };
    const attachContains = (root: BenchNode): void => {
      const set = new Set<BenchNode>();
      const add = (n: BenchNode): void => {
        set.add(n);
        for (const c of n.childNodes) add(c);
      };
      add(root);
      root.contains = (other: BenchNode) => set.has(other);
    };
    return {
      view,
      queried,
      getTotalStyleCalls: () => totalStyleCalls,
      resetCounts: () => { totalStyleCalls = 0; queried.clear(); },
      makeEl,
      makeText,
      attachContains,
    };
  }

  test("hasConfirmationInDom calls getComputedStyle at most once per visited element on nested trees", () => {
    const h = makeTreeHarness();
    const html = h.makeEl("HTML", null);
    const body = h.makeEl("BODY", html);
    const elements: BenchNode[] = [html, body];
    let cur = body;
    for (let depth = 0; depth < 20; depth++) {
      const next = h.makeEl("DIV", cur);
      elements.push(next);
      h.makeText(`level ${depth}`, next);
      cur = next;
    }
    h.attachContains(body);
    const doc = { body, documentElement: html, defaultView: h.view, querySelectorAll: () => [] } as unknown as Document;

    expect(hasConfirmationInDom(doc)).toBe(false);
    expect(h.getTotalStyleCalls()).toBe(elements.length);
    for (const el of elements) {
      expect(h.queried.get(el)).toBe(1);
    }
  });

  test("hasConfirmationInDom prunes hidden subtrees without querying descendants", () => {
    const h = makeTreeHarness();
    const html = h.makeEl("HTML", null);
    const body = h.makeEl("BODY", html);

    const hiddenByDisplay = h.makeEl("DIV", body, { style: { display: "none" } });
    const deepA = h.makeEl("DIV", hiddenByDisplay);
    const deepB = h.makeEl("SPAN", deepA);
    h.makeText("Thank you for your application!", deepB);

    const hiddenByAttr = h.makeEl("DIV", body, { attrs: { hidden: "" } });
    const deepC = h.makeEl("P", hiddenByAttr);
    h.makeText("Your application has been submitted.", deepC);

    const visible = h.makeEl("P", body);
    h.makeText("Still editing the form.", visible);

    h.attachContains(body);
    const doc = { body, documentElement: html, defaultView: h.view, querySelectorAll: () => [] } as unknown as Document;

    expect(hasConfirmationInDom(doc)).toBe(false);
    expect(h.queried.get(hiddenByDisplay)).toBe(1);
    expect(h.queried.get(deepA)).toBeUndefined();
    expect(h.queried.get(deepB)).toBeUndefined();
    expect(h.queried.get(deepC)).toBeUndefined();
    expect(h.queried.get(visible)).toBe(1);
  });

  test("hasConfirmationInDom skips redundant live-region walks inside doc.body when uncapped, but still checks outside or capped regions", () => {
    const h = makeTreeHarness();
    const html = h.makeEl("HTML", null);
    const body = h.makeEl("BODY", html);
    const inBodyLive = h.makeEl("DIV", body, { attrs: { role: "status" } });
    const inBodyChild = h.makeEl("SPAN", inBodyLive);
    h.makeText("Saving draft...", inBodyChild);
    h.attachContains(body);

    const doc = {
      body,
      documentElement: html,
      defaultView: h.view,
      querySelectorAll: (sel: string) => (sel.includes('role="status"') ? [inBodyLive] : []),
    } as unknown as Document;

    expect(hasConfirmationInDom(doc)).toBe(false);
    // Live region inside doc.body was visited once during body walk and NOT re-walked.
    expect(h.queried.get(inBodyLive)).toBe(1);
    expect(h.queried.get(inBodyChild)).toBe(1);

    // Live region outside doc.body (sibling under <html>) is still inspected and confirms.
    const outsideLive = h.makeEl("DIV", html, { attrs: { role: "alert" } });
    h.makeText("Thank you for your application!", outsideLive);
    const docWithOutside = {
      body,
      documentElement: html,
      defaultView: h.view,
      querySelectorAll: (sel: string) => (sel.includes('role="alert"') ? [inBodyLive, outsideLive] : []),
    } as unknown as Document;
    expect(hasConfirmationInDom(docWithOutside)).toBe(true);

    // When doc.body exceeds MAX_RENDERED_NODES (10,000), a live region past the cap is still checked.
    const hCap = makeTreeHarness();
    const capHtml = hCap.makeEl("HTML", null);
    const capBody = hCap.makeEl("BODY", capHtml);
    for (let i = 0; i < 10_005; i++) {
      hCap.makeEl("SPAN", capBody);
    }
    const lateLive = hCap.makeEl("DIV", capBody, { attrs: { role: "status" } });
    hCap.makeText("Your application has been submitted.", lateLive);
    hCap.attachContains(capBody);
    const cappedDoc = {
      body: capBody,
      documentElement: capHtml,
      defaultView: hCap.view,
      querySelectorAll: (sel: string) => (sel.includes('role="status"') ? [lateLive] : []),
    } as unknown as Document;
    expect(hasConfirmationInDom(cappedDoc)).toBe(true);
  });

  test("observeSubmitConfirmation scans doc.body once per poll tick when a baseline exists", async () => {
    const h = makeTreeHarness();
    const html = h.makeEl("HTML", null);
    const body = h.makeEl("BODY", html);
    const note = h.makeEl("P", body);
    h.makeText("Once your application has been submitted we will email you.", note);
    h.attachContains(body);
    const doc = { body, documentElement: html, defaultView: h.view, querySelectorAll: () => [] } as unknown as Document;

    class NoopMO {
      observe(): void {}
      disconnect(): void {}
    }

    const obs = observeSubmitConfirmation({
      docs: [doc],
      startHref: "https://jobs.example/acme/apply",
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 75,
      pollMs: 30,
      MutationObserver: NoopMO as unknown as typeof MutationObserver,
    });
    // Baseline scan touched html, body, note once each (3 calls).
    expect(h.getTotalStyleCalls()).toBe(3);
    h.resetCounts();

    expect(await obs.wait()).toBe(false);
    // Initial check + 2 poll ticks + final timeout check = 4 scans max (<= 4 * 3 = 12 calls),
    // never doubled by a second body walk inside isNew().
    expect(h.getTotalStyleCalls()).toBeLessThanOrEqual(15);
    expect(h.getTotalStyleCalls() % 3).toBe(0);
  });

  test("waitForConfirmation and post-redirect waitForSubmitConfirmation coalesce burst MutationObserver deliveries", async () => {
    // 1. waitForConfirmation coalescing + final timeout check
    let wfcCb: (() => void) | undefined;
    let wfcScans = 0;
    let wfcText = "Submitting...";
    const g = globalThis as Record<string, unknown>;
    const savedMO = g.MutationObserver;
    g.MutationObserver = class {
      constructor(fn: () => void) { wfcCb = fn; }
      observe() {}
      disconnect() {}
    };
    try {
      const body = {
        get innerText() { return wfcText; },
      };
      const doc = {
        body,
        documentElement: body,
        querySelectorAll: () => { wfcScans++; return []; },
      } as unknown as Document;
      const p = waitForConfirmation(doc, 250);
      expect(wfcScans).toBe(1); // initial synchronous check

      // Fire 20 synchronous mutation bursts; they must coalesce into a single scan.
      for (let i = 0; i < 20; i++) wfcCb?.();
      expect(wfcScans).toBe(1);

      await new Promise(r => setTimeout(r, 55));
      expect(wfcScans).toBe(2); // exactly one coalesced scan ran

      // Confirm on next coalesced delivery (body confirms before live-region query).
      wfcText = "Thank you for your application!";
      for (let i = 0; i < 10; i++) wfcCb?.();
      expect(await p).toBe(true);
      expect(wfcScans).toBe(2);
    } finally {
      g.MutationObserver = savedMO;
    }

    // 2. Post-redirect waitForSubmitConfirmation coalescing + late mutation before timeout
    let postCb: (() => void) | undefined;
    let postScans = 0;
    let postText = "Loading confirmation...";
    class BurstMO {
      constructor(fn: () => void) { postCb = fn; }
      observe() {}
      disconnect() {}
    }
    const postDoc = {
      body: {
        get innerText() { return postText; },
      },
      querySelectorAll: (sel: string) => {
        if (sel.includes('role="status"')) postScans++;
        return [];
      },
    } as unknown as Document;

    const pending = waitForSubmitConfirmation({
      doc: postDoc,
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 90,
      pollMs: 0,
      MutationObserver: BurstMO as unknown as typeof MutationObserver,
    });
    expect(postScans).toBe(1);

    // Burst 15 callbacks synchronously -> 1 coalesced scan after ~32ms.
    for (let i = 0; i < 15; i++) postCb?.();
    expect(postScans).toBe(1);
    await new Promise(r => setTimeout(r, 55));
    expect(postScans).toBe(2);

    // Late mutation arrives inside the remaining <35ms before timeout -> final synchronous check confirms.
    postText = "Application received";
    postCb?.();
    expect(await pending).toBe(true);
  });
});

describe("confirmation traversal parity with an ancestor-walk oracle", () => {
  // Oracle: main's pre-#500 rule, written plainly. A text node counts when every element from its parent up to the
  // root is rendered; body text is joined with spaces; a live region counts when it and its ancestors are rendered.
  interface N { nodeType: number; tagName?: string; textContent: string; childNodes: N[]; parentElement: N | null; parentNode: N | null; ownerDocument: unknown; hasAttribute(k: string): boolean; getAttribute(k: string): string | null; contains?(o: N): boolean; hide?: "display" | "hidden" | "aria" | "template" }
  function seeded(seed: number): () => number {
    let s = seed >>> 0;
    return () => { s = (s * 1664525 + 1013904223) >>> 0; return s / 2 ** 32; };
  }
  function build(seed: number) {
    const rnd = seeded(seed);
    const style = (el: N) => ({ display: el.hide === "display" ? "none" : "block", visibility: el.hide === "hidden" ? "hidden" : "visible" });
    const view = { getComputedStyle: (el: N) => style(el) };
    const ownerDocument = { defaultView: view };
    const mk = (tag: string, parent: N | null): N => {
      const n: N = { nodeType: 1, tagName: tag, textContent: "", childNodes: [], parentElement: parent, parentNode: parent, ownerDocument,
        hasAttribute: k => k === "hidden" && n.hide === "hidden-attr" as never, getAttribute: k => (k === "aria-hidden" && n.hide === "aria" ? "true" : k === "role" ? (n as { role?: string }).role ?? null : null) };
      if (parent) parent.childNodes.push(n);
      return n;
    };
    const html = mk("HTML", null);
    const body = mk("BODY", html);
    const all: N[] = [body];
    const live: N[] = [];
    const phrases = ["Thank you for your application", "Your application has been submitted", "Saving draft", "Next step"];
    for (let i = 0; i < 120; i++) {
      const parent = all[Math.floor(rnd() * all.length)]!;
      const el = mk(rnd() < 0.05 ? "TEMPLATE" : "DIV", parent);
      const r = rnd();
      el.hide = r < 0.08 ? "display" : r < 0.14 ? "hidden" : r < 0.18 ? "aria" : undefined;
      if (rnd() < 0.08) { (el as { role?: string }).role = "status"; live.push(el); }
      all.push(el);
      if (rnd() < 0.15) {
        const t: N = { nodeType: 3, textContent: phrases[Math.floor(rnd() * phrases.length)]!, childNodes: [], parentElement: el, parentNode: el, ownerDocument, hasAttribute: () => false, getAttribute: () => null };
        el.childNodes.push(t);
      }
    }
    if (rnd() < 0.3) { const out = mk("DIV", html); (out as { role?: string }).role = "status"; live.push(out); out.childNodes.push({ nodeType: 3, textContent: "Thank you for your application", childNodes: [], parentElement: out, parentNode: out, ownerDocument, hasAttribute: () => false, getAttribute: () => null }); }
    const inBody = new Set<N>();
    const addAll = (n: N): void => { inBody.add(n); for (const c of n.childNodes) addAll(c); };
    addAll(body);
    body.contains = o => inBody.has(o);
    const doc = { body, documentElement: html, defaultView: view, querySelectorAll: () => live } as unknown as Document;
    const shown = (el: N | null): boolean => {
      for (let n = el; n; n = n.parentElement) {
        if (n.tagName === "TEMPLATE" || n.hide === "aria") return false;
        const cs = style(n);
        if (cs.display === "none" || cs.visibility === "hidden") return false;
      }
      return true;
    };
    const textOf = (root: N): string => {
      const out: string[] = [];
      const walk = (n: N): void => { if (n.nodeType === 3) { if (shown(n.parentElement)) out.push(n.textContent); return; } if (!shown(n)) return; for (const c of n.childNodes) walk(c); };
      walk(root);
      return out.join(" ").replace(/\s+/g, " ").trim();
    };
    const oracle = looksConfirmed(textOf(body)) || live.some(r => shown(r) && looksConfirmed(textOf(r)));
    return { doc, oracle };
  }

  test("hasConfirmationInDom agrees with the oracle on 400 random trees with hidden subtrees and live regions", () => {
    let positives = 0;
    for (let seed = 1; seed <= 400; seed++) {
      const { doc, oracle } = build(seed);
      if (oracle) positives++;
      expect([seed, hasConfirmationInDom(doc)]).toEqual([seed, oracle]);
    }
    // Both outcomes are exercised, so agreement is not a constant.
    expect(positives).toBeGreaterThan(20);
    expect(positives).toBeLessThan(380);
  });
});

describe("confirmation detail (via and ms) and submitThisPage telemetry", () => {
  function makeDoc(initialText: string) {
    const textNode = { nodeType: 3, textContent: initialText, childNodes: [] as unknown[], parentElement: null as unknown, parentNode: null as unknown, hasAttribute: () => false, getAttribute: () => null };
    const body = { nodeType: 1, tagName: "BODY", textContent: initialText, childNodes: [textNode], parentElement: null, parentNode: null, hasAttribute: () => false, getAttribute: () => null, contains: () => true };
    textNode.parentElement = body;
    textNode.parentNode = body;
    const win = { getComputedStyle: () => ({ display: "block", visibility: "visible" }) } as unknown as Window;
    const doc = { body, documentElement: body, defaultView: win, querySelectorAll: () => [] } as unknown as Document;
    (body as unknown as { ownerDocument: Document }).ownerDocument = doc;
    (textNode as unknown as { ownerDocument: Document }).ownerDocument = doc;
    return { doc, win, setText: (t: string) => { textNode.textContent = t; body.textContent = t; } };
  }

  test("observeSubmitConfirmation.waitDetail reports via='url', 'poll', 'dom', and 'none' with elapsed ms", async () => {
    // 1. URL transition -> via: "url"
    const m1 = makeDoc("Application form");
    let currentHref = "https://jobs.example/apply";
    const obsUrl = observeSubmitConfirmation({ docs: [m1.doc], win: m1.win, startHref: currentHref, href: () => currentHref, timeoutMs: 200 });
    setTimeout(() => { currentHref = "https://jobs.example/apply/thank-you"; }, 10);
    const urlRes = await obsUrl.waitDetail();
    expect(urlRes.confirmed).toBe(true);
    expect(urlRes.via).toBe("url");
    expect(urlRes.ms).toBeGreaterThanOrEqual(0);

    // 2. Poll transition without MutationObserver -> via: "poll"
    const m2 = makeDoc("Application form");
    const obsPoll = observeSubmitConfirmation({ docs: [m2.doc], win: m2.win, startHref: "https://jobs.example/apply", href: () => "https://jobs.example/apply", timeoutMs: 300 });
    setTimeout(() => { m2.setText("Thank you for your application"); }, 10);
    const pollRes = await obsPoll.waitDetail();
    expect(pollRes.confirmed).toBe(true);
    expect(pollRes.via).toBe("poll");
    expect(pollRes.ms).toBeGreaterThanOrEqual(0);

    // 3. No confirmation -> via: "none"
    const m3 = makeDoc("Application form");
    const obsNone = observeSubmitConfirmation({ docs: [m3.doc], win: m3.win, startHref: "https://jobs.example/apply", href: () => "https://jobs.example/apply", timeoutMs: 30 });
    const noneRes = await obsNone.waitDetail();
    expect(noneRes.confirmed).toBe(false);
    expect(noneRes.via).toBe("none");
    expect(noneRes.ms).toBeGreaterThanOrEqual(0);

    // 4. Post-redirect immediate DOM confirmation -> via: "dom"
    const m4 = makeDoc("Thank you for your application");
    const domRes = await waitForSubmitConfirmationDetail({
      doc: m4.doc,
      win: m4.win,
      href: () => "https://jobs.example/apply",
      timeoutMs: 100,
    });
    expect(domRes.confirmed).toBe(true);
    expect(domRes.via).toBe("dom");
    expect(domRes.ms).toBeGreaterThanOrEqual(0);
  });

  test("submitThisPage sends submitReport asynchronously without awaiting native writes or duplicating manual onSubmit", () => {
    const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
    const start = content.indexOf("async function submitThisPage");
    const end = content.indexOf("if (!window.__vaniApply", start);
    const submitFn = content.slice(start, end);
    expect(submitFn).toContain('stage: "gate"');
    expect(submitFn).toContain('stage: "abort"');
    expect(submitFn).toContain('stage: "click"');
    expect(submitFn).toContain('stage: "confirm"');
    expect(submitFn).toContain("hashAttemptId");
    expect(submitFn).toContain("data-vani-suppress-applied");
    expect(submitFn).not.toContain("await sendSubmitReport");
    expect(submitFn).not.toContain('reportStep("submit"');
  });
});
