// Tests that FillRecord persists matcher `via` and optional `score` so post-fill failure rows
// (`corrected`, `undone`, `rejected_value`) carry `via` and `band` without leaking into `filledBy`
// or breaking when marks are cleared or overwritten during the correction debounce window.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  type FieldRef,
  type FillMatch,
  fillMatch,
  filledBy,
  forgetFill,
  forgetFills,
  recordFill,
} from "../src/extract";
import { beginFill, fillAll, fillRef, insertDraft, undoFill } from "../src/fill";
import { validateFillReport, type FillReport } from "../src/fillreportwire";
import { emptyBank, type Answer, type Bank, type Match } from "../src/types";
import { createFakePage, press } from "./fakepage";

const APPLY_URL = "https://boards.greenhouse.io/acme/apply/step-1";

function answer(key: string, label: string, value: string): Answer {
  return {
    key,
    labels: [label],
    kind: "text",
    value: [value],
    sensitivity: "standard",
    signatures: [],
    uses: 2,
    fills: 1,
    updatedAt: "2026-10-01T00:00:00Z",
    review: false,
  };
}

function makeBank(): Bank {
  const b = emptyBank();
  b.answers["favorite language"] = answer("favorite language", "Favorite Language", "TypeScript");
  b.answers["years of experience"] = answer("years of experience", "Years of Experience", "7");
  b.answers["portfolio link"] = answer("portfolio link", "Portfolio Link", "https://example.com");
  return b;
}

describe("FillRecord match metadata (extract.ts)", () => {
  test("recordFill persists via and score in fillMatch while keeping filledBy unchanged", () => {
    const el = { nodeType: 1, localName: "input", value: "Authorized" } as unknown as HTMLElement;
    const ref: FieldRef = {
      info: { kind: "text", label: "Work Authorization", name: "", autocomplete: "", automationId: "", options: [], required: false, value: ["Authorized"] },
      els: [el],
      widget: "native",
      manual: "",
    };

    recordFill(ref, "work authorization", false, false, ["Authorized"], { via: "label", score: 0.96 });
    expect(fillMatch(el)).toEqual({ via: "label", score: 0.96 });
    const fb = filledBy(el, ["Authorized"]);
    expect(fb).toEqual({ key: "work authorization", review: false });
    expect(Object.keys(fb!)).not.toContain("via");
    expect(Object.keys(fb!)).not.toContain("score");

    // Contact fill without a numeric score preserves via and omits score.
    recordFill(ref, "email", false, false, ["a@example.com"], { via: "autocomplete" });
    expect(fillMatch(el)).toEqual({ via: "autocomplete" });
    expect("score" in (fillMatch(el) ?? {})).toBe(false);

    // Non-finite score is ignored.
    recordFill(ref, "k", false, false, ["v"], { via: "fuzzy", score: Number.NaN });
    expect(fillMatch(el)).toEqual({ via: "fuzzy" });

    // forgetFill and forgetFills clear metadata.
    forgetFill(ref);
    expect(fillMatch(el)).toBeUndefined();

    recordFill(ref, "k", false, false, ["v"], { via: "intent", score: 0.8 });
    expect(fillMatch(el)).toEqual({ via: "intent", score: 0.8 });
    forgetFills();
    expect(fillMatch(el)).toBeUndefined();
    expect(fillMatch(undefined)).toBeUndefined();
  });
});

describe("fill metadata propagation and content script post-fill reports", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, top: (globalThis as { window?: { top?: unknown } }).window?.top };

  const page = createFakePage(
    APPLY_URL,
    ["Favorite Language", "Email Address", "Years of Experience", "Portfolio Link", "Unfilled Question"],
    null,
  );
  const reports: FillReport[] = [];
  let listener: Listener | undefined;
  const currentBank: Bank = makeBank();

  const settle = async (n = 30): Promise<void> => {
    for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
  };

  function sendToContent<T>(msg: unknown): Promise<T> {
    return new Promise(resolve => { listener!(msg, {}, r => resolve(r as T)); });
  }

  function fireTrustedInput(el: HTMLInputElement, value: string): void {
    el.value = value;
    for (const type of ["input", "change"] as const) {
      const ev = { isTrusted: true, type, target: el, composedPath: () => [el] };
      for (const fn of page.docListeners[type] ?? []) fn(ev);
    }
  }

  function refFor(el: HTMLInputElement, label: string): FieldRef {
    return {
      info: { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [el],
      widget: "native",
      manual: "",
    };
  }

  beforeAll(async () => {
    page.install();
    page.view.location.pathname = new URL(APPLY_URL).pathname;
    (page.view as Record<string, unknown>).top = page.view;
    page.view.scrollX = 0;
    page.view.scrollY = 0;
    page.view.getComputedStyle = () => ({
      visibility: "visible", display: "block", opacity: "1", clipPath: "none",
      overflowX: "visible", overflowY: "visible", position: "static",
    });
    page.doc.documentElement.scrollWidth = 1200;
    page.doc.documentElement.scrollHeight = 800;
    for (const inp of page.doc.querySelectorAll("*") as Array<Record<string, unknown>>) {
      inp.getBoundingClientRect = () => ({ left: 10, top: 10, right: 130, bottom: 34, width: 120, height: 24 });
    }
    g.chrome = {
      storage: {
        local: {
          get: () => Promise.resolve({}),
          set: () => Promise.resolve(),
        },
      },
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendMessage(msg: { type?: string; report?: FillReport; key?: string }) {
          if (msg.type === "fillReport" && msg.report) {
            reports.push(msg.report);
            return Promise.resolve({ ok: true });
          }
          if (msg.type === "getBank") return Promise.resolve({ bank: currentBank });
          if (msg.type === "jobRow") return Promise.resolve({ row: null });
          if (msg.type === "appliedPending") return Promise.resolve({ offer: null });
          if (msg.type === "similar") return Promise.resolve({ error: "down" });
          if (msg.type === "contacts") {
            if (msg.key === "email") return Promise.resolve({ text: "candidate@example.com" });
            return Promise.resolve({ status: "missing" });
          }
          if (msg.type === "submitBegin") return Promise.resolve({ ok: true, attemptId: "attempt-1" });
          if (msg.type === "submitConfirm") return Promise.resolve({ ok: true });
          return Promise.resolve({ ok: true });
        },
      },
    };
    await import("../src/content.ts?match-metadata");
    await settle();
  });

  afterAll(async () => {
    await new Promise(r => setTimeout(r, 450));
    await settle();
    forgetFills();
    page.restore();
    g.chrome = saved.chrome;
  });

  test("fillRef persists via and score, and undoFill passes them to onRestored before forgetFill", async () => {
    const inputs = page.doc.querySelectorAll("*") as HTMLInputElement[];
    const el = inputs[0]!;
    el.value = "";
    const ref = refFor(el, "Work Authorization");
    const m: Match = {
      answer: answer("work authorization", "Work Authorization", "Authorized"),
      via: "fuzzy",
      score: 0.78,
      value: ["Authorized"],
      review: true,
    };

    beginFill();
    const out = await fillRef(ref, m, { host: "boards.greenhouse.io" });
    expect(out.filled).toBe(true);
    expect(fillMatch(el)).toEqual({ via: "fuzzy", score: 0.78 });

    const restored: Array<{ ref: FieldRef; meta?: FillMatch }> = [];
    const rep = await undoFill((r, meta) => { restored.push({ ref: r, meta }); });
    expect(rep.restored).toBe(1);
    expect(restored).toHaveLength(1);
    expect(restored[0]!.meta).toEqual({ via: "fuzzy", score: 0.78 });
    expect(fillMatch(el)).toBeUndefined();
  });

  test("fillAll writeSupplied contact fill persists via: 'autocomplete' with no score, and undoFill preserves it", async () => {
    const inputs = page.doc.querySelectorAll("*") as HTMLInputElement[];
    const el = inputs[1]!;
    el.value = "";
    const ref = refFor(el, "Email Address");
    beginFill();
    const outs = await fillAll([ref], emptyBank(), "boards.greenhouse.io", {
      contacts: {
        get: async key => key === "email" ? { status: "value", text: "candidate@example.com" } : { status: "missing" },
        choose: async () => ({ status: "none" }),
      },
    });
    expect(outs[0]!.filled).toBe(true);
    expect(fillMatch(el)).toEqual({ via: "autocomplete" });

    const restored: Array<{ ref: FieldRef; meta?: FillMatch }> = [];
    const rep = await undoFill((r, meta) => { restored.push({ ref: r, meta }); });
    expect(rep.restored).toBe(1);
    expect(restored[0]!.meta).toEqual({ via: "autocomplete" });
    expect(restored[0]!.meta?.score).toBeUndefined();
    expect(fillMatch(el)).toBeUndefined();
  });

  test("insertDraft clears FillRecord so fillMatch is undefined", async () => {
    const inputs = page.doc.querySelectorAll("*") as HTMLInputElement[];
    const el = inputs[4]!;
    el.value = "";
    const ref = refFor(el, "Unfilled Field");
    const m: Match = {
      answer: answer("unfilled field", "Unfilled Field", "Initial"),
      via: "label",
      score: 0.95,
      value: ["Initial"],
      review: false,
    };
    beginFill();
    await fillRef(ref, m, { host: "boards.greenhouse.io" });
    expect(fillMatch(el)).toEqual({ via: "label", score: 0.95 });

    const draftOut = insertDraft(ref, "Model draft text", { overwrite: true });
    expect(draftOut.filled).toBe(true);
    expect(fillMatch(el)).toBeUndefined();
    el.value = "";
  });

  test("undone rows carry via and band (and omit band for contact fills without a score)", async () => {
    const inputs = page.doc.querySelectorAll("*") as HTMLInputElement[];
    for (const inp of inputs) inp.value = "";
    reports.length = 0;

    await sendToContent({ type: "fill" });
    await settle();

    const undoBtn = page.made.find(el => el.localName === "button" && el.textContent === "Undo");
    expect(undoBtn).toBeDefined();
    press(undoBtn);
    await settle(60);

    const undoReport = reports.find(r => r.trigger === "undo");
    expect(undoReport).toBeDefined();
    expect(validateFillReport(undoReport)).not.toBeNull();

    const langRow = undoReport!.rows.find(r => r.label === "Favorite Language");
    expect(langRow).toMatchObject({ reason: "undone", via: "label", band: "high" });

    // Email Address was filled via writeSupplied (contact fill without numeric score); label is withheld as personal wording.
    const emailRow = undoReport!.rows.find(r => r.via === "autocomplete");
    expect(emailRow).toBeDefined();
    expect(emailRow!.reason).toBe("undone");
    expect(emailRow!.label).toBe("");
    expect(emailRow!.via).toBe("autocomplete");
    expect(emailRow!.band).toBeUndefined();
  });

  test("corrected rows preserve via and band even if clearMarks runs before the 2-second flush", async () => {
    const inputs = page.doc.querySelectorAll("*") as HTMLInputElement[];
    for (const inp of inputs) inp.value = "";
    reports.length = 0;

    await sendToContent({ type: "fill" });
    await settle();
    expect(inputs[0]!.value).toBe("TypeScript");
    expect(inputs[1]!.value).toBe("candidate@example.com");
    expect(fillMatch(inputs[0])).toEqual({ via: "label", score: 0.9 });
    expect(fillMatch(inputs[1])).toEqual({ via: "autocomplete" });

    // User edits both a bank-matched field ("Favorite Language") and a contact-filled field ("Email Address").
    fireTrustedInput(inputs[0]!, "Rust");
    fireTrustedInput(inputs[1]!, "other@example.com");
    await settle();

    // Clear marks during the 2-second debounce window (wipes `fills` WeakMap).
    await sendToContent({ type: "clearMarks" });
    expect(fillMatch(inputs[0])).toBeUndefined();
    expect(fillMatch(inputs[1])).toBeUndefined();

    // Wait for the 2-second correction debounce to flush.
    await new Promise(r => setTimeout(r, 2150));
    await settle();

    const corrReport = reports.find(r => r.trigger === "correction");
    expect(corrReport).toBeDefined();
    expect(validateFillReport(corrReport)).not.toBeNull();

    const langRow = corrReport!.rows.find(r => r.label === "Favorite Language");
    expect(langRow).toMatchObject({ reason: "corrected", via: "label", band: "high" });

    const emailRow = corrReport!.rows.find(r => r.via === "autocomplete");
    expect(emailRow).toBeDefined();
    expect(emailRow!.reason).toBe("corrected");
    expect(emailRow!.label).toBe("");
    expect(emailRow!.via).toBe("autocomplete");
    expect(emailRow!.band).toBeUndefined();
  });

  test("rejected_value rows from step audit carry via and band while non-Vani invalid fields do not", async () => {
    const inputs = page.doc.querySelectorAll("*") as HTMLInputElement[];
    for (const inp of inputs) {
      inp.value = "";
      inp.removeAttribute("aria-invalid");
    }
    reports.length = 0;

    await sendToContent({ type: "fill" });
    await settle();

    // Mark a Vani-filled field ("Years of Experience") and a non-Vani field ("Unfilled Question") as invalid.
    inputs[2]!.setAttribute("aria-invalid", "true");
    inputs[4]!.value = "manual bad value";
    inputs[4]!.setAttribute("aria-invalid", "true");

    // Click a Next button to trigger tracker onStep -> reportStep("step").
    const nextBtn = {
      nodeType: 1,
      localName: "button",
      textContent: "Next",
      value: "",
      closest() { return nextBtn; },
      getAttribute: () => null,
      matches: () => false,
    };
    for (const fn of page.docListeners.click ?? []) {
      fn({ isTrusted: true, type: "click", target: nextBtn, composedPath: () => [nextBtn] });
    }
    await settle(60);

    const stepReport = reports.find(r => r.trigger === "step");
    expect(stepReport).toBeDefined();
    expect(validateFillReport(stepReport)).not.toBeNull();

    const rejectedRow = stepReport!.rows.find(r => r.label === "Years of Experience");
    expect(rejectedRow).toMatchObject({ reason: "rejected_value", via: "label", band: "high" });

    const nonVaniRow = stepReport!.rows.find(r => r.label === "Unfilled Question");
    expect(nonVaniRow).toBeDefined();
    expect(nonVaniRow!.reason).toBe("invalid");
    expect(nonVaniRow!.via).toBeUndefined();
    expect(nonVaniRow!.band).toBeUndefined();
  });
});
