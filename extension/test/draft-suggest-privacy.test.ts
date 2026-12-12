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
});
