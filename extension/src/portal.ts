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

interface StepNode {
  getAttribute?(name: string): string | null;
  classList?: { contains(c: string): boolean };
  textContent?: string | null;
}

const STEP_TEXT_RE = /\b(?:step|page)\s+(\d+)\s*(?:of|\/)\s*(\d+)\b/i;

function isActiveStepNode(el: StepNode): boolean {
  const ariaCurrent = el.getAttribute?.("aria-current");
  if (ariaCurrent === "step" || ariaCurrent === "true") return true;
  if (el.getAttribute?.("aria-selected") === "true") return true;
  if (el.getAttribute?.("data-active") === "true" || el.getAttribute?.("data-current") === "true") return true;
  if (el.getAttribute?.("data-automation-id")?.includes("active")) return true;
  const cl = el.classList;
  if (cl && (cl.contains("active") || cl.contains("current") || cl.contains("is-active") || cl.contains("is-current") || cl.contains("selected") || cl.contains("activeStep") || cl.contains("iCIMS_ActiveStep") || cl.contains("sapMWizardProgressNavStepActive"))) {
    return true;
  }
  return false;
}

function stepInfoFromNodes(els: StepNode[]): PortalInfo["stepInfo"] | undefined {
  if (els.length <= 1) return undefined;
  const activeIdx = els.findIndex(isActiveStepNode);
  const idx = activeIdx >= 0 ? activeIdx : 0;
  return {
    currentStep: idx + 1,
    totalSteps: els.length,
    stepName: els[idx]?.textContent?.replace(/\s+/g, " ").trim() || "Application Step",
  };
}

function stepInfoFromText(els: StepNode[]): PortalInfo["stepInfo"] | undefined {
  for (const el of els) {
    const label = `${el.getAttribute?.("aria-label") ?? ""} ${el.textContent ?? ""}`.replace(/\s+/g, " ").trim();
    const m = STEP_TEXT_RE.exec(label);
    if (!m) continue;
    const currentStep = parseInt(m[1]!, 10);
    const totalSteps = parseInt(m[2]!, 10);
    if (Number.isInteger(currentStep) && Number.isInteger(totalSteps) && totalSteps > 1 && currentStep >= 1 && currentStep <= totalSteps) {
      return { currentStep, totalSteps, stepName: label.slice(0, 80) };
    }
  }
  return undefined;
}

function stepInfoFromProgress(els: StepNode[]): PortalInfo["stepInfo"] | undefined {
  for (const el of els) {
    const rawVal = el.getAttribute?.("value") ?? el.getAttribute?.("aria-valuenow");
    const rawMax = el.getAttribute?.("max") ?? el.getAttribute?.("aria-valuemax");
    const val = rawVal !== null && rawVal !== undefined ? Number(rawVal) : NaN;
    const max = rawMax !== null && rawMax !== undefined ? Number(rawMax) : NaN;
    if (!Number.isFinite(val) || !Number.isFinite(max) || max <= 0) continue;
    // Discrete step progress bar (e.g. value=2, max=4)
    if (Number.isInteger(val) && Number.isInteger(max) && max > 1 && max <= 20 && val >= 1 && val <= max) {
      return { currentStep: val, totalSteps: max, stepName: el.getAttribute?.("aria-label")?.trim() || `Step ${val} of ${max}` };
    }
  }
  return undefined;
}

function extractStepInfo(qa: (sel: string) => unknown[], selectors: readonly string[]): PortalInfo["stepInfo"] | undefined {
  for (const sel of selectors) {
    const nodes = qa(sel) as StepNode[];
    const fromList = stepInfoFromNodes(nodes);
    if (fromList) return fromList;
  }
  const textCandidates = qa("[aria-label*='Step'], [aria-label*='step'], [class*='step'], [class*='progress'], [role='progressbar'], progress") as StepNode[];
  const fromText = stepInfoFromText(textCandidates);
  if (fromText) return fromText;
  const fromProgress = stepInfoFromProgress(qa("progress, [role='progressbar']") as StepNode[]);
  if (fromProgress) return fromProgress;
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

const MAX_STEP_NODES = 32;

interface StepElementLike {
  getAttribute?(name: string): string | null;
  classList?: { contains(c: string): boolean };
  textContent?: string | null;
  value?: number;
  max?: number;
}

const STEP_OF_RE = /\bstep\s+(\d{1,2})\s*(?:of|\/)\s*(\d{1,2})\b/i;
const STEP_ONLY_RE = /\bstep\s+(\d{1,2})\b/i;

function clipStepName(raw: string | null | undefined, fallback = "Application Step"): string {
  const clean = (raw ?? "").replace(/\s+/g, " ").trim().slice(0, 80);
  return clean || fallback;
}

function isStepActive(el: StepElementLike): boolean {
  const ariaCurrent = el.getAttribute?.("aria-current");
  if (ariaCurrent === "step" || ariaCurrent === "true" || ariaCurrent === "page") return true;
  if (el.getAttribute?.("aria-selected") === "true") return true;
  if (el.classList?.contains("active") || el.classList?.contains("current") || el.classList?.contains("is-active") || el.classList?.contains("activeStep") || el.classList?.contains("iCIMS_ActiveStep") || el.classList?.contains("sapMWizardProgressNavStepActive")) return true;
  const autoId = el.getAttribute?.("data-automation-id") ?? "";
  if (autoId.includes("active") || autoId.includes("current")) return true;
  const cls = el.getAttribute?.("class") ?? "";
  return /\b(?:active|current|is-active|is-current|selected|activeStep|iCIMS_ActiveStep|sapMWizardProgressNavStepActive)\b/i.test(cls);
}

function parseStepText(text: string): PortalInfo["stepInfo"] | undefined {
  const clean = text.replace(/\s+/g, " ").trim();
  if (!clean) return undefined;
  const ofMatch = STEP_OF_RE.exec(clean);
  if (ofMatch) {
    const cur = Number(ofMatch[1]);
    const tot = Number(ofMatch[2]);
    if (cur >= 1 && tot >= cur && tot <= 20) {
      return { currentStep: cur, totalSteps: tot, stepName: clipStepName(clean) };
    }
  }
  const onlyMatch = STEP_ONLY_RE.exec(clean);
  if (onlyMatch) {
    const cur = Number(onlyMatch[1]);
    if (cur >= 1 && cur <= 20) {
      return { currentStep: cur, totalSteps: Math.max(cur, 2), stepName: clipStepName(clean) };
    }
  }
  return undefined;
}

function extractStepInfo(
  qa: (sel: string) => unknown[],
  q: (sel: string) => unknown,
  portalSelector?: string,
): PortalInfo["stepInfo"] | undefined {
  const selectors = [
    ...(portalSelector ? [portalSelector] : []),
    "[data-automation-id*='progressStep'], [data-automation-id*='stepItem'], [class*='progress-step'], [class*='step-item'], [class*='wizard-step'], [class*='stepper-step'], [data-step]",
  ];
  for (const sel of selectors) {
    const raw = qa(sel).slice(0, MAX_STEP_NODES) as StepElementLike[];
    if (raw.length > 1) {
      const activeIdx = raw.findIndex(isStepActive);
      const idx = activeIdx >= 0 ? activeIdx : 0;
      return {
        currentStep: idx + 1,
        totalSteps: raw.length,
        stepName: clipStepName(raw[idx]?.textContent),
      };
    }
  }

  // Standard ARIA current step (e.g. a single marked active step or sibling list)
  const ariaCurrent = q("[aria-current='step']") as StepElementLike | null;
  if (ariaCurrent) {
    const parsed = parseStepText(ariaCurrent.textContent ?? ariaCurrent.getAttribute?.("aria-label") ?? "");
    if (parsed) return parsed;
    return {
      currentStep: 1,
      totalSteps: 2,
      stepName: clipStepName(ariaCurrent.textContent ?? ariaCurrent.getAttribute?.("aria-label")),
    };
  }

  // Progress bar with numeric step or ARIA valuetext
  const bars = qa("[role='progressbar'], progress").slice(0, 8) as StepElementLike[];
  for (const bar of bars) {
    const vt = bar.getAttribute?.("aria-valuetext") ?? bar.getAttribute?.("aria-label") ?? "";
    const fromText = parseStepText(vt);
    if (fromText) return fromText;
    const nowRaw = bar.getAttribute?.("aria-valuenow") ?? bar.getAttribute?.("value");
    const maxRaw = bar.getAttribute?.("aria-valuemax") ?? bar.getAttribute?.("max");
    const now = nowRaw !== null && nowRaw !== undefined ? Number(nowRaw) : Number(bar.value);
    const max = maxRaw !== null && maxRaw !== undefined ? Number(maxRaw) : Number(bar.max);
    if (Number.isFinite(now) && Number.isFinite(max) && now >= 1 && max >= now && max <= 20) {
      return {
        currentStep: Math.round(now),
        totalSteps: Math.round(max),
        stepName: clipStepName(vt || bar.textContent, `Step ${Math.round(now)}`),
      };
    }
  }

  // Heading / title fallback (e.g. "Apply for Engineer - Step 2" or "(Step 2)")
  const headings = qa("h1, h2, title, [class*='step-title'], [class*='step-header']").slice(0, 12) as StepElementLike[];
  for (const h of headings) {
    const parsed = parseStepText(h.textContent ?? "");
    if (parsed) return parsed;
  }

  return undefined;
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
    const stepInfo = extractStepInfo(qa, q, "[data-automation-id*='progressStep'], [data-automation-id*='stepItem']");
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
        "Workday forms are multi-step: click Fill & Continue to fill and advance automatically until a halt condition or the final Submit step.",
        "Vani never clicks final Submit automatically; review the final page and submit manually.",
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
    const stepInfo = extractStepInfo(qa, q, "[data-test*='step'], .sr-step, [class*='stepper-step'], .step-indicator-item");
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
    const stepInfo = extractStepInfo(qa, q, "[id*='stepItem'], [class*='train-stop'], .taleo-step");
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
    const stepInfo = extractStepInfo(qa, q, ".iCIMS_Step, .iCIMS_ProgressStep, [class*='iCIMS_Step']");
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
    const stepInfo = extractStepInfo(qa, q, ".rcmStep, .rcmProgressStep, .sapMWizardStepTitle, [class*='sapMWizardStep']");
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
    const isEasyApply = q(".jobs-easy-apply-modal, .jobs-apply-form") !== null;
    const stepInfo = isEasyApply ? extractStepInfo(qa, q, ".jobs-easy-apply-modal [aria-current='step'], .artdeco-completeness-meter-linear") : undefined;
    return {
      id: "linkedin",
      name: "LinkedIn Jobs",
      badge: "LinkedIn",
      icon: "🔗",
      isATS: isEasyApply,
      isJobBoard: !store,
      isMultiStep: q(".jobs-easy-apply-modal") !== null || stepInfo !== undefined,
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
    return {
      id: "generic_ats",
      name: "Career Application",
      badge: "Application",
      icon: "📝",
      isATS: true,
      isJobBoard: false,
      isMultiStep: stepInfo !== undefined || qa("[class*='step'], [class*='wizard'], [class*='progress'], [aria-current='step']").length > 0,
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
