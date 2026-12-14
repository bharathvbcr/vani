import { describe, expect, test } from "bun:test";
import { DEFAULT_LINKEDIN_DETAILS, DEFAULT_LINKEDIN_PAGES, crawlLinkedIn, crawlListing, findNext, type PageDeps, type PageJob } from "../src/crawler";
import { runCrawlToVani } from "../src/crawlrun";
import { extractDetail } from "../src/detail";
import { postingKey, readJobInfo } from "../src/jobinfo";
import { isUnsupportedSaveHost } from "../src/jobsites";
import { registerLinkedInDetailReader } from "../src/linkedin-host";
import {
  canonicalLinkedInJobUrl,
  cleanCompanyLogoAlt,
  cleanLinkedInTitle,
  findLinkedInCardButton,
  findLinkedInNextButton,
  findLinkedInScrollContainer,
  isLinkedInHost,
  isLinkedInNoiseLine,
  linkedInJobId,
  linkedInPostingMarker,
  normalizeLinkedInTitleText,
  parseLinkedInMetaLine,
  readLinkedInDetail,
  scrapeLinkedInPage,
} from "../src/linkedin";
import type { UserTargetProfile } from "../src/relevance";
import { namesPosting, scrapePageJobs } from "../src/scraper";

// Lightweight DOM mock supporting compound/descendant CSS selectors, [attr*=], [attr^=], [attr=],
// text/element childNodes, closest(), click(), and virtualized scroll containers.
const ELEMENT_NODE = 1;
const TEXT_NODE = 3;

class MockNode {
  parent: MockEl | null = null;
  constructor(readonly nodeType: number) {}
  get parentElement(): MockEl | null { return this.parent; }
}

class MockText extends MockNode {
  constructor(public data: string) { super(TEXT_NODE); }
  get textContent(): string { return this.data; }
}

class MockEl extends MockNode {
  readonly localName: string;
  readonly tagName: string;
  readonly attrs: Record<string, string>;
  childNodes: MockNode[];
  scrollTop = 0;
  scrollHeight = 0;
  clientHeight = 0;
  onclickHandler?: () => void;
  listeners = new Map<string, Array<(ev: unknown) => void>>();

  constructor(tag: string, attrs: Record<string, string> = {}, children: Array<MockNode | string> = []) {
    super(ELEMENT_NODE);
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    this.attrs = {};
    for (const [k, v] of Object.entries(attrs)) {
      this.attrs[k.toLowerCase()] = v;
    }
    this.childNodes = [];
    for (const c of children) this.appendChild(c);
  }

  appendChild(c: MockNode | string): void {
    const node = typeof c === "string" ? new MockText(c) : c;
    node.parent = this;
    this.childNodes.push(node);
  }

  replaceChildren(...nodes: Array<MockNode | string>): void {
    this.childNodes = [];
    for (const n of nodes) this.appendChild(n);
  }

  get children(): MockEl[] {
    return this.childNodes.filter((c): c is MockEl => c.nodeType === ELEMENT_NODE);
  }

  get textContent(): string {
    return this.childNodes
      .map(c => (c.nodeType === TEXT_NODE ? (c as MockText).data : (c as MockEl).textContent))
      .join("");
  }

  getAttribute(name: string): string | null {
    return Object.prototype.hasOwnProperty.call(this.attrs, name.toLowerCase()) ? this.attrs[name.toLowerCase()]! : null;
  }

  hasAttribute(name: string): boolean {
    return Object.prototype.hasOwnProperty.call(this.attrs, name.toLowerCase());
  }

  setAttribute(name: string, val: string): void {
    this.attrs[name.toLowerCase()] = val;
  }

  closest(sel: string): MockEl | null {
    let cur: MockEl | null = this;
    while (cur) {
      if (matchesSelector(cur, sel)) return cur;
      cur = cur.parent;
    }
    return null;
  }

  querySelectorAll(sel: string): MockEl[] {
    const out: MockEl[] = [];
    const parts = splitTopLevelCommas(sel);
    const walk = (node: MockEl): void => {
      for (const c of node.children) {
        if (parts.some(p => matchesComplex(c, p, this))) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }

  querySelector(sel: string): MockEl | null {
    return this.querySelectorAll(sel)[0] ?? null;
  }

  click(): void {
    this.onclickHandler?.();
  }

  scrollIntoView(): void {}
  addEventListener(type: string, fn: (ev: unknown) => void): void {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }
  removeEventListener(type: string, fn: (ev: unknown) => void): void {
    const list = this.listeners.get(type);
    if (!list) return;
    this.listeners.set(type, list.filter(h => h !== fn));
  }
  dispatchEvent(ev: { type?: string }): boolean {
    const t = ev?.type ?? "";
    for (const fn of this.listeners.get(t) ?? []) fn(ev);
    return true;
  }
}

function splitTopLevelCommas(sel: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let quote = "";
  let start = 0;
  for (let i = 0; i < sel.length; i++) {
    const ch = sel[i]!;
    if (quote) {
      if (ch === quote) quote = "";
      continue;
    }
    if (ch === '"' || ch === "'") { quote = ch; continue; }
    if (ch === "[") depth++;
    else if (ch === "]") depth = Math.max(0, depth - 1);
    else if (ch === "," && depth === 0) {
      out.push(sel.slice(start, i).trim());
      start = i + 1;
    }
  }
  const tail = sel.slice(start).trim();
  if (tail) out.push(tail);
  return out;
}

function matchesSimple(el: MockEl, compound: string): boolean {
  let rest = compound.trim();
  if (!rest) return false;
  const tag = /^[a-zA-Z][a-zA-Z0-9-]*/.exec(rest)?.[0];
  if (tag) {
    if (el.localName !== tag.toLowerCase()) return false;
    rest = rest.slice(tag.length);
  }
  while (rest.length > 0) {
    if (rest.startsWith(".")) {
      const cls = /^\.([a-zA-Z0-9_-]+)/.exec(rest);
      if (!cls) return false;
      const list = (el.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
      if (!list.includes(cls[1]!)) return false;
      rest = rest.slice(cls[0].length);
    } else if (rest.startsWith("[")) {
      const attr = /^\[([a-zA-Z0-9_-]+)(?:([*^$~|]?=)['"]?([^'"\]]*)['"]?)?\]/.exec(rest);
      if (!attr) return false;
      const val = el.getAttribute(attr[1]!);
      if (val === null) return false;
      const op = attr[2];
      const expected = attr[3] ?? "";
      if (op === "=" && val !== expected) return false;
      if (op === "*=" && !val.includes(expected)) return false;
      if (op === "^=" && !val.startsWith(expected)) return false;
      if (op === "$=" && !val.endsWith(expected)) return false;
      if (op === "~=" && !val.split(/\s+/).includes(expected)) return false;
      rest = rest.slice(attr[0].length);
    } else {
      return false;
    }
  }
  return true;
}

function matchesComplex(el: MockEl, complex: string, root: MockEl): boolean {
  const parts = complex.trim().split(/\s+/).filter(Boolean);
  if (parts.length === 0) return false;
  if (!matchesSimple(el, parts[parts.length - 1]!)) return false;
  let cur: MockEl | null = el.parent;
  for (let i = parts.length - 2; i >= 0; i--) {
    const target = parts[i]!;
    while (cur && cur !== root && !matchesSimple(cur, target)) {
      cur = cur.parent;
    }
    if (!cur || cur === root && !matchesSimple(cur, target)) return false;
    cur = cur.parent;
  }
  return true;
}

function matchesSelector(el: MockEl, sel: string): boolean {
  return splitTopLevelCommas(sel).some(p => matchesSimple(el, p));
}

function el(tag: string, attrs: Record<string, string> = {}, ...children: Array<MockNode | string>): MockEl {
  return new MockEl(tag, attrs, children);
}

function makeDoc(bodyChildren: MockEl[], opts: { title?: string; url?: string; headChildren?: MockEl[] } = {}): Document {
  const body = el("body", {}, ...bodyChildren);
  const head = el("head", {}, ...(opts.headChildren ?? []), el("title", {}, opts.title ?? "LinkedIn Jobs"));
  const html = el("html", {}, head, body);
  return {
    title: opts.title ?? "LinkedIn Jobs",
    body: body as unknown as HTMLElement,
    documentElement: html as unknown as HTMLElement,
    defaultView: opts.url ? ({ location: { href: opts.url } } as unknown as Window) : undefined,
    querySelector: (s: string) => html.querySelector(s) as unknown as Element | null,
    querySelectorAll: (s: string) => html.querySelectorAll(s) as unknown as NodeListOf<Element>,
    createElement: (tag: string) => el(tag) as unknown as HTMLElement,
  } as unknown as Document;
}

const PROFILE: Partial<UserTargetProfile> = {
  targetTitles: ["Staff Engineer", "Principal Architect"],
  skills: ["Rust", "Go", "Distributed Systems", "Kubernetes"],
  preferredLocation: "Remote",
};

function makeSduiCard(spec: {
  id: string;
  title: string;
  company: string;
  location: string;
  salary?: string;
  posted?: string;
  selected?: boolean;
  verified?: boolean;
  alumni?: string;
  promoted?: boolean;
  onClick?: () => void;
}): MockEl {
  const srText = `${spec.selected ? "Selected, " : ""}${spec.title}${spec.verified ? " (Verified job)" : ""}`;
  const card = el(
    "div",
    { role: "button", componentkey: `job-card-component-ref-${spec.id}`, tabindex: "0" },
    el(
      "div",
      { class: "ekf123", componentkey: `job-card-component-ref-${spec.id}` },
      el("button", { type: "button", "aria-label": `Dismiss ${spec.title} job` }, "Dismiss"),
      el(
        "p",
        { class: "ekftitle" },
        el("span", { class: "ekfsr" }, srText),
        el("span", { "aria-hidden": "true" }, `${spec.title} `, el("span", {})),
      ),
      el("p", { class: "ekfcomp" }, spec.company),
      el("p", { class: "ekfloc" }, spec.location),
      ...(spec.salary ? [el("p", { class: "ekfsal" }, spec.salary)] : []),
      ...(spec.alumni ? [el("p", { class: "ekfalum" }, spec.alumni)] : []),
      ...(spec.promoted ? [el("p", { class: "ekfprom" }, "Promoted")] : []),
      ...(spec.posted ? [el("p", { class: "ekfpost" }, spec.posted)] : []),
    ),
  );
  if (spec.onClick) card.onclickHandler = spec.onClick;
  return card;
}

function makeSduiDetailPane(spec: {
  id: string;
  title: string;
  company: string;
  companySlug?: string;
  location: string;
  posted?: string;
  descriptionParagraphs: string[];
  onCarouselNext?: () => void;
}): MockEl {
  const carouselBtn = el(
    "button",
    { type: "button", "data-testid": "carousel-inline-right-button", "aria-label": "Next" },
    "Next",
  );
  if (spec.onCarouselNext) carouselBtn.onclickHandler = spec.onCarouselNext;

  const boxChildren: Array<MockNode | string> = [];
  for (const para of spec.descriptionParagraphs) {
    boxChildren.push(el("strong", {}, para));
    boxChildren.push(el("br"));
    boxChildren.push(el("br"));
  }
  boxChildren.push(el("button", { type: "button", "data-testid": "expandable-text-button" }, "… more"));

  return el(
    "div",
    { "data-sdui-screen": "com.linkedin.sdui.flagshipnav.jobs.SemanticJobDetails" },
    el(
      "div",
      { class: "ekfheader" },
      el("a", { href: `/company/${spec.companySlug ?? "acme"}/`, "aria-label": `Company, ${spec.company}.` }, spec.company),
      el(
        "p",
        {},
        el("a", { href: `https://www.linkedin.com/jobs/view/${spec.id}/?trackingId=abc%3D%3D` }, spec.title),
        el("a", { href: "#" }, el("span", { role: "img", "aria-label": "Verified job" }, "Verified")),
      ),
      el("p", {}, el("span", {}, `${spec.company} • ${spec.location}`)),
      el("p", {}, el("span", {}, spec.location.replace(/\s*\([^)]+\)/, "")), " · ", el("span", {}, spec.posted ?? "2 weeks ago"), " · ", el("span", {}, "Over 100 applicants")),
      // Noise links inside detail pane that look like /jobs/search-results/?currentJobId=...
      el("a", { href: `/jobs/search-results/?currentJobId=${spec.id}` }, "Remote"),
      el("a", { href: `/jobs/search-results/?currentJobId=${spec.id}` }, "Full-time"),
      el("a", { href: `/jobs/search-results/?currentJobId=${spec.id}` }, "Show all"),
    ),
    el("div", { id: "jobright-linkedin-banner-mount" }, "Jobright AI Match 92%"),
    el("div", { class: "simplify-jobs-shadow-root" }, "Simplify Copilot Fill"),
    el(
      "div",
      { id: `JobDetails_AboutTheJob_${spec.id}` },
      el("h2", {}, "About the job"),
      el("div", { "data-testid": "expandable-text-box" }, ...boxChildren),
    ),
    el(
      "div",
      { "data-testid": "carousel", "aria-roledescription": "carousel" },
      carouselBtn,
      el("a", { href: `/jobs/search-results/?currentJobId=${spec.id}` }, "Office gallery"),
    ),
  );
}

describe("LinkedIn unit helpers", () => {
  test("isLinkedInHost accepts subdomains and rejects lookalikes", () => {
    expect(isLinkedInHost("www.linkedin.com")).toBe(true);
    expect(isLinkedInHost("linkedin.com")).toBe(true);
    expect(isLinkedInHost("in.linkedin.com.")).toBe(true);
    expect(isLinkedInHost("notlinkedin.com")).toBe(false);
    expect(isLinkedInHost("linkedin.com.evil.io")).toBe(false);
    expect(isLinkedInHost("")).toBe(false);
  });

  test("linkedInJobId and canonicalLinkedInJobUrl handle all ID shapes", () => {
    expect(linkedInJobId("https://www.linkedin.com/jobs/view/4489148114/?trackingId=xyz")).toBe("4489148114");
    expect(linkedInJobId("/jobs/view/architect-ontology-4489148114/?alternateChannel=search")).toBe("4489148114");
    expect(linkedInJobId("/jobs/search-results/?currentJobId=4489148114&refId=abc")).toBe("4489148114");
    expect(linkedInJobId("job-card-component-ref-4489148114")).toBe("4489148114");
    expect(linkedInJobId("JobDetails_AboutTheJob_4489148114")).toBe("4489148114");
    expect(linkedInJobId("urn:li:fsd_jobPosting:4489148114")).toBe("4489148114");
    expect(linkedInJobId("/jobs/preferences")).toBeNull();
    expect(canonicalLinkedInJobUrl("4489148114")).toBe("https://www.linkedin.com/jobs/view/4489148114/");
    expect(canonicalLinkedInJobUrl("bad")).toBe("");
  });

  test("cleanCompanyLogoAlt strips LinkedIn alt prefixes and punctuation", () => {
    expect(cleanCompanyLogoAlt("Company logo for, Deloitte.")).toBe("Deloitte");
    expect(cleanCompanyLogoAlt("Company logo for Acme Corp")).toBe("Acme Corp");
    expect(cleanCompanyLogoAlt("Anthropic Logo")).toBe("Anthropic");
    expect(cleanCompanyLogoAlt("LinkedIn")).toBe("");
    expect(cleanCompanyLogoAlt("Company logo")).toBe("");
  });

  test("normalizeLinkedInTitleText and cleanLinkedInTitle remove Selected, Verified job, and doubled titles", () => {
    expect(normalizeLinkedInTitleText("Selected, Staff Systems Engineer (Verified job)")).toBe("Staff Systems Engineer");
    expect(normalizeLinkedInTitleText("Principal Architect (Verified job)Principal Architect")).toBe("Principal Architect");
    expect(normalizeLinkedInTitleText("Cloud Engineer Cloud Engineer")).toBe("Cloud Engineer");

    const cardTitleP = el(
      "p",
      {},
      el("span", { class: "ekfsr" }, "Selected, Architect, Ontology & AI Innovation (Verified job)"),
      el("span", { "aria-hidden": "true" }, "Architect, Ontology & AI Innovation ", el("span", {})),
    );
    expect(cleanLinkedInTitle(cardTitleP as unknown as Element)).toBe("Architect, Ontology & AI Innovation");
  });

  test("parseLinkedInMetaLine and isLinkedInNoiseLine filter UI chrome cleanly", () => {
    expect(isLinkedInNoiseLine("6 school alumni work here")).toBe(true);
    expect(isLinkedInNoiseLine("Promoted")).toBe(true);
    expect(isLinkedInNoiseLine("Be an early applicant")).toBe(true);
    expect(isLinkedInNoiseLine("Acme Corp")).toBe(false);

    const parsed = parseLinkedInMetaLine("Beta Labs • Seattle, WA (Hybrid) • $180K/yr - $240K/yr • 401(k)");
    expect(parsed).toEqual({
      company: "Beta Labs",
      location: "Seattle, WA (Hybrid)",
      salary: "$180K/yr - $240K/yr",
    });
  });

  test("isUnsupportedSaveHost flags aggregator domains and ignores lookalikes and ATS hosts", () => {
    expect(isUnsupportedSaveHost("www.linkedin.com")).toBe(true);
    expect(isUnsupportedSaveHost("in.indeed.com")).toBe(true);
    expect(isUnsupportedSaveHost("glassdoor.co.uk")).toBe(true);
    expect(isUnsupportedSaveHost("www.naukri.com")).toBe(true);
    expect(isUnsupportedSaveHost("boards.greenhouse.io")).toBe(false);
    expect(isUnsupportedSaveHost("jobs.acme.wd5.myworkdayjobs.com")).toBe(false);
    expect(isUnsupportedSaveHost("notlinkedin.com")).toBe(false);
  });
});

describe("LinkedIn SDUI /jobs/search-results/ scraping", () => {
  test("extracts SDUI cards, boardTotal, full split-pane JD, and excludes upsells/carousels/third-party noise", () => {
    const pageUrl = "https://www.linkedin.com/jobs/search-results/?currentJobId=4489148114";
    const card1 = makeSduiCard({
      id: "4489148114",
      title: "Architect, Ontology & AI Innovation",
      company: "Acme Corp",
      location: "Austin, TX (Remote)",
      salary: "$180K/yr - $240K/yr",
      alumni: "6 school alumni work here",
      promoted: true,
      posted: "2 weeks ago",
      selected: true,
      verified: true,
    });
    const card2 = makeSduiCard({
      id: "4490001122",
      title: "Principal Distributed Systems Engineer",
      company: "Beta Cloud",
      location: "Seattle, WA (Hybrid)",
      posted: "3 days ago",
      verified: true,
    });
    const nextBtn = el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible" }, el("span", {}, "Next"));
    const leftPane = el(
      "div",
      { "data-testid": "lazy-column", "data-component-type": "LazyColumn", componentkey: "SearchResultsMainContent" },
      el("p", {}, "242 results"),
      card1,
      card2,
      el("a", { href: "/premium/products?utype=job" }, "Unlock Premium for free"),
      el("button", { type: "button", "data-testid": "pagination-indicator-0", "aria-current": "true" }, "1"),
      el("button", { type: "button", "data-testid": "pagination-indicator-1" }, "2"),
      nextBtn,
    );
    const detailPane = makeSduiDetailPane({
      id: "4489148114",
      title: "Architect, Ontology & AI Innovation",
      company: "Acme Corp",
      location: "Austin, TX (Remote)",
      posted: "2 weeks ago",
      descriptionParagraphs: [
        "About Acme: We build distributed systems in Rust and Go on Kubernetes.",
        "What you will do: Design ontology and AI orchestration pipelines at scale.",
      ],
    });
    const doc = makeDoc([leftPane, detailPane], {
      title: "Architect, Ontology & AI Innovation | Acme Corp | LinkedIn",
      url: pageUrl,
      headChildren: [el("meta", { property: "og:site_name", content: "LinkedIn" })],
    });

    const res = scrapePageJobs(doc, "www.linkedin.com", PROFILE, pageUrl);
    expect(res.boardTotal).toBe(242);
    expect(res.jobs).toHaveLength(2);
    expect(res.unread).toBe(0);

    const first = res.jobs.find(j => j.url === "https://www.linkedin.com/jobs/view/4489148114/")!;
    expect(first).toBeDefined();
    expect(first.title).toBe("Architect, Ontology & AI Innovation");
    expect(first.company).toBe("Acme Corp");
    expect(first.location).toBe("Austin, TX (Remote)");
    expect(first.salary).toBe("$180K/yr - $240K/yr");
    expect(first.posted).toBe("2 weeks ago");
    expect(first.description).toContain("Design ontology and AI orchestration pipelines at scale.");
    expect(first.description).not.toContain("… more");
    expect(first.description).not.toContain("Jobright");
    expect(first.description).not.toContain("Simplify Copilot");
    // Full JD relevance matches Distributed Systems, Rust, Go, Kubernetes from the description pane.
    expect(first.relevance.matchedSkills.length).toBeGreaterThanOrEqual(4);
    expect(first.relevance.matchedSkills).toEqual(expect.arrayContaining(["distributed systems", "rust", "go", "kubernetes"]));

    const second = res.jobs.find(j => j.url === "https://www.linkedin.com/jobs/view/4490001122/")!;
    expect(second).toBeDefined();
    expect(second.title).toBe("Principal Distributed Systems Engineer");
    expect(second.company).toBe("Beta Cloud");
    expect(second.location).toBe("Seattle, WA (Hybrid)");
    expect(res.jobs.some(j => /unlock premium|show all|remote|full-time/i.test(j.title))).toBe(false);
  });

  test("detail pane logo alt fallback cleans 'Company logo for, Deloitte.'", () => {
    const detail = el(
      "div",
      { "data-sdui-screen": "com.linkedin.sdui.flagshipnav.jobs.SemanticJobDetails" },
      el("img", { src: "https://media.licdn.com/logo.png", alt: "Company logo for, Deloitte." }),
      el("p", {}, el("a", { href: "https://www.linkedin.com/jobs/view/4455667788/" }, "Platform Security Lead")),
      el("div", { id: "JobDetails_AboutTheJob_4455667788" }, el("div", { "data-testid": "expandable-text-box" }, "Lead cloud platform security across multi-region clusters.")),
    );
    const doc = makeDoc([detail], { url: "https://www.linkedin.com/jobs/view/4455667788/" });
    const d = readLinkedInDetail(doc, "https://www.linkedin.com/jobs/view/4455667788/");
    expect(d).not.toBeNull();
    expect(d?.company).toBe("Deloitte");
    expect(d?.title).toBe("Platform Security Lead");
    expect(d?.url).toBe("https://www.linkedin.com/jobs/view/4455667788/");
  });
});

describe("LinkedIn Jobs Home (/jobs/), Legacy & Standalone views", () => {
  test("Jobs Home feed extracts clean postings and excludes Preferences, Tracker, Premium, Show all, and Career Insights", () => {
    const url = "https://www.linkedin.com/jobs/";
    const doc = makeDoc(
      [
        el("nav", {}, el("a", { href: "/jobs/preferences" }, "Preferences"), el("a", { href: "/jobs-tracker" }, "Job tracker")),
        el(
          "div",
          { role: "listitem" },
          el(
            "a",
            { href: "/jobs/search-results?currentJobId=4411223344&trk=home_feed" },
            el("p", {}, "Principal Systems Engineer (Verified job)Principal Systems Engineer"),
            el("p", {}, "Beta Labs • Seattle, WA (Hybrid) • $180K/yr - $240K/yr"),
          ),
        ),
        el("a", { href: "/jobs/search-results/?origin=JOBS_HOME" }, "Show all"),
        el("a", { href: "/explore-career-insights?job_title=software+engineer" }, "My Career Insights"),
        el("a", { href: "/talent/job-posting-redirect?jobId=12345" }, "Post a free job"),
        el("a", { href: "/premium/products?utype=job" }, "Unlock Premium"),
      ],
      { title: "Jobs | LinkedIn", url },
    );

    const res = scrapePageJobs(doc, "www.linkedin.com", PROFILE, url);
    expect(res.jobs).toHaveLength(1);
    const job = res.jobs[0]!;
    expect(job.title).toBe("Principal Systems Engineer");
    expect(job.company).toBe("Beta Labs");
    expect(job.location).toBe("Seattle, WA (Hybrid)");
    expect(job.salary).toBe("$180K/yr - $240K/yr");
    expect(job.url).toBe("https://www.linkedin.com/jobs/view/4411223344/");
  });

  test("Legacy li[data-occludable-job-id] + nested .job-card-container avoids duplicate cards and skips empty skeletons", () => {
    const doc = makeDoc(
      [
        el(
          "ul",
          { class: "jobs-search-results-list" },
          el(
            "li",
            { class: "jobs-search-results__list-item", "data-occludable-job-id": "4400112233" },
            el(
              "div",
              { class: "job-card-container", "data-job-id": "4400112233" },
              el("a", { class: "job-card-list__title--link", href: "/jobs/view/4400112233/?trk=search" }, "Staff Go Engineer (Verified job)"),
              el("div", { class: "artdeco-entity-lockup__subtitle" }, "Gamma IO"),
              el("div", { class: "artdeco-entity-lockup__caption" }, "Remote"),
            ),
          ),
          // Skeleton unhydrated list item with no title
          el("li", { class: "jobs-search-results__list-item", "data-occludable-job-id": "4400998877" }, el("div", { class: "job-card-container" })),
        ),
      ],
      { url: "https://www.linkedin.com/jobs/search/?keywords=Go" },
    );

    const res = scrapeLinkedInPage(doc, "https://www.linkedin.com/jobs/search/?keywords=Go", PROFILE);
    expect(res.jobs).toHaveLength(1);
    expect(res.jobs[0]!.url).toBe("https://www.linkedin.com/jobs/view/4400112233/");
    expect(res.jobs[0]!.title).toBe("Staff Go Engineer");
    expect(res.jobs[0]!.company).toBe("Gamma IO");
  });

  test("Standalone /jobs/view/<id>/ with legacy #job-details extracts single posting", () => {
    const url = "https://www.linkedin.com/jobs/view/4422334455/";
    const doc = makeDoc(
      [
        el("h1", { class: "top-card-layout__title" }, "Founding Rust Engineer"),
        el("a", { class: "topcard__org-name-link", href: "/company/delta-ai/" }, "Delta AI"),
        el("span", { class: "topcard__flavor--bullet" }, "San Francisco, CA"),
        el("div", { id: "job-details" }, "Build core Rust inference kernels and distributed storage engines."),
      ],
      { url },
    );

    const res = scrapePageJobs(doc, "www.linkedin.com", PROFILE, url);
    expect(res.jobs).toHaveLength(1);
    expect(res.jobs[0]!.title).toBe("Founding Rust Engineer");
    expect(res.jobs[0]!.company).toBe("Delta AI");
    expect(res.jobs[0]!.description).toContain("Build core Rust inference kernels");
  });
});

describe("jobinfo, detail, and global scraper/crawler hardening", () => {
  test("readJobInfo and postingKey handle LinkedIn SDUI detail pane transitions cleanly", () => {
    registerLinkedInDetailReader(readLinkedInDetail);
    const pane1 = makeSduiDetailPane({
      id: "4410000001",
      title: "Staff Rust Engineer",
      company: "Acme Corp",
      location: "Austin, TX (Remote)",
      descriptionParagraphs: ["A".repeat(120) + " Build Rust storage engines."],
    });
    const doc1 = makeDoc([pane1], {
      url: "https://www.linkedin.com/jobs/search-results/?currentJobId=4410000001",
      headChildren: [el("meta", { property: "og:site_name", content: "LinkedIn" })],
    });

    const info1 = readJobInfo(doc1, { href: "https://www.linkedin.com/jobs/search-results/?currentJobId=4410000001", portal: "linkedin" });
    expect(info1.title).toBe("Staff Rust Engineer");
    expect(info1.company).toBe("Acme Corp");
    expect(info1.description).toContain("Build Rust storage engines.");

    const k1 = postingKey(doc1, "https://www.linkedin.com/jobs/search-results/");

    const pane2 = makeSduiDetailPane({
      id: "4410000002",
      title: "Principal Go Engineer",
      company: "Beta Corp",
      location: "New York, NY (Hybrid)",
      descriptionParagraphs: ["B".repeat(120) + " Build Go control planes."],
    });
    const doc2 = makeDoc([pane2], { url: "https://www.linkedin.com/jobs/search-results/?currentJobId=4410000002" });
    const k2 = postingKey(doc2, "https://www.linkedin.com/jobs/search-results/");
    expect(k2).not.toBe(k1);

    // No detail pane on LinkedIn must never leak company: "LinkedIn"
    const emptyDoc = makeDoc([], {
      url: "https://www.linkedin.com/jobs/",
      headChildren: [el("meta", { property: "og:site_name", content: "LinkedIn" })],
    });
    const emptyInfo = readJobInfo(emptyDoc, { href: "https://www.linkedin.com/jobs/", portal: "linkedin" });
    expect(emptyInfo).toEqual({ company: "", title: "", description: "" });
  });

  test("extractDetail picks SDUI expandable-text-box without '... more' or third-party noise", () => {
    const detail = makeSduiDetailPane({
      id: "4489148114",
      title: "Architect, Ontology & AI Innovation",
      company: "Acme Corp",
      location: "Austin, TX (Remote)",
      descriptionParagraphs: ["Design scalable ontology pipelines and distributed knowledge graphs for enterprise teams."],
    });
    const doc = makeDoc([detail]);
    const extracted = extractDetail(doc, "https://www.linkedin.com/jobs/view/4489148114/");
    expect(extracted.description).toContain("Design scalable ontology pipelines");
    expect(extracted.description).not.toContain("… more");
    expect(extracted.description).not.toContain("Jobright");
    expect(extracted.description).not.toContain("Simplify Copilot");
  });

  test("namesPosting recognizes currentJobId query param; findNext ignores carousel Next buttons", () => {
    expect(namesPosting("https://www.linkedin.com/jobs/search-results/?currentJobId=4489148114")).toBe(true);
    expect(namesPosting("https://www.linkedin.com/jobs/preferences")).toBe(false);

    const carouselNext = el("button", { type: "button", "data-testid": "carousel-inline-right-button", "aria-label": "Next" }, "Next");
    const realNext = el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible" }, "Next");
    const doc = makeDoc([
      el("div", { "data-testid": "carousel", "aria-roledescription": "carousel" }, carouselNext),
      realNext,
    ]);

    const step = findNext(doc, "https://www.linkedin.com/jobs/search-results/");
    expect(step.kind).toBe("click");
    if (step.kind === "click") expect(step.el).toBe(realNext as unknown as HTMLElement);
    expect(findLinkedInNextButton(doc)).toBe(realNext as unknown as HTMLElement);
  });

  test("scrapeGeneric ignores query-param false positives (?utype=job) and rejects job-board company names", () => {
    const doc = makeDoc(
      [
        el("img", { class: "logo", alt: "Company logo for, Acme Labs." }),
        el("a", { href: "/premium/products?utype=job" }, "Unlock Career Premium"),
        el("a", { href: "/explore-career-insights?job_title=engineer" }, "Explore Career Insights"),
        el("a", { href: "/careers/jobs/991122-staff-engineer" }, "Staff Engineer"),
      ],
      {
        title: "Staff Engineer | Indeed",
        headChildren: [el("meta", { property: "og:site_name", content: "Indeed" })],
      },
    );
    const res = scrapePageJobs(doc, "careers.acmelabs.example", PROFILE, "https://careers.acmelabs.example/careers");
    expect(res.jobs).toHaveLength(1);
    expect(res.jobs[0]!.title).toBe("Staff Engineer");
    expect(res.jobs[0]!.company).toBe("Acme Labs");
  });
});

describe("crawlLinkedIn live-DOM virtualized scroll + split-pane capture + pagination", () => {
  test("scrolls virtualized list, clicks thin cards for full JDs, ignores carousel Next, advances pages, makes zero HTTP fetches", async () => {
    let page = 1;
    let selectedId = "4410000001";
    let carouselClicks = 0;
    let loadCalls = 0;

    const descriptions: Record<string, { title: string; company: string; location: string; jd: string }> = {
      "4410000001": { title: "Staff Rust Engineer", company: "Acme Corp", location: "Austin, TX (Remote)", jd: "Rust systems engineering for distributed consensus and storage engines. ".repeat(8) },
      "4410000002": { title: "Principal Go Architect", company: "Beta Cloud", location: "Seattle, WA (Remote)", jd: "Go orchestration services, telemetry, and high-throughput API gateways. ".repeat(8) },
      "4410000003": { title: "Senior Platform Engineer", company: "Gamma Labs", location: "Denver, CO (Hybrid)", jd: "Kubernetes control plane automation and zero-trust service mesh. ".repeat(8) },
    };

    const leftCol = el("div", { "data-testid": "lazy-column", "data-component-type": "LazyColumn", componentkey: "SearchResultsMainContent" });
    leftCol.clientHeight = 400;
    leftCol.scrollHeight = 900;

    const detailHost = el("div", {});

    function renderDetail(id: string): void {
      selectedId = id;
      const d = descriptions[id]!;
      detailHost.replaceChildren(
        makeSduiDetailPane({
          id,
          title: d.title,
          company: d.company,
          location: d.location,
          descriptionParagraphs: [d.jd],
          onCarouselNext: () => { carouselClicks++; },
        }),
      );
    }

    function renderLeft(): void {
      const nextBtn = el(
        "button",
        page === 1
          ? { type: "button", "data-testid": "pagination-controls-next-button-visible" }
          : { type: "button", "data-testid": "pagination-controls-next-button-visible", disabled: "true" },
        "Next",
      );
      nextBtn.onclickHandler = () => {
        if (page === 1) {
          page = 2;
          leftCol.scrollTop = 0;
          renderLeft();
          renderDetail("4410000003");
        }
      };

      const children: MockEl[] = [el("p", {}, "3 results")];
      if (page === 1) {
        children.push(
          makeSduiCard({
            id: "4410000001",
            title: descriptions["4410000001"]!.title,
            company: descriptions["4410000001"]!.company,
            location: descriptions["4410000001"]!.location,
            selected: selectedId === "4410000001",
            onClick: () => renderDetail("4410000001"),
          }),
        );
        // Card 2 only hydrates after scrolling the virtualized LazyColumn downward!
        if (leftCol.scrollTop >= 300) {
          children.push(
            makeSduiCard({
              id: "4410000002",
              title: descriptions["4410000002"]!.title,
              company: descriptions["4410000002"]!.company,
              location: descriptions["4410000002"]!.location,
              selected: selectedId === "4410000002",
              onClick: () => renderDetail("4410000002"),
            }),
          );
        }
      } else {
        children.push(
          makeSduiCard({
            id: "4410000003",
            title: descriptions["4410000003"]!.title,
            company: descriptions["4410000003"]!.company,
            location: descriptions["4410000003"]!.location,
            selected: selectedId === "4410000003",
            onClick: () => renderDetail("4410000003"),
          }),
        );
      }
      children.push(nextBtn);
      leftCol.replaceChildren(...children);
    }

    renderLeft();
    renderDetail("4410000001");
    leftCol.addEventListener("scroll", () => { renderLeft(); });

    const pageUrl = "https://www.linkedin.com/jobs/search-results/?keywords=Rust";
    const doc = makeDoc([leftCol, detailHost], { url: pageUrl });
    expect(findLinkedInScrollContainer(doc)).toBe(leftCol as unknown as HTMLElement);
    expect(findLinkedInCardButton(doc, "4410000001")).not.toBeNull();

    const deps: PageDeps = {
      scrape: (d, u) => {
        const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
        return {
          jobs: r.jobs.map((j): PageJob => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet, posted: j.posted })),
          unread: r.unread,
          ...(r.boardTotal !== undefined ? { boardTotal: r.boardTotal } : {}),
        };
      },
      load: async () => { loadCalls++; throw new Error("must not fetch HTTP pages on LinkedIn"); },
      loadDetail: async () => { loadCalls++; throw new Error("must not fetch HTTP details on LinkedIn"); },
      sleep: async () => {},
    };

    const report = await crawlListing(doc, pageUrl, deps, { delayMs: 0, pageWaitMs: 500, detailWaitMs: 500, profile: PROFILE });
    expect(loadCalls).toBe(0);
    expect(carouselClicks).toBe(0);
    expect(report.requests).toBe(0);
    expect(report.parts).toBe(2);
    expect(report.listed).toBe(3);
    expect(report.expected).toBe(3);
    expect(report.complete).toBe(true);
    expect(report.notes).toEqual([]);
    for (const id of ["4410000001", "4410000002", "4410000003"]) {
      const job = report.jobs.find(j => j.url === canonicalLinkedInJobUrl(id));
      expect(job).toBeDefined();
      expect(job!.snippet.length).toBeGreaterThan(400);
      expect(job!.snippet).toContain(descriptions[id]!.jd.slice(0, 60));
    }
  });

  test("crawlLinkedIn reports failures and AbortSignal honestly (never silently complete)", async () => {
    // 6 thin cards whose clicks never populate the detail pane -> stops after 5 consecutive failures.
    const cards = Array.from({ length: 6 }, (_, i) =>
      makeSduiCard({
        id: `449900000${i + 1}`,
        title: `Engineer ${i + 1}`,
        company: "Acme Corp",
        location: "Remote",
      }),
    );
    const leftCol = el(
      "div",
      { "data-testid": "lazy-column", componentkey: "SearchResultsMainContent" },
      el("p", {}, "6 results"),
      ...cards,
      el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible", disabled: "true" }, "Next"),
    );
    const pageUrl = "https://www.linkedin.com/jobs/search-results/?keywords=Engineer";
    const doc = makeDoc([leftCol], { url: pageUrl });
    const deps: PageDeps = {
      scrape: (d, u) => {
        const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
        return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.snippet })), unread: 0, boardTotal: r.boardTotal };
      },
      sleep: async () => {},
    };

    const failReport = await crawlLinkedIn(doc, pageUrl, deps, { delayMs: 0, detailWaitMs: 0, profile: PROFILE });
    expect(failReport.complete).toBe(false);
    expect(failReport.notes.some(n => n.includes("could not be read"))).toBe(true);
    expect(failReport.notes.some(n => n.includes("5 failures in a row"))).toBe(true);

    const ac = new AbortController();
    ac.abort();
    const abortReport = await crawlLinkedIn(doc, pageUrl, deps, { signal: ac.signal, delayMs: 0 });
    expect(abortReport.complete).toBe(false);
    expect(abortReport.notes).toContain("stopped");
  });

  test("regression: SDUI salary lines, middle-dot metadata, popup overlays, standalone + similar jobs, JSON-LD dedupe, and dynamic LazyColumn growth", async () => {
    // 1. SDUI salary-only <p> with company already set does not duplicate salary into snippet or company
    const sduiCard = makeSduiCard({
      id: "4477112233",
      title: "Staff Rust Engineer",
      company: "Acme Corp",
      location: "Austin, TX (Remote)",
      salary: "$180K/yr - $240K/yr (base)",
    });
    const sduiDoc = makeDoc(
      [el("div", { componentkey: "SearchResultsMainContent" }, sduiCard)],
      { url: "https://www.linkedin.com/jobs/search-results/" },
    );
    const sduiRes = scrapeLinkedInPage(sduiDoc, "https://www.linkedin.com/jobs/search-results/", PROFILE);
    expect(sduiRes.jobs).toHaveLength(1);
    expect(sduiRes.jobs[0]!.company).toBe("Acme Corp");
    expect(sduiRes.jobs[0]!.salary).toBe("$180K/yr - $240K/yr");
    expect(sduiRes.jobs[0]!.snippet).toBe("Acme Corp · Austin, TX (Remote) · $180K/yr - $240K/yr");

    // 2. ·-delimited salary/benefit, single-word legacy location ("London"), and jobright-linkedin-popup-mount exclusion
    const detailDom = el(
      "div",
      { class: "job-view-layout" },
      el("h1", { class: "top-card-layout__title" }, "Principal Systems Engineer"),
      el("a", { class: "topcard__org-name-link", href: "/company/beta/" }, "Beta Labs"),
      el("span", { class: "topcard__flavor--bullet" }, "London"),
      el("p", {}, "London · 3 days ago · $180K/yr - $240K/yr · 401(k)"),
      el("div", { id: "jobright-linkedin-popup-mount" }, "Jobright Popup Noise"),
      el("div", { id: "job-details" }, "Build high-throughput distributed consensus engines in Rust."),
    );
    const detailUrl = "https://www.linkedin.com/jobs/view/4477223344/";
    const detailDoc = makeDoc([detailDom], { url: detailUrl });
    const parsedDetail = readLinkedInDetail(detailDoc, detailUrl);
    expect(parsedDetail).not.toBeNull();
    expect(parsedDetail!.location).toBe("London");
    expect(parsedDetail!.salary).toBe("$180K/yr - $240K/yr");
    expect(parsedDetail!.posted).toBe("3 days ago");
    expect(parsedDetail!.description).not.toContain("Jobright Popup Noise");
    expect(extractDetail(detailDoc, detailUrl).description).not.toContain("Jobright Popup Noise");

    // 3. Standalone /jobs/view/<id>/ with sidebar "Similar jobs" + JSON-LD dedupes primary posting cleanly
    const ldJson = JSON.stringify({
      "@context": "https://schema.org",
      "@type": "JobPosting",
      title: "Principal Systems Engineer",
      url: "https://www.linkedin.com/jobs/view/4477223344/?trk=public_jobs",
      hiringOrganization: { "@type": "Organization", name: "Beta Labs" },
      jobLocation: { "@type": "Place", address: { addressLocality: "London" } },
      description: "Build high-throughput distributed consensus engines in Rust and Go.",
    });
    const standaloneWithSidebar = makeDoc(
      [
        detailDom,
        el("ul", {}, el("li", {}, el("a", { href: "/jobs/view/4477999999/" }, el("p", {}, "Similar Role"), el("p", {}, "Other Co • Remote")))),
      ],
      {
        url: detailUrl,
        headChildren: [el("script", { type: "application/ld+json" }, ldJson)],
      },
    );
    const standaloneRes = scrapePageJobs(standaloneWithSidebar, "www.linkedin.com", PROFILE, detailUrl);
    expect(standaloneRes.jobs.filter(j => linkedInJobId(j.url) === "4477223344")).toHaveLength(1);
    expect(standaloneRes.jobs.some(j => linkedInJobId(j.url) === "4477999999")).toBe(true);

    // 4. Nested scrollable LazyColumn inside non-scrollable SearchResultsMainContent + dynamic scrollHeight growth
    const nestedCol = el("div", { "data-testid": "lazy-column", "data-component-type": "LazyColumn" });
    nestedCol.clientHeight = 400;
    nestedCol.scrollHeight = 700; // initial maxTop = 300; grows to 1100 once scrollTop >= 300!
    const outerSearch = el("div", { componentkey: "SearchResultsMainContent" }, nestedCol);
    const dynamicDoc = makeDoc([outerSearch], { url: "https://www.linkedin.com/jobs/search-results/?keywords=Rust" });
    expect(findLinkedInScrollContainer(dynamicDoc)).toBe(nestedCol as unknown as HTMLElement);

    const dynamicDetail = el("div", {});
    const renderDynamic = (): void => {
      const cards: MockEl[] = [
        el("p", {}, "2 results"),
        makeSduiCard({
          id: "4488000001",
          title: "Rust Core Engineer",
          company: "Acme",
          location: "Remote",
          onClick: () => dynamicDetail.replaceChildren(makeSduiDetailPane({ id: "4488000001", title: "Rust Core Engineer", company: "Acme", location: "Remote", descriptionParagraphs: ["Rust storage internals. ".repeat(15)] })),
        }),
      ];
      if (nestedCol.scrollTop >= 300) {
        nestedCol.scrollHeight = 1100;
      }
      if (nestedCol.scrollTop >= 600) {
        cards.push(
          makeSduiCard({
            id: "4488000002",
            title: "Distributed Systems Architect",
            company: "Beta",
            location: "Remote",
            onClick: () => dynamicDetail.replaceChildren(makeSduiDetailPane({ id: "4488000002", title: "Distributed Systems Architect", company: "Beta", location: "Remote", descriptionParagraphs: ["Distributed consensus in Go and Rust. ".repeat(15)] })),
          }),
        );
      }
      cards.push(el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible", disabled: "true" }, "Next"));
      nestedCol.replaceChildren(...cards);
    };
    renderDynamic();
    dynamicDoc.body.appendChild(dynamicDetail as unknown as Node);
    nestedCol.addEventListener("scroll", renderDynamic);

    const dynamicReport = await crawlLinkedIn(
      dynamicDoc,
      "https://www.linkedin.com/jobs/search-results/?keywords=Rust",
      {
        scrape: (d, u) => {
          const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
          return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet })), unread: r.unread, boardTotal: r.boardTotal };
        },
        sleep: async () => {},
      },
      { delayMs: 0, detailWaitMs: 200, profile: PROFILE },
    );
    expect(dynamicReport.listed).toBe(2);
    expect(dynamicReport.complete).toBe(true);
  });

  test("regression: corporate-suffix commas never swap company and location, short real JDs still mark complete, and defaults cover full LinkedIn search", async () => {
    expect(DEFAULT_LINKEDIN_DETAILS).toBe(1000);
    expect(DEFAULT_LINKEDIN_PAGES).toBe(40);

    const corpMeta = [
      ["Maltbie Global, LLC", "Litchfield Park, AZ (Hybrid)"],
      ["FUJIFILM Electronic Materials U.S.A., Inc.", "Mesa, AZ (On-site)"],
      ["Castle Biosciences, Inc.", "Scottsdale, AZ"],
      ["Scribd, Inc.", "Phoenix, AZ (Remote)"],
    ];
    for (const [comp, loc] of corpMeta) {
      const parsed = parseLinkedInMetaLine(`${comp} • ${loc} • $160K/yr - $210K/yr`);
      expect(parsed.company).toBe(comp);
      expect(parsed.location).toBe(loc);
      const rev = parseLinkedInMetaLine(`${loc} • ${comp}`);
      expect(rev.company).toBe(comp);
      expect(rev.location).toBe(loc);
    }

    // Even a short real JD (< 400 bytes) captured via click must be marked complete without false missing-description notes,
    // and authoritative detail-pane company must win over card heuristics.
    let activeId = "4466000001";
    const shortDetail = el("div", {});
    const renderShortDetail = (id: string) => {
      activeId = id;
      const map: Record<string, { title: string; company: string; loc: string; jd: string }> = {
        "4466000001": { title: "Edge AI Lead", company: "Maltbie Global, LLC", loc: "Litchfield Park, AZ (Hybrid)", jd: "Short concise role spec under 400 bytes for testing full-JD capture." },
        "4466000002": { title: "Cloud AI Engineer", company: "Scribd, Inc.", loc: "Phoenix, AZ (Remote)", jd: "Concise second role description for Scribd, Inc. under 400 bytes." },
      };
      const row = map[id]!;
      shortDetail.replaceChildren(makeSduiDetailPane({ id, title: row.title, company: row.company, location: row.loc, descriptionParagraphs: [row.jd] }));
    };
    renderShortDetail("4466000001");
    const c1 = makeSduiCard({ id: "4466000001", title: "Edge AI Lead", company: "Maltbie Global, LLC", location: "Litchfield Park, AZ (Hybrid)", onClick: () => renderShortDetail("4466000001") });
    const c2 = makeSduiCard({ id: "4466000002", title: "Cloud AI Engineer", company: "Scribd, Inc.", location: "Phoenix, AZ (Remote)", onClick: () => renderShortDetail("4466000002") });
    const col = el(
      "div",
      { "data-testid": "lazy-column", componentkey: "SearchResultsMainContent" },
      el("p", {}, "2 results"),
      c1,
      c2,
      el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible", disabled: "true" }, "Next"),
    );
    const shortUrl = "https://www.linkedin.com/jobs/search-results/?keywords=AI";
    const shortDoc = makeDoc([col, shortDetail], { url: shortUrl });
    const shortReport = await crawlLinkedIn(
      shortDoc,
      shortUrl,
      {
        scrape: (d, u) => {
          const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
          return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet })), unread: 0, boardTotal: r.boardTotal };
        },
        sleep: async () => {},
      },
      { delayMs: 0, detailWaitMs: 200, profile: PROFILE },
    );
    expect(activeId).toBe("4466000002");
    expect(shortReport.listed).toBe(2);
    expect(shortReport.complete).toBe(true);
    expect(shortReport.notes).toEqual([]);
    const j1 = shortReport.jobs.find(j => j.url === canonicalLinkedInJobUrl("4466000001"))!;
    const j2 = shortReport.jobs.find(j => j.url === canonicalLinkedInJobUrl("4466000002"))!;
    expect(j1.company).toBe("Maltbie Global, LLC");
    expect(j1.location).toBe("Litchfield Park, AZ (Hybrid)");
    expect(j1.snippet).toContain("Short concise role spec");
    expect(j2.company).toBe("Scribd, Inc.");
    expect(j2.location).toBe("Phoenix, AZ (Remote)");
    expect(j2.snippet).toContain("Concise second role description");
  });

  test("regression: singular alumni/benefit/doubled posted noise filtered, and single-page / onlyUrls full-JD capture works for Save & Track", async () => {
    const card = makeSduiCard({
      id: "4455110099",
      title: "Inference Systems Engineer",
      company: "Crogl, Inc.",
      location: "United States (Remote)",
      alumni: "1 school alumni works here",
      posted: "Posted 1 week ago1 week ago",
    });
    const inner = card.querySelector("div")!;
    inner.appendChild(el("p", {}, "401(k) benefit"));
    inner.appendChild(el("p", {}, "Medical, Vision, Dental, 401(k)"));
    const col = el(
      "div",
      { "data-testid": "lazy-column", componentkey: "SearchResultsMainContent" },
      el("p", {}, "50 results"),
      card,
    );
    const noiseDoc = makeDoc([col], { url: "https://www.linkedin.com/jobs/search-results/?keywords=Inference" });
    const scraped = scrapeLinkedInPage(noiseDoc, "https://www.linkedin.com/jobs/search-results/?keywords=Inference", PROFILE);
    expect(scraped.jobs).toHaveLength(1);
    expect(scraped.jobs[0]!.snippet).toBe("Crogl, Inc. · United States (Remote)");

    // Single-page (maxPages: 1) and filtered (onlyUrls) full-JD capture skips page-2 pagination and unrequested cards.
    let nextClicks = 0;
    const clicked: string[] = [];
    const detailHost = el("div", {});
    const makeBtn = (id: string, title: string, company: string, jd: string) =>
      makeSduiCard({
        id,
        title,
        company,
        location: "Remote",
        onClick: () => {
          clicked.push(id);
          detailHost.replaceChildren(makeSduiDetailPane({ id, title, company, location: "Remote", descriptionParagraphs: [jd] }));
        },
      });
    const listCol = el(
      "div",
      { "data-testid": "lazy-column", componentkey: "SearchResultsMainContent" },
      el("p", {}, "50 results"),
      makeBtn("4400001111", "Selected Role", "Alpha Inc", "Alpha role full JD ".repeat(25)),
      makeBtn("4400002222", "Picked Role", "Beta, LLC", "Beta full JD with distributed Rust details ".repeat(25)),
      makeBtn("4400003333", "Skipped Role", "Gamma Corp", "Gamma JD should never be clicked ".repeat(25)),
      (() => {
        const b = el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible" }, "Next");
        b.onclickHandler = () => { nextClicks++; };
        return b;
      })(),
    );
    detailHost.replaceChildren(
      makeSduiDetailPane({ id: "4400001111", title: "Selected Role", company: "Alpha Inc", location: "Remote", descriptionParagraphs: ["Alpha role full JD ".repeat(25)] }),
    );
    const url = "https://www.linkedin.com/jobs/search-results/?keywords=Rust";
    const singleDoc = makeDoc([listCol, detailHost], { url });
    const deps: PageDeps = {
      scrape: (d, u) => {
        const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
        return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet })), unread: 0, boardTotal: r.boardTotal };
      },
      sleep: async () => {},
    };
    const sub = await crawlLinkedIn(singleDoc, url, deps, {
      maxPages: 1,
      onlyUrls: new Set([canonicalLinkedInJobUrl("4400002222")]),
      delayMs: 0,
      detailWaitMs: 200,
    });
    expect(nextClicks).toBe(0);
    expect(clicked).toEqual(["4400002222"]);
    expect(sub.complete).toBe(true);
    expect(sub.notes).toEqual([]);
    expect(sub.jobs).toHaveLength(1);
    expect(sub.jobs[0]!.url).toBe(canonicalLinkedInJobUrl("4400002222"));
    expect(sub.jobs[0]!.snippet).toContain("Beta full JD with distributed Rust details");

    // runCrawlToVani with maxPages: 1 + onlyUrls sends only the filtered full-JD posting cleanly.
    const sentPayloads: Array<{ saveSearch: boolean; jobs: Array<{ url: string; snippet: string }> }> = [];
    const ac = new AbortController();
    const runRes = await runCrawlToVani(
      {
        doc: singleDoc,
        pageUrl: url,
        pageTitle: "Search | LinkedIn",
        profile: PROFILE,
        send: async msg => {
          const m = msg as { saveSearch: boolean; jobs: Array<{ url: string; snippet: string }> };
          sentPayloads.push(m);
          return { queued: m.jobs.length, duplicates: 0, rejected: 0 };
        },
        http: { fetch: async () => new Response(""), sleep: async () => {} },
      },
      false,
      ac.signal,
      () => {},
      { maxPages: 1, onlyUrls: [canonicalLinkedInJobUrl("4400002222")] },
    );
    expect(runRes.text).toContain("Read 1 job with full descriptions.");
    expect(sentPayloads).toHaveLength(1);
    expect(sentPayloads[0]!.jobs).toHaveLength(1);
    expect(sentPayloads[0]!.jobs[0]!.snippet).toContain("Beta full JD with distributed Rust details");
  });

  test("findAboutTheJobRoot uses [id^='JobDetails_AboutTheJob_'] without scanning unrelated [id] elements", () => {
    const detail = makeSduiDetailPane({
      id: "4477889900",
      title: "Distributed Systems Engineer",
      company: "Acme Labs",
      location: "Remote",
      descriptionParagraphs: ["Build low-latency storage and consensus protocols."],
    });
    const doc = makeDoc([el("div", { id: "unrelated-1" }, "noise"), detail], {
      url: "https://www.linkedin.com/jobs/view/4477889900/",
    });
    const selectors: string[] = [];
    const origQsa = doc.querySelectorAll.bind(doc);
    (doc as unknown as { querySelectorAll: (s: string) => unknown }).querySelectorAll = (sel: string) => {
      selectors.push(sel);
      return origQsa(sel);
    };

    const marker = linkedInPostingMarker(doc);
    expect(marker).toContain("JobDetails_AboutTheJob_4477889900");
    expect(selectors).toContain('[id^="JobDetails_AboutTheJob_"]');
    expect(selectors).not.toContain("[id]");
  });

  test("crawlLinkedIn enforces maxRequests and deadlineMs, halting cleanly with collected jobs and stop notes", async () => {
    const detailHost = el("div", {});
    const clicked: string[] = [];
    const makeBtn = (id: string, title: string) =>
      makeSduiCard({
        id,
        title,
        company: "Acme Corp",
        location: "Remote",
        onClick: () => {
          clicked.push(id);
          detailHost.replaceChildren(
            makeSduiDetailPane({ id, title, company: "Acme Corp", location: "Remote", descriptionParagraphs: [`Full description for ${title} `.repeat(15)] }),
          );
        },
      });
    const col = el(
      "div",
      { "data-testid": "lazy-column", componentkey: "SearchResultsMainContent" },
      el("p", {}, "3 results"),
      makeBtn("4499000001", "Role One"),
      makeBtn("4499000002", "Role Two"),
      makeBtn("4499000003", "Role Three"),
      el("button", { type: "button", "data-testid": "pagination-controls-next-button-visible", disabled: "true" }, "Next"),
    );
    const url = "https://www.linkedin.com/jobs/search-results/?keywords=Systems";
    const doc = makeDoc([col, detailHost], { url });
    const makeDeps = (sleepMs = 0): PageDeps => ({
      scrape: (d, u) => {
        const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
        return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet })), unread: 0, boardTotal: r.boardTotal };
      },
      sleep: async () => { if (sleepMs > 0) await new Promise(res => setTimeout(res, sleepMs)); },
    });

    // maxRequests cap
    const capped = await crawlLinkedIn(doc, url, makeDeps(), { maxPages: 1, maxRequests: 1, delayMs: 0, detailWaitMs: 200 });
    expect(clicked).toHaveLength(1);
    expect(capped.jobs).toHaveLength(3);
    expect(capped.complete).toBe(false);
    expect(capped.notes.join(" ")).toContain("stopped at the limit of 1 requests");

    // deadlineMs cap
    clicked.length = 0;
    detailHost.replaceChildren();
    const timedOut = await crawlLinkedIn(doc, url, makeDeps(20), { maxPages: 1, deadlineMs: 15, delayMs: 5, detailWaitMs: 200 });
    expect(clicked.length).toBeLessThan(3);
    expect(timedOut.jobs).toHaveLength(3);
    expect(timedOut.complete).toBe(false);
    expect(timedOut.notes.join(" ")).toContain("time limit");
  });

  test("crawlLinkedIn never clicks script-scheme fallback pagination anchors", async () => {
    for (const href of ["javascript:void(0)", "vbscript:x", "data:text/html,<script>alert(1)</script>"]) {
      let clicks = 0;
      const card = makeSduiCard({
        id: "4488000001",
        title: "Staff Rust Engineer",
        company: "Acme Corp",
        location: "Remote",
      });
      const badNext = el("a", { href }, "Next");
      badNext.onclickHandler = () => { clicks++; };
      const leftCol = el(
        "div",
        { "data-testid": "lazy-column", componentkey: "SearchResultsMainContent" },
        el("p", {}, "2 results"),
        card,
        badNext,
      );
      const pageUrl = "https://www.linkedin.com/jobs/search-results/?keywords=Rust";
      const doc = makeDoc([leftCol], { url: pageUrl });
      const deps: PageDeps = {
        scrape: (d, u) => {
          const r = scrapePageJobs(d, "www.linkedin.com", PROFILE, u);
          return {
            jobs: r.jobs.map(j => ({
              title: j.title,
              company: j.company,
              location: j.location,
              url: j.url,
              snippet: "Full inline description ".repeat(20),
            })),
            unread: 0,
            boardTotal: r.boardTotal,
          };
        },
        sleep: async () => {},
      };
      const report = await crawlLinkedIn(doc, pageUrl, deps, { delayMs: 0, detailWaitMs: 0, profile: PROFILE });
      expect([href, clicks]).toEqual([href, 0]);
      expect(report.complete).toBe(false);
      expect(report.notes.length).toBeGreaterThan(0);
    }
  });
});

describe("LinkedIn description hides hidden text (visibility.ts)", () => {
  test("drops statically hidden spans from the About the job box and keeps visible prose", () => {
    const detail = el(
      "div",
      { "data-sdui-screen": "com.linkedin.sdui.flagshipnav.jobs.SemanticJobDetails" },
      el("p", {}, el("a", { href: "https://www.linkedin.com/jobs/view/4455667790/" }, "Storage Engineer")),
      el(
        "div",
        { id: "JobDetails_AboutTheJob_4455667790" },
        el(
          "div",
          { "data-testid": "expandable-text-box" },
          el("p", { style: "backface-visibility: hidden" }, "Design replicated storage engines in Go and Rust."),
          el("span", { style: "display: none" }, "LI_TRAP_DISPLAY"),
          el("span", { style: "opacity: 0" }, "LI_TRAP_OPACITY"),
          el("span", { class: "sr-only" }, "LI_TRAP_SR"),
          el("span", { hidden: "" }, "LI_TRAP_HIDDEN"),
        ),
      ),
    );
    const doc = makeDoc([detail], { url: "https://www.linkedin.com/jobs/view/4455667790/" });
    const d = readLinkedInDetail(doc, "https://www.linkedin.com/jobs/view/4455667790/");
    expect(d).not.toBeNull();
    expect(d?.description ?? "").toContain("Design replicated storage engines in Go and Rust.");
    expect(d?.description ?? "").not.toContain("LI_TRAP_");
  });
});
