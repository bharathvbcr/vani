// The popup's resume row must not open a file for a page it is no longer showing.
// No DOM and no chrome: the elements and the tab lookup are fakes. Names are synthetic.
import { describe, expect, test } from "bun:test";
import { type ResumeRowEls, resumeRow } from "../src/resumerow";
import type { ToBackground } from "../src/messages";
import { resumeKey } from "../src/resume";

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
  pick: { onclick: (() => Promise<void>) | null };
  view: { hidden: boolean; disabled: boolean; onclick: (() => Promise<void>) | null };
  remove: { hidden: boolean; onclick: (() => void) | null };
}

function fake(): Fake {
  return {
    row: { hidden: true },
    name: { textContent: "" },
    status: { hidden: true, textContent: "" },
    pick: { onclick: null },
    view: { hidden: true, disabled: false, onclick: null },
    remove: { hidden: true, onclick: null },
  };
}

function info(url: string): unknown {
  if (url === JOB_A || url === WORKDAY || url === WORKDAY_APPLY) {
    return { found: true, name: "Resume_Acme.pdf", bytes: 2048, pickedAt: "2026-10-19T00:00:00Z" };
  }
  if (url === JOB_B) return { found: true, name: "Resume_Other.pdf", bytes: 1024, pickedAt: "2026-10-20T00:00:00Z" };
  return { found: false };
}

async function draw(
  url: string,
  live: () => Promise<string | { url?: string; tabId?: number } | undefined>,
  preview: unknown = { ok: true, name: "Resume_Acme.pdf", bytes: 2048, pdf: "SECRET" },
  tabId?: number,
) {
  const els = fake();
  const sent: ToBackground[] = [];
  const picked: Array<{ url: string; tabId?: number }> = [];
  await resumeRow(url, els as unknown as ResumeRowEls, async msg => {
    sent.push(msg);
    if (msg.type === "resumeInfo") return info(msg.url);
    if (msg.type === "resumePreview") return preview;
    return {};
  }, live, tabId, {
    openPicker: target => { picked.push(target); },
  });
  return { els, sent, picked };
}

describe("resume row View", () => {
  test("opens when the tab is still the same posting, and the status never repeats a PDF", async () => {
    const { els, sent } = await draw(JOB_A, async () => JOB_A);
    expect(els.view.hidden).toBe(false);
    expect(els.name.textContent).toContain("Resume_Acme.pdf");
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["resumeInfo", "resumePreview"]);
    expect(els.status.textContent).toBe("Opened Resume_Acme.pdf in Preview");
    expect(els.status.textContent).not.toContain("SECRET");
  });

  test("a Workday apply route is the same posting, so View still opens", async () => {
    const { els, sent } = await draw(WORKDAY, async () => WORKDAY_APPLY);
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["resumeInfo", "resumePreview"]);
    expect(els.status.textContent).toBe("Opened Resume_Acme.pdf in Preview");
  });

  test("a tab that moved to another job does not open the resume the row was showing", async () => {
    const { els, sent } = await draw(JOB_A, async () => JOB_B);
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["resumeInfo", "resumeInfo"]);
    expect(els.name.textContent).toContain("Resume_Other.pdf");
    expect(els.status.textContent).toBe("This page changed, so that resume was not opened.");
    expect(els.view.hidden).toBe(false);
  });

  test("a tab that left the job page does not open, and says so on the row", async () => {
    const { els, sent } = await draw(JOB_A, async () => "chrome://extensions");
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["resumeInfo"]);
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toBe("this page is not a job page");
    expect(els.status.textContent).toBe("This page changed, so that resume was not opened.");
  });

  test("a tab lookup that fails does not open", async () => {
    const { els, sent } = await draw(JOB_A, async () => { throw new Error("tabs unavailable"); });
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["resumeInfo"]);
    expect(els.status.textContent).toBe("Could not check which page is open, so the resume was not opened.");
    expect(els.name.textContent).toContain("Resume_Acme.pdf");
  });

  test("View names the posting it is showing and the tab the background re-reads", async () => {
    const row = await draw(JOB_A, async () => ({ url: JOB_A, tabId: 7 }), { ok: true, name: "Resume_Acme.pdf", bytes: 2048 }, 7);
    await row.els.view.onclick!();
    expect(row.sent[0]).toMatchObject({ type: "resumeInfo", url: JOB_A, tabId: 7 });
    expect(row.sent[1]).toEqual({ type: "resumePreview", key: resumeKey(JOB_A), tabId: 7 });
    expect(JSON.stringify(row.sent[1])).not.toContain("SECRET");
  });

  test("the background saying the page changed does not count as opened", async () => {
    const { els, sent } = await draw(JOB_A, async () => JOB_A, { found: false, changed: true });
    await els.view.onclick!();
    expect(sent.map(m => m.type)).toEqual(["resumeInfo", "resumePreview"]);
    expect(els.status.textContent).toBe("This page changed, so that resume was not opened.");
    expect(els.status.textContent).not.toContain("Opened");
  });

  test("more than one resume on the page is said, and View is not offered", async () => {
    const els = fake();
    await resumeRow(JOB_A, els as unknown as ResumeRowEls, async msg => {
      if (msg.type === "resumeInfo") return { found: false, several: true };
      return { ok: true, name: "Resume_Acme.pdf", bytes: 10 };
    }, async () => JOB_A);
    expect(els.view.hidden).toBe(true);
    expect(els.name.textContent).toBe("More than one resume is saved on this page.");
  });

  test("Choose opens the picker tab for the bound posting when the tab is still on that page", async () => {
    const { els, picked } = await draw(JOB_A, async () => ({ url: JOB_A, tabId: 7 }), undefined, 7);
    await els.pick.onclick!();
    expect(picked).toEqual([{ url: resumeKey(JOB_A)!, tabId: 7 }]);
  });

  test("Choose does not open the picker tab for the posting the row was showing after the tab moved", async () => {
    const { els, picked } = await draw(JOB_A, async () => JOB_B);
    await els.pick.onclick!();
    expect(picked).toEqual([]);
    expect(els.name.textContent).toContain("Resume_Other.pdf");
    expect(els.status.textContent).toBe("This page changed, so that resume was not chosen.");
  });

  test("a stale resumeInfo reply after a newer rescan does not overwrite the row", async () => {
    const els = fake();
    let current = true;
    let resolveOld!: (v: unknown) => void;
    const oldRun = resumeRow(JOB_A, els as unknown as ResumeRowEls, async () => new Promise(r => { resolveOld = r; }), async () => JOB_A, 1, {
      isCurrent: () => current,
    });
    current = false;
    await resumeRow(JOB_B, els as unknown as ResumeRowEls, async () => info(JOB_B), async () => JOB_B, 2, {
      isCurrent: () => true,
    });
    expect(els.name.textContent).toContain("Resume_Other.pdf");
    resolveOld(info(JOB_A));
    await oldRun;
    expect(els.name.textContent).toContain("Resume_Other.pdf");
  });

  test("a View left pending by an older row does not keep View disabled for the newer row", async () => {
    const els = fake();
    let current = true;
    let releaseOld!: (v: unknown) => void;
    await resumeRow(JOB_A, els as unknown as ResumeRowEls, async msg => {
      if (msg.type === "resumeInfo") return info(JOB_A);
      return new Promise(r => { releaseOld = r; });
    }, async () => JOB_A, 1, { isCurrent: () => current });
    const pendingView = els.view.onclick!();
    await new Promise(r => setTimeout(r, 1));
    expect(els.view.disabled).toBe(true);
    current = false;
    await resumeRow(JOB_B, els as unknown as ResumeRowEls, async () => info(JOB_B), async () => JOB_B, 2, { isCurrent: () => true });
    expect(els.view.hidden).toBe(false);
    expect(els.view.disabled).toBe(false);
    releaseOld({ ok: true, name: "Resume_Acme.pdf" });
    await pendingView;
    expect(els.view.disabled).toBe(false);
  });

  test("Remove does not unbind the posting the row was showing after the tab moved", async () => {
    const { els, sent } = await draw(JOB_A, async () => JOB_B);
    await els.remove.onclick!();
    expect(sent.filter(m => m.type === "resumeDelete")).toEqual([]);
    expect(els.name.textContent).toContain("Resume_Other.pdf");
    expect(els.status.textContent).toBe("This page changed, so that resume was not removed.");
  });

  test("Remove does not unbind when the tab cannot be re-read", async () => {
    const { els, sent } = await draw(JOB_A, async () => { throw new Error("tabs unavailable"); });
    await els.remove.onclick!();
    expect(sent.filter(m => m.type === "resumeDelete")).toEqual([]);
    expect(els.status.textContent).toBe("Could not check which page is open, so the resume was not removed.");
    expect(els.name.textContent).toContain("Resume_Acme.pdf");
  });

  test("Remove unbinds the posting the row is showing, including one found in a frame", async () => {
    const els = fake();
    const sent: ToBackground[] = [];
    await resumeRow(JOB_A, els as unknown as ResumeRowEls, async msg => {
      sent.push(msg);
      if (msg.type === "resumeInfo") return { found: true, name: "Resume_Other.pdf", bytes: 1024, pickedAt: "2026-10-20T00:00:00Z", key: JOB_B };
      return { ok: true };
    }, async () => JOB_A);
    expect(els.view.hidden).toBe(false);
    await els.remove.onclick!();
    expect(sent.filter(m => m.type === "resumeDelete")).toEqual([{ type: "resumeDelete", url: JOB_B }]);
  });

  test("a resume removed since the row was drawn is no longer offered", async () => {
    const { els } = await draw(JOB_A, async () => JOB_A, { found: false });
    await els.view.onclick!();
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(true);
    expect(els.name.textContent).toBe("none chosen; Fill leaves the resume box empty");
    expect(els.status.textContent).toBe("No resume is saved for this page");
  });

  test("an ambiguous legacy Workday resume is surfaced as an explicit Reuse legacy button when nothing is bound", async () => {
    const WD_URL = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply";
    const base = fake();
    const useLegacy = { hidden: true, disabled: false, textContent: "Reuse legacy", onclick: null as null | (() => Promise<void> | void) };
    const els = { ...base, useLegacy };
    const sent: ToBackground[] = [];
    let bound = false;
    await resumeRow(WD_URL, els as unknown as ResumeRowEls, async msg => {
      sent.push(msg);
      if (msg.type === "resumeInfo") {
        return bound
          ? { found: true, name: "Resume_Legacy.pdf", bytes: 4096, pickedAt: "2026-10-19T00:00:00Z" }
          : { found: false };
      }
      if (msg.type === "resumeLegacyInfo") {
        return { found: true, name: "Resume_Legacy.pdf", bytes: 4096, pickedAt: "2026-10-19T00:00:00Z" };
      }
      if (msg.type === "resumeUseLegacy") {
        bound = true;
        return { found: true, name: "Resume_Legacy.pdf", bytes: 4096, pickedAt: "2026-10-19T00:00:00Z" };
      }
      return { ok: true };
    }, async () => WD_URL);

    expect(els.name.textContent).toBe("none chosen; Fill leaves the resume box empty");
    expect(els.useLegacy.hidden).toBe(false);
    expect(els.status.hidden).toBe(false);
    expect(els.status.textContent).toContain("Resume_Legacy.pdf");

    await els.useLegacy.onclick!();
    expect(sent.some(m => m.type === "resumeUseLegacy")).toBe(true);
    expect(els.useLegacy.hidden).toBe(true);
    expect(els.view.hidden).toBe(false);
    expect(els.remove.hidden).toBe(false);
    expect(els.name.textContent).toContain("Resume_Legacy.pdf");
  });

  test("a legacy lookup that fails is said so on the row, not left as 'none chosen' alone", async () => {
    const WD_URL = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply";
    for (const fail of [{ error: "the Vani Apply Mac app is not reachable" }, "throw"] as const) {
      const base = fake();
      const useLegacy = { hidden: true, disabled: false, textContent: "Reuse legacy", onclick: null as null | (() => Promise<void> | void) };
      const els = { ...base, useLegacy };
      await resumeRow(WD_URL, els as unknown as ResumeRowEls, async msg => {
        if (msg.type === "resumeInfo") return { found: false };
        if (msg.type === "resumeLegacyInfo") { if (fail === "throw") throw new Error("no answer"); return fail; }
        return {};
      }, async () => WD_URL);
      expect(els.useLegacy.hidden).toBe(true);
      expect(els.status.hidden).toBe(false);
      expect(els.status.textContent).toContain("Could not check for an earlier shared Workday resume");
    }
  });

  test("Choose waits for in-flight resumeInfo and passes the verified iframe shownKey and tabId", async () => {
    const els = fake();
    const picked: Array<{ url: string; tabId?: number }> = [];
    let resolveInfo!: (v: unknown) => void;
    const rowDone = resumeRow(JOB_A, els as unknown as ResumeRowEls, async msg => {
      if (msg.type === "resumeInfo") return new Promise(r => { resolveInfo = r; });
      return { ok: true };
    }, async () => ({ url: JOB_A, tabId: 7 }), 7, {
      openPicker: target => { picked.push(target); },
    });

    // Click Attach PDF before initial resumeInfo resolves
    const pickDone = els.pick.onclick!();
    expect(picked).toEqual([]);
    resolveInfo({ found: true, name: "Iframe_Resume.pdf", bytes: 1024, pickedAt: "2026-12-09T00:00:00Z", key: JOB_B });
    await Promise.all([rowDone, pickDone]);
    expect(picked).toEqual([{ url: JOB_B, tabId: 7 }]);
  });

  test("announces resume status transitions through the shared announcer", async () => {
    const els = fake();
    const announced: string[] = [];
    await resumeRow(JOB_A, els as unknown as ResumeRowEls, async msg => {
      if (msg.type === "resumeInfo") return info(JOB_A);
      if (msg.type === "resumePreview") return { ok: true, name: "Resume_Acme.pdf", bytes: 2048 };
      return {};
    }, async () => JOB_A, undefined, {
      announce: msg => { announced.push(msg); },
    });

    expect(announced).toEqual([]);
    await els.view.onclick!();
    expect(announced).toEqual([
      "Opening in Preview…",
      "Opened Resume_Acme.pdf in Preview",
    ]);
  });
});
