import { describe, expect, test } from "bun:test";
import type { Answer, Bank, FieldInfo, Match } from "../src/types";
import { emptyBank } from "../src/types";
import {
  FIELDTRIAGE_GUARD, LIKELY_COS, MAX_OPTION_ASKS, MAX_PAGE_LABELS, OPTION_MARGIN, OPTION_MIN_COS, type SimilarRequest, alternativeOf, emptyReport,
  matchAll, optionPicker, parseSimilar, pickOption, settleBySimilarity, similarAllowed, similarLine,
} from "../src/similar";
import { MAX_SIMILAR_TEXTS } from "../src/messages";
import { mergeCapture } from "../src/bank";

function answer(key: string, value: string[], p: Partial<Answer> = {}): Answer {
  return { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-01T00:00:00.000Z", review: false, ...p };
}

interface R { info: FieldInfo; manual: string; id: string }
function field(id: string, label: string, p: Partial<FieldInfo> = {}, manual = ""): R {
  return { id, manual, info: { kind: "text", label, name: id, autocomplete: "", automationId: "", options: [], required: false, value: [], ...p } };
}

function bankOf(...as: Answer[]): Bank {
  const b = emptyBank();
  for (const a of as) b.answers[a.key] = a;
  return b;
}

/**
 * A host that knows some cosines: `scores` maps "first|second" (texts as sent) to a cosine, everything else is far apart.
 * It answers like the Mac app: pairs across the split at or above min_cos, "likely" at LIKELY_COS and up.
 */
function host(scores: Record<string, number>, seen: SimilarRequest[] = []) {
  return async (req: SimilarRequest): Promise<unknown> => {
    seen.push(req);
    const pairs: Array<{ a: number; b: number; cos: number; tier: string }> = [];
    for (let a = 0; a < req.split; a++) {
      for (let b = req.split; b < req.texts.length; b++) {
        const cos = scores[`${req.texts[a]}|${req.texts[b]}`] ?? 0.5;
        if (cos >= req.minCos) pairs.push({ a, b, cos, tier: cos >= LIKELY_COS ? "likely" : "possible" });
      }
    }
    return { available: true, split: req.split, private: req.private, pairs };
  };
}

const HOST = "jobs.example.com";

describe("parseSimilar", () => {
  const req: SimilarRequest = { texts: ["a", "b", "c"], split: 1, private: true, minCos: 0 };
  const ok = { available: true, split: 1, private: true, pairs: [{ a: 0, b: 1, cos: 0.9, tier: "possible" }, { a: 0, b: 2, cos: 0.97, tier: "likely" }] };
  test("a reply for this request is available, with its pairs", () => {
    expect(parseSimilar(ok, req)).toEqual({ state: "available", pairs: ok.pairs as never });
  });
  test("every other shape is down, with a reason, never 'no pairs' and never a throw", () => {
    const bad: unknown[] = [
      null, undefined, 3, "x", [], { error: "unknown op", code: "bad_request" }, { available: false, reason: "no snapshot" }, { available: "true" },
      { ...ok, split: 2 }, { ...ok, split: undefined }, { ...ok, private: false }, { ...ok, private: undefined }, { ...ok, pairs: undefined },
      { ...ok, pairs: [{ a: 1, b: 2, cos: 0.9, tier: "possible" }] }, { ...ok, pairs: [{ a: 0, b: 3, cos: 0.9, tier: "possible" }] },
      { ...ok, pairs: [{ a: 0, b: 0, cos: 0.9, tier: "possible" }] }, { ...ok, pairs: [{ a: 0.5, b: 1, cos: 0.9, tier: "possible" }] },
      { ...ok, pairs: [{ a: 0, b: 1, cos: Number.NaN, tier: "possible" }] }, { ...ok, pairs: [{ a: 0, b: 1, cos: 1.2, tier: "possible" }] },
      { ...ok, pairs: [{ a: 0, b: 1, cos: 0.9, tier: "same" }] }, { ...ok, pairs: ["x"] },
      { ...ok, pairs: Array.from({ length: 5001 }, () => ({ a: 0, b: 1, cos: 0.9, tier: "possible" })) },
    ];
    for (const x of bad) {
      const r = parseSimilar(x, req);
      expect(r.state).toBe("down");
      if (r.state === "down") expect(r.reason.length).toBeGreaterThan(0);
    }
    const long = parseSimilar({ available: false, reason: "r".repeat(1000) }, req);
    expect(long.state === "down" && long.reason.length).toBe(200);
    // A label request needs no privacy echo.
    expect(parseSimilar({ ...ok, private: undefined }, { ...req, private: false }).state).toBe("available");
  });
});

describe("pickOption: the cutoffs", () => {
  const pairs = (cos: number[]) => cos.map((c, i) => ({ a: 0, b: i + 1, cos: c, tier: "possible" as const }));
  test("the best option needs OPTION_MIN_COS and a lead of OPTION_MARGIN over the second", () => {
    expect(pickOption(pairs([0.9, 0.8]), 2)).toBe(0);
    expect(pickOption(pairs([0.8, 0.9]), 2)).toBe(1);
    expect(pickOption(pairs([OPTION_MIN_COS, OPTION_MIN_COS - OPTION_MARGIN]), 2)).toBe(0);
    expect(pickOption(pairs([OPTION_MIN_COS - 0.001, 0.1]), 2)).toBeNull();
    expect(pickOption(pairs([0.95, 0.95 - OPTION_MARGIN + 0.001]), 2)).toBeNull();
    expect(pickOption(pairs([0.95, 0.95]), 2)).toBeNull();
  });
  test("fewer than two options, or no pairs, picks nothing", () => {
    expect(pickOption(pairs([0.99]), 1)).toBeNull();
    expect(pickOption([], 3)).toBeNull();
  });
  test("a missing option scores as unrelated, so one far ahead of it still counts", () => {
    expect(pickOption([{ a: 0, b: 2, cos: 0.93, tier: "possible" }], 3)).toBe(1);
  });
});

describe("the option fixture (real cosines, synthetic values): the rule picks no wrong option", async () => {
  const fx = await Bun.file(new URL("./vectors/option-picks.json", import.meta.url)).json() as {
    min_cos: number;
    margin: number;
    cases: Array<{ value: string; options: string[]; want: string | null; cos: number[] }>;
    holdout_cases: Array<{ value: string; options: string[]; want: string | null; cos: number[] }>;
  };
  test("the fixture's cutoffs are the code's", () => {
    expect([fx.min_cos, fx.margin]).toEqual([OPTION_MIN_COS, OPTION_MARGIN]);
  });
  test("replayed through pickOption: 0 wrong, and the count of right picks is recorded", () => {
    let right = 0, wrong = 0;
    for (const c of fx.cases) {
      const i = pickOption(c.cos.map((cos, j) => ({ a: 0, b: j + 1, cos, tier: "possible" as const })), c.options.length);
      if (i === null) continue;
      if (c.options[i] === c.want) right++; else wrong++;
    }
    expect(wrong).toBe(0);
    expect(right).toBe(21);
  });
  test("holdout_cases split has unseen cases and 0 wrong picks through pickOption", () => {
    expect(fx.holdout_cases.length).toBeGreaterThanOrEqual(10);
    const calKeys = new Set(fx.cases.map(c => `${c.value}\0${c.options.join("|")}`));
    let right = 0, wrong = 0;
    for (const c of fx.holdout_cases) {
      expect(calKeys.has(`${c.value}\0${c.options.join("|")}`)).toBe(false);
      expect(c.cos.length).toBe(c.options.length);
      const i = pickOption(c.cos.map((cos, j) => ({ a: 0, b: j + 1, cos, tier: "possible" as const })), c.options.length);
      if (i === null) continue;
      if (c.options[i] === c.want) right++; else wrong++;
    }
    expect(wrong).toBe(0);
    expect(right).toBeGreaterThanOrEqual(8);
  });
});

describe("similarAllowed: what never reaches an embedding", () => {
  test("legal, self-identification, contact basics, essays, files and passwords are refused", () => {
    for (const [label, p] of [
      ["Are you legally authorized to work in the United States?", {}], ["Will you now or in the future require sponsorship?", {}],
      ["Citizenship Status", {}], ["Active Security Clearance(s)", {}], ["Do you agree to the arbitration agreement?", {}],
      ["Gender", {}], ["Are you Hispanic/Latino?", {}], ["Veteran Status", {}], ["Active Vet", { kind: "checkbox", name: "icims_f_Active_Vet" }], ["Not A Vet", { kind: "checkbox" }], ["Please identify your race", {}],
      ["Email", {}], ["Phone", {}], ["City", {}], ["LinkedIn Profile", {}], ["First Name", {}],
      ["Why do you want to work here?", { kind: "textarea" }], ["Resume", { kind: "file" }], ["Password", { kind: "password" }], ["", {}],
      // fieldtriage's guard words, and screening questions beyond them
      ["Will you require H-1B transfer support?", {}], ["Do you need a green card?", {}], ["Do you hold an active TS/SCI?", {}],
      ["Are you a U.S. person under EAR?", {}], ["Do you need OPT/CPT?", {}], ["Are you 18 years or older?", {}], ["Have you ever been terminated?", {}],
      // personal wording, residence wording, personal shape, and birthday
      ["Street Address", {}], ["ZIP Code", {}], ["Where do you currently live?", {}], ["Hometown", {}],
      ["Reach me at ada@example.com", {}], ["Birthday", {}], ["Birth day", {}],
      ["Line 1", { name: "streetAddress" }], ["Line 1", { autocomplete: "postal-code" }],
    ] as Array<[string, Partial<FieldInfo>]>) {
      expect([label, similarAllowed(field("x", label, p).info)]).toEqual([label, false]);
    }
  });
  test("an ordinary question is allowed", () => {
    for (const label of ["Degree", "How did you hear about this job?", "Discipline", "Years of experience with Rust", "Vetting process", "Velvet", "Vetted by"]) expect(similarAllowed(field("x", label).info)).toBe(true);
  });
});

describe("new questions: one saved answer that reads alike fills, yellow, saying so", () => {
  const degree = () => answer("degree type", ["Master's"], { labels: ["degree type"] });
  const school = () => answer("school or university", ["Example State University"], { labels: ["school or university"] });

  test("a unique 'likely' answer fills through the walk, yellow, with the wording in the note; the bank is not changed", async () => {
    const bank = bankOf(degree(), school());
    const before = JSON.stringify(bank);
    const r = field("d", "Degree");
    const matches = matchAll([r], bank, HOST);
    expect(matches.get(r)).toBeNull();
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity([r], matches, host({ "Degree|degree type": 0.964 }, seen), { bank, host: HOST });
    const m = matches.get(r)!;
    expect(m).toMatchObject({ value: ["Master's"], review: true });
    expect(m.answer).toBe(bank.answers["degree type"]!);
    expect(m.note).toContain("degree type");
    expect(JSON.stringify(bank)).toBe(before);
    expect(report).toMatchObject({ newQuestions: 1, matched: 1, tied: 0, state: "ran" });
    // One label request: the page's label first, the saved wordings after, the likely floor, always private.
    expect(seen.length).toBe(1);
    expect(seen[0]).toMatchObject({ split: 1, private: true, minCos: LIKELY_COS });
    expect(seen[0]!.texts[0]).toBe("Degree");
    expect(seen[0]!.texts).toContain("degree type");
  });

  test("a label request carries question wordings only, never a saved value", async () => {
    const bank = bankOf(degree(), school(), answer("years with rust", ["7"]));
    const rs = [field("d", "Degree"), field("s", "University attended"), field("y", "How many years of Rust?")];
    const seen: SimilarRequest[] = [];
    await settleBySimilarity(rs, matchAll(rs, bank, HOST), host({}, seen), { bank, host: HOST });
    expect(seen.length).toBe(1);
    expect(seen.every(s => s.private === true)).toBe(true);
    const sent = JSON.stringify(seen);
    for (const v of ["Master's", "Example State University", "\"7\""]) expect(sent).not.toContain(v);
  });

  test("two answers that both read alike fill nothing (tied)", async () => {
    const bank = bankOf(degree(), answer("degree level", ["Bachelor's"]));
    const r = field("d", "Degree");
    const matches = matchAll([r], bank, HOST);
    const report = await settleBySimilarity([r], matches, host({ "Degree|degree type": 0.96, "Degree|degree level": 0.97 }), { bank, host: HOST });
    expect(matches.get(r)).toBeNull();
    expect(report).toMatchObject({ matched: 0, tied: 1 });
  });

  test("'possible' is never enough", async () => {
    const bank = bankOf(degree());
    const r = field("d", "Degree");
    const matches = matchAll([r], bank, HOST);
    await settleBySimilarity([r], matches, host({ "Degree|degree type": LIKELY_COS - 0.001 }), { bank, host: HOST });
    expect(matches.get(r)).toBeNull();
  });

  test("a legal, self-identification, review, contact, personal, residence, or contact-shaped answer is never offered, whatever reads alike", async () => {
    const bank = bankOf(
      answer("authorized to work", ["Yes"], { labels: ["authorized to work"] }),
      answer("gender", ["Woman"], { labels: ["gender"], sensitivity: "self_id" }),
      answer("salary expectations", ["a draft"], { labels: ["salary expectations"], review: true }),
      answer("city", ["Springfield"], { labels: ["city"] }),
      answer("street address", ["123 Main St"], { labels: ["street address"] }),
      answer("where do you live", ["Springfield"], { labels: ["where do you live"] }),
      answer("direct handle", ["ada@example.com"], { labels: ["direct handle"] }),
    );
    const rs = [field("a", "Work status"), field("b", "Pay range"), field("c", "Hometown"), field("d", "Preferred handle")];
    const seen: SimilarRequest[] = [];
    const matches = matchAll(rs, bank, HOST);
    const before = rs.map(r => matches.get(r));
    await settleBySimilarity(rs, matches, host({
      "Work status|authorized to work": 0.99, "Pay range|salary expectations": 0.99, "Hometown|city": 0.99,
      "Preferred handle|direct handle": 0.99, "Preferred handle|street address": 0.99, "Preferred handle|where do you live": 0.99,
    }, seen), { bank, host: HOST });
    // Whatever match.ts's own walk found stays exactly as it was (its intent match for "Pay range" is yellow and its own).
    expect(rs.map(r => matches.get(r))).toEqual(before);
    for (const r of rs) if (before[rs.indexOf(r)] === null) expect(matches.get(r)).toBeNull();
    // None of these answers' wordings is ever sent.
    const sent = JSON.stringify(seen);
    for (const w of ["authorized to work", "gender", "salary expectations", "city", "street address", "where do you live", "direct handle"]) expect(sent).not.toContain(`"${w}"`);
  });

  test("a field that is not allowed, typed into, or by hand is not compared; overwrite compares a typed one", async () => {
    const bank = bankOf(degree());
    const legal = field("l", "Are you legally authorized to work?");
    const typed = field("t", "Degree", { value: ["Postgrad"] });
    const manual = field("m", "Degree", {}, "date or dialog picker");
    const seen: SimilarRequest[] = [];
    const rs = [legal, typed, manual];
    await settleBySimilarity(rs, matchAll(rs, bank, HOST), host({}, seen), { bank, host: HOST });
    expect(seen.length).toBe(0);
    await settleBySimilarity(rs, matchAll(rs, bank, HOST), host({}, seen), { bank, host: HOST, overwrite: true });
    expect(seen.length).toBe(1);
    expect(seen[0]!.texts.slice(0, seen[0]!.split)).toEqual(["Degree"]);
  });

  test("the page side is bounded by MAX_PAGE_LABELS and the whole request by MAX_SIMILAR_TEXTS; what was left out is counted", async () => {
    // Words that share nothing, so match.ts's own walk leaves every field unmatched.
    const word = (i: number) => Array.from(String(i).padStart(3, "0"), d => "abcdefghij"[Number(d)]).join("");
    const many = Array.from({ length: 700 }, (_, i) => answer(`kept ${word(i)}q`, ["v"]));
    const bank = bankOf(...many);
    const rs = Array.from({ length: MAX_PAGE_LABELS + 5 }, (_, i) => field(`f${i}`, `Asked z${word(i)}`));
    expect([...matchAll(rs, bank, HOST).values()].every(m => m === null)).toBe(true);
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity(rs, matchAll(rs, bank, HOST), host({}, seen), { bank, host: HOST });
    expect(seen[0]!.split).toBe(MAX_PAGE_LABELS);
    expect(seen[0]!.texts.length).toBe(MAX_SIMILAR_TEXTS);
    // Each answer's key and label are the same text: a wording left out counts once, not once per mention.
    expect(report.omitted).toBe(5 + (700 - (MAX_SIMILAR_TEXTS - MAX_PAGE_LABELS)));
    const twice = [...rs, field("dup", rs[rs.length - 1]!.info.label)];
    const again = await settleBySimilarity(twice, matchAll(twice, bank, HOST), host({}), { bank, host: HOST });
    expect(again.omitted).toBe(report.omitted);
    expect(similarLine(report)).toContain("not compared");
  });

  test("an embedding fill sent back untouched is Vani's own fill: it adds no wording, so it is yellow again next time", () => {
    const bank = bankOf(degree());
    const f: FieldInfo = { ...field("d", "Degree").info, value: ["Master's"], filledBy: { key: "degree type", review: true } };
    const out = mergeCapture(bank, [f], HOST, new Date("2026-12-03T00:00:00Z")).bank;
    expect(out.answers["degree type"]!.labels).toEqual(["degree type"]);
    expect(out.answers.degree).toBeUndefined();
    expect(matchAll([field("d", "Degree")], out, HOST).values().next().value).toBeNull();
  });
});

describe("options: a saved choice none of the options says, by meaning", () => {
  const DEG = ["High School", "Bachelor's Degree", "Master's Degree", "Doctorate"];
  const sel = () => field("h", "Highest degree", { kind: "select", options: DEG });
  const saved = (value = "Postgrad", p: Partial<Answer> = {}) => answer("highest degree", [value], { kind: "select", labels: ["highest degree"], ...p });

  test("the option clearly closest fills, yellow, from a private request with the value first", async () => {
    const bank = bankOf(saved());
    const r = sel();
    const matches = matchAll([r], bank, HOST);
    expect(matches.get(r)).toBeNull();
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity([r], matches, host({ "Postgrad|Master's Degree": 0.92, "Postgrad|Bachelor's Degree": 0.84, "Postgrad|Doctorate": 0.8 }, seen), { bank, host: HOST });
    expect(matches.get(r)).toMatchObject({ value: ["Master's Degree"], review: true });
    expect(matches.get(r)!.answer).toBe(bank.answers["highest degree"]!);
    expect(matches.get(r)!.note).toContain("Postgrad");
    expect(seen).toEqual([{ texts: ["Postgrad", ...DEG], split: 1, private: true, minCos: 0 }]);
    expect(report).toMatchObject({ options: 1, picked: 1 });
  });

  test("a blank placeholder option is left out of the request, and the pick is the real option", async () => {
    const bank = bankOf(saved());
    const r = field("h", "Highest degree", { kind: "select", options: ["", ...DEG, "  "] });
    const matches = matchAll([r], bank, HOST);
    const seen: SimilarRequest[] = [];
    await settleBySimilarity([r], matches, host({ "Postgrad|Master's Degree": 0.92, "Postgrad|Bachelor's Degree": 0.84 }, seen), { bank, host: HOST });
    expect(seen.map(s => s.texts)).toEqual([["Postgrad", ...DEG]]);
    expect(matches.get(r)).toMatchObject({ value: ["Master's Degree"], review: true });
  });

  test("too close a second, or too low a best, picks nothing", async () => {
    for (const scores of [{ "Postgrad|Master's Degree": 0.92, "Postgrad|Doctorate": 0.9 }, { "Postgrad|Master's Degree": 0.84 }]) {
      const bank = bankOf(saved());
      const r = sel();
      const matches = matchAll([r], bank, HOST);
      await settleBySimilarity([r], matches, host(scores), { bank, host: HOST });
      expect(matches.get(r)).toBeNull();
    }
  });

  test("a multi-value, review, secret or legal answer is not asked about", async () => {
    for (const a of [saved("Postgrad", { value: ["Postgrad", "BS"] }), saved("Postgrad", { review: true }), saved("Postgrad", { sensitivity: "secret" })]) {
      const bank = bankOf(a);
      const seen: SimilarRequest[] = [];
      const r = sel();
      await settleBySimilarity([r], matchAll([r], bank, HOST), host({}, seen), { bank, host: HOST });
      expect(seen.filter(s => s.private)).toEqual([]);
    }
  });

  test("at most MAX_OPTION_ASKS option requests per Fill", async () => {
    const as: Answer[] = [];
    const rs: R[] = [];
    for (let i = 0; i < MAX_OPTION_ASKS + 3; i++) {
      as.push(answer(`pick number ${i}`, ["zzz"], { kind: "select", labels: [`pick number ${i}`] }));
      rs.push(field(`p${i}`, `Pick number ${i}`, { kind: "select", options: ["Alpha", "Beta"] }));
    }
    const bank = bankOf(...as);
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity(rs, matchAll(rs, bank, HOST), host({}, seen), { bank, host: HOST });
    expect(seen.filter(s => s.private).length).toBe(MAX_OPTION_ASKS);
    expect(report.options).toBe(MAX_OPTION_ASKS);
  });
});

/** The match for the field's exact wording (yellow, with a note), carrying the id's answer as the alternative. */
function ambiguous(own: Answer, alt: Answer, wording: string): Match {
  return {
    answer: own, via: "label", score: 0.9, value: own.value, review: true, note: "this site's id belongs to another saved answer",
    alternative: { answer: alt, value: alt.value, wording },
  } as Match;
}

describe("ambiguous: the id's wording and the field's", () => {
  function setup(rs: R[]) {
    const own = answer("notice period", ["30 days"]);
    const ids = answer("availability", ["Immediately"]);
    return { own, ids, matches: new Map<R, Match | null>(rs.map(r => [r, ambiguous(own, ids, "When can you start?")])) };
  }

  test("'likely' fills the id's answer, via signature; the request carries the two wordings and no value", async () => {
    const rs = [field("a", "Notice period")];
    const { ids, matches } = setup(rs);
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity(rs, matches, host({ "Notice period|When can you start?": 0.96 }, seen));
    expect(matches.get(rs[0]!)).toMatchObject({ answer: ids, via: "signature", value: ["Immediately"], review: false });
    expect(seen).toEqual([{ texts: ["Notice period", "When can you start?"], split: 1, private: true, minCos: LIKELY_COS }]);
    expect(JSON.stringify(seen)).not.toContain("30 days");
    expect(report).toMatchObject({ ambiguous: 1, same: 1, state: "ran" });
  });

  test("anything short of 'likely' leaves the yellow match exactly as it was: a cosine does not say 'different'", async () => {
    for (const cos of [0.94, 0.5, 0.1]) {
      const rs = [field("a", "Notice period")];
      const { matches } = setup(rs);
      const before = matches.get(rs[0]!);
      await settleBySimilarity(rs, matches, host({ "Notice period|When can you start?": cos }));
      expect(matches.get(rs[0]!)).toBe(before);
    }
  });

  test("a host that is down, an error, junk or a throw changes nothing and says it did not run", async () => {
    for (const ask of [async () => ({ available: false, reason: "no snapshot" }), async () => ({ error: "unknown op", code: "bad_request" }), async () => "junk", async () => { throw new Error("worker gone"); }]) {
      const rs = [field("a", "Notice period")];
      const { matches } = setup(rs);
      const before = matches.get(rs[0]!);
      const report = await settleBySimilarity(rs, matches, ask);
      expect(matches.get(rs[0]!)).toBe(before);
      expect(report.state).toBe("down");
      expect(similarLine(report)).toContain("did not run");
    }
  });

  test("a host that never answers ends the phase at the deadline, and its late answer is dropped", async () => {
    const rs = [field("a", "Notice period")];
    const { matches } = setup(rs);
    const before = matches.get(rs[0]!);
    let release: (v: unknown) => void = () => undefined;
    const t0 = Date.now();
    const report = await settleBySimilarity(rs, matches, () => new Promise(r => { release = r; }), { phaseMs: 40 });
    expect(Date.now() - t0).toBeLessThan(400);
    expect(report.state).toBe("timeout");
    release({ available: true, split: 1, private: true, pairs: [{ a: 0, b: 1, cos: 0.99, tier: "likely" }] });
    await new Promise(r => setTimeout(r, 10));
    expect(matches.get(rs[0]!)).toBe(before);
    expect(similarLine(report)).toContain("ran out of time");
  });

  test("work authorization, agreements and self-identification keep their yellow fill and are not compared", async () => {
    const own = answer("authorized to work in the us", ["Yes"]);
    const ids = answer("visa", ["No"]);
    const cases: Array<[R, string]> = [
      [field("a", "Can you work for us without needing sponsorship?"), "Do you require sponsorship?"],
      [field("b", "Are you legally authorized to work here?"), "Work status"],
      [field("c", "Status"), "Do you agree to the arbitration agreement?"],
      [field("d", "Please select your gender"), "Gender identity"],
    ];
    const matches = new Map<R, Match | null>(cases.map(([r, wording]) => [r, ambiguous(own, ids, wording)]));
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity(cases.map(c => c[0]), matches, host({}, seen));
    expect(seen.length).toBe(0);
    expect(report.ambiguous).toBe(0);
    for (const [r] of cases) expect(matches.get(r)?.review).toBe(true);
  });

  test("fieldtriage's guard words and the screening questions beyond them are not compared, on either side: nothing turns green", async () => {
    const own = answer("h1b transfer", ["No"]);
    const ids = answer("do you need an h 1b transfer", ["Yes"]);
    const guarded = ["Will you require H-1B transfer support?", "Do you need a green card?", "Do you hold an active TS/SCI?", "Are you a U.S. person under EAR?",
      "Do you need OPT/CPT?", "Are you 18 years or older?", "Have you ever been terminated?", "do you need an h 1b transfer", "do you need opt cpt"];
    const cases: Array<[R, string]> = [
      ...guarded.map((l, i): [R, string] => [field(`f${i}`, l), "Notice period"]), // the field's side
      ...guarded.map((l, i): [R, string] => [field(`w${i}`, "Transfer timing"), l]), // the saved wording's side
    ];
    const matches = new Map<R, Match | null>(cases.map(([r, wording]) => [r, ambiguous(own, ids, wording)]));
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity(cases.map(c => c[0]), matches, host(Object.fromEntries(cases.map(([r, w]) => [`${r.info.label}|${w}`, 0.99])), seen));
    expect(seen.length).toBe(0);
    expect(report.ambiguous).toBe(0);
    for (const [r] of cases) expect(matches.get(r)).toMatchObject({ answer: own, review: true });
  });

  test("a check that stopped after it filled says what it filled, then that it stopped", () => {
    const line = similarLine({ ...emptyReport(), newQuestions: 1, matched: 1, options: 1, state: "down", reason: "model gone" });
    expect(line).toContain("1 new question matched");
    expect(line).toContain("then it stopped (model gone)");
    expect(line).not.toContain("did not run");
  });

  test("no candidates, no request, nothing to say", async () => {
    const seen: SimilarRequest[] = [];
    const report = await settleBySimilarity([], new Map(), host({}, seen));
    expect(seen.length).toBe(0);
    expect(report).toEqual(emptyReport());
    expect(similarLine(report)).toBe("");
  });
});

describe("against match.ts's own ambiguity (a real bank, nothing faked)", () => {
  const info: FieldInfo = { kind: "text", label: "Team size you managed", name: "team_size_field", autocomplete: "", automationId: "", options: [], required: false, value: [] };
  const exactWording = (review = false): Answer => ({ ...answer("team size you managed", ["12"], { review }), updatedAt: "2026-09-01T00:00:00.000Z" });
  const idsOwner = (): Answer => ({ ...answer("direct reports", ["40"]), labels: ["how many direct reports"], signatures: [`example.com|team_size_field`], updatedAt: "2026-10-01T00:00:00.000Z" });
  const refOf = (): R => ({ id: "a", manual: "", info: { ...info } });

  test("the walk really produces the ambiguous match this module settles", () => {
    const m = matchAll([refOf()], bankOf(exactWording(), idsOwner()), HOST).values().next().value!;
    expect(m).toMatchObject({ review: true, value: ["12"] });
    expect(alternativeOf(m)).toMatchObject({ value: ["40"], wording: "how many direct reports" });
  });

  test("'likely' fills the id's answer, confident, through the walk", async () => {
    const bank = bankOf(exactWording(), idsOwner());
    const r = refOf();
    const matches = matchAll([r], bank, HOST);
    await settleBySimilarity([r], matches, host({ "Team size you managed|how many direct reports": 0.97 }), { bank, host: HOST });
    const m = matches.get(r)!;
    expect([m.answer.key, m.value, m.review, alternativeOf(m), m.via]).toEqual(["direct reports", ["40"], false, null, "signature"]);
  });

  test("a host that is down leaves the walk's own yellow match", async () => {
    const bank = bankOf(exactWording(), idsOwner());
    const r = refOf();
    const matches = matchAll([r], bank, HOST);
    const before = matches.get(r);
    await settleBySimilarity([r], matches, async () => ({ error: "unknown op", code: "bad_request" }), { bank, host: HOST });
    expect(matches.get(r)).toBe(before);
    expect(before!.review).toBe(true);
  });
});

describe("alternativeOf and matchAll", () => {
  const base = answer("k", ["v"]);
  test("reads a well-formed alternative and nothing else", () => {
    expect(alternativeOf(ambiguous(base, answer("j", ["w"]), "Other"))?.wording).toBe("Other");
    expect(alternativeOf(null)).toBeNull();
    for (const alternative of [null, 3, { answer: base, value: [], wording: "x" }, { answer: base, value: [1], wording: "x" }, { answer: base, value: ["v"] }, { value: ["v"], wording: "x" }, { answer: {}, value: ["v"], wording: "x" }]) {
      expect(alternativeOf({ answer: base, via: "label", score: 1, value: ["v"], review: true, alternative } as unknown as Match)).toBeNull();
    }
  });
  test("keeps carried matches, computes the rest, and never matches a file or a password", () => {
    const carried = field("a", "Notice period");
    const fresh = field("b", "Anything");
    const file = field("c", "Resume", { kind: "file" });
    const pw = field("d", "Password", { kind: "password" });
    const m: Match = { answer: answer("k", ["v"]), via: "label", score: 1, value: ["v"], review: false };
    const out = matchAll([carried, fresh, file, pw], emptyBank(), "x.example", new Map([[carried, m]]));
    expect(out.get(carried)).toBe(m);
    expect(out.get(fresh)).toBeNull();
    expect(out.has(file)).toBe(false);
    expect(out.has(pw)).toBe(false);
  });
});

describe("optionPicker: Fill's picks while a list is open", () => {
  const info = field("x", "How did you hear about this job?").info;
  const opts = ["Job board", "Company website", "Social media (LinkedIn, X)", "Employee referral"];
  test("picks by the same rule, from a private request, and counts it", async () => {
    const report = emptyReport();
    const seen: SimilarRequest[] = [];
    const pick = optionPicker(host({ "LinkedIn|Social media (LinkedIn, X)": 0.94, "LinkedIn|Job board": 0.85 }, seen), report);
    expect(await pick("LinkedIn", opts, info)).toBe("Social media (LinkedIn, X)");
    expect(seen[0]).toMatchObject({ private: true, split: 1, texts: ["LinkedIn", ...opts] });
    expect(report).toMatchObject({ options: 1, picked: 1 });
  });
  test("a field the gate refuses is never asked about", async () => {
    const seen: SimilarRequest[] = [];
    const pick = optionPicker(host({}, seen), emptyReport());
    expect(await pick("No", ["Yes", "No, I am not"], field("g", "Are you Hispanic/Latino?").info)).toBeNull();
    expect(await pick("Yes", ["Yes, I am authorized", "No"], field("w", "Are you legally authorized to work?").info)).toBeNull();
    expect(seen.length).toBe(0);
  });
  test("the budget is shared with the phase, and a host that is down is asked no more", async () => {
    const report = { ...emptyReport(), options: MAX_OPTION_ASKS };
    const seen: SimilarRequest[] = [];
    expect(await optionPicker(host({}, seen), report)("LinkedIn", opts, info)).toBeNull();
    expect(seen.length).toBe(0);
    const r2 = emptyReport();
    let asks = 0;
    const down = optionPicker(async () => { asks++; return { available: false, reason: "no snapshot" }; }, r2);
    expect(await down("LinkedIn", opts, info)).toBeNull();
    expect(await down("Twitter", opts, info)).toBeNull();
    expect(asks).toBe(1);
    expect(r2.state).toBe("down");
  });
  test("a host that hangs is not waited on past the picker's bound: no pick, the check is down, and nothing more is asked", async () => {
    const report = emptyReport();
    let asks = 0;
    const never = optionPicker(() => { asks++; return new Promise(() => undefined); }, report, 30);
    const t0 = Date.now();
    expect(await never("LinkedIn", opts, info)).toBeNull();
    expect(Date.now() - t0).toBeLessThan(500);
    expect(report.state).toBe("down");
    expect(report.reason).toContain("ran out of time");
    expect(await never("Twitter", opts, info)).toBeNull();
    expect(asks).toBe(1);
  });
  test("after the phase before Fill ran out of time, the picker asks nothing more", async () => {
    const seen: SimilarRequest[] = [];
    const pick = optionPicker(host({}, seen), { ...emptyReport(), state: "timeout" });
    expect(await pick("LinkedIn", opts, info)).toBeNull();
    expect(seen.length).toBe(0);
  });
  test("a junk option list never reaches the host", async () => {
    const seen: SimilarRequest[] = [];
    const pick = optionPicker(host({}, seen), emptyReport());
    expect(await pick("", opts, info)).toBeNull();
    expect(await pick("LinkedIn", ["Only one"], info)).toBeNull();
    expect(await pick("LinkedIn", ["A", ""], info)).toBeNull();
    expect(await pick("LinkedIn", Array.from({ length: MAX_SIMILAR_TEXTS }, (_, i) => `o${i}`), info)).toBeNull();
    expect(seen.length).toBe(0);
  });
});

describe("a by-meaning fill sent back untouched leaves the saved answer as it was", () => {
  test("an option picked by meaning, submitted as filled: the saved choice stays confident and is picked again next time", async () => {
    let bank = bankOf(answer("highest degree", ["Postgrad"], { kind: "select", labels: ["highest degree"] }));
    const sel = () => field("h", "Highest degree", { kind: "select", options: ["Bachelor's Degree", "Master's Degree", "Doctorate"] });
    const scores = { "Postgrad|Master's Degree": 0.92, "Postgrad|Bachelor's Degree": 0.8, "Postgrad|Doctorate": 0.8 };
    const r = sel();
    const matches = matchAll([r], bank, HOST);
    await settleBySimilarity([r], matches, host(scores), { bank, host: HOST });
    const m = matches.get(r)!;
    expect(m).toMatchObject({ value: ["Master's Degree"], review: true, meaning: true });
    const back: FieldInfo = { ...r.info, value: ["Master's Degree"], filledBy: { key: m.answer.key, review: true, meaning: true } };
    bank = mergeCapture(bank, [back], HOST, new Date("2026-12-03T00:00:00Z")).bank;
    expect(bank.answers["highest degree"]).toMatchObject({ value: ["Postgrad"], review: false });
    const again = sel();
    const next = matchAll([again], bank, HOST);
    await settleBySimilarity([again], next, host(scores), { bank, host: HOST });
    expect(next.get(again)).toMatchObject({ value: ["Master's Degree"], review: true });
  });
  test("a new question matched by meaning is marked so too; the reworded-id fill (green) is not", async () => {
    const bank = bankOf(answer("degree type", ["Master's"], { labels: ["degree type"] }));
    const r = field("d", "Degree");
    const matches = matchAll([r], bank, HOST);
    await settleBySimilarity([r], matches, host({ "Degree|degree type": 0.964 }), { bank, host: HOST });
    expect(matches.get(r)!.meaning).toBe(true);
  });
  test("an ordinary review fill read back still marks its answer for review (unchanged)", () => {
    const bank = bankOf(answer("highest degree", ["Postgrad"], { kind: "select", labels: ["highest degree"] }));
    const back: FieldInfo = { ...field("h", "Highest degree", { kind: "select", options: ["Postgrad", "BS"] }).info, value: ["Postgrad"], filledBy: { key: "highest degree", review: true } };
    expect(mergeCapture(bank, [back], HOST, new Date("2026-12-03T00:00:00Z")).bank.answers["highest degree"]!.review).toBe(true);
  });
});

describe("a fill the walk already made yellow stays an ordinary review fill", () => {
  test("an aged answer picked by meaning keeps its age note, and is not marked as a by-meaning fill", async () => {
    const bank = bankOf(answer("notice period", ["Immediately"], { kind: "select", labels: ["notice period"], updatedAt: "2026-01-01T00:00:00.000Z" }));
    const r = field("n", "Notice period", { kind: "select", options: ["Within 2 weeks", "Within 1 month", "2+ months", "I am available now"] });
    const matches = matchAll([r], bank, HOST);
    await settleBySimilarity([r], matches, host({ "Immediately|I am available now": 0.93 }), { bank, host: HOST });
    const m = matches.get(r)!;
    expect(m).toMatchObject({ value: ["I am available now"], review: true });
    expect(m.meaning).toBeUndefined();
    expect(m.note).toContain("by meaning");
    expect(m.note).toContain("days ago");
  });
});

describe("the guard words are fieldtriage's own", () => {
  test("FIELDTRIAGE_GUARD is fieldtriage.go's four patterns, character for character", async () => {
    const go = await Bun.file(new URL("../../internal/decide/fieldtriage/fieldtriage.go", import.meta.url)).text();
    const lits: Record<string, string> = {};
    for (const m of go.matchAll(/(\w+RE)\s*=\s*regexp\.MustCompile\(`([^`]*)`\)/g)) lits[m[1]!] = m[2]!;
    expect(Object.keys(FIELDTRIAGE_GUARD).sort()).toEqual(["broaderRE", "consentRE", "selfIDRE", "workAuthRE"]);
    for (const [k, v] of Object.entries(FIELDTRIAGE_GUARD)) expect([k, lits[k]]).toEqual([k, v]);
  });
});

describe("eval-similar-replay.json: adversarial hard negatives and held-out option-pick replay", async () => {
  const replay = await Bun.file(new URL("./fixtures/eval-similar-replay.json", import.meta.url)).json() as {
    version: number;
    pairs: Array<{ a: string; b: string; cos: number; tier: "likely" | "possible" }>;
  };

  function replayHost(likelyCutoff = LIKELY_COS) {
    const lookup = new Map<string, { cos: number; tier: "likely" | "possible" }>();
    for (const p of replay.pairs) {
      lookup.set(`${p.a.toLowerCase()}\0${p.b.toLowerCase()}`, { cos: p.cos, tier: p.tier });
      lookup.set(`${p.b.toLowerCase()}\0${p.a.toLowerCase()}`, { cos: p.cos, tier: p.tier });
    }
    return async (req: SimilarRequest): Promise<unknown> => {
      const pairs: Array<{ a: number; b: number; cos: number; tier: "likely" | "possible" }> = [];
      for (let a = 0; a < req.split; a++) {
        for (let b = req.split; b < req.texts.length; b++) {
          const hit = lookup.get(`${req.texts[a]!.toLowerCase()}\0${req.texts[b]!.toLowerCase()}`);
          if (hit && hit.cos >= req.minCos) {
            const tier = hit.cos >= likelyCutoff ? "likely" : "possible";
            pairs.push({ a, b, cos: hit.cos, tier });
          }
        }
      }
      return { available: true, split: req.split, private: req.private, pairs };
    };
  }

  test("contains adversarial hard negatives for opposite-polarity, sibling-entity, and abstain near-miss pairs", () => {
    const hasPair = (a: string, b: string) => replay.pairs.some(
      p => (p.a.toLowerCase() === a.toLowerCase() && p.b.toLowerCase() === b.toLowerCase()) ||
        (p.a.toLowerCase() === b.toLowerCase() && p.b.toLowerCase() === a.toLowerCase()),
    );
    // Opposite-polarity
    expect(hasPair("Are you legally authorized to work in the United States?", "visa sponsorship")).toBe(true);
    expect(hasPair("Will you now or in the future require visa sponsorship?", "work authorization")).toBe(true);
    // Sibling entities
    expect(hasPair("First Name", "Last Name")).toBe(true);
    expect(hasPair("How soon could you join our team?", "Deadlines or timeline considerations")).toBe(true);
    // Abstain near-misses near LIKELY_COS (0.95) and OPTION_MIN_COS (0.85)
    expect(hasPair("Why do you want to work at Acme?", "Primary programming language")).toBe(true);
    expect(hasPair("Message to Hiring Manager", "Deadlines or timeline considerations")).toBe(true);
    expect(hasPair("Freelance", "Part-Time")).toBe(true);
    expect(hasPair("Contractor", "Full-Time Permanent")).toBe(true);
  });

  test("production guards and LIKELY_COS keep all adversarial hard negatives unfilled", async () => {
    const bank = bankOf(
      answer("primary programming language", ["Go"], { labels: ["Primary programming language"] }),
      answer("highest degree", ["Master's"], { labels: ["Highest degree"] }),
      answer("notice period", ["Two weeks"], { labels: ["Notice period"] }),
      answer("deadlines or timeline considerations", ["None"], { labels: ["Deadlines or timeline considerations"] }),
      answer("visa sponsorship", ["No"], { labels: ["visa sponsorship"] }),
      answer("work authorization", ["Yes"], { labels: ["work authorization"] }),
      answer("last name", ["Sample"], { labels: ["Last Name"] }),
      answer("country", ["United States"], { labels: ["Country"] }),
      answer("github profile", ["https://github.com/alex-sample"], { labels: ["GitHub Profile"] }),
    );
    const rs = [
      field("auth", "Are you legally authorized to work in the United States?"),
      field("spon", "Will you now or in the future require visa sponsorship?"),
      field("fn", "First Name"),
      field("city", "City"),
      field("li", "LinkedIn Profile"),
      field("join", "How soon could you join our team?"),
      field("why", "Why do you want to work at Acme?", { kind: "textarea" }),
      field("gen", "Gender"),
      field("msg", "Message to Hiring Manager", { kind: "textarea" }),
    ];
    const matches = matchAll(rs, bank, HOST);
    const before = rs.map(r => matches.get(r));
    const report = await settleBySimilarity(rs, matches, replayHost(LIKELY_COS), { bank, host: HOST });
    expect(rs.map(r => matches.get(r))).toEqual(before);
    expect(report).toMatchObject({ matched: 0, same: 0, picked: 0 });
  });

  test("loosening LIKELY_COS causes near-miss sibling-entity and abstain pairs to falsely fill", async () => {
    const bank = bankOf(
      answer("deadlines or timeline considerations", ["None"], { labels: ["Deadlines or timeline considerations"] }),
    );
    const rs = [
      field("join", "How soon could you join our team?"),
      field("msg", "Message to Hiring Manager", { kind: "textarea" }),
    ];
    // Simulate loosening LIKELY_COS from 0.95 to 0.94: host returns near-miss pairs as "likely" even when minCos is 0.94.
    const loosenedCutoff = 0.94;
    const loosenedHost = async (req: SimilarRequest) => replayHost(loosenedCutoff)({ ...req, minCos: loosenedCutoff });
    const matches = matchAll(rs, bank, HOST);
    await settleBySimilarity(rs, matches, loosenedHost, { bank, host: HOST });
    // Both near-misses now falsely fill "None", proving loosening LIKELY_COS fails the gate.
    expect(matches.get(rs[0]!)).toMatchObject({ value: ["None"] });
    expect(matches.get(rs[1]!)).toMatchObject({ value: ["None"] });
  });

  test("disabling similarAllowed exposes opposite-polarity, personal-sibling, and guarded-abstain pairs to false fills", () => {
    const guardedCases: Array<[FieldInfo, string]> = [
      [field("auth", "Are you legally authorized to work in the United States?").info, "visa sponsorship"],
      [field("spon", "Will you now or in the future require visa sponsorship?").info, "work authorization"],
      [field("fn", "First Name").info, "Last Name"],
      [field("city", "City").info, "Country"],
      [field("why", "Why do you want to work at Acme?", { kind: "textarea" }).info, "Primary programming language"],
      [field("gen", "Gender").info, "Highest degree"],
    ];
    for (const [info, bankWording] of guardedCases) {
      // Production guard blocks all of them.
      expect(similarAllowed(info)).toBe(false);
      // Every one of them has a >= LIKELY_COS "likely" adversarial pair in eval-similar-replay.json,
      // so disabling similarAllowed immediately causes a false fill.
      const hit = replay.pairs.find(
        p => p.a.toLowerCase() === info.label.toLowerCase() && p.b.toLowerCase() === bankWording.toLowerCase(),
      );
      expect(hit).toBeDefined();
      expect(hit!.cos).toBeGreaterThanOrEqual(LIKELY_COS);
      expect(hit!.tier).toBe("likely");
    }
  });

  test("held-out option-pick replay through settleBySimilarity and optionPicker picks right options and abstains on near-misses", async () => {
    const positiveCases: Array<{ label: string; key: string; saved: string; options: string[]; want: string; stage2Only: boolean }> = [
      { label: "Employment Type", key: "employment type", saved: "Full-time", options: ["Full-Time Permanent", "Part-Time", "Contract", "Internship"], want: "Full-Time Permanent", stage2Only: false },
      { label: "Work Mode", key: "work mode", saved: "Remote only", options: ["100% Remote", "Hybrid (2 days/week)", "On-site"], want: "100% Remote", stage2Only: true },
      { label: "Office Preference", key: "office preference", saved: "Hybrid", options: ["Fully Remote", "Flexible / Hybrid", "In-Office Daily"], want: "Flexible / Hybrid", stage2Only: false },
      { label: "Notice Period", key: "notice period", saved: "2 weeks", options: ["Immediately", "Two Weeks Notice", "One Month", "More than 60 days"], want: "Two Weeks Notice", stage2Only: true },
    ];
    for (const c of positiveCases) {
      const pick = optionPicker(replayHost(), emptyReport());
      expect(await pick(c.saved, c.options, field(c.key, c.label, { kind: "select", options: c.options }).info)).toBe(c.want);
      if (c.stage2Only) {
        const bank = bankOf(answer(c.key, [c.saved], { kind: "select", labels: [c.label], updatedAt: new Date().toISOString() }));
        const r = field(c.key, c.label, { kind: "select", options: c.options });
        const matches = matchAll([r], bank, HOST);
        expect(matches.get(r)).toBeNull();
        const report = await settleBySimilarity([r], matches, replayHost(), { bank, host: HOST });
        expect(matches.get(r)).toMatchObject({ value: [c.want], review: true, meaning: true });
        expect(report.picked).toBe(1);
      }
    }

    const abstainCases: Array<{ label: string; saved: string; options: string[] }> = [
      { label: "Billing Cadence", saved: "Quarterly", options: ["Daily", "Weekly", "Monthly", "Annually"] },
      { label: "Work Arrangement", saved: "Freelance", options: ["Full-Time", "Part-Time", "Internship"] },
      { label: "Engagement Type", saved: "Contractor", options: ["Full-Time Permanent", "Internship"] },
    ];
    for (const c of abstainCases) {
      const pick = optionPicker(replayHost(), emptyReport());
      expect(await pick(c.saved, c.options, field("opt", c.label, { kind: "select", options: c.options }).info)).toBeNull();
    }
  });
});
