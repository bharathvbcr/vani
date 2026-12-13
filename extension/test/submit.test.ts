import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  MAX_SUBMIT_RECORDS,
  SUBMIT_CONFIRM_TIMEOUT_MS,
  SUBMIT_PENDING_TTL_MS,
  SUBMIT_REDIRECT_WAIT_MS,
  SUBMIT_SETTLED_TTL_MS,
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
} from "../src/submit";
import { isFinalSubmit } from "../src/applied";
import { savedForReview } from "../src/bank";
import { type FieldRef, byFill } from "../src/extract";
import { insertDraft } from "../src/fill";
import { FRAME_REPLY_MS, releaseFillClaim, tryClaimFill } from "../src/frames";
import { collectSameOriginDocuments, confirmedInDocuments, visibleText } from "../src/iframes";
import {
  DRAFT_VALUE_ATTR,
  clearDraftUserEdit,
  evaluateCoverGate,
  evaluateWrites,
  fileAttached,
  noteDraftUserEdit,
} from "../src/readback";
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
  test("begin records pending, blocks duplicates, confirm settles, and unconfirmed stays locked until cleared or expired", async () => {
    let clock = 1_000_000;
    let persisted: Record<string, SubmitRecord> = {};
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t1 = createSubmitTracker({ now: () => clock, store });

    const b1 = await t1.begin(5, "https://a.example/apply", "https://a.example/job/1");
    expect(b1.ok).toBe(true);
    if (!b1.ok) throw new Error("expected ok");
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
    expect(rec?.attemptId).toBe(b1.attemptId);
    expect(rec?.url).toBe("https://a.example/apply");

    // Confirmation atomically transitions pending -> confirmed and clears active lock.
    const confirmed = await t2.confirm(b1.attemptId, { tabId: 5 });
    expect(confirmed?.url).toBe("https://a.example/apply");
    expect(confirmed?.status).toBe("confirmed");
    expect(await t2.get(5)).toBeNull();
    expect((await t2.getAttempt(b1.attemptId))?.status).toBe("confirmed");

    // Unconfirmed blocks duplicate clicks with code "unconfirmed" and expires until cleared or TTL expires.
    const b2 = await t2.begin(5, "https://a.example/apply");
    expect(b2.ok).toBe(true);
    if (!b2.ok) throw new Error("expected ok");
    await t2.markUnconfirmed(b2.attemptId, { tabId: 5 });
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
    const b3 = await t3.begin(5, "https://a.example/apply");
    expect(b3.ok).toBe(true);
    if (!b3.ok) throw new Error("expected ok");
    await t3.clearTab(5);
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

  test("writing newer unconfirmed records does not evict an active pending record", async () => {
    let clock = 10_000;
    const t = createSubmitTracker({ now: () => ++clock });
    expect((await t.begin(1, "https://a.example/pending")).ok).toBe(true);
    for (let i = 2; i <= MAX_SUBMIT_RECORDS + 1; i++) {
      const b = await t.begin(i, `https://a.example/u/${i}`);
      if (b.ok) await t.markUnconfirmed(b.attemptId, { tabId: i });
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
    if (!b1.ok) throw new Error("expected ok");
    expect(await t.clear(b1.attemptId, { tabId: 7 })).toBeNull();
    expect((await t.get(7))?.status).toBe("pending");
    expect((await t.begin(7, "https://a.example/apply")).ok).toBe(false);
    await t.markUnconfirmed(b1.attemptId, { tabId: 7 });
    expect((await t.clear(b1.attemptId, { tabId: 7 }))?.status).toBe("cleared");
    expect(await t.get(7)).toBeNull();
    clock += 1;
    // A navigation or tab close still clears a pending record via clearTab.
    expect((await t.begin(7, "https://a.example/apply")).ok).toBe(true);
    await t.clearTab(7);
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
    if (!b.ok) throw new Error("expected ok");
    // The store never saw the record, but the worker must not admit a second submit.
    expect((await t.begin(3, "https://a.example/apply")).ok).toBe(false);
    failSave = false;
    await t.markUnconfirmed(b.attemptId, { tabId: 3 });
    expect(persisted[b.attemptId]?.status).toBe("unconfirmed");
  });

  test("stores optional frameId, origin, and postingKey and ignores legacy records without attemptId", async () => {
    const clock = 10_000;
    let persisted: Record<string, SubmitRecord> = {};
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t = createSubmitTracker({ now: () => clock, store });

    // New record stores frameId, origin, and postingKey and preserves them across markUnconfirmed.
    const b = await t.begin(12, "https://embed.ats.example/apply", "https://careers.acme.com/job/1", {
      frameId: 4,
      origin: "https://embed.ats.example",
      postingKey: "gh:acme:1",
    });
    expect(b.ok).toBe(true);
    if (!b.ok) throw new Error("expected ok");
    const live = await t.get(12);
    expect(live?.frameId).toBe(4);
    expect(live?.origin).toBe("https://embed.ats.example");
    expect(live?.postingKey).toBe("gh:acme:1");

    await t.markUnconfirmed(b.attemptId, { tabId: 12 });
    const unconfirmed = await t.get(12);
    expect(unconfirmed?.status).toBe("unconfirmed");
    expect(unconfirmed?.frameId).toBe(4);
    expect(unconfirmed?.origin).toBe("https://embed.ats.example");
    expect(unconfirmed?.postingKey).toBe("gh:acme:1");
  });

  test("separates redirect waitUntil from lock expires and records submitting frameId", async () => {
    let clock = 50_000;
    const t = createSubmitTracker({ now: () => clock });
    expect(SUBMIT_REDIRECT_WAIT_MS).toBeLessThan(SUBMIT_PENDING_TTL_MS);
    const b = await t.begin(9, "https://boards.greenhouse.io/acme/jobs/1", "https://acme.example/careers", { frameId: 4 });
    expect(b.ok).toBe(true);
    if (!b.ok) throw new Error("expected ok");
    const rec = await t.get(9);
    expect(rec?.status).toBe("pending");
    expect(rec?.frameId).toBe(4);
    expect(rec?.waitUntil).toBe(clock + SUBMIT_REDIRECT_WAIT_MS);
    expect(rec?.expires).toBe(clock + SUBMIT_PENDING_TTL_MS);

    // Past the redirect wait window, the pending record is still live so checkPostRedirectConfirm can transition it.
    clock += SUBMIT_REDIRECT_WAIT_MS + 1;
    const stillLive = await t.get(9);
    expect(stillLive?.status).toBe("pending");
    expect(stillLive?.frameId).toBe(4);

    // Transitioning to unconfirmed grants a fresh lock TTL and preserves frameId.
    await t.markUnconfirmed(b.attemptId, { tabId: 9 });
    const unconfirmed = await t.get(9);
    expect(unconfirmed?.status).toBe("unconfirmed");
    expect(unconfirmed?.frameId).toBe(4);
    expect(unconfirmed?.waitUntil).toBeUndefined();
    expect(unconfirmed?.expires).toBe(clock + SUBMIT_PENDING_TTL_MS);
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
  let attemptSeq = 0;
  let submitBeginReply: () => Promise<unknown> | unknown = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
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
      observe(target?: unknown): void { if (target === page.doc.body) moCallbacks.add(this.cb); }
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
    submitBeginReply = () => new Promise(resolve => { releaseBegin = () => resolve({ ok: true, attemptId: `att-${++attemptSeq}` }); });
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
    submitBeginReply = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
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
      return { ok: true, attemptId: `att-${++attemptSeq}` };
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
      return { ok: true, attemptId: `att-${++attemptSeq}` };
    };
    const navRes = await callSubmitPage();
    expect(navRes.sent).toBe(false);
    expect(navRes.code).toBe("controls");
    expect(clickCount).toBe(0);
    expect(sent.some(m => m.type === "submitClear" && m.abort === true)).toBe(true);

    page.view.location.href = origHref;
    submitBeginReply = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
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
    submitBeginReply = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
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
      submitBeginReply = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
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
      submitBeginReply = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
    }
  });

  test("retains local submitInFlight and submitUnconfirmed fallback guards when background messaging fails", async () => {
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;
    submitButton.isConnected = true;
    submitBeginReply = () => Promise.reject(new Error("worker unavailable"));
    onButtonClick = () => {
      bodyText = "Validation error";
      for (const cb of [...moCallbacks]) cb();
    };
    try {
      const first = await callSubmitPage();
      expect(first.sent).toBe(false);
      expect(first.code).toBe("unconfirmed");
      expect(clickCount).toBe(1);

      // Local submitUnconfirmed blocks duplicate clicks even when background messaging is unavailable.
      const dup = await callSubmitPage();
      expect(dup.sent).toBe(false);
      expect(dup.code).toBe("unconfirmed");
      expect(clickCount).toBe(1);

      // Trusted edit clears local fallback lock.
      for (const fn of page.docListeners.input ?? []) fn({ type: "input", isTrusted: true, target: {}, composedPath: () => [] });
      onButtonClick = () => {
        bodyText = "Thank you for your application!";
        for (const cb of [...moCallbacks]) cb();
      };
      const retry = await callSubmitPage();
      expect(retry).toEqual({ sent: true });
      expect(clickCount).toBe(2);
      // Let onLiveInput's debounced rescan timer settle before afterAll restores globals.
      await new Promise(r => setTimeout(r, 500));
    } finally {
      submitBeginReply = () => ({ ok: true, attemptId: `att-${++attemptSeq}` });
    }
  }, 15_000);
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

describe("attempt-keyed submit state machine invariants", () => {
  test("valid state edges, terminal immutability, settled TTL retention, and cross-frame abort isolation", async () => {
    let clock = 100_000;
    let persisted: Record<string, SubmitRecord> = {};
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t = createSubmitTracker({ now: () => clock, store });

    // 1) pending -> confirmed is terminal; duplicate confirm or late markUnconfirmed/abort/clear are rejected.
    const b1 = await t.begin(10, "https://boards.greenhouse.io/acme/jobs/42", undefined, {
      frameId: 4,
      origin: "https://boards.greenhouse.io",
      postingKey: "gh:acme:42",
      documentId: "doc-1",
    });
    expect(b1.ok).toBe(true);
    if (!b1.ok) throw new Error("expected ok");

    // Wrong frameId cannot abort an active pending attempt.
    expect(await t.abort(b1.attemptId, { tabId: 10, frameId: 9 })).toBeNull();
    expect((await t.get(10))?.status).toBe("pending");

    // Plain clear cannot clear a pending attempt (only unconfirmed -> cleared is valid).
    expect(await t.clear(b1.attemptId, { tabId: 10 })).toBeNull();
    expect((await t.get(10))?.status).toBe("pending");

    const c1 = await t.confirm(b1.attemptId, { tabId: 10 });
    expect(c1?.status).toBe("confirmed");
    expect(c1?.documentId).toBe("doc-1");
    expect(await t.get(10)).toBeNull();
    // Duplicate confirm and late mutations against terminal confirmed record return null.
    expect(await t.confirm(b1.attemptId, { tabId: 10 })).toBeNull();
    expect(await t.markUnconfirmed(b1.attemptId, { tabId: 10 })).toBeNull();
    expect(await t.abort(b1.attemptId, { tabId: 10, frameId: 4 })).toBeNull();
    expect(await t.clear(b1.attemptId, { tabId: 10 })).toBeNull();
    expect((await t.getAttempt(b1.attemptId))?.status).toBe("confirmed");

    // 2) pending -> aborted is terminal and rejects later confirm/markUnconfirmed.
    const b2 = await t.begin(10, "https://boards.greenhouse.io/acme/jobs/42", undefined, { frameId: 4 });
    if (!b2.ok) throw new Error("expected ok");
    expect((await t.abort(b2.attemptId, { tabId: 10, frameId: 4 }))?.status).toBe("aborted");
    expect(await t.confirm(b2.attemptId, { tabId: 10 })).toBeNull();
    expect(await t.markUnconfirmed(b2.attemptId, { tabId: 10 })).toBeNull();

    // 3) pending -> unconfirmed -> cleared is terminal and rejects later confirm/markUnconfirmed.
    const b3 = await t.begin(10, "https://boards.greenhouse.io/acme/jobs/42", undefined, { frameId: 4 });
    if (!b3.ok) throw new Error("expected ok");
    expect((await t.markUnconfirmed(b3.attemptId, { tabId: 10 }))?.status).toBe("unconfirmed");
    expect((await t.clear(b3.attemptId, { tabId: 10 }))?.status).toBe("cleared");
    expect(await t.confirm(b3.attemptId, { tabId: 10 })).toBeNull();
    expect(await t.markUnconfirmed(b3.attemptId, { tabId: 10 })).toBeNull();

    // 4) Settled records expire after SUBMIT_SETTLED_TTL_MS.
    clock += SUBMIT_SETTLED_TTL_MS + 1;
    expect(await t.getAttempt(b1.attemptId)).toBeNull();
    expect(await t.getAttempt(b2.attemptId)).toBeNull();
    expect(await t.getAttempt(b3.attemptId)).toBeNull();
  });

  test("settled records are evicted before unconfirmed and pending records under MAX_SUBMIT_RECORDS", async () => {
    let clock = 50_000;
    const t = createSubmitTracker({ now: () => ++clock });
    const p = await t.begin(1, "https://a.example/pending");
    if (!p.ok) throw new Error("expected ok");
    const u = await t.begin(2, "https://a.example/unconfirmed");
    if (!u.ok) throw new Error("expected ok");
    await t.markUnconfirmed(u.attemptId, { tabId: 2 });

    const settledIds: string[] = [];
    for (let i = 0; i < MAX_SUBMIT_RECORDS + 5; i++) {
      const b = await t.begin(100 + i, `https://a.example/s/${i}`);
      if (!b.ok) throw new Error("expected ok");
      await t.confirm(b.attemptId, { tabId: 100 + i });
      settledIds.push(b.attemptId);
    }
    // Active pending and unconfirmed records survive eviction while oldest settled records are dropped.
    expect((await t.get(1))?.attemptId).toBe(p.attemptId);
    expect((await t.get(2))?.attemptId).toBe(u.attemptId);
    expect(await t.getAttempt(settledIds[0]!)).toBeNull();
    expect((await t.getAttempt(settledIds[settledIds.length - 1]!))?.status).toBe("confirmed");
  });

  test("hidden same-origin child iframes are excluded from collectSameOriginDocuments and waitForSubmitConfirmation", async () => {
    const mkFrame = (
      text: string,
      opts: { hidden?: boolean; className?: string; style?: Record<string, string>; computed?: Record<string, string>; ancestorHidden?: boolean } = {},
    ) => {
      const parent = opts.ancestorHidden
        ? {
            nodeType: 1,
            hidden: true,
            style: { display: "none" },
            hasAttribute: (k: string) => k === "hidden",
            getAttribute: () => null,
            parentElement: null,
            classList: { contains: () => false },
          }
        : null;
      const frameEl = {
        nodeType: 1,
        isConnected: true,
        hidden: Boolean(opts.hidden),
        style: opts.style ?? {},
        hasAttribute: (k: string) => (k === "hidden" && Boolean(opts.hidden)),
        getAttribute: (k: string) => {
          if (k === "hidden" && opts.hidden) return "";
          if (k === "class" && opts.className) return opts.className;
          return null;
        },
        getClientRects: () => [{}],
        getBoundingClientRect: () => ({ width: 300, height: 200 }),
        parentElement: parent,
        classList: { contains: () => false },
        contentDocument: {
          nodeType: 9,
          body: { innerText: text },
          querySelectorAll: () => [],
        },
        _computed: opts.computed ?? { display: "block", visibility: "visible", opacity: "1" },
      };
      return frameEl;
    };

    const hiddenFrames = [
      mkFrame("Thank you for your application!", { hidden: true }),
      mkFrame("Thank you for your application!", { style: { display: "none" }, computed: { display: "none", visibility: "visible", opacity: "1" } }),
      mkFrame("Thank you for your application!", { computed: { display: "block", visibility: "hidden", opacity: "1" } }),
      mkFrame("Thank you for your application!", { computed: { display: "block", visibility: "visible", opacity: "0" } }),
      mkFrame("Thank you for your application!", { className: "sr-only" }),
      mkFrame("Thank you for your application!", { ancestorHidden: true }),
    ];
    const visibleFrame = mkFrame("Still filling out form");

    const topDoc = {
      nodeType: 9,
      defaultView: {
        getComputedStyle: (el: { _computed?: Record<string, string>; style?: Record<string, string> }) =>
          el._computed ?? { display: el.style?.display ?? "block", visibility: "visible", opacity: "1" },
      },
      body: { innerText: "Application form" },
      querySelectorAll: (sel: string) => (sel.includes("iframe") ? [...hiddenFrames, visibleFrame] : []),
    } as unknown as Document;

    const docs = collectSameOriginDocuments(topDoc);
    expect(docs).toEqual([topDoc, visibleFrame.contentDocument as unknown as Document]);

    class NoopMO {
      observe(): void {}
      disconnect(): void {}
    }
    const confirmed = await waitForSubmitConfirmation({
      doc: topDoc,
      href: () => "https://jobs.example/acme/apply",
      timeoutMs: 40,
      pollMs: 15,
      MutationObserver: NoopMO as unknown as typeof MutationObserver,
    });
    expect(confirmed).toBe(false);
  });
});
