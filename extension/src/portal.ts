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

type StepNodeLike = {
  getAttribute(name: string): string | null;
  classList?: { contains(c: string): boolean };
  textContent?: string | null;
};

const GENERIC_STEP_SELECTORS = [
  "[data-automation-id*='progressStep']",
  "[data-automation-id*='stepItem']",
  "[data-test*='progress-step']",
  "[data-test*='step-item']",
  "[data-testid*='progress-step']",
  "[data-testid*='step-item']",
  "[class*='progress-step']",
  "[class*='wizard-step']",
  "[class*='step-item']",
  ".iCIMS_Steps li",
  ".rcmStep",
  ".rcm-step",
  ".step-indicator li",
  ".progress-steps li",
  "[role='progressbar']",
];

const STEP_OF_RE = /\b(?:step|page)\s+(\d{1,2})\s*(?:of|\/)\s*(\d{1,2})\b/i;

function isStepNodeActive(el: StepNodeLike): boolean {
  const ariaCurrent = (el.getAttribute("aria-current") ?? "").toLowerCase();
  if (ariaCurrent === "step" || ariaCurrent === "page" || ariaCurrent === "true") return true;
  if ((el.getAttribute("aria-selected") ?? "").toLowerCase() === "true") return true;
  if ((el.getAttribute("data-active") ?? "").toLowerCase() === "true") return true;
  const autoId = (el.getAttribute("data-automation-id") ?? "").toLowerCase();
  if (autoId.includes("active") || autoId.includes("current")) return true;
  const cls = el.classList;
  if (cls && (cls.contains("active") || cls.contains("current") || cls.contains("is-active") || cls.contains("is-current") || cls.contains("selected"))) {
    return true;
  }
  const clsAttr = (el.getAttribute("class") ?? "").toLowerCase();
  return /(?:^|\s)(?:active|current|is-active|is-current|selected|step-active|step--active)(?:\s|$)/.test(clsAttr);
}

function cleanStepName(raw: string | null | undefined): string | undefined {
  if (!raw) return undefined;
  const t = raw.replace(/\s+/g, " ").trim().slice(0, 80);
  return t.length > 0 ? t : undefined;
}

function extractStepInfo(
  qa: (sel: string) => unknown[],
  q: (sel: string) => unknown,
  extraSelectors: readonly string[] = [],
): PortalInfo["stepInfo"] | undefined {
  const selectors = [...extraSelectors, ...GENERIC_STEP_SELECTORS];
  for (const sel of selectors) {
    if (sel === "[role='progressbar']") continue;
    const els = qa(sel) as StepNodeLike[];
    if (els.length > 1) {
      const activeIdx = els.findIndex(isStepNodeActive);
      const idx = activeIdx >= 0 ? activeIdx : 0;
      return {
        currentStep: idx + 1,
        totalSteps: els.length,
        stepName: cleanStepName(els[idx]?.textContent) ?? "Application Step",
      };
    }
  }

  // ARIA progressbar / HTML <progress> (common on LinkedIn Easy Apply and React wizards)
  const bar = (q("progress[max], [role='progressbar'][aria-valuemax]") ?? q("progress, [role='progressbar']")) as StepNodeLike | null;
  if (bar) {
    const rawNow = bar.getAttribute("aria-valuenow") ?? bar.getAttribute("value");
    const rawMax = bar.getAttribute("aria-valuemax") ?? bar.getAttribute("max");
    const now = rawNow !== null ? Number(rawNow) : NaN;
    const max = rawMax !== null ? Number(rawMax) : NaN;
    const label = cleanStepName(bar.getAttribute("aria-label") ?? bar.getAttribute("aria-valuetext") ?? bar.textContent);
    if (label) {
      const m = STEP_OF_RE.exec(label);
      if (m) {
        const cur = Number(m[1]);
        const tot = Number(m[2]);
        if (cur >= 1 && tot >= cur && tot <= 20) {
          return { currentStep: cur, totalSteps: tot, stepName: label };
        }
      }
    }
    if (Number.isFinite(now) && Number.isFinite(max) && max > 1 && max <= 20 && now >= 1 && now <= max) {
      const heading = q("h1, h2, h3") as StepNodeLike | null;
      return {
        currentStep: Math.round(now),
        totalSteps: Math.round(max),
        stepName: cleanStepName(heading?.textContent) ?? label ?? "Application Step",
      };
    }
    if (Number.isFinite(now) && Number.isFinite(max) && max === 100 && now > 0 && now <= 100) {
      const heading = q("h1, h2, h3") as StepNodeLike | null;
      const stepName = cleanStepName(heading?.textContent) ?? label;
      const m = stepName ? STEP_OF_RE.exec(stepName) : null;
      if (m) {
        const cur = Number(m[1]);
        const tot = Number(m[2]);
        if (cur >= 1 && tot >= cur && tot <= 20) {
          return { currentStep: cur, totalSteps: tot, stepName };
        }
      }
      // Represent percentage progress as bounded step index (e.g. 25% -> step 1/4, 50% -> step 2/4)
      const totalSteps = now === 50 ? 2 : now === 33 || now === 67 ? 3 : 4;
      const currentStep = Math.max(1, Math.min(totalSteps, Math.round((now / 100) * totalSteps)));
      return {
        currentStep,
        totalSteps,
        ...(stepName ? { stepName } : {}),
      };
    }
  }

  // Fallback: explicit "Step X of Y" / "Page X of Y" text in headings or step labels
  const textCandidates = qa("[aria-current='step'], [class*='step'], [class*='progress'], h1, h2, h3") as StepNodeLike[];
  for (const el of textCandidates.slice(0, 24)) {
    const txt = cleanStepName(el.textContent);
    if (!txt) continue;
    const m = STEP_OF_RE.exec(txt);
    if (m) {
      const cur = Number(m[1]);
      const tot = Number(m[2]);
      if (cur >= 1 && tot > 1 && cur <= tot && tot <= 20) {
        return { currentStep: cur, totalSteps: tot, stepName: txt };
      }
    }
  }

  return undefined;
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
    const stepInfo = extractStepInfo(qa, q, ["[data-automation-id*='progressStep'], [data-automation-id*='stepItem']"]);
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
    const stepInfo = extractStepInfo(qa, q, ["[data-test*='step']", ".sr-step", "[class*='step-item']"]);
    return {
      id: "smartrecruiters",
      name: "SmartRecruiters",
      badge: "SmartRecruiters",
      icon: "🎯",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      ...(stepInfo ? { stepInfo } : {}),
      tips: [
        "SmartRecruiters splits Personal Info and Experience. Step through each section to auto-fill.",
      ],
    };
  }

  // 6. Taleo / Oracle Cloud
  if (hostKind === "taleo" || q("#taleoContent, [data-taleo]") !== null) {
    const stepInfo = extractStepInfo(qa, q, [".step", ".wizard-step", "[class*='train-stop']"]);
    return {
      id: "taleo",
      name: "Taleo (Oracle)",
      badge: "Taleo",
      icon: "🏛️",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      ...(stepInfo ? { stepInfo } : {}),
      tips: [
        "Taleo portals use multiple tabs/steps. Keep Vani's floating panel open to review missed fillings.",
      ],
    };
  }

  // 7. iCIMS
  if (hostKind === "icims" || q("iframe[src*='icims.com']") !== null) {
    const stepInfo = extractStepInfo(qa, q, [".iCIMS_Steps li", "[class*='iCIMS_Step']"]);
    return {
      id: "icims",
      name: "iCIMS ATS",
      badge: "iCIMS",
      icon: "📑",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      ...(stepInfo ? { stepInfo } : {}),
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
    const stepInfo = extractStepInfo(qa, q, [".rcmStep", ".rcm-step", "[role='tab']"]);
    return {
      id: "successfactors",
      name: "SAP SuccessFactors",
      badge: "SuccessFactors",
      icon: "🏢",
      isATS: true,
      // A single posting is never a board, even when it links to itself or to similar postings.
      isJobBoard: !hasApplyForm && !isSinglePosting && (hasListingLinks || isSuccessFactorsHost),
      isMultiStep: true,
      ...(stepInfo ? { stepInfo } : {}),
      tips: [
        "SAP SuccessFactors applications span multiple pages and collapsible sections: click Fill on each step as you advance.",
        "Forms inside embedded frames are detected automatically; review required dropdowns and profile fields before clicking Next.",
      ],
    };
  }

  // 11. Major Job Boards
  if (hostKind === "linkedin") {
    const isEasyApply = q(".jobs-easy-apply-modal") !== null;
    const stepInfo = isEasyApply ? extractStepInfo(qa, q, [".jobs-easy-apply-modal progress", ".jobs-easy-apply-modal [role='progressbar']"]) : undefined;
    return {
      id: "linkedin",
      name: "LinkedIn Jobs",
      badge: "LinkedIn",
      icon: "🔗",
      isATS: q(".jobs-easy-apply-modal, .jobs-apply-form") !== null,
      isJobBoard: !store,
      isMultiStep: isEasyApply,
      ...(stepInfo ? { stepInfo } : {}),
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

  // Generic Job Board detection
  const isLikelyBoard =
    path.includes("/jobs") || path.includes("/careers") || path.includes("/search") ||
    qa("a[href*='/job/'], a[href*='/careers/'], a[href*='/position/'], [class*='job-card'], [class*='job-listing']").length >= 3;

  if (isLikelyBoard && !q("input[type=file], form button[type=submit]")) {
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

  // Generic ATS detection
  const hasForm = q("form") !== null;
  const hasInputs = qa("input, select, textarea").length >= 3;
  if (hasForm && hasInputs) {
    const stepInfo = extractStepInfo(qa, q);
    const isMultiStep = Boolean(stepInfo) || qa("[class*='step'], [class*='wizard'], [class*='progress']").length > 0;
    return {
      id: "generic_ats",
      name: "Career Application",
      badge: "Application",
      icon: "📝",
      isATS: true,
      isJobBoard: false,
      isMultiStep,
      ...(stepInfo ? { stepInfo } : {}),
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
