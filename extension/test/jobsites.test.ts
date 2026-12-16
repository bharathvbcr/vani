import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  MANIFEST_PATH,
  TARGETS,
  loadAggregatorManifest,
} from "../../scripts/sync-aggregator-hosts.mjs";
import { runCrawlToVani } from "../src/crawlrun";
import { INDEED_DOMAINS, JOB_SITES, MAX_SEARCH_CHARS, classifyHost, isUnsupportedSaveHost, jobSiteOf, searchDefaults, searchUrl, unreadSite } from "../src/jobsites";
import { detectPortal } from "../src/portal";
import { DEFAULT_PROFILE } from "../src/relevance";
import { scrapePageJobs } from "../src/scraper";

/** A document that fails the test the moment anything reads it. */
const untouchable = new Proxy({}, {
  get(_t, prop) {
    throw new Error(`the page was read: ${String(prop)}`);
  },
}) as unknown as Document;

describe("jobSiteOf", () => {
  test("names each site on its own domain and subdomains, any case, trailing dot", () => {
    for (const [host, id] of [
      ["www.linkedin.com", "linkedin"], ["linkedin.com", "linkedin"], ["IN.LinkedIn.com", "linkedin"],
      ["www.glassdoor.com", "glassdoor"], ["www.glassdoor.co.in", "glassdoor"], ["www.glassdoor.co.uk", "glassdoor"],
      ["www.glassdoor.ca", "glassdoor"], ["www.glassdoor.com.au", "glassdoor"], ["glassdoor.sg", "glassdoor"],
      ["www.naukri.com", "naukri"], ["naukri.com.", "naukri"],
    ] as const) {
      expect(jobSiteOf(host)?.id).toBe(id);
    }
  });

  test("never a lookalike, a suffix trick or another site", () => {
    for (const host of [
      "", "  ", "notlinkedin.com", "linkedin.com.evil.io", "linkedin.co", "glassdoor-jobs.com",
      "glassdoor.com.evil.io", "myglassdoor.com", "naukri.co", "naukrigulf.com", "evilnaukri.com",
      "boards.greenhouse.io", "indeed.com",
    ]) {
      expect(jobSiteOf(host)).toBeNull();
    }
  });

  test("only Glassdoor and Naukri are unread; LinkedIn's reader stays at the owner's choice", () => {
    expect(unreadSite("www.glassdoor.com")?.id).toBe("glassdoor");
    expect(unreadSite("www.naukri.com")?.id).toBe("naukri");
    expect(unreadSite("www.linkedin.com")).toBeNull();
    expect(unreadSite("jobs.lever.co")).toBeNull();
  });
});

describe("searchUrl", () => {
  test("each site's own search, with the terms encoded", () => {
    expect(searchUrl("linkedin", "ML engineer", "United States")).toBe("https://www.linkedin.com/jobs/search/?keywords=ML+engineer&location=United+States");
    expect(searchUrl("linkedin", "ML engineer")).toBe("https://www.linkedin.com/jobs/search/?keywords=ML+engineer");
    // Glassdoor takes no plain-text location, so none is sent.
    expect(searchUrl("glassdoor", "ML engineer", "Austin")).toBe("https://www.glassdoor.com/Job/jobs.htm?sc.keyword=ML+engineer");
    expect(searchUrl("naukri", "Data Engineer", "Hyderabad")).toBe("https://www.naukri.com/data-engineer-jobs-in-hyderabad?k=Data+Engineer");
    expect(searchUrl("naukri", "C++ / Go developer")).toBe("https://www.naukri.com/c-go-developer-jobs?k=C%2B%2B+%2F+Go+developer");
  });

  test("nothing to search for is no URL", () => {
    for (const site of JOB_SITES) {
      expect(searchUrl(site.id, "")).toBeNull();
      expect(searchUrl(site.id, " \t\n ")).toBeNull();
    }
    // Naukri's search is its ASCII path; a query with no ASCII letter or digit has none.
    expect(searchUrl("naukri", "डेटा इंजीनियर")).toBeNull();
    expect(searchUrl("linkedin", "डेटा इंजीनियर")).toContain("keywords=");
  });

  test("hostile input stays inside the query: no path, host or extra parameter", () => {
    const evil = "x&location=evil#frag/../../admin?\r\nSet-Cookie: a=b";
    for (const site of JOB_SITES) {
      const u = new URL(searchUrl(site.id, evil, "y&k=z#q")!);
      expect(u.hash).toBe("");
      expect(u.username + u.password).toBe("");
      expect(["www.linkedin.com", "www.glassdoor.com", "www.naukri.com"]).toContain(u.host);
      const keys = Array.from(u.searchParams.keys());
      expect(new Set(keys).size).toBe(keys.length);
      expect(u.toString()).not.toMatch(/[\r\n]/);
    }
    const n = new URL(searchUrl("naukri", evil, "../../etc")!);
    expect(n.pathname).toMatch(/^\/[a-z0-9-]+$/);
  });

  test("oversized terms are cut, not refused", () => {
    const u = new URL(searchUrl("linkedin", "a".repeat(10_000), "b".repeat(10_000))!);
    expect(u.searchParams.get("keywords")!.length).toBe(MAX_SEARCH_CHARS);
    expect(u.searchParams.get("location")!.length).toBeLessThanOrEqual(100);
    expect(new URL(searchUrl("naukri", "a".repeat(10_000))!).pathname.length).toBeLessThan(120);
  });
});

describe("searchDefaults", () => {
  test("the first title the user saved, never a built-in default, and their location", () => {
    expect(searchDefaults({ ...DEFAULT_PROFILE })).toEqual({ terms: "", location: "" });
    expect(searchDefaults({ ...DEFAULT_PROFILE, targetTitles: [...DEFAULT_PROFILE.targetTitles, "ml engineer"], preferredLocation: " Bengaluru " }))
      .toEqual({ terms: "ml engineer", location: "Bengaluru" });
  });
});

describe("unread sites are not read", () => {
  test("Scrape on Glassdoor or Naukri returns why, without touching the page", () => {
    for (const host of ["www.glassdoor.com", "www.glassdoor.co.in", "www.naukri.com"]) {
      const r = scrapePageJobs(untouchable, host, undefined, `https://${host}/Job/jobs.htm?sc.keyword=go`);
      expect(r.jobs).toEqual([]);
      expect(r.refused).toContain("terms forbid automated reading");
    }
  });

  test("Crawl on Glassdoor or Naukri fetches, clicks and sends nothing", async () => {
    for (const pageUrl of ["https://www.glassdoor.com/Job/jobs.htm?sc.keyword=go", "https://www.naukri.com/go-jobs"]) {
      const calls: string[] = [];
      const sent: unknown[] = [];
      const r = await runCrawlToVani(
        {
          doc: untouchable, pageUrl, pageTitle: "",
          http: { sleep: async () => {}, fetch: async (u: string) => { calls.push(u); return new Response(""); } },
          send: async m => { sent.push(m); return {}; },
        },
        true, new AbortController().signal, () => {},
      );
      expect(calls).toEqual([]);
      expect(sent).toEqual([]);
      expect(r.text).toContain("Nothing was sent");
      expect(r.report.jobs).toEqual([]);
    }
  });

  test("the portal is told by host alone and offers no Scrape", () => {
    for (const [href, id] of [["https://www.glassdoor.com/Job/index.htm", "glassdoor"], ["https://www.naukri.com/job-listings-x", "naukri"]] as const) {
      const p = detectPortal(untouchable, href);
      expect(p.id).toBe(id);
      expect(p.isJobBoard).toBe(true);
      expect(p.isATS).toBe(false);
      expect(p.tips.join(" ")).not.toContain("Click 'Scrape Jobs'");
    }
  });

  test("LinkedIn keeps its existing reader and portal", () => {
    expect(detectPortal({ querySelector: () => null, querySelectorAll: () => [] }, "https://www.linkedin.com/jobs/search/").id).toBe("linkedin");
  });
});

interface AggregatorVector {
  sites: { id: string; name: string; domains: string[] }[];
  reject: string[];
}

describe("shared aggregator host vector parity", () => {
  const vec = JSON.parse(
    readFileSync(join(import.meta.dir, "vectors", "aggregator-hosts.json"), "utf8"),
  ) as AggregatorVector;

  test("every registered domain and subdomain matches isUnsupportedSaveHost and jobSiteOf where applicable", () => {
    const jobSiteIds = new Set<string>(JOB_SITES.map(s => s.id));
    for (const site of vec.sites) {
      for (const domain of site.domains) {
        for (const host of [domain, `www.${domain}`, `JOBS.${domain.toUpperCase()}.`]) {
          expect(isUnsupportedSaveHost(host)).toBe(true);
          if (jobSiteIds.has(site.id)) {
            expect(jobSiteOf(host)?.id).toBe(site.id);
          } else {
            expect(jobSiteOf(host)).toBeNull();
          }
        }
      }
    }
  });

  test("every rejected and spoofed host is refused by both isUnsupportedSaveHost and jobSiteOf", () => {
    for (const host of vec.reject) {
      expect(isUnsupportedSaveHost(host)).toBe(false);
      expect(jobSiteOf(host)).toBeNull();
    }
  });

  test("generated Go and TypeScript host tables stay in sync with aggregator-hosts.json", () => {
    const manifest = loadAggregatorManifest(MANIFEST_PATH);
    for (const target of TARGETS) {
      const actual = readFileSync(target.path, "utf8");
      const expected = target.render(manifest);
      expect(actual).toBe(expected);
    }
  });

  test("Himalayas, Remote OK, and all 19 Adzuna domains (including adzuna.com.mx) disable save-search", () => {
    const adzunaSite = vec.sites.find(s => s.id === "adzuna");
    expect(adzunaSite?.domains).toHaveLength(19);
    expect(adzunaSite?.domains).toContain("adzuna.com.mx");
    for (const host of ["himalayas.app", "www.himalayas.app", "remoteok.com", "www.remoteok.com", "www.adzuna.com.mx"]) {
      expect(isUnsupportedSaveHost(host)).toBe(true);
    }
    for (const host of ["nothimalayas.app", "notremoteok.com", "adzuna.mx", "adzuna.com.mx.evil.test"]) {
      expect(isUnsupportedSaveHost(host)).toBe(false);
    }
  });
});

describe("classifyHost", () => {
  test("matches all 32 regional Indeed domains and subdomains", () => {
    expect(INDEED_DOMAINS).toHaveLength(32);
    for (const domain of INDEED_DOMAINS) {
      expect(classifyHost(domain)).toBe("indeed");
      expect(classifyHost(`www.${domain}`)).toBe("indeed");
      expect(classifyHost(`JOBS.${domain.toUpperCase()}.`)).toBe("indeed");
    }
  });

  test("matches all supported ATS vendors and job sites", () => {
    const cases: Array<[string, string]> = [
      ["acme.wd5.myworkdayjobs.com", "workday"],
      ["wd1.myworkdaysite.com", "workday"],
      ["careers.workday.com", "workday"],
      // Main's detectPortal matched any host containing "workday.com", which took in Workday's tenant app host.
      ["wd5.myworkday.com", "workday"],
      ["boards.greenhouse.io", "greenhouse"],
      ["job-boards.eu.greenhouse.io", "greenhouse"],
      ["jobs.lever.co", "lever"],
      ["jobs.ashbyhq.com", "ashby"],
      ["jobs.smartrecruiters.com", "smartrecruiters"],
      ["acme.taleo.net", "taleo"],
      ["fa.oraclecloud.com", "taleo"],
      ["careers-acme.icims.com", "icims"],
      ["acme.bamboohr.com", "bamboohr"],
      ["ats.rippling.com", "rippling"],
      ["boards.rippling-ats.com", "rippling"],
      ["career4.successfactors.com", "successfactors"],
      ["career2.successfactors.eu", "successfactors"],
      ["performancemanager4.sapsf.com", "successfactors"],
      ["career5.sapsf.eu", "successfactors"],
      ["www.linkedin.com", "linkedin"],
      ["www.linkedin.cn", "linkedin"],
      ["www.glassdoor.co.in", "glassdoor"],
      ["www.naukri.com", "naukri"],
    ];
    for (const [host, expected] of cases) {
      expect(classifyHost(host)).toBe(expected);
    }
  });

  test("rejects lookalike suffixes and unrelated hosts", () => {
    for (const host of [
      "",
      "   ",
      "linkedin.com.evil.example",
      "notlinkedin.com",
      "indeed.com.evil.example",
      "indeed.co.in.evil.example",
      "greenhouse.io.evil.example",
      "notgreenhouse.io",
      "lever.co.evil.example",
      "ashbyhq.com.evil.example",
      "myworkday.com.evil.example",
      "evilmyworkday.com",
      "myworkdayjobs.com.evil.example",
      "wd5.myworkdaysite.com.evil.example",
      "evil.wd5.myworkdaysite.com",
      "smartrecruiters.com.evil.example",
      "successfactors.com.evil.example",
      "careers.example.com",
    ]) {
      expect(classifyHost(host)).toBeNull();
    }
  });

  test("matches shared portal-hosts.json vectors (TS/Go parity)", () => {
    const vectors = JSON.parse(
      readFileSync(join(import.meta.dir, "vectors", "portal-hosts.json"), "utf8"),
    ) as { cases: Array<{ host: string; portal: string | null }> };
    expect(vectors.cases.length).toBeGreaterThan(0);
    for (const c of vectors.cases) {
      expect(classifyHost(c.host)).toBe(c.portal as ReturnType<typeof classifyHost>);
    }
  });
});
