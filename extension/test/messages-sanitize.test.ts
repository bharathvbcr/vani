import { describe, expect, test } from "bun:test";
import { scrubContactTokens } from "../src/legal";
import { sanitizeDraftPayload, sanitizeJobStartPayload, scrubJobStartIdentifying } from "../src/messages";

describe("scrubContactTokens", () => {
  test("redacts email addresses and phone numbers while keeping URLs and prose", () => {
    const input = "Reach Ada at ada.lovelace@example.com or +1 (415) 555-0199 or 555-0100. See https://acme.example/careers (2021-2025).";
    const out = scrubContactTokens(input);
    expect(out).not.toContain("ada.lovelace@example.com");
    expect(out).not.toContain("415");
    expect(out).not.toContain("555-0199");
    expect(out).not.toContain("555-0100");
    expect(out).toContain("https://acme.example/careers");
    expect(out).toContain("2021-2025");
    expect(out).toContain("[redacted]");
  });
});

describe("request-boundary sanitizers", () => {
  test("sanitizeDraftPayload scrubs contact tokens from question and job fields", () => {
    const out = sanitizeDraftPayload(
      "Why do you want to work here? (Contact jane@example.com)",
      {
        company: "Acme Corp (415-555-0142)",
        title: "Staff Engineer — reply to hr@acme.example",
        description: "Build distributed Go services. Applicant email: applicant@personal.io, phone: +1 650-555-0198.",
      },
    );
    expect(out.question).not.toContain("jane@example.com");
    expect(out.job.company).not.toContain("415-555-0142");
    expect(out.job.title).not.toContain("hr@acme.example");
    expect(out.job.description).not.toContain("applicant@personal.io");
    expect(out.job.description).not.toContain("650-555-0198");
    expect(out.job.description).toContain("Build distributed Go services.");
  });

  test("sanitizeJobStartPayload scrubs suggest, draft, resume, and autofill payloads", () => {
    const suggest = sanitizeJobStartPayload("suggest", {
      job: {
        company: "Acme",
        title: "Engineer",
        description: "Work on Go systems. Leaked: ada@example.com and 415-555-0199.",
      },
      fields: [
        {
          id: "f1",
          label: "Confirm details for ada@example.com",
          kind: "choice",
          options: ["Yes (415-555-0199)", "No"],
        },
      ],
    }) as { job: { description: string }; fields: { id: string; label: string; options: string[] }[] };

    expect(suggest.job.description).not.toContain("ada@example.com");
    expect(suggest.job.description).not.toContain("415-555-0199");
    expect(suggest.fields[0]!.id).toBe("f1");
    expect(suggest.fields[0]!.label).not.toContain("ada@example.com");
    expect(suggest.fields[0]!.options[0]).not.toContain("415-555-0199");
    expect(suggest.fields[0]!.options[1]).toBe("No");

    const resume = sanitizeJobStartPayload("resume", {
      job: {
        company: "Acme",
        title: "Staff Go Engineer",
        description: "Distributed systems role. Contact: user@example.org / +44 20 7946 0958.",
      },
    }) as { job: { description: string } };
    expect(resume.job.description).not.toContain("user@example.org");
    expect(resume.job.description).not.toContain("7946");
    expect(resume.job.description).toContain("Distributed systems role.");
  });

  test("sanitizeJobStartPayload preserves resumeJob tracked keys and autofill URLs/timestamps", () => {
    const resumeJob = sanitizeJobStartPayload("resumeJob", { key: "gh:acme:4123456789" }) as { key: string };
    expect(resumeJob.key).toBe("gh:acme:4123456789");

    const autofill = sanitizeJobStartPayload("autofill", {
      v: 1,
      provider: "manvi",
      job: {
        company: "Acme",
        title: "Engineer",
        description: "Role text with leak@example.com",
        url: "https://boards.greenhouse.io/acme/jobs/4123456789",
      },
      fields: [{ id: "a0", label: "Years of Go", kind: "text", fill: { state: "none" } }],
      bank: [{ key: "years_go", value: ["8"], updated_at: "2026-12-09T12:00:00.000Z" }],
    }) as { job: { description: string; url: string }; bank: { key: string; updated_at: string }[] };

    expect(autofill.job.url).toBe("https://boards.greenhouse.io/acme/jobs/4123456789");
    expect(autofill.job.description).not.toContain("leak@example.com");
    expect(autofill.bank[0]!.updated_at).toBe("2026-12-09T12:00:00.000Z");
  });

  test("scrubJobStartIdentifying scrubs resume job fields and rejects when description becomes empty", () => {
    const scrubbed = scrubJobStartIdentifying(
      "resume",
      {
        job: {
          company: "Acme in Zqjarviscity",
          title: "Staff Engineer (Zqjarvisgiven)",
          description: [
            "Build distributed Go services.",
            "Prepared for Zqjarvisgiven in Zqjarviscountry.",
            "Docs: https://acme.example/eng",
          ].join("\n"),
        },
      },
      ["zqjarvisgiven", "zqjarviscity", "zqjarviscountry"],
    );
    expect(scrubbed.ok).toBe(true);
    if (scrubbed.ok) {
      const req = scrubbed.request as { job: { company: string; title: string; description: string } };
      expect(req.job.company).toBe("");
      expect(req.job.title).toBe("");
      expect(req.job.description).toContain("Build distributed Go services.");
      expect(req.job.description).toContain("https://acme.example/eng");
      expect(req.job.description).not.toContain("Zqjarvisgiven");
      expect(req.job.description).not.toContain("Zqjarviscountry");
    }

    const empty = scrubJobStartIdentifying(
      "resume",
      { job: { company: "Acme", title: "Engineer", description: "Only line mentions Zqjarvisgiven." } },
      ["zqjarvisgiven"],
    );
    expect(empty.ok).toBe(false);
    if (!empty.ok) expect(empty.code).toBe("bad_request");
  });
});
