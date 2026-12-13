import { describe, expect, test } from "bun:test";
import { BASICS_HOST, basicsFields } from "../src/basics";
import { mergeCapture } from "../src/bank";
import {
  bankSearchProfile,
  hasLocationInfo,
  locationsMatch,
  normalizeLocation,
  parseSalaryFloor,
  parseSalaryRange,
} from "../src/profile";
import {
  DEFAULT_PROFILE,
  detectDealbreakers,
  evaluateRelevance,
  targetProfileFromBank,
} from "../src/relevance";
import { type Bank, emptyBank } from "../src/types";

function makeBank(basics: Record<string, string>, extra: Record<string, string[]> = {}): Bank {
  let bank = emptyBank();
  const fields = basicsFields(basics);
  if (fields.length) bank = mergeCapture(bank, fields, BASICS_HOST, new Date("2026-01-01T00:00:00.000Z")).bank;
  for (const [label, value] of Object.entries(extra)) {
    const key = label.toLowerCase();
    bank.answers[key] = {
      key,
      labels: [label],
      signatures: [],
      kind: "text",
      value,
      sensitivity: "normal",
      uses: 1,
      updatedAt: "2026-01-01T00:00:00.000Z",
      sources: [BASICS_HOST],
    };
  }
  return bank;
}

describe("profile resolution and provenance", () => {
  test("custom titles and skills do not leak DEFAULT_PROFILE entries", () => {
    const uxBank = makeBank(
      { skills: "Figma, Prototyping, Design Systems", city: "San Francisco", country: "USA" },
      { "Target role": ["UX Designer"] },
    );
    const ux = targetProfileFromBank(uxBank);
    expect(ux.titlesFromBank).toBe(true);
    expect(ux.skillsFromBank).toBe(true);
    expect(ux.targetTitles).toEqual(["ux designer"]);
    expect(ux.skills).toEqual(["figma", "prototyping", "design systems"]);
    expect(ux.preferredLocation).toBe("San Francisco, USA");
    expect(ux.location).toMatchObject({ city: "san francisco", country: "us" });

    const mlBank = makeBank(
      { skills: "PyTorch, CUDA" },
      { "Desired position": ["ML Researcher"] },
    );
    const ml = targetProfileFromBank(mlBank);
    expect(ml.titlesFromBank).toBe(true);
    expect(ml.skillsFromBank).toBe(true);
    expect(ml.targetTitles).toEqual(["ml researcher"]);
    expect(ml.skills).toEqual(["pytorch", "cuda"]);
  });

  test("falls back to DEFAULT_PROFILE only for unset dimensions", () => {
    const titlesOnly = targetProfileFromBank(
      makeBank({}, { "Target title": ["Staff Software Engineer"] }),
    );
    expect(titlesOnly.titlesFromBank).toBe(true);
    expect(titlesOnly.skillsFromBank).toBe(false);
    expect(titlesOnly.targetTitles).toEqual(["staff software engineer"]);
    expect(titlesOnly.skills).toEqual(DEFAULT_PROFILE.skills);

    const skillsOnly = targetProfileFromBank(makeBank({ skills: "PyTorch, JAX" }));
    expect(skillsOnly.titlesFromBank).toBe(false);
    expect(skillsOnly.skillsFromBank).toBe(true);
    expect(skillsOnly.targetTitles).toEqual(DEFAULT_PROFILE.targetTitles);
    expect(skillsOnly.skills).toEqual(["pytorch", "jax"]);
  });

  test("resolves work mode preference and structured salary floor", () => {
    const remoteOnly = targetProfileFromBank(makeBank({
      "open-to-working-in-person": "No, remote only",
      "where-youll-work-from": "Seattle, WA",
      "salary-expectations": "$160k - $190k",
    }));
    expect(remoteOnly.workModePreference).toBe("remote_only");
    expect(remoteOnly.openToRemote).toBe(true);
    expect(remoteOnly.salaryFloor).toEqual({ amount: 160000, period: "year", currency: "USD" });
    expect(remoteOnly.minSalary).toBe(160000);

    const inPerson = targetProfileFromBank(makeBank({ "open-to-working-in-person": "In-office only" }));
    expect(inPerson.workModePreference).toBe("in_person");
    expect(inPerson.openToRemote).toBe(false);

    const flexible = targetProfileFromBank(makeBank({ "open-to-working-in-person": "Yes" }));
    expect(flexible.workModePreference).toBe("flexible");
  });

  test("bankSearchProfile returns lightweight title provenance and location", () => {
    const bank = makeBank(
      { "where-youll-work-from": "Austin, TX" },
      { "Target role": ["Software Engineer"] },
    );
    expect(bankSearchProfile(bank)).toEqual({
      targetTitles: ["software engineer"],
      titlesFromBank: true,
      preferredLocation: "Austin, TX",
    });
    expect(bankSearchProfile(null)).toEqual({ targetTitles: [], titlesFromBank: false });
  });
});

describe("location normalizer", () => {
  test("normalizes states, city aliases, countries, and strips work-mode noise", () => {
    expect(normalizeLocation("Austin, Texas (Hybrid)")).toMatchObject({
      city: "austin",
      region: "tx",
      country: "us",
    });
    expect(normalizeLocation("SF")).toMatchObject({
      city: "san francisco",
      region: "ca",
      country: "us",
    });
    expect(normalizeLocation("NYC")).toMatchObject({
      city: "new york",
      region: "ny",
      country: "us",
    });
    expect(hasLocationInfo("Remote")).toBe(false);
    expect(hasLocationInfo("   ")).toBe(false);
    expect(hasLocationInfo("Austin, TX")).toBe(true);
  });

  test("matches aliases, regions, and multi-office postings without false positives", () => {
    expect(locationsMatch("Austin, TX", "Austin, Texas")).toBe(true);
    expect(locationsMatch("SF", "San Francisco, CA")).toBe(true);
    expect(locationsMatch("SF", "California")).toBe(true);
    expect(locationsMatch("SF", "London, UK; San Francisco, CA")).toBe(true);
    expect(locationsMatch("London, UK", "London, UK; San Francisco, CA")).toBe(true);
    expect(locationsMatch("San Francisco, CA", "Los Angeles, CA")).toBe(false);
    expect(locationsMatch("Portland, OR", "Portland, ME")).toBe(false);
    expect(locationsMatch("San Francisco, CA", "New York, NY")).toBe(false);
    expect(locationsMatch("San Francisco, CA", "Remote")).toBe(false);
  });
});

describe("compensation parser", () => {
  test("extracts lower floor without concatenating range digits", () => {
    expect(parseSalaryRange("$160k - $190k")).toEqual({
      min: 160000,
      max: 190000,
      period: "year",
      currency: "USD",
    });
    expect(parseSalaryFloor("$160k - $190k")).toEqual({
      amount: 160000,
      period: "year",
      currency: "USD",
    });
    expect(parseSalaryRange("$160 - 190k")).toEqual({
      min: 160000,
      max: 190000,
      period: "year",
      currency: "USD",
    });
    expect(parseSalaryFloor("$150 thousand")).toEqual({
      amount: 150000,
      period: "year",
      currency: "USD",
    });
  });

  test("recognizes hourly rates and non-USD currencies", () => {
    expect(parseSalaryRange("$75/hr")).toEqual({ min: 75, max: 75, period: "hour", currency: "USD" });
    expect(parseSalaryRange("EUR 120,000 - 140,000")).toEqual({
      min: 120000,
      max: 140000,
      period: "year",
      currency: "EUR",
    });
    expect(parseSalaryRange("\u20ac120k")).toEqual({ min: 120000, max: 120000, period: "year", currency: "EUR" });
    expect(parseSalaryRange("42")).toBeUndefined();
  });
});

describe("non-engineering, dynamic skills, two-char qualifiers, location & salary scoring", () => {
  test("UX Designer profile matches Figma and Prototyping without NON_ENGINEERING_ROLE penalty", () => {
    const profile = targetProfileFromBank(makeBank(
      { skills: "Figma, Prototyping, User Research, Design Systems" },
      { "Target role": ["UX Designer"] },
    ));
    const res = evaluateRelevance(
      {
        title: "Senior UX Designer",
        description: "Lead Figma workflows, rapid Prototyping, User Research, and Design Systems. Remote.",
      },
      profile,
    );
    expect(res.matchedSkills).toEqual(expect.arrayContaining(["figma", "prototyping", "user research", "design systems"]));
    expect(res.fit).toBe("strong_fit");
    expect(res.score).toBeGreaterThanOrEqual(80);
  });

  test("two-character qualifiers prevent cross-domain false title matches", () => {
    const mlProfile = targetProfileFromBank(makeBank(
      { skills: "PyTorch, CUDA" },
      { "Target role": ["ML Researcher"] },
    ));
    const mlHit = evaluateRelevance({ title: "Senior ML Researcher", description: "PyTorch and CUDA" }, mlProfile);
    const aiMiss = evaluateRelevance({ title: "AI Researcher", description: "PyTorch and CUDA" }, mlProfile);
    const bareMiss = evaluateRelevance({ title: "Researcher", description: "PyTorch and CUDA" }, mlProfile);
    expect(mlHit.score).toBeGreaterThan(aiMiss.score + 20);
    expect(mlHit.score).toBeGreaterThan(bareMiss.score + 20);
    expect(mlHit.matchedSkills).toEqual(expect.arrayContaining(["pytorch", "cuda"]));

    const uxProfile = targetProfileFromBank(makeBank(
      { skills: "Figma" },
      { "Target role": ["UX Designer"] },
    ));
    const uxHit = evaluateRelevance({ title: "UX Designer", description: "Figma" }, uxProfile);
    const uiMiss = evaluateRelevance({ title: "UI Designer", description: "Figma" }, uxProfile);
    expect(uxHit.score).toBeGreaterThan(uiMiss.score + 20);
  });

  test("custom skills escape regex metacharacters and cap list size safely", () => {
    const manySkills = Array.from({ length: 50 }, (_, i) => `CustomSkill${i}`);
    const profile = {
      ...DEFAULT_PROFILE,
      skills: ["C++", "Node.js", "(a+)+$", ...manySkills],
      skillsFromBank: true,
    };
    const res = evaluateRelevance(
      {
        title: "Software Engineer",
        description: "Build services with C++, Node.js, and CustomSkill0 plus CustomSkill49.",
      },
      profile,
    );
    expect(res.matchedSkills).toEqual(expect.arrayContaining(["c++", "node.js", "customskill0"]));
    expect(res.matchedSkills).not.toContain("customskill49");
  });

  test("seniority mismatch fires when user saves a ranked custom title in bank", () => {
    const profile = targetProfileFromBank(makeBank(
      {},
      { "Target role": ["Staff Software Engineer"] },
    ));
    const res = evaluateRelevance(
      {
        title: "Junior Software Engineer",
        description: "Go, Rust, Kubernetes, PostgreSQL. Remote.",
      },
      profile,
    );
    expect(res.fit).toBe("mismatch_seniority");
  });

  test("enforces workModePreference and preferredLocation against job.location", () => {
    const remoteOnly = targetProfileFromBank(makeBank({
      "open-to-working-in-person": "No",
      "where-youll-work-from": "Seattle, WA",
    }));
    const seattleOnsite = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        location: "Seattle, WA",
        description: "Strictly on-site in our Seattle office. Go, Rust, Kubernetes.",
      },
      remoteOnly,
    );
    expect(seattleOnsite.dealbreakers).toContain("Strictly On-site requirement");

    const flexibleSF = targetProfileFromBank(makeBank({
      "open-to-working-in-person": "Yes",
      "where-youll-work-from": "SF",
    }));
    const sfOnsite = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        location: "San Francisco, CA",
        description: "Strictly on-site in our downtown office. Go, Rust, Kubernetes, PostgreSQL.",
      },
      flexibleSF,
    );
    expect(sfOnsite.dealbreakers).toEqual([]);
    expect(sfOnsite.fit).toBe("strong_fit");

    const nycOnsite = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        location: "New York, NY",
        description: "Strictly on-site in our Manhattan office. Go, Rust, Kubernetes, PostgreSQL.",
      },
      flexibleSF,
    );
    expect(nycOnsite.dealbreakers).toContain("Strictly On-site requirement");
    expect(detectDealbreakers("On-site only; no remote work.", flexibleSF, "New York, NY")).toContain("Strictly On-site requirement");
    expect(detectDealbreakers("On-site only; no remote work.", flexibleSF, "San Francisco, CA")).toEqual([]);
  });

  test("applies bounded penalty and highlight when posting upper bound is below salaryFloor", () => {
    const profile = targetProfileFromBank(makeBank({
      "salary-expectations": "$160k - $190k",
    }));
    const low = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        description: "Go, Rust, Kubernetes, PostgreSQL. Remote. Compensation: $120,000 - $140,000.",
      },
      profile,
    );
    const matching = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        description: "Go, Rust, Kubernetes, PostgreSQL. Remote. Compensation: $150,000 - $180,000.",
      },
      profile,
    );
    const hourly = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        description: "Go, Rust, Kubernetes, PostgreSQL. Remote. Compensation: $75/hr.",
      },
      profile,
    );
    const euro = evaluateRelevance(
      {
        title: "Senior Software Engineer",
        description: "Go, Rust, Kubernetes, PostgreSQL. Remote. Compensation: EUR 120,000 - 135,000.",
      },
      profile,
    );

    expect(low.score).toBeLessThan(matching.score);
    expect(matching.score - low.score).toBeGreaterThanOrEqual(10);
    expect(matching.score - low.score).toBeLessThanOrEqual(20);
    expect(low.highlights.some(h => h.startsWith("Salary below target ("))).toBe(true);
    expect(matching.highlights.some(h => h.startsWith("Salary below target ("))).toBe(false);
    expect(hourly.score).toBe(matching.score);
    expect(euro.score).toBe(matching.score);
  });
});
