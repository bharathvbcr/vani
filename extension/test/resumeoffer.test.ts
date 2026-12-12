// The build-or-choose offer on a form whose resume box Fill left empty. Fakes for the
// bar, the agent job, the file picker, the Mac app and the page. Neutral test values only.
import { describe, expect, test } from "bun:test";
import { type BuildJob, OFFER_TEXT, type OfferAction, type OfferDeps, createResumeOffer } from "../src/resumeoffer";
import type { FillOutcome } from "../src/fill";
import { type ResumeFetch, toBase64 } from "../src/resume";

const PDF = new TextEncoder().encode("%PDF-1.4\n%neutral test file\n%%EOF\n");
const noResume: FillOutcome[] = [{ label: "Resume/CV", filled: false, reason: "no_resume", detail: "no resume chosen for this job" }];

function harness(over: Partial<OfferDeps> = {}) {
  const log: string[] = [];
  const asked: OfferAction[][] = [];
  const saves: { name: string; pdf: string }[] = [];
  const attached: ResumeFetch[] = [];
  const requests: BuildJob[] = [];
  const labels: (string | undefined)[] = [];
  const d: OfferDeps = {
    ui: {
      ask: (t, a, l) => { log.push(`ask: ${t}`); asked.push(a); labels.push(l); },
      busy: t => log.push(`busy: ${t}`),
      done: t => log.push(`done: ${t}`),
      hide: () => log.push("hide"),
    },
    job: () => ({ company: "Acme AI", title: "Engineer", description: "Build research tools." }),
    find: async () => ({ key: null }),
    build: async (req, tick) => { requests.push(req); tick(3000); return { pdf: toBase64(PDF), name: "Resume_Acme_AI.pdf", bytes: PDF.length, pages: 2 }; },
    pick: async () => ({ name: "Resume_Chosen.pdf", size: PDF.length, bytes: PDF }),
    save: async (name, pdf) => { saves.push({ name, pdf }); return {}; },
    attach: async r => { attached.push(r); return [{ label: "Resume/CV", filled: true, review: true }]; },
    open: async () => ({}),
    recent: async () => null,
    useRecent: async () => ({ ok: false, reason: "no_resume", detail: "no resume chosen for this job" }),
    ...over,
  };
  return { offer: createResumeOffer(d), log, asked, saves, attached, requests, labels };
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
    expect(h.saves).toEqual([{ name: "Resume_Acme_AI.pdf", pdf: toBase64(PDF) }]);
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
    expect(h.saves).toEqual([{ name: "Resume_Acme_AI.pdf", pdf: toBase64(PDF) }]);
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

describe("per-posting dismissal and SPA route sync", () => {
  const JOB_A = "https://boards.greenhouse.io/acme/jobs/1001";
  const JOB_B = "https://boards.greenhouse.io/acme/jobs/2002";

  test("dismissals are keyed by postingKey: Job A dismissed, Job B offered, return to Job A stays dismissed", async () => {
    let href = JOB_A;
    const h = harness({ url: () => href });

    // Job A offered and dismissed
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    h.offer.dismiss();
    expect(h.offer.dismissedFor(JOB_A)).toBe(true);
    expect(h.offer.offerAfterFill(noResume)).toBe(false);

    // SPA route change to Job B: offer is shown because Job B was not dismissed
    href = JOB_B;
    await h.offer.onRouteChange(JOB_B);
    expect(h.offer.dismissedFor(JOB_B)).toBe(false);
    expect(h.offer.offerAfterFill(noResume)).toBe(true);
    expect(h.log.at(-1)).toBe(`ask: ${OFFER_TEXT}`);

    // SPA route change back to Job A: hides Job B's bar and keeps Job A dismissed
    href = JOB_A;
    await h.offer.onRouteChange(JOB_A);
    expect(h.log.at(-1)).toBe("hide");
    expect(h.offer.dismissedFor(JOB_A)).toBe(true);
    expect(h.offer.offerAfterFill(noResume)).toBe(false);
  });

  test("onRouteChange hides stale bar for Job A and attaches completed pending build when returning to Job A", async () => {
    let href = JOB_A;
    let statusA: "running" | "completed" = "running";
    let consumed = false;
    const fetchedUrls: string[] = [];

    const h = harness({
      url: () => href,
      pollWait: async () => {
        // Navigate away to Job B during the build poll
        href = JOB_B;
        await h.offer.onRouteChange(JOB_B);
      },
      startBuild: async () => ({ ok: true, postingKey: JOB_A, agentJobId: "job-a-1", status: "running" }),
      buildStatus: async (url, opts) => {
        if (url === JOB_A) {
          if (opts?.consume) consumed = true;
          return statusA === "running"
            ? { found: true, postingKey: JOB_A, status: "running", kind: "resume", elapsedMs: 5000, what: "a resume for this job (not saved as a version)" }
            : { found: true, postingKey: JOB_A, status: "completed", kind: "resume", name: "Resume_JobA.pdf", pickedAt: "2026-12-11T00:00:00Z", attached: false, pendingNotice: !consumed, notSaved: " Vani does not track this posting, so this resume was not saved as a version." };
        }
        return { found: false };
      },
      fetchSaved: async url => {
        fetchedUrls.push(url);
        return { ok: true, name: "Resume_JobA.pdf", bytes: PDF, pickedAt: "2026-12-11T00:00:00Z" };
      },
    });

    await h.offer.build();
    // Navigating to Job B hid Job A's busy bar and never attached to Job B
    expect(h.log.at(-1)).toBe("hide");
    expect(h.attached).toEqual([]);

    // Background finishes Job A while user is on Job B, then user returns to Job A
    statusA = "completed";
    href = JOB_A;
    await h.offer.onRouteChange(JOB_A);

    expect(consumed).toBe(true);
    expect(fetchedUrls).toEqual([JOB_A]);
    expect(h.attached.length).toBe(1);
    expect(h.attached[0]).toMatchObject({ ok: true, name: "Resume_JobA.pdf" });
    expect(h.log.at(-1)).toMatch(/^ask: Attached Resume_JobA\.pdf \(yellow\)\./);
  });
});
