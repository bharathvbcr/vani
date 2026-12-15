// The build-or-choose offer on a form whose resume box Fill left empty. Fakes for the
// bar, the agent job, the file picker, the Mac app and the page. Neutral test values only.
import { describe, expect, test } from "bun:test";
import { type BuildJob, LEGACY_UNCHECKED_TEXT, OFFER_TEXT, type OfferAction, type OfferDeps, createResumeOffer } from "../src/resumeoffer";
import type { FillOutcome } from "../src/fill";
import { type ResumeFetch, toBase64 } from "../src/resume";

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
const noResume: FillOutcome[] = [{ label: "Resume/CV", filled: false, reason: "no_resume", detail: "no resume chosen for this job" }];
const JOB_A_URL = "https://boards.greenhouse.io/acme/jobs/1001";
const JOB_B_URL = "https://boards.greenhouse.io/acme/jobs/2002";

function harness(over: Partial<OfferDeps> = {}) {
  const log: string[] = [];
  const asked: OfferAction[][] = [];
  const saves: { url: string; name: string; pdf: string }[] = [];
  const foundUrls: string[] = [];
  const recentUrls: string[] = [];
  const attached: ResumeFetch[] = [];
  const requests: BuildJob[] = [];
  const labels: (string | undefined)[] = [];
  let url = JOB_A_URL;
  const d: OfferDeps = {
    ui: {
      ask: (t, a, l) => { log.push(`ask: ${t}`); asked.push(a); labels.push(l); },
      busy: t => log.push(`busy: ${t}`),
      done: t => log.push(`done: ${t}`),
      hide: () => log.push("hide"),
    },
    currentUrl: () => url,
    job: () => ({ company: "Acme AI", title: "Engineer", description: "Build research tools." }),
    find: async u => { foundUrls.push(u); return { key: null }; },
    build: async (req, tick) => { requests.push(req); tick(3000); return { pdf: toBase64(PDF), name: "Resume_Acme_AI.pdf", bytes: PDF.length, pages: 2 }; },
    pick: async () => ({ name: "Resume_Chosen.pdf", size: PDF.length, bytes: PDF }),
    save: async (u, name, pdf) => { saves.push({ url: u, name, pdf }); return {}; },
    attach: async r => { attached.push(r); return [{ label: "Resume/CV", filled: true, review: true }]; },
    open: async () => ({}),
    recent: async () => null,
    useRecent: async u => { recentUrls.push(u); return { ok: false, reason: "no_resume", detail: "no resume chosen for this job" }; },
    ...over,
  };
  return { offer: createResumeOffer(d), log, asked, saves, foundUrls, recentUrls, attached, requests, labels, setUrl: (next: string) => { url = next; } };
}

describe("the offer", () => {
  test("appears only after a Fill that left a resume box empty for want of a resume", () => {
    const h = harness();
    expect(h.offer.offerAfterFill([{ label: "Name", filled: true }])).toBe(false);
    expect(h.offer.offerAfterFill([{ label: "Resume/CV", filled: false, reason: "resume_unavailable", detail: "x" }])).toBe(false);
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    expect(h.log).toEqual([`ask: ${OFFER_TEXT}`]);
    expect(h.asked[0]).toEqual(["build", "choose", "dismiss"]);
    expect(OFFER_TEXT).toContain("your own resume template");
  });

  test("Not now: gone, and not offered again on this page", () => {
    const h = harness();
    h.offer.offerAfterFill(noResume);
    h.offer.dismiss();
    expect(h.offer.offerAfterFill(noResume)).toBe(false);
    expect(h.log.at(-1)).toBe("hide");
  });

  test("Build on an untracked page: the posting goes to the stateless job with no header, the PDF is bound and attached, and the bar says it is not a saved version", async () => {
    const h = harness();
    await h.offer.build();
    expect(h.requests).toEqual([{
      kind: "resume",
      request: { job: { company: "Acme AI", title: "Engineer", description: "Build research tools." } },
    }]);
    expect(JSON.stringify(h.requests)).not.toContain("header");
    expect(h.saves).toEqual([{ url: JOB_A_URL, name: "Resume_Acme_AI.pdf", pdf: toBase64(PDF) }]);
    expect(h.attached.length === 1 && h.attached[0]!.ok && h.attached[0]!.name === "Resume_Acme_AI.pdf").toBe(true);
    expect(h.log.some(l => l.startsWith("busy: Building a resume for this job (not saved as a version)") && l.endsWith("3 s"))).toBe(true);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Acme_AI\.pdf \(yellow\)\. Vani does not track this posting, so this resume was not saved as a version\. Open it/);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.some(l => l.startsWith("done:"))).toBe(false);
  });

  test("Build needs no name anywhere: nothing asks for Your basics, and the request never holds one", async () => {
    const h = harness();
    await h.offer.build();
    expect(h.requests.length).toBe(1);
    expect(h.log.some(l => /Your basics/.test(l))).toBe(false);
    expect(JSON.stringify(h.requests)).not.toMatch(/Test|Applicant|contact/);
  });

  test("Build on a tracked page: the key alone goes to the keyed job (no page text), the version is named, the PDF is bound and attached", async () => {
    const keyed = { pdf: toBase64(PDF), name: "Resume_Acme_AI.pdf", bytes: PDF.length, pages: 1, key: "greenhouse:acme:4012", version: 3 };
    const h = harness({ find: async () => ({ key: "greenhouse:acme:4012" }), build: async (j, tick) => { h.requests.push(j); tick(3000); return keyed; } });
    await h.offer.build();
    expect(h.requests).toEqual([{ kind: "resumeJob", request: { key: "greenhouse:acme:4012" } }]);
    expect(h.saves).toEqual([{ url: JOB_A_URL, name: "Resume_Acme_AI.pdf", pdf: toBase64(PDF) }]);
    expect(h.attached.length).toBe(1);
    expect(h.log.some(l => l.startsWith("busy: Building a version for this tracked job (saved in Vani)") && l.endsWith("3 s"))).toBe(true);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Acme_AI\.pdf \(yellow\)\. Saved in Vani as v3 of this job's resume\. Open it/);
    expect(h.log.at(-1)).not.toMatch(/not saved as a version/);
  });

  test("a tracked page with no job description on it still builds (the posting's text is Vani's)", async () => {
    const h = harness({ find: async () => ({ key: "greenhouse:acme:4012" }), job: () => ({ company: "", title: "", description: "" }) });
    await h.offer.build();
    expect(h.requests).toEqual([{ kind: "resumeJob", request: { key: "greenhouse:acme:4012" } }]);
  });

  test("a keyed refusal is its reason with the choices again, names a saved version, and attaches nothing", async () => {
    const h = harness({
      find: async () => ({ key: "greenhouse:acme:4012" }),
      build: async () => ({ error: "the built version's fit did not pass", code: "fit", version: 2 }),
    });
    await h.offer.build();
    expect(h.saves.length + h.attached.length).toBe(0);
    expect(h.log.at(-1)).toBe("ask: Building the resume failed: the built version's fit did not pass (saved as v2 in Vani)");
    expect(h.asked.at(-1)).toEqual(["build", "choose", "dismiss"]);
  });

  test("each refusal Resume Studio adds reaches the bar in words, with the choices again", async () => {
    const want: Record<string, RegExp> = {
      busy: /still working on an earlier request/,
      kb_changed: /knowledge base changed while the resume was being built/,
      unchecked: /could not check the resume/,
      stale: /changed in your knowledge base after it was built/,
      no_model: /the model could not run \(no key\)/,
      ineligible: /bullet "b1" is no longer eligible/,
    };
    const own: Record<string, string> = { no_model: "the model could not run (no key), so no tailored resume was built", ineligible: 'bullet "b1" is no longer eligible (reworded); replace it' };
    for (const [code, re] of Object.entries(want)) {
      const h = harness({ find: async () => ({ key: "greenhouse:acme:4012" }), build: async () => ({ error: own[code] ?? "vani's message", code }) });
      await h.offer.build();
      expect([code, h.log.at(-1)]).toEqual([code, expect.stringMatching(re)]);
      expect(h.asked.at(-1)).toEqual(["build", "choose", "dismiss"]);
      expect(h.saves.length + h.attached.length).toBe(0);
    }
  });

  test("an ambiguous page is not guessed: stateless, and the bar says why it was not saved", async () => {
    const h = harness({ find: async () => ({ key: null, ambiguous: true }) });
    await h.offer.build();
    expect(h.requests[0]!.kind).toBe("resume");
    expect(h.log.at(-1)).toMatch(/More than one posting Vani tracks claims this page, so this resume was not saved as a version/);
  });

  test("when Vani cannot say whether the page is tracked, the build still goes statelessly and the bar says the check failed (not 'untracked')", async () => {
    for (const find of [async () => ({ error: "the Vani Apply Mac app isn't reachable" }), async () => { throw new Error("worker gone"); }]) {
      const h = harness({ find });
      await h.offer.build();
      expect(h.requests.map(r => r.kind)).toEqual(["resume"]);
      expect(h.log.at(-1)).toMatch(/Vani could not tell whether it tracks this posting \(.+\), so this resume was not saved as a version/);
      expect(h.log.at(-1)).not.toMatch(/does not track/);
    }
  });

  test("Build on a page with no description: says so, never starts a job", async () => {
    const h = harness({ job: () => ({ company: "A", title: "T", description: "" }) });
    await h.offer.build();
    expect(h.requests.length).toBe(0);
    expect(h.log.at(-1)).toMatch(/no job description/);
  });

  test("a failed build is a reason with the choices again; nothing saved or attached", async () => {
    for (const reply of [
      { error: "resume: devprism.binary is not set in Vani's config", code: "config" },
      { ok: false, code: "agent", error: "x" },
      { pdf: "%%%", name: "a.pdf", bytes: 1 },
      undefined,
    ]) {
      const h = harness({ build: async () => reply });
      await h.offer.build();
      expect(h.saves.length + h.attached.length).toBe(0);
      expect(h.log.at(-1)).toMatch(/^ask: Building the resume failed: /);
      expect(h.asked.at(-1)).toEqual(["build", "choose", "dismiss"]);
    }
  });

  test("not saved for the job (the app refused): still attached, and it says the next Fill will ask", async () => {
    const h = harness({ save: async () => ({ error: "the resume index is unreadable" }) });
    await h.offer.build();
    expect(h.attached.length).toBe(1);
    expect(h.log.at(-1)).toMatch(/not saved for this job \(the resume index is unreadable\)/);
  });

  test("the page refuses the file: a reason, never 'Attached'", async () => {
    const h = harness({ attach: async () => [{ label: "Resume/CV", filled: false, reason: "refused", detail: "this page did not take the file; attach it by hand" }] });
    await h.offer.build();
    expect(h.log.at(-1)).toMatch(/^ask: Resume_Acme_AI\.pdf was not attached: this page did not take the file/);
  });

  test("a box that kept its file or vanished says which, never a wrong reason", async () => {
    const kept = harness({ attach: async () => [{ label: "Resume/CV", filled: false, reason: "has_value" }] });
    await kept.offer.build();
    expect(kept.log.at(-1)).toMatch(/was not attached: the resume box already holds a file/);
    const gone = harness({ attach: async () => [] });
    await gone.offer.build();
    expect(gone.log.at(-1)).toMatch(/was not attached: the resume box is gone from the page/);
  });

  test("Choose PDF: a checked PDF is bound and attached; Cancel does nothing; a non-PDF is refused", async () => {
    const h = harness();
    await h.offer.choose();
    expect(h.saves[0]?.name).toBe("Resume_Chosen.pdf");
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Chosen\.pdf/);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);

    const c = harness({ pick: async () => null });
    await c.offer.choose();
    expect(c.log.length + c.saves.length).toBe(0);

    for (const f of [{ name: "cv.docx", size: PDF.length, bytes: PDF }, { name: "cv.pdf", size: 6, bytes: new TextEncoder().encode("<html>") },
      { name: "cv.pdf", size: 512 * 1024 + 1, bytes: null }]) {
      const n = harness({ pick: async () => f });
      await n.offer.choose();
      expect(n.saves.length + n.attached.length).toBe(0);
      expect(n.log.at(-1)).toMatch(/^ask: Choosing the PDF failed: /);
    }
  });

  test("View opens the PDF that was just built and leaves the bar up", async () => {
    const opened: string[] = [];
    const h = harness({ open: async r => { opened.push(r.name); return {}; } });
    await h.offer.build();
    await h.offer.view();
    expect(opened).toEqual(["Resume_Acme_AI.pdf"]);
    expect(h.log.some(l => l === "busy: Opening Resume_Acme_AI.pdf in Preview…")).toBe(true);
    expect(h.log.at(-1)).toMatch(/^ask: Opened Resume_Acme_AI\.pdf in Preview/);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.some(l => l === "hide")).toBe(false);
  });

  test("View still opens the PDF when saving it for the job failed", async () => {
    const opened: string[] = [];
    const h = harness({
      save: async () => ({ error: "the resume index is unreadable" }),
      open: async r => { opened.push(r.name); return {}; },
    });
    await h.offer.build();
    await h.offer.view();
    expect(opened).toEqual(["Resume_Acme_AI.pdf"]);
  });

  test("when Preview does not open, the bar says the page is showing the PDF and stays", async () => {
    const h = harness({ open: async () => ({ error: "the Vani Apply Mac app isn't reachable" }) });
    await h.offer.build();
    await h.offer.view();
    expect(h.log.at(-1)).toMatch(/Preview did not open Resume_Acme_AI\.pdf \(the Vani Apply Mac app isn't reachable\)\. It is shown on this page instead\. If the preview is blank, this page blocked it/);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
  });

  test("a second click while building does not start a second job", async () => {
    let release!: () => void;
    const gate = new Promise<void>(r => { release = r; });
    let starts = 0;
    const h = harness({ build: async () => { starts++; await gate; return { pdf: toBase64(PDF), name: "Resume_A.pdf", bytes: PDF.length }; } });
    const first = h.offer.build();
    await h.offer.build();
    release();
    await first;
    expect(starts).toBe(1);
  });
});

describe("the one-click recent resume", () => {
  const recent = { name: "Resume_Earlier.pdf", pickedAt: "2026-12-01T10:00:00.000Z" };
  const earlier: Extract<ResumeFetch, { ok: true }> = { ok: true, name: recent.name, bytes: PDF, pickedAt: recent.pickedAt };
  const settle = () => new Promise<void>(r => setTimeout(r, 0));

  test("a recent resume and a no_resume outcome: the base offer first, then the same bar with the primary action and a label that says it was chosen for another job", async () => {
    const h = harness({ recent: async () => recent });
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    expect(h.asked).toEqual([["build", "choose", "dismiss"]]);
    await settle();
    expect(h.asked.at(-1)).toEqual(["recent", "build", "choose", "dismiss"]);
    expect(h.labels.at(-1)).toBe("Attach Resume_Earlier.pdf (chosen 2026-12-01)");
    expect(h.log.at(-1)).toContain("Resume_Earlier.pdf");
    expect(h.log.at(-1)).toMatch(/another job/);
    expect(h.log.at(-1)).toMatch(/not made for this posting/);
  });

  test("the recent resume is looked up only for a no_resume outcome", async () => {
    let asks = 0;
    const h = harness({ recent: async () => { asks++; return recent; } });
    expect(h.offer.offerAfterFill([{ label: "Name", filled: true }])).toBe(false);
    expect(h.offer.offerAfterFill([{ label: "Resume/CV", filled: false, reason: "resume_unavailable", detail: "x" }])).toBe(false);
    await settle();
    expect(asks).toBe(0);
    expect(h.asked).toEqual([]);
  });

  test("no recent resume, or a lookup that failed or threw: the offer is exactly the old one", async () => {
    for (const recentFn of [async () => null, async () => { throw new Error("worker gone"); }]) {
      const h = harness({ recent: recentFn });
      h.offer.offerAfterFill(noResume);
      await settle();
      expect(h.asked).toEqual([["build", "choose", "dismiss"]]);
      expect(h.log).toEqual([`ask: ${OFFER_TEXT}`]);
    }
  });

  test("a late answer does not reopen a bar the owner dismissed, or replace one that is working or has moved on", async () => {
    let release!: (r: typeof recent) => void;
    const slow = () => new Promise<typeof recent>(r => { release = r; });
    const dismissed = harness({ recent: slow });
    dismissed.offer.offerAfterFill(noResume);
    dismissed.offer.dismiss();
    release(recent);
    await settle();
    expect(dismissed.asked).toEqual([["build", "choose", "dismiss"]]);

    const building = harness({ recent: slow });
    building.offer.offerAfterFill(noResume);
    const b = building.offer.build();
    release(recent);
    await b;
    await settle();
    expect(building.asked.some(a => a.includes("recent"))).toBe(false);
  });

  test("the click binds and attaches: no second save, the file goes to the page's resume box, and the bar offers View", async () => {
    const h = harness({ recent: async () => recent, useRecent: async () => earlier });
    h.offer.offerAfterFill(noResume);
    await settle();
    await h.offer.useRecent();
    expect(h.saves).toEqual([]); // the Mac app bound it itself
    expect(h.attached).toEqual([earlier]);
    expect(h.log.some(l => l === "busy: Attaching Resume_Earlier.pdf…")).toBe(true);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Earlier\.pdf \(yellow\)\. It was chosen for another job and is now this job's resume; check it fits this posting\. Open it and check it before you submit\.$/);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    await h.offer.view();
    expect(h.log.at(-1)).toMatch(/^ask: Opened Resume_Earlier\.pdf in Preview/);
  });

  test("a refusal (not found, damaged, oversized, not a PDF, app down, a throw) is its reason with the old choices; nothing is attached", async () => {
    const replies: ResumeFetch[] = [
      { ok: false, reason: "resume_unavailable", detail: "the resume arrived damaged" },
      { ok: false, reason: "resume_unavailable", detail: "the resume is over 512 KB" },
      { ok: false, reason: "resume_unavailable", detail: "the resume is not a PDF" },
      { ok: false, reason: "resume_unavailable", detail: "the Vani Apply Mac app isn't reachable" },
    ];
    for (const r of replies) {
      const h = harness({ useRecent: async () => r });
      await h.offer.useRecent();
      expect(h.log.at(-1)).toBe(`ask: Attaching the recent resume failed: ${(r as { detail: string }).detail}`);
      expect(h.asked.at(-1)).toEqual(["build", "choose", "dismiss"]);
      expect(h.attached.length + h.saves.length).toBe(0);
    }
    const gone = harness({ useRecent: async () => ({ ok: false, reason: "no_resume", detail: "no resume chosen for this job" }) });
    await gone.offer.useRecent();
    expect(gone.log.at(-1)).toBe("ask: Attaching the recent resume failed: there is no earlier resume to reuse");
    const threw = harness({ useRecent: async () => { throw new Error("worker gone"); } });
    await threw.offer.useRecent();
    expect(threw.log.at(-1)).toBe("ask: Attaching the recent resume failed: worker gone");
    expect(threw.asked.at(-1)).toEqual(["build", "choose", "dismiss"]);
  });

  test("when the page refuses the file the bar says so, never 'Attached'", async () => {
    const h = harness({ useRecent: async () => earlier, attach: async () => [{ label: "Resume/CV", filled: false, reason: "refused", detail: "the page did not accept the file" }] });
    await h.offer.useRecent();
    expect(h.log.at(-1)).toMatch(/^ask: Resume_Earlier\.pdf was not attached: the page did not accept the file\./);
    expect(h.log.some(l => l.includes("Attached"))).toBe(false);
    expect(h.asked.at(-1)).toEqual(["view", "choose", "dismiss"]);
  });

  test("a second click while it works does nothing", async () => {
    let calls = 0;
    let release!: () => void;
    const h = harness({ useRecent: async () => { calls++; await new Promise<void>(r => { release = r; }); return earlier; } });
    const first = h.offer.useRecent();
    await h.offer.useRecent();
    release();
    await first;
    expect(calls).toBe(1);
  });
});

describe("job pinning and SPA route reset", () => {
  const recent = { name: "Resume_Earlier.pdf", pickedAt: "2026-12-01T10:00:00.000Z" };
  const earlier: Extract<ResumeFetch, { ok: true }> = { ok: true, name: recent.name, bytes: PDF, pickedAt: recent.pickedAt };
  const settle = () => new Promise<void>(r => setTimeout(r, 0));

  test("build() saves to starting URL, skips attach, and reports safe skip when currentUrl changes mid-build", async () => {
    let current = JOB_A_URL;
    const h = harness({
      currentUrl: () => current,
      build: async (req, tick) => {
        h.requests.push(req);
        tick(3000);
        current = JOB_B_URL;
        return { pdf: toBase64(PDF), name: "Resume_JobA.pdf", bytes: PDF.length, pages: 1 };
      },
    });
    await h.offer.build();
    expect(h.foundUrls).toEqual([JOB_A_URL]);
    expect(h.saves).toEqual([{ url: JOB_A_URL, name: "Resume_JobA.pdf", pdf: toBase64(PDF) }]);
    expect(h.attached).toEqual([]);
    expect(h.log.at(-1)).toContain("Saved Resume_JobA.pdf for the previous job without touching this page.");
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
  });

  test("choose() saves to starting URL, skips attach, and reports safe skip when currentUrl changes while picking", async () => {
    let current = JOB_A_URL;
    const h = harness({
      currentUrl: () => current,
      pick: async () => {
        current = JOB_B_URL;
        return { name: "Resume_Chosen_A.pdf", size: PDF.length, bytes: PDF };
      },
    });
    await h.offer.choose();
    expect(h.saves).toEqual([{ url: JOB_A_URL, name: "Resume_Chosen_A.pdf", pdf: toBase64(PDF) }]);
    expect(h.attached).toEqual([]);
    expect(h.log.at(-1)).toContain("Saved Resume_Chosen_A.pdf for the previous job without touching this page.");
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
  });

  test("useRecent() binds to starting URL, skips attach, and reports safe skip when currentUrl changes mid-request", async () => {
    let current = JOB_A_URL;
    const seenUrls: string[] = [];
    const h = harness({
      currentUrl: () => current,
      useRecent: async u => {
        seenUrls.push(u);
        current = JOB_B_URL;
        return earlier;
      },
    });
    await h.offer.useRecent();
    expect(seenUrls).toEqual([JOB_A_URL]);
    expect(h.saves).toEqual([]);
    expect(h.attached).toEqual([]);
    expect(h.log.at(-1)).toContain("Saved Resume_Earlier.pdf for the previous job without touching this page.");
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
  });

  test("resetForRoute() clears dismissed, hides an idle offer bar, cancels a late recent() reply, and allows offerAfterFill() on the next job", async () => {
    let releaseRecent!: (r: typeof recent) => void;
    const h = harness({
      recent: () => new Promise<typeof recent>(r => { releaseRecent = r; }),
    });

    // Show offer on Job A, then dismiss it
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    h.offer.dismiss();
    expect(h.offer.offerAfterFill(noResume)).toBe(false);

    // Navigate to Job B: dismissed is cleared and idle bar is hidden
    h.offer.resetForRoute(JOB_B_URL);
    expect(h.log.at(-1)).toBe("hide");

    // Late recent() reply from Job A must not re-show the bar
    releaseRecent(recent);
    await settle();
    expect(h.asked).toEqual([["build", "choose", "dismiss"]]);

    // Fill on Job B can now show the offer again
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    expect(h.asked.length).toBe(2);
  });

  test("resetForRoute() hides an idle visible bar without dismissing the next route and drops late recent() from prior route", async () => {
    let releaseRecent!: (r: typeof recent) => void;
    const h = harness({
      recent: () => new Promise<typeof recent>(r => { releaseRecent = r; }),
    });

    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    expect(h.asked).toEqual([["build", "choose", "dismiss"]]);

    h.offer.resetForRoute(JOB_B_URL);
    expect(h.log.at(-1)).toBe("hide");

    // Late recent() from Job A is ignored
    releaseRecent(recent);
    await settle();
    expect(h.asked).toEqual([["build", "choose", "dismiss"]]);

    // Offer works on Job B
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    expect(h.asked.length).toBe(2);
  });

  test("resetForRoute() during an active build does not hide the busy bar and still skips attach on the new route", async () => {
    let current = JOB_A_URL;
    let finishBuild!: () => void;
    const h = harness({
      currentUrl: () => current,
      build: async () => {
        await new Promise<void>(r => { finishBuild = r; });
        return { pdf: toBase64(PDF), name: "Resume_JobA.pdf", bytes: PDF.length, pages: 1 };
      },
    });

    const p = h.offer.build();
    await settle();
    current = JOB_B_URL;
    h.offer.resetForRoute(JOB_B_URL);
    expect(h.log.includes("hide")).toBe(false);

    finishBuild();
    await p;
    expect(h.saves).toEqual([{ url: JOB_A_URL, name: "Resume_JobA.pdf", pdf: toBase64(PDF) }]);
    expect(h.attached).toEqual([]);
    expect(h.log.at(-1)).toContain("Saved Resume_JobA.pdf for the previous job without touching this page.");
  });

  test("build() snapshots d.job() before await d.find(startUrl) so SPA navigation mid-lookup builds from Job A without altering Job B", async () => {
    let current = JOB_A_URL;
    let currentJob = { company: "Acme A", title: "Staff Engineer A", description: "Build distributed systems for Job A." };
    const h = harness({
      currentUrl: () => current,
      job: () => currentJob,
      find: async u => {
        h.foundUrls.push(u);
        // Simulate SPA navigation to Job B while d.find(startUrl) is in flight.
        current = JOB_B_URL;
        currentJob = { company: "Beta B", title: "Product Manager B", description: "Own roadmap for Job B." };
        return { key: null };
      },
    });
    await h.offer.build();
    expect(h.foundUrls).toEqual([JOB_A_URL]);
    expect(h.requests).toEqual([{
      kind: "resume",
      request: { job: { company: "Acme A", title: "Staff Engineer A", description: "Build distributed systems for Job A." } },
    }]);
    expect(h.saves).toEqual([{ url: JOB_A_URL, name: "Resume_Acme_AI.pdf", pdf: toBase64(PDF) }]);
    expect(h.attached).toEqual([]);
    expect(h.log.at(-1)).toContain("Saved Resume_Acme_AI.pdf for the previous job without touching this page.");
  });
});

describe("explicit reuse of an ambiguous legacy Workday resume", () => {
  const settle = () => new Promise<void>(r => setTimeout(r, 0));
  const legacyMeta = { name: "Resume_Workday_Legacy.pdf", pickedAt: "2026-10-19T12:00:00.000Z" };
  const legacyFetch: Extract<ResumeFetch, { ok: true }> = { ok: true, name: legacyMeta.name, bytes: PDF, pickedAt: legacyMeta.pickedAt };

  test("surfaces legacy action when a matching legacy Workday resume exists and attaches it yellow on click", async () => {
    const usedUrls: string[] = [];
    const h = harness({
      legacy: async () => legacyMeta,
      useLegacy: async u => { usedUrls.push(u); return legacyFetch; },
    });
    expect(h.offer.offerAfterFill([{ label: "Resume/CV", filled: false, reason: "no_resume" }])).toBe(true);
    await settle();
    expect(h.asked.at(-1)).toEqual(["legacy", "build", "choose", "dismiss"]);
    expect(h.log.at(-1)).toContain("Resume_Workday_Legacy.pdf");
    expect(h.log.at(-1)).toContain("not attached automatically");

    await h.offer.useLegacy();
    expect(usedUrls).toEqual([JOB_A_URL]);
    expect(h.saves).toEqual([]); // already bound onto resumeKey by reuseLegacyResume
    expect(h.attached.map(a => a.name)).toEqual(["Resume_Workday_Legacy.pdf"]);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
  });

  test("falls back to recent resume when no legacy Workday resume matches", async () => {
    const h = harness({
      legacy: async () => null,
      recent: async () => ({ name: "Resume_Recent.pdf", pickedAt: "2026-12-01T10:00:00.000Z" }),
    });
    expect(h.offer.offerAfterFill([{ label: "Resume/CV", filled: false, reason: "no_resume" }])).toBe(true);
    await settle();
    expect(h.asked.at(-1)).toEqual(["recent", "build", "choose", "dismiss"]);
  });

  test("a legacy lookup that could not run is said so on the bar, never read as 'no legacy resume'", async () => {
    const h = harness({
      legacy: async () => { throw new Error("Vani Apply Mac app not reachable"); },
      recent: async () => null,
    });
    expect(h.offer.offerAfterFill([{ label: "Resume/CV", filled: false, reason: "no_resume" }])).toBe(true);
    await settle();
    expect(h.log.at(-1)).toContain(LEGACY_UNCHECKED_TEXT);
    expect(h.asked.at(-1)).toEqual(["build", "choose", "dismiss"]);
    // and a lookup that ran and found nothing stays quiet
    const quiet = harness({ legacy: async () => null, recent: async () => null });
    quiet.offer.offerAfterFill([{ label: "Resume/CV", filled: false, reason: "no_resume" }]);
    await settle();
    expect(quiet.log.at(-1)).not.toContain(LEGACY_UNCHECKED_TEXT);
  });
});

describe("retryable cross-frame attach on transport failure", () => {
  test("transport failure shows frame-unreachable notice with retry action and never leaks raw error or URLs", async () => {
    let attempts = 0;
    const h = harness({
      attach: async () => {
        attempts++;
        if (attempts === 1) {
          return {
            outcomes: [],
            transportFailed: [4],
            failed: [{ frameId: 4, error: "Could not reach https://secret.example/applicant?email=user@example.com" }],
            error: "Raw internal error with https://secret.example/token",
          };
        }
        return { outcomes: [{ label: "Resume/CV", filled: true, review: true }] };
      },
    });

    await h.offer.build();
    expect(attempts).toBe(1);
    expect(h.saves.length).toBe(1);
    expect(h.asked.at(-1)).toEqual(["retry", "view", "choose", "dismiss"]);
    expect(h.log.at(-1)).toContain("the form frame did not respond");
    expect(h.log.at(-1)).not.toContain("secret.example");
    expect(h.log.at(-1)).not.toContain("user@example.com");
    expect(h.log.at(-1)).not.toContain("Raw internal error");

    await h.offer.retry();
    expect(attempts).toBe(2);
    expect(h.saves.length).toBe(1); // retry does not re-save
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Acme_AI\.pdf \(yellow\)\./);
  });

  test("confirmed outcome alongside a transport failure in another frame counts as attached without retry", async () => {
    const h = harness({
      attach: async () => ({
        outcomes: [{ label: "Resume/CV", filled: true, review: true }],
        transportFailed: [9],
        failed: [{ frameId: 9, error: "channel closed" }],
      }),
    });

    await h.offer.build();
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Acme_AI\.pdf \(yellow\)\./);
  });

  test("retry skips attach safely if the page navigated to another job before clicking Retry", async () => {
    let attempts = 0;
    const h = harness({
      attach: async () => {
        attempts++;
        return { outcomes: [], transportFailed: [4] };
      },
    });

    await h.offer.build();
    expect(attempts).toBe(1);
    expect(h.asked.at(-1)).toEqual(["retry", "view", "choose", "dismiss"]);

    h.setUrl(JOB_B_URL);
    await h.offer.retry();
    expect(attempts).toBe(1); // did not re-attempt on Job B
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.at(-1)).toContain("Saved Resume_Acme_AI.pdf for the previous job without touching this page.");
  });

  test("timedOut frame reply keeps pendingRetry, offers retry with timeout copy, and succeeds on retry", async () => {
    let attempts = 0;
    const h = harness({
      attach: async () => {
        attempts++;
        if (attempts === 1) {
          return {
            outcomes: [],
            timedOut: [4],
            failed: [{ frameId: 4, error: "frame 4: no answer in 20 s" }],
          };
        }
        return { outcomes: [{ label: "Resume/CV", filled: true, review: true }] };
      },
    });

    await h.offer.build();
    expect(attempts).toBe(1);
    expect(h.asked.at(-1)).toEqual(["retry", "view", "choose", "dismiss"]);
    expect(h.log.at(-1)).toContain("the form frame timed out");
    expect(h.log.at(-1)).not.toContain("resume box is gone");

    await h.offer.retry();
    expect(attempts).toBe(2);
    expect(h.saves.length).toBe(1);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Acme_AI\.pdf \(yellow\)\./);
  });

  test("busy frame reply keeps pendingRetry, offers retry with busy copy, and succeeds on retry", async () => {
    let attempts = 0;
    const h = harness({
      attach: async () => {
        attempts++;
        if (attempts === 1) {
          return {
            outcomes: [],
            busy: [7],
            failed: [{ frameId: 7, error: "a fill is already running" }],
          };
        }
        return { outcomes: [{ label: "Resume/CV", filled: true, review: true }] };
      },
    });

    await h.offer.build();
    expect(attempts).toBe(1);
    expect(h.asked.at(-1)).toEqual(["retry", "view", "choose", "dismiss"]);
    expect(h.log.at(-1)).toContain("the form frame is busy with another fill");
    expect(h.log.at(-1)).not.toContain("resume box is gone");

    await h.offer.retry();
    expect(attempts).toBe(2);
    expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_Acme_AI\.pdf \(yellow\)\./);
  });

  test("replyFailed and failed-only replies keep pendingRetry, offer retry without leaking raw errors, and succeed on retry", async () => {
    for (const firstReply of [
      { outcomes: [], replyFailed: [5], failed: [{ frameId: 5, error: "https://private.example/leak" }] },
      { outcomes: [], failed: [{ frameId: 6, error: "malformed reply" }] },
      { outcomes: [], error: "no reply" },
    ]) {
      let attempts = 0;
      const h = harness({
        attach: async () => {
          attempts++;
          if (attempts === 1) return firstReply;
          return { outcomes: [{ label: "Resume/CV", filled: true, review: true }] };
        },
      });
      await h.offer.build();
      expect(h.asked.at(-1)).toEqual(["retry", "view", "choose", "dismiss"]);
      expect(h.log.at(-1)).toContain("the form frame did not respond");
      expect(h.log.at(-1)).not.toContain("resume box is gone");
      expect(h.log.at(-1)).not.toContain("private.example");

      await h.offer.retry();
      expect(attempts).toBe(2);
      expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    }
  });
});

describe("Retry survives View", () => {
  test("after a timed-out attach, View (opened or not) keeps Retry on the bar, and Retry still attaches", async () => {
    for (const openReply of [{}, { error: "the Vani Apply Mac app isn't reachable" }]) {
      let attempts = 0;
      const h = harness({
        attach: async () => {
          attempts++;
          if (attempts === 1) return { outcomes: [], timedOut: [4], failed: [{ frameId: 4, error: "frame 4: no answer in 20 s" }] };
          return { outcomes: [{ label: "Resume/CV", filled: true, review: true }] };
        },
        open: async () => openReply,
      });
      await h.offer.build();
      expect(h.asked.at(-1)).toEqual(["retry", "view", "choose", "dismiss"]);
      await h.offer.view();
      expect(h.asked.at(-1)).toContain("retry");
      await h.offer.retry();
      expect(attempts).toBe(2);
      expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
      // Once attached, View offers no Retry.
      await h.offer.view();
      expect(h.asked.at(-1)).toEqual(["view", "dismiss"]);
    }
  });
});
