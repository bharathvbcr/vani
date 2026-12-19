// Background trust-boundary tests for on-demand diagnostic bundle export:
// fresh disabledHosts check (top frame and subframes), live Jarvis contacts fail-closed,
// IDENT_OVERFLOW fail-closed, on-demand diag-capture.js injection, and post-capture screening.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { SENDER_POLICY, checkSender, checkToBackground } from "../src/messages";
import type { FillReport } from "../src/fillreportwire";
import type { DiagnosticBundle } from "../src/diagbundle";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
let session: Record<string, unknown> = {};
let disabledHosts: string[] = [];
let bankAnswers: Record<string, unknown> = {};
let jarvisContacts: Record<string, { text?: string; status?: "missing" } | { error: string; code: string }> = {};
let tabsById: Array<{ id: number; url?: string; active?: boolean }> = [];
let injectedFiles: Array<{ tabId: number; frameId: number; file: string }> = [];
let frameCaptureResult: (frameId: number) => unknown = () => null;
let hostGone = false;

function ask(msg: unknown, sender: object): Promise<unknown> {
  return new Promise((resolve, reject) => {
    if (!listener) { reject(new Error("no background listener")); return; }
    listener(msg, sender, resolve);
  });
}

function hostReply(m: Record<string, unknown>): unknown {
  switch (m.op) {
    case "ping": return { ok: true, protocol: 1, rev: 1 };
    case "get": return { rev: 1, bank: { version: 1, answers: bankAnswers, settings: { captureSelfId: false, disabledHosts } } };
    case "fillReport": return { ok: true };
    case "contacts": {
      const req = m.request as { op?: string; key?: string } | undefined;
      if (req?.op === "get" && req.key) {
        return jarvisContacts[req.key] ?? { status: "missing" };
      }
      return { error: "unknown contacts op", code: "bad_request" };
    }
    default: return { error: "unknown op" };
  }
}

const POPUP_SENDER = { url: EXT + "popup.html" };

const SAMPLE_FILL_REPORT: FillReport = {
  v: 1,
  trigger: "fill",
  exit: "done",
  portal: "workday",
  scan: { fields: 2, capped: false, nodesCapped: false, unread: 0 },
  filled: 1,
  rowsDropped: 0,
  rows: [
    {
      reason: "no_match",
      kind: "text",
      widget: "native",
      cls: "standard",
      label: "Primary language",
      name: "primary_language",
      automationId: "",
      autocomplete: "",
      required: false,
      options: 0,
    },
  ],
};

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
        if (hostGone) {
          runtime.lastError = { message: "host not found" };
          cb(undefined);
          runtime.lastError = undefined;
          return;
        }
        queueMicrotask(() => cb(JSON.parse(JSON.stringify(hostReply(m)))));
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
      getManifest: () => ({ version: "1.2.3" }),
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in session).map(x => [x, session[x]])),
        set: async (items: Record<string, unknown>) => { session = { ...session, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete session[x]; },
      },
    },
    tabs: {
      onUpdated: on,
      onRemoved: on,
      query: async () => tabsById.filter(t => t.active),
      get: async (id: number) => { const t = tabsById.find(x => x.id === id); if (!t) throw new Error("No tab"); return t; },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: {
      executeScript: async (opts: { target: { tabId: number; frameIds?: number[] }; files?: string[]; func?: unknown; args?: unknown[] }) => {
        const frameId = opts.target.frameIds?.[0] ?? 0;
        if (opts.files) {
          for (const file of opts.files) injectedFiles.push({ tabId: opts.target.tabId, frameId, file });
          return [{ result: undefined }];
        }
        if (opts.func) {
          return [{ result: frameCaptureResult(frameId) }];
        }
        return [];
      },
    },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?diag-export-bg");
});

afterAll(async () => {
  hostGone = true;
  await ask({ type: "getBank", fresh: true }, POPUP_SENDER);
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(() => {
  hostGone = false;
  local = {};
  session = {};
  disabledHosts = [];
  bankAnswers = {};
  jarvisContacts = {};
  tabsById = [{ id: 10, url: "https://wd5.myworkdayjobs.com/acme/job/123", active: true }];
  injectedFiles = [];
  frameCaptureResult = (frameId: number) => ({
    frameId,
    host: "wd5.myworkdayjobs.com",
    portal: "workday",
    domFingerprint: "0123456789abcdef",
    html: "<!doctype html><html><body><form><label for=\"q\">Primary language</label><input id=\"q\" name=\"lang\" value=\"\"></form></body></html>",
    htmlTruncated: false,
    nodeCount: 8,
    fields: [
      {
        kind: "text",
        widget: "native",
        cls: "standard",
        label: "Primary language",
        name: "lang",
        automationId: "",
        autocomplete: "",
        required: false,
        options: 0,
        hasValue: false,
      },
    ],
    fieldsDropped: 0,
    violations: [],
  });
});

describe("exportDiagBundle message policy", () => {
  test("only popup and extensionTab may send exportDiagBundle; pages are refused", () => {
    expect(checkToBackground({ type: "exportDiagBundle", tabId: 10 })).toEqual({ msg: { type: "exportDiagBundle", tabId: 10 } });
    expect(SENDER_POLICY.exportDiagBundle).toEqual(["popup", "extensionTab"]);
    expect(checkSender({ type: "exportDiagBundle", tabId: 10 }, { kind: "popup" })).toBeNull();
    expect(checkSender({ type: "exportDiagBundle", tabId: 10 }, { kind: "topFrame", tabId: 10, frameId: 0, url: "https://wd5.myworkdayjobs.com/a" })).toMatchObject({ code: "bad_request" });
    expect(checkSender({ type: "exportDiagBundle", tabId: 10 }, { kind: "subframe", tabId: 10, frameId: 2, url: "https://boards.greenhouse.io/a" })).toMatchObject({ code: "bad_request" });
  });
});

describe("exportDiagBundle background trust boundary", () => {
  test("exports a screened bundle with metadata, field inventory, HTML, domFingerprint, and latest FillReport trace", async () => {
    // Seed a validated fill report for tab 10 first.
    const rep = await ask(
      { type: "fillReport", report: SAMPLE_FILL_REPORT },
      { tab: { id: 10, url: "https://wd5.myworkdayjobs.com/acme/job/123" }, frameId: 0, url: "https://wd5.myworkdayjobs.com/acme/job/123" },
    );
    expect(rep).toEqual({ ok: true });

    const res = (await ask({ type: "exportDiagBundle", tabId: 10 }, POPUP_SENDER)) as { ok: boolean; bundle?: DiagnosticBundle };
    expect(res.ok).toBe(true);
    expect(res.bundle).toBeDefined();
    expect(res.bundle!.v).toBe(1);
    expect(res.bundle!.kind).toBe("vani-diag-bundle");
    expect(res.bundle!.meta.topHost).toBe("wd5.myworkdayjobs.com");
    expect(res.bundle!.meta.portal).toBe("workday");
    expect(res.bundle!.meta.version).toBe("1.2.3");
    expect(res.bundle!.domFingerprint).toBe("0123456789abcdef");
    expect(res.bundle!.frames.length).toBe(1);
    expect(res.bundle!.frames[0]!.fields.length).toBe(1);
    expect(res.bundle!.trace).toMatchObject({ v: 1, trigger: "fill", portal: "workday" });
    expect(injectedFiles).toEqual([{ tabId: 10, frameId: 0, file: "diag-capture.js" }]);
  });

  test("refuses immediately when host is newly added to disabledHosts without worker restart", async () => {
    // Warm the background bank cache with an enabled host.
    await ask({ type: "getBank" }, POPUP_SENDER);
    // Now disable the host in the Mac app (no worker restart).
    disabledHosts = ["wd5.myworkdayjobs.com"];

    const res = (await ask({ type: "exportDiagBundle", tabId: 10 }, POPUP_SENDER)) as { ok: boolean; code?: string };
    expect(res.ok).toBe(false);
    expect(res.code).toBe("host_disabled");
    expect(injectedFiles).toEqual([]);
  });

  test("refuses when a registered subframe host is disabled", async () => {
    // Register an embedded Greenhouse iframe on tab 10.
    await ask(
      { type: "frameReady" },
      { tab: { id: 10, url: "https://wd5.myworkdayjobs.com/acme/job/123" }, frameId: 2, url: "https://boards.greenhouse.io/embed/job_app" },
    );
    disabledHosts = ["boards.greenhouse.io"];

    const res = (await ask({ type: "exportDiagBundle", tabId: 10 }, POPUP_SENDER)) as { ok: boolean; code?: string };
    expect(res.ok).toBe(false);
    expect(res.code).toBe("host_disabled");
    expect(injectedFiles).toEqual([]);
  });

  test("fails closed when Jarvis is configured and unreachable", async () => {
    jarvisContacts = {
      given_name: { error: "jarvis unavailable", code: "unreachable" },
    };

    const res = (await ask({ type: "exportDiagBundle", tabId: 10 }, POPUP_SENDER)) as { ok: boolean; code?: string };
    expect(res.ok).toBe(false);
    expect(res.code).toBe("jarvis_unreachable");
    expect(injectedFiles).toEqual([]);
  });

  test("fails closed when identifying words overflow (IDENT_OVERFLOW)", async () => {
    // 500 email answers x 5 unique values each = 2500 > MAX_IDENT (2000) while staying under MAX_ANSWERS (2000).
    for (let i = 0; i < 500; i++) {
      bankAnswers[`email_${i}`] = {
        key: `email_${i}`,
        labels: ["Email"],
        kind: "email",
        value: [
          `alpha${i}@private.example`,
          `beta${i}@private.example`,
          `gamma${i}@private.example`,
          `delta${i}@private.example`,
          `epsilon${i}@private.example`,
        ],
        sensitivity: "standard",
        signatures: [],
        uses: 1,
        fills: 0,
        updatedAt: "2026-12-19T00:00:00Z",
        review: false,
      };
    }

    const res = (await ask({ type: "exportDiagBundle", tabId: 10 }, POPUP_SENDER)) as { ok: boolean; code?: string };
    expect(res.ok).toBe(false);
    expect(res.code).toBe("ident_overflow");
    expect(injectedFiles).toEqual([]);
  });

  test("fails closed when captured HTML leaks a Jarvis contact word or bank word", async () => {
    jarvisContacts = {
      given_name: { text: "Ada" },
      family_name: { text: "Lovelace" },
    };
    frameCaptureResult = (frameId: number) => ({
      frameId,
      host: "wd5.myworkdayjobs.com",
      portal: "workday",
      domFingerprint: "0123456789abcdef",
      html: "<!doctype html><html><body><form><p>Welcome, Lovelace</p></form></body></html>",
      htmlTruncated: false,
      nodeCount: 5,
      fields: [],
      fieldsDropped: 0,
      violations: [],
    });

    const res = (await ask({ type: "exportDiagBundle", tabId: 10 }, POPUP_SENDER)) as { ok: boolean; code?: string; bundle?: unknown };
    expect(res.ok).toBe(false);
    expect(res.code).toBe("redaction_blocked");
    expect(res.bundle).toBeUndefined();
  });
});
