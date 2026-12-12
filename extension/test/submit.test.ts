import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  MAX_SUBMIT_RECORDS,
  SUBMIT_CONFIRMED_GRACE_MS,
  SUBMIT_CONFIRM_TIMEOUT_MS,
  SUBMIT_PENDING_TTL_MS,
  SUBMIT_REDIRECT_WAIT_MS,
  type SubmitRecord,
  type SubmitStore,
  createSubmitTracker,
  decideSubmit,
  hasConfirmationInDom,
  isNotASubmit,
  looksConfirmed,
  looksConfirmedUrl,
  waitForConfirmation,
  waitForSubmitConfirmation,
} from "../src/submit";
import { isFinalSubmit } from "../src/applied";
import { byFill } from "../src/extract";
import { FRAME_REPLY_MS, releaseFillClaim, tryClaimFill } from "../src/frames";
import { confirmedInDocuments, visibleText } from "../src/iframes";
import { emptyBank } from "../src/types";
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
  test("begin records pending with attemptId, blocks duplicates, confirm retains grace window, and unconfirmed stays locked until cleared or expired", async () => {
    let clock = 1_000_000;
    let persisted: Record<string, SubmitRecord> = {};
    const store: SubmitStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const t1 = createSubmitTracker({ now: () => clock, store });

    const b1 = await t1.begin(5, "https://a.example/apply", "https://a.example/job/1", 2);
    expect(b1.ok).toBe(true);
    const id1 = b1.ok ? b1.attemptId : "";
    expect(id1.length).toBeGreaterThan(0);

    // Duplicate click while pending is blocked.
    const dup = await t1.begin(5, "https://a.example/apply");
    expect(dup.ok).toBe(false);
    if (!dup.ok) expect(dup.code).toBe("unconfirmed");

    // Simulated MV3 service worker restart reads persisted state from session storage.
    const t2 = createSubmitTracker({ now: () => clock, store });
    const rec = await t2.get(5);
    expect(rec?.status).toBe("pending");
    expect(rec?.attemptId).toBe(id1);
    expect(rec?.frameId).toBe(2);
    expect(rec?.url).toBe("https://a.example/apply");

    // Confirmation transitions to confirmed for a short grace window and returns the record.
    const confirmed = await t2.confirm(5, id1);
    expect(confirmed?.status).toBe("confirmed");
    expect(confirmed?.attemptId).toBe(id1);
    expect(confirmed?.url).toBe("https://a.example/apply");
    const grace = await t2.get(5);
    expect(grace?.status).toBe("confirmed");
    expect(grace?.attemptId).toBe(id1);
    // Double confirm for the same attemptId is ignored.
    expect(await t2.confirm(5, id1)).toBeNull();
    // Grace window expires cleanly.
    clock += SUBMIT_CONFIRMED_GRACE_MS + 1;
    expect(await t2.get(5)).toBeNull();

    // Unconfirmed blocks duplicate clicks until cleared or TTL expires.
    const b2 = await t2.begin(5, "https://a.example/apply");
    expect(b2.ok).toBe(true);
    const id2 = b2.ok ? b2.attemptId : "";
    expect(await t2.markUnconfirmed(5, id2)).toBe(true);
    expect((await t2.begin(5, "https://a.example/apply")).ok).toBe(false);

    // TTL expiry unlocks cleanly even after a service worker restart.
    clock += SUBMIT_PENDING_TTL_MS + 1;
    const t3 = createSubmitTracker({ now: () => clock, store });
    expect(await t3.get(5)).toBeNull();
    const b3 = await t3.begin(5, "https://a.example/apply");
    expect(b3.ok).toBe(true);
    await t3.clear(5);
    expect(await t3.get(5)).toBeNull();
  });

  test("rejects stale or mismatched attemptId on confirm, markUnconfirmed, and cancel without mutating active state", async () => {
    let clock = 5_000;
    const t = createSubmitTracker({ now: () => clock });
    const b1 = await t.begin(11, "https://a.example/apply");
    expect(b1.ok).toBe(true);
    const id1 = b1.ok ? b1.attemptId : "";

    expect(await t.confirm(11, "wrong-attempt")).toBeNull();
    expect(await t.markUnconfirmed(11, "wrong-attempt")).toBe(false);
    expect(await t.cancel(11, "wrong-attempt")).toBe(false);
    expect((await t.get(11))?.status).toBe("pending");
    expect((await t.get(11))?.attemptId).toBe(id1);

    // Matching cancel releases pending lock cleanly.
    expect(await t.cancel(11, id1)).toBe(true);
    expect(await t.get(11)).toBeNull();

    // A confirmed attempt cannot be downgraded by markUnconfirmed or cancelled.
    const b2 = await t.begin(11, "https://a.example/apply");
    const id2 = b2.ok ? b2.attemptId : "";
    expect((await t.confirm(11, id2))?.status).toBe("confirmed");
    expect(await t.markUnconfirmed(11, id2)).toBe(false);
    expect(await t.cancel(11, id2)).toBe(false);
    expect((await t.get(11))?.status).toBe("confirmed");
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

  test("active pending and grace-window confirmed records survive MAX_SUBMIT_RECORDS truncation when 32 unconfirmed records are written", async () => {
    let clock = 10_000;
    const t = createSubmitTracker({ now: () => clock });
    const bp = await t.begin(1, "https://a.example/pending");
    expect(bp.ok).toBe(true);
    const bc = await t.begin(2, "https://a.example/confirmed");
    expect(bc.ok).toBe(true);
    if (bc.ok) await t.confirm(2, bc.attemptId);

    // Write 32 newer unconfirmed records with strictly larger expiry timestamps than tabs 1 and 2.
    for (let i = 10; i < 10 + MAX_SUBMIT_RECORDS; i++) {
      clock += 10;
      const b = await t.begin(i, `https://a.example/unconfirmed/${i}`);
      expect(b.ok).toBe(true);
      if (b.ok) expect(await t.markUnconfirmed(i, b.attemptId)).toBe(true);
    }

    expect((await t.get(1))?.status).toBe("pending");
    expect((await t.get(2))?.status).toBe("confirmed");
    // Oldest unconfirmed records were evicted to make room for priority records.
    expect(await t.get(10)).toBeNull();
    expect(await t.get(11)).toBeNull();
    expect((await t.get(10 + MAX_SUBMIT_RECORDS - 1))?.status).toBe("unconfirmed");
  });
});

describe("createSubmitTracker review fixes (#195)", () => {
  test("a field-edit clear keeps pending and confirmed records but lifts an unconfirmed one", async () => {
    let clock = 1000;
    const t = createSubmitTracker({ now: () => clock });
    const b1 = await t.begin(7, "https://a.example/apply");
    expect(b1.ok).toBe(true);
    const id1 = b1.ok ? b1.attemptId : "";
    await t.clear(7, { onlyUnconfirmed: true });
    expect((await t.get(7))?.status).toBe("pending");
    expect((await t.begin(7, "https://a.example/apply")).ok).toBe(false);
    await t.markUnconfirmed(7, id1);
    await t.clear(7, { onlyUnconfirmed: true });
    expect(await t.get(7)).toBeNull();
    clock += 1;
    // A field-edit clear also keeps a grace-window confirmed record.
    const b2 = await t.begin(7, "https://a.example/apply");
    const id2 = b2.ok ? b2.attemptId : "";
    await t.confirm(7, id2);
    await t.clear(7, { onlyUnconfirmed: true });
    expect((await t.get(7))?.status).toBe("confirmed");
    // A navigation or tab close still clears any record.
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
    const id = b.ok ? b.attemptId : "";
    // The store never saw the record, but the worker must not admit a second submit.
    expect((await t.begin(3, "https://a.example/apply")).ok).toBe(false);
    failSave = false;
    expect(await t.markUnconfirmed(3, id)).toBe(true);
    expect(persisted["3"]?.status).toBe("unconfirmed");
  });

  test("separates redirect waitUntil from lock expires and records submitting frameId", async () => {
    let clock = 50_000;
    const t = createSubmitTracker({ now: () => clock });
    expect(SUBMIT_REDIRECT_WAIT_MS).toBeLessThan(SUBMIT_PENDING_TTL_MS);
    const began = await t.begin(9, "https://boards.greenhouse.io/acme/jobs/1", "https://acme.example/careers", 4);
    expect(began.ok).toBe(true);
    if (!began.ok) throw new Error("expected begin ok");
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
    expect(await t.markUnconfirmed(9, began.attemptId)).toBe(true);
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
});

describe("async submit confirmation observer", () => {
  test("timeout is bounded well below FRAME_REPLY_MS", () => {
    expect(SUBMIT_CONFIRM_TIMEOUT_MS).toBeGreaterThan(0);
    expect(SUBMIT_CONFIRM_TIMEOUT_MS).toBeLessThan(FRAME_REPLY_MS);
  });

  test("looksConfirmedUrl matches confirmation routes and rejects normal form routes", () => {
    expect(looksConfirmedUrl("https://boards.greenhouse.io/acme/jobs/123/confirmation")).toBe(true);
    expect(looksConfirmedUrl("https://jobs.lever.co/acme/123/thanks")).toBe(true);
    expect(looksConfirmedUrl("https://jobs.ashbyhq.com/acme/123/application/submitted")).toBe(true);
    expect(looksConfirmedUrl("https://company.example/careers/thank-you")).toBe(true);
    expect(looksConfirmedUrl("https://company.example/apply#/confirmation")).toBe(true);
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
});

describe("submitThisPage async confirmation and unconfirmed recovery", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, HTMLElement: g.HTMLElement };
  const page = createFakePage("https://jobs.example/acme/apply", ["Full Name", "Email", "Phone"], null);
  const sent: Array<{ type?: string; url?: string; attemptId?: string }> = [];
  let listener: Listener | undefined;
  let bodyText = "Application form";
  let clickCount = 0;
  let onButtonClick: () => void = () => {};
  let onSubmitBeginHook: (() => Promise<void> | void) | undefined;
  const moCallbacks = new Set<() => void>();
  const bgTracker = createSubmitTracker();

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
        async sendMessage(msg: { type?: string; url?: string; attemptId?: string }) {
          sent.push(msg);
          if (msg.type === "getBank") return { bank: emptyBank() };
          if (msg.type === "appliedSignal") {
            return { offer: { key: "gh:acme:1", company: "Acme", title: "Engineer" } };
          }
          if (msg.type === "jobRow") return { row: null };
          if (msg.type === "submitBegin") {
            const res = await bgTracker.begin(1, msg.url ?? page.view.location.href);
            if (onSubmitBeginHook) await onSubmitBeginHook();
            return res;
          }
          if (msg.type === "submitConfirm" && msg.attemptId) {
            const rec = await bgTracker.confirm(1, msg.attemptId);
            return { ok: rec !== null };
          }
          if (msg.type === "submitUnconfirmed" && msg.attemptId) {
            return { ok: await bgTracker.markUnconfirmed(1, msg.attemptId) };
          }
          if (msg.type === "submitCancel" && msg.attemptId) {
            return { ok: await bgTracker.cancel(1, msg.attemptId) };
          }
          if (msg.type === "submitClear") {
            await bgTracker.clear(1, { onlyUnconfirmed: true });
            return { ok: true };
          }
          return { ok: true };
        },
      },
    };
    await import("../src/content.ts?submit-async");
    await settle();
  });

  afterAll(async () => {
    await new Promise(r => setTimeout(r, 350));
    page.restore();
    g.chrome = saved.chrome;
    g.HTMLElement = saved.HTMLElement;
  });

  // With the background submit tracker (#195), a confirmed submit sends submitConfirm and the background raises the
  // Mark Applied offer (notifyAppliedAfterConfirm); the page itself sends no appliedSignal and never marks.
  test("resolves sent: true when confirmation text renders 1500 ms after click and offers Mark Applied without auto-marking", async () => {
    await bgTracker.clear(1);
    submitButton.isConnected = true;
    onSubmitBeginHook = undefined;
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
    const confirms = sent.filter(m => m.type === "submitConfirm");
    expect(confirms.length).toBe(1);
    expect(typeof confirms[0]?.attemptId).toBe("string");
    expect(sent.filter(m => m.type === "appliedMark").length).toBe(0);
  }, 10_000);

  test("returns unconfirmed on timeout, ignores untrusted/fillActing edits, and clears only on trusted edit or background unlock", async () => {
    await bgTracker.clear(1);
    submitButton.isConnected = true;
    onSubmitBeginHook = undefined;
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

    // Immediate repeat click is blocked by the background tracker while unconfirmed.
    const blocked = await callSubmitPage();
    expect(blocked.sent).toBe(false);
    expect(blocked.code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    // Untrusted synthetic events and events during active fills (fillClaimHeld or byFill/fillActing) must NOT send submitClear or unlock.
    const clearsBefore = sent.filter(m => m.type === "submitClear").length;
    for (const fn of page.docListeners.input ?? []) fn({ type: "input", isTrusted: false, target: {}, composedPath: () => [] });
    for (const fn of page.docListeners.change ?? []) fn({ type: "change", target: {}, composedPath: () => [] });
    await settle(5);
    expect(sent.filter(m => m.type === "submitClear").length).toBe(clearsBefore);
    expect((await callSubmitPage()).code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    const trusted = (type: "input" | "change") => ({ type, isTrusted: true, target: {}, composedPath: () => [] });

    expect(tryClaimFill()).toBe(true);
    try {
      for (const fn of page.docListeners.input ?? []) fn(trusted("input"));
    } finally {
      releaseFillClaim();
    }
    await settle(5);
    expect(sent.filter(m => m.type === "submitClear").length).toBe(clearsBefore);
    expect((await callSubmitPage()).code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    byFill(() => {
      for (const fn of page.docListeners.change ?? []) fn(trusted("change"));
    });
    await settle(5);
    expect(sent.filter(m => m.type === "submitClear").length).toBe(clearsBefore);
    expect((await callSubmitPage()).code).toBe("unconfirmed");
    expect(clickCount).toBe(1);

    // A genuine trusted user edit outside active fills sends submitClear and allows retry.
    for (const fn of page.docListeners.input ?? []) fn(trusted("input"));
    await settle(5);
    expect(sent.filter(m => m.type === "submitClear").length).toBe(clearsBefore + 1);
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

    // When another frame holds a pending lock and then finishes/clears it, this frame has no stale local lock.
    await bgTracker.clear(1);
    const otherFrame = await bgTracker.begin(1, page.view.location.href, undefined, 9);
    expect(otherFrame.ok).toBe(true);
    const refusedWhileOtherPending = await callSubmitPage();
    expect(refusedWhileOtherPending.sent).toBe(false);
    expect(refusedWhileOtherPending.code).toBe("unconfirmed");
    expect(clickCount).toBe(2);

    // Once the background clears the other frame's lock (e.g., TTL expiry), this frame can submit immediately without editing.
    await bgTracker.clear(1);
    bodyText = "Application form";
    onButtonClick = () => {
      setTimeout(() => {
        bodyText = "Application received";
        for (const cb of [...moCallbacks]) cb();
      }, 30);
    };
    const afterBgUnlock = await callSubmitPage();
    expect(afterBgUnlock).toEqual({ sent: true });
    expect(clickCount).toBe(3);
  }, 25_000);

  test("concurrent submitThisPage invocations produce at most one click and mid-await DOM mutation sends submitCancel", async () => {
    await bgTracker.clear(1);
    submitButton.isConnected = true;
    bodyText = "Application form";
    sent.length = 0;
    clickCount = 0;

    // Delay submitBegin slightly so a second concurrent call arrives before the first clicks.
    onSubmitBeginHook = () => new Promise(r => setTimeout(r, 25));
    onButtonClick = () => {
      setTimeout(() => {
        bodyText = "Thank you for your application!";
        for (const cb of [...moCallbacks]) cb();
      }, 15);
    };

    const [first, second] = await Promise.all([callSubmitPage(), callSubmitPage()]);
    expect(clickCount).toBe(1);
    expect([first.sent, second.sent].sort()).toEqual([false, true]);

    // Mid-await DOM mutation (target disconnected during submitBegin) aborts without clicking and cancels pending lock.
    await bgTracker.clear(1);
    sent.length = 0;
    clickCount = 0;
    bodyText = "Application form";
    submitButton.isConnected = true;
    onSubmitBeginHook = () => { submitButton.isConnected = false; };
    const aborted = await callSubmitPage();
    expect(aborted.sent).toBe(false);
    expect(aborted.code).toBe("controls");
    expect(clickCount).toBe(0);
    const cancels = sent.filter(m => m.type === "submitCancel");
    expect(cancels.length).toBe(1);
    expect(typeof cancels[0]?.attemptId).toBe("string");
    // Background pending lock was cleanly released by submitCancel.
    expect(await bgTracker.get(1)).toBeNull();

    // Restore button connectedness for any subsequent checks.
    submitButton.isConnected = true;
    onSubmitBeginHook = undefined;
  }, 10_000);
});
