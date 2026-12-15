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
  pageId?: string;
  tips: string[];
}

type StepEl = { getAttribute(n: string): string | null; textContent?: string | null };

function detectStepInfo(qa: (s: string) => unknown[], q: (s: string) => unknown, path: string): PortalInfo["stepInfo"] | undefined {
  const els = qa("[data-automation-id*='progressStep'],[data-automation-id*='stepItem'],[data-step],.wizard-step,.progress-step,.rcmProgressStep,.iCIMS_ProgressStep,[role='tablist'] [role='tab'],ol.steps>li,ul.steps>li,nav[aria-label*='progress' i] li,nav[aria-label*='step' i] li") as StepEl[];
  if (els.length > 1) {
    const i = Math.max(0, els.findIndex(el =>
      el.getAttribute("aria-current") === "step" || el.getAttribute("aria-selected") === "true" || el.getAttribute("data-active") === "true"
      || /\b(?:active|current|is-active)\b/.test(el.getAttribute("class") || "")
      || el.getAttribute("data-automation-id")?.includes("active")));
    return { currentStep: i + 1, totalSteps: els.length, stepName: els[i]?.textContent?.replace(/\s+/g, " ").trim().slice(0, 80) || `Step ${i + 1}` };
  }
  const pb = q("[role='progressbar'][aria-valuenow][aria-valuemax]") as StepEl | null;
  if (pb) {
    const now = Number(pb.getAttribute("aria-valuenow")), max = Number(pb.getAttribute("aria-valuemax"));
    if (max > 1 && now >= 1 && now <= max) return { currentStep: Math.round(now), totalSteps: Math.round(max), stepName: pb.getAttribute("aria-label")?.trim() || `Step ${Math.round(now)}` };
  }
  const m = /\/(?:step|page|stage)[/-](\d+)(?:\/|$)/.exec(path);
  const n = m ? Number(m[1]) : 0;
  return n >= 1 && n <= 20 ? { currentStep: n, totalSteps: n, stepName: `Step ${n}` } : undefined;
}

function computePageId(portal: PortalId, path: string, step?: PortalInfo["stepInfo"]): string {
  if (step) {
    const slug = (step.stepName ?? "").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "").slice(0, 32);
    return `${portal}:step-${step.currentStep}${slug ? `-${slug}` : ""}`;
  }
  const segs = path.split("/").filter(s => s && !/^(?:[0-9a-f-]{8,}|\d+)$/i.test(s)).slice(-2);
  return `${portal}:${segs.join("/") || "root"}`;
}

export interface QueryableDoc {
  querySelector(sel: string): unknown;
  querySelectorAll(sel: string): ArrayLike<unknown>;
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

  const finalize = (info: PortalInfo): PortalInfo => {
    const stepInfo = info.stepInfo ?? (info.isATS ? detectStepInfo(qa, q, path) : undefined);
    const pageId = computePageId(info.id, path, stepInfo);
    return {
      ...info,
      ...(stepInfo ? { stepInfo, isMultiStep: info.isMultiStep || stepInfo.totalSteps > 1 } : {}),
      pageId,
    };
  };

  // 0. Job sites Vani never reads (jobsites.ts), told by host alone: nothing on the page is read to
  // decide it, and no form or listing check below can claim the page and offer Scrape.
  const site = jobSiteOf(host);
  if (site && !site.readsPages) {
    return finalize({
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
    });
  }

  const hostKind = classifyHost(host);

  // 1. Workday
  if (hostKind === "workday") {
    const stepInfo = detectStepInfo(qa, q, path);
    return finalize({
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
    });
  }

  // 2. Greenhouse
  if (
    hostKind === "greenhouse" ||
    (hostKind !== "lever" && q("form#application_form, form#application-form, .application--form, div#app_body, [data-qa='greenhouse-job-board']") !== null) ||
    (qa("script") as Array<{ src?: string }>).some(s => s.src?.includes("greenhouse.io"))
  ) {
    return finalize({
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
    });
  }

  // 3. Lever
  if (
    hostKind === "lever" ||
    q(".application-form, .lever-job, [data-qa='lever-application']") !== null ||
    (qa("script") as Array<{ src?: string }>).some(s => s.src?.includes("lever.co"))
  ) {
    return finalize({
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
    });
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
    return finalize({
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
    });
  }

  // 5. SmartRecruiters
  if (hostKind === "smartrecruiters" || q("[data-smartrecruiters]") !== null) {
    return finalize({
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
    });
  }

  // 6. Taleo / Oracle Cloud
  if (hostKind === "taleo" || q("#taleoContent, [data-taleo]") !== null) {
    return finalize({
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
    });
  }

  // 7. iCIMS
  if (hostKind === "icims" || q("iframe[src*='icims.com']") !== null) {
    return finalize({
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
    });
  }

  // 8. BambooHR
  if (hostKind === "bamboohr") {
    return finalize({
      id: "bamboohr",
      name: "BambooHR",
      badge: "BambooHR",
      icon: "🎋",
      isATS: true,
      isJobBoard: !q("form"),
      isMultiStep: false,
      tips: ["BambooHR uses clean, straightforward applications. Fill completes them in one go."],
    });
  }

  // 9. Rippling
  if (hostKind === "rippling" || q("[data-rippling]") !== null) {
    return finalize({
      id: "rippling",
      name: "Rippling ATS",
      badge: "Rippling",
      icon: "🌊",
      isATS: true,
      isJobBoard: false,
      isMultiStep: false,
      tips: ["Rippling applications feature dynamic multi-choice questions. Review yellow marks."],
    });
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
    return finalize({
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
    });
  }

  // 11. Major Job Boards
  if (hostKind === "linkedin") {
    return finalize({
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
    });
  }

  if (hostKind === "indeed") {
    return finalize({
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
    });
  }

  // Generic Job Board detection
  const isLikelyBoard =
    path.includes("/jobs") || path.includes("/careers") || path.includes("/search") ||
    qa("a[href*='/job/'], a[href*='/careers/'], a[href*='/position/'], [class*='job-card'], [class*='job-listing']").length >= 3;

  if (isLikelyBoard && !q("input[type=file], form button[type=submit]")) {
    return finalize({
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
    });
  }

  // Generic ATS detection
  const hasForm = q("form") !== null;
  const hasInputs = qa("input, select, textarea").length >= 3;
  if (hasForm && hasInputs) {
    return finalize({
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
    });
  }

  return finalize({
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
  });
}
