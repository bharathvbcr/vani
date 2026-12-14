import { describe, expect, test } from "bun:test";
import { type Http, type PageJob, crawlPages } from "../src/crawler";
import { MAX_CRAWL_URLS, crawlStatus, isCrawlRunning, isCrawlSendOk, onCrawlState, progressText, runCrawlToVani, runLockedCrawl, sendCrawlUrlChunks, stopCrawl } from "../src/crawlrun";
import { mergeScrapedDescriptions } from "../src/linkedin";
import { MAX_CRAWL_URLS as MESSAGE_MAX_CRAWL_URLS, checkToContent } from "../src/messages";
import { MAX_PAGE_JOB_LINKS, type ScrapedJob } from "../src/scraper";

const ORIGIN = "https://acme.wd1.myworkdayjobs.com";
const PAGE = `${ORIGIN}/en-US/Careers?q=engineer&utm_source=mail`;

/** A Workday board of `n` jobs, each with a description. */
function board(n: number, onList?: (offset: number) => void): Http & { calls: string[] } {
  const calls: string[] = [];
  return {
    calls,
    sleep: async () => {},
    async fetch(url: string, init: RequestInit) {
      calls.push(url);
      if (url === `${ORIGIN}/wday/cxs/acme/Careers/jobs`) {
        const { offset, limit } = JSON.parse(String(init.body)) as { offset: number; limit: number };
        onList?.(offset);
        const rows = Array.from({ length: n }, (_, i) => ({ title: `Software Engineer ${i}`, externalPath: `/job/Remote/SE_JR${i}` })).slice(offset, offset + limit);
        return new Response(JSON.stringify({ total: n, jobPostings: rows, facets: [] }), { status: 200 });
      }
      const m = /\/job\/Remote\/SE_JR(\d+)$/.exec(url);
      if (m) return new Response(JSON.stringify({ jobPostingInfo: { title: `Software Engineer ${m[1]}`, jobDescription: "<p>Build Go services.</p>", location: "Remote" } }), { status: 200 });
      return new Response("", { status: 404 });
    },
  };
}

const doc = (meta?: string, ogTitle?: string) => ({
  querySelector: (sel: string) =>
    meta && sel.includes("og:site_name") ? { getAttribute: () => meta }
      : ogTitle && sel.includes("og:title") ? { getAttribute: () => ogTitle }
        : null,
  querySelectorAll: () => [],
} as unknown as Document);

describe("runCrawlToVani", () => {
  test("crawls the board and sends it to Vani in bounded batches, from the scrubbed page address", async () => {
    const sent: Array<Record<string, unknown>> = [];
    const statuses: string[] = [];
    const r = await runCrawlToVani(
      { doc: doc("Acme"), pageUrl: PAGE, pageTitle: "Careers at Acme", http: board(250), send: async m => { sent.push(m as Record<string, unknown>); return { queued: (m as { jobs: unknown[] }).jobs.length, analysis: "daemon" }; } },
      true, new AbortController().signal, t => statuses.push(t),
    );
    // maxDetails defaults to one ingest batch (200), so 200 of the 250 are sent and 50 are reported as left.
    expect(sent.map(m => (m.jobs as unknown[]).length)).toEqual([200]);
    expect(sent[0]!.type).toBe("ingestJobs");
    // 250 jobs is within what the daemon's Workday adapter lists (5,000), so the search is saved.
    expect(sent[0]!.saveSearch).toBe(true);
    expect(r.text).not.toContain("not saved");
    expect(sent[0]!.page).toEqual({ url: `${ORIGIN}/en-US/Careers?q=engineer`, title: "Careers at Acme" });
    expect((sent[0]!.jobs as Array<{ company: string }>)[0]!.company).toBe("Acme");
    expect(r.text).toContain("Listed 250 jobs");
    expect(r.text).toContain("Vani: 200 queued, analysing now.");
    expect(r.text).toContain("50 less relevant jobs were listed but not sent");
    expect(statuses[0]).toBe("Starting the crawl…");
    expect(statuses.some(s => s.startsWith("Reading descriptions"))).toBe(true);
    expect(statuses.at(-1)).toBe("Sending 200 jobs to Vani…");
  });

  test("a Workday board the daemon can list is saved as a daily search", async () => {
    const sent: Array<Record<string, unknown>> = [];
    const r = await runCrawlToVani(
      { doc: doc(), pageUrl: PAGE, pageTitle: "", http: board(150), send: async m => { sent.push(m as Record<string, unknown>); return { queued: 150, search: { status: "added" } }; } },
      true, new AbortController().signal, () => {},
    );
    expect(sent[0]!.saveSearch).toBe(true);
    expect(r.text).toContain("search saved");
    expect(r.text).not.toContain("not saved");
  });

  test("a Workday board over the daemon's listing limit is not saved, and the status says so", async () => {
    const sent: Array<Record<string, unknown>> = [];
    // The board counts 5,001 jobs: over DAEMON_WORKDAY_MAX (workday.MaxPostings, 5,000).
    const r = await runCrawlToVani(
      { doc: doc(), pageUrl: PAGE, pageTitle: "", http: board(5001), send: async m => { sent.push(m as Record<string, unknown>); return { queued: (m as { jobs: unknown[] }).jobs.length }; } },
      true, new AbortController().signal, () => {},
    );
    expect(sent.length).toBeGreaterThan(0);
    expect(sent.every(m => m.saveSearch === false)).toBe(true);
    expect(r.text).toContain("The search was not saved: this board has over 5000 jobs");
  });

  test("Stop ends the crawl and sends nothing", async () => {
    const ac = new AbortController();
    let sends = 0;
    const r = await runCrawlToVani(
      { doc: doc(), pageUrl: PAGE, pageTitle: "", http: board(100, o => { if (o >= 40) ac.abort(); }), send: async () => { sends++; return { queued: 1 }; } },
      false, ac.signal, () => {},
    );
    expect(sends).toBe(0);
    expect(r.text.startsWith("Stopped.")).toBe(true);
    expect(r.text).toContain("Nothing was sent.");
  });

  test("an unreachable Vani is reported as a failure, never as queued", async () => {
    const r = await runCrawlToVani(
      { doc: doc(), pageUrl: PAGE, pageTitle: "", http: board(3), send: async () => ({ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }) },
      false, new AbortController().signal, () => {},
    );
    expect(r.text).toContain("Vani: The Vani app is not reachable");
    expect(r.text).not.toContain("queued");
    expect(r.text).toContain("3 not sent");
    // Found live: the reason was said twice and the sentence ended in "..".
    expect(r.text.split("not reachable").length).toBe(2);
    expect(r.text).not.toContain("..");
  });

  test("a non-Workday page that lists nothing sends nothing and says so", async () => {
    const sent: Array<Record<string, unknown>> = [];
    // Not a Workday board (http), so the page pager runs; one job on the page, no next control.
    const page = {
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel.includes("job") || sel.includes("a[href]") ? [] : []),
      title: "Jobs",
    } as unknown as Document;
    const r = await runCrawlToVani(
      { doc: page, pageUrl: "http://careers.acme.com/jobs", pageTitle: "Jobs", send: async m => { sent.push(m as Record<string, unknown>); return { queued: 1 }; } },
      true, new AbortController().signal, () => {},
    );
    // The fake page lists nothing, so nothing goes; the run still finishes and says why.
    expect(sent.length).toBe(0);
    expect(r.text).toContain("Nothing to send.");
  });

  test("a one-page listing past the scraper's link bound is read up to it and reported incomplete, not complete", async () => {
    // Anthropic's careers page shape: every job a link on one page, no pager, no structured data.
    const extra = 3;
    const anchors = Array.from({ length: MAX_PAGE_JOB_LINKS + extra }, (_, i) => ({
      children: [],
      parentElement: null,
      textContent: `Software Engineer, Team ${i}`,
      getAttribute: (n: string) => (n === "href" ? `https://job-boards.greenhouse.io/anthropic/jobs/${4_000_000_000 + i}` : null),
      closest: () => null,
    }));
    const page = {
      title: "Jobs",
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel === "a[href]" ? anchors : []),
    } as unknown as Document;
    const sent: Array<{ jobs: unknown[] }> = [];
    const r = await runCrawlToVani(
      { doc: page, pageUrl: "https://www.anthropic.com/careers/jobs", pageTitle: "Jobs", send: async m => { sent.push(m as { jobs: unknown[] }); return { queued: (m as { jobs: unknown[] }).jobs.length }; } },
      false, new AbortController().signal, () => {},
    );
    expect(r.report.listed).toBe(MAX_PAGE_JOB_LINKS);
    expect(r.report.complete).toBe(false);
    expect(r.text).toContain(`incomplete: page 1 had ${extra} job links past the per-page read limit, not read`);
    expect(sent.reduce((n, m) => n + m.jobs.length, 0)).toBe(MAX_PAGE_JOB_LINKS);
  });

  test("a page that holds a whole posting sends its role text, not the 300-character listing snippet", async () => {
    const sent: Array<Record<string, unknown>> = [];
    const description = `${"You will design and run backend services in Go and Kubernetes for customers. ".repeat(30).trim()} Closing note: references are checked.`;
    const ld = JSON.stringify({ "@type": "JobPosting", title: "Backend Engineer", description, hiringOrganization: { name: "Acme" }, url: "https://careers.acme.com/jobs/1" });
    const page = {
      title: "Jobs",
      createElement: () => {
        let html = "";
        return { get innerHTML() { return html; }, set innerHTML(v: string) { html = v; }, get textContent() { return html.replace(/<[^>]+>/g, " "); } };
      },
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel.includes("ld+json") ? [{ textContent: ld }] : []),
    } as unknown as Document;
    await runCrawlToVani(
      { doc: page, pageUrl: "https://careers.acme.com/jobs", pageTitle: "Jobs", send: async m => { sent.push(m as Record<string, unknown>); return { queued: 1 }; } },
      false, new AbortController().signal, () => {},
    );
    const jobs = sent[0]!.jobs as Array<{ snippet: string }>;
    expect(jobs.length).toBe(1);
    expect(jobs[0]!.snippet).toContain("references are checked");
  });

  test("an over-long page title goes as empty rather than breaking the batch", async () => {
    const sent: Array<Record<string, unknown>> = [];
    await runCrawlToVani(
      { doc: doc(), pageUrl: PAGE, pageTitle: "x".repeat(301), http: board(2), send: async m => { sent.push(m as Record<string, unknown>); return { queued: 2 }; } },
      false, new AbortController().signal, () => {},
    );
    expect((sent[0]!.page as { title: string }).title).toBe("");
  });

  test("a Workday board's 'CAREERS AT NVIDIA' title names the company", async () => {
    const sent: Array<Record<string, unknown>> = [];
    await runCrawlToVani(
      { doc: doc(undefined, "CAREERS AT NVIDIA"), pageUrl: PAGE, pageTitle: "Search for Jobs", http: board(1), send: async m => { sent.push(m as Record<string, unknown>); return { queued: 1 }; } },
      false, new AbortController().signal, () => {},
    );
    expect((sent[0]!.jobs as Array<{ company: string }>)[0]!.company).toBe("NVIDIA");
  });

  test("without a company on the page, the board's tenant names it", async () => {
    const sent: Array<Record<string, unknown>> = [];
    await runCrawlToVani(
      { doc: doc(), pageUrl: PAGE, pageTitle: "", http: board(1), send: async m => { sent.push(m as Record<string, unknown>); return { queued: 1 }; } },
      false, new AbortController().signal, () => {},
    );
    expect((sent[0]!.jobs as Array<{ company: string }>)[0]!.company).toBe("acme");
  });

  test("non-Workday DOM crawl fetches same-origin posting details via pageLoader, skips cross-origin, and handles failures", async () => {
    const anchors = [
      {
        children: [],
        parentElement: null,
        textContent: "Staff Go Engineer",
        getAttribute: (n: string) => (n === "href" ? "/jobs/101" : null),
        closest: () => null,
      },
      {
        children: [],
        parentElement: null,
        textContent: "Platform Engineer",
        getAttribute: (n: string) => (n === "href" ? "/jobs/102" : null),
        closest: () => null,
      },
      {
        children: [],
        parentElement: null,
        textContent: "External Engineer",
        getAttribute: (n: string) => (n === "href" ? "https://other.example/jobs/103" : null),
        closest: () => null,
      },
    ];
    const listingDoc = {
      title: "Acme | Careers",
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel === "a[href]" ? anchors : []),
    } as unknown as Document;

    const fetched: Array<{ url: string; init: RequestInit }> = [];
    const sent: Array<Record<string, unknown>> = [];
    const statuses: string[] = [];
    const http: Http = {
      sleep: async () => {},
      async fetch(url, init) {
        fetched.push({ url, init });
        if (url === "https://careers.acme.com/jobs/101") {
          return new Response("DETAIL:Build resilient Go services and Kubernetes tooling.", {
            status: 200,
            headers: { "content-type": "text/html; charset=utf-8" },
          });
        }
        return new Response("pdf", { status: 200, headers: { "content-type": "application/pdf" } });
      },
    };
    const parseHtml = (html: string) => {
      const text = html.replace(/^DETAIL:/, "");
      const body = { nodeType: 1, localName: "body", childNodes: [{ nodeType: 3, textContent: text }], getAttribute: () => null };
      return {
        body,
        querySelector: (s: string) => (s === "body" ? body : null),
        querySelectorAll: () => [],
      } as unknown as Document;
    };

    const r = await runCrawlToVani(
      {
        doc: listingDoc,
        pageUrl: "https://careers.acme.com/careers",
        pageTitle: "Acme | Careers",
        http,
        parseHtml,
        send: async m => { sent.push(m as Record<string, unknown>); return { queued: (m as { jobs: unknown[] }).jobs.length }; },
      },
      false,
      new AbortController().signal,
      t => statuses.push(t),
    );

    expect(fetched.map(f => f.url)).toEqual(["https://careers.acme.com/jobs/101", "https://careers.acme.com/jobs/102"]);
    expect(fetched.every(f => f.init.credentials === "omit" && f.init.redirect === "error")).toBe(true);
    expect(statuses.some(s => s === "Reading descriptions 1/2…")).toBe(true);
    const jobs = sent[0]!.jobs as Array<{ url: string; snippet: string; company: string }>;
    expect(jobs).toHaveLength(3);
    expect(jobs.find(j => j.url.endsWith("/101"))!.snippet).toBe("Build resilient Go services and Kubernetes tooling.");
    expect(jobs.find(j => j.url.endsWith("/101"))!.company).toBe("Acme");
    expect(r.report.complete).toBe(false);
    expect(r.text).toContain("1 job description could not be read");
  });

  test("pagination load requests default to credentials: omit and redirect: error", async () => {
    const nextAnchor = {
      localName: "a",
      textContent: "Next",
      getAttribute: (n: string) => (n === "rel" ? "next" : n === "href" ? "/careers?page=2" : null),
      hasAttribute: (n: string) => n === "rel" || n === "href",
      closest: () => null,
      parentElement: null,
    };
    const page1Anchors = [
      {
        children: [],
        parentElement: null,
        textContent: "Backend Engineer",
        getAttribute: (n: string) => (n === "href" ? "/jobs/101" : null),
        closest: () => null,
      },
    ];
    const page1Doc = {
      title: "Acme | Careers",
      querySelector: (sel: string) => (sel.startsWith('a[rel~="next"]') ? nextAnchor : null),
      querySelectorAll: (sel: string) => (sel === "a[href]" ? page1Anchors : []),
    } as unknown as Document;

    const fetched: Array<{ url: string; init: RequestInit }> = [];
    const http: Http = {
      sleep: async () => {},
      async fetch(url, init) {
        fetched.push({ url, init });
        return new Response("PAGE2", { status: 200, headers: { "content-type": "text/html" } });
      },
    };
    const parseHtml = (html: string) => {
      if (html === "PAGE2") {
        const page2Anchors = [
          {
            children: [],
            parentElement: null,
            textContent: "Systems Engineer",
            getAttribute: (n: string) => (n === "href" ? "/jobs/102" : null),
            closest: () => null,
          },
        ];
        return {
          title: "Acme | Careers",
          querySelector: () => null,
          querySelectorAll: (sel: string) => (sel === "a[href]" ? page2Anchors : []),
        } as unknown as Document;
      }
      const body = { nodeType: 1, localName: "body", childNodes: [{ nodeType: 3, textContent: "Full JD." }], getAttribute: () => null };
      return {
        body,
        querySelector: (s: string) => (s === "body" ? body : null),
        querySelectorAll: () => [],
      } as unknown as Document;
    };

    await runCrawlToVani(
      {
        doc: page1Doc,
        pageUrl: "https://careers.acme.com/careers",
        pageTitle: "Acme | Careers",
        http,
        parseHtml,
        send: async m => ({ queued: (m as { jobs: unknown[] }).jobs.length }),
      },
      false,
      new AbortController().signal,
      () => {},
    );

    expect(fetched.some(f => f.url === "https://careers.acme.com/careers?page=2")).toBe(true);
    expect(fetched.every(f => f.init.credentials === "omit" && f.init.redirect === "error")).toBe(true);
  });

  test("same-origin JSON-LD URLs pointing to sensitive or non-posting paths are never passed to loadDetail", async () => {
    const ldItems = [
      { "@type": "JobPosting", title: "Account Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/account/settings" },
      { "@type": "JobPosting", title: "API Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/api/profile" },
      { "@type": "JobPosting", title: "Admin Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "https://careers.acme.com/admin/users" },
      { "@type": "JobPosting", title: "Billing Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/billing/invoices/12345" },
      { "@type": "JobPosting", title: "Auth Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/auth/token" },
      { "@type": "JobPosting", title: "Login Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/login?job_id=999" },
      { "@type": "JobPosting", title: "Messages Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/messages/5555" },
      { "@type": "JobPosting", title: "Settings Trap", description: "short", hiringOrganization: { name: "Acme" }, url: "/settings" },
      { "@type": "JobPosting", title: "Real Go Engineer", description: "short", hiringOrganization: { name: "Acme" }, url: "/jobs/201" },
    ];
    const listingDoc = {
      title: "Acme | Careers",
      createElement: () => {
        let html = "";
        return { get innerHTML() { return html; }, set innerHTML(v: string) { html = v; }, get textContent() { return html.replace(/<[^>]+>/g, " "); } };
      },
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel.includes("ld+json") ? [{ textContent: JSON.stringify(ldItems) }] : []),
    } as unknown as Document;

    const fetched: Array<{ url: string; init: RequestInit }> = [];
    const http: Http = {
      sleep: async () => {},
      async fetch(url, init) {
        fetched.push({ url, init });
        return new Response("Build Go services for Vani.", { status: 200, headers: { "content-type": "text/html" } });
      },
    };
    const parseHtml = (html: string) => {
      const body = { nodeType: 1, localName: "body", childNodes: [{ nodeType: 3, textContent: html }], getAttribute: () => null };
      return {
        body,
        querySelector: (s: string) => (s === "body" ? body : null),
        querySelectorAll: () => [],
      } as unknown as Document;
    };

    await runCrawlToVani(
      {
        doc: listingDoc,
        pageUrl: "https://careers.acme.com/careers",
        pageTitle: "Acme | Careers",
        http,
        parseHtml,
        send: async m => ({ queued: (m as { jobs: unknown[] }).jobs.length }),
      },
      false,
      new AbortController().signal,
      () => {},
    );

    expect(fetched.map(f => f.url)).toEqual(["https://careers.acme.com/jobs/201"]);
    expect(fetched[0]!.init.credentials).toBe("omit");
    expect(fetched[0]!.init.redirect).toBe("error");
  });

  test("crawlPages detail allowlist blocks sensitive and non-posting same-origin URLs directly", async () => {
    const items: PageJob[] = [
      { title: "Account", company: "Acme", location: "", url: "https://careers.acme.com/account/settings", snippet: "thin" },
      { title: "API", company: "Acme", location: "", url: "https://careers.acme.com/api/profile", snippet: "thin" },
      { title: "API Jobs", company: "Acme", location: "", url: "https://careers.acme.com/api/v1/jobs/123", snippet: "thin" },
      { title: "Encoded Account", company: "Acme", location: "", url: "https://careers.acme.com/%61ccount/1234", snippet: "thin" },
      { title: "Dashboard", company: "Acme", location: "", url: "https://careers.acme.com/dashboard", snippet: "thin" },
      { title: "Valid Posting", company: "Acme", location: "", url: "https://careers.acme.com/jobs/301", snippet: "thin" },
    ];
    const fetched: string[] = [];
    const emptyDoc = { querySelector: () => null, querySelectorAll: () => [] } as unknown as Document;
    await crawlPages(
      emptyDoc,
      "https://careers.acme.com/careers",
      {
        scrape: () => items,
        loadDetail: async url => {
          fetched.push(url);
          const body = { nodeType: 1, localName: "body", childNodes: [{ nodeType: 3, textContent: "Role details." }], getAttribute: () => null };
          return { body, querySelector: (s: string) => (s === "body" ? body : null), querySelectorAll: () => [] } as unknown as Document;
        },
        sleep: async () => {},
      },
      { delayMs: 0 },
    );
    expect(fetched).toEqual(["https://careers.acme.com/jobs/301"]);
  });
});

describe("progressText", () => {
  test("says what phase the crawl is in", () => {
    expect(progressText({ phase: "listing", done: 3, of: 138, jobs: 60 })).toBe("Listing the board… 60 jobs found (about 138 pages)");
    expect(progressText({ phase: "details", done: 4, of: 200, jobs: 4 })).toBe("Reading descriptions 4/200…");
    expect(progressText({ phase: "pages", done: 2, jobs: 40 })).toBe("Page 2: 40 jobs so far…");
  });
});

describe("stopCrawl and onCrawlState", () => {
  test("stopCrawl wakes in-flight abort-aware sleep immediately, sends nothing, and tells onCrawlState listeners", async () => {
    const events: boolean[] = [];
    const unsub = onCrawlState(active => { events.push(active); });
    const sent: unknown[] = [];

    // Multi-card LinkedIn DOM where clicking cards enters abortSleep (~450ms delay).
    const cardEl = {
      tagName: "DIV",
      localName: "div",
      getAttribute: (n: string) => n === "role" ? "button" : n === "componentkey" ? "job-card-component-ref-4499000011" : null,
      hasAttribute: () => false,
      querySelectorAll: (sel: string) => {
        if (sel === "p") {
          return [
            { tagName: "P", localName: "p", textContent: "Staff Engineer", getAttribute: () => null, querySelectorAll: () => [], children: [], childNodes: [] },
            { tagName: "P", localName: "p", textContent: "Acme Corp", getAttribute: () => null, querySelectorAll: () => [], children: [], childNodes: [] },
            { tagName: "P", localName: "p", textContent: "Austin, TX (Remote)", getAttribute: () => null, querySelectorAll: () => [], children: [], childNodes: [] },
          ];
        }
        return [];
      },
      querySelector: () => null,
      children: [],
      childNodes: [],
      click: () => {},
      scrollIntoView: () => {},
    };
    const fakeDoc = {
      title: "LinkedIn",
      querySelector: (sel: string) => sel.includes("SearchResultsMainContent") ? {
        querySelectorAll: (s: string) => s === '[role="button"][componentkey]' ? [cardEl] : [],
      } : null,
      querySelectorAll: (sel: string) => {
        if (sel === '[role="button"][componentkey]') return [cardEl];
        return [];
      },
      createElement: () => ({}),
    } as unknown as Document;

    // Two thin cards so crawlLinkedIn sleeps between clicks via real setTimeout abortSleep.
    const card2 = {
      ...cardEl,
      getAttribute: (n: string) => n === "role" ? "button" : n === "componentkey" ? "job-card-component-ref-4499000022" : null,
    };
    (fakeDoc.querySelectorAll as unknown) = (sel: string) => (sel === '[role="button"][componentkey]' ? [cardEl, card2] : []);
    (fakeDoc.querySelector as unknown) = (sel: string) => sel.includes("SearchResultsMainContent") ? {
      querySelectorAll: (s: string) => (s === '[role="button"][componentkey]' ? [cardEl, card2] : s === "p, span" ? [] : []),
    } : null;

    const started = Date.now();
    const runP = runLockedCrawl(
      {
        doc: fakeDoc,
        pageUrl: "https://www.linkedin.com/jobs/search-results/?keywords=Rust",
        pageTitle: "Search | LinkedIn",
        send: async m => { sent.push(m); return { queued: 1 }; },
      },
      false,
      () => {},
    );

    expect(isCrawlRunning()).toBe(true);
    expect(crawlStatus().running).toBe(true);

    // The listener has been told the crawl is active; the Stop the panel offers calls stopCrawl, which aborts the active run.
    expect(events.length).toBeGreaterThan(0);
    expect(events.every(a => a)).toBe(true);
    expect(stopCrawl()).toBe(true);
    const res = await runP;
    const elapsed = Date.now() - started;

    unsub();
    expect(res.ok).toBe(false);
    expect(res.sendStatus).toBe("skipped");
    expect(res.sentCount).toBe(0);
    expect(res.text).toContain("Stopped.");
    expect(res.text).toContain("Nothing was sent.");
    expect(sent).toHaveLength(0);
    expect(elapsed).toBeLessThan(350);
    expect(isCrawlRunning()).toBe(false);
    expect(stopCrawl()).toBe(false);
    expect(events[0]).toBe(true);
    expect(events[events.length - 1]).toBe(false);
  });

  test("returns ok: false and sendStatus: 'failed' on unreachable or refused sends", async () => {
    const unreachable = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(3),
        send: async () => ({ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }),
      },
      false,
      () => {},
    );
    expect(unreachable.ok).toBe(false);
    expect(unreachable.sendStatus).toBe("failed");
    expect(unreachable.sentCount).toBe(0);
    expect(unreachable.text).toContain("not reachable");

    const refused = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(2),
        send: async () => ({ error: "database locked" }),
      },
      false,
      () => {},
    );
    expect(refused.ok).toBe(false);
    expect(refused.sendStatus).toBe("failed");
    expect(refused.sentCount).toBe(0);
    expect(refused.text).toContain("refused");
  });

  test("returns ok: false and sendStatus: 'partial' when a later batch stops or fails", async () => {
    // 250 jobs on a single page -> 2 batches (200 + 50); batch 1 succeeds, batch 2 fails.
    const anchors = Array.from({ length: 250 }, (_, i) => ({
      children: [],
      parentElement: null,
      textContent: `Software Engineer ${i}`,
      getAttribute: (n: string) => (n === "href" ? `https://job-boards.greenhouse.io/acme/jobs/${5_000_000_000 + i}` : null),
      closest: () => null,
    }));
    const page = {
      title: "Jobs",
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel === "a[href]" ? anchors : []),
    } as unknown as Document;
    let batchNo = 0;
    const partial = await runLockedCrawl(
      {
        doc: page,
        pageUrl: "https://www.acme.com/careers/jobs",
        pageTitle: "Jobs",
        send: async m => {
          batchNo++;
          if (batchNo === 1) return { queued: (m as { jobs: unknown[] }).jobs.length };
          return { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
        },
      },
      false,
      () => {},
    );
    expect(batchNo).toBe(2);
    expect(partial.ok).toBe(false);
    expect(partial.sendStatus).toBe("partial");
    expect(partial.sentCount).toBe(200);
    expect(partial.text).toContain("200 queued");
    expect(partial.text).toContain("50 not sent");
  });

  test("returns ok: true and sendStatus: 'sent' only on full send success", async () => {
    const okRes = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(4),
        send: async m => ({ queued: (m as { jobs: unknown[] }).jobs.length, analysis: "daemon" }),
      },
      false,
      () => {},
    );
    expect(okRes.ok).toBe(true);
    expect(okRes.sendStatus).toBe("sent");
    expect(okRes.sentCount).toBe(4);
  });

  test("isCrawlSendOk requires sendStatus === 'sent' when present and tolerates legacy { ok } payloads", () => {
    expect(isCrawlSendOk({ ok: true, sendStatus: "sent" })).toBe(true);
    expect(isCrawlSendOk({ ok: true, sendStatus: "partial" })).toBe(false);
    expect(isCrawlSendOk({ ok: true, sendStatus: "failed" })).toBe(false);
    expect(isCrawlSendOk({ ok: true, sendStatus: "skipped" })).toBe(false);
    expect(isCrawlSendOk({ ok: false, sendStatus: "sent" })).toBe(false);
    expect(isCrawlSendOk({ ok: true })).toBe(true);
    expect(isCrawlSendOk({ ok: false })).toBe(false);
    expect(isCrawlSendOk(null)).toBe(false);
    expect(isCrawlSendOk(undefined)).toBe(false);
  });
});

describe("runLockedCrawl send status", () => {
  test("returns ok: false when send returns unreachable, refusal, or throws, and ok: true when queued", async () => {
    const unreachable = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(2),
        send: async () => ({ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }),
      },
      false,
      () => {},
    );
    expect(unreachable.ok).toBe(false);
    expect(unreachable.report.jobs.length).toBe(2);
    expect(unreachable.text).toContain("not reachable");

    const refused = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(2),
        send: async () => ({ error: "ingest queue full" }),
      },
      false,
      () => {},
    );
    expect(refused.ok).toBe(false);
    expect(refused.report.jobs.length).toBe(2);
    expect(refused.text).toContain("ingest queue full");

    const thrown = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(2),
        send: async () => { throw new Error("port closed"); },
      },
      false,
      () => {},
    );
    expect(thrown.ok).toBe(false);
    expect(thrown.report.jobs.length).toBe(2);
    expect(thrown.text).toContain("port closed");

    const queued = await runLockedCrawl(
      {
        doc: doc("Acme"),
        pageUrl: PAGE,
        pageTitle: "Careers at Acme",
        http: board(2),
        send: async m => ({ queued: (m as { jobs: unknown[] }).jobs.length }),
      },
      false,
      () => {},
    );
    expect(queued.ok).toBe(true);
    expect(queued.report.jobs.length).toBe(2);
    expect(queued.text).toContain("2 queued");
  });
});

describe("sendCrawlUrlChunks (popup LinkedIn 200-URL chunking)", () => {
  test("chunks 450 LinkedIn URLs into 200, 200, and 50 requests, merges descriptions, and aggregates counts", async () => {
    const total = 450;
    const scraped: ScrapedJob[] = Array.from({ length: total }, (_, i) => ({
      id: `job-${i}`,
      title: `Role ${i}`,
      company: "Acme",
      location: "Remote",
      url: `https://www.linkedin.com/jobs/view/${100000 + i}/`,
      snippet: "",
      relevance: { score: 80, fitLabel: "Strong Fit", matchedSignals: [], missingSignals: [] } as never,
    }));

    const sentChunks: number[] = [];
    const progressEvents: Array<{ from: number; to: number; totalChunks: number }> = [];

    const reply = await sendCrawlUrlChunks(
      scraped.map(j => j.url),
      false,
      async msg => {
        expect(msg.type).toBe("crawlToVani");
        expect(msg.mode).toBe("page");
        expect(msg.urls.length).toBeLessThanOrEqual(MAX_CRAWL_URLS);
        sentChunks.push(msg.urls.length);
        return {
          ok: true,
          sendStatus: "sent",
          sentCount: msg.urls.length,
          text: `Sent ${msg.urls.length} jobs.`,
          jobs: msg.urls.map(url => ({
            title: "Role",
            company: "Acme",
            location: "Remote",
            url,
            snippet: `Full description for ${url}`,
          })),
        };
      },
      {
        onChunk: ({ from, to, totalChunks }) => progressEvents.push({ from, to, totalChunks }),
        onJobs: jobs => mergeScrapedDescriptions(scraped, jobs),
      },
    );

    expect(sentChunks).toEqual([200, 200, 50]);
    expect(progressEvents).toEqual([
      { from: 1, to: 200, totalChunks: 3 },
      { from: 201, to: 400, totalChunks: 3 },
      { from: 401, to: 450, totalChunks: 3 },
    ]);
    expect(reply.ok).toBe(true);
    expect(reply.sendStatus).toBe("sent");
    expect(reply.sentCount).toBe(450);
    expect(reply.text).toContain("450 jobs across 3 batches");
    expect(scraped.every(j => j.description === `Full description for ${j.url}`)).toBe(true);
  });

  test("stops remaining chunks and reports partial status when a later chunk fails", async () => {
    const urls = Array.from({ length: 450 }, (_, i) => `https://www.linkedin.com/jobs/view/${200000 + i}/`);
    let calls = 0;
    const reply = await sendCrawlUrlChunks(urls, false, async msg => {
      calls++;
      if (calls === 1) return { ok: true, sendStatus: "sent", sentCount: msg.urls.length, text: "Sent 200." };
      return { ok: false, sendStatus: "failed", sentCount: 0, error: "tab closed" };
    });
    expect(calls).toBe(2);
    expect(reply.ok).toBe(false);
    expect(reply.sendStatus).toBe("partial");
    expect(reply.sentCount).toBe(200);
    expect(reply.text).toContain("Sent 200 jobs before batch 2/3 failed: tab closed");
  });
});

describe("the chunk size is the message validator's bound", () => {
  test("crawlrun and messages share one constant; a full chunk passes checkToContent and one more url does not", () => {
    expect(MAX_CRAWL_URLS).toBe(MESSAGE_MAX_CRAWL_URLS);
    const urls = (n: number): string[] => Array.from({ length: n }, (_, i) => `https://example.com/jobs/${i}`);
    expect(checkToContent({ type: "crawlToVani", saveSearch: false, mode: "page", urls: urls(MAX_CRAWL_URLS) })).toHaveProperty("msg");
    expect(checkToContent({ type: "crawlToVani", saveSearch: false, mode: "page", urls: urls(MAX_CRAWL_URLS + 1) })).toHaveProperty("error");
  });
});
