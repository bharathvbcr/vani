import { describe, expect, test } from "bun:test";
import { buildDraftRequest } from "../src/draft";
import { bankIdentifyingWords, isPersonalOption, isPersonalQuestion, scrubJobInfo } from "../src/privacy";
import type { FieldRef } from "../src/extract";
import { askableChoice, draftEnabled, draftOffer, splitUnknown } from "../src/suggest";
import { buildSuggestRequest } from "../src/suggestjob";
import type { Answer, Bank, FieldInfo } from "../src/types";

function ans(key: string, value: string, labels: string[] = [key]): Answer {
  return {
    key,
    labels,
    kind: "text",
    value: [value],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 1,
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

const bank: Pick<Bank, "answers"> = {
  answers: {
    full_name: ans("full_name", "Jordan Rivera", ["Full Name"]),
    email: ans("email", "jordan.rivera@example.org", ["Email"]),
    phone: ans("phone", "415-555-0199", ["Phone"]),
    linkedin: ans("linkedin", "https://linkedin.com/in/jordanrivera", ["LinkedIn"]),
    city: ans("city", "Seattle", ["City"]),
    years_go: ans("years_go", "6", ["Years of Go"]),
  },
};

const idents = bankIdentifyingWords(bank);

function makeInfo(overrides: Partial<FieldInfo> = {}): FieldInfo {
  return {
    label: "Why do you want to work at Acme?",
    kind: "textarea",
    value: [],
    options: [],
    autocomplete: "",
    name: "",
    ...overrides,
  };
}

function makeRef(overrides: Partial<FieldRef> = {}, infoOverrides: Partial<FieldInfo> = {}): FieldRef {
  return {
    info: makeInfo(infoOverrides),
    els: [{} as HTMLElement],
    widget: "native",
    manual: "",
    ...overrides,
  };
}

describe("Draft and Suggest extension privacy boundary", () => {
  test("draftOffer excludes contact, residence, contact-shaped, and identifying labels", () => {
    const blocked: FieldInfo[] = [
      makeInfo({ label: "Email address" }),
      makeInfo({ label: "Phone number" }),
      makeInfo({ label: "GitHub URL" }),
      makeInfo({ label: "Where are you currently located?" }),
      makeInfo({ label: "What city do you live in?" }),
      makeInfo({ label: "Questions? Reach ops@acme.com" }),
      makeInfo({ label: "Call 415-555-0199 for accommodations" }),
      makeInfo({ label: "See https://example.org/me for details" }),
      makeInfo({ label: "Why Acme, Jordan Rivera?" }),
      makeInfo({ label: "Tell us about yourself", autocomplete: "email" }),
      makeInfo({ label: "Tell us about yourself", autocomplete: "tel" }),
      makeInfo({ label: "Tell us about yourself", autocomplete: "given-name" }),
    ];
    for (const info of blocked) {
      expect(draftEnabled(draftOffer(info, "", 500, idents).offer)).toBe(false);
    }
    expect(draftEnabled(draftOffer(makeInfo(), "", 500, idents).offer)).toBe(true);
    expect(draftEnabled(draftOffer(makeInfo({ label: "Describe a complex distributed system you built." }), "", 500, idents).offer)).toBe(true);
  });

  test("askableChoice excludes personal questions, contact-shaped options, and identifying options", () => {
    const cleanChoice = makeRef({}, {
      label: "Do you have production Kubernetes experience?",
      kind: "select",
      options: ["Yes", "No"],
    });
    expect(askableChoice(cleanChoice, idents)).toEqual(["Yes", "No"]);

    const personalLabel = makeRef({}, {
      label: "What country do you reside in?",
      kind: "select",
      options: ["Yes", "No"],
    });
    expect(askableChoice(personalLabel, idents)).toBeNull();

    const contactOption = makeRef({}, {
      label: "Do you have production Kubernetes experience?",
      kind: "select",
      options: ["Yes", "Email jordan.rivera@example.org"],
    });
    expect(askableChoice(contactOption, idents)).toBeNull();

    const phoneOption = makeRef({}, {
      label: "Do you have production Kubernetes experience?",
      kind: "select",
      options: ["Yes", "Call 415-555-0199"],
    });
    expect(askableChoice(phoneOption, idents)).toBeNull();

    const urlOption = makeRef({}, {
      label: "Do you have production Kubernetes experience?",
      kind: "select",
      options: ["Yes", "https://portfolio.example.com"],
    });
    expect(askableChoice(urlOption, idents)).toBeNull();

    const identOption = makeRef({}, {
      label: "Do you have production Kubernetes experience?",
      kind: "select",
      options: ["Yes", "Jordan Rivera"],
    });
    expect(askableChoice(identOption, idents)).toBeNull();
  });

  test("splitUnknown gates personal text/textarea/choice fields while keeping clean work-history fields", () => {
    const fields: FieldRef[] = [
      makeRef({}, { label: "Why Acme?", kind: "textarea" }),
      makeRef({}, { label: "How many years of Go experience do you have?", kind: "text" }),
      makeRef({}, { label: "Have you mentored junior engineers?", kind: "select", options: ["Yes", "No"] }),
      makeRef({}, { label: "Phone number", kind: "text" }),
      makeRef({}, { label: "Current city of residence", kind: "text" }),
      makeRef({}, { label: "Why Acme, Jordan Rivera?", kind: "textarea" }),
      makeRef({}, { label: "Preferred channel", kind: "select", options: ["ops@acme.com", "None"] }),
    ];
    const split = splitUnknown(fields, idents);
    expect(split.eligible.map(f => f.info.label)).toEqual([
      "Why Acme?",
      "How many years of Go experience do you have?",
    ]);
    expect(split.choiceAsk.map(f => f.info.label)).toEqual([
      "Have you mentored junior engineers?",
    ]);
    expect(split.byHand).toBe(3);
    expect(split.choice).toBe(1);
  });

  test("identifying-word overflow fails closed", () => {
    const hugeBank: Pick<Bank, "answers"> = { answers: {} };
    for (let i = 0; i < 2005; i++) {
      hugeBank.answers[`full_name_${i}`] = ans(`full_name_${i}`, `UniquePerson${i}`, ["Full Name"]);
    }
    const overflowIdents = bankIdentifyingWords(hugeBank);
    expect(isPersonalQuestion("Why Acme?", overflowIdents)).toBe(true);
    expect(isPersonalOption("Yes", overflowIdents)).toBe(true);
    expect(scrubJobInfo({
      company: "Acme",
      title: "Engineer",
      description: "Build reliable distributed systems in Go and TypeScript for customers.",
    }, overflowIdents).description).toBe("");
  });

  test("buildDraftRequest scrubs leaking posting lines, keeps company URLs, and refuses personal questions", () => {
    const dirtyJob = {
      company: "Acme",
      title: "Senior Engineer",
      description: [
        "Build distributed storage engines in Go and Rust.",
        "Signed in as Jordan Rivera (jordan.rivera@example.org).",
        "Call recruiting at 415-555-0199 with questions.",
        "Learn about our engineering team at https://acme.example/engineering.",
        "You will design fault-tolerant replication protocols and mentor teammates.",
      ].join("\n"),
    };
    const wrapped = buildDraftRequest("Why do you want to work at Acme?", dirtyJob, undefined, 0, bank);
    const req = wrapped.request as { question: string; job: { company: string; title: string; description: string } };
    expect(req.job.description).toContain("Build distributed storage engines");
    expect(req.job.description).toContain("https://acme.example/engineering");
    expect(req.job.description).not.toContain("Jordan Rivera");
    expect(req.job.description).not.toContain("jordan.rivera@example.org");
    expect(req.job.description).not.toContain("415-555-0199");

    // Personal or identifying questions are refused before IPC.
    expect(() => buildDraftRequest("What is your email address?", dirtyJob, undefined, 0, bank)).toThrow();
    expect(() => buildDraftRequest("Why Acme, Jordan Rivera?", dirtyJob, undefined, 0, bank)).toThrow();
    expect(() => buildDraftRequest("Where do you currently live?", dirtyJob, undefined, 0, bank)).toThrow();
  });

  test("buildSuggestRequest drops personal fields/options and scrubs leaking posting lines while keeping company URLs", () => {
    const dirtyJob = {
      company: "Acme",
      title: "Staff Engineer",
      description: [
        "We build cloud infrastructure for ML workloads.",
        "Applicant: Jordan Rivera",
        "Contact: recruiter@acme.example",
        "Phone: 415-555-0199",
        "Read our architecture blog at https://acme.example/blog.",
      ].join("\n"),
    };
    const req = buildSuggestRequest([
      { id: "q1", label: "Why Acme?", kind: "textarea" },
      { id: "q2", label: "Years of Go experience", kind: "text" },
      { id: "q3", label: "GitHub URL", kind: "text" },
      { id: "q4", label: "Why Acme, Jordan Rivera?", kind: "textarea" },
      { id: "q5", label: "Pick a contact", kind: "choice", options: ["Yes", "jordan.rivera@example.org"] },
      { id: "q6", label: "Have you shipped Go services?", kind: "choice", options: ["Yes", "No"] },
    ], dirtyJob, bank) as { job: { company: string; title: string; description: string }; fields: { id: string }[] } | null;

    expect(req).not.toBeNull();
    expect(req!.fields.map(f => f.id)).toEqual(["q1", "q2", "q6"]);
    expect(req!.job.description).toContain("We build cloud infrastructure");
    expect(req!.job.description).toContain("https://acme.example/blog");
    expect(req!.job.description).not.toContain("Jordan Rivera");
    expect(req!.job.description).not.toContain("recruiter@acme.example");
    expect(req!.job.description).not.toContain("415-555-0199");
  });

  test("scrubs Jarvis-only names, addresses, and profile URLs after bank contact deletion", async () => {
    const { omitContactAnswers } = await import("../src/contacts");
    const { loadPrivacyIdents } = await import("../src/privacy");
    const migratedBank = omitContactAnswers({
      version: 1,
      settings: { captureSelfId: false, disabledHosts: [] },
      answers: {
        "first name": ans("first name", "Zqjarvisgiven", ["First Name"]),
        "last name": ans("last name", "Zqjarvisfamily", ["Last Name"]),
        email: ans("email", "zqjarvis@example.invalid", ["Email"]),
        linkedin: ans("linkedin", "https://linkedin.com/in/zqjarvislink", ["LinkedIn"]),
        "street address": ans("street address", "742 Evergreen Terrace", ["Street Address"]),
        years_go: ans("years_go", "6", ["Years of Go"]),
      },
    });
    // Catalog contact keys were removed from the bank after Jarvis migration; only non-catalog answers remain.
    expect(migratedBank.answers["first name"]).toBeUndefined();
    expect(migratedBank.answers["linkedin"]).toBeUndefined();

    const jarvisValues: Record<string, string> = {
      given_name: "Zqjarvisgiven",
      family_name: "Zqjarvisfamily",
      email: "zqjarvis@example.invalid",
      linkedin: "https://linkedin.com/in/zqjarvislink",
      github: "https://github.com/zqjarvishandle",
      website: "https://zqjarvissite.example",
    };
    const loaded = await loadPrivacyIdents(migratedBank, async key => (
      key in jarvisValues ? { status: "value", text: jarvisValues[key]! } : { status: "missing" }
    ));
    expect(loaded.ok).toBe(true);
    if (!loaded.ok) return;

    const dirtyJob = {
      company: "Acme for Zqjarvisgiven",
      title: "Staff Engineer (https://github.com/zqjarvishandle)",
      description: [
        "Build reliable Go services for high-throughput workloads.",
        "Signed in as Zqjarvisgiven Zqjarvisfamily.",
        "Mailing address: 742 Evergreen Terrace.",
        "Profile: https://linkedin.com/in/zqjarvislink and https://zqjarvissite.example.",
        "Learn more at https://acme.example/careers.",
      ].join("\n"),
    };

    const draftReq = buildDraftRequest("Why do you want to work at Acme?", dirtyJob, undefined, 0, loaded.idents)
      .request as { question: string; job: { company: string; title: string; description: string } };
    expect(draftReq.job.company).toBe("");
    expect(draftReq.job.title).toBe("");
    expect(draftReq.job.description).toContain("Build reliable Go services");
    expect(draftReq.job.description).toContain("https://acme.example/careers");
    for (const leaked of ["Zqjarvisgiven", "Zqjarvisfamily", "742 Evergreen Terrace", "zqjarvislink", "zqjarvishandle", "zqjarvissite"]) {
      expect(draftReq.job.description).not.toContain(leaked);
    }
    expect(() => buildDraftRequest("Why Acme, Zqjarvisgiven?", dirtyJob, undefined, 0, loaded.idents)).toThrow();
    expect(() => buildDraftRequest("Confirm https://linkedin.com/in/zqjarvislink", dirtyJob, undefined, 0, loaded.idents)).toThrow();

    const suggestReq = buildSuggestRequest([
      { id: "q1", label: "Why Acme?", kind: "textarea" },
      { id: "q2", label: "Hello Zqjarvisgiven, why this role?", kind: "textarea" },
      { id: "q3", label: "Pick profile", kind: "choice", options: ["Yes", "https://github.com/zqjarvishandle"] },
      { id: "q4", label: "Pick address", kind: "choice", options: ["Yes", "742 Evergreen Terrace"] },
      { id: "q5", label: "Have you built Go services?", kind: "choice", options: ["Yes", "No"] },
    ], dirtyJob, loaded.idents);
    expect(suggestReq.fields.map(f => f.id)).toEqual(["q1", "q5"]);
    expect(suggestReq.job.company).toBe("");
    expect(suggestReq.job.title).toBe("");
    for (const leaked of ["Zqjarvisgiven", "Zqjarvisfamily", "742 Evergreen Terrace", "zqjarvislink", "zqjarvishandle", "zqjarvissite"]) {
      expect(suggestReq.job.description).not.toContain(leaked);
    }
  });

  test("loadPrivacyIdents fails closed when Jarvis is unreachable and uses bank-only when Jarvis is absent", async () => {
    const { loadPrivacyIdents } = await import("../src/privacy");
    const unreachable = await loadPrivacyIdents(bank, async () => ({ status: "not_run", note: "jarvis down" }));
    expect(unreachable).toEqual({ ok: false, note: "jarvis down" });

    const rejected = await loadPrivacyIdents(bank, async () => { throw new Error("timeout"); });
    expect(rejected.ok).toBe(false);

    const absent = await loadPrivacyIdents(bank, async () => ({ status: "not_run", absent: true, note: "unsupported" }));
    expect(absent.ok).toBe(true);
    if (!absent.ok) return;
    expect(isPersonalQuestion("Why Acme, Jordan Rivera?", absent.idents)).toBe(true);
  });

  test("content.ts wires fail-closed Jarvis contact loading into askDraft, draftJob, suggestAll, and resumeOffer", async () => {
    const { readFileSync } = await import("node:fs");
    const { join } = await import("node:path");
    const src = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
    const slice = (start: string, end: string) => {
      const a = src.indexOf(start);
      const b = src.indexOf(end, a + start.length);
      if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
      return src.slice(a, b);
    };
    const askDraftSrc = slice("async function askDraft(", "async function startDraft(");
    expect(askDraftSrc).toContain("loadContainmentContacts()");
    expect(askDraftSrc).toContain("if (!loadedContacts.ok)");

    const draftJobSrc = slice("async function draftJob(", "const suggestNotes =");
    expect(draftJobSrc).toContain("loadContainmentContacts()");
    expect(draftJobSrc).toContain("buildDraftRequest(question, job, maxWords, attempt, lastBank, contacts)");

    const suggestAllSrc = slice("async function suggestAll(", "async function fillChoice(");
    expect(suggestAllSrc).toContain("loadContainmentContacts()");
    expect(suggestAllSrc).toContain("if (!loadedContacts.ok)");
    expect(suggestAllSrc).toContain("buildSuggestRequest(fields, job, lastBank, contacts)");

    const resumeOfferSrc = slice("const resumeOffer = createResumeOffer(", "find: async () =>");
    expect(resumeOfferSrc).toContain("loadIdents: () => loadPagePrivacyIdents(");
  });
});
