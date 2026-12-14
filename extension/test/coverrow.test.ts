// The popup's Job cover letter card: bound PDF/text metadata, text-only state,
// empty state, View letter (Preview), Remove (coverDelete), live-tab guard, and
// stale-rescan isolation. No DOM and no chrome: elements and tab lookups are fakes.
import { describe, expect, test } from "bun:test";
import { type CoverRowEls, coverRow, parseCoverInfo } from "../src/coverrow";
import type { ExtensionToBackground } from "../src/messages";
import { resumeKey } from "../src/resume";

const JOB_A = "https://boards.greenhouse.io/acme/jobs/1";
const JOB_B = "https://boards.greenhouse.io/acme/jobs/2";
const EMBED_HOST = "https://careers.acme.com/apply/software-engineer";

interface FakeCoverEls {
  row: { hidden: boolean };
  name: { textContent: string };
  meta: { hidden: boolean; textContent: string };
  status: { hidden: boolean; textContent: string };
  view: { hidden: boolean; disabled: boolean; onclick: (() => Promise<void>) | null };
  remove: { hidden: boolean; onclick: (() => Promise<void>) | null };
}

function fake(): FakeCoverEls {
  return {
    row: { hidden: true },
    name: { textContent: "" },
    meta: { hidden: true, textContent: "Chosen in Vani Apply Mac app" },
    status: { hidden: true, textContent: "" },
    view: { hidden: true, disabled: false, onclick: null },
    remove: { hidden: true, onclick: null },
  };
}

describe("parseCoverInfo", () => {
  test("parses bound PDF+text, text-only, missing, several, and error replies", () => {
    expect(parseCoverInfo({
      found: true,
      name: "Cover_Acme.pdf",
      bytes: 4096,
      textBytes: 1800,
      pickedAt: "2026-10-19T00:00:00Z",
      key: resumeKey(JOB_A),
      pdf: "SHOULD_BE_IGNORED",
      body: "SECRET_BODY",
    })).toEqual({
      found: true,
      name: "Cover_Acme.pdf",
      bytes: 4096,
      textBytes: 1800,
      hasPDF: true,
      pickedAt: "2026-10-19T00:00:00Z",
      key: resumeKey(JOB_A)!,
    });

    expect(parseCoverInfo({
      found: true,
      name: "",
      bytes: 0,
      textBytes: 1200,
      pickedAt: "2026-10-19T00:00:00Z",
    })).toEqual({
      found: true,
      name: "Cover_Letter.pdf",
      bytes: 0,
      textBytes: 1200,
      hasPDF: false,
      pickedAt: "2026-10-19T00:00:00Z",
    });

    expect(parseCoverInfo({ found: false })).toEqual({ found: false });
    expect(parseCoverInfo({ found: false, several: true })).toEqual({ found: false, several: true });
    expect(parseCoverInfo({ error: "host down" })).toEqual({ error: "host down" });
    expect(parseCoverInfo(null)).toEqual({ error: "the Vani Apply Mac app sent no reply" });
  });
});

describe("coverRow", () => {
  test("shows bound PDF and text metadata, opens in Preview, and never echoes PDF bytes", async () => {
    const els = fake();
    const sent: ExtensionToBackground[] = [];
    await coverRow(JOB_A, els as unknown as CoverRowEls, async msg => {
      sent.push(msg);
      if (msg.type === "coverInfo") {
        return { found: true, name: "Cover_Acme.pdf", bytes: 24576, textBytes: 1500, pickedAt: "2026-10-19T00:00:00Z", key: resumeKey(JOB_A) };
      }
      if (msg.type === "coverOpen") {
        return { ok: true, name: "Cover_Acme.pdf", bytes: 24576, pdf: "SECRET_PDF" };
      }
      return {};
    }, async () => ({ url: JOB_A, tabId: 9 }), 9);

    expect(els.row.hidden).toBe(false);
    expect(els.name.textContent).toBe("Cover_Acme.pdf (24 KB, PDF and text, chosen 2026-10-19)");
    expect(els.meta.hidden).toBe(false);
    expect(els.view.hidden).toBe(false);
    expect(els.remove.hidden).toBe(false);

    await els.view.onclick!();
    expect(sent).toEqual([
      { type: "coverInfo", url: JOB_A, tabId: 9 },
      { type: "coverOpen", key: resumeKey(JOB_A)!, tabId: 9 },
    ]);
    expect(els.status.textContent).toBe("Opened Cover_Acme.pdf in Preview");
    expect(els.status.textContent).not.toContain("SECRET_PDF");
  });

  test("shows PDF-only metadata when textBytes is 0", async () => {
    const els = fake();
    await coverRow(JOB_A, els as unknown as CoverRowEls, async () => ({
      found: true, name: "Cover_Acme.pdf", bytes: 4096, textBytes: 0, pickedAt: "2026-10-19T00:00:00Z",
    }));
    expect(els.name.textContent).toBe("Cover_Acme.pdf (4 KB, PDF, chosen 2026-10-19)");
    expect(els.view.hidden).toBe(false);
    expect(els.remove.hidden).toBe(false);
  });

  test("text-only cover letter hides View letter but keeps Remove and caption visible", async () => {
    const els = fake();
    await coverRow(JOB_A, els as unknown as CoverRowEls, async () => ({
      found: true, name: "Cover_Letter.pdf", bytes: 0, textBytes: 2048, pickedAt: "2026-10-19T00:00:00Z",
    }));
    expect(els.name.textContent).toBe("Text only (2 KB, chosen 2026-10-19)");
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(false);
    expect(els.meta.hidden).toBe(false);
  });

  test("empty state hides View letter, Remove, and caption", async () => {
    const els = fake();
    await coverRow(JOB_A, els as unknown as CoverRowEls, async () => ({ found: false }));
    expect(els.row.hidden).toBe(false);
    expect(els.name.textContent).toBe("none chosen; choose one in the Vani Apply Mac app");
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(true);
    expect(els.meta.hidden).toBe(true);
  });

  test("Remove sends coverDelete for the resolved key and refreshes to empty state", async () => {
    const els = fake();
    const sent: ExtensionToBackground[] = [];
    let bound = true;
    await coverRow(EMBED_HOST, els as unknown as CoverRowEls, async msg => {
      sent.push(msg);
      if (msg.type === "coverInfo") {
        return bound
          ? { found: true, name: "Cover_Embed.pdf", bytes: 8192, textBytes: 1024, pickedAt: "2026-10-19T00:00:00Z", key: resumeKey(JOB_A) }
          : { found: false };
      }
      if (msg.type === "coverDelete") {
        bound = false;
        return { ok: true, removed: true };
      }
      return {};
    }, async () => ({ url: EMBED_HOST, tabId: 4 }), 4);

    expect(els.remove.hidden).toBe(false);
    await els.remove.onclick!();
    expect(sent).toEqual([
      { type: "coverInfo", url: EMBED_HOST, tabId: 4 },
      { type: "coverDelete", url: resumeKey(JOB_A)! },
      { type: "coverInfo", url: EMBED_HOST, tabId: 4 },
    ]);
    expect(els.name.textContent).toBe("none chosen; choose one in the Vani Apply Mac app");
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(true);
    expect(els.meta.hidden).toBe(true);
  });

  test("live-tab guard refuses View letter and Remove after the tab navigates to another job", async () => {
    const els = fake();
    const sent: ExtensionToBackground[] = [];
    let liveUrl = JOB_A;
    await coverRow(JOB_A, els as unknown as CoverRowEls, async msg => {
      sent.push(msg);
      if (msg.type === "coverInfo") {
        return msg.url === JOB_A
          ? { found: true, name: "Cover_A.pdf", bytes: 4096, textBytes: 512, pickedAt: "2026-10-19T00:00:00Z" }
          : { found: true, name: "Cover_B.pdf", bytes: 2048, textBytes: 512, pickedAt: "2026-10-20T00:00:00Z" };
      }
      return {};
    }, async () => liveUrl);

    liveUrl = JOB_B;
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["coverInfo", "coverInfo"]);
    expect(els.name.textContent).toContain("Cover_B.pdf");
    expect(els.status.textContent).toBe("This page changed, so that cover letter was not opened.");

    liveUrl = "chrome://extensions";
    await els.remove.onclick!();
    expect(sent.map(m => m.type)).toEqual(["coverInfo", "coverInfo"]);
    expect(els.name.textContent).toBe("this page is not a job page");
    expect(els.status.textContent).toBe("This page changed, so that cover letter was not removed.");
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(true);
  });

  test("background changed: true on coverOpen does not report opened", async () => {
    const els = fake();
    await coverRow(JOB_A, els as unknown as CoverRowEls, async msg => {
      if (msg.type === "coverInfo") return { found: true, name: "Cover_A.pdf", bytes: 4096, textBytes: 512, pickedAt: "2026-10-19T00:00:00Z" };
      if (msg.type === "coverOpen") return { found: false, changed: true };
      return {};
    }, async () => JOB_A);

    await els.view.onclick!();
    expect(els.status.textContent).toBe("This page changed, so that cover letter was not opened.");
    expect(els.status.textContent).not.toContain("Opened");
  });

  test("stale rescan guard drops late coverInfo replies", async () => {
    const els = fake();
    let current = true;
    let resolveInfo!: (v: unknown) => void;
    const p = coverRow(JOB_A, els as unknown as CoverRowEls, () => new Promise(r => { resolveInfo = r; }), undefined, undefined, {
      isCurrent: () => current,
    });
    current = false;
    resolveInfo({ found: true, name: "Cover_Stale.pdf", bytes: 4096, textBytes: 512, pickedAt: "2026-10-19T00:00:00Z" });
    await p;
    expect(els.name.textContent).toBe("");
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(true);
  });
});
