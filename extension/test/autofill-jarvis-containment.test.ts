import { describe, expect, test } from "bun:test";
import { buildAutofillRequest, type ReviewSource } from "../src/autofilljob";
import { CONTACT_BY_ID, loadReviewContacts, readGet } from "../src/contacts";
import { askWithin, DEADLINE_REPLY } from "../src/nativewait";
import type { Answer, Bank, FieldInfo } from "../src/types";

// Synthetic sentinels only: none is real personal data.
const NOW = "2026-11-01T00:00:00.000Z";
const HREF = "https://boards.example.invalid/acme/1";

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

const JARVIS_SENTINELS = [
  "Zqjarvisgiven",
  "Zqjarvisfamily",
  "zqjarvis@example.invalid",
  "555 019 8888",
  "Zqjarviscity",
  "Zqjarviscountry",
  "zqjarvislink",
  "zqjarvishandle",
  "zqjarvissite",
];

describe("Jarvis-only contact containment in buildAutofillRequest", () => {
  test("scrubs and omits Jarvis-only contacts in fields, options, bank values, and job posting without emitting them into request.bank", () => {
    const bank = bankOf([
      answer("years of go", ["7"], { labels: ["Years of Go"] }),
      answer("referral note", ["Referred by Zqjarvisgiven"], { labels: ["Referral note"] }),
    ]);
    const sources: ReviewSource[] = [
      // Field whose label mentions Jarvis-only first name -> omitted whole
      src(info("Welcome back, Zqjarvisgiven! Confirm role?")),
      // Field whose dropdown option contains Jarvis-only handle -> omitted whole
      src(info("Select profile", { kind: "select", options: ["Primary (zqjarvishandle)", "Other"] })),
      // Neutral field whose value holds Jarvis-only last name -> value withheld
      src(info("Notes", { value: ["Contact Zqjarvisfamily for details"] })),
      // Neutral field whose value equals Jarvis-only city -> value withheld via heldValues
      src(info("Office preference", { value: ["Zqjarviscity"] })),
      // Neutral field whose value equals Jarvis-only country -> value withheld via heldValues
      src(info("Region", { value: ["Zqjarviscountry"] })),
      // Neutral field whose value holds Jarvis-only linkedin URL -> value withheld
      src(info("Portfolio link", { value: ["https://www.linkedin.com/in/zqjarvislink"] })),
      // Neutral field whose value holds Jarvis-only website -> value withheld
      src(info("Personal link", { value: ["https://zqjarvissite.example.invalid"] })),
      // Neutral field whose value holds Jarvis-only email -> value withheld
      src(info("Notification target", { value: ["zqjarvis@example.invalid"] })),
      // Neutral field whose value holds Jarvis-only phone -> value withheld
      src(info("Callback", { value: ["+1 555 019 8888"] })),
      // Non-personal field -> sent intact
      src(info("Years of Go", { value: ["7"] }), { filledBy: { key: "years of go", review: false } }),
    ];
    const job = {
      company: "Acme for Zqjarvisgiven",
      title: "Engineer (zqjarvishandle)",
      description: [
        "Build distributed systems.",
        "Prepared for Zqjarvisfamily.",
        "Reach zqjarvis@example.invalid or https://www.linkedin.com/in/zqjarvislink.",
        "Remote friendly.",
      ].join("\n"),
    };

    const res = buildAutofillRequest(sources, {
      provider: "claude-code",
      job,
      href: HREF,
      bank,
      contacts: JARVIS_ONLY_CONTACTS,
    });
    expect(res.ok).toBe(true);
    if (!res.ok) return;

    const json = JSON.stringify(res.built.request);
    for (const s of JARVIS_SENTINELS) {
      expect([s, json.toLowerCase().includes(s.toLowerCase())]).toEqual([s, false]);
    }

    // Non-personal data is preserved.
    expect(json).toContain("Years of Go");
    expect(res.built.request.job.description).toBe("Build distributed systems.\nRemote friendly.");
    expect(res.built.request.job.company).toBe("");
    expect(res.built.request.job.title).toBe("");

    // Synthesized Jarvis contacts are never emitted into request.bank or built.local.
    const bankKeys = res.built.request.bank.map(a => a.key);
    expect(bankKeys.sort()).toEqual(["referral note", "years of go"]);
    for (const k of ["first name", "last name", "given_name", "family_name", "email", "phone", "city", "country", "linkedin", "github", "website"]) {
      expect(res.built.bank.has(k)).toBe(false);
      expect(res.built.local.has(k)).toBe(false);
    }

    // The bank answer containing a Jarvis-only name has its value withheld.
    const refAnswer = res.built.request.bank.find(a => a.key === "referral note");
    expect(refAnswer?.value_withheld).toBe(true);
    expect(refAnswer?.value).toBeUndefined();

    // Omitted fields are gone; neutral fields holding Jarvis values are marked value_withheld.
    expect(res.built.request.fields.map(f => f.label)).toEqual([
      "Notes",
      "Office preference",
      "Region",
      "Portfolio link",
      "Personal link",
      "Notification target",
      "Callback",
      "Years of Go",
    ]);
    for (const f of res.built.request.fields) {
      if (f.label === "Years of Go") {
        expect(f.value).toEqual(["7"]);
        expect(f.value_withheld).toBeUndefined();
      } else {
        expect([f.label, f.value, f.value_withheld]).toEqual([f.label, undefined, true]);
      }
    }
  });

  test("city and country from Jarvis do not hide everyday options containing them, only withhold matching field values", () => {
    const res = buildAutofillRequest(
      [
        src(info("Preferred office", { kind: "select", options: ["Zqjarviscity", "Remote"], value: ["Remote"] })),
        src(info("Hub", { value: ["Zqjarviscity"] })),
        src(info("Years of Go", { value: ["7"] })),
      ],
      {
        provider: "claude-code",
        job: { company: "Acme", title: "Engineer", description: "Based in Zqjarviscity." },
        href: HREF,
        bank: bankOf([answer("years of go", ["7"])]),
        contacts: { city: "Zqjarviscity", country: "Zqjarviscountry" },
      },
    );
    expect(res.ok).toBe(true);
    if (!res.ok) return;
    // Matches existing personal-containment rule: places are heldValues, not identifying words.
    expect(res.built.request.fields.map(f => f.label)).toEqual(["Preferred office", "Hub", "Years of Go"]);
    expect(res.built.request.fields[0]!.options).toEqual(["Zqjarviscity", "Remote"]);
    expect(res.built.request.fields[0]!.value).toEqual(["Remote"]);
    expect(res.built.request.fields[1]!.value).toBeUndefined();
    expect(res.built.request.fields[1]!.value_withheld).toBe(true);
  });

  test("empty or absent contacts preserves bank-only containment", () => {
    const res = buildAutofillRequest(
      [src(info("Years of Go", { value: ["7"] }))],
      {
        provider: "claude-code",
        job: { company: "Acme", title: "Engineer", description: "Build." },
        href: HREF,
        bank: bankOf([answer("years of go", ["7"])]),
        contacts: {},
      },
    );
    expect(res.ok).toBe(true);
    if (!res.ok) return;
    expect(res.built.request.fields[0]!.value).toEqual(["7"]);
  });
});

describe("loadReviewContacts for reviewAll", () => {
  test("reads all nine CONTACT_BY_ID keys, keeps stored values, and skips missing keys", async () => {
    const seen: string[] = [];
    const stored: Record<string, string> = {
      given_name: "Zqjarvisgiven",
      email: "zqjarvis@example.invalid",
      github: "zqjarvishandle",
    };
    const res = await loadReviewContacts(async key => {
      seen.push(key);
      return key in stored ? { status: "value", text: stored[key]! } : { status: "missing" };
    });
    expect(seen.sort()).toEqual(Object.values(CONTACT_BY_ID).sort());
    expect(res).toEqual({ ok: true, contacts: stored });
  });

  test("succeeds with empty contacts after only 1 get call when Jarvis is absent (unsupported + jarvis_owns_contacts: false)", async () => {
    const seen: string[] = [];
    const res = await loadReviewContacts(async key => {
      seen.push(key);
      return readGet({ status: "not_run", note: "the check did not run", code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: false });
    });
    expect(res).toEqual({ ok: true, contacts: {} });
    expect(seen).toEqual([Object.values(CONTACT_BY_ID)[0]!]);
  });

  test("probes the first key before fetching the remaining 8 keys in parallel when Jarvis is present", async () => {
    const allKeys = Object.values(CONTACT_BY_ID);
    expect(allKeys.length).toBe(9);
    const started: string[] = [];
    let releaseFirst!: () => void;
    const firstDone = new Promise<void>(r => { releaseFirst = r; });
    let inFlightAfterFirst = 0;
    let maxInFlightAfterFirst = 0;

    const pending = loadReviewContacts(async key => {
      started.push(key);
      if (key === allKeys[0]) {
        await firstDone;
        return { status: "value", text: "Zqjarvisgiven" };
      }
      inFlightAfterFirst++;
      maxInFlightAfterFirst = Math.max(maxInFlightAfterFirst, inFlightAfterFirst);
      await Promise.resolve();
      inFlightAfterFirst--;
      return key === "email" ? { status: "value", text: "zqjarvis@example.invalid" } : { status: "missing" };
    });

    // While the first probe is still in flight, none of the remaining 8 keys have started.
    await Promise.resolve();
    expect(started).toEqual([allKeys[0]!]);

    releaseFirst();
    const res = await pending;
    expect(res).toEqual({ ok: true, contacts: { [allKeys[0]!]: "Zqjarvisgiven", email: "zqjarvis@example.invalid" } });
    expect(started.length).toBe(9);
    expect(maxInFlightAfterFirst).toBe(8);
  });

  test("fails closed immediately after 1 call when the first probe returns not_run without absent: true", async () => {
    const seen: string[] = [];
    const res = await loadReviewContacts(async key => {
      seen.push(key);
      return readGet({ status: "not_run", code: "unreachable", error: "the Vani Apply Mac app isn't reachable" });
    });
    expect(res.ok).toBe(false);
    expect(seen).toEqual([Object.values(CONTACT_BY_ID)[0]!]);
  });

  test("returns empty contacts with 0 calls when keys is empty", async () => {
    let calls = 0;
    const res = await loadReviewContacts(async () => { calls++; return { status: "missing" }; }, []);
    expect(res).toEqual({ ok: true, contacts: {} });
    expect(calls).toBe(0);
  });

  test("fails closed when any lookup returns not_run without absent: true", async () => {
    const res = await loadReviewContacts(async key => {
      if (key === "email") {
        return readGet({ status: "not_run", error: "inputs read failed: bank executable is missing", jarvis_owns_contacts: true });
      }
      return { status: "value", text: "Zqjarvisgiven" };
    });
    expect(res.ok).toBe(false);
    if (!res.ok) {
      expect(res.note).toContain("local contact storage is unavailable");
      expect(res.note).not.toContain("Zqjarvisgiven");
    }
  });

  test("fails closed when a lookup rejects or hits the askWithin deadline", async () => {
    const rejected = await loadReviewContacts(async key => {
      if (key === "phone") throw new Error("port disconnected");
      return { status: "missing" };
    });
    expect(rejected.ok).toBe(false);

    const timedOut = await loadReviewContacts(async () => {
      const reply = await askWithin(Date.now() - 1, async () => ({ text: "never" }));
      expect(reply).toEqual(DEADLINE_REPLY);
      return readGet(reply);
    });
    expect(timedOut.ok).toBe(false);
  });
});
