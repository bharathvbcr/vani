import { describe, expect, test } from "bun:test";
import { auditForm, hasUploadedPreview, hasValue, isInvalid, jumpToField, noteFileChange, noteVaniAttach, resetUploadedFields, watchUploads } from "../src/formaudit";
import type { FieldRef } from "../src/extract";
import type { FieldInfo } from "../src/types";

function createMockEl(tagName: string = "input"): any {
  const attrs: Record<string, string> = {};
  const classes = new Set<string>();
  const style: Record<string, string> = {};
  let text = "";
  let val = "";
  let selIndex = -1;
  const opts: any[] = [];

  const el = {
    tagName: tagName.toUpperCase(),
    type: tagName === "select" ? "select-one" : "text",
    get value() { return val; },
    set value(v: string) { val = v; },
    get text() { return text; },
    set text(t: string) { text = t; },
    get textContent() { return text; },
    set textContent(t: string) { text = t; },
    checked: false,
    files: null,
    style,
    options: opts,
    get selectedIndex() { return selIndex; },
    set selectedIndex(i: number) { selIndex = i; },
    append(...children: any[]) {
      for (const c of children) opts.push(c);
    },
    classList: {
      contains: (c: string) => classes.has(c),
      add: (c: string) => classes.add(c),
      remove: (c: string) => classes.delete(c),
    },
    getAttribute: (name: string) => attrs[name] ?? null,
    setAttribute: (name: string, v: string) => {
      attrs[name] = v;
      if (name === "class") v.split(/\s+/).forEach(c => classes.add(c));
    },
    focus: () => {},
    scrollIntoView: () => {},
    remove: () => {},
    closest: (_selector: string) => null,
    querySelector: (_selector: string) => null,
  };
  return el;
}

if (typeof document === "undefined") {
  (globalThis as any).document = {
    createElement: (tag: string) => createMockEl(tag),
    body: { append: () => {} },
  };
}

function mockRef(info: Partial<FieldInfo>, el: HTMLElement): FieldRef {
  return {
    info: {
      kind: "text",
      label: "Field",
      name: "field",
      autocomplete: "",
      automationId: "",
      options: [],
      required: false,
      value: [],
      ...info,
    },
    els: [el],
    widget: "native",
    manual: "",
  };
}

describe("form audit & missed fillings", () => {
  test("hasValue correctly evaluates various form controls", () => {
    // Text input
    const inputEmpty = document.createElement("input");
    inputEmpty.value = "";
    expect(hasValue(mockRef({ kind: "text" }, inputEmpty))).toBe(false);

    const inputFilled = document.createElement("input");
    inputFilled.value = "Jane Doe";
    expect(hasValue(mockRef({ kind: "text" }, inputFilled))).toBe(true);

    // Checkbox
    const cb = document.createElement("input");
    cb.type = "checkbox";
    cb.checked = false;
    expect(hasValue(mockRef({ kind: "checkbox" }, cb))).toBe(false);
    cb.checked = true;
    expect(hasValue(mockRef({ kind: "checkbox" }, cb))).toBe(true);

    // Select
    const sel = document.createElement("select");
    const optDefault = document.createElement("option");
    optDefault.value = "";
    optDefault.text = "Select an option...";
    const optVal = document.createElement("option");
    optVal.value = "US";
    optVal.text = "United States";
    sel.append(optDefault, optVal);
    sel.selectedIndex = 0;
    expect(hasValue(mockRef({ kind: "select" }, sel))).toBe(false);
    sel.selectedIndex = 1;
    expect(hasValue(mockRef({ kind: "select" }, sel))).toBe(true);

    // File
    const file = document.createElement("input");
    file.type = "file";
    expect(hasValue(mockRef({ kind: "file" }, file))).toBe(false);
  });

  test("auditForm identifies empty required fields and missing files", () => {
    const el1 = document.createElement("input");
    el1.value = "";
    const ref1 = mockRef({ label: "Full Name", required: true }, el1);

    const el2 = document.createElement("input");
    el2.value = "jane@example.com";
    const ref2 = mockRef({ label: "Email", required: true }, el2);

    const el3 = document.createElement("input");
    el3.type = "file";
    const ref3 = mockRef({ label: "Resume / CV", kind: "file", required: true }, el3);

    const report = auditForm([ref1, ref2, ref3]);
    expect(report.totalFields).toBe(3);
    expect(report.missedCount).toBe(2);
    expect(report.isReadyToSubmit).toBe(false);
    expect(report.fileMissing).toBe(true);

    const reasons = report.missed.map(m => m.reason);
    expect(reasons).toContain("empty_required");
    expect(reasons).toContain("unattached_file");
  });

  test("auditForm detects invalid inputs", () => {
    const el = document.createElement("input");
    el.value = "not-an-email";
    el.setAttribute("aria-invalid", "true");
    const ref = mockRef({ label: "Work Email", required: false }, el);

    const report = auditForm([ref]);
    expect(report.missedCount).toBe(1);
    expect(report.missed[0]!.reason).toBe("invalid");
  });

  test("jumpToField focuses and applies highlight pulse", () => {
    const el = document.createElement("input");
    document.body.append(el);
    el.scrollIntoView = () => {}; // mock
    const ref = mockRef({ label: "Test Field" }, el);

    jumpToField(ref);
    expect(el.style.outline).toContain("solid");
    expect(el.style.boxShadow).toContain("rgba(245, 158, 11");
    el.remove();
  });

  test("auditForm identifies manual_action fields requiring human intervention", () => {
    const el = document.createElement("div");
    const ref = mockRef({ label: "Verification CAPTCHA", required: true }, el);
    ref.manual = "captcha";

    const report = auditForm([ref]);
    expect(report.missedCount).toBe(1);
    expect(report.missed[0]!.reason).toBe("manual_action");
    expect(report.missed[0]!.description).toContain("manual input (captcha)");
  });

  test("hasValue recognizes attached file pill or data-file-attached attribute", () => {
    const fileInput = document.createElement("input");
    fileInput.type = "file";
    fileInput.setAttribute("data-file-attached", "true");
    const ref = mockRef({ kind: "file", label: "Resume" }, fileInput);

    expect(hasValue(ref)).toBe(true);
  });

  test("hasValue does not falsely mark second file input as attached when container has multiple file inputs", () => {
    // Form with two file inputs
    const formContainer = document.createElement("div");
    const resumeInput = document.createElement("input");
    resumeInput.type = "file";
    const coverLetterInput = document.createElement("input");
    coverLetterInput.type = "file";

    formContainer.append(resumeInput, coverLetterInput);
    // Add mock querySelectorAll to find the two inputs
    formContainer.querySelectorAll = ((sel: string) => sel.includes("file") ? [resumeInput, coverLetterInput] : []) as any;
    // Simulate attached pill inside the shared form
    formContainer.querySelector = ((sel: string) => sel.includes("file-name") ? document.createElement("div") : null) as any;
    coverLetterInput.closest = () => formContainer;

    const coverLetterRef = mockRef({ kind: "file", label: "Cover Letter" }, coverLetterInput);
    expect(hasValue(coverLetterRef)).toBe(false);
  });

  test("jumpToField called consecutively preserves original styles cleanly", () => {
    const el = document.createElement("input");
    el.style.outline = "2px solid #2e8b57";
    document.body.append(el);
    el.scrollIntoView = () => {};
    const ref = mockRef({ label: "Outlined Field" }, el);

    // Call jumpToField twice rapidly
    jumpToField(ref);
    expect(el.style.outline).toBe("3px solid #d97706");
    jumpToField(ref);
    expect(el.style.outline).toBe("3px solid #d97706");
    el.remove();
  });

  test("jumpToField honors prefers-reduced-motion: reduce by disabling smooth scroll and transitions and focusing synchronously", () => {
    const scrollCalls: unknown[] = [];
    const focusCalls: unknown[] = [];
    const el = document.createElement("input");
    el.ownerDocument = {
      defaultView: {
        matchMedia: (q: string) => ({ matches: q === "(prefers-reduced-motion: reduce)" }),
      },
    };
    el.scrollIntoView = (arg: unknown) => { scrollCalls.push(arg); };
    el.focus = (arg: unknown) => { focusCalls.push(arg); };
    const ref = mockRef({ label: "Reduced Motion Field" }, el);

    jumpToField(ref);
    expect(scrollCalls).toEqual([{ behavior: "auto", block: "center" }]);
    expect(focusCalls).toEqual([{ preventScroll: true }]);
    expect(el.style.transition).toBe("none");
    expect(el.style.outline).toBe("3px solid #d97706");
    expect(el.style.boxShadow).toBe("0 0 0 2px #ffffff, 0 0 16px rgba(245, 158, 11, 0.6)");
  });

  test("jumpToField waits for scrollend before focusing under normal motion and avoids double focus", async () => {
    const scrollCalls: unknown[] = [];
    const focusCalls: unknown[] = [];
    const winListeners = new Map<string, Set<() => void>>();
    const docListeners = new Map<string, Set<() => void>>();
    const fakeWin = {
      matchMedia: () => ({ matches: false }),
      addEventListener: (t: string, fn: () => void) => {
        if (!winListeners.has(t)) winListeners.set(t, new Set());
        winListeners.get(t)!.add(fn);
      },
      removeEventListener: (t: string, fn: () => void) => { winListeners.get(t)?.delete(fn); },
    };
    const fakeDoc = {
      defaultView: fakeWin,
      addEventListener: (t: string, fn: () => void) => {
        if (!docListeners.has(t)) docListeners.set(t, new Set());
        docListeners.get(t)!.add(fn);
      },
      removeEventListener: (t: string, fn: () => void) => { docListeners.get(t)?.delete(fn); },
    };

    const el = document.createElement("input");
    el.ownerDocument = fakeDoc;
    el.scrollIntoView = (arg: unknown) => { scrollCalls.push(arg); };
    el.focus = (arg: unknown) => { focusCalls.push(arg); };

    jumpToField(mockRef({ label: "Smooth Field" }, el));
    expect(scrollCalls).toEqual([{ behavior: "smooth", block: "center" }]);
    // Must not focus synchronously before smooth scroll finishes
    expect(focusCalls).toEqual([]);

    // Fire scrollend on window -> focuses once and cleans up listeners
    for (const fn of [...(winListeners.get("scrollend") ?? [])]) fn();
    expect(focusCalls).toEqual([{ preventScroll: true }]);
    expect(winListeners.get("scrollend")?.size ?? 0).toBe(0);
    expect(docListeners.get("scrollend")?.size ?? 0).toBe(0);

    // Waiting past 450 ms fallback must not double-focus
    await new Promise(r => setTimeout(r, 480));
    expect(focusCalls).toEqual([{ preventScroll: true }]);
  });

  test("jumpToField falls back to focusing after 450 ms when scrollend does not fire", async () => {
    const focusCalls: unknown[] = [];
    const el = document.createElement("input");
    el.ownerDocument = {
      defaultView: {
        matchMedia: () => ({ matches: false }),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      addEventListener: () => {},
      removeEventListener: () => {},
    };
    el.scrollIntoView = () => {};
    el.focus = (arg: unknown) => { focusCalls.push(arg); };

    jumpToField(mockRef({ label: "Fallback Field" }, el));
    expect(focusCalls).toEqual([]);

    await new Promise(r => setTimeout(r, 480));
    expect(focusCalls).toEqual([{ preventScroll: true }]);
  });

  test("jumpToField cancels superseded focus timers and listeners on rapid clicks", async () => {
    const focusA: unknown[] = [];
    const focusB: unknown[] = [];
    const winListeners = new Map<string, Set<() => void>>();
    const fakeWin = {
      matchMedia: () => ({ matches: false }),
      addEventListener: (t: string, fn: () => void) => {
        if (!winListeners.has(t)) winListeners.set(t, new Set());
        winListeners.get(t)!.add(fn);
      },
      removeEventListener: (t: string, fn: () => void) => { winListeners.get(t)?.delete(fn); },
    };
    const fakeDoc = {
      defaultView: fakeWin,
      addEventListener: () => {},
      removeEventListener: () => {},
    };

    const elA = document.createElement("input");
    elA.ownerDocument = fakeDoc;
    elA.scrollIntoView = () => {};
    elA.focus = (arg: unknown) => { focusA.push(arg); };

    const elB = document.createElement("input");
    elB.ownerDocument = fakeDoc;
    elB.scrollIntoView = () => {};
    elB.focus = (arg: unknown) => { focusB.push(arg); };

    jumpToField(mockRef({ label: "Field A" }, elA));
    jumpToField(mockRef({ label: "Field B" }, elB));

    // Only one scrollend listener should remain (for Field B)
    expect(winListeners.get("scrollend")?.size ?? 0).toBe(1);
    for (const fn of [...(winListeners.get("scrollend") ?? [])]) fn();
    expect(focusA).toEqual([]);
    expect(focusB).toEqual([{ preventScroll: true }]);

    // Even after 450 ms, cancelled Field A timer must never fire
    await new Promise(r => setTimeout(r, 480));
    expect(focusA).toEqual([]);
    expect(focusB).toEqual([{ preventScroll: true }]);
  });

  test("characterization: a long value in a field with no limit is not a finding", () => {
    const el = document.createElement("input");
    el.value = "x".repeat(5000);
    const report = auditForm([mockRef({ label: "About you" }, el)]);
    expect(report.missedCount).toBe(0);
    expect(report.isReadyToSubmit).toBe(true);
  });
});

// The browser reports tooLong only for a value a person typed, so a value another tool (or this extension in an
// earlier version) wrote past the limit passes the invalid check. The audit counts the value itself, in UTF-16 code
// units as maxlength does, and only reads: it never changes a field.
describe("form audit: a value over the field's character limit", () => {
  const limited = (tag: string, limit: string | null, value: string): any => {
    const el = document.createElement(tag);
    if (limit !== null) el.setAttribute("maxlength", limit);
    el.value = value;
    return el;
  };
  const audit = (el: any, info: Partial<FieldInfo> = {}, widget: FieldRef["widget"] = "native") => {
    const ref = mockRef({ label: "About you", ...info }, el);
    ref.widget = widget;
    return auditForm([ref]);
  };

  test("a value longer than the limit is reported, with the limit and the length", () => {
    const el = limited("input", "5", "abcdefghij");
    const report = audit(el);
    expect(report.missedCount).toBe(1);
    expect(report.isReadyToSubmit).toBe(false);
    const m = report.missed[0]!;
    expect(m).toMatchObject({ id: "missed-0", label: "About you", kind: "text", reason: "too_long", refIndex: 0 });
    expect(m.description).toBe('Field "About you" holds 10 characters but allows 5. Shorten it by hand.');
  });
  test("it is read-only: value, attributes and style are as they were", () => {
    const el = limited("input", "5", "abcdefghij");
    el.style.outline = "2px solid red";
    audit(el);
    expect(el.value).toBe("abcdefghij");
    expect(el.getAttribute("maxlength")).toBe("5");
    expect(el.style).toEqual({ outline: "2px solid red" });
  });
  test("a value exactly at the limit, or under it, is not reported", () => {
    expect(audit(limited("input", "5", "abcde")).missedCount).toBe(0);
    expect(audit(limited("input", "5", "abcd")).missedCount).toBe(0);
  });
  test("limit 0 reports any value; an empty field is not over a limit of 0", () => {
    expect(audit(limited("input", "0", "x")).missed[0]!.reason).toBe("too_long");
    expect(audit(limited("input", "0", "")).missedCount).toBe(0);
  });
  test("no limit, a negative or a malformed one is no finding", () => {
    for (const lim of [null, "-1", "abc", ""]) expect(audit(limited("input", lim, "x".repeat(9000))).missedCount).toBe(0);
  });
  test("a textarea is checked the same way", () => {
    const over = audit(limited("textarea", "10", "x".repeat(11)), { kind: "textarea" });
    expect(over.missed[0]).toMatchObject({ reason: "too_long", kind: "textarea" });
    expect(audit(limited("textarea", "10", "x".repeat(10)), { kind: "textarea" }).missedCount).toBe(0);
  });
  test("a contenteditable has no maxlength concept and is never reported", () => {
    const el = document.createElement("div");
    el.setAttribute("maxlength", "3");
    el.textContent = "a much longer answer";
    expect(audit(el, {}, "contenteditable").missedCount).toBe(0);
  });
  test("a limit that changes after render is read at audit time", () => {
    const el = limited("input", "100", "abcdef");
    const ref = mockRef({ label: "About you" }, el);
    expect(auditForm([ref]).missedCount).toBe(0);
    el.setAttribute("maxlength", "3");
    expect(auditForm([ref]).missed[0]!.reason).toBe("too_long");
    el.setAttribute("maxlength", "6");
    expect(auditForm([ref]).missedCount).toBe(0);
  });
  test("a control that exposes maxLength is read from the property", () => {
    const el = limited("input", null, "abcdef");
    Object.defineProperty(el, "maxLength", { value: 3, configurable: true });
    expect(audit(el).missed[0]!.reason).toBe("too_long");
    Object.defineProperty(el, "maxLength", { value: -1, configurable: true });
    expect(audit(el).missedCount).toBe(0);
  });
  test("surrogate pairs and combining marks are counted as the browser counts them", () => {
    const emoji = "\u{1F600}";
    expect(audit(limited("input", "3", `a${emoji}`)).missedCount).toBe(0);
    expect(audit(limited("input", "3", `ab${emoji}`)).missed[0]!.description).toContain("holds 4 characters but allows 3");
    expect(audit(limited("input", "1", "é")).missed[0]!.reason).toBe("too_long");
    expect(audit(limited("input", "1", "é")).missedCount).toBe(0);
  });
  test("types maxlength does not apply to are not reported", () => {
    const num = limited("input", "2", "12345");
    num.type = "number";
    expect(audit(num).missedCount).toBe(0);
    const email = limited("input", "4", "a@example.com");
    email.type = "email";
    expect(audit(email).missed[0]!.reason).toBe("too_long");
  });
  test("every field is reported alongside the audit's other findings, in the same format", () => {
    const refs = [
      mockRef({ label: "Full Name", required: true }, limited("input", null, "")),
      mockRef({ label: "Bio" }, limited("textarea", "5", "abcdefghij")),
      mockRef({ label: "Email" }, (() => { const e = limited("input", null, "x"); e.setAttribute("aria-invalid", "true"); return e; })()),
      mockRef({ label: "Pitch" }, limited("textarea", "2", "abc")),
    ];
    const report = auditForm(refs);
    expect(report.totalFields).toBe(4);
    expect(report.missed.map(m => [m.refIndex, m.reason])).toEqual([[0, "empty_required"], [1, "too_long"], [2, "invalid"], [3, "too_long"]]);
    expect(report.missed.map(m => m.id)).toEqual(["missed-0", "missed-1", "missed-2", "missed-3"]);
  });
  test("a field that is both over its limit and flagged invalid is reported once, as too long", () => {
    const el = limited("input", "3", "abcdef");
    el.setAttribute("aria-invalid", "true");
    const report = audit(el);
    expect(report.missedCount).toBe(1);
    expect(report.missed[0]!.reason).toBe("too_long");
  });
  test("each control of a split field is checked", () => {
    const area = limited("input", "3", "555");
    const number = limited("input", "4", "0100123");
    const ref = mockRef({ label: "Phone" }, area);
    ref.els = [area, number];
    ref.widget = "split-phone";
    const report = auditForm([ref]);
    expect(report.missed).toHaveLength(1);
    expect(report.missed[0]!.reason).toBe("too_long");
    expect(report.missed[0]!.description).toContain("holds 7 characters but allows 4");
  });
});

describe("an upload the page took and then cleared", () => {
  /** An Ashby-style submit row: the widget sends the file itself and empties the input. */
  function emptied(name = "resume-upload", automationId = "") {
    const el = document.createElement("input");
    el.type = "file";
    el.name = name;
    if (automationId) el.setAttribute("data-automation-id", automationId);
    return el;
  }
  const withFiles = (el: HTMLInputElement, n: number) => Object.defineProperty(el, "files", { value: { length: n }, configurable: true });
  const change = (target: Element, isTrusted: boolean) => ({ isTrusted, target }) as unknown as Event;
  const required = (el: HTMLInputElement, label = "Resume") => mockRef({ kind: "file", label, name: el.name, required: true }, el);

  test("a trusted change that had a file counts as attached after the widget clears the input", () => {
    const el = emptied("trusted-one");
    withFiles(el, 1);
    noteFileChange(change(el, true));
    withFiles(el, 0); // the widget uploaded by XHR and reset the input
    expect(hasValue(required(el))).toBe(true);
    expect(auditForm([required(el)]).missed).toEqual([]);
  });

  test("the same field re-rendered as a new element is still attached (field identity)", () => {
    const first = emptied("trusted-rerender");
    withFiles(first, 1);
    noteFileChange(change(first, true));
    const again = emptied("trusted-rerender");
    expect(hasValue(required(again))).toBe(true);
    expect(hasValue(required(emptied("another-field")))).toBe(false);
  });

  test("a change event a script made (not trusted) does not count", () => {
    const el = emptied("synthetic-one");
    withFiles(el, 1);
    noteFileChange(change(el, false));
    withFiles(el, 0);
    expect(hasValue(required(el))).toBe(false);
    expect(auditForm([required(el)]).missed.map(m => m.reason)).toEqual(["unattached_file"]);
  });

  test("the document watcher listens once, in the capture phase, and counts only trusted changes", () => {
    const el = emptied("synthetic-dispatched");
    const heard: { type: string; fn: (e: Event) => void; capture: unknown }[] = [];
    const doc = { addEventListener: (type: string, fn: (e: Event) => void, capture: unknown) => heard.push({ type, fn, capture }) } as unknown as Document;
    watchUploads(doc);
    watchUploads(doc); // once per document
    expect(heard.map(h => [h.type, h.capture])).toEqual([["change", true]]);
    withFiles(el, 1);
    heard[0]!.fn(new Event("change")); // a dispatched event has no target here and is never isTrusted
    heard[0]!.fn(change(el, false));
    withFiles(el, 0);
    expect(hasValue(required(el))).toBe(false);
    withFiles(el, 1);
    heard[0]!.fn(change(el, true)); // the same listener counts the owner's change
    withFiles(el, 0);
    expect(hasValue(required(el))).toBe(true);
  });

  test("a trusted change with no file is not an upload, and it forgets an earlier one", () => {
    const el = emptied("trusted-zero");
    withFiles(el, 0);
    noteFileChange(change(el, true));
    expect(hasValue(required(el))).toBe(false);
    withFiles(el, 1);
    noteFileChange(change(el, true));
    withFiles(el, 0);
    noteFileChange(change(el, true)); // the owner removed the file
    expect(hasValue(required(el))).toBe(false);
  });

  test("Vani's own successful attach counts; a field that is not a file input never does", () => {
    const el = emptied("vani-attached");
    noteVaniAttach(el);
    expect(hasValue(required(el))).toBe(true);
    const text = document.createElement("input");
    text.name = "text-field";
    withFiles(text, 1);
    noteFileChange(change(text, true));
    expect(hasValue(mockRef({ kind: "text", name: "text-field" }, text))).toBe(false);
    noteFileChange(change(document.createElement("div"), true)); // a non-input target is ignored, not a throw
    noteFileChange({ isTrusted: true } as unknown as Event);
  });

  test("a field with no name and no automation id is remembered by element only", () => {
    const a = emptied("");
    const b = emptied("");
    withFiles(a, 1);
    noteFileChange(change(a, true));
    withFiles(a, 0);
    expect(hasValue(required(a))).toBe(true);
    expect(hasValue(required(b))).toBe(false);
  });

  test("the memory is bounded", () => {
    for (let i = 0; i < 500; i++) {
      const el = emptied(`flood-${i}`);
      withFiles(el, 1);
      noteFileChange(change(el, true));
    }
    expect(hasValue(required(emptied("flood-0")))).toBe(false);
    expect(hasValue(required(emptied("flood-499")))).toBe(true);
  });

  test("uploadedFields is scoped by origin and pathname across SPA routes", () => {
    resetUploadedFields();
    const onPage = (origin: string, pathname: string, name: string) => {
      const el = emptied(name);
      (el as any).ownerDocument = { location: { origin, pathname } };
      return el;
    };
    const job1 = onPage("https://boards.greenhouse.io", "/acme/jobs/100", "resume");
    withFiles(job1, 1);
    noteFileChange(change(job1, true));
    withFiles(job1, 0);

    // Same page re-rendered input still matches
    const job1Rerender = onPage("https://boards.greenhouse.io", "/acme/jobs/100", "resume");
    expect(hasValue(required(job1Rerender))).toBe(true);

    // Different pathname on same origin must NOT reuse job1's upload memory
    const job2 = onPage("https://boards.greenhouse.io", "/acme/jobs/200", "resume");
    expect(hasValue(required(job2))).toBe(false);
    expect(auditForm([required(job2)]).missed.map(m => m.reason)).toEqual(["unattached_file"]);

    // Different origin with same pathname must NOT reuse job1's upload memory
    const otherOrigin = onPage("https://jobs.lever.co", "/acme/jobs/100", "resume");
    expect(hasValue(required(otherOrigin))).toBe(false);
  });

  test("resetUploadedFields clears both element and field-identity upload memory", () => {
    resetUploadedFields();
    const el = emptied("reset-resume");
    (el as any).ownerDocument = { location: { origin: "https://jobs.ashbyhq.com", pathname: "/acme/apply" } };
    noteVaniAttach(el);
    expect(hasValue(required(el))).toBe(true);

    resetUploadedFields();
    expect(hasValue(required(el))).toBe(false);
    expect(auditForm([required(el)]).missed.map(m => m.reason)).toEqual(["unattached_file"]);
  });

  test("hasUploadedPreview detects single-input container previews and ignores multi-input containers", () => {
    const singleContainer = document.createElement("div");
    const singleInput = emptied("single-resume");
    const visiblePill = document.createElement("span");
    visiblePill.textContent = "Resume_Test.pdf";
    singleContainer.querySelectorAll = ((sel: string) =>
      sel === "input[type='file']" ? [singleInput] : sel.includes("file-name") ? [visiblePill] : []
    ) as any;
    singleInput.closest = () => singleContainer;
    expect(hasUploadedPreview(singleInput)).toBe(true);

    const emptyContainer = document.createElement("div");
    const emptyInput = emptied("empty-resume");
    emptyContainer.querySelectorAll = ((sel: string) => (sel === "input[type='file']" ? [emptyInput] : [])) as any;
    emptyInput.closest = () => emptyContainer;
    expect(hasUploadedPreview(emptyInput)).toBe(false);

    const sharedContainer = document.createElement("div");
    const a = emptied("shared-a");
    const b = emptied("shared-b");
    sharedContainer.querySelectorAll = ((sel: string) =>
      sel === "input[type='file']" ? [a, b] : sel.includes("file-name") ? [visiblePill] : []
    ) as any;
    a.closest = () => sharedContainer;
    expect(hasUploadedPreview(a)).toBe(false);
  });

  test("hasUploadedPreview rejects hidden, empty, placeholder, and hidden-ancestor previews, and falls back to static checks without defaultView", () => {
    const makeContainerWith = (previews: any[], opts?: { computedVisibility?: string; omitView?: boolean }) => {
      const view = opts?.omitView ? undefined : {
        getComputedStyle: (el: any) => ({
          display: el._computedDisplay ?? "block",
          visibility: el._computedVisibility ?? opts?.computedVisibility ?? "visible",
          opacity: "1",
        }),
      };
      const ownerDocument = { defaultView: view };
      const container: any = document.createElement("div");
      container.ownerDocument = ownerDocument;
      const input = emptied("preview-check");
      input.ownerDocument = ownerDocument;
      for (const p of previews) {
        p.ownerDocument = ownerDocument;
        if (!p.parentElement) p.parentElement = container;
      }
      container.querySelectorAll = ((sel: string) =>
        sel === "input[type='file']" ? [input] : sel.includes("file-name") ? previews : []
      ) as any;
      input.closest = () => container;
      return { input, container };
    };

    const previewWith = (text: string, attrs: Record<string, string> = {}, extra: Record<string, unknown> = {}) => {
      const el: any = document.createElement("span");
      el.textContent = text;
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
      Object.assign(el, extra);
      return el;
    };

    // Static hidden attributes, classes, inline display:none
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf", { hidden: "" })]).input)).toBe(false);
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf", { "aria-hidden": "true" })]).input)).toBe(false);
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf", { inert: "" })]).input)).toBe(false);
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf", { class: "file-name sr-only" })]).input)).toBe(false);
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf", { style: "display: none" })]).input)).toBe(false);

    // Computed visibility: hidden via defaultView.getComputedStyle
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf")], { computedVisibility: "hidden" }).input)).toBe(false);

    // Hidden ancestor above preview node
    const hiddenAncestor: any = document.createElement("div");
    hiddenAncestor.setAttribute("hidden", "");
    const childPreview = previewWith("Resume.pdf");
    childPreview.parentElement = hiddenAncestor;
    expect(hasUploadedPreview(makeContainerWith([childPreview]).input)).toBe(false);

    // Fallback to isHiddenStatic when ownerDocument.defaultView is absent
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf", { hidden: "" })], { omitView: true }).input)).toBe(false);
    expect(hasUploadedPreview(makeContainerWith([previewWith("Resume.pdf")], { omitView: true }).input)).toBe(true);

    // Empty text and empty-state placeholders
    for (const placeholder of ["", "   ", "No file chosen", "No file selected", "None", "N/A", "---"]) {
      expect(hasUploadedPreview(makeContainerWith([previewWith(placeholder)]).input)).toBe(false);
    }

    // Non-empty aria-label or title when textContent is empty
    expect(hasUploadedPreview(makeContainerWith([previewWith("", { "aria-label": "Resume_Test.pdf" })]).input)).toBe(true);
    expect(hasUploadedPreview(makeContainerWith([previewWith("", { title: "Cover_Letter.pdf" })]).input)).toBe(true);
    expect(hasUploadedPreview(makeContainerWith([previewWith("", { "aria-label": "No file chosen" })]).input)).toBe(false);

    // Earlier hidden sibling does not mask a later visible sibling with non-empty file text
    const hiddenFirst = previewWith("Stale.pdf", { hidden: "" });
    const emptySecond = previewWith("No file chosen");
    const visibleThird = previewWith("Resume_Final.pdf");
    expect(hasUploadedPreview(makeContainerWith([hiddenFirst, emptySecond, visibleThird]).input)).toBe(true);

    // hasValue and auditForm treat hidden/empty previews as unattached
    const hiddenCase = makeContainerWith([previewWith("Resume.pdf", { hidden: "" })]).input;
    expect(hasValue(required(hiddenCase))).toBe(false);
    expect(auditForm([required(hiddenCase)]).missed.map(m => m.reason)).toEqual(["unattached_file"]);
  });
});

describe("form audit: aria-pressed toggle buttons", () => {
  test("hasValue checks aria-pressed for radio groups and checkboxes", () => {
    const yesBtn = document.createElement("button");
    yesBtn.setAttribute("aria-pressed", "false");
    const noBtn = document.createElement("button");
    noBtn.setAttribute("aria-pressed", "false");
    const radioRef: FieldRef = {
      ...mockRef({ kind: "radio", label: "Need sponsorship?", options: ["Yes", "No"], required: true }, yesBtn),
      els: [yesBtn, noBtn],
      widget: "aria-radio",
    };

    expect(hasValue(radioRef)).toBe(false);
    yesBtn.setAttribute("aria-pressed", "true");
    expect(hasValue(radioRef)).toBe(true);

    const toggle = document.createElement("button");
    toggle.setAttribute("aria-pressed", "false");
    const cbRef: FieldRef = {
      ...mockRef({ kind: "checkbox", label: "Subscribe", required: true }, toggle),
      els: [toggle],
      widget: "aria-checkbox",
    };
    expect(hasValue(cbRef)).toBe(false);
    toggle.setAttribute("aria-pressed", "true");
    expect(hasValue(cbRef)).toBe(true);
  });

  test("a required checkbox the page reads as \"no\" is still missing", () => {
    // extract.ts reads an unticked lone checkbox as ["no"] and a ticked one as ["yes"].
    const box = createMockEl("input");
    box.type = "checkbox";
    const ref = mockRef({ kind: "checkbox", label: "I certify", required: true, value: ["no"] }, box);
    expect(hasValue(ref)).toBe(false);
    const audit = auditForm([ref]);
    expect(audit.isReadyToSubmit).toBe(false);
    expect(audit.missed.map(m => m.reason)).toEqual(["empty_required"]);

    // Ticked since the scan: the page decides, not the stale reading.
    box.checked = true;
    expect(hasValue(ref)).toBe(true);
    expect(hasValue(mockRef({ kind: "checkbox", value: ["yes"] }, createMockEl("input")))).toBe(true);
  });

  test("auditForm counts required aria-pressed groups and flags unselected as empty_required", () => {
    const yesBtn = document.createElement("button");
    yesBtn.setAttribute("aria-pressed", "false");
    const noBtn = document.createElement("button");
    noBtn.setAttribute("aria-pressed", "false");
    const radioRef: FieldRef = {
      ...mockRef({ kind: "radio", label: "Authorized to work?", options: ["Yes", "No"], required: true }, yesBtn),
      els: [yesBtn, noBtn],
      widget: "aria-radio",
    };

    const before = auditForm([radioRef]);
    expect(before.totalFields).toBe(1);
    expect(before.missedCount).toBe(1);
    expect(before.isReadyToSubmit).toBe(false);
    expect(before.missed[0]?.reason).toBe("empty_required");

    noBtn.setAttribute("aria-pressed", "true");
    const after = auditForm([radioRef]);
    expect(after.totalFields).toBe(1);
    expect(after.missedCount).toBe(0);
    expect(after.isReadyToSubmit).toBe(true);
  });

  test("auditForm includes challenge_gate entry and marks isReadyToSubmit false when a gate is active", () => {
    const filled = document.createElement("input");
    filled.value = "Jane Doe";
    const ref = mockRef({ label: "Full Name", required: true }, filled);

    const report = auditForm([ref], {
      kind: "mfa",
      provider: "otp",
      label: "MFA verification",
      description: "Complete the multi-factor verification prompt on this page before continuing.",
    });
    expect(report.isReadyToSubmit).toBe(false);
    expect(report.missedCount).toBe(1);
    expect(report.challengeGate?.kind).toBe("mfa");
    expect(report.missed[0]?.reason).toBe("challenge_gate");
    expect(report.missed[0]?.refIndex).toBe(-1);
  });
});

describe("multi-element isInvalid and portal validation banner audit", () => {
  test("isInvalid inspects secondary controls at ref.els[1+] for split-date, split-phone, radio, and checkbox groups", () => {
    // Split-date: valid month at els[0], invalid year (aria-invalid) at els[1]
    const monthEl = createMockEl("input");
    monthEl.value = "05";
    const yearEl = createMockEl("input");
    yearEl.value = "99";
    yearEl.setAttribute("aria-invalid", "true");
    const splitDateRef: FieldRef = {
      ...mockRef({ kind: "date", label: "Start Date", required: true, value: ["2024-05-01"] }, monthEl),
      els: [monthEl, yearEl],
      widget: "split-date",
      parts: ["month", "year"],
    };
    expect(isInvalid(splitDateRef)).toBe(true);
    const dateAudit = auditForm([splitDateRef]);
    expect(dateAudit.isReadyToSubmit).toBe(false);
    expect(dateAudit.missed[0]?.reason).toBe("invalid");

    // Split-phone: valid country code at els[0], invalid number (HTML5 patternMismatch) at els[1]
    const codeEl = createMockEl("input");
    codeEl.value = "+1";
    const numEl = createMockEl("input");
    numEl.value = "abc";
    numEl.validity = { patternMismatch: true };
    const splitPhoneRef: FieldRef = {
      ...mockRef({ kind: "tel", label: "Phone", required: true, value: ["+1abc"] }, codeEl),
      els: [codeEl, numEl],
      widget: "split-phone",
      parts: ["code", "number"],
    };
    expect(isInvalid(splitPhoneRef)).toBe(true);
    expect(auditForm([splitPhoneRef]).isReadyToSubmit).toBe(false);

    // Radio group: second radio has error class
    const r1 = createMockEl("input");
    r1.type = "radio";
    r1.checked = true;
    const r2 = createMockEl("input");
    r2.type = "radio";
    r2.classList.add("is-invalid");
    const radioRef: FieldRef = {
      ...mockRef({ kind: "radio", label: "Work Auth", required: true }, r1),
      els: [r1, r2],
      widget: "native",
    };
    expect(isInvalid(radioRef)).toBe(true);
    expect(auditForm([radioRef]).isReadyToSubmit).toBe(false);

    // Checkbox group: third checkbox fails checkValidity
    const c1 = createMockEl("input");
    c1.type = "checkbox";
    c1.checked = true;
    const c2 = createMockEl("input");
    c2.type = "checkbox";
    const c3 = createMockEl("input");
    c3.type = "checkbox";
    c3.checkValidity = () => false;
    const cbRef: FieldRef = {
      ...mockRef({ kind: "checkbox", label: "Agreements", required: true }, c1),
      els: [c1, c2, c3],
      widget: "native",
    };
    expect(isInvalid(cbRef)).toBe(true);
    expect(auditForm([cbRef]).isReadyToSubmit).toBe(false);
  });

  test("auditForm blocks readiness when visible [role='alert'], Workday errorMessage, or ATS error banners exist", () => {
    const filled = createMockEl("input");
    filled.value = "Jane";
    const ref = mockRef({ label: "First Name", required: true }, filled);

    const makeBanner = (text: string, attrs: Record<string, string> = {}, extra: Record<string, unknown> = {}) => {
      const el = createMockEl("div");
      el.textContent = text;
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
      Object.assign(el, extra);
      return el;
    };

    const alertBanner = makeBanner("Please correct the highlighted fields before continuing.", { role: "alert" });
    const wdBanner = makeBanner("Error: Start Date must be before End Date.", { "data-automation-id": "errorMessage" });
    const root = { querySelectorAll: () => [alertBanner, wdBanner] };

    const report = auditForm([ref], [root]);
    expect(report.missedCount).toBe(0);
    expect(report.errorBanners).toEqual([
      "Please correct the highlighted fields before continuing.",
      "Error: Start Date must be before End Date.",
    ]);
    expect(report.isReadyToSubmit).toBe(false);
  });

  test("auditForm ignores hidden templates, zero-size containers, and confirmation phrases", () => {
    const filled = createMockEl("input");
    filled.value = "Jane";
    const ref = mockRef({ label: "First Name", required: true }, filled);

    const hiddenAttr = createMockEl("div");
    hiddenAttr.setAttribute("role", "alert");
    hiddenAttr.setAttribute("hidden", "");
    hiddenAttr.textContent = "Hidden template error";

    const hiddenStyle = createMockEl("div");
    hiddenStyle.setAttribute("role", "alert");
    hiddenStyle.setAttribute("style", "display: none");
    hiddenStyle.textContent = "Display none error";

    const ariaHidden = createMockEl("div");
    ariaHidden.setAttribute("role", "alert");
    ariaHidden.setAttribute("aria-hidden", "true");
    ariaHidden.textContent = "Aria hidden error";

    const zeroSize = createMockEl("div");
    zeroSize.setAttribute("role", "alert");
    zeroSize.offsetWidth = 0;
    zeroSize.offsetHeight = 0;
    zeroSize.textContent = "Zero size alert";

    const insideTemplate = createMockEl("div");
    insideTemplate.setAttribute("role", "alert");
    insideTemplate.textContent = "Template child error";
    const templateParent = createMockEl("template");
    insideTemplate.parentElement = templateParent;

    const confirmationAlert = createMockEl("div");
    confirmationAlert.setAttribute("role", "alert");
    confirmationAlert.textContent = "Thank you for your application! Your application has been submitted.";

    const root = {
      querySelectorAll: () => [hiddenAttr, hiddenStyle, ariaHidden, zeroSize, insideTemplate, confirmationAlert],
    };

    const report = auditForm([ref], [root]);
    expect(report.missedCount).toBe(0);
    expect(report.errorBanners).toBeUndefined();
    expect(report.isReadyToSubmit).toBe(true);
  });
});


