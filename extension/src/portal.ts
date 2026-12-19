// Application portal & job board detection and adaptive features.
// Identifies ATS vendors (Greenhouse, Lever, Workday, Ashby, Taleo, etc.)
// and job boards (LinkedIn, Indeed, etc.), providing portal-tailored guidance,
// step detection, and form interaction tips.

import { isWorkdaySharedHost, workdaySharedPath } from "./applied";
import { classifyHost, jobSiteOf, matchesDomain } from "./jobsites";

export type PortalId =
  | "greenhouse"
  | "lever"
  | "workday"
  | "ashby"
  | "taleo"
  | "smartrecruiters"
  | "icims"
  | "bamboohr"
  | "rippling"
  | "successfactors"
  | "linkedin"
  | "indeed"
  | "glassdoor"
  | "naukri"
  | "generic_ats"
  | "job_board"
  | "general";

export interface PortalInfo {
  id: PortalId;
  name: string;
  badge: string;
  icon: string;
  isATS: boolean;
  isJobBoard: boolean;
  isMultiStep: boolean;
  stepInfo?: { currentStep: number; totalSteps: number; stepName?: string };
  tips: string[];
}

export interface QueryableDoc {
  querySelector(sel: string): unknown;
  querySelectorAll(sel: string): ArrayLike<unknown>;
}

const MAX_PORTAL_NODES = 2000;
const MAX_PORTAL_DEPTH = 6;
const INTERACTIVE_SEL = 'input, select, textarea, [role="textbox"], [role="combobox"], [role="listbox"], [contenteditable="true"]';
const NON_TEXT_INPUT_TYPES = new Set(["hidden", "submit", "button", "reset", "image"]);

interface PortalNode {
  localName?: string;
  tagName?: string;
  tag?: string;
  shadowRoot?: QueryableDoc | null;
  getAttribute?(name: string): string | null;
  matches?(sel: string): boolean;
}

function isInteractiveControl(el: PortalNode): boolean {
  const tag = (el.localName ?? el.tagName ?? el.tag ?? "").toLowerCase();
  if (tag === "input") {
    const t = (el.getAttribute?.("type") ?? "text").toLowerCase();
    return !NON_TEXT_INPUT_TYPES.has(t);
  }
  return true;
}

/**
 * Bounded light-DOM + open shadow-DOM inspection for application controls.
 * Never called on `unreadSite` domains (step 0 in `detectPortal` returns first).
 */
function scanPortalControls(root: QueryableDoc | null): { interactive: number; hasFile: boolean; hasSubmit: boolean; hasForm: boolean } {
  const stats = { interactive: 0, hasFile: false, hasSubmit: false, hasForm: false };
  if (!root?.querySelectorAll) return stats;
  let scanned = 0;

  const inspectRoot = (r: QueryableDoc, depth: number): void => {
    if (r.querySelector?.("form") !== null) stats.hasForm = true;
    if (r.querySelector?.("input[type=file]") !== null) stats.hasFile = true;
    if (r.querySelector?.("form button[type=submit]") !== null) stats.hasSubmit = true;
    for (const el of Array.from(r.querySelectorAll(INTERACTIVE_SEL)) as PortalNode[]) {
      if (isInteractiveControl(el)) stats.interactive++;
    }
    if (depth >= MAX_PORTAL_DEPTH) return;
    const all = Array.from(r.querySelectorAll("*")) as PortalNode[];
    for (const el of all) {
      if (++scanned > MAX_PORTAL_NODES) return;
      if (el.shadowRoot) inspectRoot(el.shadowRoot, depth + 1);
    }
  };

  inspectRoot(root, 0);
  return stats;
}

/**
 * Whether a Workday page lists postings. A careers site's name is the tenant's own ("UTstaff",
 * "External_Careers"), so a listing is told by what it is not: on myworkdayjobs.com every path
 * that is not one posting (/job/ or /details/, apply steps included) or a login is a listing.
 * Rendered jobTitle anchors mark one anywhere, and other Workday hosts keep the path hints. On the
 * shared host wd{N}.myworkdaysite.com the site's own page, [locale/]recruiting/{tenant}/{site}, is
 * the listing; anything below it (a posting, its apply steps, a login) is not, and a path that names
 * no tenant or site is no board. `path` is lowercased.
 */
function isWorkdayBoard(host: string, path: string, qa: (sel: string) => unknown[]): boolean {
  if (qa("a[data-automation-id='jobTitle']").length > 0) return true;
  if (isWorkdaySharedHost(host)) {
    const segs = path.split("/").filter(Boolean);
    if (segs[0] && /^[a-z]{2}(-[a-z]{2,4})?$/.test(segs[0])) segs.shift();
    return workdaySharedPath(segs)?.rest.length === 0;
  }
  if (!matchesDomain(host, "myworkdayjobs.com")) return path.includes("/search") || path.includes("/jobs");
  return !/\/(job|details|login)(\/|$)/.test(path);
}

export function detectPortal(
  doc?: QueryableDoc | null,
  href?: string,
  /** storeBuild: answer as the Chrome Web Store build does (no scraping): set by tests; the build itself sets VANI_STORE_BUILD. */
  opts?: { storeBuild?: boolean },
): PortalInfo {
  // The store build ships no scraper: no page is a job board to it, and no tip offers Scrape Jobs.
  const store = (typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD) || opts?.storeBuild === true;
  const currentHref = href ?? (typeof location !== "undefined" ? location.href : "https://example.com");
  const currentDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const url = new URL(currentHref, "https://example.com");
  const host = url.hostname.toLowerCase();
  const path = url.pathname.toLowerCase();

  const q = (sel: string): unknown => (currentDoc?.querySelector ? currentDoc.querySelector(sel) : null);
  const qa = (sel: string): unknown[] => (currentDoc?.querySelectorAll ? Array.from(currentDoc.querySelectorAll(sel)) : []);

  // 0. Job sites Vani never reads (jobsites.ts), told by host alone: nothing on the page is read to
  // decide it, and no form or listing check below can claim the page and offer Scrape.
  const site = jobSiteOf(host);
  if (site && !site.readsPages) {
    return {
      id: site.id === "glassdoor" ? "glassdoor" : "naukri",
      name: `${site.name} Jobs`,
      badge: site.name,
      icon: "🔎",
      isATS: false,
      isJobBoard: true,
      isMultiStep: false,
      tips: [
        `${site.name}'s terms forbid automated reading, so Vani does not scrape or crawl its pages.`,
        `Search ${site.name} from the Vani popup's job-site search, then open a job's own apply page to fill it with Vani.`,
      ],
    };
  }

  const hostKind = classifyHost(host);

  // 1. Workday
  if (hostKind === "workday") {
    let stepInfo: PortalInfo["stepInfo"] | undefined;
    // Workday multi-step indicator
    const stepEls = qa("[data-automation-id*='progressStep'], [data-automation-id*='stepItem']") as Array<{
      getAttribute(name: string): string | null;
      classList?: { contains(c: string): boolean };
      textContent?: string | null;
    }>;
    if (stepEls.length > 1) {
      const activeIdx = stepEls.findIndex(el => el.getAttribute("aria-current") === "step" || el.classList?.contains("active") || el.getAttribute("data-automation-id")?.includes("active"));
      stepInfo = {
        currentStep: activeIdx >= 0 ? activeIdx + 1 : 1,
        totalSteps: stepEls.length,
        stepName: stepEls[activeIdx >= 0 ? activeIdx : 0]?.textContent?.trim() || "Application Step",
      };
    }
    return {
      id: "workday",
      name: "Workday ATS",
      badge: "Workday",
      icon: "🏢",
      isATS: true,
      isJobBoard: isWorkdayBoard(host, path, qa),
      isMultiStep: true,
      stepInfo,
      tips: [
        "Workday forms are multi-step: Vani adapts and re-checks every page as you click Next.",
        "Check each section accordion before clicking Continue.",
        "Resume and Experience fields often populate automatically on later steps.",
      ],
    };
  }

  // 2. Greenhouse
  if (
    hostKind === "greenhouse" ||
    (hostKind !== "lever" && q("form#application_form, form#application-form, .application--form, div#app_body, [data-qa='greenhouse-job-board']") !== null) ||
    (qa("script") as Array<{ src?: string }>).some(s => s.src?.includes("greenhouse.io"))
  ) {
    return {
      id: "greenhouse",
      name: "Greenhouse",
      badge: "Greenhouse",
      icon: "🌿",
      isATS: true,
      isJobBoard: Boolean(q("[data-qa='greenhouse-job-board']")) || !q("form#application_form, form#application-form, .application--form, input[type=file]"),
      isMultiStep: false,
      tips: [
        "Single-page form: Fill populates contact, questions, and custom dropdowns at once.",
        "EEOC / Self-identification choices are mapped seamlessly to Greenhouse options.",
      ],
    };
  }

  // 3. Lever
  if (
    hostKind === "lever" ||
    q(".application-form, .lever-job, [data-qa='lever-application']") !== null ||
    (qa("script") as Array<{ src?: string }>).some(s => s.src?.includes("lever.co"))
  ) {
    return {
      id: "lever",
      name: "Lever",
      badge: "Lever",
      icon: "💼",
      isATS: true,
      isJobBoard: path.endsWith("/jobs") || !q("form"),
      isMultiStep: false,
      tips: [
        "Lever uses simple linear forms. URLs for LinkedIn, GitHub, and Portfolio map directly.",
        "Open answers stay blank until a saved answer or a grounded draft can fill them.",
      ],
    };
  }

  // 4. Ashby
  if (
    hostKind === "ashby" ||
    q("[data-ashby-embed], [class*='ashby-application'], .ashby-job-posting-brief, .ashby-job-board-heading") !== null ||
    (qa("script") as Array<{ src?: string }>).some(s => s.src?.includes("ashbyhq.com"))
  ) {
    const isAshbyBoardPath = hostKind === "ashby" && /^\/[^/]+\/?$/.test(path);
    const hasAshbyBoardDom = q(".ashby-job-posting-brief, .ashby-job-posting-brief-list, .ashby-job-board-heading") !== null;
    const isSinglePosting = q(".ashby-job-posting-heading, .ashby-job-posting-description, [class*='ashby-application']") !== null;
    return {
      id: "ashby",
      name: "Ashby",
      badge: "Ashby",
      icon: "⚡",
      isATS: true,
      isJobBoard: !path.includes("/application") && !isSinglePosting && (hasAshbyBoardDom || isAshbyBoardPath || path.includes("/jobs")),
      isMultiStep: false,
      tips: [
        "Ashby uses modern React comboboxes and multi-select pill inputs.",
        "Typeahead options and custom date widgets are supported with simulated keyboard inputs.",
      ],
    };
  }

  // 5. SmartRecruiters
  if (hostKind === "smartrecruiters" || q("[data-smartrecruiters]") !== null) {
    return {
      id: "smartrecruiters",
      name: "SmartRecruiters",
      badge: "SmartRecruiters",
      icon: "🎯",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      tips: [
        "SmartRecruiters splits Personal Info and Experience. Step through each section to auto-fill.",
      ],
    };
  }

  // 6. Taleo / Oracle Cloud
  if (hostKind === "taleo" || q("#taleoContent, [data-taleo]") !== null) {
    return {
      id: "taleo",
      name: "Taleo (Oracle)",
      badge: "Taleo",
      icon: "🏛️",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      tips: [
        "Taleo portals use multiple tabs/steps. Keep Vani's floating panel open to review missed fillings.",
      ],
    };
  }

  // 7. iCIMS
  if (hostKind === "icims" || q("iframe[src*='icims.com']") !== null) {
    return {
      id: "icims",
      name: "iCIMS ATS",
      badge: "iCIMS",
      icon: "📑",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      tips: [
        "iCIMS forms often live inside nested frames; Vani queries each frame and aggregates coverage.",
      ],
    };
  }

  // 8. BambooHR
  if (hostKind === "bamboohr") {
    return {
      id: "bamboohr",
      name: "BambooHR",
      badge: "BambooHR",
      icon: "🎋",
      isATS: true,
      isJobBoard: !q("form"),
      isMultiStep: false,
      tips: ["BambooHR uses clean, straightforward applications. Fill completes them in one go."],
    };
  }

  // 9. Rippling
  if (hostKind === "rippling" || q("[data-rippling]") !== null) {
    return {
      id: "rippling",
      name: "Rippling ATS",
      badge: "Rippling",
      icon: "🌊",
      isATS: true,
      isJobBoard: false,
      isMultiStep: false,
      tips: ["Rippling applications feature dynamic multi-choice questions. Review yellow marks."],
    };
  }

  // 10. SAP SuccessFactors
  const isSuccessFactorsHost = hostKind === "successfactors";
  if (
    isSuccessFactorsHost ||
    q("iframe[src*='successfactors.com'], iframe[src*='successfactors.eu'], iframe[src*='sapsf.com'], iframe[src*='sapsf.eu'], #career_ns, .rcmApplication, [data-successfactors]") !== null
  ) {
    const hasListingLinks = qa("a[href*='career_job_req_id'], a[href*='jobId='], .jobTitle-link").length > 0;
    const hasApplyForm =
      q(".rcmApplication, input[type=file]") !== null ||
      (q("form") !== null && !path.includes("/search") && !hasListingLinks) ||
      path.includes("/apply") ||
      url.searchParams.get("career_ns") === "job_application";
    const isSinglePosting =
      url.searchParams.has("career_job_req_id") ||
      url.searchParams.has("jobId") ||
      path.includes("/job/");
    return {
      id: "successfactors",
      name: "SAP SuccessFactors",
      badge: "SuccessFactors",
      icon: "🏢",
      isATS: true,
      // A single posting is never a board, even when it links to itself or to similar postings.
      isJobBoard: !hasApplyForm && !isSinglePosting && (hasListingLinks || isSuccessFactorsHost),
      isMultiStep: true,
      tips: [
        "SAP SuccessFactors applications span multiple pages and collapsible sections: click Fill on each step as you advance.",
        "Forms inside embedded frames are detected automatically; review required dropdowns and profile fields before clicking Next.",
      ],
    };
  }

  // 11. Major Job Boards
  if (hostKind === "linkedin") {
    return {
      id: "linkedin",
      name: "LinkedIn Jobs",
      badge: "LinkedIn",
      icon: "🔗",
      isATS: q(".jobs-easy-apply-modal, .jobs-apply-form") !== null,
      isJobBoard: !store,
      isMultiStep: q(".jobs-easy-apply-modal") !== null,
      tips: store
        ? ["LinkedIn Easy Apply forms are supported across all multi-step review dialogs."]
        : [
          "Click 'Scrape Jobs' to extract all visible job listings and check real-time relevance.",
          "LinkedIn Easy Apply forms are supported across all multi-step review dialogs.",
        ],
    };
  }

  if (hostKind === "indeed") {
    return {
      id: "indeed",
      name: "Indeed",
      badge: "Indeed",
      icon: "🔍",
      isATS: q(".ia-BasePage, [data-testid='ia-container']") !== null,
      isJobBoard: !store,
      isMultiStep: false,
      tips: store
        ? ["Open an Indeed application form and click Fill to use your saved answers."]
        : ["Use 'Scrape Jobs' on Indeed search pages to rank and filter postings by relevance score."],
    };
  }

  // Generic Job Board vs Form-less SPA / Shadow DOM ATS detection
  const listingLinks = qa("a[href*='/job/'], a[href*='/careers/'], a[href*='/position/'], [class*='job-card'], [class*='job-listing']").length;
  const isLikelyBoard =
    path.includes("/jobs") || path.includes("/careers") || path.includes("/search") || listingLinks >= 3;
  const controls = scanPortalControls(currentDoc);
  const hasAppControls = controls.hasFile || controls.hasSubmit || (controls.interactive >= 3 && listingLinks < 3);

  if (isLikelyBoard && !hasAppControls) {
    return {
      id: "job_board",
      name: "Job Listings Board",
      badge: "Job Board",
      icon: "📋",
      isATS: false,
      isJobBoard: !store,
      isMultiStep: false,
      tips: store
        ? ["Open a posting's application form and click Fill to use your saved answers."]
        : ["Job board detected: Click 'Scrape Jobs' to extract all listings and compute relevance in real-time."],
    };
  }

  // Generic ATS detection (including form-less SPAs and open shadow DOM portals)
  if (controls.interactive >= 3) {
    return {
      id: "generic_ats",
      name: "Career Application",
      badge: "Application",
      icon: "📝",
      isATS: true,
      isJobBoard: false,
      isMultiStep: qa("[class*='step'], [class*='wizard'], [class*='progress']").length > 0,
      tips: [
        "Custom career portal detected: Vani will automatically map form fields, highlight review items, and track missed fillings.",
      ],
    };
  }

  return {
    id: "general",
    name: "Web Page",
    badge: "Web Page",
    icon: "🌐",
    isATS: false,
    isJobBoard: false,
    isMultiStep: false,
    tips: [store
      ? "Vani is ready: open an application form to auto-fill it."
      : "Vani is ready: open an application form to auto-fill or a careers page to scrape listings."],
  };
}
