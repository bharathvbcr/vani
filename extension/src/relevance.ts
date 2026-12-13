// OFFLINE ESTIMATE of how well a posting fits, from the page's own text.
// Vani (the Go daemon, internal/jobinsight) is the owner of relevance and fit: when the Mac app
// has a row for the posting, jobrow.ts replaces this score with Vani's and the screen says so.
// This stays because the extension works with no daemon (a page nobody has ingested, the app not
// running), where it is the only reading there is; every use labels it an estimate and speaks
// Vani's fit vocabulary (jobrow.ts FIT_LABELS). Deterministic and local: it compares the posting
// against target roles, skills, work authorization and location/remote preferences.

import { MAX_LIST_ITEMS } from "./basics";
import { FIT_LABELS, type JobRow } from "./jobrow";
import {
  type ResolvedProfile,
  type SalaryBounds,
  type SalaryPeriod,
  type StructuredLocation,
  type StructuredSalary,
  type WorkModePreference,
  hasLocationInfo,
  locationsMatch,
  normalizeLocation,
  parseSalaryFloor,
  parseSalaryRange,
  resolveProfileFromBank,
} from "./profile";
import type { Bank } from "./types";

export {
  type ResolvedProfile,
  type SalaryBounds,
  type SalaryPeriod,
  type StructuredLocation,
  type StructuredSalary,
  type WorkModePreference,
  hasLocationInfo,
  locationsMatch,
  normalizeLocation,
  parseSalaryFloor,
  parseSalaryRange,
};

export type RoleFit =
  | "strong_fit"
  | "partial_fit"
  | "adjacent"
  | "mismatch_seniority"
  | "mismatch_domain";

export interface UserTargetProfile {
  targetTitles: string[];
  skills: string[];
  preferredLocation?: string;
  openToRemote?: boolean;
  requiresSponsorship?: boolean;
  minSalary?: number;
  titlesFromBank?: boolean;
  skillsFromBank?: boolean;
  workModePreference?: WorkModePreference;
  location?: StructuredLocation;
  salaryFloor?: StructuredSalary;
}

export interface RelevanceResult {
  /** "estimate": computed here from page text. "vani": Vani's own row (jobrow.ts applyVaniRow). */
  source: "estimate" | "vani";
  /** Vani's row when source is "vani". */
  vani?: JobRow;
  score: number; // 0..100
  fit: RoleFit;
  fitLabel: string;
  matchedSkills: string[];
  missingSkills: string[];
  dealbreakers: string[];
  highlights: string[];
  salaryRange?: string;
  workplaceType?: "Remote" | "Hybrid" | "On-site" | "Unknown";
}

// Default target profile if none configured in user basics/bank
export const DEFAULT_PROFILE: UserTargetProfile = {
  targetTitles: [
    "software engineer", "backend engineer", "systems engineer", "full stack engineer",
    "infrastructure engineer", "platform engineer", "distributed systems engineer",
    "software developer", "golang engineer", "rust engineer", "staff engineer", "senior engineer",
  ],
  skills: [
    "go", "golang", "rust", "typescript", "javascript", "python", "distributed systems",
    "kubernetes", "docker", "microservices", "sql", "postgresql", "linux", "gcp",
    "aws", "grpc", "graphql", "rest", "ci/cd", "git", "redis",
  ],
  openToRemote: true,
  requiresSponsorship: false,
};

// Common technical skills dictionary for extraction from JD
const SKILL_DICTIONARY: readonly string[] = [
  "go", "golang", "rust", "typescript", "javascript", "python", "c++", "c#", "java",
  "kubernetes", "k8s", "docker", "microservices", "distributed systems", "linux",
  "postgresql", "postgres", "mysql", "mongodb", "redis", "elasticsearch", "kafka",
  "gcp", "google cloud", "aws", "amazon web services", "azure", "terraform",
  "grpc", "graphql", "rest", "api", "protobuf", "ci/cd", "git", "react", "next.js",
  "node.js", "swift", "kotlin", "wasm", "webassembly", "llm", "machine learning",
  "data engineering", "spark", "sql", "nosql", "dynamodb", "system design",
  "restful", "apis",
];

// Spellings that name the same skill. The dictionary lists each spelling, extraction reports the
// canonical one, and a profile's own skills are folded through the same map, so a skill is never
// "matched" under one name and "missing" under another.
const SKILL_ALIASES: ReadonlyMap<string, string> = new Map([
  ["k8s", "kubernetes"],
  ["golang", "go"],
  ["google cloud", "gcp"],
  ["amazon web services", "aws"],
  ["postgres", "postgresql"],
  ["webassembly", "wasm"],
  ["restful", "rest"],
  ["apis", "api"],
]);

/** The canonical name of a skill: aliases fold to one spelling, anything else is lower-cased. */
export function canonicalSkill(skill: string): string {
  const key = skill.trim().toLowerCase();
  return SKILL_ALIASES.get(key) ?? key;
}

// Skills that are also English words are only a skill when the words around them do not read as
// prose: "go above and beyond", "the go-to person", "the rest of the team", "git it done".
// `before`/`after` test the text just outside the match (already normalized, anchored to the match).
const SKILL_VETOES: ReadonlyMap<string, { before?: RegExp; after?: RegExp }> = new Map([
  ["go", {
    before: /(?:^|\s)(?:will|would|can|could|should|must|may|let s|we|you|they)\s+$/,
    after: /^\s*(?:above|beyond|further|ahead|forward|live|out|through|into|to\s+(?:market|the|a|an|our|your|their|his|her|my|each|every|all|any)|the\s+(?:extra|distance|mile|way|whole))\b/,
  }],
  ["rest", {
    before: /(?:^|\s)(?:will|would|can|could|should|must|may|you|we|they)\s+$/,
    after: /^\s*(?:of|assured|day|days|period|stop|room|easy)\b/,
  }],
  ["git", { after: /^\s*(?:it|r)\b/ }],
  // "React to change" is prose, "Migrate to React" and "use React to build" are not: only the verb
  // after a subject or modal, an adverb, or a reaction to something that happens is vetoed.
  ["react", {
    before: /(?:^|\s)(?:will|would|can|could|should|must|may|you|we|they|who)\s+$/,
    after: /^\s*(?:quickly|fast|rapidly|promptly|swiftly|calmly|decisively|appropriately|accordingly|positively|to\s+(?:the\s+)?(?:chang\w*|customer\w*|feedback|incident\w*|events?|market|new|unexpected|emerging|evolving|shifting|pressure|alerts?|requests?|users?))\b/,
  }],
  ["swift", { after: /^\s*(?:response|responses|reply|action|actions|decision|decisions|decisive|resolution|turnaround|delivery|progress|growth|pace|execution|moving|justice)\b/ }],
  ["spark", {
    before: /(?:^|\s)(?:will|would|can|could|should|must|may|to\s+help)\s+$/,
    after: /^\s*(?:joy|innovation|curiosity|interest|creativity|ideas?|conversations?|change|excitement|passion|growth|imagination|debate|discussion)\b/,
  }],
  ["rust", { after: /^\s*(?:belt|proof|resistant|removal|inhibitors?|prevention|stains?|colou?red)\b/ }],
]);

interface CompiledSkill {
  canonical: string;
  pattern: RegExp;
  veto?: { before?: RegExp; after?: RegExp };
}

// Precompile skill dictionary patterns once to eliminate RegExp re-compilation in hot extraction loops.
// "ci/cd", "next.js", and "node.js" lose their punctuation here as they do in the text (see
// normalizeSkillText); a skill with a veto gets a global pattern so every occurrence can be judged,
// not just the first. Using a leading literal space instead of a lookbehind keeps literal-prefix
// scanning fast, while keeping the trailing space as a lookahead lets consecutive identical tokens
// match sequentially during matchAll.
let dictCache: { compiled: readonly CompiledSkill[]; canonical: ReadonlySet<string> } | null = null;
function getDict() {
  if (!dictCache) {
    const compiled = SKILL_DICTIONARY.map(skill => {
      const escaped = skill.toLowerCase().replace(/[/.]/g, "").replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      const veto = SKILL_VETOES.get(skill);
      return { canonical: canonicalSkill(skill), veto, pattern: new RegExp(` ${escaped}(?= )`, veto ? "g" : "") };
    });
    dictCache = { compiled, canonical: new Set(compiled.map(s => s.canonical)) };
  }
  return dictCache;
}

/** Lower-case the text and reduce it to the characters a skill is written with. Slash, hyphen,
 *  and dot forms of CI/CD, "go-to", Next.js, and Node.js are settled first, because the general
 *  pass turns every character outside [a-z0-9#+] into a space so single spaces delimit every token. */
function normalizeSkillText(text: string): string {
  const lowered = text.toLowerCase()
    .replace(/\bci\s*[/-]\s*cd\b/g, "cicd")
    .replace(/\bgo-to\b/g, "goto")
    .replace(/\b(next|node)\.js\b/g, "$1js");
  return ` ${lowered.replace(/[^a-z0-9#+]+/g, " ")} `;
}

function hasUnvetoedMatch(t: string, { pattern, veto }: CompiledSkill): boolean {
  for (const m of t.matchAll(pattern)) {
    const start = m.index + 1;
    const end = start + m[0].length - 1;
    if (veto?.before?.test(t.slice(Math.max(0, start - 16), start))) continue;
    if (veto?.after?.test(t.slice(end, end + 32))) continue;
    return true;
  }
  return false;
}

const customSkillCache = new Map<string, readonly CompiledSkill[]>();

function compileCustomSkills(skills: readonly string[]): readonly CompiledSkill[] {
  const dict = getDict().canonical, custom: string[] = [];
  for (const raw of skills) {
    if (custom.length >= MAX_LIST_ITEMS) break;
    const c = canonicalSkill(raw.slice(0, 80));
    if (c && !dict.has(c) && !custom.includes(c)) custom.push(c);
  }
  if (!custom.length) return [];
  const key = custom.join("\u0000"), hit = customSkillCache.get(key);
  if (hit) return hit;
  const out: CompiledSkill[] = [];
  for (const canonical of custom) {
    const norm = normalizeSkillText(canonical).trim(), veto = SKILL_VETOES.get(canonical);
    if (norm) out.push({ canonical, veto, pattern: new RegExp(` ${norm.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?= )`, veto ? "g" : "") });
  }
  if (customSkillCache.size >= 32) customSkillCache.delete(customSkillCache.keys().next().value!);
  customSkillCache.set(key, out);
  return out;
}

// Checked top to bottom, so a title is read at its highest level ("Senior Director" is a director,
// "Associate Director" is not a junior). Words that are a level only in some collocations carry a
// lookahead: an academic "Associate Professor", "Lead Generation" and a "Postdoctoral Fellow" are
// not levels, while "Engineering Fellow" and a bare "Fellow" are.
export const SENIORITY_LEVELS: readonly { name: string; pattern: RegExp; rank: number }[] = [
  { name: "Director / Executive", pattern: /\b(director|head\s+of|vp|svp|evp|vice\s+president|chief|cto|cio|ceo)\b/i, rank: 5 },
  { name: "Principal / Staff", pattern: /\b(principal|staff|distinguished|architect|(?:engineering|technical|corporate)\s+fellow)\b|^\s*fellow\b/i, rank: 4 },
  { name: "Lead", pattern: /\b(lead(?!\s+(?:gen(?:eration)?|capture|scoring|qualification|nurturing|sourcing|management)\b)|tech lead|team lead)\b/i, rank: 3 },
  { name: "Senior", pattern: /\b(senior|sr\.?|iii|iv)\b/i, rank: 2 },
  { name: "Mid-level", pattern: /\b(mid|intermediate|ii)\b/i, rank: 1 },
  { name: "Junior / Entry", pattern: /\b(junior|jr\.?|associate(?!\s+(?:professor|dean|partner|general|chair|provost)\b)|entry|intern|internship|grad|graduate|level\s+1|level\s+i|engineer\s+i|developer\s+i)\b/i, rank: 0 },
];

/** Detect seniority level from text. */
export function detectSeniority(text: string): { name: string; rank: number } | null {
  for (const level of SENIORITY_LEVELS) {
    if (level.pattern.test(text)) {
      return { name: level.name, rank: level.rank };
    }
  }
  return null;
}

const SPONSOR_TAG = /<\/?[a-z][^<>]{0,100}>/gi;
const SPONSOR_UNSURE = /\b(?:unknown|unsure|not\s+sure|undecided|not\s+yet\s+decided|not\s+applicable|n\/a|prefer\s+not|(?:do\s+not|don't|dont)\s+know)\b|^na$/;
// A negation scoped to the require/need verb, or "no sponsorship (is) required".
const SPONSOR_NEGATED_REQUIREMENT =
  /\b(?:(?:do|does|did|will|would|shall)\s+not|don't|doesn't|won't|wouldn't|never|not)\s+(?:currently\s+|really\s+|ever\s+)?(?:require|need)\b|\bno\s+(?:visa\s+|work\s+)?sponsorship\s+(?:is\s+|will\s+be\s+)?(?:required|needed|necessary)\b|\bnot\s+(?:be\s+)?(?:required|needed)\b/;
const SPONSOR_REQUIRED = /\b(?:require|requires|required|need|needs)\b|\bwithout\s+(?:\w+\s+){0,2}sponsorship\b/;

/**
 * Read a free-text visa-sponsorship answer: true when it says sponsorship is
 * required, false when it says it is not, undefined when it does not say.
 * Order: (a) an unsure answer ("unknown", "I do not know", "not yet decided",
 * "not applicable", "n/a") is undefined; (b) a negation scoped to the
 * require/need verb ("do not require", "no sponsorship needed") is false; (c)
 * a require/need verb or "cannot work without sponsorship" is true, so "no,
 * but I will require it after OPT" is true (a future requirement is still a
 * requirement) and a stray "no" elsewhere does not flip it; (d) otherwise a
 * bare leading no/false is false and yes/true is true; (e) anything else is
 * undefined. The whole-word matches keep "unknown" and "nobody" from being
 * "no". Leading HTML tags and zero-width characters are removed first.
 */
export function parseSponsorship(raw: string): boolean | undefined {
  const s = raw
    .replace(SPONSOR_TAG, " ")
    .replace(/[\u200b-\u200d\u2060\ufeff]/g, "")
    .replace(/[\u2018\u2019]/g, "'")
    .toLowerCase()
    .trim();
  if (!s) return undefined;
  if (SPONSOR_UNSURE.test(s)) return undefined;
  if (SPONSOR_NEGATED_REQUIREMENT.test(s)) return false;
  if (SPONSOR_REQUIRED.test(s)) return true;
  if (/^(?:no|nope|none|false)\b/.test(s)) return false;
  if (/^(?:yes|y|true)\b/.test(s)) return true;
  return undefined;
}

/** Construct a tailored ResolvedProfile dynamically from user's Bank and Basics. */
export function targetProfileFromBank(bank: Bank | null): ResolvedProfile {
  return resolveProfileFromBank(bank, DEFAULT_PROFILE, canonicalSkill, parseSponsorship);
}

const WORKPLACE_MODE = String.raw`(?:hybrid|remote(?:ly)?|on-?site|in-?office|in-?person|work from home|wfh)`;
// "no hybrid", "not a remote", "non-remote", "no hybrid or remote": a mode the posting rules out.
const NEGATED_WORKPLACE_MODE = new RegExp(
  String.raw`\b(?:no|not|non|neither|nor|without|never)[\s-]+(?:(?:a|an|fully|purely|strictly|100%)[\s-]+)*${WORKPLACE_MODE}(?:\s*(?:,|/|or|nor|and)\s*${WORKPLACE_MODE}){0,3}`,
  "g",
);
// "remote work is not available", "not eligible for remote work", "cannot work remotely".
const REMOTE_UNAVAILABLE: readonly RegExp[] = [
  /\b(?:remote(?:ly)?|telework|telecommut\w*)(?: (?:work|working|option|options|arrangements?|opportunities|positions?))? (?:(?:is|are|will be|would be|can't be|cannot be) )?(?:currently )?(?:not (?:be )?(?:available|permitted|allowed|offered|possible|eligible|an option|supported|approved)|unavailable)\b/g,
  /\b(?:not eligible|ineligible|not available|not permitted|not allowed|not open)\s+(?:for|to)\s+(?:work(?:ing)?\s+)?(?:remote|remotely|telework)/g,
  /\b(?:cannot|can't|can not|unable to|not able to|not permitted to|not allowed to) work remotely/g,
];
const HYBRID_SIGNAL = new RegExp([
  String.raw`\b(?:hybrid|flexible work|partially remote|\d\s*days? in office|\d\s*days? on-site)\b`,
  // A capped share of remote time is a hybrid arrangement: "remotely up to 50% of the time".
  String.raw`\bremote(?:ly)?\s+(?:for\s+)?(?:up to|at least|no more than|a maximum of|about|approximately)\s+\d{1,2}\s*%`,
  String.raw`\b(?:up to|at least|no more than|about|approximately)\s+\d{1,2}\s*%\s+(?:of\s+(?:the|your)\s+time\s+)?remote(?:ly)?\b`,
].join("|"));
const REMOTE_SIGNAL = /\b(?:remote(?:ly)?|work from anywhere|wfh|telecommut\w*|telework\w*)\b/;
const STRICT_ONSITE_SIGNAL = /\b(?:strictly (?:on-site|in office)|on-site only|onsite only)\b/;
const RELOCATE_REQUIRED = /\bmust be willing to relocate\b/;
const ONSITE_SIGNAL = /\b(?:on-site|onsite|in-office|in office|in person|in-person|office-based)\b/;

/** Strip negated workplace phrases from lower-cased, apostrophe-normalized text. */
function stripNegatedWorkplaceModes(t: string): { cleaned: string; remoteRuledOut: boolean } {
  // A mode the posting rules out must not count as a mode it offers ("Fully remote (no hybrid)"
  // is remote; "on-site; remote work is not available" is on-site). Ruled-out phrases are removed
  // before the signals below are read, and a ruled-out remote is kept as an on-site signal.
  let cleaned = t;
  let remoteRuledOut = false;
  cleaned = cleaned.replace(NEGATED_WORKPLACE_MODE, m => {
    if (/remote|wfh|work from home/.test(m)) remoteRuledOut = true;
    return " ";
  });
  for (const unavailable of REMOTE_UNAVAILABLE) {
    cleaned = cleaned.replace(unavailable, () => {
      remoteRuledOut = true;
      return " ";
    });
  }
  return { cleaned, remoteRuledOut };
}

/** Extract workplace type (Remote / Hybrid / On-site) from text. */
export function extractWorkplaceType(text: string): "Remote" | "Hybrid" | "On-site" | "Unknown" {
  const { cleaned: t, remoteRuledOut } = stripNegatedWorkplaceModes(text.toLowerCase().replace(/[’‘]/g, "'"));
  // Hybrid first (hybrid postings often contain words like remote and office)
  if (HYBRID_SIGNAL.test(t)) return "Hybrid";
  if (remoteRuledOut || STRICT_ONSITE_SIGNAL.test(t)) return "On-site";
  if (REMOTE_SIGNAL.test(t)) return "Remote";
  if (ONSITE_SIGNAL.test(t)) return "On-site";
  return "Unknown";
}

/** Extract salary range from text, e.g. "$140,000 - $180,000" or "$180K/yr - $240K/yr". */
export function extractSalaryRange(text: string): string | undefined {
  const salaryUnit = String.raw`(?:\s*\/\s*(?:yr|year|annum|hr|hour)\b)?`;
  const salaryBound = String.raw`\$[\d,]+(?:\.\d+)?(?:\s*(?:k|thousand))?${salaryUnit}`;
  const rangeMatch = text.match(new RegExp(`${salaryBound}\\s*(?:-|to|–)\\s*${salaryBound}`, "i"));
  if (rangeMatch) return rangeMatch[0].trim();

  const singleMatch = text.match(/\$[\d,]+(?:\.\d+)?\s*(?:k|thousand)\s*(?:\/|per\s+)?(?:yr|year|annum|hr|hour)?/i)
    ?? text.match(/\$[\d,]+(?:\.\d+)?\s*(?:\/|per\s+)(?:yr|year|annum|hr|hour)/i)
    ?? text.match(/\$(?:[3-9]\d,\d{3}|\d{3},\d{3})(?:\.\d+)?/);
  return singleMatch ? singleMatch[0].trim() : undefined;
}

function matchCompiledSkills(normText: string, skills: readonly CompiledSkill[], found: Set<string>): void {
  for (const skill of skills) {
    if (found.has(skill.canonical)) continue;
    if (skill.veto ? hasUnvetoedMatch(normText, skill) : skill.pattern.test(normText)) {
      found.add(skill.canonical);
    }
  }
}

/** Extract recognized skills mentioned in the job description text. */
export function extractSkills(text: string): string[] {
  const found = new Set<string>();
  matchCompiledSkills(normalizeSkillText(text), getDict().compiled, found);
  return Array.from(found);
}

// A posting that rules out sponsoring the candidate's visa. Every form is negative, so none can
// fire on "we can sponsor" or "visa sponsorship available".
const NEGATION = String.raw`(?:unable|not able|cannot|can ?not|can't|won't|will not|do not|does not|don't|doesn't)(?: (?:to|be|able|currently|presently))*`;
const NO_SPONSORSHIP: readonly RegExp[] = [
  // "no visa sponsorship", "no sponsorship now or in the future"
  /\bno (?:(?:visa|employment|work|h-?1b|immigration|employer|company|current|future)\s+)*sponsorship\b/,
  // "authorized to work in the US without (current or future visa) sponsorship"
  /\bwithout (?:[\w-]+ ){0,4}sponsorship\b/,
  // "unable to sponsor", "will not be able to sponsor", "do not sponsor"
  new RegExp(String.raw`\b${NEGATION} sponsor(?:ing)?\b`),
  // "does not offer H-1B visa sponsorship", "unable to provide visa sponsorship"
  new RegExp(String.raw`\b${NEGATION} (?:provide|offer|support|extend|give|accept)(?: [\w-]+){0,4} sponsorship\b`),
  // "sponsorship is not available", "visa sponsorship is not provided", "sponsorship unavailable"
  /\bsponsorship (?:(?:is|are|will be|would be|can be|could be) )?(?:currently )?(?:not (?:be )?(?:available|provided|offered|supported|possible|permitted)|unavailable)\b/,
  // "sponsorship will not be provided", "sponsorship cannot be offered"
  /\bsponsorship (?:cannot|can't|will not|won't|would not) be\b/,
];

// A posting that requires citizenship. "Must be a U.S. citizen", "U.S. citizenship is required",
// "US citizens only"; a negation just before ("do not need to be a U.S. citizen") is not a requirement.
const US_COUNTRY = String.raw`(?:u\.?s\.?|united states)`;
const CITIZENSHIP_REQUIRED: readonly RegExp[] = [
  /\b(?:us|u\.s\.) citizens? only\b/,
  new RegExp(String.raw`(?<!not )(?<!n't )(?<!no )\b(?:must|need to|required to|has to|have to)\s+(?:be|hold|have|possess)\s+(?:an?\s+)?(?:(?:current|active|valid)\s+)?${US_COUNTRY}\s+citizen(?:ship)?\b`),
  new RegExp(String.raw`\b${US_COUNTRY}\s+citizenship\s+(?:is\s+)?(?:required|mandatory|necessary|a must)\b`),
  new RegExp(String.raw`\brequires?\s+${US_COUNTRY}\s+citizenship\b`),
];

const profileLoc = (p: UserTargetProfile): StructuredLocation | undefined =>
  p.location ?? (p.preferredLocation ? normalizeLocation(p.preferredLocation) : undefined);

/** Check for explicit dealbreakers in the job text. */
export function detectDealbreakers(text: string, profile: UserTargetProfile, jobLocation?: string): string[] {
  const t = text.toLowerCase().replace(/[\u2018\u2019]/g, "'");
  const dealbreakers: string[] = [];

  // Visa sponsorship restrictions
  if (profile.requiresSponsorship) {
    if (NO_SPONSORSHIP.some(re => re.test(t))) {
      dealbreakers.push("Visa sponsorship not available");
    }
    if (
      CITIZENSHIP_REQUIRED.some(re => re.test(t)) ||
      /\b(active secret clearance|top secret)\b/.test(t) ||
      (/\b(security clearance required)\b/.test(t) && !/\b(no|not|without|neither)\s+security clearance required\b/.test(t))
    ) {
      dealbreakers.push("Requires US Citizenship or Security Clearance");
    }
  }

  // Location / Remote restrictions
  const { cleaned, remoteRuledOut } = stripNegatedWorkplaceModes(t);
  const noHybridOrRemote = !HYBRID_SIGNAL.test(cleaned) && !REMOTE_SIGNAL.test(cleaned);
  const strictOnsite = noHybridOrRemote && (remoteRuledOut || STRICT_ONSITE_SIGNAL.test(cleaned) || RELOCATE_REQUIRED.test(cleaned));
  const wm = profile.workModePreference, prefLoc = profileLoc(profile);
  const onsiteBlocked = wm === "remote_only"
    ? (strictOnsite || (noHybridOrRemote && ONSITE_SIGNAL.test(cleaned)))
    : (wm !== "in_person" && profile.openToRemote !== false && strictOnsite && (!hasLocationInfo(prefLoc) || (hasLocationInfo(jobLocation) && !locationsMatch(prefLoc, jobLocation))));
  if (onsiteBlocked) dealbreakers.push("Strictly On-site requirement");

  return dealbreakers;
}

// Titles whose role noun is not engineering work, whatever engineering words surround it.
// ("product" alone is weaker: "Software Engineer, Product" is an engineer, so it is judged last.)
const NON_ENGINEERING_ROLE = /\b(manager|recruiter|recruiting|director|sales|marketing|account|designer)\b/;
const ENGINEERING_TARGET = /\b(engineer|developer|architect|programmer|devops|sre)\b/i;
const TITLE_STOP_WORD = /^(?:a|an|the|of|in|at|to|for|and|or|on|by|as|with|from)$/;

/** Evaluate real-time relevance of a job posting or scraped card. */
export function evaluateRelevance(
  job: { title: string; company?: string; description: string; location?: string },
  customProfile?: Partial<UserTargetProfile>,
): RelevanceResult {
  // A spread would let an explicit `undefined` replace a default, so only defined fields override.
  const profile: UserTargetProfile = { ...DEFAULT_PROFILE };
  for (const [key, value] of Object.entries(customProfile ?? {})) {
    if (value !== undefined) Object.assign(profile, { [key]: value });
  }
  const skillText = `${job.title} ${job.company ?? ""} ${job.description}`;
  const fullText = `${skillText} ${job.location ?? ""}`;
  const titleLower = job.title.toLowerCase();

  // 1. Title & Seniority match
  let titleScore = 0.35; // neutral base
  // Words, not substrings: "engineering" is not "engineer", so a recruiter, director or intern of
  // "software engineering" does not match the target "software engineer".
  const titleWords = (term: string): Set<string> =>
    new Set(term.toLowerCase().replace(/\b(developer|programmer)\b/g, "engineer").split(/[^a-z0-9]+/).filter(Boolean));

  const jobWords = titleWords(titleLower);
  const matchesTarget = (target: string): boolean => {
    const targetWords = [...titleWords(target)].filter(w => w.length >= 2 && !TITLE_STOP_WORD.test(w));
    return targetWords.length > 0 && targetWords.every(w => jobWords.has(w));
  };

  const matchedTargets = profile.targetTitles.filter(matchesTarget);
  const targetsEngineering = profile.targetTitles.some(t => ENGINEERING_TARGET.test(t));
  // A manager, recruiter, director or the like is not the engineer the title's other words name,
  // unless the candidate's own target titles are non-engineering or explicitly ask for that role.
  const nonEngineeringRole = targetsEngineering
    && NON_ENGINEERING_ROLE.test(titleLower)
    && !matchedTargets.some(target => NON_ENGINEERING_ROLE.test(target.toLowerCase()));
  const matchesTargetTitle = matchedTargets.length > 0 && !nonEngineeringRole;

  const jobSeniority = detectSeniority(job.title);
  const targetSeniorities = profile.targetTitles
    .map(detectSeniority)
    .filter((s): s is { name: string; rank: number } => s !== null);

  let seniorityMismatch = false;
  let mismatchedTarget: { name: string; rank: number } | null = null;
  if (jobSeniority && targetSeniorities.length > 0) {
    // If targetTitles already includes a neutral unconstrained title (e.g. "software engineer") that matches,
    // do not penalize seniority unless targetTitles only specifies distinct ranks
    const hasNeutralTargetMatch = profile.targetTitles.some(target => detectSeniority(target) === null && matchesTarget(target));

    if (!hasNeutralTargetMatch) {
      let minDiff = Infinity;
      let closest: { name: string; rank: number } | null = null;
      for (const ts of targetSeniorities) {
        const diff = Math.abs(jobSeniority.rank - ts.rank);
        if (diff < minDiff) {
          minDiff = diff;
          closest = ts;
        }
      }
      if (minDiff >= 2 && closest) {
        seniorityMismatch = true;
        mismatchedTarget = closest;
      }
    }
  }

  if (nonEngineeringRole) {
    titleScore = 0.15;
  } else if (matchesTargetTitle) {
    titleScore = seniorityMismatch ? 0.65 : 0.95;
  } else if (targetsEngineering && /\b(engineer|developer|architect|programmer|scientist)\b/.test(titleLower)) {
    titleScore = seniorityMismatch ? 0.45 : 0.70;
  } else if (targetsEngineering && /\bproduct\b/.test(titleLower)) {
    titleScore = 0.15;
  }

  // 2. Skill match (built-in dictionary + dynamically compiled custom bank skills)
  const normalizedSkillText = normalizeSkillText(skillText);
  const extractedDict = new Set<string>();
  matchCompiledSkills(normalizedSkillText, getDict().compiled, extractedDict);
  const userSkills = new Set(profile.skills.map(canonicalSkill));
  const matchedSet = new Set<string>();
  const missingSkills: string[] = [];

  for (const s of extractedDict) {
    if (userSkills.has(s)) matchedSet.add(s);
    else missingSkills.push(s);
  }
  matchCompiledSkills(normalizedSkillText, compileCustomSkills(profile.skills), matchedSet);
  const matchedSkills = Array.from(matchedSet);

  // Skill overlap curve matching Vani's jobinsight (exponential saturation)
  const targetHits = matchedSkills.length;
  const keywordScale = 3.0;
  const keywordScore = 1 - Math.exp(-targetHits / keywordScale);

  // 3. Workplace & Location
  const workplace = extractWorkplaceType(fullText);
  const prefLoc = profileLoc(profile);
  const locKnown = hasLocationInfo(prefLoc) && hasLocationInfo(job.location);
  const locMatches = locKnown && locationsMatch(prefLoc, job.location);
  const wm = profile.workModePreference;

  let workplaceScore = 0.5;
  if (workplace === "Remote") workplaceScore = wm === "in_person" || !profile.openToRemote ? 0.5 : 1.0;
  else if (workplace === "Hybrid") workplaceScore = wm === "remote_only" ? 0.4 : locKnown ? (locMatches ? 0.9 : 0.4) : 0.7;
  else if (workplace === "On-site") workplaceScore = wm === "remote_only" ? 0.1 : locKnown ? (locMatches ? 1.0 : 0.2) : (profile.openToRemote && !profile.preferredLocation ? 0.3 : 0.8);

  // 4. Dealbreakers & Salary floor check
  const dealbreakers = detectDealbreakers(fullText, profile, job.location);
  const dealbreakerPenalty = dealbreakers.length * 0.35;

  const salary = extractSalaryRange(fullText);
  const ps = salary ? parseSalaryRange(salary) : undefined;
  const floor = profile.salaryFloor ?? (profile.minSalary && profile.minSalary > 0 ? { amount: profile.minSalary, period: "year" as const, currency: "USD" } : undefined);
  const salaryBelowTarget = Boolean(ps && floor && ps.period === floor.period && ps.currency === floor.currency && ps.max < floor.amount);
  const salaryPenalty = salaryBelowTarget ? Math.min(0.20, Math.max(0.10, ((floor!.amount - ps!.max) / floor!.amount) * 0.5)) : 0;

  // 5. Total Relevance calculation: 50% title + 40% skills + 10% workplace - penalties
  const rawScore = (titleScore * 0.50 + keywordScore * 0.40 + workplaceScore * 0.10) - dealbreakerPenalty - salaryPenalty;
  const clamped = Math.max(0, Math.min(1, rawScore));
  const score = Math.round(clamped * 100);

  // Fit categorization
  // Vani's vocabulary (jobview.FitOrder): strong, partial, adjacent and the two mismatches.
  let fit: RoleFit = "adjacent";
  let detail = "";

  if (dealbreakers.length > 0) {
    fit = "mismatch_domain";
    detail = dealbreakers[0]!;
  } else if (titleScore <= 0.20) {
    fit = "mismatch_domain";
  } else if (seniorityMismatch && jobSeniority && mismatchedTarget) {
    fit = "mismatch_seniority";
    detail = `${jobSeniority.name} vs ${mismatchedTarget.name}`;
  } else if (score >= 80) {
    fit = "strong_fit";
  } else if (score >= 45) {
    fit = "partial_fit";
  }
  const fitLabel = detail ? `${FIT_LABELS[fit]}: ${detail}` : FIT_LABELS[fit]!;

  // Highlights
  const highlights: string[] = [];
  if (matchesTargetTitle) highlights.push(`Role title matches "${job.title}"`);
  if (seniorityMismatch && jobSeniority) highlights.push(`Seniority: ${jobSeniority.name}`);
  if (matchedSkills.length > 0) highlights.push(`Mentions ${matchedSkills.slice(0, 4).join(", ")}`);
  if (workplace !== "Unknown") highlights.push(`${workplace} position`);
  if (salary) highlights.push(salaryBelowTarget ? `Salary below target (${salary})` : `Salary: ${salary}`);

  return {
    source: "estimate",
    score,
    fit,
    fitLabel: `${fitLabel} (estimate ${score}%)`,
    matchedSkills,
    missingSkills: missingSkills.slice(0, 6),
    dealbreakers,
    highlights,
    salaryRange: salary,
    workplaceType: workplace,
  };
}

/**
 * An ordering key for a board's rows before any description is read (which rows to fetch details
 * for first). It is not a relevance: only the title speaks to fit, so the location is not fed in as
 * if it were the posting's text, where its words would be read as skills.
 */
export function rankListing(row: { title: string; location?: string }, profile?: Partial<UserTargetProfile>): number {
  return evaluateRelevance({ title: row.title, description: "" }, profile).score;
}
