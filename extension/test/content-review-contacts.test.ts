// Integration tests for reviewAll in the real content script over test/fakepage.ts:
// verifies Jarvis contacts.get lookup before buildAutofillRequest, scrubbing of outgoing jobStart requests,
// fail-closed abort when Jarvis returns not_run without absent: true, and proceeding when absent: true (Safari no-Jarvis).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { CONTACT_BY_ID, NOT_RUN_NOTE } from "../src/contacts";
import { emptyBank } from "../src/types";
import { createFakePage, press } from "./fakepage";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome };

const page = createFakePage(
  "https://forms.example/apply",
  ["Thanks Zqjarvisfirst, what is your notice period?", "Bio", "Years of Go"],
  {
    "@context": "https://schema.org",
    "@type": "JobPosting",
    title: "Engineer for Zqjarvislast",
    hiringOrganization: { name: "Acme" },
    description: "Build great tools.\nReach Zqjarvisfirst at zqjarvis@example.invalid.\nRemote friendly.",
  },
);

let contactsResponder: (key: string, budgetMs?: number) => unknown = () => ({ status: "missing" });
let contactsGets: Array<{ key: string; budgetMs?: number }> = [];
let jobStarts: Array<{ kind: string; request: Record<string, unknown> }> = [];
let bankData = emptyBank();

const settle = async (ms: number): Promise<void> => { await new Promise(r => setTimeout(r, ms)); };

function reviewBtn() {
  return page.made.find(e => e.localName === "button" && e.textContent === "Review");
}

function setFieldValues(values: Record<string, string>): void {
  const inputs = page.doc.querySelectorAll("*") as Array<{ getAttribute(n: string): string | null; value: string }>;
  for (const el of inputs) {
    const label = el.getAttribute("aria-label") ?? "";
    if (Object.hasOwn(values, label)) el.value = values[label]!;
  }
}

beforeAll(async () => {
  page.install();
  g.chrome = {
    storage: {
      local: {
        get: () => Promise.resolve({}),
        set: () => Promise.resolve(),
      },
    },
    runtime: {
      onMessage: { addListener(_cb: Listener) {} },
      sendMessage(msg: Record<string, unknown>) {
        if (msg.type === "getBank") return Promise.resolve({ bank: bankData });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        if (msg.type === "contacts" && msg.op === "get") {
          const key = String(msg.key ?? "");
          const budgetMs = typeof msg.budgetMs === "number" ? msg.budgetMs : undefined;
          contactsGets.push({ key, budgetMs });
          return Promise.resolve(contactsResponder(key, budgetMs));
        }
        if (msg.type === "jobStart") {
          jobStarts.push({ kind: String(msg.kind ?? ""), request: msg.request as Record<string, unknown> });
          return Promise.resolve({ error: "test stop" });
        }
        if (msg.type === "jobPoll") {
          return Promise.resolve({ done: true, reply: { provider: "claude-code", fields: [], withheld: 0 } });
        }
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content.ts?review-contacts");
  // Trigger an input scan so the panel (including the Review button) mounts.
  for (const fn of page.docListeners.input ?? []) fn({ type: "input", target: null });
  await settle(450);
});

afterAll(() => {
  page.restore();
  g.chrome = saved.chrome;
});

beforeEach(() => {
  contactsGets = [];
  jobStarts = [];
  page.texts.length = 0;
  bankData = emptyBank();
  setFieldValues({
    "Thanks Zqjarvisfirst, what is your notice period?": "",
    "Bio": "Hi, I am Zqjarvisfirst (https://github.com/zqjarvisgh).",
    "Years of Go": "6",
  });
});

describe("reviewAll Jarvis contact scrubbing", () => {
  test("fetches all nine catalog keys via contacts.get with bounded timeout and scrubs Jarvis values before jobStart", async () => {
    const store: Record<string, string> = {
      given_name: "Zqjarvisfirst",
      family_name: "Zqjarvislast",
      email: "zqjarvis@example.invalid",
      github: "https://github.com/zqjarvisgh",
    };
    contactsResponder = key => (Object.hasOwn(store, key) ? { text: store[key] } : { status: "missing" });

    const btn = reviewBtn();
    expect(btn).toBeDefined();
    press(btn);
    await settle(150);

    // All 9 catalog keys fetched with a bounded budgetMs.
    expect(contactsGets.map(c => c.key).sort()).toEqual(Object.values(CONTACT_BY_ID).sort());
    for (const c of contactsGets) {
      expect(typeof c.budgetMs).toBe("number");
      expect(c.budgetMs!).toBeGreaterThan(0);
      expect(c.budgetMs!).toBeLessThanOrEqual(10_000);
    }

    // One autofill jobStart sent, with zero Jarvis values anywhere in the serialized request.
    expect(jobStarts.length).toBe(1);
    expect(jobStarts[0]!.kind).toBe("autofill");
    const req = jobStarts[0]!.request as {
      job: { title: string; description: string };
      fields: Array<{ label: string; value?: string[]; value_withheld?: boolean }>;
      bank: Array<{ key: string }>;
    };
    const json = JSON.stringify(req).toLowerCase();
    for (const s of ["zqjarvisfirst", "zqjarvislast", "zqjarvis@example.invalid", "zqjarvisgh"]) {
      expect([s, json.includes(s)]).toEqual([s, false]);
    }
    expect(req.bank).toEqual([]);
    expect(req.fields.map(f => f.label)).toEqual(["Bio", "Years of Go"]);
    expect(req.fields[0]?.value_withheld).toBe(true);
    expect(req.fields[0]?.value).toBeUndefined();
    expect(req.fields[1]?.value).toEqual(["6"]);
    expect(req.job.title).toBe("");
    expect(req.job.description).toBe("Build great tools.\nRemote friendly.");
    expect(btn.disabled).toBe(false);
  });

  test("aborts Review before jobStart and notifies the user when Jarvis returns not_run without absent: true", async () => {
    contactsResponder = key =>
      key === "email"
        ? { error: "jarvis unreachable", jarvis_owns_contacts: true }
        : { status: "missing" };

    const btn = reviewBtn();
    expect(btn).toBeDefined();
    press(btn);
    await settle(150);

    expect(jobStarts.length).toBe(0);
    expect(page.texts.some(t => t.includes(NOT_RUN_NOTE))).toBe(true);
    expect(btn.disabled).toBe(false);
  });

  test("proceeds with answer-bank containment on a Safari no-Jarvis host (absent: true)", async () => {
    contactsResponder = () => ({ code: "unsupported", error: "contacts unsupported", jarvis_owns_contacts: false });
    bankData = {
      version: 1,
      answers: {
        "first name": {
          key: "first name",
          labels: ["First name"],
          kind: "text",
          value: ["Zqjarvisfirst"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: "2026-11-01T00:00:00.000Z",
          review: false,
        },
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };

    const btn = reviewBtn();
    expect(btn).toBeDefined();
    press(btn);
    await settle(150);

    expect(jobStarts.length).toBe(1);
    const json = JSON.stringify(jobStarts[0]!.request).toLowerCase();
    expect(json.includes("zqjarvisfirst")).toBe(false);
    expect(btn.disabled).toBe(false);
  });
});
