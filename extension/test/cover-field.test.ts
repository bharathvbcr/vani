import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { coverKey, isCoverField, isCoverText, parseCoverGet, runCover } from "../src/cover";
import { parseCoverInfo, parseCoverOpen } from "../src/coverrow";
import { fillAll } from "../src/fill";
import { evaluateCoverGate } from "../src/readback";
import { isResumeField, toBase64 } from "../src/resume";
import type { FieldInfo, FieldRef } from "../src/types";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

const field = (label: string, name = "", automationId = "", kind: FieldInfo["kind"] = "file"): Pick<FieldInfo, "kind" | "label" | "name" | "automationId"> =>
  ({ kind, label, name, automationId });

describe("cover letter fields", () => {
  test("a cover letter file is not a resume, and a combined box is neither", () => {
    expect(isCoverField(field("Cover letter"))).toBe(true);
    expect(isResumeField(field("Cover letter"))).toBe(false);
    expect(isCoverField(field("Resume"))).toBe(false);
    expect(isResumeField(field("Resume"))).toBe(true);
    expect(isCoverField(field("Resume or cover letter"))).toBe(false);
    expect(isResumeField(field("Resume or cover letter"))).toBe(false);
    expect(isCoverField(field("Cover letter or transcript"))).toBe(false);
    expect(isCoverField(field("Other cover letter"))).toBe(false);
    expect(isCoverField(field("CV"))).toBe(false);
    expect(isCoverText(field("Cover letter", "", "", "textarea"))).toBe(true);
    expect(isCoverText(field("Cover letter", "", "", "file"))).toBe(false);
    expect(isCoverField(field(""))).toBe(false);
  });

  test("a missing or damaged letter is no_cover or unavailable, never a resume", () => {
    const missing = parseCoverGet({ found: false });
    const down = parseCoverGet({ error: "down", code: "unreachable" });
    const blank = parseCoverGet({ found: true, body: "  " });
    const none = parseCoverGet(null);
    expect(missing.ok).toBe(false);
    expect(down.ok).toBe(false);
    expect(blank.ok).toBe(false);
    expect(none.ok).toBe(false);
    if (!missing.ok) expect(missing.reason).toBe("no_cover");
    if (!down.ok) expect(down.reason).toBe("cover_unavailable");
    if (!blank.ok) expect(blank.reason).toBe("no_cover");
    if (!none.ok) expect(none.reason).toBe("cover_unavailable");
  });

  test("parseCoverGet validates cover letter filenames with checkResumeName and falls back to Cover_Letter.pdf", () => {
    const valid = parseCoverGet({ found: true, body: "Dear team,", name: "  Acme_Cover.PDF  " });
    expect(valid.ok).toBe(true);
    if (valid.ok) expect(valid.name).toBe("Acme_Cover.PDF");

    const unsafeNames = [
      "../escape.pdf",
      "sub\\escape.pdf",
      "null\u0000byte.pdf",
      "ctrl\u001f.pdf",
      "del\u007f.pdf",
      "c1\u0085nextline.pdf",
      "c1\u009f.pdf",
      "linesep\u2028.pdf",
      "parasep\u2029.pdf",
      "Cover_\u202Efdp.pdf",
      "zwsp\u200B.pdf",
      "a\uFEFFbom.pdf",
      "bad\uD800surrogate.pdf",
      ".pdf",
      "notes.txt",
      "x".repeat(201) + ".pdf",
    ];
    for (const bad of unsafeNames) {
      const parsed = parseCoverGet({ found: true, body: "Dear team,", name: bad });
      expect([bad, parsed.ok]).toEqual([bad, true]);
      if (parsed.ok) expect([bad, parsed.name]).toEqual([bad, "Cover_Letter.pdf"]);
    }
  });

  test("fill asks for the cover letter before the resume and does not give a cover field the resume", () => {
    const fill = readFileSync(join(import.meta.dir, "../src/fill.ts"), "utf8");
    const one = fill.slice(fill.indexOf("const one = async"), fill.indexOf("for (const wave"));
    const coverStart = one.indexOf('kind === "file" && isCoverField');
    const resumeStart = one.indexOf('kind === "file" && getResume && isResumeField');
    expect(coverStart).toBeGreaterThanOrEqual(0);
    expect(resumeStart).toBeGreaterThan(coverStart);
    const coverBranch = one.slice(coverStart, resumeStart);
    expect(coverBranch).not.toContain("getResume");
    expect(coverBranch).toContain("attachCover");
    expect(coverBranch).toContain('reason: "no_cover"');
    const textStart = one.indexOf("isCoverText");
    const textEnd = one.indexOf('kind === "file" ||', textStart);
    const textBranch = one.slice(textStart, textEnd);
    expect(textBranch).toContain("insertCoverBody");
    expect(textBranch).not.toContain("getResume");
  });

  test("coverKey matches all shared joburl.json cases, Workday and LinkedIn normalization vectors", () => {
    const vectors = JSON.parse(
      readFileSync(join(import.meta.dir, "vectors/joburl.json"), "utf8"),
    ) as {
      cases: Array<{ in: string; out: string | null }>;
      workday_cases: Array<{ in: string; out: string }>;
      linkedin_cases: Array<{ in: string; out: string }>;
    };
    expect(vectors.cases.length).toBeGreaterThan(40);
    for (const c of vectors.cases) {
      if (c.in.includes("linkedin.com")) continue;
      expect(coverKey(c.in)).toBe(c.out);
    }
    expect(vectors.workday_cases.length).toBeGreaterThan(10);
    for (const c of vectors.workday_cases) {
      expect(coverKey(c.in)).toBe(c.out);
    }
    expect(vectors.linkedin_cases.length).toBeGreaterThan(10);
    for (const c of vectors.linkedin_cases) {
      expect(coverKey(c.in)).toBe(c.out);
    }
  });

  test("runCover normalizes Workday posting and apply URLs to the same native key", async () => {
    const posting = "https://acme.wd5.myworkdayjobs.com/careers/details/Senior-Software-Engineer_JR123";
    const apply = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Senior-Software-Engineer_JR123/apply/applyManually?utm_source=x";
    const seen: object[] = [];
    const native = async (op: object) => { seen.push(op); return { found: true }; };
    await runCover({ type: "coverGet", url: posting }, native);
    await runCover({ type: "coverGet", url: apply }, native);
    await runCover({ type: "coverInfo", url: apply }, native);
    await runCover({ type: "coverOpen", url: apply }, native);
    const canonical = "https://acme.wd5.myworkdayjobs.com/careers/job/Senior-Software-Engineer_JR123";
    expect(seen).toEqual([
      { op: "coverGet", key: canonical },
      { op: "coverGet", key: canonical },
      { op: "coverInfo", key: canonical },
      { op: "coverOpen", key: canonical },
    ]);
  });

  test("a LinkedIn letter bound under the pre-fold view URL is still found on that page; the canonical key is asked first", async () => {
    const slug = "https://www.linkedin.com/jobs/view/staff-engineer-4489148114";
    const canonical = "https://www.linkedin.com/jobs/view/4489148114";
    for (const type of ["coverGet", "coverInfo", "coverOpen"] as const) {
      const seen: Array<Record<string, unknown>> = [];
      const native = async (op: object) => {
        const o = op as Record<string, unknown>;
        seen.push(o);
        return o.key === slug ? { found: true, body: "Dear team," } : { found: false };
      };
      const got = await runCover({ type, url: `${slug}/?refId=x` }, native);
      expect(seen).toEqual([{ op: type, key: canonical }, { op: type, key: slug }]);
      expect(got).toEqual({ found: true, body: "Dear team," });
    }
  });

  test("the fallback never runs for a found letter, an error, a canonical URL or a shared search page", async () => {
    const slug = "https://www.linkedin.com/jobs/view/staff-engineer-4489148114";
    const cases: Array<[string, unknown, number]> = [
      [slug, { found: true, body: "x" }, 1], // found under the canonical key: one call
      [slug, { error: "down", code: "unreachable" }, 1], // a lookup that could not run is not "not found"
      [slug, null, 1], // nor is a malformed reply
      ["https://www.linkedin.com/jobs/view/4489148114", { found: false }, 1], // already canonical: no older key
      ["https://www.linkedin.com/jobs/search/?currentJobId=4489148114", { found: false }, 1], // the bare search key was shared by every job
      ["https://boards.greenhouse.io/acme/jobs/1", { found: false }, 1],
    ];
    for (const [url, reply, calls] of cases) {
      let n = 0;
      const got = await runCover({ type: "coverGet", url }, async () => { n++; return reply; });
      expect([url, n]).toEqual([url, calls]);
      expect(got).toEqual(reply);
    }
  });

  test("parseCoverInfo and parseCoverOpen validate replies without leaking PDF bytes", () => {
    expect(parseCoverInfo({ found: false })).toEqual({ found: false });
    expect(parseCoverInfo({ error: "down", code: "unreachable" })).toEqual({ error: "the Vani Apply Mac app isn't reachable" });
    expect(parseCoverInfo({ found: true, name: "Cover_Letter.pdf", bytes: 2048, textBytes: 640, pickedAt: "2026-12-13T10:00:00Z" }))
      .toEqual({ found: true, name: "Cover_Letter.pdf", bytes: 2048, textBytes: 640, pickedAt: "2026-12-13T10:00:00Z", hasPDF: true });
    expect(parseCoverInfo({ found: true, name: "../bad.pdf", bytes: 0, textBytes: 500, pickedAt: "2026-12-13T10:00:00Z" }))
      .toEqual({ found: true, name: "Cover_Letter.pdf", bytes: 0, textBytes: 500, pickedAt: "2026-12-13T10:00:00Z", hasPDF: false });
    expect("error" in parseCoverInfo({ found: true, name: "Cover_Letter.pdf", bytes: -1, textBytes: 10 })).toBe(true);

    expect(parseCoverOpen({ ok: true, name: "Cover_Letter.pdf", bytes: 2048 })).toEqual({ ok: true, name: "Cover_Letter.pdf", bytes: 2048 });
    expect(parseCoverOpen({ found: false })).toEqual({ found: false });
    expect(parseCoverOpen({ error: "this letter has no PDF", code: "render" })).toEqual({ error: "this letter has no PDF" });
    expect("error" in parseCoverOpen({ ok: true, name: "Cover_Letter.pdf", bytes: 0 })).toBe(true);
  });

  test("fillAll attaches bound cover-letter PDF, fills cover textarea, and satisfies evaluateCoverGate", async () => {
    const g = globalThis as Record<string, unknown>;
    const saved = {
      document: g.document,
      window: g.window,
      Event: g.Event,
      File: g.File,
      DataTransfer: g.DataTransfer,
      HTMLInputElement: g.HTMLInputElement,
      HTMLTextAreaElement: g.HTMLTextAreaElement,
    };
    try {
      const page = createFakePage("https://boards.greenhouse.io/acme/jobs/123", [], null);
      class FakeEvent {
        type: string;
        bubbles: boolean;
        constructor(type: string, init?: { bubbles?: boolean }) {
          this.type = type;
          this.bubbles = init?.bubbles === true;
        }
      }
      class FakeFile {
        name: string;
        size: number;
        type: string;
        constructor(parts: Array<Uint8Array | string>, name: string, opts?: { type?: string }) {
          this.name = name;
          this.type = opts?.type ?? "";
          this.size = parts.reduce((sum, p) => sum + (typeof p === "string" ? p.length : p.byteLength), 0);
        }
      }
      class FakeDataTransfer {
        private _files: unknown[] = [];
        items = { add: (f: unknown) => { this._files.push(f); } };
        get files() { return this._files; }
      }
      const win: Record<string, unknown> = {
        Event: FakeEvent,
        File: FakeFile,
        DataTransfer: FakeDataTransfer,
        HTMLInputElement: { prototype: {} },
        HTMLTextAreaElement: { prototype: {} },
        setTimeout,
        clearTimeout,
        requestAnimationFrame: (cb: () => void) => setTimeout(cb, 0),
        getComputedStyle: () => ({ display: "block", visibility: "visible", opacity: "1" }),
      };
      (page.doc as unknown as Record<string, unknown>).defaultView = win;
      g.document = page.doc;
      g.window = win;
      g.Event = FakeEvent;
      g.File = FakeFile;
      g.DataTransfer = FakeDataTransfer;
      g.HTMLInputElement = win.HTMLInputElement;
      g.HTMLTextAreaElement = win.HTMLTextAreaElement;

      const fileEl = page.doc.createElement("input") as unknown as HTMLInputElement & Record<string, unknown>;
      fileEl.localName = "input";
      fileEl.type = "file";
      fileEl.files = [] as unknown as FileList;
      fileEl.isConnected = true;
      fileEl.ownerDocument = page.doc as unknown as Document;
      fileEl.dispatchEvent = () => true;
      fileEl.addEventListener = () => {};
      fileEl.removeEventListener = () => {};
      fileEl.closest = () => null;
      fileEl.hasAttribute = (k: string) => fileEl.getAttribute(k) !== null;
      fileEl.getClientRects = () => [{ width: 100, height: 24 }];
      fileEl.getBoundingClientRect = () => ({ width: 100, height: 24 });
      fileEl.getRootNode = () => page.doc;
      fileEl.parentElement = null;
      fileEl.style = fileEl.style ?? {};

      const textEl = page.doc.createElement("textarea") as unknown as HTMLTextAreaElement & Record<string, unknown>;
      textEl.value = "";
      textEl.isConnected = true;
      textEl.ownerDocument = page.doc as unknown as Document;
      textEl.dispatchEvent = () => true;
      textEl.closest = () => null;
      textEl.focus = () => {};

      const pdfBytes = new Uint8Array(Buffer.from("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n"));
      const body = "Dear Acme team, I would love to contribute to your engineering platform.";
      const fetched = parseCoverGet({
        found: true,
        name: "Cover_Letter.pdf",
        bytes: pdfBytes.length,
        textBytes: body.length,
        pickedAt: "2026-12-13T10:00:00Z",
        pdf: toBase64(pdfBytes),
        body,
      });
      expect(fetched.ok).toBe(true);

      const fileRef: FieldRef = {
        info: {
          kind: "file", label: "Cover letter", name: "cover_letter", autocomplete: "",
          placeholder: "", automationId: "", options: [], required: true, hasValue: false, valuePreview: "",
        },
        els: [fileEl],
        widget: "native",
        manual: "",
      };
      const textRef: FieldRef = {
        info: {
          kind: "textarea", label: "Cover letter", name: "cover_letter_text", autocomplete: "",
          placeholder: "", automationId: "", options: [], required: false, hasValue: false, valuePreview: "",
        },
        els: [textEl],
        widget: "native",
        manual: "",
      };

      // Before fill: required cover gate fails when expected is null or unattached.
      expect(evaluateCoverGate([fileRef, textRef], null)).toBe("missing");
      expect(evaluateCoverGate([fileRef, textRef], { name: "Cover_Letter.pdf", size: pdfBytes.length })).toBe("missing");

      const outcomes = await fillAll([fileRef, textRef], emptyBank(), "boards.greenhouse.io", {
        cover: async () => fetched,
      });
      expect(outcomes).toEqual([
        { label: "Cover letter", filled: true, review: true },
        { label: "Cover letter", filled: true, review: true },
      ]);
      expect(fileEl.files).toHaveLength(1);
      expect(fileEl.files![0]!.name).toBe("Cover_Letter.pdf");
      expect(fileEl.files![0]!.size).toBe(pdfBytes.length);
      expect(textEl.value).toBe(body);

      // After fill: required cover gate passes!
      expect(evaluateCoverGate([fileRef, textRef], { name: "Cover_Letter.pdf", size: pdfBytes.length })).toBe("attached");
    } finally {
      for (const [k, v] of Object.entries(saved)) g[k] = v;
    }
  });
});
