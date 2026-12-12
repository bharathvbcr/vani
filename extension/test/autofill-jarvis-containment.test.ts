import { afterAll, beforeAll, describe, expect, test } from "bun:test";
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

  test("succeeds with empty contacts when Jarvis is absent (unsupported + jarvis_owns_contacts: false)", async () => {
    const res = await loadReviewContacts(async () =>
      readGet({ status: "not_run", note: "the check did not run", code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: false }),
    );
    expect(res).toEqual({ ok: true, contacts: {} });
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
      expect(res.note).toContain("bank executable is missing");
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

describe("AI Review redacts Jarvis-only PII after late Jarvis setup", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const savedGlobals = { chrome: g.chrome, browser: g.browser };
  let listener: Listener | undefined;
  let nativeCalls = 0;
  let nativeReply: (m: { op?: string; request?: { op?: string; key?: string } }) => unknown = () => undefined;

  beforeAll(async () => {
    g.browser = undefined;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendNativeMessage(_a: string, m: { op?: string; request?: { op?: string; key?: string } }, cb: (r: unknown) => void) {
          nativeCalls++;
          (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
          cb(nativeReply(m));
        },
        connectNative() { throw new Error("no host"); },
        lastError: undefined,
      },
      storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
      tabs: { onUpdated: { addListener() {} }, onRemoved: { addListener() {} }, query: async () => [], get: async (id: number) => ({ id }), sendMessage: async () => undefined },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: { addListener() {} } },
    };
    await import("../src/background.ts?autofill-containment");
  });

  afterAll(() => {
    g.chrome = savedGlobals.chrome;
    g.browser = savedGlobals.browser;
  });

  async function ask(msg: unknown, sender: object): Promise<unknown> {
    let out: unknown;
    let done: () => void = () => undefined;
    const answered = new Promise<void>(r => { done = r; });
    listener!(msg, sender, r => { out = r; done(); });
    await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
    return out;
  }

  test("fresh: true reviewAll contact fetches bypass cached unsupported from an earlier Fill and scrub all Jarvis-only PII", async () => {
    const page = { tab: { id: 12 }, frameId: 0, url: HREF };
    const unsupportedReply = {
      status: "not_run",
      note: "the check did not run",
      code: "unsupported",
      error: "contacts are not available here",
      jarvis_owns_contacts: false,
    };

    // 1. Earlier Fill before Jarvis is configured seeds the negative cache.
    nativeReply = () => unsupportedReply;
    expect(await ask({ type: "contacts", op: "get", key: "email" }, page)).toEqual(unsupportedReply);
    const afterSeed = nativeCalls;
    // Confirm the negative cache is active for non-fresh Fill reads.
    expect(await ask({ type: "contacts", op: "get", key: "email" }, page)).toEqual(unsupportedReply);
    expect(nativeCalls).toBe(afterSeed);

    // 2. User configures Jarvis; host now serves Jarvis-only contacts dynamically.
    nativeReply = m => {
      const key = m.request?.key;
      if (m.op === "contacts" && m.request?.op === "get" && key && key in JARVIS_ONLY_CONTACTS) {
        return { text: JARVIS_ONLY_CONTACTS[key] };
      }
      return { status: "missing" };
    };

    // 3. AI Review runs loadReviewContacts with fresh: true, bypassing the negative cache.
    const loaded = await loadReviewContacts(key =>
      ask({ type: "contacts", op: "get", key, fresh: true }, page).then(readGet),
    );
    expect(loaded).toEqual({ ok: true, contacts: JARVIS_ONLY_CONTACTS });
    expect(nativeCalls).toBe(afterSeed + Object.values(CONTACT_BY_ID).length);

    // 4. buildAutofillRequest scrubs all Jarvis-only contact sentinels.
    const res = buildAutofillRequest(
      [
        src(info("Welcome back, Zqjarvisgiven! Confirm role?")),
        src(info("Notes", { value: ["Contact Zqjarvisfamily at zqjarvis@example.invalid or +1 555 019 8888"] })),
        src(info("Office", { value: ["Zqjarviscity"] })),
        src(info("Region", { value: ["Zqjarviscountry"] })),
        src(info("Profile", { value: ["https://www.linkedin.com/in/zqjarvislink"] })),
        src(info("Handle", { value: ["zqjarvishandle"] })),
        src(info("Site", { value: ["https://zqjarvissite.example.invalid"] })),
        src(info("Years of Go", { value: ["7"] }), { filledBy: { key: "years of go", review: false } }),
      ],
      {
        provider: "claude-code",
        job: { company: "Acme", title: "Engineer", description: "Build distributed systems." },
        href: HREF,
        bank: bankOf([answer("years of go", ["7"])]),
        contacts: loaded.ok ? loaded.contacts : {},
      },
    );
    expect(res.ok).toBe(true);
    if (!res.ok) return;
    const json = JSON.stringify(res.built.request);
    for (const s of JARVIS_SENTINELS) {
      expect([s, json.toLowerCase().includes(s.toLowerCase())]).toEqual([s, false]);
    }
    expect(json).toContain("Years of Go");

    // 5. The live reply cleared the negative cache, so subsequent non-fresh Fill reads also see Jarvis.
    expect(await ask({ type: "contacts", op: "get", key: "email" }, page)).toEqual({ text: JARVIS_ONLY_CONTACTS.email });
  });
});
