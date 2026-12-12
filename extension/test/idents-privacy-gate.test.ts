import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { buildAutofillRequest } from "../src/autofilljob";
import { loadIdentifyingWords, readGet, readIdents } from "../src/contacts";
import { buildDraftRequest } from "../src/draft";
import { sanitizeDraftPayload, sanitizeJobStartPayload } from "../src/messages";
import { contactIdentifyingWords, mergeIdentifyingWords } from "../src/privacy";
import { buildSuggestRequest } from "../src/suggestjob";
import type { Bank, FieldInfo } from "../src/types";

const SENTINEL_FIRST = "Zqfirstalpha";
const SENTINEL_LAST = "Zqlastbeta";
const SENTINEL_HANDLE = "zqhandle99";
const SENTINEL_CUSTOM = "Zqcustomterm";

const emptyBank: Bank = { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } };

function textField(label: string, value: string[] = []): FieldInfo {
  return {
    kind: "text",
    label,
    name: "q",
    autocomplete: "",
    automationId: "",
    options: [],
    required: false,
    value,
  };
}

describe("contacts.idents & loadIdentifyingWords", () => {
  test("readIdents parses words and rev from the host", () => {
    const r = readIdents({ words: [SENTINEL_FIRST.toLowerCase(), SENTINEL_CUSTOM.toLowerCase()], rev: "abc123" });
    expect(r).toEqual({
      ok: true,
      words: [SENTINEL_FIRST.toLowerCase(), SENTINEL_CUSTOM.toLowerCase()],
      rev: "abc123",
    });
  });

  test("loadIdentifyingWords treats absent Jarvis as empty words without error", async () => {
    const r = await loadIdentifyingWords(
      async () => ({
        error: "jarvis not configured",
        code: "unsupported",
        jarvis_owns_contacts: false,
      }),
      async () => ({ status: "missing" }),
    );
    expect(r).toEqual({ ok: true, words: [], rev: "", absent: true });
  });

  test("loadIdentifyingWords falls back to per-key loadReviewContacts on older host bad_request or unsupported", async () => {
    for (const code of ["bad_request", "E_BAD_REQUEST", "unsupported"]) {
      const seenKeys: string[] = [];
      const r = await loadIdentifyingWords(
        async () => ({ error: "unknown contacts op", code }),
        async (key) => {
          seenKeys.push(key);
          if (key === "given_name") return readGet({ text: SENTINEL_FIRST });
          if (key === "family_name") return readGet({ text: SENTINEL_LAST });
          if (key === "github") return readGet({ text: SENTINEL_HANDLE });
          return readGet({ status: "missing" });
        },
      );
      expect(r.ok).toBe(true);
      if (r.ok) {
        expect(r.words).toContain(SENTINEL_FIRST.toLowerCase());
        expect(r.words).toContain(SENTINEL_LAST.toLowerCase());
        expect(r.words).toContain(SENTINEL_HANDLE.toLowerCase());
      }
      expect(seenKeys).toContain("given_name");
      expect(seenKeys).toContain("github");
    }
  });

  test("loadIdentifyingWords fails closed when Jarvis is unavailable", async () => {
    const r = await loadIdentifyingWords(
      async () => ({ error: "jarvis is unavailable", code: "unavailable" }),
      async () => ({ status: "missing" }),
    );
    expect(r.ok).toBe(false);
    if (!r.ok) {
      expect(r.code).toBe("unavailable");
    }
  });
});

describe("privacy helpers & request builders with extraIdents", () => {
  const hostIdents = mergeIdentifyingWords(
    contactIdentifyingWords({ given_name: SENTINEL_FIRST, family_name: SENTINEL_LAST, github: SENTINEL_HANDLE }),
    [SENTINEL_CUSTOM.toLowerCase()],
  );

  test("buildDraftRequest scrubs host identifying words and custom terms from job posting and rejects personal questions", () => {
    const req = buildDraftRequest(
      "Why do you want to work on distributed systems here?",
      {
        company: `Acme (${SENTINEL_FIRST})`,
        title: "Staff Engineer",
        description: `Line 1: build distributed systems at scale with a strong engineering team.\nLine 2: contact ${SENTINEL_HANDLE} or ${SENTINEL_CUSTOM} for details.\nLine 3: collaborate with teammates across the platform.`,
      },
      120,
      0,
      emptyBank,
      hostIdents,
    );
    const json = JSON.stringify(req);
    expect(json).not.toContain(SENTINEL_FIRST);
    expect(json).not.toContain(SENTINEL_LAST);
    expect(json).not.toContain(SENTINEL_HANDLE);
    expect(json).not.toContain(SENTINEL_CUSTOM);

    expect(() =>
      buildDraftRequest(
        `Why does ${SENTINEL_FIRST} want this role?`,
        {
          company: "Acme",
          title: "Staff Engineer",
          description: "Build distributed systems at scale with a strong engineering team.",
        },
        120,
        0,
        emptyBank,
        hostIdents,
      ),
    ).toThrow(/personal or contact/);
  });

  test("buildSuggestRequest scrubs host identifying words and drops fields containing them", () => {
    const req = buildSuggestRequest(
      [
        { id: "f1", label: `Tell us about ${SENTINEL_HANDLE}`, kind: "text", maxChars: 300 },
        { id: "f2", label: "Describe a technical challenge you solved", kind: "textarea", maxChars: 500 },
      ],
      {
        company: "Acme",
        title: "Staff Engineer",
        description: `Great team building reliable infrastructure.\nReach ${SENTINEL_FIRST} ${SENTINEL_LAST} or ${SENTINEL_CUSTOM} directly.\nApply today.`,
      },
      emptyBank,
      hostIdents,
    );
    expect(req.fields.map((f) => f.id)).toEqual(["f2"]);
    const json = JSON.stringify(req);
    expect(json).not.toContain(SENTINEL_FIRST);
    expect(json).not.toContain(SENTINEL_LAST);
    expect(json).not.toContain(SENTINEL_HANDLE);
    expect(json).not.toContain(SENTINEL_CUSTOM);
  });

  test("buildAutofillRequest merges extraIdents to scrub fields and posting", () => {
    const built = buildAutofillRequest(
      [
        {
          id: "f1",
          info: textField("Project summary", [`Built with ${SENTINEL_CUSTOM} and ${SENTINEL_HANDLE}`]),
          value: [`Built with ${SENTINEL_CUSTOM} and ${SENTINEL_HANDLE}`],
          match: null,
        },
      ],
      {
        job: {
          company: "Acme",
          title: "Staff Engineer",
          description: `Role details for backend systems.\nContact ${SENTINEL_CUSTOM} for questions.`,
        },
        bank: emptyBank,
        extraIdents: hostIdents,
      },
    );
    expect(built.ok).toBe(true);
    if (built.ok) {
      const json = JSON.stringify(built.built.request);
      expect(json).not.toContain(SENTINEL_CUSTOM);
      expect(json).not.toContain(SENTINEL_HANDLE);
    }
  });

  test("sanitizeDraftPayload and sanitizeJobStartPayload scrub all outbound kinds", () => {
    const d = sanitizeDraftPayload(
      `Why ${SENTINEL_FIRST}?`,
      { company: "Acme", title: "Eng", description: `See ${SENTINEL_CUSTOM}\nSafe line` },
      hostIdents,
    );
    expect(d.question).toBe("");
    expect(JSON.stringify(d)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(d)).not.toContain(SENTINEL_CUSTOM);

    const s = sanitizeJobStartPayload(
      "suggest",
      {
        job: { company: "Acme", title: "Eng", description: `Ping ${SENTINEL_CUSTOM}\nKeep me` },
        fields: [
          { id: "f1", label: `Notes for ${SENTINEL_FIRST}`, options: [`Opt ${SENTINEL_HANDLE}`, "Safe"] },
          { id: "f2", label: "Why us?" },
        ],
      },
      hostIdents,
    );
    expect(JSON.stringify(s)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(s)).not.toContain(SENTINEL_HANDLE);
    expect(JSON.stringify(s)).not.toContain(SENTINEL_CUSTOM);

    const a = sanitizeJobStartPayload(
      "autofill",
      {
        job: { company: "Acme", title: "Eng", description: `Ping ${SENTINEL_CUSTOM}\nKeep me` },
        fields: [{ id: "f1", label: "About", value: [`${SENTINEL_FIRST} ${SENTINEL_LAST}`], options: [`Opt ${SENTINEL_HANDLE}`] }],
        bank: [{ key: "about", labels: [`About ${SENTINEL_FIRST}`], value: [`By ${SENTINEL_CUSTOM}`] }],
      },
      hostIdents,
    );
    expect(JSON.stringify(a)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(a)).not.toContain(SENTINEL_LAST);
    expect(JSON.stringify(a)).not.toContain(SENTINEL_HANDLE);
    expect(JSON.stringify(a)).not.toContain(SENTINEL_CUSTOM);
  });
});

describe("background centralized privacy gate & memory-only cache", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, browser: g.browser };
  let listener: Listener | undefined;
  let nativeSent: Array<Record<string, unknown>> = [];
  let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;
  let storageSetCalls: Array<Record<string, unknown>> = [];
  const EXT = "chrome-extension://testextensionididentsxxxxxxxxxx/";
  const pageSender = { tab: { id: 42 }, frameId: 0, url: "https://jobs.example.com/apply" };
  const popupSender = {};

  async function ask(msg: unknown, sender: object = pageSender): Promise<Record<string, unknown>> {
    const replies: unknown[] = [];
    let done: () => void = () => undefined;
    const answered = new Promise<void>((r) => { done = r; });
    listener!(msg, sender, (r) => { replies.push(r); done(); });
    await Promise.race([answered, new Promise((r) => setTimeout(r, 2000))]);
    return (replies[0] ?? {}) as Record<string, unknown>;
  }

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
            runtime.lastError = undefined;
            cb(nativeReply(m));
            return;
          }
          runtime.lastError = { message: "host not found" };
          cb(undefined);
          runtime.lastError = undefined;
        },
        connectNative() {
          const msgListeners: Array<(r: unknown) => void> = [];
          const discListeners: Array<() => void> = [];
          return {
            onMessage: { addListener(cb: (r: unknown) => void) { msgListeners.push(cb); } },
            onDisconnect: { addListener(cb: () => void) { discListeners.push(cb); } },
            postMessage(m: Record<string, unknown>) {
              nativeSent.push(m);
              if (nativeReply) {
                const reply = nativeReply(m);
                queueMicrotask(() => { for (const cb of msgListeners) cb(reply); });
              } else {
                queueMicrotask(() => { for (const cb of discListeners) cb(); });
              }
            },
            disconnect() {},
          };
        },
        getURL: (p: string) => EXT + p,
        lastError: undefined,
      },
      storage: {
        local: {
          get: async () => ({}),
          set: async (items: Record<string, unknown>) => { storageSetCalls.push(items); },
          remove: async () => undefined,
        },
        session: undefined,
      },
      tabs: {
        onUpdated: on,
        onRemoved: on,
        query: async () => [],
        get: async () => { throw new Error("no tab"); },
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

  beforeEach(async () => {
    // Clear cache by issuing a contacts put from popup.
    nativeReply = () => ({ ok: true });
    await ask({ type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, popupSender);
    nativeSent = [];
    storageSetCalls = [];
    nativeReply = undefined;
  });

  test("scrubs outbound draft, jobStart(draft/suggest/autofill), caches in memory only, and invalidates on put/import", async () => {
    let identsCalls = 0;
    let currentWords = [SENTINEL_FIRST.toLowerCase(), SENTINEL_CUSTOM.toLowerCase()];
    nativeReply = (m) => {
      if (m.op === "contacts") {
        const req = m.request as { op?: string };
        if (req.op === "idents") {
          identsCalls++;
          return { words: currentWords, rev: `rev-${identsCalls}` };
        }
        return { ok: true };
      }
      if (m.op === "draft") return { draft: "Great fit for this role.", model: "manvi" };
      if (m.op === "jobStart") return { job: "j-1" };
      return { ok: true };
    };

    // 1. Outbound draft: fetches idents once and scrubs job description before calling native.
    const r1 = await ask({
      type: "draft",
      question: "Why do you want to join this engineering team?",
      job: {
        company: `Acme ${SENTINEL_FIRST}`,
        title: "Eng",
        description: `Secret ${SENTINEL_CUSTOM}\nWe build reliable distributed systems at scale with a collaborative engineering team.`,
        url: "",
      },
    });
    expect(r1).toMatchObject({ ok: true, draft: "Great fit for this role." });
    expect(identsCalls).toBe(1);
    const draftNative = nativeSent.find((m) => m.op === "draft");
    expect(draftNative).toBeDefined();
    expect(JSON.stringify(draftNative)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(draftNative)).not.toContain(SENTINEL_CUSTOM);

    // 1b. Outbound draft whose question itself contains an identifying word is refused with not_drafted.
    const rPersonal = await ask({
      type: "draft",
      question: `Why ${SENTINEL_FIRST}?`,
      job: { company: "Acme", title: "Eng", description: "Normal engineering role line", url: "" },
    });
    expect(rPersonal.code).toBe("not_drafted");

    // 2. Outbound jobStart (draft, suggest, autofill) and contacts.idents reuse memory cache (no extra native idents call).
    await ask({
      type: "jobStart",
      kind: "draft",
      request: { question: "Why us?", job: { company: "Acme", title: "Eng", description: `Ping ${SENTINEL_CUSTOM}\nKeep` } },
    });
    await ask({
      type: "jobStart",
      kind: "suggest",
      request: { job: { company: "Acme", title: "Eng", description: `Ping ${SENTINEL_CUSTOM}\nKeep` }, fields: [{ id: "f1", label: `Ask ${SENTINEL_FIRST}` }, { id: "f2", label: "Why us?" }] },
    });
    await ask({
      type: "jobStart",
      kind: "autofill",
      request: { job: { company: "Acme", title: "Eng", description: `Ping ${SENTINEL_CUSTOM}` }, fields: [{ id: "f1", label: "Bio", value: [SENTINEL_FIRST] }], bank: [] },
    });
    const identsMsg = await ask({ type: "contacts", op: "idents" });
    expect(identsMsg).toEqual({ ok: true, words: currentWords, rev: "rev-1" });
    expect(identsCalls).toBe(1);

    const draftJobNative = nativeSent.find((m) => m.op === "jobStart" && m.kind === "draft");
    const suggestNative = nativeSent.find((m) => m.op === "jobStart" && m.kind === "suggest");
    const autofillNative = nativeSent.find((m) => m.op === "jobStart" && m.kind === "autofill");
    expect(JSON.stringify(draftJobNative)).not.toContain(SENTINEL_CUSTOM);
    expect(JSON.stringify(suggestNative)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(suggestNative)).not.toContain(SENTINEL_CUSTOM);
    expect(JSON.stringify(autofillNative)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(autofillNative)).not.toContain(SENTINEL_CUSTOM);

    // Never persisted to chrome.storage.
    expect(storageSetCalls.length).toBe(0);

    // 3. contacts put invalidates cache.
    currentWords = [SENTINEL_LAST.toLowerCase()];
    await ask({ type: "contacts", op: "put", key: "name", text: SENTINEL_LAST }, popupSender);
    const afterPut = await ask({ type: "contacts", op: "idents" });
    expect(afterPut).toEqual({ ok: true, words: [SENTINEL_LAST.toLowerCase()], rev: "rev-2" });
    expect(identsCalls).toBe(2);

    // 4. contacts import invalidates cache.
    currentWords = [SENTINEL_HANDLE.toLowerCase()];
    await ask({ type: "contacts", op: "import", items: [{ key: "github", text: SENTINEL_HANDLE }] }, popupSender);
    const afterImport = await ask({ type: "contacts", op: "idents" });
    expect(afterImport).toEqual({ ok: true, words: [SENTINEL_HANDLE.toLowerCase()], rev: "rev-3" });
    expect(identsCalls).toBe(3);
  });

  test("falls back to per-key contacts.get when older host returns bad_request for idents", async () => {
    nativeReply = (m) => {
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string };
        if (req.op === "idents") return { error: "not a contacts request", code: "bad_request" };
        if (req.op === "get" && req.key === "given_name") return { text: SENTINEL_FIRST };
        if (req.op === "get" && req.key === "family_name") return { text: SENTINEL_LAST };
        return { status: "missing" };
      }
      if (m.op === "draft") return { draft: "Great fit for this role.", model: "manvi" };
      return { ok: true };
    };

    const r = await ask({
      type: "draft",
      question: "Why do you want to work here?",
      job: {
        company: "Acme",
        title: "Eng",
        description: `Contact ${SENTINEL_FIRST} ${SENTINEL_LAST}\nWe build reliable distributed systems at scale with a collaborative engineering team.`,
        url: "",
      },
    });
    expect(r).toMatchObject({ ok: true, draft: "Great fit for this role." });
    const draftNative = nativeSent.find((m) => m.op === "draft");
    expect(draftNative).toBeDefined();
    expect(JSON.stringify(draftNative)).not.toContain(SENTINEL_FIRST);
    expect(JSON.stringify(draftNative)).not.toContain(SENTINEL_LAST);
  });

  test("fails closed on unavailable Jarvis and never forwards draft or jobStart to native", async () => {
    nativeReply = (m) => {
      if (m.op === "contacts") {
        return { error: "jarvis is not reachable", code: "unavailable" };
      }
      return { job: "should-not-run" };
    };

    const d = await ask({ type: "draft", question: "Why us?" });
    expect(d.code).toBe("unavailable");
    const j = await ask({ type: "jobStart", kind: "suggest", request: { fields: [] } });
    expect(j.code).toBe("unavailable");
    const a = await ask({ type: "jobStart", kind: "autofill", request: { fields: [], bank: [] } });
    expect(a.code).toBe("unavailable");

    expect(nativeSent.some((m) => m.op === "draft" || m.op === "jobStart")).toBe(false);
  });
});
