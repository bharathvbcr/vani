// Dedicated LinkedIn job board reader and live-DOM helpers for Vani.
// Supports logged-in Semantic Job Search SDUI (/jobs/search-results/), Jobs Home (/jobs/),
// legacy logged-in/guest cards (/jobs/search/), and standalone posting pages (/jobs/view/<id>/).
// Never executes page scripts or makes background Voyager/fetch requests: all data comes from the live DOM.

import { excerpt, MAX_DETAIL_DEPTH, MAX_DETAIL_NODES } from "./detail";
import { clean } from "./guards";
import { type IngestSource, MAX_SNIPPET } from "./ingest";
import {
  type UserTargetProfile,
  evaluateRelevance,
  extractSalaryRange,
  extractWorkplaceType,
} from "./relevance";
import type { ScrapedJob } from "./scraper";
import { isHiddenLive } from "./visibility";

const LINKEDIN_HOST = /(^|\.)linkedin\.com$/i;
const MAX_LINKEDIN_CARDS = 500;
const MAX_RATED_CHARS = 200_000;
const MAX_SNIPPET_CHARS = 300;
const MAX_DESC_EXTRACT_CHARS = 200_000;

export interface LinkedInDetail {
  jobId: string;
  title: string;
  company: string;
  location: string;
  url: string;
  description: string;
  salary?: string;
  posted?: string;
}

/** True when `host` is linkedin.com or one of its subdomains (never lookalikes). */
export function isLinkedInHost(host: string): boolean {
  const h = host.trim().toLowerCase().replace(/\.$/, "");
  return h !== "" && LINKEDIN_HOST.test(h);
}

/** Generate a stable card ID matching scraper.ts. */
function makeCardId(title: string, company: string, url: string): string {
  const raw = `${title}|${company}|${url}`;
  let hash = 0;
  for (let i = 0; i < raw.length; i++) {
    hash = (hash << 5) - hash + raw.charCodeAt(i);
    hash |= 0;
  }
  return `job-${Math.abs(hash).toString(36)}`;
}

/**
 * Extract LinkedIn's numeric posting ID from a URL, path, URN, or SDUI component key/id.
 * Returns null when no valid numeric ID (>= 5 digits) is present.
 */
export function linkedInJobId(raw: string): string | null {
  if (!raw) return null;
  const viewMatch = /\/jobs\/view\/(?:[^/?#]*-)?(\d{5,})(?:[/?#]|$)/i.exec(raw);
  if (viewMatch?.[1]) return viewMatch[1];
  const curMatch = /[?&]currentJobId=(\d{5,})(?:&|#|$)/i.exec(raw);
  if (curMatch?.[1]) return curMatch[1];
  const refMatch = /job-card-component-ref-(\d{5,})\b/.exec(raw);
  if (refMatch?.[1]) return refMatch[1];
  const aboutMatch = /JobDetails_AboutTheJob_(\d{5,})\b/.exec(raw);
  if (aboutMatch?.[1]) return aboutMatch[1];
  const urnMatch = /urn:li:fsd_jobPosting:(\d{5,})\b/i.exec(raw);
  if (urnMatch?.[1]) return urnMatch[1];
  return null;
}

/** Canonical LinkedIn job posting URL for a numeric posting ID. */
export function canonicalLinkedInJobUrl(id: string): string {
  return /^\d+$/.test(id) ? `https://www.linkedin.com/jobs/view/${id}/` : "";
}

const GENERIC_COMPANY = /^(?:company|logo|linkedin|careers?|jobs?|hiring|verified\s+job)$/i;

/**
 * Clean a company logo's alt attribute (e.g. "Company logo for, Deloitte." -> "Deloitte",
 * "Anthropic Logo" -> "Anthropic"). Returns "" if empty or generic.
 */
export function cleanCompanyLogoAlt(alt: string): string {
  let t = clean(alt);
  if (!t) return "";
  t = t
    .replace(/^(?:company\s+)?logo(?:\s+for|\s+of)?\s*[,:–—-]?\s*/i, "")
    .replace(/\s+logo$/i, "")
    .replace(/[.,:;!?]+$/g, "");
  t = clean(t);
  if (t.length < 2 || GENERIC_COMPANY.test(t)) return "";
  return t;
}

function tagOf(el: Element): string {
  return String((el as { localName?: string }).localName ?? el.tagName ?? (el as { tag?: string }).tag ?? "").toLowerCase();
}

function attrOf(el: Element, name: string): string {
  return typeof el.getAttribute === "function" ? (el.getAttribute(name) ?? "") : "";
}

function hasClassPart(el: Element, part: string): boolean {
  const cls = attrOf(el, "class");
  return cls !== "" && cls.split(/\s+/).includes(part);
}

function closestMatch(el: Element | null, pred: (cur: Element) => boolean): Element | null {
  let cur: Element | null = el;
  for (let i = 0; cur && i < 20; i++) {
    if (pred(cur)) return cur;
    cur = (cur as { parentElement?: Element | null }).parentElement ?? (cur as { parent?: Element | null }).parent ?? null;
  }
  return null;
}

function isOverlayRoot(el: Element): boolean {
  const id = attrOf(el, "id");
  return hasClassPart(el, "simplify-jobs-shadow-root") ||
    id === "jobright-linkedin-banner-mount" ||
    id === "jobright-linkedin-popup-mount";
}

function isThirdPartyOverlay(el: Element): boolean {
  return closestMatch(el, isOverlayRoot) !== null;
}

function inCarousel(el: Element): boolean {
  return closestMatch(el, cur =>
    attrOf(cur, "aria-roledescription") === "carousel" ||
    attrOf(cur, "data-testid").toLowerCase().includes("carousel")
  ) !== null;
}

function isDisabledControl(el: Element): boolean {
  let cur: Element | null = el;
  for (let up = 0; cur && up < 4; up++) {
    if (
      attrOf(cur, "disabled") !== "" ||
      (typeof cur.hasAttribute === "function" && cur.hasAttribute("disabled")) ||
      attrOf(cur, "aria-disabled") === "true" ||
      /\bdisabled\b/i.test(attrOf(cur, "class"))
    ) {
      return true;
    }
    cur = (cur as { parentElement?: Element | null }).parentElement ?? (cur as { parent?: Element | null }).parent ?? null;
  }
  return false;
}

function isSrOnlyElement(el: Element): boolean {
  const cls = attrOf(el, "class");
  if (/\b(?:visually-hidden|sr-only)\b/i.test(cls)) return true;
  if (attrOf(el, "role") === "img") return true;
  const tag = tagOf(el);
  return tag === "svg" || tag === "button" || tag === "script" || tag === "style";
}

function visibleTextWalk(el: Element, budget: { left: number }, depth: number): string {
  if (depth > 25 || --budget.left < 0) return "";
  const cn = (el as { childNodes?: ArrayLike<Node> }).childNodes;
  if (cn && cn.length > 0) {
    const out: string[] = [];
    for (let i = 0; i < cn.length && budget.left > 0; i++) {
      const n = cn[i]!;
      if (n.nodeType === 3) {
        if (n.textContent) out.push(n.textContent);
      } else if (n.nodeType === 1 || n.nodeType === undefined) {
        const child = n as unknown as Element;
        if (!isSrOnlyElement(child) && !isThirdPartyOverlay(child)) {
          const t = visibleTextWalk(child, budget, depth + 1);
          if (t) out.push(t);
        }
      }
    }
    return out.join(" ");
  }
  const ch = el.children;
  if (ch && ch.length > 0) {
    const out: string[] = [];
    for (let i = 0; i < ch.length && budget.left > 0; i++) {
      const child = ch[i]!;
      if (!isSrOnlyElement(child) && !isThirdPartyOverlay(child)) {
        const t = visibleTextWalk(child, budget, depth + 1);
        if (t) out.push(t);
      }
    }
    const joined = clean(out.join(" "));
    if (joined) return joined;
  }
  return clean(el.textContent);
}

/** Collapse doubled or verified-badged LinkedIn titles such as "Selected, Staff Eng (Verified job)Staff Eng". */
export function normalizeLinkedInTitleText(raw: string): string {
  let t = clean(raw);
  if (!t) return "";
  t = t.replace(/^selected,\s*/i, "");
  // LinkedIn commonly glues "<Title> (Verified job)<Title>" from sr-only + visible spans.
  const doubledVerified = /^(.{2,}?)\s*\(verified(?:\s+job)?\)\s*\1$/i.exec(t);
  if (doubledVerified?.[1]) return clean(doubledVerified[1]);
  t = clean(t.replace(/\s*\(verified(?:\s+job)?\)/gi, ""));
  // Collapse exact spaced repetition: "Title Title"
  const spacedDup = /^(.{3,})\s+\1$/i.exec(t);
  if (spacedDup?.[1]) return clean(spacedDup[1]);
  // Collapse exact unspaced repetition: "TitleTitle"
  if (t.length >= 6 && t.length % 2 === 0) {
    const half = t.slice(0, t.length / 2);
    if (half.toLowerCase() === t.slice(t.length / 2).toLowerCase()) return clean(half);
  }
  return t;
}

/**
 * Extract a clean LinkedIn job title from a heading/anchor/paragraph element.
 * On SDUI cards, LinkedIn renders a screen-reader span ("Selected, Title (Verified job)") alongside
 * an `[aria-hidden="true"]` visible span ("Title"). We prefer the visible span when non-empty.
 */
export function cleanLinkedInTitle(el: Element | null, fallbackText?: string): string {
  if (!el) return normalizeLinkedInTitleText(fallbackText ?? "");
  const hiddenSpans = Array.from(el.querySelectorAll('[aria-hidden="true"]'));
  for (const s of hiddenSpans) {
    if (tagOf(s) === "svg" || closestMatch(s, cur => tagOf(cur) === "svg" || tagOf(cur) === "button" || attrOf(cur, "role") === "img" || isThirdPartyOverlay(cur))) {
      continue;
    }
    const t = normalizeLinkedInTitleText(s.textContent ?? "");
    if (t) return t;
  }
  const walked = visibleTextWalk(el, { left: 200 }, 0);
  const candidate = walked || fallbackText || el.textContent || "";
  return normalizeLinkedInTitleText(candidate);
}

const NOISE_EXACT = /^(?:promoted|easy\s+apply|viewed|applied|saved|save|dismiss|show\s+all|see\s+all|see\s+more|apply|apply\s+now|follow|following|be\s+an\s+early\s+applicant|actively\s+reviewing(?:\s+applicants)?|you(?:'d|’d|\s+would)\s+be\s+a\s+top\s+applicant|top\s+applicant|responses\s+managed\s+off\s+linkedin|matches\s+your\s+job\s+preferences|verified\s+job|remote|hybrid|on-site|full-time|part-time|contract|internship|temporary|linkedin)$/i;
const NOISE_PATTERN = /(?:\b\d+\+?\s+(?:school|company|university)\s+alumni\s+works?\s+here\b|\b\d+\+?\s+connections?\s+works?\s+here\b|\balumni\s+works?\s+here\b|\bconnections?\s+works?\s+here\b|\b\d+\s+of\s+\d+\s+skills?\s+match\b|\bmatches\s+your\s+job\s+preferences\b)/i;
const POSTED_RE = /\b(?:reposted\s+)?(?:\d+\s+(?:second|minute|hour|day|week|month|year)s?\s+ago|just\s+now|today|yesterday)(?=\b|\d|[A-Za-z]|$)/i;

/** True when a card line is LinkedIn UI chrome (Promoted, alumni count, Easy Apply, etc.) rather than company/location. */
export function isLinkedInNoiseLine(raw: string): boolean {
  const t = clean(raw);
  if (!t) return true;
  if (NOISE_EXACT.test(t) || NOISE_PATTERN.test(t)) return true;
  if (/^\d+\s+applicants?$/i.test(t) || /^over\s+\d+\s+applicants?$/i.test(t)) return true;
  return false;
}

const BENEFIT_WORDS = /^(?:(?:medical|dental|vision|401\(k\)|401k|benefits?|tuition|pto|equity|stock|insurance|commuter|wellness|\+\d+)\s*[,/&]*\s*)+$/i;

function isBenefitBadge(s: string): boolean {
  const t = clean(s);
  return BENEFIT_WORDS.test(t) || /^(?:\d+k?\(?[a-z]*\)?|\+\d+\s+benefits?)$/i.test(t) || /\b\d+\s+benefits?\b/i.test(t);
}

const CORPORATE_SUFFIX = /,\s*(?:llc|l\.l\.c\.?|inc\.?|incorporated|corp\.?|corporation|ltd\.?|limited|llp|l\.l\.p\.?|lp|l\.p\.?|co\.?|company|plc|gmbh|ag|s\.a\.?|pbc|pllc|pc|p\.c\.?|n\.a\.?|holdings|group)(?:\.|\b)/i;

function looksLikeLocation(s: string): boolean {
  if (CORPORATE_SUFFIX.test(s)) return false;
  if (/\((?:remote|hybrid|on-site)\)/i.test(s)) return true;
  if (/,\s*[A-Z]{2}(?:\b|\s*\()/.test(s)) return true;
  if (/,\s*(?:united\s+states|usa|u\.s\.a\.?|canada|united\s+kingdom|uk|india|germany|france|australia|singapore|ireland|netherlands|spain|italy|japan|brazil|mexico|remote|metropolitan\s+area|area)\b/i.test(s)) return true;
  if (/^(?:greater\s+.+\s+area|united\s+states|canada|united\s+kingdom|india|remote|hybrid|on-site|emea|apac|north\s+america)$/i.test(s)) return true;
  return false;
}

/**
 * Parse a `•`-delimited LinkedIn metadata line (such as "Acme Corp • Austin, TX (Remote) • $150K/yr - $220K/yr")
 * into company, location, salary, and posted date while filtering UI badges.
 */
export function parseLinkedInMetaLine(raw: string): { company: string; location: string; salary?: string; posted?: string } {
  const segments = raw.split(/\s*[•·]\s*/).map(clean).filter(Boolean);
  let company = "";
  let location = "";
  let salary: string | undefined;
  let posted: string | undefined;

  for (const seg of segments) {
    if (isLinkedInNoiseLine(seg) || isBenefitBadge(seg)) continue;
    const pm = POSTED_RE.exec(seg);
    if (pm) {
      if (!posted) posted = pm[0];
      continue;
    }
    const sal = extractSalaryRange(seg);
    if (sal) {
      if (!salary) salary = sal;
      continue;
    }
    if (!company && !looksLikeLocation(seg)) {
      company = seg;
    } else if (!location) {
      location = seg;
    } else if (!company) {
      company = seg;
    }
  }
  return { company, location, ...(salary ? { salary } : {}), ...(posted ? { posted } : {}) };
}

const BLOCK_TAGS = new Set(["br", "p", "li", "div", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "tr", "section", "article", "blockquote", "dd", "dt"]);
const SKIP_DESC_TAGS = new Set(["script", "style", "noscript", "template", "svg", "iframe", "button"]);

function walkDescriptionNode(node: Node, budget: { left: number }, depth: number, parts: string[]): void {
  if (depth > MAX_DETAIL_DEPTH || --budget.left < 0) return;
  const nt = node.nodeType;
  if (nt === 3) {
    if (node.textContent) parts.push(node.textContent);
    return;
  }
  if (nt !== 1 && nt !== undefined) return;
  const el = node as unknown as Element;
  const tag = tagOf(el);
  if (SKIP_DESC_TAGS.has(tag)) return;
  // Text a reader cannot see (display:none, opacity 0, sr-only, ...) is never posting prose: it is how a page plants instructions.
  if (isHiddenLive(el, (el as { ownerDocument?: Document | null }).ownerDocument?.defaultView ?? null)) return;
  if (attrOf(el, "data-testid") === "expandable-text-button") return;
  if (isOverlayRoot(el)) return;
  if (tag === "br") {
    parts.push("\n");
    return;
  }
  const block = BLOCK_TAGS.has(tag);
  if (block) parts.push("\n");
  const cn = (el as { childNodes?: ArrayLike<Node> }).childNodes;
  if (cn && cn.length > 0) {
    for (let i = 0; i < cn.length && budget.left > 0; i++) {
      walkDescriptionNode(cn[i]!, budget, depth + 1, parts);
    }
  } else {
    const ch = el.children;
    if (ch && ch.length > 0) {
      for (let i = 0; i < ch.length && budget.left > 0; i++) {
        walkDescriptionNode(ch[i]!, budget, depth + 1, parts);
      }
    } else if (el.textContent) {
      parts.push(el.textContent);
    }
  }
  if (block) parts.push("\n");
}

function extractDescriptionFromElement(el: Element): string {
  const parts: string[] = [];
  walkDescriptionNode(el as unknown as Node, { left: MAX_DETAIL_NODES }, 0, parts);
  let text = parts
    .join("")
    .replace(/[\u200b-\u200d\u2060\ufeff\u00ad]/g, "")
    .replace(/[\u00a0\u2000-\u200a\u202f\u205f\u3000]/g, " ")
    .replace(/[ \t\f\v\r]+/g, " ")
    .replace(/ *\n\s*/g, "\n")
    .trim();
  // Strip any leftover expandable "... more" toggle text at the end.
  text = text.replace(/(?:\u2026|\.{3})\s*(?:more|see more|show more)\s*$/i, "").trim();
  return text.slice(0, MAX_DESC_EXTRACT_CHARS);
}

function findAboutTheJobRoot(doc: Document): Element | null {
  const withId = Array.from(doc.querySelectorAll('[id^="JobDetails_AboutTheJob_"]'));
  for (const el of withId) {
    if (/^JobDetails_AboutTheJob_\d+$/.test(attrOf(el, "id"))) return el;
  }
  return null;
}

function findDetailRoot(doc: Document, pageUrl: string): Element | null {
  const sdui = doc.querySelector('[data-sdui-screen*="SemanticJobDetails"]');
  if (sdui) return sdui;

  const about = findAboutTheJobRoot(doc);
  if (about) {
    let cur: Element | null = about;
    for (let i = 0; cur && i < 12; i++) {
      if (
        cur.querySelector('a[href*="/jobs/view/"]') !== null ||
        cur.querySelector('[data-sdui-screen*="SemanticJobDetails"]') !== null ||
        cur.querySelector("h1") !== null
      ) {
        return cur;
      }
      cur = (cur as { parentElement?: Element | null }).parentElement ?? (cur as { parent?: Element | null }).parent ?? null;
    }
    return about;
  }

  const legacy = doc.querySelector(".jobs-search__job-details, .jobs-details__main-content, .job-view-layout");
  if (legacy) return legacy;

  if (linkedInJobId(pageUrl) || doc.querySelector('[id="job-details"], .jobs-description__content, .show-more-less-html__markup')) {
    return doc.body ?? doc.documentElement ?? null;
  }
  return null;
}

/**
 * Cache key fragment for LinkedIn SPA split-pane transitions so switching the active card
 * immediately invalidates jobinfo cache even if window.location hasn't settled yet.
 */
export function linkedInPostingMarker(doc: Document): string {
  const about = findAboutTheJobRoot(doc);
  const aboutId = about ? attrOf(about, "id") : "";
  const box = (about ?? doc).querySelector('[data-testid="expandable-text-box"]') ?? doc.querySelector('[id="job-details"], .jobs-description__content');
  const boxText = box?.textContent ?? "";
  const titleLink = doc.querySelector('[data-sdui-screen*="SemanticJobDetails"] a[href*="/jobs/view/"]');
  const titleHref = titleLink ? attrOf(titleLink, "href") : "";
  return [aboutId, titleHref, boxText.length, boxText.slice(0, 120)].filter(Boolean).join("|");
}

/** Read the currently visible job posting from LinkedIn's SDUI split-pane or standalone /jobs/view page. */
export function readLinkedInDetail(
  doc: Document,
  pageUrl: string,
  opts?: { allowUrlFallback?: boolean },
): LinkedInDetail | null {
  const allowUrlFallback = opts?.allowUrlFallback ?? true;
  const root = findDetailRoot(doc, pageUrl);
  if (!root) return null;

  const about = findAboutTheJobRoot(root as unknown as Document) ?? (root && /^JobDetails_AboutTheJob_\d+$/.test(attrOf(root, "id")) ? root : null);
  const viewLinks = Array.from(root.querySelectorAll('a[href*="/jobs/view/"]')).filter(a => !isThirdPartyOverlay(a));

  let jobId = about ? linkedInJobId(attrOf(about, "id")) : null;
  if (!jobId) {
    for (const a of viewLinks) {
      jobId = linkedInJobId(attrOf(a, "href"));
      if (jobId) break;
    }
  }
  if (!jobId && allowUrlFallback) jobId = linkedInJobId(pageUrl);

  // Title
  let title = "";
  for (const a of viewLinks) {
    const t = cleanLinkedInTitle(a);
    if (t && !/^verified\s+job$/i.test(t)) {
      title = t;
      break;
    }
  }
  if (!title) {
    const legacyTitle = root.querySelector(".job-details-jobs-unified-top-card__job-title, .jobs-unified-top-card__job-title, .top-card-layout__title, h1");
    if (legacyTitle && !isThirdPartyOverlay(legacyTitle)) {
      title = cleanLinkedInTitle(legacyTitle);
    }
  }

  // Company
  let company = "";
  const compLinks = Array.from(root.querySelectorAll('a[href*="/company/"]')).filter(a => !isThirdPartyOverlay(a));
  for (const a of compLinks) {
    const aria = clean(attrOf(a, "aria-label"));
    const m = /^company,\s*(.+?)\.?$/i.exec(aria);
    if (m?.[1] && !GENERIC_COMPANY.test(clean(m[1]))) {
      company = clean(m[1]);
      break;
    }
  }
  if (!company) {
    for (const a of compLinks) {
      const t = clean(a.textContent);
      if (t && !isLinkedInNoiseLine(t) && !GENERIC_COMPANY.test(t)) {
        company = t;
        break;
      }
    }
  }
  if (!company) {
    const imgs = Array.from(root.querySelectorAll("img[alt]")).filter(img => !isThirdPartyOverlay(img));
    for (const img of imgs) {
      const candidate = cleanCompanyLogoAlt(attrOf(img, "alt"));
      if (candidate) {
        company = candidate;
        break;
      }
    }
  }
  if (!company) {
    const legacyComp = root.querySelector(".job-details-jobs-unified-top-card__company-name, .jobs-unified-top-card__company-name, .topcard__org-name-link");
    if (legacyComp && !isThirdPartyOverlay(legacyComp)) {
      const t = clean(legacyComp.textContent);
      if (t && !GENERIC_COMPANY.test(t)) company = t;
    }
  }

  // Location, Posted, Salary from SDUI sticky header ("Company • Location") or metadata lines ("City · 2 weeks ago · ...")
  let location = "";
  let posted: string | undefined;
  let salary: string | undefined;

  const paragraphs = Array.from(root.querySelectorAll("p")).slice(0, 20).filter(p => !isThirdPartyOverlay(p));
  for (const p of paragraphs) {
    const t = clean(p.textContent);
    if (!t || t.length > 220) continue;
    if (t.includes("•")) {
      const meta = parseLinkedInMetaLine(t);
      if (!company && meta.company && !GENERIC_COMPANY.test(meta.company)) company = meta.company;
      if (!location && meta.location) location = meta.location;
      if (!salary && meta.salary) salary = meta.salary;
      if (!posted && meta.posted) posted = meta.posted;
    } else if (t.includes("·")) {
      const parts = t.split(/\s*·\s*/).map(clean).filter(Boolean);
      for (const part of parts) {
        const pm = POSTED_RE.exec(part);
        if (pm) {
          if (!posted) posted = pm[0];
          continue;
        }
        const sal = extractSalaryRange(part);
        if (sal) {
          if (!salary) salary = sal;
          continue;
        }
        if (isLinkedInNoiseLine(part) || isBenefitBadge(part)) continue;
        if (!location && (!company || part.toLowerCase() !== company.toLowerCase())) {
          location = part;
        }
      }
    }
    if (!salary) {
      const sal = extractSalaryRange(t);
      if (sal) salary = sal;
    }
  }

  if (!location) {
    const legacyLoc = root.querySelector(".job-details-jobs-unified-top-card__primary-description-container, .jobs-unified-top-card__bullet, .topcard__flavor--bullet");
    if (legacyLoc && !isThirdPartyOverlay(legacyLoc)) {
      const rawLoc = clean(legacyLoc.textContent);
      if (rawLoc.includes("•") || rawLoc.includes("·")) {
        const meta = parseLinkedInMetaLine(rawLoc);
        location = meta.location || (meta.company && (!company || meta.company.toLowerCase() !== company.toLowerCase()) ? meta.company : "");
        if (!posted && meta.posted) posted = meta.posted;
        if (!salary && meta.salary) salary = meta.salary;
      } else if (rawLoc && !isLinkedInNoiseLine(rawLoc) && !isBenefitBadge(rawLoc) && !POSTED_RE.test(rawLoc) && !extractSalaryRange(rawLoc)) {
        location = rawLoc;
      }
    }
  }

  // Check workplace chips inside the top card if location doesn't mention Remote/Hybrid/On-site yet
  if (location && !/\((?:remote|hybrid|on-site)\)|\b(?:remote|hybrid|on-site)\b/i.test(location)) {
    const wp = extractWorkplaceType(
      paragraphs
        .slice(0, 6)
        .map(p => clean(p.textContent))
        .join(" "),
    );
    if (wp !== "Unknown") location = `${location} (${wp})`;
  } else if (!location) {
    const headerSample = paragraphs.slice(0, 6).map(p => clean(p.textContent)).join(" ");
    const wp = extractWorkplaceType(headerSample);
    if (wp !== "Unknown") location = wp;
  }

  // Description
  let description = "";
  const boxInAbout = about ? about.querySelector('[data-testid="expandable-text-box"]') : null;
  if (boxInAbout) {
    description = extractDescriptionFromElement(boxInAbout);
  }
  if (!description) {
    const boxes = Array.from(root.querySelectorAll('[data-testid="expandable-text-box"]')).filter(b => !isThirdPartyOverlay(b));
    let best = "";
    for (const b of boxes) {
      const candidate = extractDescriptionFromElement(b);
      if (candidate.length > best.length) best = candidate;
    }
    if (best) description = best;
  }
  if (!description) {
    const legacyDesc = root.querySelector('[id="job-details"], .jobs-description__content .jobs-box__html-content, .jobs-description__content, .jobs-box__html-content, .show-more-less-html__markup');
    if (legacyDesc && !isThirdPartyOverlay(legacyDesc)) {
      description = extractDescriptionFromElement(legacyDesc);
    }
  }

  if (!salary && description) {
    salary = extractSalaryRange(description.slice(0, 4000));
  }

  if (!title && !description) return null;
  const url = jobId ? canonicalLinkedInJobUrl(jobId) : "";
  return {
    jobId: jobId ?? "",
    title,
    company,
    location,
    url,
    description,
    ...(salary ? { salary } : {}),
    ...(posted ? { posted } : {}),
  };
}

/** Parse "242 results" or "1,234+ results" inside the left SearchResultsMainContent pane. */
function parseLinkedInBoardTotal(container: Element): number | undefined {
  const els = Array.from(container.querySelectorAll("p, span")).slice(0, 40);
  for (const el of els) {
    const t = clean(el.textContent);
    const m = /^([\d,]{1,9})\+?\s+results?$/i.exec(t);
    if (m?.[1]) {
      const n = Number(m[1].replace(/,/g, ""));
      if (Number.isInteger(n) && n > 0 && n <= 1_000_000) return n;
    }
  }
  return undefined;
}

function buildScrapedJob(
  data: { title: string; company: string; location: string; url: string; snippet: string; salary?: string; posted?: string; description?: string },
  profile?: Partial<UserTargetProfile>,
): ScrapedJob {
  const rateDesc = (data.description ?? data.snippet).slice(0, MAX_RATED_CHARS);
  const relevance = evaluateRelevance({ title: data.title, company: data.company, description: rateDesc, location: data.location }, profile);
  return {
    id: makeCardId(data.title, data.company, data.url),
    title: data.title,
    company: data.company,
    location: data.location,
    url: data.url,
    ...(data.salary ? { salary: data.salary } : {}),
    ...(data.posted ? { posted: data.posted } : {}),
    snippet: data.snippet,
    ...(data.description ? { description: data.description } : {}),
    relevance,
  };
}

function scrapeSduiCards(doc: Document, profile?: Partial<UserTargetProfile>): { jobs: ScrapedJob[]; boardTotal?: number; seenIds: Set<string> } {
  const container = doc.querySelector('[componentkey="SearchResultsMainContent"]');
  const scope: Element | Document = container ?? doc;
  const boardTotal = container ? parseLinkedInBoardTotal(container) : undefined;

  const jobs: ScrapedJob[] = [];
  const seenIds = new Set<string>();
  const buttons = Array.from(scope.querySelectorAll('[role="button"][componentkey]'));

  for (const card of buttons) {
    if (jobs.length >= MAX_LINKEDIN_CARDS) break;
    if (isThirdPartyOverlay(card)) continue;
    const key = attrOf(card, "componentkey");
    const idMatch = /^job-card-component-ref-(\d{5,})$/.exec(key);
    const id = idMatch?.[1] ?? "";
    if (!id || seenIds.has(id)) continue;

    // Collect <p> tags inside the card excluding dismiss/save buttons and injected extensions.
    const ps = Array.from(card.querySelectorAll("p")).filter(p =>
      closestMatch(p, cur => tagOf(cur) === "button") === null && !isThirdPartyOverlay(p)
    );
    if (ps.length === 0) continue;

    const title = cleanLinkedInTitle(ps[0] ?? null);
    if (!title) continue;

    let company = "";
    let location = "";
    let salary: string | undefined;
    let posted: string | undefined;
    const extra: string[] = [];

    for (const p of ps.slice(1)) {
      const t = clean(p.textContent);
      if (!t) continue;
      const sal = extractSalaryRange(t);
      if (sal && !salary) salary = sal;
      const normPosted = t.replace(/\b(ago|now|today|yesterday)(?=\d)/gi, "$1 ");
      const pm = POSTED_RE.exec(normPosted);
      if (pm && !posted) posted = pm[0];

      if (t.includes("•") || t.includes("·")) {
        const meta = parseLinkedInMetaLine(t);
        if (!company && meta.company && !GENERIC_COMPANY.test(meta.company)) company = meta.company;
        if (!location && meta.location) location = meta.location;
        if (!salary && meta.salary) salary = meta.salary;
        if (!posted && meta.posted) posted = meta.posted;
        continue;
      }

      if (isLinkedInNoiseLine(t) || isBenefitBadge(t)) continue;
      if (pm) {
        const remPosted = clean(normPosted.replace(new RegExp(POSTED_RE.source, "gi"), "").replace(/\b(?:posted|reposted|within)\b/gi, "").replace(/[.,/·•-]+/g, " "));
        if (!remPosted || isLinkedInNoiseLine(remPosted)) continue;
      }
      if (sal) {
        const rem = clean(t.replace(sal, "").replace(/\b(?:base|total|compensation|comp|salary|estimated|est\.?)\b/gi, "").replace(/[()[\],/·•-]+/g, " "));
        if (!rem || isLinkedInNoiseLine(rem) || isBenefitBadge(rem)) continue;
      }

      if (!company && !GENERIC_COMPANY.test(t) && !looksLikeLocation(t)) {
        company = t;
      } else if (!location && !sal) {
        location = t;
      } else if (!company && !GENERIC_COMPANY.test(t)) {
        company = t;
      } else {
        extra.push(t);
      }
    }

    if (!location) {
      const wp = extractWorkplaceType(ps.map(p => clean(p.textContent)).join(" "));
      if (wp !== "Unknown") location = wp;
    }

    seenIds.add(id);
    const url = canonicalLinkedInJobUrl(id);
    const snippet = clean([company, location, salary, ...extra].filter(Boolean).join(" · ")).slice(0, MAX_SNIPPET_CHARS);
    jobs.push(buildScrapedJob({ title, company, location, url, salary, posted, snippet }, profile));
  }

  return { jobs, boardTotal, seenIds };
}

function scrapeLegacyCards(doc: Document, base: string, profile?: Partial<UserTargetProfile>): { jobs: ScrapedJob[]; seenIds: Set<string> } {
  const rawCards = Array.from(doc.querySelectorAll("li[data-occludable-job-id], li.jobs-search-results__list-item, [data-job-id], .job-card-container, .base-card"));
  const cardSet = new Set(rawCards);
  const jobs: ScrapedJob[] = [];
  const seenIds = new Set<string>();
  const seenUrls = new Set<string>();

  for (const card of rawCards) {
    if (jobs.length >= MAX_LINKEDIN_CARDS) break;
    if (isThirdPartyOverlay(card)) continue;
    // Skip inner .job-card-container when its outer li[data-occludable-job-id] is already in rawCards.
    const parentCard = closestMatch(
      (card as { parentElement?: Element | null }).parentElement ?? (card as { parent?: Element | null }).parent ?? null,
      cur => cardSet.has(cur),
    );
    if (parentCard) continue;

    const titleEl = card.querySelector(".job-card-list__title--link, .job-card-list__title, .base-search-card__title, a.job-card-container__link");
    const linkEl = card.querySelector('a[href*="/jobs/view/"], a.base-card__full-link') ?? titleEl;
    const rawHref = linkEl ? attrOf(linkEl, "href") : "";

    const rawId =
      linkedInJobId(attrOf(card, "data-occludable-job-id")) ??
      linkedInJobId(attrOf(card, "data-job-id")) ??
      linkedInJobId(attrOf(card, "data-entity-urn")) ??
      linkedInJobId(rawHref) ??
      (/^\d{5,}$/.test(attrOf(card, "data-occludable-job-id").trim()) ? attrOf(card, "data-occludable-job-id").trim() : null) ??
      (/^\d{5,}$/.test(attrOf(card, "data-job-id").trim()) ? attrOf(card, "data-job-id").trim() : null);

    let url = rawId ? canonicalLinkedInJobUrl(rawId) : "";
    if (!url && rawHref) {
      try {
        const u = new URL(rawHref, base);
        if (u.protocol === "http:" || u.protocol === "https:") url = u.href;
      } catch {
        url = "";
      }
    }

    const title = cleanLinkedInTitle(titleEl);
    if (!title || !url) continue;
    if (rawId && seenIds.has(rawId)) continue;
    if (seenUrls.has(url)) continue;
    if (rawId) seenIds.add(rawId);
    seenUrls.add(url);

    const compEl = card.querySelector(".artdeco-entity-lockup__subtitle, .job-card-container__primary-description, .job-card-container__company-name, .base-search-card__subtitle");
    const locEl = card.querySelector(".artdeco-entity-lockup__caption, .job-card-container__metadata-wrapper li, .job-card-container__metadata-item, .job-search-card__location");
    const snippetEl = card.querySelector(".job-card-list__snippet, .base-search-card__metadata");

    let company = clean(compEl?.textContent);
    if (GENERIC_COMPANY.test(company) || isLinkedInNoiseLine(company)) company = "";
    const location = clean(locEl?.textContent);
    const salary = extractSalaryRange(card.textContent ?? "");
    const pm = POSTED_RE.exec(card.textContent ?? "");
    const snippet = clean(snippetEl?.textContent).slice(0, MAX_SNIPPET_CHARS) || clean([company, location, salary].filter(Boolean).join(" · ")).slice(0, MAX_SNIPPET_CHARS);

    jobs.push(buildScrapedJob({ title, company, location, url, salary, ...(pm ? { posted: pm[0] } : {}), snippet }, profile));
  }

  return { jobs, seenIds };
}

const EXCLUDED_LINKEDIN_LINK_PATH = /\/(?:premium|talent\/job-posting-redirect|jobs-tracker|jobs\/preferences|explore-career-insights)(?:\/|$)/i;
const EXCLUDED_LINKEDIN_LINK_TEXT = /^(?:show\s+all|see\s+all|view\s+all|preferences|job\s+tracker|unlock\s+premium|post\s+a\s+(?:free\s+)?job|manage\s+job\s+posts|easy\s+apply|save|dismiss|remote|hybrid|on-site|full-time|part-time|contract|internship|next|previous)$/i;

function scrapeJobsHomeFeed(doc: Document, base: string, profile?: Partial<UserTargetProfile>): { jobs: ScrapedJob[]; seenIds: Set<string> } {
  const anchors = Array.from(doc.querySelectorAll('a[href*="currentJobId="], a[href*="/jobs/view/"]'));
  const jobs: ScrapedJob[] = [];
  const seenIds = new Set<string>();

  for (const a of anchors) {
    if (jobs.length >= MAX_LINKEDIN_CARDS) break;
    if (isThirdPartyOverlay(a) || inCarousel(a)) continue;
    if (closestMatch(a, cur =>
      attrOf(cur, "data-sdui-screen").includes("SemanticJobDetails") ||
      tagOf(cur) === "nav" ||
      tagOf(cur) === "header" ||
      tagOf(cur) === "footer"
    )) continue;

    const rawHref = attrOf(a, "href");
    if (!rawHref) continue;
    let pathname = "";
    try {
      pathname = new URL(rawHref, base).pathname;
    } catch {
      continue;
    }
    if (EXCLUDED_LINKEDIN_LINK_PATH.test(pathname)) continue;

    const id = linkedInJobId(rawHref);
    if (!id || seenIds.has(id)) continue;

    const linkText = clean(a.textContent);
    if (!linkText || linkText.length < 4 || EXCLUDED_LINKEDIN_LINK_TEXT.test(linkText)) continue;

    const ps = Array.from(a.querySelectorAll("p"));
    let title = "";
    let company = "";
    let location = "";
    let salary: string | undefined;
    let posted: string | undefined;

    if (ps.length > 0) {
      title = cleanLinkedInTitle(ps[0] ?? null);
      for (const p of ps.slice(1)) {
        const meta = parseLinkedInMetaLine(p.textContent ?? "");
        if (!company && meta.company && !GENERIC_COMPANY.test(meta.company)) company = meta.company;
        if (!location && meta.location) location = meta.location;
        if (!salary && meta.salary) salary = meta.salary;
        if (!posted && meta.posted) posted = meta.posted;
      }
    } else {
      title = cleanLinkedInTitle(a);
    }

    if (!title || EXCLUDED_LINKEDIN_LINK_TEXT.test(title)) continue;

    // Look at sibling paragraphs inside the immediate card wrapper if company/location are still empty.
    if (!company || !location) {
      const container = closestMatch(
        (a as { parentElement?: Element | null }).parentElement ?? (a as { parent?: Element | null }).parent ?? null,
        cur => tagOf(cur) === "li" || attrOf(cur, "role") === "listitem" || tagOf(cur) === "article" || attrOf(cur, "componentkey") !== "",
      ) ?? ((a as { parentElement?: Element | null }).parentElement ?? (a as { parent?: Element | null }).parent ?? null);
      if (container) {
        const cPs = Array.from(container.querySelectorAll("p")).slice(0, 10);
        for (const p of cPs) {
          if (closestMatch(p, cur => cur === a)) continue;
          const meta = parseLinkedInMetaLine(p.textContent ?? "");
          if (!company && meta.company && !GENERIC_COMPANY.test(meta.company)) company = meta.company;
          if (!location && meta.location) location = meta.location;
          if (!salary && meta.salary) salary = meta.salary;
          if (!posted && meta.posted) posted = meta.posted;
        }
      }
    }

    seenIds.add(id);
    const url = canonicalLinkedInJobUrl(id);
    const snippet = clean([company, location, salary].filter(Boolean).join(" · ")).slice(0, MAX_SNIPPET_CHARS);
    jobs.push(buildScrapedJob({ title, company, location, url, salary, posted, snippet }, profile));
  }

  return { jobs, seenIds };
}

/**
 * Scrape all job cards and the active split-pane detail view from a LinkedIn DOM.
 * Automatically handles SDUI /jobs/search-results/, legacy/guest search pages, /jobs/ Home, and /jobs/view/<id>.
 */
export function scrapeLinkedInPage(
  doc: Document,
  base: string,
  profile?: Partial<UserTargetProfile>,
): { jobs: ScrapedJob[]; boardTotal?: number } {
  const sdui = scrapeSduiCards(doc, profile);
  let jobs = sdui.jobs;
  const boardTotal = sdui.boardTotal;

  if (jobs.length === 0) {
    const legacy = scrapeLegacyCards(doc, base, profile);
    jobs = legacy.jobs;
  }
  if (jobs.length === 0) {
    const home = scrapeJobsHomeFeed(doc, base, profile);
    jobs = home.jobs;
  }

  // Enrich matching card (or emit standalone posting) with the live right-hand / detail-page JD.
  const detail = readLinkedInDetail(doc, base);
  if (detail) {
    const ex = detail.description ? excerpt(detail.description, MAX_SNIPPET) : { text: "", shortened: false };
    const idx = detail.url ? jobs.findIndex(j => j.url === detail.url) : -1;
    if (idx >= 0) {
      const cur = jobs[idx]!;
      const title = detail.title || cur.title;
      const company = detail.company || cur.company;
      const location = !cur.location || cur.location.toLowerCase() === company.toLowerCase()
        ? (detail.location || cur.location)
        : cur.location;
      const salary = cur.salary ?? detail.salary;
      const posted = cur.posted ?? detail.posted;
      const description = ex.text || cur.description;
      const snippet = cur.snippet || (detail.description ? clean(detail.description).slice(0, MAX_SNIPPET_CHARS) : "");
      const rateText = (detail.description || cur.snippet).slice(0, MAX_RATED_CHARS);
      jobs[idx] = {
        ...cur,
        title,
        company,
        location,
        ...(salary ? { salary } : {}),
        ...(posted ? { posted } : {}),
        snippet,
        ...(description ? { description } : {}),
        relevance: evaluateRelevance({ title, company, description: rateText, location }, profile),
      };
    } else if ((jobs.length === 0 || /\/jobs\/view\//i.test(base)) && detail.title && detail.url) {
      const snippet = detail.description ? clean(detail.description).slice(0, MAX_SNIPPET_CHARS) : clean([detail.company, detail.location, detail.salary].filter(Boolean).join(" · ")).slice(0, MAX_SNIPPET_CHARS);
      const standalone = buildScrapedJob(
        {
          title: detail.title,
          company: detail.company,
          location: detail.location,
          url: detail.url,
          salary: detail.salary,
          posted: detail.posted,
          snippet,
          ...(ex.text ? { description: ex.text } : {}),
        },
        profile,
      );
      if (jobs.length > 0 && /\/jobs\/view\//i.test(base)) jobs.unshift(standalone);
      else jobs.push(standalone);
    }
  }

  return { jobs, ...(boardTotal !== undefined ? { boardTotal } : {}) };
}

function isScrollableElement(el: Element): el is HTMLElement {
  const htmlEl = el as HTMLElement;
  return typeof htmlEl.scrollHeight === "number" && typeof htmlEl.clientHeight === "number" && htmlEl.scrollHeight > htmlEl.clientHeight + 20;
}

/** Find LinkedIn's scrollable left-hand results list container (SDUI LazyColumn or legacy list). */
export function findLinkedInScrollContainer(doc: Document): HTMLElement | null {
  const sdui = doc.querySelector('[componentkey="SearchResultsMainContent"]') as HTMLElement | null;
  if (sdui) {
    let cur: Element | null = sdui;
    for (let i = 0; cur && i < 6; i++) {
      const tag = tagOf(cur);
      if (tag === "body" || tag === "html") break;
      if (isScrollableElement(cur)) return cur;
      cur = (cur as { parentElement?: Element | null }).parentElement ?? (cur as { parent?: Element | null }).parent ?? null;
    }
    const nested = Array.from(sdui.querySelectorAll('[data-testid="lazy-column"], [data-component-type="LazyColumn"], div')).slice(0, 50);
    for (const child of nested) {
      if (isScrollableElement(child)) return child;
    }
    return sdui;
  }
  return doc.querySelector(".jobs-search-results-list, .scaffold-layout__list") as HTMLElement | null;
}

/** Locate the clickable card button/link for a numeric LinkedIn job ID inside the results list. */
export function findLinkedInCardButton(doc: Document, jobId: string): HTMLElement | null {
  if (!/^\d{5,}$/.test(jobId)) return null;
  const sduiBtn = doc.querySelector(`[role="button"][componentkey="job-card-component-ref-${jobId}"]`) as HTMLElement | null;
  if (sduiBtn) return sduiBtn;

  const buttons = Array.from(doc.querySelectorAll('[role="button"][componentkey]'));
  for (const b of buttons) {
    if (attrOf(b, "componentkey") === `job-card-component-ref-${jobId}`) return b as HTMLElement;
  }

  const legacy =
    doc.querySelector(`[data-occludable-job-id="${jobId}"] a[href*="/jobs/view/"]`) ??
    doc.querySelector(`[data-job-id="${jobId}"] a[href*="/jobs/view/"]`) ??
    doc.querySelector(`[data-occludable-job-id="${jobId}"]`) ??
    doc.querySelector(`[data-job-id="${jobId}"]`);
  return (legacy as HTMLElement | null) ?? null;
}

/**
 * Find LinkedIn's search-results Next page button while strictly ignoring carousel controls
 * such as the "Company photos" carousel Next button in the detail pane.
 */
export function findLinkedInNextButton(doc: Document): HTMLElement | null {
  const sduiNext = doc.querySelector('button[data-testid="pagination-controls-next-button-visible"]') as HTMLElement | null;
  if (sduiNext) {
    if (!inCarousel(sduiNext) && !isDisabledControl(sduiNext)) return sduiNext;
    // The primary pagination button is explicitly present and disabled -> end of results.
    if (!inCarousel(sduiNext) && isDisabledControl(sduiNext)) return null;
  }

  const legacyNext = doc.querySelector("button.artdeco-pagination__button--next") as HTMLElement | null;
  if (legacyNext && !inCarousel(legacyNext)) {
    return isDisabledControl(legacyNext) ? null : legacyNext;
  }

  // Fallback: page indicator sequence (pagination-indicator-0, pagination-indicator-1, ...)
  const indicators = Array.from(doc.querySelectorAll("button[data-testid]")).filter(el =>
    attrOf(el, "data-testid").startsWith("pagination-indicator-") && !inCarousel(el)
  );
  const currentIdx = indicators.findIndex(el => attrOf(el, "aria-current") === "true");
  if (currentIdx >= 0 && currentIdx + 1 < indicators.length) {
    const nextInd = indicators[currentIdx + 1] as HTMLElement;
    if (!isDisabledControl(nextInd)) return nextInd;
  }

  return null;
}

/** Merge full descriptions/metadata returned by a split-pane capture back into scraped UI cards. */
export function mergeScrapedDescriptions(target: ScrapedJob[], sources: readonly IngestSource[]): void {
  const byUrl = new Map<string, IngestSource>();
  for (const s of sources) {
    const key = s.url.replace(/\/$/, "").toLowerCase();
    if (key) byUrl.set(key, s);
  }
  for (let i = 0; i < target.length; i++) {
    const cur = target[i]!;
    const hit = byUrl.get(cur.url.replace(/\/$/, "").toLowerCase());
    if (!hit) continue;
    target[i] = {
      ...cur,
      company: hit.company || cur.company,
      location: hit.location || cur.location,
      posted: hit.posted ?? cur.posted,
      ...(hit.snippet ? { description: hit.snippet } : {}),
    };
  }
}
