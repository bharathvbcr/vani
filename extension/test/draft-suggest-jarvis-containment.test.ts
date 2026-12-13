import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { buildDraftRequest, requestDraft } from "../src/draft";
import { scrubJobStartIdentifying } from "../src/messages";
import { bankIdentifyingWords, isPersonalOption, isPersonalQuestion } from "../src/privacy";
import { buildSuggestRequest } from "../src/suggestjob";
import type { Answer, Bank } from "../src/types";

// Synthetic sentinels only: none is real personal data.
const NOW = "2026-12-01T00:00:00.000Z";

function answer(key: string, value: string[], over: Partial<Answer> = {}): Answer {
  return {
    key,
    labels: [key],
    kind: "text",
    value,
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 0,
    updatedAt: NOW,
    review: false,
    ...over,
  };
}

const BANK_WITHOUT_CONTACTS: Bank = {
  version: 1,
  answers: {
    "years of go": answer("years of go", ["7"], { labels: ["Years of Go"] }),
  },
  settings: { captureSelfId: false, disabledHosts: [] },
};

const JARVIS_ONLY_CONTACTS: Readonly<Record<string, string>> = {
  given_name: "Zqjarvisgiven",
  family_name: "Zqjarvisfamily",
  email: "zqjarvis@example.invalid",
  phone: "+1 555 019 8888",
  city: "Zqjarviscity",
  country: "Zqjarviscountry",
  linkedin: "https://www.linkedin.com/in/zqjarvislink",
  github: "zqjarvishandle",
  website: "https://zqjarvissite.example.invalid",
};

const JARVIS_IDENT_SENTINELS = [
  "Zqjarvisgiven",
  "Zqjarvisfamily",
  "zqjarvis@example.invalid",
  "555 019 8888",
  "zqjarvislink",
  "zqjarvishandle",
  "zqjarvissite",
];

describe("bankIdentifyingWords with Jarvis contacts", () => {
  test("merges answer-bank entries with Jarvis contact basics while keeping places out of identifying words", () => {
    const bankWithBankName: Bank = {
      ...BANK_WITHOUT_CONTACTS,
      answers: {
        ...BANK_WITHOUT_CONTACTS.answers,
        "preferred name": answer("preferred name", ["Zqbankalias"], { labels: ["Preferred Name"] }),
      },
    };
    const idents = bankIdentifyingWords(bankWithBankName, JARVIS_ONLY_CONTACTS);
    expect(isPersonalQuestion("Why Acme, Zqbankalias?", idents)).toBe(true);
    expect(isPersonalQuestion("Why Acme, Zqjarvisgiven?", idents)).toBe(true);
    expect(isPersonalQuestion("Why Acme, Zqjarvisfamily?", idents)).toBe(true);
    expect(isPersonalQuestion("Portfolio for zqjarvishandle?", idents)).toBe(true);
    expect(isPersonalOption("Profile zqjarvishandle", idents)).toBe(true);
    // City and country are places, not identifying words that hide everyday office options.
    expect(isPersonalOption("Zqjarviscity", idents)).toBe(false);
    expect(isPersonalOption("Zqjarviscountry", idents)).toBe(false);
  });
});

describe("buildDraftRequest with Jarvis-only contacts", () => {
  const dirtyJob = {
    company: "Acme for Zqjarvisgiven",
    title: "Staff Engineer (zqjarvishandle)",
    description: [
      "Build distributed inference systems in Go and Rust.",
      "Signed in as Zqjarvisgiven Zqjarvisfamily.",
      "GitHub profile: zqjarvishandle.",
      "Email: zqjarvis@example.invalid, phone: +1 555 019 8888.",
      "LinkedIn: https://www.linkedin.com/in/zqjarvislink.",
      "Personal site: https://zqjarvissite.example.invalid.",
      "Read our engineering blog at https://acme.example/engineering.",
      "You will own reliability and mentor teammates.",
    ].join("\n"),
  };

  test("scrubs Jarvis-only names, handles, and contact links when contact basics are absent from bank.answers", () => {
    const built = buildDraftRequest(
      "Why do you want to work at Acme?",
      dirtyJob,
      180,
      0,
      BANK_WITHOUT_CONTACTS,
      JARVIS_ONLY_CONTACTS,
    );
    const json = JSON.stringify(built.request);
    for (const sentinel of JARVIS_IDENT_SENTINELS) {
      expect([sentinel, json.toLowerCase().includes(sentinel.toLowerCase())]).toEqual([sentinel, false]);
    }
    const req = built.request as { job: { company: string; title: string; description: string } };
    expect(req.job.company).toBe("");
    expect(req.job.title).toBe("");
    expect(req.job.description).toContain("Build distributed inference systems");
    expect(req.job.description).toContain("https://acme.example/engineering");
  });

  test("refuses draft questions naming Jarvis-only names or handles before sending", async () => {
    let called = 0;
    const res = await requestDraft("Why Acme, Zqjarvisgiven?", dirtyJob, {
      bank: BANK_WITHOUT_CONTACTS,
      contacts: JARVIS_ONLY_CONTACTS,
      transport: async () => { called++; return { draft: "never" }; },
    });
    expect(res.ok).toBe(false);
    expect(called).toBe(0);
    expect(() => buildDraftRequest("Confirm handle zqjarvishandle", dirtyJob, 180, 0, BANK_WITHOUT_CONTACTS, JARVIS_ONLY_CONTACTS)).toThrow();
  });
});

describe("buildSuggestRequest with Jarvis-only contacts", () => {
  test("drops fields and choice options containing Jarvis-only names/handles and scrubs posting lines", () => {
    const dirtyJob = {
      company: "Acme for Zqjarvisgiven",
      title: "Senior Engineer",
      description: [
        "Design low-latency storage engines.",
        "Applicant: Zqjarvisgiven Zqjarvisfamily (zqjarvishandle).",
        "Site: https://zqjarvissite.example.invalid",
        "Architecture docs: https://acme.example/docs",
      ].join("\n"),
    };
    const req = buildSuggestRequest(
      [
        { id: "q1", label: "Why do you want to work at Acme?", kind: "textarea" },
        { id: "q2", label: "Why Acme, Zqjarvisgiven?", kind: "textarea" },
        { id: "q3", label: "Confirm GitHub handle zqjarvishandle", kind: "text" },
        { id: "q4", label: "Select your profile", kind: "choice", options: ["Primary (zqjarvishandle)", "Other"] },
        { id: "q5", label: "Have you operated Kubernetes in production?", kind: "choice", options: ["Yes", "No"] },
      ],
      dirtyJob,
      BANK_WITHOUT_CONTACTS,
      JARVIS_ONLY_CONTACTS,
    );
    expect(req.fields.map(f => f.id)).toEqual(["q1", "q5"]);
    const json = JSON.stringify(req);
    for (const sentinel of JARVIS_IDENT_SENTINELS) {
      expect([sentinel, json.toLowerCase().includes(sentinel.toLowerCase())]).toEqual([sentinel, false]);
    }
    expect(req.job.company).toBe("");
    expect(req.job.description).toContain("Design low-latency storage engines.");
    expect(req.job.description).toContain("https://acme.example/docs");
  });
});

describe("scrubJobStartIdentifying trust-boundary helper", () => {
  const idents = bankIdentifyingWords(BANK_WITHOUT_CONTACTS, JARVIS_ONLY_CONTACTS);

  test("scrubs draft jobStart payloads and refuses personal questions", () => {
    const clean = scrubJobStartIdentifying(
      "draft",
      {
        question: "Why Acme?",
        job: {
          company: "Acme for Zqjarvisgiven",
          title: "Engineer",
          description: "Build systems.\nApplicant: Zqjarvisfamily\nDocs: https://acme.example/docs",
        },
        max_words: 150,
      },
      idents,
    );
    expect(clean.ok).toBe(true);
    if (clean.ok) {
      const json = JSON.stringify(clean.request);
      expect(json).not.toContain("Zqjarvisgiven");
      expect(json).not.toContain("Zqjarvisfamily");
      expect(json).toContain("https://acme.example/docs");
    }

    const refused = scrubJobStartIdentifying(
      "draft",
      { question: "Why Acme, Zqjarvisgiven?", job: { company: "Acme", title: "Eng", description: "Build distributed systems for customers." } },
      idents,
    );
    expect(refused.ok).toBe(false);
    if (!refused.ok) expect(refused.code).toBe("bad_request");
  });

  test("scrubs suggest jobStart payloads and filters personal fields/options", () => {
    const res = scrubJobStartIdentifying(
      "suggest",
      {
        job: { company: "Acme", title: "Engineer (zqjarvishandle)", description: "Build systems.\nSigned in as Zqjarvisgiven." },
        fields: [
          { id: "f0", label: "Why Acme?", kind: "textarea" },
          { id: "f1", label: "Why Acme, Zqjarvisgiven?", kind: "textarea" },
          { id: "c0", label: "Pick profile", kind: "choice", options: ["zqjarvishandle", "None"] },
        ],
      },
      idents,
    );
    expect(res.ok).toBe(true);
    if (res.ok) {
      const req = res.request as { job: { title: string; description: string }; fields: { id: string }[] };
      expect(req.fields.map(f => f.id)).toEqual(["f0"]);
      expect(req.job.title).toBe("");
      expect(req.job.description).toBe("Build systems.");
    }
  });
});

describe("content.ts wires fail-closed Jarvis contact loading for askDraft, draftJob, and suggestAll", () => {
  const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
  const slice = (start: string, end: string): string => {
    const a = content.indexOf(start);
    const b = content.indexOf(end, a + start.length);
    if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
    return content.slice(a, b);
  };

  test("askDraft loads Jarvis contacts, fails closed on !ok, and passes contacts to bankIdentifyingWords and draftJob", () => {
    const fn = slice("async function askDraft(", "async function startDraft(");
    expect(fn).toContain("loadContainmentContacts()");
    expect(fn).toContain("if (!loadedContacts.ok)");
    expect(fn).toContain("bankIdentifyingWords(lastBank, contacts, { includeCity: true })");
    expect(fn).toContain("draftJob(question, scrubbedJob, attempt, maxWords, contacts)");
  });

  test("draftJob loads Jarvis contacts when not preloaded, fails closed on !ok, and passes contacts to buildDraftRequest", () => {
    const fn = slice("async function draftJob(", "// --- suggest");
    expect(fn).toContain("loadContainmentContacts()");
    expect(fn).toContain("if (!loadedContacts.ok)");
    expect(fn).toContain("buildDraftRequest(question, job, maxWords, attempt, lastBank, contacts)");
  });

  test("suggestAll loads Jarvis contacts, fails closed on !ok, and passes contacts to bankIdentifyingWords and buildSuggestRequest", () => {
    const fn = slice("async function suggestAll(", "async function fillChoice(");
    expect(fn).toContain("loadContainmentContacts()");
    expect(fn).toContain("if (!loadedContacts.ok)");
    expect(fn).toContain("bankIdentifyingWords(lastBank, contacts, { includeCity: true })");
    expect(fn).toContain("buildSuggestRequest(fields, job, lastBank, contacts)");
  });
});

describe("targeted Jarvis location options in bankIdentifyingWords", () => {
  test("excludes city and country by default so Fill/Autofill options are not over-filtered, and includes them only when opted in", () => {
    const contacts = { city: "San Francisco", country: "United States" };
    const defaultIdents = bankIdentifyingWords(null, contacts);
    expect(defaultIdents).not.toContain("san francisco");
    expect(defaultIdents).not.toContain("united states");

    const cityIdents = bankIdentifyingWords(null, contacts, { includeCity: true });
    expect(cityIdents).toContain("san francisco");
    expect(cityIdents).not.toContain("san");
    expect(cityIdents).not.toContain("francisco");
    expect(cityIdents).not.toContain("united states");

    const reportIdents = bankIdentifyingWords(null, contacts, { includeCity: true, includeCountry: true });
    expect(reportIdents).toContain("san francisco");
    expect(reportIdents).toContain("united states");
    expect(reportIdents).not.toContain("united");
    expect(reportIdents).not.toContain("states");
  });
});
