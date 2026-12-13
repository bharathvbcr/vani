// Structured offline profile resolution, compact location normalization, and
// compensation parsing for the Vani browser extension. Pure TypeScript, pure
// ASCII, zero external dependencies, zero top-level side effects.

import { MAX_LIST_ITEMS, basicsValues, listValues } from "./basics";
import type { UserTargetProfile } from "./relevance";
import type { Bank } from "./types";

export type WorkModePreference = "remote_only" | "flexible" | "in_person";

export interface StructuredLocation {
  raw: string;
  city?: string;
  region?: string;
  country?: string;
  tokens: string[];
}

export type SalaryPeriod = "year" | "hour";

export interface StructuredSalary {
  amount: number;
  period: SalaryPeriod;
  currency: string;
}

export interface SalaryBounds {
  min: number;
  max: number;
  period: SalaryPeriod;
  currency: string;
}

export interface ResolvedProfile extends UserTargetProfile {
  titlesFromBank: boolean;
  skillsFromBank: boolean;
  workModePreference: WorkModePreference;
  location?: StructuredLocation;
  salaryFloor?: StructuredSalary;
}

const US = "us";
const STATES =
  "alalabama|akalaska|azarizona|ararkansas|cacalifornia|cocolorado|ctconnecticut|dedelaware|dcdistrict of columbia|" +
  "flflorida|gageorgia|hihawaii|ididaho|ilillinois|inindiana|iaiowa|kskansas|kykentucky|lalouisiana|memaine|" +
  "mdmaryland|mamassachusetts|mimichigan|mnminnesota|msmississippi|momissouri|mtmontana|nenebraska|nvnevada|" +
  "nhnew hampshire|njnew jersey|nmnew mexico|nynew york|ncnorth carolina|ndnorth dakota|ohohio|okoklahoma|ororegon|" +
  "papennsylvania|rirhode island|scsouth carolina|sdsouth dakota|tntennessee|txtexas|ututah|vtvermont|vavirginia|" +
  "wawashington|wvwest virginia|wiwisconsin|wywyoming";
const CITIES =
  "sf,bay area,silicon valley:san francisco:ca|nyc,new york city,manhattan:new york:ny|la:los angeles:ca|" +
  "dc,washington dc:washington:dc|chi:chicago:il|atl:atlanta:ga|phx:phoenix:az|philly:philadelphia:pa|" +
  "sea:seattle:wa|atx:austin:tx|bos:boston:ma|dfw:dallas:tx|hou:houston:tx|ldn:london:uk|blr,bangalore:bengaluru:india";
const COUNTRIES =
  "usa,u s,u s a,united states,united states of america:us|u k,united kingdom,great britain,england:uk|" +
  "ca,can:canada|in,ind:india|de,deu:germany|au,aus:australia|fr:france|nl:netherlands|sg:singapore|ie:ireland|jp:japan";

const dict = <T>(): Record<string, T> => Object.create(null);
const put = <T>(o: Record<string, T>, ks: string, v: T): void => { for (const k of ks.split(",")) o[k] = v; };
type LocTables = [Record<string, string>, Record<string, [string, string?, string?]>, Record<string, string>];
let locCache: LocTables | null = null;
function locTables(): LocTables {
  if (locCache) return locCache;
  const st = dict<string>(), ct = dict<[string, string?, string?]>(), co = dict<string>();
  for (const p of STATES.split("|")) { const c = p.slice(0, 2); st[c] = st[p.slice(2)] = c; }
  for (const e of CITIES.split("|")) {
    const [as, c, t] = e.split(":");
    put(ct, as!, t && st[t] === t ? [c!, t, US] : [c!, undefined, t]);
  }
  for (const e of COUNTRIES.split("|")) { const [as, c] = e.split(":"); co[c!] = c!; put(co, as!, c!); }
  return (locCache = [st, ct, co]);
}

const NOISE = /\([^)]*\)|\b(?:remote(?:ly)?|hybrid|on-?site|in[- ]?(?:office|person)|wfh|telecommute|flexible|worldwide|global|anywhere)\b/g;
const splitLocs = (s: string): string[] => s.slice(0, 480).split(/[;|\n/]|\s+or\s+/i).map(x => x.trim()).filter(Boolean).slice(0, 12);

function parseOneLoc(raw: string): StructuredLocation {
  const [st, ct, co] = locTables();
  const clipped = raw.trim().slice(0, 240);
  const parts = clipped.split(",").map(s => s.toLowerCase().replace(NOISE, " ").replace(/[^a-z0-9]+/g, " ").trim()).filter(Boolean);
  let city: string | undefined, region: string | undefined, country: string | undefined;

  for (let i = 0; i < parts.length; i++) {
    const p = parts[i]!, ac = ct[p];
    if (ac) { city ??= ac[0]; region ??= ac[1]; country ??= ac[2]; continue; }
    const sp = p.lastIndexOf(" "), last = sp > 0 ? p.slice(sp + 1) : "";
    if (last.length === 2 && st[last] === last && !st[p] && !co[p]) {
      const lead = p.slice(0, sp);
      city ??= ct[lead]?.[0] ?? lead; region ??= last; country ??= US; continue;
    }
    const s = st[p], c = co[p];
    if (c && (!s || (i === parts.length - 1 && region))) country ??= c;
    else if (s) {
      if (!i && parts.length > 1 && (p === "new york" || p === "washington")) city = p;
      else if (!region) { region = s; country ??= US; }
    } else if (!city) city = p;
    else if (!region) region = p;
    else country ??= p;
  }
  const tokens: string[] = [];
  for (const v of [city, region, country]) if (v && !tokens.includes(v)) tokens.push(v);
  const out: StructuredLocation = { raw: clipped, tokens };
  if (city) out.city = city;
  if (region) out.region = region;
  if (country) out.country = country;
  return out;
}

/** Normalize a raw location string into structured city, region, country, and canonical tokens. */
export function normalizeLocation(raw: string): StructuredLocation {
  const clipped = raw.trim().slice(0, 240);
  if (!clipped) return { raw: "", tokens: [] };
  const parsed = splitLocs(clipped).map(parseOneLoc);
  const first = parsed[0] ?? { raw: clipped, tokens: [] };
  return parsed.length < 2 ? first : { ...first, raw: clipped, tokens: [...new Set(parsed.flatMap(p => p.tokens))] };
}

/** True when a location value contains at least one geographic token (not empty or pure "Remote"). */
export const hasLocationInfo = (loc?: StructuredLocation | string): boolean =>
  Boolean(loc && (typeof loc === "string" ? normalizeLocation(loc) : loc).tokens.length);

const eq = (x?: string, y?: string): boolean => !x || !y || x === y;

/** Compare a candidate's preferred location against a posting's location (supports multi-office postings). */
export function locationsMatch(preferred?: StructuredLocation | string, jobLocation?: StructuredLocation | string): boolean {
  const a = typeof preferred === "string" ? normalizeLocation(preferred) : preferred;
  if (!a?.tokens.length || !jobLocation) return false;
  return splitLocs(typeof jobLocation === "string" ? jobLocation : jobLocation.raw).some(seg => {
    const b = parseOneLoc(seg);
    return !b.tokens.length ? false
      : a.city && b.city ? a.city === b.city && eq(a.region, b.region) && eq(a.country, b.country)
        : a.region && b.region ? a.region === b.region && eq(a.country, b.country)
          : a.country && b.country && ((!a.city && !a.region) || (!b.city && !b.region)) ? a.country === b.country
            : a.tokens.some(t => b.tokens.includes(t));
  });
}

/** Parse a salary string (range or single amount) into structured min/max bounds, period, and currency. */
export function parseSalaryRange(raw: string): SalaryBounds | undefined {
  const s = raw.trim().slice(0, 120);
  if (!s) return undefined;
  const cm = s.match(/\b(eur|gbp|cad|inr|aud|usd)\b|(c\$|a\$|[\u20ac\u00a3\u20b9$])/i);
  const sym: Record<string, string> = { "\u20ac": "EUR", "\u00a3": "GBP", "\u20b9": "INR", "c$": "CAD", "a$": "AUD" };
  const currency = cm?.[1]?.toUpperCase() ?? sym[cm?.[2]?.toLowerCase() ?? ""] ?? "USD";
  let a = 0, b = 0, sa = false, sb = false;
  for (const m of s.matchAll(/(\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)\s*(k|thousand)?/gi)) {
    const n = Number(m[1]!.replace(/,/g, ""));
    if (!(n > 0)) continue;
    const v = Math.round(m[2] ? n * 1000 : n);
    if (!a) { a = v; sa = Boolean(m[2]); } else { b = v; sb = Boolean(m[2]); break; }
  }
  if (!a) return undefined;
  if (!b) b = a;
  else if (!sa && sb && a < 1000 && b >= 1000) a *= 1000;
  const max = Math.max(a, b);
  const period: SalaryPeriod | undefined = /\b(?:hr|hour|hourly)\b/i.test(s)
    ? "hour"
    : (/\b(?:yr|year|annum|annual(?:ly)?|p\.?a\.?)\b/i.test(s) || max >= 1000 ? "year" : undefined);
  return period ? { min: Math.min(a, b), max, period, currency } : undefined;
}

/** Parse a user's salary expectation into a structured lower-bound floor. */
export const parseSalaryFloor = (raw: string): StructuredSalary | undefined => {
  const b = parseSalaryRange(raw);
  return b ? { amount: b.min, period: b.period, currency: b.currency } : undefined;
};

function scanBank(bank: Bank, canon?: (s: string) => string): [string[], string[], string, Record<string, string>] {
  const v = basicsValues(bank);
  const city = (v.city ?? "").trim(), country = (v.country ?? "").trim();
  const loc = (v["where-youll-work-from"] ?? "").trim()
    || (city && country && !city.toLowerCase().includes(country.toLowerCase()) ? `${city}, ${country}` : (city || country));
  const titles: string[] = [], skills: string[] = [];
  const push = (arr: string[], x: string) => { if (x && !arr.includes(x) && arr.length < MAX_LIST_ITEMS) arr.push(x); };
  const addSkills = (raw: string) => { for (const i of listValues(raw)) push(skills, canon!(i)); };
  if (canon && v.skills) addSkills(v.skills);
  for (const a of Object.values(bank.answers ?? {})) {
    if (!Array.isArray(a?.value)) continue;
    const k = (a.key ?? "").toLowerCase();
    if (/target role|target title|job title|current title|desired position/.test(k)) {
      for (const val of a.value) {
        const t = typeof val === "string" ? val.trim().replace(/\s+/g, " ").toLowerCase() : "";
        if (t.length >= 2 && t.length <= 80) push(titles, t);
      }
    }
    if (canon && /skill|technolog|languages|framework/.test(k)) {
      for (const val of a.value) if (typeof val === "string") addSkills(val);
    }
  }
  return [titles, skills, loc, v];
}

/** Lightweight bank read for job-site search box defaults (avoids pulling location/salary tables into popup.js). */
export function bankSearchProfile(bank: Bank | null): Pick<UserTargetProfile, "targetTitles" | "titlesFromBank" | "preferredLocation"> {
  if (!bank) return { targetTitles: [], titlesFromBank: false };
  const [titles, , preferredLocation] = scanBank(bank);
  return preferredLocation ? { targetTitles: titles, titlesFromBank: titles.length > 0, preferredLocation } : { targetTitles: titles, titlesFromBank: titles.length > 0 };
}

/** Resolve a structured profile from the user's Bank and Basics, falling back to defaults only per unset dimension. */
export function resolveProfileFromBank(
  bank: Bank | null,
  defaults: UserTargetProfile,
  canonicalizeSkill: (skill: string) => string,
  parseSponsorshipFn: (raw: string) => boolean | undefined,
): ResolvedProfile {
  const out: ResolvedProfile = { ...defaults, targetTitles: [...defaults.targetTitles], skills: [...defaults.skills], titlesFromBank: false, skillsFromBank: false, workModePreference: "flexible" };
  if (!bank) return out;
  const [titles, skills, loc, v] = scanBank(bank, canonicalizeSkill);
  const ip = (v["open-to-working-in-person"] ?? "").trim().toLowerCase();
  if (/\b(?:in[- ]?person|(?:in[- ]?)?office|on-?site) only\b/.test(ip)) { out.workModePreference = "in_person"; out.openToRemote = false; }
  else if (/^(?:no|nope|false|never)\b|\b(?:remote only|not open|not willing|prefer remote|only remote)\b/.test(ip)) out.workModePreference = "remote_only";
  const sp = parseSponsorshipFn(v["visa-sponsorship"] ?? "");
  if (sp !== undefined) out.requiresSponsorship = sp;
  if (titles.length) { out.targetTitles = titles; out.titlesFromBank = true; }
  if (skills.length) { out.skills = skills; out.skillsFromBank = true; }
  if (loc) { out.preferredLocation = loc; out.location = normalizeLocation(loc); }
  const floor = parseSalaryFloor(v["salary-expectations"] ?? "");
  if (floor) { out.salaryFloor = floor; out.minSalary = floor.amount; }
  return out;
}
