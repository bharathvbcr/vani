import { describe, expect, test } from "bun:test";
import {
  createTabJobEntry,
  extractTenantPrefix,
  isApplicationStepPath,
  isJobAggregatorHost,
  isMultiTenantAtsHost,
  matchesTabJobContext,
  sanitizeTabJobEntry,
  shouldRetainTabJobContext,
} from "../src/tabcontext";

const RES = { row: { title: "Staff Engineer" } };
const EXP = 9_999_999_999;

describe("extractTenantPrefix and host classification", () => {
  test("extracts tenant prefixes across Greenhouse, Lever, Ashby, and Workday", () => {
    expect(extractTenantPrefix("https://boards.greenhouse.io/acme/jobs/101")).toBe("/acme");
    expect(extractTenantPrefix("https://job-boards.greenhouse.io/Acme/jobs/101")).toBe("/acme");
    expect(extractTenantPrefix("https://boards.eu.greenhouse.io/euroco/jobs/55")).toBe("/euroco");
    expect(extractTenantPrefix("https://boards.greenhouse.io/embed/job_app?for=acme&token=101")).toBe("/acme");
    expect(extractTenantPrefix("https://boards.greenhouse.io/")).toBeNull();

    expect(extractTenantPrefix("https://jobs.lever.co/acme/11111111-1111-1111-1111-111111111111")).toBe("/acme");
    expect(extractTenantPrefix("https://jobs.eu.lever.co/euroco/apply")).toBe("/euroco");

    expect(extractTenantPrefix("https://jobs.ashbyhq.com/acme/11111111-1111-1111-1111-111111111111")).toBe("/acme");
    expect(extractTenantPrefix("https://jobs.ashbyhq.com/Acme/application")).toBe("/acme");

    expect(extractTenantPrefix("https://wd1.myworkdaysite.com/recruiting/acme/ext/job/SF/Eng_R1")).toBe("/recruiting/acme/ext");
    expect(extractTenantPrefix("https://wd5.myworkdaysite.com/en-US/recruiting/Acme/Careers/apply")).toBe("/recruiting/acme/careers");
    expect(extractTenantPrefix("https://wd1.myworkdaysite.com/other/path")).toBeNull();

    expect(extractTenantPrefix("https://acme.wd5.myworkdayjobs.com/en-US/External/job/SF/Eng_R1")).toBe("/external");
    expect(extractTenantPrefix("https://acme.wd5.myworkdayjobs.com/External/apply")).toBe("/external");

    expect(extractTenantPrefix("https://careers.acme.com/jobs/42")).toBeNull();
    expect(extractTenantPrefix("https://www.linkedin.com/jobs/view/123456")).toBeNull();
  });

  test("classifies multi-tenant ATS hosts and job aggregator hosts", () => {
    expect(isMultiTenantAtsHost("boards.greenhouse.io")).toBe(true);
    expect(isMultiTenantAtsHost("jobs.lever.co")).toBe(true);
    expect(isMultiTenantAtsHost("jobs.ashbyhq.com")).toBe(true);
    expect(isMultiTenantAtsHost("wd1.myworkdaysite.com")).toBe(true);
    expect(isMultiTenantAtsHost("acme.wd5.myworkdayjobs.com")).toBe(true);
    expect(isMultiTenantAtsHost("careers.acme.com")).toBe(false);

    expect(isJobAggregatorHost("www.linkedin.com")).toBe(true);
    expect(isJobAggregatorHost("linkedin.com")).toBe(true);
    expect(isJobAggregatorHost("www.indeed.com")).toBe(true);
    expect(isJobAggregatorHost("boards.greenhouse.io")).toBe(false);
    expect(isJobAggregatorHost("careers.acme.com")).toBe(false);
  });

  test("identifies application-step paths", () => {
    expect(isApplicationStepPath("/apply")).toBe(true);
    expect(isApplicationStepPath("/apply/questions")).toBe(true);
    expect(isApplicationStepPath("/acme/application")).toBe(true);
    expect(isApplicationStepPath("/review")).toBe(true);
    expect(isApplicationStepPath("/confirm")).toBe(true);
    expect(isApplicationStepPath("/jobs/42")).toBe(false);
    expect(isApplicationStepPath("/careers/search")).toBe(false);
  });
});

describe("matchesTabJobContext and shouldRetainTabJobContext", () => {
  test("Greenhouse: matches same posting and same-board /apply, rejects other board and other posting", () => {
    const entry = createTabJobEntry(
      "https://boards.greenhouse.io/acme/jobs/101",
      "https://boards.greenhouse.io/acme/jobs/101",
      RES,
      EXP,
    )!;
    expect(entry.tenantPrefix).toBe("/acme");

    // Rule A: exact posting match (including query/hash changes, job-boards host, and embed URL).
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme/jobs/101?utm=abc#app")).toBe(true);
    expect(matchesTabJobContext(entry, "https://job-boards.greenhouse.io/acme/jobs/101")).toBe(true);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/embed/job_app?for=acme&token=101")).toBe(true);

    // Rule C: same board application-step continuation without conflicting ID.
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme/apply")).toBe(true);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme/jobs/101/apply")).toBe(true);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme/apply/questions")).toBe(true);

    // Rejected: different board or different posting ID.
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/otherco/jobs/202")).toBe(false);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/otherco/apply")).toBe(false);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme/jobs/202")).toBe(false);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme/jobs/202/apply")).toBe(false);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/acme")).toBe(false);
    expect(matchesTabJobContext(entry, "https://boards.greenhouse.io/")).toBe(false);
  });

  test("Lever: enforces company tenant boundary and posting slug", () => {
    const id1 = "11111111-1111-1111-1111-111111111111";
    const id2 = "22222222-2222-2222-2222-222222222222";
    const entry = createTabJobEntry(`https://jobs.lever.co/acme/${id1}`, undefined, RES, EXP)!;

    expect(matchesTabJobContext(entry, `https://jobs.lever.co/acme/${id1}/apply`)).toBe(true);
    expect(matchesTabJobContext(entry, "https://jobs.lever.co/acme/apply")).toBe(true);
    expect(matchesTabJobContext(entry, `https://jobs.lever.co/acme/${id2}`)).toBe(false);
    expect(matchesTabJobContext(entry, `https://jobs.lever.co/acme/${id2}/apply`)).toBe(false);
    expect(matchesTabJobContext(entry, `https://jobs.lever.co/otherco/${id1}/apply`)).toBe(false);
    expect(matchesTabJobContext(entry, "https://jobs.lever.co/otherco/apply")).toBe(false);
  });

  test("Ashby: enforces company tenant boundary and posting UUID", () => {
    const id1 = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa";
    const id2 = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb";
    const entry = createTabJobEntry(`https://jobs.ashbyhq.com/acme/${id1}`, undefined, RES, EXP)!;

    expect(matchesTabJobContext(entry, `https://jobs.ashbyhq.com/acme/${id1}/application`)).toBe(true);
    expect(matchesTabJobContext(entry, "https://jobs.ashbyhq.com/acme/application/questions")).toBe(true);
    expect(matchesTabJobContext(entry, `https://jobs.ashbyhq.com/acme/${id2}/application`)).toBe(false);
    expect(matchesTabJobContext(entry, `https://jobs.ashbyhq.com/otherco/${id2}/application`)).toBe(false);
    expect(matchesTabJobContext(entry, "https://jobs.ashbyhq.com/otherco/application")).toBe(false);
  });

  test("Workday shared and tenant hosts: matches same posting routes and same-tenant apply steps, rejects other tenants/postings", () => {
    const shared = createTabJobEntry(
      "https://wd1.myworkdaysite.com/en-US/recruiting/acme/ext/job/San-Francisco/Staff-Eng_R101",
      undefined,
      RES,
      EXP,
    )!;
    expect(shared.tenantPrefix).toBe("/recruiting/acme/ext");

    // Rule A folds Workday apply routes for the same posting.
    expect(matchesTabJobContext(shared, "https://wd1.myworkdaysite.com/recruiting/acme/ext/job/SF/Staff-Eng_R101/apply/autofillWithResume")).toBe(true);
    // Rule C allows same-tenant step without posting slug.
    expect(matchesTabJobContext(shared, "https://wd1.myworkdaysite.com/recruiting/acme/ext/apply/review")).toBe(true);
    // Rejects different tenant or different posting.
    expect(matchesTabJobContext(shared, "https://wd1.myworkdaysite.com/recruiting/otherco/ext/apply/review")).toBe(false);
    expect(matchesTabJobContext(shared, "https://wd1.myworkdaysite.com/recruiting/acme/ext/job/SF/Other-Role_R202/apply")).toBe(false);
    expect(matchesTabJobContext(shared, "https://wd1.myworkdaysite.com/recruiting/acme/ext/job/SF/Other-Role_R202")).toBe(false);

    const tenant = createTabJobEntry(
      "https://acme.wd5.myworkdayjobs.com/en-US/External/job/SF/Staff-Eng_R101",
      undefined,
      RES,
      EXP,
    )!;
    expect(tenant.tenantPrefix).toBe("/external");
    expect(matchesTabJobContext(tenant, "https://acme.wd5.myworkdayjobs.com/External/apply/questions")).toBe(true);
    expect(matchesTabJobContext(tenant, "https://acme.wd5.myworkdayjobs.com/Internal/apply/questions")).toBe(false);
    expect(matchesTabJobContext(tenant, "https://acme.wd5.myworkdayjobs.com/en-US/External/job/SF/Other-Role_R202/apply")).toBe(false);
  });

  test("LinkedIn and job aggregators reject continuation reuse", () => {
    const entry = createTabJobEntry("https://www.linkedin.com/jobs/view/123456", undefined, RES, EXP)!;
    // Exact posting still matches via Rule A.
    expect(matchesTabJobContext(entry, "https://www.linkedin.com/jobs/view/123456?trk=abc")).toBe(true);
    // Any other URL, even with /apply, is rejected.
    expect(matchesTabJobContext(entry, "https://www.linkedin.com/jobs/view/789012")).toBe(false);
    expect(matchesTabJobContext(entry, "https://www.linkedin.com/jobs/apply/questions")).toBe(false);
  });

  test("single-company career site: allows multi-step /apply continuation and rejects unrelated postings or query ID conflicts", () => {
    const entry = createTabJobEntry("https://careers.acme.com/jobs/42", "https://careers.acme.com/jobs/42", RES, EXP)!;
    expect(entry.tenantPrefix).toBeNull();

    expect(matchesTabJobContext(entry, "https://careers.acme.com/apply/questions")).toBe(true);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/apply/review")).toBe(true);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/apply/confirm")).toBe(true);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/jobs/42/apply")).toBe(true);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/apply?gh_jid=42")).toBe(true);

    expect(matchesTabJobContext(entry, "https://careers.acme.com/jobs/99")).toBe(false);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/jobs/99/apply")).toBe(false);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/apply?gh_jid=99")).toBe(false);
    expect(matchesTabJobContext(entry, "https://careers.acme.com/careers")).toBe(false);
    expect(matchesTabJobContext(entry, "https://other.example/apply/questions")).toBe(false);
  });

  test("Rule B: cross-origin embedded frame matches when parent tabURL matches cached postingKey or tabPostingKey", () => {
    const parentEntry = createTabJobEntry(
      "https://careers.acme.com/jobs/42",
      "https://careers.acme.com/jobs/42",
      RES,
      EXP,
    )!;
    expect(
      matchesTabJobContext(parentEntry, "https://embed.ats.example/form/step-2", "https://careers.acme.com/jobs/42"),
    ).toBe(true);
    expect(
      matchesTabJobContext(parentEntry, "https://embed.ats.example/form/step-2", "https://careers.acme.com/jobs/99"),
    ).toBe(false);

    // Entry originally resolved from an embedded iframe on a parent portal URL.
    const iframeEntry = createTabJobEntry(
      "https://embed.ats.example/job/77",
      "https://portal.example/start",
      RES,
      EXP,
    )!;
    expect(
      matchesTabJobContext(iframeEntry, "https://other-embed.ats.example/step2", "https://portal.example/start"),
    ).toBe(true);
    expect(shouldRetainTabJobContext(iframeEntry, "https://portal.example/start")).toBe(true);
    expect(shouldRetainTabJobContext(iframeEntry, "https://portal.example/other")).toBe(false);
  });

  test("sanitizeTabJobEntry drops malformed and expired entries", () => {
    const valid = createTabJobEntry("https://careers.acme.com/jobs/42", undefined, RES, 2000)!;
    expect(sanitizeTabJobEntry(valid, 1000)).toEqual(valid);
    expect(sanitizeTabJobEntry(valid, 2000)).toBeNull();
    expect(sanitizeTabJobEntry(null, 1000)).toBeNull();
    expect(sanitizeTabJobEntry({ ...valid, postingKey: "" }, 1000)).toBeNull();
    expect(sanitizeTabJobEntry({ ...valid, result: null }, 1000)).toBeNull();
  });
});
