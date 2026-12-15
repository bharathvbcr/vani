// The pure rules of Workday's upload widget (wdupload.ts). Its DOM behaviour (scan, send, confirm, never twice) is checked in a real
// browser by test/workdayresume.html. Every label here is synthetic.
import { describe, expect, test } from "bun:test";
import {
  UPLOAD_CONFIRM_MS,
  clearUploadState,
  getUploadState,
  noteUploadPending,
  pruneDisconnectedUploads,
  readsAsApplicationDoc,
  resetUploadsSent,
  setUploadState,
  uploadWaitMs,
  uploadWasSent,
} from "../src/wdupload";
import { FILL_SOFT_MS } from "../src/fill";

function makeInput(opts: { origin?: string; pathname?: string; name?: string; id?: string; auto?: string; connected?: boolean } = {}) {
  const attrs: Record<string, string> = {};
  if (opts.auto) attrs["data-automation-id"] = opts.auto;
  return {
    localName: "input",
    type: "file",
    name: opts.name ?? "",
    id: opts.id ?? "",
    isConnected: opts.connected ?? true,
    ownerDocument: { location: { origin: opts.origin ?? "https://jobs.example", pathname: opts.pathname ?? "/apply" } },
    getAttribute: (k: string) => attrs[k] ?? null,
    closest: () => null,
  } as unknown as HTMLInputElement;
}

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

describe("unified upload lifecycle tracker", () => {
  test("tracks pending, confirmed, unconfirmed, and refused states for non-Workday inputs keyed by origin+pathname+identity", () => {
    resetUploadsSent();
    const el1 = makeInput({ name: "resume", auto: "resume-upload" });
    const elSameIdentity = makeInput({ name: "resume", auto: "resume-upload" });
    const elOtherPath = makeInput({ pathname: "/apply/other", name: "resume", auto: "resume-upload" });

    noteUploadPending(el1);
    expect(getUploadState(el1)).toBe("pending");
    expect(uploadWasSent(el1)).toBe(true);
    expect(uploadWasSent(elSameIdentity)).toBe(true);
    expect(uploadWasSent(elOtherPath)).toBe(false);

    setUploadState(el1, "confirmed");
    expect(getUploadState(el1)).toBe("confirmed");
    expect(uploadWasSent(el1, () => true)).toBe(true);

    setUploadState(el1, "refused");
    expect(getUploadState(el1)).toBe("refused");
    expect(uploadWasSent(el1)).toBe(false);

    setUploadState(el1, "unconfirmed");
    expect(getUploadState(el1)).toBe("unconfirmed");
    expect(uploadWasSent(el1)).toBe(true);

    clearUploadState(el1);
    expect(getUploadState(el1)).toBeNull();
    expect(uploadWasSent(el1)).toBe(false);
  });

  test("falls back to element WeakMap for anonymous inputs without name, id, or automation attributes", () => {
    resetUploadsSent();
    const a = makeInput({});
    const b = makeInput({});
    noteUploadPending(a);
    expect(getUploadState(a)).toBe("pending");
    expect(uploadWasSent(a)).toBe(true);
    expect(uploadWasSent(b)).toBe(false);
    setUploadState(a, "refused");
    expect(uploadWasSent(a)).toBe(false);
  });

  test("pruneDisconnectedUploads drops disconnected inputs while keeping connected ones", () => {
    resetUploadsSent();
    const kept = makeInput({ name: "resume", connected: true });
    const gone = makeInput({ name: "cover_letter", connected: true });
    noteUploadPending(kept);
    setUploadState(kept, "confirmed");
    noteUploadPending(gone);
    setUploadState(gone, "confirmed");

    (gone as unknown as { isConnected: boolean }).isConnected = false;
    pruneDisconnectedUploads();

    expect(getUploadState(kept)).toBe("confirmed");
    expect(uploadWasSent(kept, () => true)).toBe(true);
    expect(getUploadState(gone)).toBeNull();
    expect(uploadWasSent(gone)).toBe(false);
  });
});
