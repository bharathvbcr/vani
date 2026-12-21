// The popup's cover-letter row must show PDF/text status, hide View for text-only
// or missing letters, and never open a letter for a page it is no longer showing.
// No DOM and no chrome: elements and tab lookup are fakes. Names are synthetic.
import { describe, expect, test } from "bun:test";
import { type CoverRowEls, coverRow } from "../src/coverrow";
import type { ToBackground } from "../src/messages";

const JOB_A = "https://boards.greenhouse.io/acme/jobs/1";
const JOB_B = "https://boards.greenhouse.io/acme/jobs/2";
const H = "https://utaustin.wd1.myworkdayjobs.com";
const SLUG = "Forward-Deployed-Engineer_R_00049483";
const WORKDAY = `${H}/UTstaff/job/${SLUG}`;
const WORKDAY_APPLY = `${H}/en-US/UTstaff/job/AUSTIN%2C-TX/${SLUG}/apply/applyManually`;

interface Fake {
  row: { hidden: boolean };
  name: { textContent: string };
  status: { hidden: boolean; textContent: string };
  view: { hidden: boolean; disabled: boolean; onclick: (() => Promise<void>) | null };
}

function fake(): Fake {
  return {
    row: { hidden: true },
    name: { textContent: "" },
    status: { hidden: true, textContent: "" },
    view: { hidden: true, disabled: false, onclick: null },
  };
}

function info(url: string): unknown {
  if (url === JOB_A || url === WORKDAY || url === WORKDAY_APPLY) {
    return { found: true, name: "Cover_Letter.pdf", bytes: 4096, textBytes: 1200, pickedAt: "2026-12-13T10:00:00Z" };
  }
  if (url === JOB_B) {
    return { found: true, name: "Cover_Letter.pdf", bytes: 0, textBytes: 1024, pickedAt: "2026-12-12T00:00:00Z" };
  }
  return { found: false };
}

async function draw(
  url: string,
  live: () => Promise<string | { url?: string; tabId?: number } | undefined>,
  openReply: unknown = { ok: true, name: "Cover_Letter.pdf", bytes: 4096, pdf: "SECRET_PDF", body: "SECRET_BODY" },
) {
  const els = fake();
  const sent: ToBackground[] = [];
  await coverRow(url, els as unknown as CoverRowEls, async msg => {
    sent.push(msg);
    if (msg.type === "coverInfo") return info(msg.url);
    if (msg.type === "coverOpen") return openReply;
    return {};
  }, live);
  return { els, sent };
}

describe("cover row rendering and View", () => {
  test("hides row on non-http(s) pages", async () => {
    const els = fake();
    const sent: ToBackground[] = [];
    await coverRow("chrome://extensions", els as unknown as CoverRowEls, async msg => {
      sent.push(msg);
      return {};
    });
    expect(els.row.hidden).toBe(true);
    expect(sent).toEqual([]);
  });

  test("shows PDF + text status and opens Preview when tab is still the same posting", async () => {
    const { els, sent } = await draw(JOB_A, async () => JOB_A);
    expect(els.row.hidden).toBe(false);
    expect(els.view.hidden).toBe(false);
    expect(els.name.textContent).toContain("Cover_Letter.pdf");
    expect(els.name.textContent).toContain("PDF 4 KB + text");
    expect(els.name.textContent).toContain("chosen 2026-12-13");

    await els.view.onclick!();
    expect(sent).toEqual([
      { type: "coverInfo", url: JOB_A },
      { type: "coverOpen", url: JOB_A },
    ]);
    expect(els.status.textContent).toBe("Opened Cover_Letter.pdf in Preview");
    expect(els.status.textContent).not.toContain("SECRET");
  });

  test("text-only cover letter notes text-only availability and hides View", async () => {
    const { els } = await draw(JOB_B, async () => JOB_B);
    expect(els.row.hidden).toBe(false);
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toContain("Text only");
    expect(els.name.textContent).toContain("chosen 2026-12-12");
  });

  test("no bound cover letter clearly states none chosen and hides View", async () => {
    const els = fake();
    await coverRow("https://boards.greenhouse.io/acme/jobs/999", els as unknown as CoverRowEls, async () => ({ found: false }), async () => "https://boards.greenhouse.io/acme/jobs/999");
    expect(els.row.hidden).toBe(false);
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toBe("none chosen; Fill leaves cover letter fields empty");
  });

  test("unreachable Mac app renders a clear message and hides View", async () => {
    const els = fake();
    await coverRow(JOB_A, els as unknown as CoverRowEls, async () => ({ error: "down", code: "unreachable" }), async () => JOB_A);
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toContain("needs the Vani Apply Mac app");
  });

  test("a Workday apply route is the same posting, so View still opens", async () => {
    const { els, sent } = await draw(WORKDAY, async () => WORKDAY_APPLY);
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["coverInfo", "coverOpen"]);
    expect(els.status.textContent).toBe("Opened Cover_Letter.pdf in Preview");
  });

  test("a tab that moved to another job does not open the cover letter the row was showing", async () => {
    const { els, sent } = await draw(JOB_A, async () => JOB_B);
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["coverInfo", "coverInfo"]);
    expect(els.name.textContent).toContain("Text only");
    expect(els.view.hidden).toBe(true);
    expect(els.status.textContent).toBe("This page changed, so that cover letter was not opened.");
  });

  test("a tab that left the job page does not open, and says so on the row", async () => {
    const { els, sent } = await draw(JOB_A, async () => "chrome://extensions");
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["coverInfo"]);
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toBe("this page is not a job page");
    expect(els.status.textContent).toBe("This page changed, so that cover letter was not opened.");
  });

  test("a tab lookup that fails does not open", async () => {
    const { els, sent } = await draw(JOB_A, async () => { throw new Error("tabs unavailable"); });
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["coverInfo"]);
    expect(els.status.textContent).toBe("Could not check which page is open, so the cover letter was not opened.");
    expect(els.name.textContent).toContain("Cover_Letter.pdf");
  });

  test("a stale coverInfo reply after a newer rescan does not overwrite the row", async () => {
    const els = fake();
    let current = true;
    let resolveOld!: (v: unknown) => void;
    const oldRun = coverRow(JOB_A, els as unknown as CoverRowEls, async () => new Promise(r => { resolveOld = r; }), async () => JOB_A, {
      isCurrent: () => current,
    });
    current = false;
    await coverRow(JOB_B, els as unknown as CoverRowEls, async () => info(JOB_B), async () => JOB_B, {
      isCurrent: () => true,
    });
    expect(els.name.textContent).toContain("Text only");
    expect(els.view.hidden).toBe(true);

    resolveOld(info(JOB_A));
    await oldRun;
    expect(els.name.textContent).toContain("Text only");
    expect(els.view.hidden).toBe(true);
  });

  test("a View left pending by an older row does not keep View disabled for the newer row", async () => {
    const els = fake();
    let current = true;
    let releaseOld!: (v: unknown) => void;
    await coverRow(JOB_A, els as unknown as CoverRowEls, async msg => {
      if (msg.type === "coverInfo") return info(JOB_A);
      return new Promise(r => { releaseOld = r; });
    }, async () => JOB_A, { isCurrent: () => current });

    const pendingView = els.view.onclick!();
    await new Promise(r => setTimeout(r, 1));
    expect(els.view.disabled).toBe(true);

    current = false;
    await coverRow(WORKDAY, els as unknown as CoverRowEls, async () => info(WORKDAY), async () => WORKDAY, {
      isCurrent: () => true,
    });
    expect(els.view.hidden).toBe(false);
    expect(els.view.disabled).toBe(false);

    releaseOld({ ok: true, name: "Cover_Letter.pdf", bytes: 4096 });
    await pendingView;
    expect(els.view.disabled).toBe(false);
  });

  test("coverOpen returning found false updates row to none chosen and hides View", async () => {
    const { els } = await draw(JOB_A, async () => JOB_A, { found: false });
    await els.view.onclick!();
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toBe("none chosen; Fill leaves cover letter fields empty");
    expect(els.status.textContent).toBe("No cover letter is saved for this page");
  });

  test("announces cover-letter status transitions through the shared announcer", async () => {
    const els = fake();
    const announced: string[] = [];
    await coverRow(JOB_A, els as unknown as CoverRowEls, async msg => {
      if (msg.type === "coverInfo") return info(JOB_A);
      if (msg.type === "coverOpen") return { ok: true, name: "Cover_Letter.pdf", bytes: 4096 };
      return {};
    }, async () => JOB_A, {
      announce: msg => { announced.push(msg); },
    });

    expect(announced).toEqual([]);
    await els.view.onclick!();
    expect(announced).toEqual([
      "Opening in Preview...",
      "Opened Cover_Letter.pdf in Preview",
    ]);
  });
});
