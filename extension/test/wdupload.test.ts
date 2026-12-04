// The pure rules of Workday's upload widget (wdupload.ts). Its DOM behaviour (scan, send, confirm, never twice) is checked in a real
// browser by test/workdayresume.html. Every label here is synthetic.
import { describe, expect, test } from "bun:test";
import { UPLOAD_CONFIRM_MS, readsAsApplicationDoc, uploadWaitMs } from "../src/wdupload";
import { FILL_SOFT_MS } from "../src/fill";

describe("readsAsApplicationDoc", () => {
  test.each(["Resume/CV", "Resume", "Résumé", "Upload your CV", "Curriculum Vitae", "Cover Letter", "Cover letter (optional)"])("%p is a document Fill attaches", label => {
    expect(readsAsApplicationDoc(label)).toBe(true);
  });
  test.each(["Transcript", "Other Documents", "Portfolio", "Certificate", "Cover", "Letter of recommendation", "", "Select files"])("%p is left unseen", label => {
    expect(readsAsApplicationDoc(label)).toBe(false);
  });
  test("a very long label is read only in part", () => expect(readsAsApplicationDoc("x ".repeat(400) + "resume")).toBe(false));
});

describe("uploadWaitMs", () => {
  test("its own bound when there is no deadline", () => expect(uploadWaitMs(UPLOAD_CONFIRM_MS, undefined, 5)).toBe(UPLOAD_CONFIRM_MS));
  test("never past the deadline, and never negative", () => {
    expect(uploadWaitMs(UPLOAD_CONFIRM_MS, 1_000, 400)).toBe(600);
    expect(uploadWaitMs(UPLOAD_CONFIRM_MS, 1_000, 1_000)).toBe(0);
    expect(uploadWaitMs(UPLOAD_CONFIRM_MS, 1_000, 9_000)).toBe(0);
  });
  test("an attach that starts at any time before the soft deadline ends by it", () => {
    for (const t of [0, 1, 3_999, 4_001, FILL_SOFT_MS - 1, FILL_SOFT_MS]) expect(t + uploadWaitMs(UPLOAD_CONFIRM_MS, FILL_SOFT_MS, t)).toBeLessThanOrEqual(FILL_SOFT_MS);
  });
});
