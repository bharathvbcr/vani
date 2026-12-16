// Privacy boundary for `ingestJobs` in background.ts:
// - Scrubs page title, job fields, and URLs against both answer-bank identifying words and Jarvis contacts.
// - Fails closed when the answer bank or Jarvis contacts cannot be read.
// - Keeps browser-only encrypted vault users protected (locked fails closed; unlocked scrubs in memory).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { resetHome } from "../src/store";
import { deriveVaultKey, encryptBank, generateSalt } from "../src/vault";
import { type Answer, type Bank, emptyBank } from "../src/types";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
let localGetFails: string | null = null;
const nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        if (nativeReply) {
          const out = nativeReply(m);
          if (out !== undefined) {
            runtime.lastError = undefined;
            cb(out);
            return;
          }
        }
        runtime.lastError = { message: "host not found" };
        cb(undefined);
        runtime.lastError = undefined;
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => localGetFails
          ? Promise.reject(new Error(localGetFails))
          : Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: undefined,
    },
    tabs: {
      onUpdated: on,
      onRemoved: on,
      query: async () => [],
      get: async () => { throw new Error("No tab"); },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown> {
  let reply: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return reply;
}

const makeAnswer = (key: string, label: string, kind: Answer["kind"], value: string): Answer => ({
  key,
  labels: [label],
  kind,
  value: [value],
  sensitivity: "standard",
  signatures: [],
  uses: 1,
  fills: 1,
  updatedAt: "2026-10-01T00:00:00Z",
  review: false,
});

function bankWith(answers: Answer[]): Bank {
  const b = emptyBank();
  for (const a of answers) b.answers[a.key] = a;
  return b;
}

const sampleIngest = (over: Record<string, unknown> = {}) => ({
  type: "ingestJobs",
  page: {
    url: "https://careers.acme.example/search?q=staff+engineer&location=Remote&email=zephyr@personal.example&token=secret123&applicant_name=Zephyrine",
    title: "Jobs for Zephyrine",
  },
  saveSearch: true,
  jobs: [
    {
      title: "Staff Engineer",
      company: "Acme Corp",
      location: "Remote",
      url: "https://careers.acme.example/jobs/42?department=eng&session_id=sess999&user=zephyrine&utm_source=x",
      snippet: "Great role for distributed systems.\nWelcome back Zephyrine!\nContact alex.jarvis@jarvis.example for details.\nBuild reliable services.",
    },
  ],
  ...over,
});

beforeEach(async () => {
  local = {};
  localGetFails = null;
  nativeSent.length = 0;
  nativeReply = undefined;
  await ask({ type: "vaultLock" });
  await resetHome();
  nativeSent.length = 0;
});

function contactsReply(values: Record<string, string>, m: Record<string, unknown>): unknown {
  const req = m.request as { op?: string; key?: string } | undefined;
  const k = req?.key ?? "";
  if (k in values && values[k] !== "") return { status: "value", text: values[k] };
  return { status: "missing" };
}

describe("ingestJobs privacy boundary in background", () => {
  test("scrubs bank-only identifying words, Jarvis contacts, and sensitive URL params before sending jobsIngest", async () => {
    const bank = bankWith([
      makeAnswer("preferred_name", "Preferred name", "text", "Zephyrine Quicksilver"),
      makeAnswer("email", "Email", "email", "zephyr@personal.example"),
    ]);
    nativeReply = (m) => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") return { ok: true, rev: 1, bank };
      if (m.op === "contacts") return contactsReply({ email: "alex.jarvis@jarvis.example" }, m);
      if (m.op === "jobsIngest") return { ok: true, queued: 1, duplicates: 0, rejected: [], search: { status: "added" }, analysis: "daemon" };
      return { ok: false, error: `unexpected op ${String(m.op)}` };
    };

    const reply = await ask(sampleIngest());
    expect(reply).toMatchObject({ queued: 1 });

    const sent = nativeSent.find(m => m.op === "jobsIngest");
    expect(sent).toBeDefined();
    const page = sent!.page as { url: string; title: string };
    expect(page.url).toBe("https://careers.acme.example/search?q=staff+engineer&location=Remote");
    expect(page.title).toBe("");

    const jobs = sent!.jobs as Array<{ title: string; company: string; location: string; url: string; snippet: string }>;
    expect(jobs).toHaveLength(1);
    expect(jobs[0]!.url).toBe("https://careers.acme.example/jobs/42?department=eng");
    expect(jobs[0]!.snippet).toBe("Great role for distributed systems.\nBuild reliable services.");
    expect(JSON.stringify(sent)).not.toContain("Zephyrine");
    expect(JSON.stringify(sent)).not.toContain("zephyr@personal.example");
    expect(JSON.stringify(sent)).not.toContain("alex.jarvis@jarvis.example");
    expect(JSON.stringify(sent)).not.toContain("secret123");
    expect(JSON.stringify(sent)).not.toContain("sess999");
  });

  test("refuses jobs whose URL path leaks owner identity and omits them while keeping clean jobs", async () => {
    const bank = bankWith([
      makeAnswer("full_name", "Full name", "text", "Zephyrine Quicksilver"),
    ]);
    nativeReply = (m) => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") return { ok: true, rev: 1, bank };
      if (m.op === "contacts") return contactsReply({}, m);
      if (m.op === "jobsIngest") return { ok: true, queued: 1, duplicates: 0, rejected: [], search: { status: "not_requested" }, analysis: "next_run" };
      return { ok: false, error: "unexpected" };
    };

    const reply = await ask(sampleIngest({
      saveSearch: false,
      page: { url: "https://careers.acme.example/search?q=go", title: "Go roles" },
      jobs: [
        { title: "Role A", company: "Acme", location: "Remote", url: "https://careers.acme.example/candidates/zephyrine/jobs/1", snippet: "Clean" },
        { title: "Role B", company: "Acme", location: "Remote", url: "https://careers.acme.example/jobs/2", snippet: "Clean" },
      ],
    }));
    expect(reply).toMatchObject({ queued: 1 });
    const sent = nativeSent.find(m => m.op === "jobsIngest");
    const jobs = sent!.jobs as Array<{ url: string }>;
    expect(jobs.map(j => j.url)).toEqual(["https://careers.acme.example/jobs/2"]);
  });

  test("refuses the batch when the page URL path leaks owner identity", async () => {
    const bank = bankWith([
      makeAnswer("full_name", "Full name", "text", "Zephyrine Quicksilver"),
    ]);
    nativeReply = (m) => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") return { ok: true, rev: 1, bank };
      if (m.op === "contacts") return contactsReply({}, m);
      return { ok: false, error: "unexpected" };
    };

    const reply = await ask(sampleIngest({
      page: { url: "https://careers.acme.example/u/zephyrine/saved", title: "Saved" },
    }));
    expect(reply).toHaveProperty("error");
    expect(nativeSent.some(m => m.op === "jobsIngest")).toBe(false);
  });

  test("fails closed when the Mac app bank cannot be read", async () => {
    nativeReply = (m) => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") return { ok: false, error: "bank unreadable" };
      if (m.op === "contacts") return contactsReply({}, m);
      return { ok: false, error: "unexpected" };
    };

    const reply = await ask(sampleIngest());
    expect(reply).toHaveProperty("error");
    expect(nativeSent.some(m => m.op === "jobsIngest")).toBe(false);
  });

  test("fails closed when Jarvis contacts cannot be read", async () => {
    const bank = bankWith([]);
    nativeReply = (m) => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") return { ok: true, rev: 1, bank };
      if (m.op === "contacts") return { error: "jarvis unavailable" };
      return { ok: false, error: "unexpected" };
    };

    const reply = await ask(sampleIngest());
    expect(reply).toHaveProperty("error");
    expect(nativeSent.some(m => m.op === "jobsIngest")).toBe(false);
  });

  test("browser-only encrypted vault mode: fails closed when locked, scrubs in memory when unlocked", async () => {
    const bank = bankWith([
      makeAnswer("preferred_name", "Preferred name", "text", "Zephyrine Quicksilver"),
    ]);
    const salt = generateSalt();
    const key = await deriveVaultKey("correct-horse-passphrase", salt, 1000);
    const enc = await encryptBank(bank, key, salt, 1000);
    local = {
      vaniBank: enc,
      vaniVaultPref: "encrypted",
    };

    nativeReply = (m) => {
      if (m.op === "contacts") return contactsReply({}, m);
      if (m.op === "jobsIngest") return { ok: true, queued: 1, duplicates: 0, rejected: [], search: { status: "added" }, analysis: "daemon" };
      return undefined;
    };

    // Locked vault must fail closed before jobsIngest is sent.
    const lockedReply = await ask(sampleIngest());
    expect(lockedReply).toHaveProperty("error");
    expect(nativeSent.some(m => m.op === "jobsIngest")).toBe(false);

    // Unlocking keeps decrypted bank strictly in memory and scrubs ingestJobs.
    const unlocked = await ask({ type: "vaultUnlock", passphrase: "correct-horse-passphrase" });
    expect(unlocked).toMatchObject({ ok: true });
    nativeSent.length = 0;

    const okReply = await ask(sampleIngest());
    expect(okReply).toMatchObject({ queued: 1 });
    const sent = nativeSent.find(m => m.op === "jobsIngest");
    expect(sent).toBeDefined();
    expect(JSON.stringify(sent)).not.toContain("Zephyrine");
    // No bank export or native put was called in local vault mode.
    expect(nativeSent.some(m => m.op === "put")).toBe(false);
  });
});
