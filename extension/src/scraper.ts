// Live job listing scraper for any web page (LinkedIn, Indeed, Google Jobs,
// Greenhouse/Lever/Ashby boards, company careers pages, and generic job listings).
// Extracts listings and immediately computes real-time relevance scores for each.

import { clean } from "./guards";
import { cardRest, readCard, withoutGluedLabel } from "./card";
import {
  type RelevanceResult,
  type UserTargetProfile,
  evaluateRelevance,
  extractSalaryRange,
  extractWorkplaceType,
} from "./relevance";
import { ID_PARAMS, isWorkdaySharedHost, postingKey } from "./applied";
import { excerpt, isPagerText, isWorkableShortcodePath, sameListing } from "./crawler";
import { normalizeCapturedLocation } from "./detail";
import { type JobReadContext, htmlToText, navigationHref, postingIsCurrent, routeChanged } from "./jobinfo";
import { scorePillText } from "./joblist";
import { unreadSite, unreadSiteText } from "./jobsites";
import { canonicalLinkedInJobUrl, cleanCompanyLogoAlt, isLinkedInHost, linkedInJobId, scrapeLinkedInPage } from "./linkedin";

const WORKDAY_JOBS_HOST = /(^|\.)myworkdayjobs\.com$/;
/** A Workday host: tenant-labelled, or the shared wd{N}.myworkdaysite.com. */
const isWorkdayHost = (host: string): boolean => WORKDAY_JOBS_HOST.test(host) || isWorkdaySharedHost(host);

function hostOf(url: string): string {
  try {
    return new URL(url).hostname.toLowerCase();
  } catch {
    return "";
  }
}

/** What is kept of a posting's text on the listing; its rating reads the whole of it. */
const SNIPPET_CHARS = 300;
/** Description text read from one posting, so a huge page cannot stall a scrape. */
const MAX_RATED_CHARS = 200_000;

export interface ScrapedJob {
  id: string;
  title: string;
  company: string;
  location: string;
  url: string;
  salary?: string;
  posted?: string;
  snippet: string;
  /**
   * The role text sent to Vani in place of `snippet`, cut to the ingest bound. Set only where the page
   * holds the whole posting (JSON-LD, a Greenhouse posting page); a list card has none. Not exported.
   */
  description?: string;
  relevance: RelevanceResult;
}

export interface ScrapeResult {
  host: string;
  /** The listing page's URL without its fragment or tracking parameters; "" when it is not http(s). */
  pageUrl: string;
  pageTitle: string;
  totalFound: number;
  jobs: ScrapedJob[];
  /**
   * Distinct job links on the page past MAX_PAGE_JOB_LINKS that the generic scraper did not read: the
   * page holds more jobs than `jobs`. 0 when every link was read (or the page was read another way).
   */
  unread: number;
  /**
   * The board's own count of its jobs, when the page's state gives one (a paged Greenhouse board shows
   * 50 of them a page). Larger than `jobs` means the rest are on other pages: Crawl all pages reads them.
   */
  boardTotal?: number;
  /**
   * Links the link-by-link reader judged navigation and left out (Saved Jobs, programme pages): only
   * when most of the page's job links name a posting and these do not (postingLinks). Absent when none.
   */
  skipped?: number;
  /** Set when the page is on a job site whose pages Vani does not read (jobsites.ts): why nothing was read. */
  refused?: string;
}

/** A board count past this is not believed. */
const MAX_BOARD_TOTAL = 1_000_000;

/**
 * A TalentBrew (Radancy) search's own count of its results: section#search-results carries
 * data-total-job-results (jobs.citi.com: 3116 over 208 pages of 15), data-total-results standing in.
 */
function talentBrewTotal(doc: Document): number | undefined {
  const s = doc.querySelector("section[id='search-results']");
  if (!s) return undefined;
  for (const attr of ["data-total-job-results", "data-total-results"]) {
    const raw = (s.getAttribute(attr) ?? "").trim();
    if (/^\d{1,7}$/.test(raw)) return boardCount(Number(raw));
  }
  return undefined;
}

/** Words for navigation links left out of a scrape, or "" when none were. */
export function skippedText(skipped: number | undefined): string {
  if (skipped === undefined || !Number.isInteger(skipped) || skipped <= 0) return "";
  return `${skipped} link${skipped === 1 ? "" : "s"} that name${skipped === 1 ? "s" : ""} no posting left out as site navigation`;
}

/** Words for a board that lists more jobs than this page shows, or "" when it does not say so. */
export function boardTotalText(boardTotal: number | undefined, shown: number): string {
  if (boardTotal === undefined || !Number.isInteger(boardTotal) || boardTotal <= shown) return "";
  return `This board lists ${boardTotal} jobs and this page shows ${shown}; Crawl all pages reads the rest`;
}

/**
 * The most distinct job links the generic scraper reads on one page. Page content is untrusted, so the
 * work is bounded; the bound is the crawl's own job limit, and links past it are counted (`unread`),
 * never dropped in silence. One-page boards are large: Anthropic's careers page lists 669.
 */
export const MAX_PAGE_JOB_LINKS = 2000;

/** Words for links the scraper did not read, or "" when there are none. */
export function unreadText(unread: number): string {
  if (!Number.isFinite(unread) || unread <= 0) return "";
  const n = Math.trunc(unread);
  return `${n} more job link${n === 1 ? "" : "s"} on this page not read (at most ${MAX_PAGE_JOB_LINKS} are read)`;
}

/**
 * A scraped link as an absolute http(s) URL, or "" for anything else: a javascript:, data:, file: or
 * other-scheme link (page content is untrusted, and the popup turns this into an anchor and window.open),
 * or one that does not parse. The URL parser already drops leading whitespace and folds the scheme's case,
 * so the check is on the parsed protocol, never on the raw text.
 */
function resolveUrl(href: string | null | undefined, base?: string): string {
  if (!href) return "";
  const baseHref = base ?? (globalThis.location ? globalThis.location.href : "https://example.com");
  try {
    const u = new URL(href, baseHref);
    return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
  } catch {
    return "";
  }
}

/** Generate a stable ID for a scraped listing. */
function jobId(title: string, company: string, url: string): string {
  const raw = `${title}|${company}|${url}`;
  let hash = 0;
  for (let i = 0; i < raw.length; i++) {
    hash = (hash << 5) - hash + raw.charCodeAt(i);
    hash |= 0;
  }
  return `job-${Math.abs(hash).toString(36)}`;
}

const NON_JOB_EXACT_TEXT = /^(privacy(\s+policy)?|terms(\s+of\s+(service|use))?|cookie(s|\s+policy)?|our\s+culture|life\s+at\s+[\w\s]+|benefits|about(\s+us)?|contact(\s+us)?|log\s*in|sign\s*in|blog|press|news|events|all\s+jobs|search\s+jobs|back\s+to\s+jobs?|menu|close)$/i;
const NON_JOB_HREF = /\/(privacy(-policy)?|terms(-of-(service|use))?|cookies?|about(-us)?|contact(-us)?|login|signin|blog|news|events|premium|talent\/job-posting-redirect|jobs-tracker|jobs\/preferences|explore-career-insights)\/?$/i;

/** Check if an anchor element looks like a job posting link. */
function isJobLink(a: HTMLAnchorElement): boolean {
  const href = a.getAttribute("href")?.toLowerCase() ?? "";
  const text = clean(a.textContent).toLowerCase();
  if (!href || href.startsWith("#") || href.startsWith("javascript:")) return false;
  if (NON_JOB_EXACT_TEXT.test(text)) return false;
  // Test only the path (never query parameters such as ?utype=job or ?job_title=).
  const pathOnly = href.split(/[?#]/, 1)[0] ?? "";
  if (/\/(?:premium|talent\/job-posting-redirect|jobs-tracker|jobs\/preferences|explore-career-insights)(?:\/|$)/i.test(pathOnly)) return false;
  if (NON_JOB_HREF.test(pathOnly) && !/\/(jobs?|careers?|positions?|openings?)\//i.test(pathOnly)) return false;

  const pathname = (() => {
    if (pathOnly.startsWith("/") && !pathOnly.startsWith("//")) return pathOnly;
    try { return new URL(pathOnly, "https://example.com").pathname; } catch { return pathOnly; }
  })();
  const pathMatches = /\b(jobs?|careers?|positions?|openings?|apply|postings?|opportunities)\b/.test(pathOnly) || isWorkableShortcodePath(pathname);
  const textMatches = /\b(engineer|developer|designer|manager|specialist|lead|analyst|architect|consultant|director|scientist|fellow|intern|counsel|officer|associate|coordinator|head|vp)\b/.test(text);

  return pathMatches && (textMatches || text.length > 5);
}

const MAX_STATE_CHARS = 1_000_000;

/**
 * Extract a JSON object assigned after `marker` (e.g. `window.__appData = {...}` or
 * `window.__remixContext = {...}`) in one bounded linear pass, ignoring braces inside strings.
 */
function extractAssignedJson(raw: string, marker: string): Record<string, unknown> | null {
  if (raw.length > MAX_STATE_CHARS) return null;
  const idx = raw.indexOf(marker);
  if (idx < 0) return null;
  const eq = raw.indexOf("=", idx + marker.length);
  if (eq < 0) return null;
  const start = raw.indexOf("{", eq + 1);
  if (start < 0) return null;

  let depth = 0;
  let inString = false;
  let escaped = false;
  for (let i = start; i < raw.length; i++) {
    const ch = raw[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (inString) {
      if (ch === "\\") escaped = true;
      else if (ch === '"') inString = false;
      continue;
    }
    if (ch === '"') {
      inString = true;
    } else if (ch === "{") {
      depth++;
    } else if (ch === "}") {
      depth--;
      if (depth === 0) {
        try {
          const parsed = JSON.parse(raw.slice(start, i + 1));
          return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
            ? (parsed as Record<string, unknown>)
            : null;
        } catch {
          return null;
        }
      }
    }
  }
  return null;
}

/** Read Ashby's embedded `window.__appData` object from document scripts when present. */
function readAshbyAppData(doc: Document): Record<string, unknown> | null {
  const scripts = Array.from(doc.querySelectorAll("script"));
  for (const s of scripts) {
    const raw = s.textContent ?? "";
    if (!raw.includes("__appData")) continue;
    const data = extractAssignedJson(raw, "__appData");
    if (data) return data;
  }
  return null;
}

const GENERIC_BOARD_HEADING =
  /^(?:open\s+(?:roles|positions)|current\s+(?:job\s+|career\s+)?(?:openings|opportunities|roles|positions)|(?:job|career)\s+(?:openings|opportunities)|company\s+(?:openings|opportunities|positions|roles|jobs|careers)|openings|opportunities|jobs|job\s+board|career\s+board|careers?(?:\s+home|\s+page|\s+portal|\s+site)?|back\s+to\s+(?:careers|jobs)|available\s+(?:positions|roles|jobs|openings|opportunities)|(?:all|browse|view)\s+(?:open\s+)?(?:jobs|positions|roles|openings|opportunities)|search\s+(?:for\s+)?(?:jobs|careers|positions|roles)|explore\s+(?:jobs|careers|opportunities|roles)|find\s+a\s+job|work\s+with\s+us|(?:come\s+)?join\s+(?:our\s+team|us)|we(?:'re|\s+are)\s+hiring)(?:\s*\(\d+\))?\s*[!.]*$/i;

const GENERIC_COUNT_HEADING =
  /^(?:(?:we\s+have|there\s+are|showing|found|view(?:\s+all)?|browse(?:\s+all)?)\s+)?\d+\+?\s+(?:open\s+|available\s+|current\s+)?(?:positions?|roles?|jobs?|openings?|opportunities)(?:\s+(?:open|available|found))?\s*[!.]*$/i;

const GENERIC_ATS_LABEL =
  /^(?:greenhouse|lever|ashby|workday|smartrecruiters|icims)(?:\s+(?:hq|software|careers?|jobs?|job\s+board|careers?\s+portal|portal))?\s*[!.]*$/i;

const GENERIC_JOB_SITE_LABEL =
  /^(?:linkedin|indeed|glassdoor|naukri|ziprecruiter|wellfound|angellist|dice|monster|simplyhired)(?:\s+(?:jobs?|careers?|talent|inc))?\s*[!.]*$/i;

const GENERIC_COMPANY_WORD =
  /^(?:open|all|current|search(?:\s+for)?|back(?:\s+to)?|return(?:\s+to)?|explore|find|browse|view(?:\s+all)?|available|our|company|home|portal|hiring)\s*[!.]*$/i;

function isGenericBoardHeading(s: string): boolean {
  const t = clean(s);
  return !t || GENERIC_BOARD_HEADING.test(t) || GENERIC_COUNT_HEADING.test(t);
}

function isGenericCompanyCandidate(s: string): boolean {
  const t = clean(s);
  if (isGenericBoardHeading(t) || GENERIC_ATS_LABEL.test(t) || GENERIC_JOB_SITE_LABEL.test(t) || GENERIC_COMPANY_WORD.test(t)) return true;
  const parts = t.split(/\s*\|\s*|\s+[-–—·]\s+/).map(clean).filter(Boolean);
  if (parts.length >= 2 && parts.every(p => isGenericBoardHeading(p) || GENERIC_ATS_LABEL.test(p) || GENERIC_JOB_SITE_LABEL.test(p) || GENERIC_COMPANY_WORD.test(p))) {
    return true;
  }
  const atBoard = /^(?:jobs|careers|openings|opportunities)\s+(?:at|with)\s+(.+)$/i.exec(t);
  if (atBoard && atBoard[1] && isGenericCompanyCandidate(atBoard[1])) return true;
  const prefixBoard = /^(.+?)\s+(?:jobs|careers|openings|job\s+board|careers?\s+portal)$/i.exec(t);
  if (prefixBoard && prefixBoard[1] && isGenericCompanyCandidate(prefixBoard[1])) return true;
  return false;
}

/** Extract `<Company>` from separator-based titles like `"<Company> | Careers"` or `"Jobs - <Company>"`. */
function companyFromSeparatedTitle(title: string): string {
  const parts = clean(title).split(/\s*\|\s*|\s+[-–—·]\s+/).map(clean).filter(Boolean);
  if (parts.length < 2) return "";
  const generic = parts.filter(p => isGenericCompanyCandidate(p));
  const named = parts.filter(p => !isGenericCompanyCandidate(p));
  if (generic.length === 0 || named.length !== 1) return "";
  const candidate = named[0]!;
  if (candidate.length < 2 || !/[\p{L}\p{N}]/u.test(candidate)) return "";
  const stripped = candidate.replace(/\s+(?:jobs|careers|openings|open\s+(?:roles|positions)|job\s+board|careers?\s+portal)$/i, "").trim();
  if (stripped && stripped.length >= 2 && !isGenericCompanyCandidate(stripped)) return stripped;
  return isGenericCompanyCandidate(candidate) ? "" : candidate;
}

/** Extract a tenant slug from a shared-board path such as `/<tenant>/public/careers`. */
function tenantFromBoardUrl(base?: string): string {
  if (!base) return "";
  try {
    const u = new URL(base);
    const m = /^\/([a-z0-9][a-z0-9_-]{1,62})\/public\/careers(?:\/|$)/i.exec(u.pathname);
    if (m && m[1]) {
      return m[1]
        .split(/[-_]+/)
        .filter(Boolean)
        .map(w => w.charAt(0).toUpperCase() + w.slice(1))
        .join(" ");
    }
  } catch {
    // ignore invalid URL
  }
  return "";
}

/** Intelligently extract company name from document or ATS metadata. */
function extractCompanyName(doc: Document, fallbackTitle?: string, base?: string): string {
  // 1. Open Graph site_name (skip generic board headings and ATS platform labels)
  const ogSite = doc.querySelector("meta[property='og:site_name']")?.getAttribute("content");
  if (ogSite) {
    const cleanedSite = clean(ogSite);
    if (cleanedSite && !isGenericCompanyCandidate(cleanedSite)) return cleanedSite;
  }

  // 2. Ashby window.__appData organization.name
  const appData = readAshbyAppData(doc);
  const org = appData?.organization as Record<string, unknown> | undefined;
  if (typeof org?.name === "string") {
    const orgName = clean(org.name);
    if (orgName && !isGenericCompanyCandidate(orgName)) return orgName;
  }

  // 3. Logo image alt text (e.g. "Anthropic Logo" -> "Anthropic", "Company logo for, Deloitte." -> "Deloitte")
  const logoAlt = doc
    .querySelector(".image-container img[alt], .logo img[alt], a[class*='Logo'] img[alt], a[class*='logo'] img[alt], img[class*='Logo'][alt], img[class*='logo'][alt], img[alt*='logo' i]")
    ?.getAttribute("alt");
  if (logoAlt) {
    const cleaned = cleanCompanyLogoAlt(logoAlt);
    if (cleaned && !isGenericCompanyCandidate(cleaned)) {
      return cleaned;
    }
  }

  // 4. Document title pattern: "Jobs at Anthropic", "Job Application for X at Anthropic", "X @ Perplexity"
  const docTitle = doc.title ?? "";
  const atMatch = docTitle.match(/(?:@|\bat)\s+([A-Z][A-Za-z0-9\s&.,'-]+)$/);
  if (atMatch && atMatch[1]) {
    const candidate = clean(atMatch[1]);
    if (candidate && !isGenericCompanyCandidate(candidate)) {
      return candidate;
    }
  }
  const jobsAtMatch = docTitle.match(/^jobs\s+at\s+([^|-]+)/i) ?? docTitle.match(/^careers\s+at\s+([^|-]+)/i);
  if (jobsAtMatch && jobsAtMatch[1]) {
    const candidate = clean(jobsAtMatch[1]);
    if (candidate && !isGenericCompanyCandidate(candidate)) return candidate;
  }

  // 5. Open Graph title (only if not matching the job h1 title or generic labels)
  const h1Text = clean(doc.querySelector("h1")?.textContent);
  const ogTitle = doc.querySelector("meta[property='og:title']")?.getAttribute("content");
  if (ogTitle && ogTitle.trim()) {
    const rawOg = clean(ogTitle);
    const sepOg = companyFromSeparatedTitle(rawOg);
    const cleanedOg = sepOg || rawOg.replace(/\s+(jobs|careers|openings|open\s+positions)$/i, "").trim();
    if (
      cleanedOg &&
      !isGenericCompanyCandidate(cleanedOg) &&
      !/^job\s+application/i.test(cleanedOg) &&
      cleanedOg.toLowerCase() !== h1Text.toLowerCase()
    ) {
      return cleanedOg;
    }
  }

  // 6. Check h1 or .company-name, avoiding generic page headers ("Open Positions (131)", "We have 68 open positions", "Join our team!")
  const h1 = doc.querySelector("h1, .company-name")?.textContent;
  if (h1) {
    const cleanedH1 = clean(h1);
    if (!isGenericCompanyCandidate(cleanedH1)) {
      return cleanedH1;
    }
  }

  // 7. "<Company> | Careers", "<Company> - Jobs", "Careers | <Company>", "Jobs - <Company>", or "<Company> Jobs" in document.title
  if (!isGenericCompanyCandidate(docTitle)) {
    const sepTitle = companyFromSeparatedTitle(docTitle);
    if (sepTitle) return sepTitle;

    const suffixMatch = docTitle.match(/^([A-Z][A-Za-z0-9\s&.,'-]+?)\s+(?:jobs|careers|openings|job\s+board|careers?\s+portal)$/i);
    if (suffixMatch && suffixMatch[1]) {
      const candidate = clean(suffixMatch[1]);
      if (candidate && !isGenericCompanyCandidate(candidate)) {
        return candidate;
      }
    }
  }

  const tenant = tenantFromBoardUrl(base);
  if (tenant) return tenant;

  const fb = clean(fallbackTitle ?? "");
  return isGenericCompanyCandidate(fb) ? "" : fb;
}

/** The role text of a posting the page holds whole, cut to the ingest bound; nothing when there is none. */
function roleExcerpt(full: string): { description?: string } {
  const text = full.trim();
  return text ? { description: excerpt(text).text } : {};
}

/** A JSON-LD description as text, bounded before it is parsed. A document that cannot parse markup keeps the text as written, so the posting is still listed. */
function descriptionText(raw: string, doc: Document): string {
  const bounded = raw.slice(0, MAX_RATED_CHARS * 4);
  try {
    return htmlToText(bounded, doc).slice(0, MAX_RATED_CHARS);
  } catch {
    return clean(bounded).slice(0, MAX_RATED_CHARS);
  }
}

function isJobPostingType(type: unknown): boolean {
  return type === "JobPosting" || (Array.isArray(type) && type.includes("JobPosting"));
}

/** Postings collected across a page's JSON-LD blocks: at most MAX_PAGE_JOB_LINKS, the rest counted. */
interface LdBudget { left: number; over: number }

function collectJsonLdPostings(node: unknown, out: Record<string, unknown>[], budget: LdBudget, depth = 0): void {
  if (depth > 6 || typeof node !== "object" || node === null) return;
  if (Array.isArray(node)) {
    for (const n of node) collectJsonLdPostings(n, out, budget, depth + 1);
    return;
  }
  const o = node as Record<string, unknown>;
  if (isJobPostingType(o["@type"])) {
    if (budget.left > 0) { budget.left--; out.push(o); } else budget.over++;
  }
  if (o["@type"] === "ItemList" && Array.isArray(o.itemListElement)) {
    for (const it of o.itemListElement) {
      if (it && typeof it === "object") {
        const item = (it as Record<string, unknown>).item ?? it;
        collectJsonLdPostings(item, out, budget, depth + 1);
      }
    }
  }
  if (o["@graph"]) collectJsonLdPostings(o["@graph"], out, budget, depth + 1);
}

function formatSinglePlace(loc: unknown): string {
  if (typeof loc === "string") return clean(loc);
  if (typeof loc !== "object" || loc === null) return "";
  const obj = loc as Record<string, unknown>;
  if (typeof obj.name === "string" && clean(obj.name)) return clean(obj.name);
  const addr = obj.address;
  if (typeof addr === "string") return clean(addr);
  if (typeof addr === "object" && addr !== null) {
    const a = addr as Record<string, unknown>;
    const parts: string[] = [];
    for (const k of ["addressLocality", "addressRegion", "addressCountry"]) {
      const v = typeof a[k] === "string" ? clean(a[k] as string) : "";
      if (v && !parts.includes(v)) parts.push(v);
    }
    return parts.join(", ");
  }
  return "";
}

function formatJsonLdLocation(jobLocation: unknown, jobLocationType?: unknown): string {
  const rawList = Array.isArray(jobLocation) ? jobLocation : [jobLocation];
  const places: string[] = [];
  for (const item of rawList) {
    const formatted = formatSinglePlace(item);
    if (formatted && !places.includes(formatted)) places.push(formatted);
  }
  if (places.length > 0) return places.join("; ");
  if (typeof jobLocationType === "string" && jobLocationType.trim().toUpperCase() === "TELECOMMUTE") {
    return "Remote";
  }
  return "";
}

function formatJsonLdSalary(baseSalary: unknown): string | undefined {
  if (typeof baseSalary === "string") return clean(baseSalary) || undefined;
  if (typeof baseSalary === "number" && Number.isFinite(baseSalary)) return String(baseSalary);
  if (typeof baseSalary !== "object" || baseSalary === null) return undefined;

  const b = baseSalary as Record<string, unknown>;
  const currency = typeof b.currency === "string" ? clean(b.currency).toUpperCase() : "";
  const sym = currency === "" || currency === "USD" ? "$" : `${currency} `;
  const val = typeof b.value === "object" && b.value !== null && !Array.isArray(b.value)
    ? (b.value as Record<string, unknown>)
    : b;

  const min = typeof val.minValue === "number" ? val.minValue : (typeof val.minValue === "string" && val.minValue.trim() ? Number(val.minValue) : NaN);
  const max = typeof val.maxValue === "number" ? val.maxValue : (typeof val.maxValue === "string" && val.maxValue.trim() ? Number(val.maxValue) : NaN);
  if (Number.isFinite(min) && Number.isFinite(max)) {
    return `${sym}${min.toLocaleString("en-US")} – ${sym}${max.toLocaleString("en-US")}`;
  }
  if (Number.isFinite(min)) return `${sym}${min.toLocaleString("en-US")}`;
  if (Number.isFinite(max)) return `${sym}${max.toLocaleString("en-US")}`;

  if (typeof val.value === "number" && Number.isFinite(val.value)) {
    return `${sym}${val.value.toLocaleString("en-US")}`;
  }
  if (typeof val.value === "string" && clean(val.value)) {
    const s = clean(val.value);
    return s.startsWith("$") || (currency && s.toUpperCase().startsWith(currency)) ? s : `${sym}${s}`;
  }
  return undefined;
}

/**
 * Scrape structured JSON-LD JobPosting data from scripts if available. On a single-page board
 * <head> keeps describing the URL the document loaded at, so a posting with no url of its own is
 * listed (under the current URL) only when it belongs to the current route (jobinfo.ts).
 */
/**
 * JobPostings in the page's JSON-LD: at most MAX_PAGE_JOB_LINKS across all blocks, in page order;
 * postings past that are counted in `unread`, never dropped in silence.
 */
function scrapeJsonLd(doc: Document, profile: Partial<UserTargetProfile> | undefined, ctx: JobReadContext): { jobs: ScrapedJob[]; unread: number } {
  const jobs: ScrapedJob[] = [];
  const scripts = Array.from(doc.querySelectorAll('script[type="application/ld+json"]'));
  const budget: LdBudget = { left: MAX_PAGE_JOB_LINKS, over: 0 };

  for (const s of scripts) {
    try {
      const parsed = JSON.parse(s.textContent ?? "");
      const items: Record<string, unknown>[] = [];
      collectJsonLdPostings(parsed, items, budget);

      for (const it of items) {
        if (!it || !isJobPostingType(it["@type"])) continue;
        const title = clean(String(it.title ?? ""));
        const org = it.hiringOrganization;
        const company = clean(typeof org === "object" && org !== null ? String((org as Record<string, unknown>).name ?? "") : String(org ?? ""));
        const location = formatJsonLdLocation(it.jobLocation, it.jobLocationType);
        const own = typeof it.url === "string" && it.url.trim() !== "";
        if (!own && !postingIsCurrent(it, doc, ctx)) continue;
        const url = resolveUrl(own ? String(it.url) : ctx.href, ctx.href || undefined);
        const full = descriptionText(String(it.description ?? ""), doc);
        const snippet = clean(full).slice(0, SNIPPET_CHARS);
        const salary = formatJsonLdSalary(it.baseSalary);
        const posted = typeof it.datePosted === "string" ? clean(it.datePosted) || undefined : undefined;

        if (title) {
          const relevance = evaluateRelevance({ title, company, description: full, location }, profile);
          jobs.push({
            id: jobId(title, company, url),
            title,
            company,
            location,
            url,
            salary,
            posted,
            snippet,
            ...roleExcerpt(full),
            relevance,
          });
        }
      }
    } catch {}
  }
  return { jobs, unread: budget.over };
}

/** Scrape listings from Indeed search results. */
function scrapeIndeed(doc: Document, base: string, profile?: Partial<UserTargetProfile>): ScrapedJob[] {
  const jobs: ScrapedJob[] = [];
  const cards = doc.querySelectorAll(".job_seen_beacon, td.resultContent, [data-testid='slider_item']");

  cards.forEach(card => {
    const titleEl = card.querySelector("h2.jobTitle a, a.jcs-JobTitle");
    const compEl = card.querySelector("[data-testid='company-name'], .companyName");
    const locEl = card.querySelector("[data-testid='text-location'], .companyLocation");
    const snippetEl = card.querySelector(".job-snippet, [data-testid='job-snippet']");
    const salaryEl = card.querySelector(".salary-snippet-container, [data-testid='attribute_snippet_testid']");

    const title = clean(titleEl?.textContent);
    const company = clean(compEl?.textContent);
    const location = clean(locEl?.textContent);
    const url = resolveUrl(titleEl?.getAttribute("href"), base);
    const snippet = clean(snippetEl?.textContent);
    const salary = clean(salaryEl?.textContent) || undefined;

    if (title && url) {
      const relevance = evaluateRelevance({ title, company, description: `${snippet} ${salary ?? ""}`, location }, profile);
      jobs.push({
        id: jobId(title, company, url),
        title,
        company,
        location,
        url,
        salary,
        snippet,
        relevance,
      });
    }
  });

  return jobs;
}

/** Scrape listings from Workday career boards. */
/**
 * The company a Workday board's page names; empty when it does not say. The page heading is the
 * site's ("Search for Jobs"), not the company's, and boards title themselves "CAREERS AT NVIDIA"
 * (seen live) while naming the company nowhere else.
 */
export function workdayCompany(doc: Document): string {
  const meta = (p: string) => doc.querySelector?.(`meta[property="${p}"]`)?.getAttribute("content") ?? "";
  const named = clean(doc.querySelector?.("[data-automation-id='companyName']")?.textContent ?? "");
  const rawSite = clean(meta("og:site_name"));
  const site = isGenericCompanyCandidate(rawSite) ? "" : rawSite;
  const careersAt = /^\s*careers\s+(?:at|with)\s+(.{1,100}?)\s*$/i.exec(meta("og:title"))?.[1] ?? "";
  const candidate = named || site || clean(careersAt);
  return (isGenericCompanyCandidate(candidate) ? "" : candidate).slice(0, 200);
}

/** The page's URL as the base for its relative links when it is on `host`; otherwise the host's root. */
function baseOn(href: string, host: string): string {
  try {
    if (new URL(href).hostname.toLowerCase() === host.toLowerCase()) return href;
  } catch { /* no usable page URL */ }
  return `https://${host}/`;
}

/** A link to one posting on this board: same host as the page, with a /job/ or /details/ segment before the posting. */
function isWorkdayPostingUrl(url: string, host: string): boolean {
  try {
    const u = new URL(url);
    return (u.protocol === "https:" || u.protocol === "http:") && u.hostname.toLowerCase() === host.toLowerCase() && /\/(job|details)\/[^/]/i.test(u.pathname);
  } catch {
    return false;
  }
}

/**
 * Scrape listings from Workday career boards: one card per jobTitle anchor. The posting page's
 * own markup (jobPostingPage, jobPostingDescription) is not a card, and neither is a link inside it.
 */
function scrapeWorkday(doc: Document, host: string, base: string, profile?: Partial<UserTargetProfile>): ScrapedJob[] {
  const jobs: ScrapedJob[] = [];
  const company = workdayCompany(doc);

  doc.querySelectorAll<HTMLAnchorElement>("a[data-automation-id='jobTitle']").forEach(a => {
    const url = resolveUrl(a.getAttribute("href"), base);
    if (!isWorkdayPostingUrl(url, host)) return;
    const card = a.closest("li, tr") ?? a.parentElement ?? a;
    const title = clean(a.textContent);
    const locEl = card.querySelector("[data-automation-id='locations'], [data-automation-id='compositeSubHeaderOne'], [class*='location']");
    const location = clean(locEl?.textContent);
    const timeEl = card.querySelector("[data-automation-id='postedOn']");
    const posted = clean(timeEl?.textContent) || undefined;

    if (title && title.length > 3 && !/^(apply|view|learn|details|submit)/i.test(title)) {
      const relevance = evaluateRelevance({ title, company, description: location, location }, profile);
      jobs.push({
        id: jobId(title, company, url),
        title,
        company,
        location,
        url,
        posted,
        snippet: location,
        relevance,
      });
    }
  });

  return jobs;
}

/** A board's own job count as its state gives it: a whole number, else undefined. */
function boardCount(v: unknown): number | undefined {
  return typeof v === "number" && Number.isInteger(v) && v >= 0 && v <= MAX_BOARD_TOTAL ? v : undefined;
}

/**
 * Scrape structured job listings from modern Greenhouse (job-boards.greenhouse.io) Remix state if present.
 * `boardTotal` is the board's own count (jobPosts.total): a paged board shows 50 a page.
 */
function scrapeRemixGreenhouse(doc: Document, base: string, profile?: Partial<UserTargetProfile>): { jobs: ScrapedJob[]; boardTotal?: number } {
  const jobs: ScrapedJob[] = [];
  let boardTotal: number | undefined;
  const scripts = Array.from(doc.querySelectorAll("script"));

  for (const s of scripts) {
    const raw = s.textContent ?? "";
    if (!raw.includes("__remixContext") && !raw.includes("jobPosts") && !raw.includes("jobPost")) continue;

    const parsed = extractAssignedJson(raw, "__remixContext");
    if (!parsed) continue;

    try {
      const state = parsed.state as Record<string, unknown> | undefined;
      const loaderData = state?.loaderData as Record<string, Record<string, unknown>> | undefined;
      if (!loaderData || typeof loaderData !== "object") continue;

      let company = "";
      const root = loaderData["root"] as Record<string, unknown> | undefined;
      const boardConfig = root?.boardConfiguration as Record<string, unknown> | undefined;
      if (typeof boardConfig?.name === "string") company = clean(boardConfig.name);

      for (const routeKey of Object.keys(loaderData)) {
        const routeData = loaderData[routeKey];
        if (!routeData || typeof routeData !== "object") continue;

        const board = routeData.board as Record<string, unknown> | undefined;
        if (!company && typeof board?.name === "string") company = clean(board.name);

        // Check jobPosts.data (board listings)
        const jobPostsObj = routeData.jobPosts as Record<string, unknown> | undefined;
        const postList: unknown[] = [];
        if (Array.isArray(jobPostsObj?.data)) postList.push(...jobPostsObj.data);
        const total = boardCount(jobPostsObj?.total);
        if (total !== undefined) boardTotal = Math.max(boardTotal ?? 0, total);

        // Check featuredPosts.data
        const featuredObj = routeData.featuredPosts as Record<string, unknown> | undefined;
        if (Array.isArray(featuredObj?.data)) postList.push(...featuredObj.data);

        for (const it of postList) {
          if (!it || typeof it !== "object") continue;
          const post = it as Record<string, unknown>;
          const title = clean(String(post.title ?? ""));
          const location = clean(String(post.location ?? post.job_post_location ?? ""));
          const url = resolveUrl(String(post.absolute_url ?? post.public_url ?? ""), base);
          const dept = post.department as Record<string, unknown> | undefined;
          const deptName = typeof dept?.name === "string" ? clean(dept.name) : "";
          const snippet = deptName && location ? `${deptName} • ${location}` : (deptName || location);

          if (title && url) {
            const relevance = evaluateRelevance({ title, company, description: snippet, location }, profile);
            jobs.push({
              id: jobId(title, company, url),
              title,
              company,
              location,
              url,
              snippet,
              relevance,
            });
          }
        }

        // Check single jobPost
        const singlePost = routeData.jobPost as Record<string, unknown> | undefined;
        if (singlePost && typeof singlePost === "object") {
          const title = clean(String(singlePost.title ?? ""));
          const postCompany = clean(String(singlePost.company_name ?? company));
          const location = clean(String(singlePost.job_post_location ?? singlePost.location ?? ""));
          const url = resolveUrl(String(singlePost.public_url ?? (globalThis.location ? globalThis.location.href : base)), base);
          const rawContent = clean(String(singlePost.content ?? singlePost.introduction ?? "")).slice(0, MAX_RATED_CHARS);
          const snippet = rawContent.slice(0, SNIPPET_CHARS);

          if (title && url) {
            const relevance = evaluateRelevance({ title, company: postCompany, description: rawContent, location }, profile);
            jobs.push({
              id: jobId(title, postCompany, url),
              title,
              company: postCompany,
              location,
              url,
              snippet,
              ...roleExcerpt(rawContent),
              relevance,
            });
          }
        }
      }
    } catch {
      // Malformed or different remix context structure; ignore and fallback to DOM
    }
  }

  return { jobs, boardTotal };
}

const ASHBY_EMP_TYPE: Readonly<Record<string, string>> = {
  FullTime: "Full time",
  PartTime: "Part time",
  Intern: "Intern",
  Contract: "Contract",
  Temporary: "Temporary",
};

const ASHBY_WORKPLACE_TYPE: Readonly<Record<string, string>> = {
  OnSite: "On-site",
  Hybrid: "Hybrid",
  Remote: "Remote",
};

function firstPathSegment(href: string): string {
  try {
    const seg = new URL(href).pathname.split("/").filter(Boolean)[0];
    return seg ?? "";
  } catch {
    return "";
  }
}

/**
 * Scrape Ashby `window.__appData` when the document has not yet hydrated `.ashby-job-posting-brief`
 * cards in the DOM (e.g. SSR HTML or a fetched page in `crawlPages`) and has not navigated in-app
 * away from the board route. When `.ashby-job-posting-brief` cards are rendered in the DOM, the DOM
 * scraper runs instead so any client-side department/location filter on screen is respected.
 */
function scrapeAshbyAppData(
  doc: Document,
  base: string,
  profile: Partial<UserTargetProfile> | undefined,
  ctx: JobReadContext,
): ScrapedJob[] {
  if (doc.querySelector(".ashby-job-posting-brief, .ashby-job-posting-heading, .ashby-job-posting-description")) {
    return [];
  }
  if (routeChanged(ctx.href ?? "", ctx.loadedHref)) {
    return [];
  }
  const appData = readAshbyAppData(doc);
  if (!appData) return [];

  const org = appData.organization as Record<string, unknown> | undefined;
  const company = clean(typeof org?.name === "string" ? org.name : "") || extractCompanyName(doc);
  const slug = firstPathSegment(ctx.href || base) || clean(typeof org?.hostedJobsPageSlug === "string" ? org.hostedJobsPageSlug : "").toLowerCase();

  const jobBoard = appData.jobBoard as Record<string, unknown> | undefined;
  if (!jobBoard || typeof jobBoard !== "object") return [];

  const teamNames = new Map<string, string>();
  if (Array.isArray(jobBoard.teams)) {
    for (const t of jobBoard.teams) {
      if (t && typeof t === "object") {
        const team = t as Record<string, unknown>;
        const id = typeof team.id === "string" ? team.id : "";
        const name = clean(String(team.externalName ?? team.name ?? ""));
        if (id && name) teamNames.set(id, name);
      }
    }
  }

  const jobs: ScrapedJob[] = [];
  const postings = Array.isArray(jobBoard.jobPostings) ? jobBoard.jobPostings : [];
  for (const item of postings) {
    if (!item || typeof item !== "object") continue;
    const p = item as Record<string, unknown>;
    if (p.isListed === false) continue;

    const id = typeof p.id === "string" ? p.id.trim() : "";
    const title = clean(String(p.title ?? ""));
    if (!id || !title) continue;

    const path = slug ? `/${encodeURIComponent(slug)}/${encodeURIComponent(id)}` : `/${encodeURIComponent(id)}`;
    const url = resolveUrl(path, base);
    if (!url) continue;

    const locs: string[] = [];
    const primaryLoc = typeof p.locationName === "string" ? clean(p.locationName) : "";
    if (primaryLoc) locs.push(primaryLoc);
    if (Array.isArray(p.secondaryLocations)) {
      for (const sec of p.secondaryLocations) {
        if (sec && typeof sec === "object") {
          const secLoc = clean(String((sec as Record<string, unknown>).locationName ?? ""));
          if (secLoc && !locs.includes(secLoc)) locs.push(secLoc);
        }
      }
    }
    const location = locs.join("; ");

    const dept = typeof p.teamId === "string" ? (teamNames.get(p.teamId) ?? "") : "";
    const empRaw = typeof p.employmentType === "string" ? clean(p.employmentType) : "";
    const emp = ASHBY_EMP_TYPE[empRaw] ?? empRaw;
    const wpRaw = typeof p.workplaceType === "string" ? clean(p.workplaceType) : "";
    const wp = ASHBY_WORKPLACE_TYPE[wpRaw] ?? wpRaw;

    const metaParts = [dept, location, emp, wp].filter(Boolean);
    const snippet = metaParts.join(" • ");
    const salary = typeof p.compensationTierSummary === "string" ? clean(p.compensationTierSummary) || undefined : undefined;

    const relevance = evaluateRelevance({ title, company, description: `${snippet} ${salary ?? ""}`, location }, profile);
    jobs.push({
      id: jobId(title, company, url),
      title,
      company,
      location,
      url,
      salary,
      snippet,
      relevance,
    });
  }

  return jobs;
}

const ASHBY_EMP_OR_WORKPLACE = /^(full[\s-]*time|part[\s-]*time|contract|intern(ship)?|temporary|seasonal|freelance|on[\s-]*site|hybrid|remote)$/i;

/** Parse Ashby's `.ashby-job-posting-brief-details` into location, metadata snippet, and compensation. */
function parseAshbyBriefDetails(el: Element): { location: string; snippet: string; salary?: string } {
  const details = el.querySelector(".ashby-job-posting-brief-details");
  const compEl = el.querySelector("[class*='Compensation'], [class*='compensation']");
  const compText = clean(compEl?.textContent);
  const salary = compText || extractSalaryRange(el.textContent ?? "");

  if (details) {
    const paragraphs = Array.from(details.querySelectorAll("p"));
    const metaP = paragraphs.find(p => p !== compEl && !(p.getAttribute("class") ?? "").toLowerCase().includes("compensation"));
    const metaText = clean(metaP?.textContent);
    if (metaText) {
      const parts = metaText.split(/\s*•\s*/).map(s => clean(s)).filter(Boolean);
      let location = "";
      if (parts.length >= 3) {
        // Standard Ashby format: "Department • Location • EmploymentType (• WorkplaceType)"
        location = parts[1]!;
      } else if (parts.length === 2) {
        location = ASHBY_EMP_OR_WORKPLACE.test(parts[1]!) ? parts[0]! : parts[1]!;
      } else if (parts.length === 1) {
        location = parts[0]!;
      }
      return { location, snippet: metaText, salary };
    }
  }

  const locEl = el.querySelector("[class*='location'], [class*='metadata']");
  const location = clean(locEl?.textContent);
  return { location, snippet: location, salary };
}

/** Scrape listings from ATS boards (Greenhouse, Lever, Ashby, Workday). */
function scrapeATSBoards(doc: Document, host: string, base: string, profile?: Partial<UserTargetProfile>): ScrapedJob[] {
  const jobs: ScrapedJob[] = [];

  // Workday
  jobs.push(...scrapeWorkday(doc, host, base, profile));

  // Greenhouse: Support both modern job-boards.greenhouse.io (tr.job-post) and classic boards.greenhouse.io (.opening)
  const ghCompany = extractCompanyName(doc);

  // Modern Greenhouse: tr.job-post, [class*='job-post'], .job-posts--table tbody tr
  doc.querySelectorAll("tr.job-post, [class*='job-post'], .job-posts--table tbody tr").forEach(el => {
    const cls = el.getAttribute("class") ?? "";
    // Ashby uses `ashby-job-posting-*` classes which substring-match `[class*='job-post']`; leave them to the Ashby block.
    if (cls.includes("ashby-") || el.closest("[class*='ashby-']")) return;

    const elTag = (el.localName ?? el.tagName ?? (el as unknown as { tag?: string }).tag ?? "").toLowerCase();
    // Avoid re-scraping wrapper containers that contain child job-post rows
    if (elTag !== "tr" && el.querySelector("tr.job-post")) return;

    const a = (el.querySelector("a[href*='/jobs/'], a[href*='/job/'], a") ?? (elTag === "a" ? el : null)) as HTMLAnchorElement | null;
    if (!a) return;
    const url = resolveUrl(a.getAttribute("href"), base);
    if (!url) return;

    // Title: p.body--medium, heading, or first <p> in anchor
    const titleEl = el.querySelector("p.body--medium, [class*='body--medium'], [class*='job__title'], [class*='title'], h3, h4, h5");
    const locEl = el.querySelector("p.body__secondary, [class*='body--metadata'], .location, [class*='location'], [class*='metadata']");

    let title = "";
    if (titleEl) {
      title = clean(titleEl.textContent);
    } else {
      const pElements = a.querySelectorAll("p");
      if (pElements.length >= 2) {
        title = clean(pElements[0]?.textContent);
      } else if (locEl) {
        const rawA = clean(a.textContent);
        const locText = clean(locEl.textContent);
        title = clean(rawA.replace(locText, ""));
      } else {
        title = clean(a.textContent);
      }
    }

    let location = clean(locEl?.textContent);
    if (!location) {
      const pElements = a.querySelectorAll("p");
      if (pElements.length >= 2) {
        location = clean(pElements[1]?.textContent);
      }
    }

    // Preceding department header
    const deptHeader = el.closest(".job-posts--table--department, [class*='department'], section")?.querySelector("h2, h3, h4, .section-header");
    const deptName = clean(deptHeader?.textContent);
    const snippet = deptName && location ? `${deptName} • ${location}` : (deptName || location);

    if (title && url && !/^(apply|view|details|back\s+to\s+jobs)/i.test(title)) {
      jobs.push({
        id: jobId(title, ghCompany, url),
        title,
        company: ghCompany,
        location,
        url,
        snippet,
        relevance: evaluateRelevance({ title, company: ghCompany, description: snippet, location }, profile),
      });
    }
  });

  // Classic Greenhouse: .opening, tr.job-row
  doc.querySelectorAll(".opening, [class*='opening'], tr.job-row").forEach(el => {
    const a = el.querySelector("a") as HTMLAnchorElement | null;
    const loc = el.querySelector(".location, [class*='location']");
    const title = clean(a?.textContent);
    const url = resolveUrl(a?.getAttribute("href"), base);
    const location = clean(loc?.textContent);
    if (title && url && !/^(apply|view|details)/i.test(title)) {
      jobs.push({
        id: jobId(title, ghCompany, url),
        title,
        company: ghCompany,
        location,
        url,
        snippet: location,
        relevance: evaluateRelevance({ title, company: ghCompany, description: location, location }, profile),
      });
    }
  });

  // Modern Greenhouse single job posting page (e.g. /anthropic/jobs/5183044008)
  if (jobs.length === 0) {
    const singlePost = doc.querySelector("main.job-post, .job-post-container, div.job__description");
    if (singlePost) {
      const titleEl = doc.querySelector("h1.section-header, .job__title h1, h1");
      const locEl = doc.querySelector(".job__location, [class*='location']");
      const descEl = doc.querySelector(".job__description, [class*='description'], main");
      const title = clean(titleEl?.textContent);
      const location = clean(locEl?.textContent);
      const full = clean(descEl?.textContent).slice(0, MAX_RATED_CHARS);
      const snippet = full.slice(0, SNIPPET_CHARS);
      const url = resolveUrl(doc.querySelector("link[rel='canonical']")?.getAttribute("href") ?? (globalThis.location ? globalThis.location.href : base), base);

      if (title && !/^(open\s+roles|jobs|careers)$/i.test(title)) {
        jobs.push({
          id: jobId(title, ghCompany, url),
          title,
          company: ghCompany,
          location,
          url,
          snippet,
          ...roleExcerpt(full),
          relevance: evaluateRelevance({ title, company: ghCompany, description: full, location }, profile),
        });
      }
    }
  }

  // Lever
  doc.querySelectorAll(".posting, [class*='posting-item']").forEach(el => {
    const a = (el.querySelector("a.posting-title, a[href*='/']") ?? el.querySelector("a")) as HTMLAnchorElement | null;
    const title = clean(a?.querySelector("h5, [data-qa='posting-name']")?.textContent ?? a?.textContent);
    const loc = el.querySelector(".workplaceTypes, .location, .posting-categories");
    const url = resolveUrl(a?.getAttribute("href"), base);
    const location = clean(loc?.textContent);
    if (title && url && !/^(apply|view|details)/i.test(title)) {
      jobs.push({
        id: jobId(title, "", url),
        title,
        company: clean(doc.querySelector(".main-header-logo img, h1")?.textContent),
        location,
        url,
        snippet: location,
        relevance: evaluateRelevance({ title, description: location, location }, profile),
      });
    }
  });

  // Ashby
  const ashbyCompany = ghCompany;
  doc.querySelectorAll(".ashby-job-posting-brief, .ashby-job-posting, [class*='job-posting-item']").forEach(el => {
    const elTag = (el.localName ?? el.tagName ?? (el as unknown as { tag?: string }).tag ?? "").toLowerCase();
    const a = (elTag === "a" ? el : (el.closest("a") ?? el.querySelector("a"))) as HTMLAnchorElement | null;
    if (!a) return;
    const title = clean(el.querySelector(".ashby-job-posting-brief-title, h3, h4, [class*='title']")?.textContent ?? a.textContent);
    const url = resolveUrl(a.getAttribute("href"), base);
    const { location, snippet, salary } = parseAshbyBriefDetails(el);
    if (title && url && title.length > 3 && !/^(apply|view|details|overview|application)$/i.test(title)) {
      jobs.push({
        id: jobId(title, ashbyCompany, url),
        title,
        company: ashbyCompany,
        location,
        url,
        salary,
        snippet,
        relevance: evaluateRelevance({ title, company: ashbyCompany, description: `${snippet} ${salary ?? ""}`, location }, profile),
      });
    }
  });

  // Ashby single job posting page rendered in the DOM (e.g. after in-app navigation from the board)
  if (jobs.length === 0) {
    const ashbyHeading = doc.querySelector(".ashby-job-posting-heading");
    const ashbyDesc = doc.querySelector(".ashby-job-posting-description");
    if (ashbyHeading && ashbyDesc) {
      const title = clean(ashbyHeading.textContent);
      let location = "";
      let salary: string | undefined;
      const leftPane = doc.querySelector(".ashby-job-posting-left-pane");
      if (leftPane) {
        for (const h2 of Array.from(leftPane.querySelectorAll("h2"))) {
          const label = clean(h2.textContent).toLowerCase();
          const val = clean(h2.parentElement?.querySelector("p")?.textContent);
          if (label === "location" && val) location = val;
          else if (label === "compensation" && val) salary = val;
        }
      }
      const full = descriptionText(ashbyDesc.innerHTML || ashbyDesc.textContent || "", doc);
      const snippet = clean(full).slice(0, SNIPPET_CHARS);
      const url = resolveUrl(globalThis.location ? globalThis.location.href : base, base);
      if (title && url) {
        jobs.push({
          id: jobId(title, ashbyCompany, url),
          title,
          company: ashbyCompany,
          location,
          url,
          salary,
          snippet,
          ...roleExcerpt(full),
          relevance: evaluateRelevance({ title, company: ashbyCompany, description: full, location }, profile),
        });
      }
    }
  }

  return jobs;
}

interface LinkAt { a: HTMLAnchorElement; url: string }

const UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i;

/**
 * The link names one posting: a path segment that is a number or holds a run of four or more digits
 * (Citi's /287/103221833776, Workday's _JR12345, SmartRecruiters' 744000160987819-slug, /jobs/57), a
 * UUID (Lever, Ashby, Rippling), or a job-naming query parameter (applied.ts ID_PARAMS, e.g. gh_jid).
 */
export function namesPosting(url: string): boolean {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return false;
  }
  if (ID_PARAMS.some(p => (u.searchParams.get(p) ?? "").trim() !== "")) return true;
  if (/^\d+$/.test((u.searchParams.get("currentJobId") ?? "").trim())) return true;
  return isWorkableShortcodePath(u.pathname) || u.pathname.split("/").some(seg => /^\d+$/.test(seg) || /\d{4,}/.test(seg) || UUID.test(seg));
}

/** Links that name postings need at least this many, and more than half the page's job links, to mark the rest as navigation. */
const MIN_NAMED_LINKS = 3;

/**
 * The page's job links less its navigation, and how many navigation links were left out (`skipped`).
 * Always left out, uncounted: pager controls (Next, Previous, Show more jobs) and links back to this
 * listing that name no posting. Also left out, and counted: links that name no posting when at least
 * MIN_NAMED_LINKS links, and more than half of them, do (Citi's Saved Jobs and programme pages beside
 * its numbered postings). Without such a majority nothing more is dropped: a board whose postings carry
 * no number keeps every link.
 */
function postingLinks(firsts: readonly LinkAt[], pageUrl: string): { links: LinkAt[]; skipped: number } {
  const controls = (l: LinkAt) => isPagerText(clean(l.a.textContent)) || (!namesPosting(l.url) && (sameListing(l.url, pageUrl) || sameDocument(l.url, pageUrl)));
  const kept = firsts.filter(l => !controls(l));
  const named = kept.filter(l => namesPosting(l.url)).length;
  if (named < MIN_NAMED_LINKS || named * 2 <= kept.length) return { links: kept, skipped: 0 };
  const links = kept.filter(l => namesPosting(l.url));
  return { links, skipped: kept.length - links.length };
}

/** The same address apart from the fragment: an in-page link ("Skip openings section"). */
function sameDocument(a: string, b: string): boolean {
  try {
    const x = new URL(a), y = new URL(b);
    x.hash = "";
    y.hash = "";
    return x.href === y.href;
  } catch {
    return false;
  }
}

/**
 * Generic DOM scraper for any career page or job listing page. Reads the first MAX_PAGE_JOB_LINKS
 * distinct job links in page order (a posting linked twice counts once) and counts the rest as `unread`;
 * navigation is left out first (postingLinks) and counted as `skipped`.
 */
function scrapeGeneric(doc: Document, base: string, profile?: Partial<UserTargetProfile>): { jobs: ScrapedJob[]; unread: number; skipped: number } {
  const jobs: ScrapedJob[] = [];
  const seenUrls = new Set<string>();
  let unread = 0;

  // Look for links that match job URLs
  const candidateLinks = Array.from(doc.querySelectorAll<HTMLAnchorElement>("a[href]")).filter(isJobLink);

  const company = extractCompanyName(doc, clean(doc.title), base);

  // A container is read once however many links share it: a page that wraps every card in one
  // div class="jobs" would otherwise read the whole list's text again for each of its links.
  const containers = new Map<Element, { text: string; workplace: string; salary: string | undefined }>();
  const readContainer = (c: Element | null): { text: string; workplace: string; salary: string | undefined } => {
    const hit = c ? containers.get(c) : undefined;
    if (hit) return hit;
    const text = clean(c?.textContent);
    const read = { text, workplace: extractWorkplaceType(text), salary: extractSalaryRange(text) };
    if (c) containers.set(c, read);
    return read;
  };

  // One entry per distinct URL in page order, the first link to it standing for it; then navigation is
  // left out before the bound, so it neither uses the budget nor counts as unread.
  const firsts: LinkAt[] = [];
  for (const a of candidateLinks) {
    const url = resolveUrl(a.getAttribute("href"), base);
    if (!url || seenUrls.has(url)) continue;
    seenUrls.add(url);
    firsts.push({ a, url });
  }
  const { links, skipped } = postingLinks(firsts, base);
  unread = Math.max(0, links.length - MAX_PAGE_JOB_LINKS);

  for (const { a, url } of links.slice(0, MAX_PAGE_JOB_LINKS)) {

    // A card that is one link around several elements (title, badge, location row) is read from its own
    // markup: a.textContent glues them into "TitleFeaturedOffice: City". A plain text link keeps its text.
    const card = a.children.length > 0 ? readCard(a) : null;
    if (card !== null && card.title === "") continue; // badges, icons or a location only: no title here
    let title = card ? card.title : withoutGluedLabel(clean(a.textContent));
    const container = a.closest("li, tr, article, div[class*='job'], div[class*='card'], div[class*='item']") ?? a.parentElement;

    // If the title is generic ("Apply", etc.), extract the actual title from a heading beside the link. A text
    // link also does so when its text is too short or too long to be a title; a card's own title is kept.
    const heading = container?.querySelector("h1, h2, h3, h4, h5, [class*='title'], [class*='name']");
    const generic = /^(apply|apply now|view job|view|read more|details|learn more|see details|open position)$/i.test(title);
    if (heading && (generic || (card === null && (!title || title.length < 3 || title.length > 100)))) {
      title = clean(heading.textContent);
    }

    if (!title || title.length < 4 || title.length > 160 || /^(apply|apply now|view job|view|read more|details)$/i.test(title)) continue;

    const { text: containerText, workplace, salary } = readContainer(container);
    const place = card?.location ?? "";
    // What the card says beyond its title; empty when it says nothing, never the title handed back.
    const rest = card ? (container ? cardRest(container, title) : "") : containerText;
    const snippet = (rest === title ? "" : rest).slice(0, 250);

    const relevance = evaluateRelevance({ title, description: `${snippet} ${salary ?? ""}`, location: place || workplace }, profile);
    jobs.push({
      id: jobId(title, "", url),
      title,
      company,
      location: place || (workplace !== "Unknown" ? workplace : ""),
      url,
      salary,
      snippet,
      relevance,
    });
  }

  return { jobs, unread, skipped };
}

/** One posting's key across readers: its URL without a trailing slash, or title and company without one. */
function dedupeKey(j: ScrapedJob): string {
  // A Workday or LinkedIn posting has several routes; fold them to one canonical key.
  const host = hostOf(j.url);
  const wd = isWorkdayHost(host) ? postingKey(j.url) : null;
  const liId = !wd && isLinkedInHost(host) ? linkedInJobId(j.url) : null;
  const folded = wd ?? (liId ? canonicalLinkedInJobUrl(liId) : null);
  return (folded ?? (j.url ? j.url.replace(/\/$/, "") : `${j.title}|${j.company}`)).toLowerCase();
}

const TRACKING_PARAM =/^(utm_.*|gclid|fbclid|msclkid|ref|refid|trk|trackingid)$/i;

/** A listing page's URL without credentials, fragment and tracking parameters (search parameters stay); "" unless http(s). */
export function scrubPageUrl(href: string): string {
  let u: URL;
  try {
    u = new URL(href);
  } catch {
    return "";
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return "";
  u.username = "";
  u.password = "";
  u.hash = "";
  for (const k of [...new Set(u.searchParams.keys())]) {
    if (TRACKING_PARAM.test(k)) u.searchParams.delete(k);
  }
  return u.href;
}

/**
 * Run live scraper on the given document, returning ranked listings. `pageUrl` is the listing page's
 * own URL (the caller passes the top frame's location.href); it defaults to this window's.
 */
export function scrapePageJobs(
  doc?: Document,
  targetHost?: string,
  profile?: Partial<UserTargetProfile>,
  pageUrl?: string,
  loadedHref?: string,
): ScrapeResult {
  const currentDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const host = targetHost ?? (typeof location !== "undefined" ? location.hostname : "example.com");
  const page = scrubPageUrl(pageUrl ?? (typeof location !== "undefined" ? location.href : ""));
  const blocked = unreadSite(host);
  if (blocked) {
    // Read nothing from it, the document included: its terms forbid automated reading.
    return { host, pageUrl: page, pageTitle: "", totalFound: 0, jobs: [], unread: 0, refused: unreadSiteText(blocked) };
  }
  if (!currentDoc) {
    return { host, pageUrl: page, pageTitle: "", totalFound: 0, jobs: [], unread: 0 };
  }
  // Where this document is now, and where it was loaded. On the live document both are its own
  // window's (a frame is not at the top frame's URL); a fetched or parsed one is at pageUrl and,
  // unless the caller says otherwise, has not navigated.
  const live = typeof document !== "undefined" && currentDoc === document;
  const docHref = live && typeof location !== "undefined" ? location.href : (pageUrl ?? (typeof location !== "undefined" ? location.href : ""));
  const base = baseOn(docHref, host);
  const ctx: JobReadContext = { href: docHref, loadedHref: loadedHref ?? (live ? navigationHref() : undefined) };
  let jobs: ScrapedJob[] = [];
  let unread = 0;

  // Try JSON-LD first
  const jsonLd = scrapeJsonLd(currentDoc, profile, ctx);
  jobs.push(...jsonLd.jobs);
  unread += jsonLd.unread;

  // Try Remix structured state (modern Greenhouse job-boards.greenhouse.io)
  const remix = scrapeRemixGreenhouse(currentDoc, base, profile);
  jobs.push(...remix.jobs);

  // Try Ashby structured state when the board DOM is unhydrated
  const ashbyStateJobs = scrapeAshbyAppData(currentDoc, base, profile, ctx);
  if (ashbyStateJobs.length > 0) {
    jobs.push(...ashbyStateJobs);
  }

  // Check specific platforms or DOM ATS signatures
  const onLinkedIn = isLinkedInHost(host);
  let linkedInTotal: number | undefined;
  if (onLinkedIn) {
    const li = scrapeLinkedInPage(currentDoc, base, profile);
    jobs.push(...li.jobs);
    linkedInTotal = li.boardTotal;
  } else if (host.includes("indeed.com")) {
    jobs.push(...scrapeIndeed(currentDoc, base, profile));
  } else if (
    host.includes("greenhouse.io") ||
    host.includes("lever.co") ||
    host.includes("ashbyhq.com") ||
    host.includes("myworkdayjobs.com") ||
    isWorkdaySharedHost(host) ||
    host.includes("workday.com") ||
    currentDoc.querySelector(".opening, .posting, .ashby-job-posting-brief, .ashby-job-posting, [class*='ashby-job-posting'], [data-automation-id*='job'], tr.job-post, [class*='job-post']") !== null
  ) {
    // A board reader takes every link in a posting section; one back to this page that names no
    // posting is a control (ServiceNow's SmartRecruiters page: its .opening sections hold a skip link).
    jobs.push(...scrapeATSBoards(currentDoc, host, base, profile).filter(j => namesPosting(j.url) || !(sameListing(j.url, docHref) || sameDocument(j.url, docHref))));
  }

  // The link-by-link reader runs when the readers above found almost nothing, and is also kept when it
  // finds more jobs they missed than they found: a page that marks up a few featured roles as structured
  // data and lists hundreds more as cards. On an ATS board or LinkedIn the dedicated readers already hold
  // every posting; falling back to generic anchor scraping on LinkedIn only picks up upsell/nav noise.
  let skipped = 0;
  if (!onLinkedIn) {
    const known = new Set(jobs.map(dedupeKey));
    const generic = scrapeGeneric(currentDoc, base, profile);
    const missed = new Set(generic.jobs.map(dedupeKey).filter(k => !known.has(k))).size;
    if (jobs.length < 2 || missed > known.size) {
      jobs.push(...generic.jobs);
      unread += generic.unread;
      skipped = generic.skipped;
    }
  }
  const boardTotal = linkedInTotal ?? remix.boardTotal ?? talentBrewTotal(currentDoc);

  // Deduplicate by normalized URL or Title+Company. A pager control is never a job, whichever reader
  // found it.
  const deduped: ScrapedJob[] = [];
  const seen = new Set<string>();
  for (const j of jobs) {
    if (isPagerText(j.title)) continue;
    const key = dedupeKey(j);
    if (!seen.has(key)) {
      seen.add(key);
      const location = normalizeCapturedLocation(j.location);
      deduped.push(location === j.location ? j : { ...j, location });
    }
  }

  // Sort descending by relevance score (highest relevance first)
  deduped.sort((a, b) => b.relevance.score - a.relevance.score);

  return {
    host,
    pageUrl: page,
    pageTitle: currentDoc.title ?? "",
    totalFound: deduped.length,
    jobs: deduped,
    unread,
    ...(skipped > 0 ? { skipped } : {}),
    ...(boardTotal !== undefined ? { boardTotal } : {}),
  };
}

/** Escape and sanitize a CSV cell, preventing CSV Formula Injection (CWE-1236). */
function escapeCsvCell(raw: string): string {
  const s = raw.replace(/"/g, '""');
  const safe = /^[=+\-@\t\r]/.test(s) ? `'${s}` : s;
  return `"${safe}"`;
}

/** Export scraped jobs to CSV format. */
export function exportJobsAsCSV(jobs: ScrapedJob[]): string {
  const header = ["Title", "Company", "Score", "Fit", "Location", "Salary", "URL"];
  const rows = jobs.map(j => [
    escapeCsvCell(j.title),
    escapeCsvCell(j.company),
    escapeCsvCell(scorePillText(j.relevance)),
    escapeCsvCell(j.relevance.fitLabel),
    escapeCsvCell(j.location),
    escapeCsvCell(j.salary ?? ""),
    escapeCsvCell(j.url),
  ]);
  return [header.join(","), ...rows.map(r => r.join(","))].join("\n");
}

/** Export scraped jobs to formatted JSON. */
export function exportJobsAsJSON(jobs: ScrapedJob[]): string {
  return JSON.stringify(jobs.map(({ description: _description, ...rest }) => rest), null, 2);
}
