// The pure rules of Workday's upload widget (wdupload.ts). Its DOM behaviour (scan, send, confirm, never twice) is checked in a real
// browser by test/workdayresume.html. Every label here is synthetic.
import { describe, expect, test } from "bun:test";
import {
  UPLOAD_CONFIRM_MS,
  clearUploadState,
  getUploadState,
  hasWorkdayUploadMarker,
  noteUploadPending,
  pruneDisconnectedUploads,
  readsAsApplicationDoc,
  resetUploadsSent,
  setUploadState,
  uploadChanged,
  uploadFailed,
  uploadSlotKey,
  uploadSnapshot,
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

  test("uploadSlotKey disambiguates shared data-testid inputs by section label and DOM ordinal and survives in-place re-render", () => {
    resetUploadsSent();
    const docInputs: any[] = [];
    const doc: any = {
      location: { origin: "https://jobs.example", pathname: "/apply/1" },
      querySelectorAll: (sel: string) => (sel === "input[type='file']" ? docInputs : []),
    };
    const makeSharedInput = (sectionLabel?: string) => {
      const attrs: Record<string, string> = { "data-testid": "file-input" };
      const section: any = sectionLabel
        ? {
          localName: "section",
          parentElement: null,
          getAttribute: () => null,
          querySelector: () => ({ textContent: sectionLabel }),
          querySelectorAll: () => [el],
        }
        : null;
      const el: any = {
        localName: "input",
        type: "file",
        name: "",
        id: "",
        isConnected: true,
        ownerDocument: doc,
        parentElement: section,
        getRootNode: () => doc,
        getAttribute: (k: string) => attrs[k] ?? null,
        closest: () => null,
      };
      return el as HTMLInputElement;
    };

    const resume = makeSharedInput("Resume");
    const cover = makeSharedInput("Cover Letter");
    docInputs.push(resume, cover);

    const resumeKey = uploadSlotKey(resume);
    const coverKey = uploadSlotKey(cover);
    expect(resumeKey.key).not.toBeNull();
    expect(coverKey.key).not.toBeNull();
    expect(resumeKey.key).not.toBe(coverKey.key);

    // Replace resume input in place (React re-render)
    const resumeRerendered = makeSharedInput("Resume");
    docInputs[0] = resumeRerendered;
    expect(uploadSlotKey(resumeRerendered).key).toBe(resumeKey.key);

    // Bare inputs with no section labels still disambiguate via DOM ordinal
    docInputs.length = 0;
    const bareA = makeSharedInput();
    const bareB = makeSharedInput();
    docInputs.push(bareA, bareB);
    expect(uploadSlotKey(bareA).key).not.toBe(uploadSlotKey(bareB).key);
  });

  test("uploadChanged rejects Workday spinners and error banners, accepts file-upload-item or non-error delete row, and uploadFailed detects error banners", () => {
    resetUploadsSent();
    const makeNode = (tag: string, attrs: Record<string, string> = {}, text = "", children: any[] = []) => {
      const node: any = {
        localName: tag,
        tagName: tag.toUpperCase(),
        id: attrs.id ?? "",
        isConnected: true,
        parentElement: null,
        textContent: text,
        children,
        getAttribute: (k: string) => attrs[k] ?? null,
        hasAttribute: (k: string) => k in attrs,
        contains: (other: any) => other === node || children.some(c => c === other || c.contains?.(other)),
        querySelector: (sel: string) => {
          const all = walk(node);
          return all.find(n => matchesSel(n, sel)) ?? null;
        },
        querySelectorAll: (sel: string) => walk(node).filter(n => matchesSel(n, sel)),
      };
      for (const c of children) c.parentElement = node;
      return node;
    };
    const walk = (root: any): any[] => {
      const out: any[] = [];
      for (const c of root.children ?? []) {
        out.push(c, ...walk(c));
      }
      return out;
    };
    const matchesSel = (n: any, sel: string): boolean => {
      return sel.split(",").map(s => s.trim()).some(part => {
        if (part === "[data-automation-id='file-upload-item']") return n.getAttribute("data-automation-id") === "file-upload-item";
        if (part === "[data-automation-id='select-files']") return n.getAttribute("data-automation-id") === "select-files";
        if (part === "[data-automation-id='attachments-FileUpload']") return n.getAttribute("data-automation-id") === "attachments-FileUpload";
        if (part === "[data-automation-id='file-upload-drop-zone']") return n.getAttribute("data-automation-id") === "file-upload-drop-zone";
        if (part === "[data-automation-id]") return n.hasAttribute("data-automation-id");
        if (part === "button") return n.localName === "button";
        if (part === "[role='button']") return n.getAttribute("role") === "button";
        if (part === "[role='alert']") return n.getAttribute("role") === "alert";
        if (part === "[aria-invalid='true']") return n.getAttribute("aria-invalid") === "true";
        if (part === "[class*='error']") return (n.getAttribute("class") ?? "").includes("error");
        if (part === "[class*='alert']") return (n.getAttribute("class") ?? "").includes("alert");
        return false;
      });
    };

    const selectBtn = makeNode("button", { "data-automation-id": "select-files" }, "Select files");
    const input = makeNode("input", { "data-automation-id": "file-upload-input-ref" });
    input.type = "file";
    const root = makeNode("div", { role: "group", "aria-labelledby": "Resume/CV-section" }, "", [selectBtn, input]);
    input.closest = (sel: string) => (sel.includes("[role=group]") ? root : null);

    const before = uploadSnapshot(root);

    // Loading spinner with data-automation-id must NOT confirm upload
    const spinner = makeNode("div", { "data-automation-id": "loading-spinner", role: "progressbar", "aria-busy": "true" }, "Uploading...");
    spinner.parentElement = root;
    root.children.push(spinner);
    expect(uploadChanged(root, before, input)).toBe(false);
    expect(uploadFailed(root, before, input)).toBe(false);
    expect(hasWorkdayUploadMarker(input)).toBe(false);

    // Error banner with data-automation-id (even with a dismiss/remove button inside) must NOT confirm upload and MUST trigger uploadFailed
    const bannerBtn = makeNode("button", { "aria-label": "Remove error" }, "x");
    const banner = makeNode("div", { "data-automation-id": "errorBanner", role: "alert" }, "Upload failed", [bannerBtn]);
    banner.parentElement = root;
    root.children.push(banner);
    expect(uploadChanged(root, before, input)).toBe(false);
    expect(uploadFailed(root, before, input)).toBe(true);
    expect(hasWorkdayUploadMarker(input)).toBe(false);

    // Calling setUploadState("confirmed") without a positive marker must never wedge uploadWasSent
    noteUploadPending(input);
    setUploadState(input, "confirmed");
    expect(uploadWasSent(input)).toBe(false);

    // Adding a non-error attachment row with a Delete/Remove button confirms upload
    root.children.splice(root.children.indexOf(spinner), 1);
    root.children.splice(root.children.indexOf(banner), 1);
    const removeBtn = makeNode("button", { "aria-label": "Remove" }, "Remove");
    const row = makeNode("div", { "data-automation-id": "attachment-row" }, "Resume_Test.pdf", [removeBtn]);
    row.parentElement = root;
    root.children.push(row);
    expect(uploadChanged(root, before, input)).toBe(true);
    expect(uploadFailed(root, before, input)).toBe(false);
    expect(hasWorkdayUploadMarker(input)).toBe(true);

    // Once confirmed, removing the row clears uploadWasSent so retry is allowed
    noteUploadPending(input);
    setUploadState(input, "confirmed");
    expect(uploadWasSent(input)).toBe(true);
    root.children.splice(root.children.indexOf(row), 1);
    expect(uploadWasSent(input)).toBe(false);
  });
});
