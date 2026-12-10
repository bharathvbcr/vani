import { describe, expect, test } from "bun:test";
import { buildAutofillRequest, type ReviewSource } from "../src/autofilljob";
import { CONTACT_BY_ID, NOT_RUN_NOTE, loadReviewContacts, readGet, type ContactGet } from "../src/contacts";
import type { Answer, Bank, FieldInfo } from "../src/types";

// Synthetic sentinels only: none is a real person's data.
const NOW = "2026-11-01T00:00:00.000Z";
const HREF = "https://boards.example.invalid/acme/1";
const JOB = { company: "Acme", title: "Engineer", description: "Build things." };

function info(label: string, over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over };
}

function answer(key: string, value: string[], over: Partial<Answer> = {}): Answer {
  return { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: NOW, review: false, ...over };
}

function bankOf(answers: Answer[]): Bank {
  return { version: 1, answers: Object.fromEntries(answers.map(a => [a.key, a])), settings: { captureSelfId: false, disabledHosts: [] } };
}

function src(i: FieldInfo, over: Partial<ReviewSource> = {}): ReviewSource {
  return { info: i, value: i.value, ...over };
}

function absent(json: string, sentinels: readonly string[]): void {
  const lower = json.toLowerCase();
  for (const s of sentinels) expect([s, lower.includes(s.toLowerCase())]).toEqual([s, false]);
}

describe("buildAutofillRequest with Jarvis-only contacts", () => {
  const jarvisContacts: Record<string, string> = {
    given_name: "Zqjarvisfirst",
    family_name: "Zqjarvislast",
    email: "zqjarvis@example.invalid",
    phone: "+1 555 019 4242",
    city: "Zqjarviscity",
    country: "Zqjarvisland",
    linkedin: "https://www.linkedin.com/in/zqjarvisli",
    github: "https://github.com/zqjarvisgh",
    website: "https://zqjarvissite.example.invalid",
  };
  const allSentinels = [
    "Zqjarvisfirst", "Zqjarvislast", "zqjarvis@example.invalid", "555 019 4242",
    "Zqjarviscity", "Zqjarvisland", "zqjarvisli", "zqjarvisgh", "zqjarvissite",
  ];

  test("omits fields, withholds values, scrubs posting lines, and excludes Jarvis contacts from request.bank", () => {
    const bank = bankOf([
      answer("years of go", ["7"], { labels: ["Years of Go"] }),
      answer("referral note", ["Referred by Zqjarvisfirst"], { labels: ["Referral note"] }),
      answer("note for Zqjarvislast", ["Keep out"], { labels: ["Note"] }),
    ]);
    const job = {
      company: "Acme for Zqjarvisfirst",
      title: "Senior Engineer (Zqjarvislast)",
      description: [
        "Build distributed systems.",
        "Contact Zqjarvisfirst for questions.",
        "Profile: https://github.com/zqjarvisgh",
        "Email zqjarvis@example.invalid to follow up.",
        "Work remotely from anywhere.",
      ].join("\n"),
    };
    const r = buildAutofillRequest([
      src(info("Thanks Zqjarvisfirst, what is your notice period?")),                                                    // omitted: label has Jarvis first name
      src(info("Who referred you?", { kind: "select", options: ["Zqjarvislast", "Nobody"] })),                         // omitted: option has Jarvis last name
      src(info("Profile check", { name: "https://github.com/zqjarvisgh" })),                                           // omitted: name attr has Jarvis GitHub URL
      src(info("Confirm https://www.linkedin.com/in/zqjarvisli is active?")),                                          // omitted: label has Jarvis LinkedIn URL
      src(info("Bio", { kind: "textarea", value: ["I am Zqjarvisfirst and my site is https://zqjarvissite.example.invalid"] })), // value withheld
      src(info("Current hub", { value: ["Zqjarviscity"] })),                                                           // value withheld via heldValues (city)
      src(info("Region", { value: ["Zqjarvisland"] })),                                                                // value withheld via heldValues (country)
      src(info("Direct line", { value: ["+1 555 019 4242"] })),                                                        // value withheld (phone)
      src(info("Years of Go", { value: ["7"] })),                                                                      // kept whole
    ], { provider: "claude-code", job, href: HREF, bank, contacts: jarvisContacts });

    expect(r.ok).toBe(true);
    if (!r.ok) return;
    const json = JSON.stringify(r.built.request);
    absent(json, allSentinels);

    // Synthesized Jarvis contacts must never enter request.bank.
    expect(r.built.request.bank.map(a => a.key).sort()).toEqual(["referral note", "years of go"]);
    expect(r.built.request.bank.find(a => a.key === "referral note")?.value_withheld).toBe(true);
    expect(r.built.request.bank.find(a => a.key === "years of go")?.value).toEqual(["7"]);

    // Fields containing Jarvis identifying info in label/options are omitted.
    const labels = r.built.request.fields.map(f => f.label);
    expect(labels).not.toContain("Thanks Zqjarvisfirst, what is your notice period?");
    expect(labels).not.toContain("Who referred you?");
    expect(labels).not.toContain("Confirm https://www.linkedin.com/in/zqjarvisli is active?");
    expect(labels).toContain("Years of Go");

    // Fields whose values hold Jarvis contacts (including city and country) are withheld.
    const byLabel = new Map(r.built.request.fields.map(f => [f.label, f]));
    for (const l of ["Bio", "Current hub", "Region", "Direct line"]) {
      expect([l, byLabel.get(l)?.value_withheld, byLabel.get(l)?.value]).toEqual([l, true, undefined]);
    }
    expect(byLabel.get("Years of Go")?.value).toEqual(["7"]);
    expect(byLabel.get("Years of Go")?.value_withheld).toBeUndefined();

    // Job posting scrubbed.
    expect(r.built.request.job.company).toBe("");
    expect(r.built.request.job.title).toBe("");
    expect(r.built.request.job.description).toBe("Build distributed systems.\nWork remotely from anywhere.");
  });

  test("handles missing, empty, whitespace, and unknown contact keys cleanly", () => {
    const r = buildAutofillRequest([
      src(info("Greeting for Zqonlyname")),
      src(info("Years of Go", { value: ["5"] })),
    ], {
      provider: "claude-code",
      job: JOB,
      href: HREF,
      bank: bankOf([]),
      contacts: {
        given_name: "  Zqonlyname  ",
        family_name: "   ",
        email: "",
        unknown_key: "ShouldBeIgnored",
      },
    });
    expect(r.ok).toBe(true);
    if (!r.ok) return;
    expect(r.built.request.fields.map(f => f.label)).toEqual(["Years of Go"]);
    expect(r.built.request.bank).toEqual([]);
    absent(JSON.stringify(r.built.request), ["Zqonlyname"]);
  });

  test("empty or omitted contacts leaves bank-only behavior intact", () => {
    const r = buildAutofillRequest([src(info("Years of Go", { value: ["5"] }))], {
      provider: "claude-code",
      job: JOB,
      href: HREF,
      bank: bankOf([answer("years of go", ["5"])]),
      contacts: {},
    });
    expect(r.ok).toBe(true);
    if (!r.ok) return;
    expect(r.built.request.fields[0]?.value).toEqual(["5"]);
    expect(r.built.request.bank.map(a => a.key)).toEqual(["years of go"]);
  });
});

describe("loadReviewContacts", () => {
  const allKeys = Object.values(CONTACT_BY_ID);

  test("fetches all nine catalog keys and returns only non-empty values when some keys are missing", async () => {
    const asked: string[] = [];
    const res = await loadReviewContacts(async key => {
      asked.push(key);
      if (key === "given_name") return { status: "value", text: " Zqada " };
      if (key === "email") return { status: "value", text: "zqada@example.invalid" };
      return { status: "missing" };
    });
    expect(asked.sort()).toEqual([...allKeys].sort());
    expect(asked.length).toBe(9);
    expect(res).toEqual({
      ok: true,
      contacts: { given_name: "Zqada", email: "zqada@example.invalid" },
    });
  });

  test("fails closed when any lookup returns not_run without absent: true", async () => {
    const res = await loadReviewContacts(async key => {
      if (key === "phone") return { status: "not_run", note: NOT_RUN_NOTE, owned: true };
      return { status: "value", text: "Zqval" };
    });
    expect(res).toEqual({ ok: false, note: NOT_RUN_NOTE });
  });

  test("fails closed when a lookup throws or rejects", async () => {
    const res = await loadReviewContacts(async key => {
      if (key === "github") throw new Error("port closed");
      return { status: "missing" };
    });
    expect(res).toEqual({ ok: false, note: NOT_RUN_NOTE });
  });

  test("proceeds with empty contacts on Safari no-Jarvis host (absent: true)", async () => {
    const safariReply = readGet({ code: "unsupported", error: "contacts not supported", jarvis_owns_contacts: false });
    expect(safariReply.status).toBe("not_run");
    expect(safariReply.absent).toBe(true);

    const res = await loadReviewContacts(async (): Promise<ContactGet> => safariReply);
    expect(res).toEqual({ ok: true, contacts: {} });
  });
});
