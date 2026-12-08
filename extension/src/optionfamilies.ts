// Option families: the many ways sites word one choice ("MS", "Master's", "Master of Science"; "ECE", "Electrical and Computer
// Engineering"), so a saved answer in one site's wording takes the one option of the same family on another site. A pick made
// through a family is always inferred (the fill is checked, yellow): the wordings mean the same thing, the options may not.
// One table for every site and every list; match.ts mapChoiceFor reads it, fill.ts drivePrompt searches with its words.
import { normalizeLabel } from "./normalize";

export type Domain = "degree" | "field";

interface Family {
  readonly id: string;
  readonly domain: Domain;
  /** Normalized wordings (normalizeLabel). A field's "<x> engineering" also reads as "engineering <x>" ("Engineering - Electrical"). */
  readonly forms: readonly string[];
  /** Wordings too varied to list: tested against the whole normalized text. */
  readonly patterns?: readonly RegExp[];
  /** Short words a site's search finds the family's options with (a Workday prompt lists nothing until searched). */
  readonly search: readonly string[];
  /** The wider family an option may be when the form offers nothing narrower ("Engineering" for "Biomedical Engineering"). */
  readonly broader?: string;
}

/** Degree levels: MBA, MD and JD are their own, never a master's or a doctorate. */
const DEGREES: readonly Family[] = [
  { id: "mba", domain: "degree", forms: ["mba", "m b a", "emba", "executive mba"], patterns: [/^(master of business administration|masters? in business administration)$/], search: ["MBA", "Business Administration"] },
  { id: "md", domain: "degree", forms: ["md", "m d", "doctor of medicine", "doctorate of medicine"], search: ["Doctor of Medicine"] },
  { id: "jd", domain: "degree", forms: ["jd", "j d", "juris doctor", "juris doctorate"], search: ["Juris"] },
  {
    id: "doctorate", domain: "degree",
    forms: ["phd", "ph d", "dphil", "d phil", "doctor of philosophy", "doctorate", "doctoral", "doctoral degree", "doctorate degree", "doctors degree", "doctor", "doctor of science", "dsc", "d sc", "doctor of engineering", "engd", "eng d", "edd", "ed d"],
    search: ["Doctor", "PhD"],
  },
  {
    id: "master", domain: "degree",
    forms: ["master", "masters", "masters degree", "master degree", "ms", "m s", "ms degree", "msc", "m sc", "ma", "m a", "meng", "m eng", "mtech", "m tech", "mse", "m s e", "msee", "mscs", "mcs", "mca", "mphil", "m phil", "mfa", "mph", "m ed", "mpa", "mpp", "graduate degree masters", "post graduate", "postgraduate", "postgraduate degree"],
    patterns: [/^masters? (of|in) (science|arts|engineering|technology|fine arts|public health|education|computer science|computer applications|information systems|information technology|data science|applied science|professional studies|public policy|public administration|philosophy)( .+)?$/],
    search: ["Master"],
  },
  {
    id: "bachelor", domain: "degree",
    forms: ["bachelor", "bachelors", "bachelors degree", "bachelor degree", "bs", "b s", "bsc", "b sc", "ba", "b a", "btech", "b tech", "be", "b e", "beng", "b eng", "bse", "b s e", "bsee", "bscs", "bca", "bba", "bcom", "b com", "undergraduate", "undergraduate degree", "baccalaureate"],
    patterns: [/^bachelors? (of|in) (science|arts|engineering|technology|fine arts|business administration|computer science|computer applications|commerce|applied science)( .+)?$/],
    search: ["Bachelor"],
  },
  {
    id: "associate", domain: "degree",
    forms: ["associate", "associates", "associates degree", "associate degree", "aa", "a a", "aas", "a a s", "as", "a s"],
    patterns: [/^associates? (of|in) (arts|science|applied science)( .+)?$/],
    search: ["Associate"],
  },
  { id: "highschool", domain: "degree", forms: ["high school", "high school diploma", "high school or equivalent", "high school diploma or equivalent", "ged", "secondary school", "secondary"], search: ["High School"] },
];

const ENG = "engineering";
/** Fields of study. One wording may sit in two families ("ECE" is electrical and computer engineering): it then takes the option that shares the most. */
const FIELDS: readonly Family[] = [
  { id: ENG, domain: "field", forms: ["engineering", "general engineering", "engineering general", "engineering science", "engineering sciences", "engineering and applied science", "engineering and applied sciences"], search: ["Engineering"] },
  {
    id: "electrical", domain: "field", broader: ENG,
    forms: ["electrical engineering", "electrical", "ee", "electrical and electronics engineering", "electrical and electronic engineering", "electrical electronics engineering", "electrical electronic engineering", "eee", "electrical and computer engineering", "ece", "electronics engineering", "electronic engineering", "electronics", "electronics and communication engineering", "electronics and communications engineering", "electronics and communication", "electronics and telecommunication engineering", "electronics and telecommunications engineering", "eecs", "electrical engineering and computer science", "electrical engineering and computer sciences", "electrical and computer systems engineering"],
    search: ["Electrical", "Electronics"],
  },
  {
    id: "computer engineering", domain: "field", broader: ENG,
    forms: ["computer engineering", "ece", "electrical and computer engineering", "computer science and engineering", "cse", "computer systems engineering", "cpe", "compe", "computer and systems engineering", "electrical and computer systems engineering"],
    search: ["Computer Engineering"],
  },
  {
    id: "computer science", domain: "field",
    forms: ["computer science", "cs", "comp sci", "compsci", "computer sciences", "computer science and engineering", "cse", "eecs", "electrical engineering and computer science", "electrical engineering and computer sciences", "computing", "computer and information science", "computer and information sciences", "computer information science", "cis", "informatics", "computer science and information technology"],
    search: ["Computer Science"],
  },
  { id: "software", domain: "field", broader: ENG, forms: ["software engineering", "software development", "software systems"], search: ["Software"] },
  {
    id: "biomedical", domain: "field", broader: ENG,
    forms: ["biomedical engineering", "bme", "bioengineering", "bio engineering", "biological engineering", "biomedical engineering and sciences", "biomedical and biological engineering", "medical engineering"],
    search: ["Biomedical", "Bioengineering"],
  },
  { id: "mechanical", domain: "field", broader: ENG, forms: ["mechanical engineering", "mechanical", "mech", "mechanical and aerospace engineering", "mae", "mechatronics", "mechatronics engineering"], search: ["Mechanical"] },
  { id: "aerospace", domain: "field", broader: ENG, forms: ["aerospace engineering", "aeronautical engineering", "aeronautics and astronautics", "aeronautics", "astronautical engineering", "mechanical and aerospace engineering", "mae", "aerospace"], search: ["Aerospace", "Aeronautical"] },
  { id: "civil", domain: "field", broader: ENG, forms: ["civil engineering", "civil and environmental engineering", "cee", "structural engineering", "civil"], search: ["Civil"] },
  { id: "chemical", domain: "field", broader: ENG, forms: ["chemical engineering", "chemical and biomolecular engineering", "chbe", "chem e", "cheme"], search: ["Chemical Engineering"] },
  { id: "industrial", domain: "field", broader: ENG, forms: ["industrial engineering", "industrial and systems engineering", "ise", "industrial engineering and operations research", "ieor", "operations research", "systems engineering"], search: ["Industrial", "Systems Engineering"] },
  { id: "materials", domain: "field", broader: ENG, forms: ["materials science and engineering", "materials science", "materials engineering", "mse", "material science"], search: ["Materials"] },
  { id: "data science", domain: "field", forms: ["data science", "data sciences", "data analytics", "data science and analytics", "analytics", "business analytics"], search: ["Data Science", "Analytics"] },
  { id: "mathematics", domain: "field", forms: ["mathematics", "math", "maths", "applied mathematics", "applied math", "computational mathematics", "mathematics and computer science"], search: ["Mathematics"] },
  { id: "statistics", domain: "field", forms: ["statistics", "statistical science", "applied statistics", "biostatistics", "statistics and data science"], search: ["Statistics"] },
  { id: "physics", domain: "field", forms: ["physics", "applied physics", "engineering physics"], search: ["Physics"] },
  { id: "information systems", domain: "field", forms: ["information systems", "management information systems", "mis", "information technology", "it", "computer information systems", "information science", "information sciences"], search: ["Information Systems", "Information Technology"] },
  { id: "business", domain: "field", forms: ["business administration", "business", "business management", "management", "commerce"], search: ["Business"] },
  { id: "economics", domain: "field", forms: ["economics", "econ", "applied economics"], search: ["Economics"] },
];

export const FAMILIES: readonly Family[] = [...DEGREES, ...FIELDS];

/** Every form, with a field's "<x> engineering" also as "engineering <x>", mapped to the families that use it. */
const BY_FORM: ReadonlyMap<string, readonly Family[]> = (() => {
  const m = new Map<string, Family[]>();
  const add = (form: string, f: Family): void => { const l = m.get(form) ?? []; if (!l.includes(f)) l.push(f); m.set(form, l); };
  for (const f of FAMILIES) {
    for (const form of f.forms) {
      add(form, f);
      const head = form.match(/^(.+) engineering$/);
      if (f.domain === "field" && head) add(`engineering ${head[1]}`, f);
    }
  }
  return m;
})();

/** Words around a choice that do not change it: "Master's Degree or equivalent", "Electrical Engineering (General)", "Major in Physics". */
const FILLER_TAIL = / (or (foreign )?equivalent|or higher|or above|completed|in progress|program|general|major|degree program)$/;
const FILLER_HEAD = /^(major in|degree in|bachelors in|masters in|ba in|bs in|ma in|ms in) /;

/** The families one short wording names (none for a question or a sentence). A parenthesised abbreviation counts too ("Doctor of Philosophy (Ph.D.)"). */
export function familiesOf(text: string, domain?: Domain): Family[] {
  if (text.length > 100) return [];
  const outside = normalizeLabel(text.replace(/\([^)]*\)/g, " "));
  const inside = [...text.matchAll(/\(([^)]*)\)/g)].map(m => normalizeLabel(m[1]!));
  const out: Family[] = [];
  const take = (f: Family): void => { if ((!domain || f.domain === domain) && !out.includes(f)) out.push(f); };
  for (const raw of [outside, ...inside]) {
    let s = raw;
    for (let i = 0; i < 3 && s !== ""; i++) s = s.replace(FILLER_TAIL, "").replace(FILLER_HEAD, "");
    for (const cand of new Set([raw, s])) {
      if (cand === "") continue;
      for (const f of BY_FORM.get(cand) ?? []) take(f);
      for (const f of FAMILIES) if (f.patterns?.some(re => re.test(cand))) take(f);
    }
    // A field read as a degree's subject: "Master of Science in Electrical Engineering" is a master's and, as a field, electrical.
    const subject = s.match(/^(?:bachelors?|masters?|doctor|associates?)(?: of (?:science|arts|engineering|technology|applied science))? in (.+)$/);
    if (subject) for (const f of BY_FORM.get(subject[1]!) ?? []) if (f.domain === "field") take(f);
  }
  return out;
}

/** The kind of choice a question asks for, by its wording, or null. */
export function questionDomain(question: string): Domain | null {
  const q = normalizeLabel(question);
  if (/\b(field of study|fields of study|major|minor|discipline|area of study|course of study|concentration|specialization|specialisation|program of study|subject)\b/.test(q)) return "field";
  if (/\b(degree|education level|level of education|highest education|highest level of education|qualification)\b/.test(q)) return "degree";
  return null;
}

/**
 * The one option of the saved value's family, or null. Only on a list that is about that kind of choice (two of its options
 * name one, or the question asks for it), so a yes/no about a degree, or one stray "(BE)" in a list of anything else, is never
 * answered from a family. Several options of the family: the one sharing the most families with the value ("ECE" over
 * "Electrical" and "Computer" engineering takes "Electrical and Computer Engineering"); a tie is no answer. None: the wider
 * family the form offers instead ("Engineering" for "Biomedical Engineering").
 */
export function familyOption(value: string, options: readonly string[], question = ""): string | null {
  const asked = questionDomain(question);
  for (const domain of ["degree", "field"] as const) {
    const mine = familiesOf(value, domain);
    if (mine.length === 0) continue;
    const of = options.map(o => familiesOf(o, domain));
    if (of.filter(f => f.length > 0).length < 2 && asked !== domain) continue;
    const best = (want: readonly Family[]): string | null => {
      const ids = new Set(want.map(f => f.id));
      let top = 0;
      let hits: number[] = [];
      of.forEach((fs, i) => {
        const shared = fs.filter(f => ids.has(f.id)).length;
        if (shared === 0) return;
        // Shared over the union: an option that names exactly the value's families beats one that names more or fewer.
        const score = shared / new Set([...ids, ...fs.map(f => f.id)]).size;
        if (score > top) { top = score; hits = [i]; } else if (score === top) hits.push(i);
      });
      const distinct = [...new Set(hits.map(i => normalizeLabel(options[i]!)))];
      return distinct.length === 1 ? options[hits[0]!]! : null;
    };
    const narrow = best(mine);
    if (narrow !== null) return narrow;
    // Only when no option of the value's own families is there at all: an ambiguous narrow list is not settled by a wider one.
    if (of.some(fs => fs.some(f => mine.includes(f)))) return null;
    const wider = FAMILIES.filter(f => mine.some(m => m.broader === f.id));
    if (wider.length > 0) { const w = best(wider); if (w !== null) return w; }
  }
  return null;
}

/** The degree level a wording names, or null: familyOption's degree families, one id. */
export function degreeLevel(text: string): string | null {
  return familiesOf(text, "degree")[0]?.id ?? null;
}

/**
 * Other words to search a list with for a saved value, after the value itself found nothing: its families' search words,
 * at most `max`, never the value again.
 */
export function searchWordsFor(value: string, max = 2): string[] {
  const v = normalizeLabel(value);
  const out: string[] = [];
  for (const f of familiesOf(value)) for (const s of f.search) if (normalizeLabel(s) !== v && !out.includes(s)) out.push(s);
  return out.slice(0, max);
}
