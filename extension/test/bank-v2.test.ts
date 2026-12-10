import { describe, expect, test } from "bun:test";
import type { Answer, Bank, FieldInfo } from "../src/types";
import { emptyBank } from "../src/types";
import {
  answerKey,
  downgradeBankToV1,
  exportBank,
  mergeBanks,
  mergeCapture,
  ownerIndex,
  parseBank,
} from "../src/bank";
import { CONFIDENT, matchField } from "../src/match";
import {
  canonicalSection,
  effectiveEntryIndex,
  effectiveSection,
  parseStructuredKey,
  parseV1EntryMarker,
  structuredKey,
} from "../src/sections";
import { suggest } from "../src/suggest";

const NOW = new Date("2026-10-28T12:00:00.000Z");
const NOW_MS = NOW.getTime();

function field(p: Partial<FieldInfo> = {}): FieldInfo {
  return {
    kind: "text",
    label: "",
    name: "",
    autocomplete: "",
    automationId: "",
    options: [],
    required: false,
    value: [],
    ...p,
  };
}

describe("Bank v2 canonical sections and structured keys", () => {
  test("canonicalSection maps cross-portal headings to shared canonical categories", () => {
    expect(canonicalSection("Work Experience")).toBe("work_experience");
    expect(canonicalSection("Employment History")).toBe("work_experience");
    expect(canonicalSection("Professional Experience")).toBe("work_experience");
    expect(canonicalSection("work-experience-section")).toBe("work_experience");
    expect(canonicalSection("Education")).toBe("education");
    expect(canonicalSection("Academic Background")).toBe("education");
    expect(canonicalSection("Languages")).toBe("languages");
    expect(canonicalSection("Certifications & Licenses")).toBe("certifications");
    expect(canonicalSection("Websites")).toBe("websites");
    expect(canonicalSection("Projects")).toBe("projects");
    expect(canonicalSection("References")).toBe("references");
    expect(canonicalSection("Custom Security Clearances")).toBe("custom_security_clearances");
    expect(canonicalSection("")).toBe("");
  });

  test("structuredKey and parseStructuredKey round-trip section, entryIndex, and baseLabel", () => {
    expect(structuredKey("", 1, "Email")).toBe("email");
    expect(parseStructuredKey("email")).toBeNull();

    const k1 = structuredKey("Work Experience", 1, "Location");
    expect(k1).toBe("work_experience#1|location");
    expect(parseStructuredKey(k1)).toEqual({ section: "work_experience", entryIndex: 1, baseLabel: "location" });

    const k2 = structuredKey("Education", 2, "Location");
    expect(k2).toBe("education#2|location");
    expect(parseStructuredKey(k2)).toEqual({ section: "education", entryIndex: 2, baseLabel: "location" });

    const k3 = structuredKey("", 2, "Job Title (vani section 2)");
    expect(k3).toBe("#2|job title");
    expect(parseStructuredKey(k3)).toEqual({ section: "", entryIndex: 2, baseLabel: "job title" });
  });

  test("structuredKey keeps total length <= 200 without truncating section or entryIndex prefix", () => {
    const longLabel = "describe your responsibilities ".repeat(15);
    const k = structuredKey("work_experience", 12, longLabel);
    expect(k.length).toBeLessThanOrEqual(200);
    expect(k.startsWith("work_experience#12|")).toBe(true);
    const parsed = parseStructuredKey(k);
    expect(parsed?.section).toBe("work_experience");
    expect(parsed?.entryIndex).toBe(12);
    expect(parsed?.baseLabel.length).toBeGreaterThan(0);
  });
});

describe("Bank v2 structured keying prevents cross-section collisions", () => {
  test("identical labels in Work Experience and Education are stored separately with clean labels", () => {
    const captured: FieldInfo[] = [
      field({ label: "Location", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] }),
      field({ label: "Description", section: "work_experience", entryIndex: 1, value: ["Built distributed systems"] }),
      field({ label: "From", section: "work_experience", entryIndex: 1, value: ["01/2022"] }),
      field({ label: "To", section: "work_experience", entryIndex: 1, value: ["10/2025"] }),
      field({ label: "Location", section: "education", entryIndex: 1, value: ["Boston, MA"] }),
      field({ label: "Description", section: "education", entryIndex: 1, value: ["B.S. Computer Science"] }),
      field({ label: "From", section: "education", entryIndex: 1, value: ["09/2017"] }),
      field({ label: "To", section: "education", entryIndex: 1, value: ["05/2021"] }),
    ];
    const { bank } = mergeCapture(emptyBank(), captured, "acme.myworkdayjobs.com", NOW);
    expect(bank.version).toBe(2);
    expect(bank.answers["work_experience#1|location"]?.value).toEqual(["Seattle, WA"]);
    expect(bank.answers["work_experience#1|location"]?.section).toBe("work_experience");
    expect(bank.answers["work_experience#1|location"]?.entryIndex).toBe(1);
    expect(bank.answers["work_experience#1|location"]?.labels).toEqual(["location"]);

    expect(bank.answers["education#1|location"]?.value).toEqual(["Boston, MA"]);
    expect(bank.answers["education#1|location"]?.section).toBe("education");
    expect(bank.answers["education#1|location"]?.entryIndex).toBe(1);

    expect(bank.answers["work_experience#1|description"]?.value).toEqual(["Built distributed systems"]);
    expect(bank.answers["education#1|description"]?.value).toEqual(["B.S. Computer Science"]);
    expect(bank.answers["work_experience#1|from"]?.value).toEqual(["01/2022"]);
    expect(bank.answers["education#1|from"]?.value).toEqual(["09/2017"]);
  });

  test("ownerIndex isolates owners by (section, entryIndex)", () => {
    const { bank } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Location", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] }),
        field({ label: "Location", section: "work_experience", entryIndex: 2, value: ["Austin, TX"] }),
        field({ label: "Location", section: "education", entryIndex: 1, value: ["Boston, MA"] }),
      ],
      "jobs.lever.co",
      NOW,
    );
    const owners = ownerIndex(bank.answers);
    expect(owners.find(field({ label: "Location", section: "work_experience", entryIndex: 1 }), "standard")?.key).toBe("work_experience#1|location");
    expect(owners.find(field({ label: "Location", section: "work_experience", entryIndex: 2 }), "standard")?.key).toBe("work_experience#2|location");
    expect(owners.find(field({ label: "Location", section: "education", entryIndex: 1 }), "standard")?.key).toBe("education#1|location");
    expect(owners.find(field({ label: "Location", section: "education", entryIndex: 2 }), "standard")).toBeUndefined();
    expect(answerKey(field({ label: "Location", section: "education", entryIndex: 2 }))).toBe("education#2|location");
  });
});

describe("Bank v2 matching: cross-section prevention and cross-portal reuse", () => {
  test("answers from work_experience never match fields in education (even with identical labels or signatures)", () => {
    const { bank } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Location", name: "loc", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] }),
        field({ label: "Description", name: "desc", section: "work_experience", entryIndex: 1, value: ["Led backend team"] }),
        field({ label: "From", name: "from", section: "work_experience", entryIndex: 1, value: ["01/2022"] }),
      ],
      "careers.example.com",
      NOW,
    );

    expect(matchField(field({ label: "Location", name: "loc", section: "education", entryIndex: 1 }), bank, "careers.example.com", NOW_MS)).toBeNull();
    expect(matchField(field({ label: "Description", name: "desc", section: "education", entryIndex: 1 }), bank, "careers.example.com", NOW_MS)).toBeNull();
    expect(matchField(field({ label: "From", name: "from", section: "education", entryIndex: 1 }), bank, "careers.example.com", NOW_MS)).toBeNull();
  });

  test("section-scoped answer never scores as a green confident match on an unscoped field", () => {
    const { bank } = mergeCapture(
      emptyBank(),
      [field({ label: "Location", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] })],
      "acme.myworkdayjobs.com",
      NOW,
    );
    const m = matchField(field({ label: "Location" }), bank, "other.example.com", NOW_MS);
    if (m) {
      expect(m.score).toBeLessThan(CONFIDENT);
      expect(m.review).toBe(true);
    }
  });

  test("exact section match outranks unscoped fallback", () => {
    const { bank } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Location", value: ["Home City, OR"] }),
        field({ label: "Location", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] }),
        field({ label: "Location", section: "education", entryIndex: 1, value: ["Boston, MA"] }),
      ],
      "a.example.com",
      NOW,
    );
    const we = matchField(field({ label: "Location", section: "work_experience", entryIndex: 1 }), bank, "b.example.com", NOW_MS);
    const ed = matchField(field({ label: "Location", section: "education", entryIndex: 1 }), bank, "b.example.com", NOW_MS);
    const top = matchField(field({ label: "Location" }), bank, "b.example.com", NOW_MS);
    expect(we?.value).toEqual(["Seattle, WA"]);
    expect(we?.review).toBe(false);
    expect(ed?.value).toEqual(["Boston, MA"]);
    expect(ed?.review).toBe(false);
    expect(top?.value).toEqual(["Home City, OR"]);
    expect(top?.review).toBe(false);
  });

  test("cross-portal canonical section matching: Workday -> Lever -> custom HTML", () => {
    const { bank } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Job Title", section: canonicalSection("Work Experience"), entryIndex: 1, value: ["Staff Engineer"] }),
        field({ label: "Company", section: canonicalSection("Work Experience"), entryIndex: 1, value: ["Northwind Labs"] }),
        field({ label: "Job Title", section: canonicalSection("Work Experience"), entryIndex: 2, value: ["Senior Engineer"] }),
        field({ label: "Company", section: canonicalSection("Work Experience"), entryIndex: 2, value: ["Contoso Systems"] }),
      ],
      "acme.wd5.myworkdayjobs.com",
      NOW,
    );

    const lever1 = matchField(
      field({ label: "Job Title", section: canonicalSection("Employment History"), entryIndex: 1 }),
      bank,
      "jobs.lever.co",
      NOW_MS,
    );
    expect(lever1?.value).toEqual(["Staff Engineer"]);
    expect(lever1?.score).toBeGreaterThanOrEqual(CONFIDENT);
    expect(lever1?.review).toBe(false);

    const custom2 = matchField(
      field({ label: "Company", section: canonicalSection("Professional Experience"), entryIndex: 2 }),
      bank,
      "careers.example.com",
      NOW_MS,
    );
    expect(custom2?.value).toEqual(["Contoso Systems"]);
    expect(custom2?.score).toBeGreaterThanOrEqual(CONFIDENT);
    expect(custom2?.review).toBe(false);
  });

  test("suggest respects section and entryIndex boundaries", () => {
    const { bank } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Office Location", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] }),
        field({ label: "Campus Location", section: "education", entryIndex: 1, value: ["Boston, MA"] }),
      ],
      "a.example.com",
      NOW,
    );
    const sugs = suggest(field({ label: "University Location", section: "education", entryIndex: 1 }), bank, "b.example.com");
    expect(sugs.map(s => s.match.value)).toEqual([["Boston, MA"]]);
  });
});

describe("Bank v1 -> v2 deterministic migration, dual-read, and reversibility", () => {
  test("parseV1EntryMarker recognizes both vani section N and legacy section N", () => {
    expect(parseV1EntryMarker("job title vani section 2")).toEqual({ base: "job title", n: 2, legacy: false });
    expect(parseV1EntryMarker("job title section 3")).toEqual({ base: "job title", n: 3, legacy: true });
    expect(parseV1EntryMarker("job title")).toBeNull();
  });

  test("parseBank deterministically migrates v1 banks (vani section N + legacy section N) into v2", () => {
    const v1 = {
      version: 1,
      answers: {
        email: {
          key: "email",
          labels: ["email"],
          kind: "email",
          value: ["ada@example.invalid"],
          sensitivity: "standard",
          signatures: ["a.com::email"],
          uses: 3,
          fills: 2,
          updatedAt: "2026-10-01T00:00:00.000Z",
          review: false,
        },
        "job title vani section 2": {
          key: "job title vani section 2",
          labels: ["job title vani section 2", "role title vani section 2"],
          kind: "text",
          value: ["Senior Engineer"],
          sensitivity: "standard",
          signatures: ["a.com::title@2"],
          uses: 2,
          fills: 1,
          updatedAt: "2026-10-10T00:00:00.000Z",
          review: false,
        },
        "job title section 2": {
          key: "job title section 2",
          labels: ["job title section 2"],
          kind: "text",
          value: ["Old Title"],
          sensitivity: "standard",
          signatures: ["old.com::title@2"],
          uses: 1,
          fills: 1,
          updatedAt: "2026-09-01T00:00:00.000Z",
          review: false,
        },
        "school section 3": {
          key: "school section 3",
          labels: ["school section 3"],
          kind: "text",
          value: ["State University"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: "2026-10-02T00:00:00.000Z",
          review: false,
        },
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };

    const { bank, droppedSecret } = parseBank(JSON.stringify(v1));
    expect(droppedSecret).toBe(0);
    expect(bank.version).toBe(2);
    expect(bank.answers["email"]?.value).toEqual(["ada@example.invalid"]);
    expect(bank.answers["email"]?.entryIndex).toBeUndefined();

    // Duplicate v1 + legacy entry 2 merged deterministically: newer wins value, max uses/fills, signatures merged.
    const jt2 = bank.answers["#2|job title"];
    expect(jt2).toBeDefined();
    expect(jt2!.key).toBe("#2|job title");
    expect(jt2!.entryIndex).toBe(2);
    expect(jt2!.value).toEqual(["Senior Engineer"]);
    expect(jt2!.uses).toBe(2);
    expect(jt2!.fills).toBe(1);
    expect(jt2!.labels).toEqual(["job title", "role title"]);
    expect(jt2!.signatures).toEqual(["a.com::title@2", "old.com::title@2"]);

    // Legacy section 3 migrated cleanly.
    const sch3 = bank.answers["#3|school"];
    expect(sch3).toBeDefined();
    expect(sch3!.entryIndex).toBe(3);
    expect(sch3!.value).toEqual(["State University"]);
    expect(sch3!.labels).toEqual(["school"]);
  });

  test("parseBank reads Bank v2 directly and preserves section and entryIndex", () => {
    const { bank: original } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Location", section: "work_experience", entryIndex: 1, value: ["Seattle, WA"] }),
        field({ label: "Location", section: "education", entryIndex: 2, value: ["Cambridge, MA"] }),
      ],
      "acme.myworkdayjobs.com",
      NOW,
    );
    const json = exportBank(original);
    const { bank: reloaded } = parseBank(json);
    expect(reloaded.version).toBe(2);
    expect(reloaded.answers["work_experience#1|location"]?.section).toBe("work_experience");
    expect(reloaded.answers["work_experience#1|location"]?.entryIndex).toBe(1);
    expect(reloaded.answers["education#2|location"]?.section).toBe("education");
    expect(reloaded.answers["education#2|location"]?.entryIndex).toBe(2);
    expect(effectiveSection(reloaded.answers["education#2|location"]!)).toBe("education");
    expect(effectiveEntryIndex(reloaded.answers["education#2|location"]!)).toBe(2);
  });

  test("downgradeBankToV1 is reversible through parseBank without data loss", () => {
    const { bank: v2 } = mergeCapture(
      emptyBank(),
      [
        field({ label: "Email", kind: "email", value: ["ada@example.invalid"] }),
        field({ label: "Job Title", section: "work_experience", entryIndex: 1, value: ["Staff Engineer"] }),
        field({ label: "Job Title", section: "work_experience", entryIndex: 2, value: ["Senior Engineer"] }),
        field({ label: "School", section: "education", entryIndex: 1, value: ["MIT"] }),
      ],
      "jobs.ashbyhq.com",
      NOW,
    );

    const v1 = downgradeBankToV1(v2);
    expect(v1.version).toBe(1);
    expect(v1.answers["email"]?.value).toEqual(["ada@example.invalid"]);
    expect(v1.answers["work experience job title"]?.value).toEqual(["Staff Engineer"]);
    expect(v1.answers["work experience job title vani section 2"]?.value).toEqual(["Senior Engineer"]);
    expect(v1.answers["education school"]?.value).toEqual(["MIT"]);

    const { bank: roundTripped } = parseBank(JSON.stringify(v1));
    expect(roundTripped.version).toBe(2);
    expect(roundTripped.answers["email"]?.value).toEqual(["ada@example.invalid"]);
    expect(roundTripped.answers["work experience job title"]?.value).toEqual(["Staff Engineer"]);
    expect(roundTripped.answers["#2|work experience job title"]?.value).toEqual(["Senior Engineer"]);
    expect(roundTripped.answers["#2|work experience job title"]?.entryIndex).toBe(2);
    expect(roundTripped.answers["education school"]?.value).toEqual(["MIT"]);
  });

  test("mergeBanks outputs version 2 and preserves section metadata", () => {
    const a = mergeCapture(emptyBank(), [field({ label: "Location", section: "work_experience", entryIndex: 1, value: ["Seattle"] })], "a.com", NOW).bank;
    const b = mergeCapture(emptyBank(), [field({ label: "Location", section: "education", entryIndex: 1, value: ["Boston"] })], "b.com", NOW).bank;
    const merged = mergeBanks(a, b);
    expect(merged.version).toBe(2);
    expect(merged.answers["work_experience#1|location"]?.section).toBe("work_experience");
    expect(merged.answers["education#1|location"]?.section).toBe("education");
  });
});
