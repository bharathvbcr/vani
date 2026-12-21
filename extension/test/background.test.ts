// The background worker's message router, loaded for real behind a fake chrome:
// every message gets an answer, and one it does not know is an error object, never undefined.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { MAX_BANK_BYTES } from "../src/bank";
import { type PolicyKey, SENDER_POLICY, type SenderKind, TO_BACKGROUND, UNKNOWN_MESSAGE, checkToBackground, checkToContent, isPageKind } from "../src/messages";
import { MAX_RESUME_BYTES, toBase64 } from "../src/resume";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
/** This extension's own URL root in the fake chrome: a sender on it is an extension page. */
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
/** When set, chrome.storage.local.set rejects with this message (a browser whose extension storage cannot be written). */
let localSetFails: string | null = null;
/** When set, chrome.storage.local.get rejects with this message (a bank that cannot be read). */
let localGetFails: string | null = null;
const removed: Array<(tabId: number) => void> = [];
const updated: Array<(tabId: number, info: { status?: string }) => void> = [];
const startupListeners: Array<() => void> = [];
const installedListeners: Array<() => void> = [];
const permRemovedListeners: Array<() => void> = [];
const permAddedListeners: Array<() => void> = [];
let grantedOrigins: string[] = [];
let registeredScripts: Array<{ id: string; matches?: string[]; js?: string[]; runAt?: string; allFrames?: boolean; persistAcrossSessions?: boolean }> = [];
const unregisteredScriptIds: string[] = [];
/** What the background asked the (absent) Mac app, in order. */
const nativeSent: object[] = [];
/** When set, sendNativeMessage answers with this instead of "host not found". */
let nativeReply: ((m: object) => unknown) | undefined;
/** The tab(s) chrome.tabs.query reports as active, and every message the background sent to a tab's frame. */
let activeTabs: Array<{ id?: number; url?: string }> = [];
/** Tabs chrome.tabs.get can see. The popup names an id; the background reads the URL from here. */
let tabsById: Array<{ id: number; url?: string }> = [];
const tabSent: Array<{ tabId: number; msg: unknown; frameId: number | undefined }> = [];
/** What a frame answers; a test replaces it to make a frame throw or a tab disappear. */
let tabReply: (tabId: number, frameId: number) => unknown = () => undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      onStartup: { addListener(cb: () => void) { startupListeners.push(cb); } },
      onInstalled: { addListener(cb: () => void) { installedListeners.push(cb); } },
      // No Mac app: the store falls back to chrome.storage.local.
      sendNativeMessage(_app: string, m: object, cb: (r: unknown) => void) {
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
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => localGetFails ? Promise.reject(new Error(localGetFails)) : Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => {
          if (localSetFails) throw new Error(localSetFails);
          local = { ...local, ...items };
        },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener(cb: (tabId: number, info: { status?: string }) => void) { updated.push(cb); } },
      onRemoved: { addListener(cb: (tabId: number) => void) { removed.push(cb); } },
      query: async () => activeTabs,
      get: async (id: number) => {
        const t = tabsById.find(x => x.id === id);
        if (!t) throw new Error("No tab with id");
        return t;
      },
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
        tabSent.push({ tabId, msg, frameId: opts?.frameId });
        return tabReply(tabId, opts?.frameId ?? 0);
      },
    },
    permissions: {
      getAll: async () => ({ origins: [...grantedOrigins] }),
      onRemoved: { addListener(cb: () => void) { permRemovedListeners.push(cb); } },
      onAdded: { addListener(cb: () => void) { permAddedListeners.push(cb); } },
    },
    action: undefined,
    scripting: {
      executeScript: async () => [],
      getRegisteredContentScripts: async () => [...registeredScripts],
      registerContentScripts: async (scripts: typeof registeredScripts) => {
        for (const s of scripts) registeredScripts.push(s);
      },
      unregisterContentScripts: async (opts: { ids: string[] }) => {
        unregisteredScriptIds.push(...opts.ids);
        registeredScripts = registeredScripts.filter(s => !opts.ids.includes(s.id));
      },
    },
    commands: { onCommand: on },
  };
  await import("../src/background");
});
afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; });

async function ask(msg: unknown, sender: object = {}): Promise<{ async: boolean; replies: unknown[] }> {
  const replies: unknown[] = [];
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  const async = listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return { async, replies };
}

/** A content script's sender: always in a tab. The popup's is `{}`. */
const content = { tab: { id: 3 }, frameId: 0, url: "https://a.example/" };

describe("background router", () => {
  test("registers one runtime.onMessage listener", () => {
    expect(typeof listener).toBe("function");
  });

  test("an unknown or non-object message is answered with an error object at once, never left unanswered", async () => {
    for (const m of [null, undefined, 3, "getBank", [], {}, { type: 1 }, { type: "dropTables" }, { type: "toString" }, { type: "__proto__" }]) {
      expect(await ask(m)).toEqual({ async: false, replies: [{ error: "unknown message type" }] });
    }
  });

  test("a known type with the wrong shape is refused before anything runs", async () => {
    expect(await ask({ type: "filled", keys: "first_name" })).toEqual({ async: false, replies: [{ error: "malformed filled message" }] });
    expect(await ask({ type: "deleteAnswer" })).toEqual({ async: false, replies: [{ error: "malformed deleteAnswer message" }] });
    expect(await ask({ type: "replaceBank", json: { answers: {} } })).toEqual({ async: false, replies: [{ error: "malformed replaceBank message" }] });
    expect(await ask({ type: "appliedMark", tabId: "7" })).toEqual({ async: false, replies: [{ error: "malformed appliedMark message" }] });
  });

  test("a valid message is still routed and answered", async () => {
    const r = await ask({ type: "getBank" });
    expect(r.async).toBe(true);
    expect(r.replies.length).toBe(1);
    expect(r.replies[0]).toMatchObject({ mode: "browser" });
    expect(await ask({ type: "filled", keys: [] }, content)).toEqual({ async: true, replies: [{ ok: true }] });
  });
});

/** A basic as the popup sends it (test value only). */
const cityBasic = { kind: "text", label: "City", name: "", autocomplete: "address-level2", automationId: "", options: [], required: false, value: ["Testville"] };

describe("capture without the Mac app", () => {
  test("a basics save lands in browser storage and is counted", async () => {
    local = {};
    const r = await ask({ type: "capture", host: "vani-basics", fields: [cityBasic] });
    expect(r.replies[0]).toMatchObject({ added: 1, updated: 0, skippedSecret: 0 });
  });

  test("storage that refuses the write is an error that says where and why, not a silent count", async () => {
    local = {};
    localSetFails = "QuotaExceededError: storage is read-only";
    try {
      const r = await ask({ type: "capture", host: "vani-basics", fields: [cityBasic] });
      const reply = r.replies[0] as { error?: string; added?: number };
      expect(reply.added).toBeUndefined();
      expect(reply.error).toContain("this browser did not save it (the Mac app is not reachable)");
      expect(reply.error).toContain("storage is read-only");
    } finally {
      localSetFails = null;
    }
  });
});

describe("frame registry messages", () => {
  test("a content script's frame registers; the popup lists a tab's frames; a content script only its own tab's", async () => {
    expect(await ask({ type: "frameReady" }, { tab: { id: 7 }, frameId: 5, url: "https://a.example/" })).toEqual({ async: true, replies: [{ ok: true }] });
    expect(await ask({ type: "frameReady" }, { tab: { id: 7 }, frameId: 0, url: "https://a.example/" })).toEqual({ async: true, replies: [{ ok: true }] });
    // The popup is in no tab and no frame: it cannot register one.
    expect(await ask({ type: "frameReady" }, {})).toEqual({ async: false, replies: [{ error: "frameReady is not accepted from the popup", code: "bad_request" }] });
    // A tab with no frame id is still not a frame.
    expect(await ask({ type: "frameReady" }, { tab: { id: 7 } })).toEqual({ async: true, replies: [{ error: "not from a frame", code: "bad_request" }] });
    expect(await ask({ type: "frames", tabId: 7 }, {})).toEqual({ async: true, replies: [{ frames: [5, 0] }] });
    // A content script in tab 8 gets its own tab's (none); one that names tab 7 is refused, never obeyed.
    expect(await ask({ type: "frames" }, { tab: { id: 8 }, frameId: 0, url: "https://a.example/" })).toEqual({ async: true, replies: [{ frames: [] }] });
    expect(await ask({ type: "frames", tabId: 7 }, { tab: { id: 8 }, frameId: 0, url: "https://a.example/" })).toEqual({ async: false, replies: [{ error: "frames from a page carries no tabId", code: "bad_request" }] });
    expect(await ask({ type: "frames", tabId: "7" }, {})).toEqual({ async: false, replies: [{ error: "malformed frames message" }] });
  });

  test("a closed tab's frames are forgotten", async () => {
    await ask({ type: "frameReady" }, { tab: { id: 11 }, frameId: 3, url: "https://a.example/" });
    expect(await ask({ type: "frames", tabId: 11 }, {})).toEqual({ async: true, replies: [{ frames: [3] }] });
    for (const cb of removed) cb(11);
    await new Promise(r => setTimeout(r, 10));
    expect(await ask({ type: "frames", tabId: 11 }, {})).toEqual({ async: true, replies: [{ frames: [] }] });
  });
});

/** A synthetic PDF of exactly `n` bytes (the %PDF- signature, then filler); never a real resume. */
function pdfOf(n: number, signature = "%PDF-"): string {
  const b = new Uint8Array(n).fill(0x20);
  b.set(new TextEncoder().encode(signature).subarray(0, n));
  return toBase64(b);
}

describe("attachResume routing", () => {
  const sendAttach = (over: Record<string, unknown>, sender: object) =>
    ask({ type: "attachResume", name: "Resume_Synthetic.pdf", pdf: pdfOf(64), pickedAt: "2026-10-19", ...over }, sender);
  const reset = () => { tabSent.length = 0; tabReply = () => undefined; activeTabs = []; };
  const sentToTabs = () => tabSent.filter(s => (s.msg as { type?: string }).type === "attachResume");

  test("a content script in tab 7 reaches only tab 7's frames, though tab 9 is the active one, and the reply carries their outcomes", async () => {
    reset();
    activeTabs = [{ id: 9 }];
    for (const cb of removed) cb(7); // frames registered for tab 7 by an earlier test are forgotten
    await new Promise(r => setTimeout(r, 10));
    await ask({ type: "frameReady" }, { tab: { id: 7 }, frameId: 2, url: "https://a.example/" });
    await ask({ type: "frameReady" }, { tab: { id: 7 }, frameId: 6, url: "https://a.example/" });
    await ask({ type: "frameReady" }, { tab: { id: 9 }, frameId: 0, url: "https://a.example/" });
    tabReply = (tabId, frameId) => ({ outcomes: [{ label: `tab ${tabId} frame ${frameId}`, filled: true }] });
    const r = await sendAttach({}, { tab: { id: 7 }, frameId: 2, url: "https://a.example/" });
    expect(sentToTabs().map(s => [s.tabId, s.frameId])).toEqual([[7, 2], [7, 6]]);
    expect(r.replies).toEqual([{ outcomes: [{ label: "tab 7 frame 2", filled: true }, { label: "tab 7 frame 6", filled: true }] }]);
  });

  test("a pdf over the cap, a bad name, or a non-PDF is refused with an error before any frame is asked; exactly the cap is sent", async () => {
    reset();
    activeTabs = [{ id: 9 }];
    await ask({ type: "frameReady" }, { tab: { id: 8 }, frameId: 0, url: "https://a.example/" });
    tabReply = () => ({ outcomes: [] });
    const content = { tab: { id: 8 }, frameId: 0, url: "https://a.example/" };
    const refused: Array<[Record<string, unknown>, string]> = [
      [{ pdf: pdfOf(MAX_RESUME_BYTES + 1) }, "too_large"],
      [{ name: "" }, "bad_request"],
      [{ name: "   " }, "bad_request"],
      [{ name: "../../etc/cv.pdf" }, "bad_request"],
      [{ name: "a\\b.pdf" }, "bad_request"],
      [{ name: "a/b.pdf" }, "bad_request"],
      [{ name: "resume.txt" }, "bad_request"],
      [{ name: `${"x".repeat(300)}.pdf` }, "bad_request"],
      [{ pdf: pdfOf(64, "<html") }, "bad_request"],
      [{ pdf: "not base64!" }, "bad_request"],
      [{ pdf: "" }, "bad_request"],
    ];
    for (const [over, code] of refused) {
      const r = await sendAttach(over, content);
      expect(r.replies[0]).toMatchObject({ code });
      expect((r.replies[0] as { error?: string }).error).toBeTruthy();
    }
    expect(sentToTabs()).toEqual([]);
    const ok = await sendAttach({ pdf: pdfOf(MAX_RESUME_BYTES) }, content);
    expect(ok.replies).toEqual([{ outcomes: [] }]);
    expect(sentToTabs().length).toBe(1);
  });

  test("a sender with a tab but no id has no tab to act for: refused, nothing asked", async () => {
    reset();
    activeTabs = [{ id: 9 }];
    const r = await sendAttach({}, { tab: {}, frameId: 0 });
    expect(r.replies).toEqual([{ error: "no tab" }]);
    expect(sentToTabs()).toEqual([]);
  });

  test("a tab that has since closed (no listener anywhere) is an error reply, not a hang or an empty success", async () => {
    reset();
    tabReply = () => { throw new Error("Could not establish connection. Receiving end does not exist."); };
    const r = await sendAttach({}, { tab: { id: 404 }, frameId: 0, url: "https://a.example/" });
    expect(r.replies).toEqual([{ error: "the page that offered this is no longer open in the tab" }]);
    expect(sentToTabs().every(s => s.tabId === 404)).toBe(true);
  });

  const A = "https://a.example/apply";
  const B = "https://b.example/other";
  const navigate = async (tabId: number) => {
    for (const cb of updated) cb(tabId, { status: "loading" });
    await new Promise(r => setTimeout(r, 10));
  };

  test("offer from origin A, the tab navigates to origin B (no frame has registered yet): no frame is asked and an error comes back", async () => {
    reset();
    for (const cb of removed) cb(70);
    await new Promise(r => setTimeout(r, 10));
    await ask({ type: "frameReady" }, { tab: { id: 70 }, frameId: 0, url: A });
    await navigate(70);
    tabReply = () => ({ outcomes: [{ label: "x", filled: true }] });
    const r = await sendAttach({}, { tab: { id: 70 }, frameId: 0, url: A });
    expect(sentToTabs()).toEqual([]);
    expect(r.replies).toEqual([{ error: "the page that offered this is no longer open in the tab" }]);
  });

  test("the tab navigated to B and B's frame registered: an attach offered by A still asks no frame; B's own offer reaches it", async () => {
    reset();
    for (const cb of removed) cb(71);
    await new Promise(r => setTimeout(r, 10));
    await ask({ type: "frameReady" }, { tab: { id: 71 }, frameId: 0, url: A });
    await navigate(71);
    await ask({ type: "frameReady" }, { tab: { id: 71 }, frameId: 0, url: B });
    tabReply = () => ({ outcomes: [] });
    expect((await sendAttach({}, { tab: { id: 71 }, frameId: 0, url: A })).replies).toEqual([{ error: "the page that offered this is no longer open in the tab" }]);
    expect(sentToTabs()).toEqual([]);
    expect((await sendAttach({}, { tab: { id: 71 }, frameId: 0, url: B })).replies).toEqual([{ outcomes: [] }]);
    expect(sentToTabs().map(s => s.frameId)).toEqual([0]);
  });

  test("even with no navigation event, a frame id reused by another origin is replaced, not matched by its old origin", async () => {
    reset();
    for (const cb of removed) cb(72);
    await new Promise(r => setTimeout(r, 10));
    await ask({ type: "frameReady" }, { tab: { id: 72 }, frameId: 0, url: A });
    await ask({ type: "frameReady" }, { tab: { id: 72 }, frameId: 0, url: B });
    tabReply = () => ({ outcomes: [] });
    await sendAttach({}, { tab: { id: 72 }, frameId: 0, url: A }).then(r => expect(r.replies[0]).toMatchObject({ error: expect.any(String) }));
    expect(sentToTabs()).toEqual([]);
  });

  test("frames of a different origin in the same tab (a cross-origin iframe) are not asked; same-origin frames are", async () => {
    reset();
    for (const cb of removed) cb(73);
    await new Promise(r => setTimeout(r, 10));
    await ask({ type: "frameReady" }, { tab: { id: 73 }, frameId: 0, url: A });
    await ask({ type: "frameReady" }, { tab: { id: 73 }, frameId: 4, url: B });
    await ask({ type: "frameReady" }, { tab: { id: 73 }, frameId: 5, url: "https://a.example/embedded", origin: "https://a.example" });
    await ask({ type: "frameReady" }, { tab: { id: 73 }, frameId: 6 }); // no origin known: cannot be vouched for
    tabReply = (_t, f) => ({ outcomes: [{ label: `frame ${f}`, filled: true }] });
    const r = await sendAttach({}, { tab: { id: 73 }, frameId: 0, url: A });
    expect(sentToTabs().map(s => s.frameId)).toEqual([0, 5]);
    expect(r.replies).toEqual([{ outcomes: [{ label: "frame 0", filled: true }, { label: "frame 5", filled: true }] }]);
  });

  test("a sender with no usable origin (none, opaque, unparsable) is refused and nothing is asked", async () => {
    reset();
    await ask({ type: "frameReady" }, { tab: { id: 74 }, frameId: 0, url: A });
    for (const sender of [{ tab: { id: 74 }, frameId: 0 }, { tab: { id: 74 }, frameId: 0, origin: "null" }, { tab: { id: 74 }, frameId: 0, url: "not a url" }, { tab: { id: 74 }, frameId: 0, url: "about:blank" }]) {
      expect([sender, (await sendAttach({}, sender)).replies]).toEqual([sender, [{ error: "no origin" }]]);
    }
    expect(sentToTabs()).toEqual([]);
  });

  test("a frame that replies with an error yields no outcomes from it, reports replyFailed/failed, and never reaches another tab", async () => {
    reset();
    activeTabs = [{ id: 9 }];
    await ask({ type: "frameReady" }, { tab: { id: 12 }, frameId: 0, url: "https://a.example/" });
    tabReply = () => ({ error: "boom" });
    const r = await sendAttach({}, { tab: { id: 12 }, frameId: 0, url: "https://a.example/" });
    expect(r.replies).toEqual([{ outcomes: [], replyFailed: [0], failed: [{ frameId: 0, error: "boom" }] }]);
    expect(sentToTabs().every(s => s.tabId === 12)).toBe(true);
  });
});

describe("sender policy", () => {
  const page = { tab: { id: 5 }, frameId: 0, url: "https://a.example/" };
  const keys = () => Object.keys(SENDER_POLICY) as PolicyKey[];
  const typeOf = (k: string) => k.split(".")[0]!;
  const pageOnly = (k: PolicyKey) => SENDER_POLICY[k].every(isPageKind);
  const popupOnly = (k: PolicyKey) => SENDER_POLICY[k].every(s => !isPageKind(s));
  const own = "https://boards.greenhouse.io/acme/jobs/1";
  const bankJson = JSON.stringify({ version: 1, answers: {}, settings: { captureSelfId: true, disabledHosts: ["x.example"] } });
  const contactsBody: Record<string, Record<string, unknown>> = {
    "contacts.get": { op: "get", key: "email" }, "contacts.choose": { op: "choose", label: "Email", kind: "email" },
    "contacts.put": { op: "put", key: "email", text: "synthetic@example.test" }, "contacts.list": { op: "list" },
    "contacts.import": { op: "import", items: [{ key: "email", text: "synthetic@example.test" }] },
  };
  /** One valid message per type, so a refusal can only be the sender's. */
  const valid: { [K in keyof typeof TO_BACKGROUND]: Record<string, unknown> } = {
    getBank: {}, capture: { host: "vani-basics", fields: [] }, filled: { keys: [] }, fillReport: { report: { v: 1, trigger: "fill", exit: "done", portal: "other", scan: { fields: 0, capped: false, nodesCapped: false, unread: 0 }, filled: 0, rowsDropped: 0, rows: [] } }, exportFillReports: {},
    setSettings: { settings: { captureSelfId: true } }, deleteAnswer: { key: "k" }, editAnswer: { key: "k", value: ["v"] },
    replaceBank: { json: bankJson }, clearBank: {}, clearLocal: {}, resetHome: {}, draft: { question: "Why?" },
    contacts: { op: "list" }, contactsCopied: {},
    jobStart: { kind: "suggest", request: {} }, jobPoll: { job: "j1" },
    similar: { texts: ["Notice period", "when can you start"], split: 1, private: false, minCos: 0.95 },
    appliedSignal: { url: own }, appliedPending: {}, jobRow: { url: own }, jobKey: { url: own }, appliedMark: {}, appliedDismiss: {},
    bootContent: {}, bootCrawler: {}, frameReady: {}, frames: {}, ingestJobs: { page: { url: own, title: "Jobs at Acme" }, saveSearch: false, jobs: [{ title: "Staff Engineer", company: "Acme", location: "Remote", url: own, snippet: "Build things" }] },
    armSaveSearch: { tabId: 3, origin: "https://boards.greenhouse.io" },
    coverGet: { url: own }, coverInfo: { url: own }, coverOpen: { url: own },
    resumeGet: { url: own }, resumeRecent: {}, resumeUseRecent: {}, resumeLegacyInfo: { url: own }, resumeUseLegacy: { url: own }, resumeInfo: { url: own }, resumePut: { url: own, name: "Resume_Synthetic.pdf", pdf: pdfOf(32) },
    resumeDelete: { url: own }, resumePreview: {}, resumeShow: { name: "Resume_Synthetic.pdf", pdf: pdfOf(32) },
    attachResume: { name: "Resume_Synthetic.pdf", pdf: pdfOf(32), pickedAt: "" },
    fillHeartbeat: {}, fillSettled: {}, fillRun: {},
    submitPage: { armed: true }, submitBegin: {}, submitConfirm: {}, submitUnconfirmed: {}, submitClear: {},
    vaultStatus: {}, vaultEnable: { passphrase: "correct horse battery staple" }, vaultUnlock: { passphrase: "correct horse battery staple" },
    vaultLock: {}, vaultDisable: { passphrase: "correct horse battery staple" }, vaultKeepOsDisk: {}, vaultReset: {},
    credCheck: {}, credGet: {}, credPut: { username: "synthetic@example.test", password: "synthetic-password-123" }, credDelete: {},
    credStatus: {}, credListOrigins: {}, credUnlock: { passphrase: "correct horse battery staple" }, credLock: {}, credReset: {},
    credMigrate: { passphrase: "correct horse battery staple" },
    exportDiagnosticBundle: {},
    flowStart: { maxSteps: 5 },
    flowStatus: {},
    flowStepChanged: { stepSignature: "step-2" },
    flowStop: {},

  };

  test("the policy table and the shape table name exactly the same message types, each with a valid policy", () => {
    expect([...new Set(keys().map(typeOf))].sort()).toEqual(Object.keys(TO_BACKGROUND).sort());
    expect(Object.keys(valid).sort()).toEqual(Object.keys(TO_BACKGROUND).sort());
    for (const p of Object.values(SENDER_POLICY)) {
      expect(p.length).toBeGreaterThan(0);
      for (const kind of p) expect(["popup", "extensionTab", "topFrame", "subframe"]).toContain(kind);
    }
    for (const [t, m] of Object.entries(valid)) expect([t, checkToBackground({ type: t, ...m })]).toEqual([t, { msg: { type: t, ...m } }]);
  });

  test("a popup-only message from a page (sender.tab set) is refused and writes nothing", async () => {
    for (const k of keys().filter(popupOnly)) {
      const before = JSON.stringify(local);
      const natives = nativeSent.length;
      const r = await ask({ type: typeOf(k), ...(contactsBody[k] ?? valid[typeOf(k)]) }, page);
      expect(r.replies).toEqual([{ error: `${k} is not accepted from a page`, code: "bad_request" }]);
      expect(JSON.stringify(local)).toBe(before);
      expect(nativeSent.length).toBe(natives);
    }
  });

  test("a page-only message from the popup (no tab) is refused and asks nothing", async () => {
    for (const k of keys().filter(pageOnly)) {
      const before = JSON.stringify(local);
      const natives = nativeSent.length;
      const r = await ask({ type: typeOf(k), ...(contactsBody[k] ?? valid[typeOf(k)]) }, {});
      expect(r.replies).toEqual([{ error: `${k} is not accepted from the popup`, code: "bad_request" }]);
      expect(JSON.stringify(local)).toBe(before);
      expect(nativeSent.length).toBe(natives);
    }
  });

  test("the popup's own messages still work from the popup", async () => {
    local = {};
    expect((await ask({ type: "replaceBank", json: bankJson }, {})).replies[0]).toMatchObject({ ok: true, answers: 0 });
    expect((await ask({ type: "setSettings", settings: { captureSelfId: false } }, {})).replies).toEqual([{ ok: true }]);
  });

  test("replaceBank over the bound is refused before it is parsed", async () => {
    const before = JSON.stringify(local);
    const r = await ask({ type: "replaceBank", json: " ".repeat(MAX_BANK_BYTES + 1) }, {});
    expect(r).toEqual({ async: false, replies: [{ error: "malformed replaceBank message" }] });
    expect(JSON.stringify(local)).toBe(before);
  });

  test("the three message types nothing sends are gone", async () => {
    for (const t of ["queryCandidates", "listAnswers", "patchAnswers"]) {
      expect(await ask({ type: t, query: {}, upsert: [] }, {})).toEqual({ async: false, replies: [{ error: "unknown message type" }] });
      expect(await ask({ type: t, query: {}, upsert: [] }, page)).toEqual({ async: false, replies: [{ error: "unknown message type" }] });
    }
  });
});

describe("similar", () => {
  const last = () => nativeSent.at(-1) as Record<string, unknown> | undefined;
  const ok = { texts: ["Notice period", "when can you start"], split: 1, private: false, minCos: 0.95 };
  // The tests below send the same request with different host answers: each starts with nothing kept from the last.
  beforeEach(async () => { await (await import("../src/background")).similarCache.clear(); });

  test("a page's request reaches the host as exactly {op, texts, split, private, min_cos}, and the reply is passed back", async () => {
    nativeReply = () => ({ available: true, split: 1, private: false, pairs: [] });
    try {
      const r = await ask({ type: "similar", ...ok, value: ["30 days"], bank: {} }, content);
      expect(last()).toEqual({ op: "similar", texts: ["Notice period", "when can you start"], split: 1, private: false, min_cos: 0.95 });
      expect(r.replies).toEqual([{ available: true, split: 1, private: false, pairs: [] }]);
      await ask({ type: "similar", ...ok, private: true, minCos: 0 }, content);
      expect(last()).toEqual({ op: "similar", texts: ["Notice period", "when can you start"], split: 1, private: true, min_cos: 0 });
    } finally {
      nativeReply = undefined;
    }
  });

  test("an old host's error reply and an unreachable host come back as coded replies, never a throw", async () => {
    nativeReply = () => ({ error: "unknown op", code: "bad_request" });
    try {
      expect((await ask({ type: "similar", ...ok }, content)).replies).toEqual([{ error: "unknown op", code: "bad_request" }]);
    } finally {
      nativeReply = undefined;
    }
    expect((await ask({ type: "similar", ...ok }, content)).replies).toEqual([{ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }]);
  });

  test("a malformed request is refused before the host is asked", async () => {
    const natives = nativeSent.length;
    const bad: Array<Record<string, unknown>> = [
      { ...ok, texts: ["only one"] }, { ...ok, texts: [] }, { ...ok, texts: "A" }, { ...ok, texts: ["A", ""] }, { ...ok, texts: ["A", "   "] },
      { ...ok, texts: ["A", "x".repeat(301)] }, { ...ok, texts: ["A", 7] }, { ...ok, texts: Array.from({ length: 601 }, (_, i) => `t${i}`) },
      { ...ok, split: 0 }, { ...ok, split: 2 }, { ...ok, split: 1.5 }, { ...ok, split: "1" },
      { ...ok, private: "no" }, { ...ok, private: undefined },
      { ...ok, minCos: -0.1 }, { ...ok, minCos: 1.5 }, { ...ok, minCos: Number.NaN }, { ...ok, minCos: "0.9" },
    ];
    for (const m of bad) expect((await ask({ type: "similar", ...m }, content)).replies).toEqual([{ error: "malformed similar message" }]);
    expect(nativeSent.length).toBe(natives);
    expect(checkToBackground({ type: "similar", ...ok, texts: ["x".repeat(300), "y"] })).toMatchObject({ msg: { type: "similar" } });
    expect(checkToBackground({ type: "similar", ...ok, texts: Array.from({ length: 600 }, (_, i) => `t${i}`) })).toMatchObject({ msg: { type: "similar" } });
  });

  const ran = { available: true, split: 1, private: false, pairs: [] };
  const similarCalls = () => nativeSent.filter(m => (m as { op?: string }).op === "similar").length;

  test("the same request again is answered from memory: one host call, same reply", async () => {
    nativeReply = () => ran;
    try {
      const before = similarCalls();
      const a = await ask({ type: "similar", ...ok }, content);
      const b = await ask({ type: "similar", ...ok, value: ["ignored"] }, content);
      expect(similarCalls() - before).toBe(1);
      expect(b.replies).toEqual(a.replies);
      expect(b.replies).toEqual([ran]);
    } finally { nativeReply = undefined; }
  });

  test("a request that differs in one text, the split or the floor goes to the host", async () => {
    nativeReply = () => ran;
    try {
      const before = similarCalls();
      await ask({ type: "similar", ...ok }, content);
      await ask({ type: "similar", ...ok, texts: ["Notice period", "when can you start?"] }, content);
      await ask({ type: "similar", ...ok, texts: ["Notice period", "when can you start", "x"], split: 2 }, content);
      await ask({ type: "similar", ...ok, minCos: 0.9 }, content);
      expect(similarCalls() - before).toBe(4);
    } finally { nativeReply = undefined; }
  });

  test("a private request is never kept, and never answered from a non-private one", async () => {
    nativeReply = () => ran;
    try {
      const before = similarCalls();
      await ask({ type: "similar", ...ok, private: true }, content);
      await ask({ type: "similar", ...ok, private: true }, content);
      expect(similarCalls() - before).toBe(2);
      await ask({ type: "similar", ...ok }, content); // the same texts, not private: its own answer
      expect(similarCalls() - before).toBe(3);
    } finally { nativeReply = undefined; }
  });

  test("an error, a check that did not run and an unreachable host are not kept", async () => {
    const before = similarCalls();
    for (const reply of [{ error: "unknown op", code: "bad_request" }, { available: false, reason: "no model" }]) {
      nativeReply = () => reply;
      await ask({ type: "similar", ...ok }, content);
      await ask({ type: "similar", ...ok }, content);
    }
    nativeReply = undefined;
    expect(similarCalls() - before).toBe(4);
    nativeReply = () => ran; // the host is back: the next one is asked, and answered
    try {
      expect((await ask({ type: "similar", ...ok }, content)).replies).toEqual([ran]);
    } finally { nativeReply = undefined; }
  });

  test("the retired on-device message is an unknown message now", () => {
    expect(checkToBackground({ type: "sameQuestion", a: "A", b: "B" })).toMatchObject({ error: expect.any(String) });
  });
});

describe("autofill job", () => {
  const last = () => nativeSent.at(-1) as Record<string, unknown> | undefined;

  test("a page's Review request reaches the host as a jobStart of kind autofill", async () => {
    nativeReply = () => ({ job: "j1" });
    try {
      const request = { v: 1, job: { company: "Acme", title: "Engineer", description: "", url: "" }, fields: [], bank: [] };
      const r = await ask({ type: "jobStart", kind: "autofill", request }, content);
      expect(last()).toEqual({ op: "jobStart", kind: "autofill", request });
      expect(r.replies).toEqual([{ job: "j1" }]);
    } finally {
      nativeReply = undefined;
    }
  });
});

describe("resume messages", () => {
  const own = "https://boards.greenhouse.io/acme/jobs/1";
  const claimed = "https://boards.greenhouse.io/other/jobs/2";
  const crossOrigin = "https://evil.example/other/jobs/2";
  const last = () => nativeSent.at(-1) as { op?: string; key?: string } | undefined;

  test("a content script gets the resume keyed by its own frame's URL; a cross-origin URL is refused", async () => {
    local = { vaniBankHome: "mac-app" };
    try {
      const before = nativeSent.length;
      expect((await ask({ type: "resumeGet", url: crossOrigin }, { tab: { id: 3, url: own }, frameId: 0, url: own })).replies).toEqual([{ error: "resumeGet carries a url that is not on the sender's origin", code: "bad_request" }]);
      expect(nativeSent.length).toBe(before);
      const r = await ask({ type: "resumeGet" }, { tab: { id: 3, url: own }, frameId: 0, url: own });
      expect(last()).toEqual({ op: "resumeGet", key: own });
      // Linked Mac app is unreachable: a coded reply, which Fill shows as a reason.
      expect(r.replies).toEqual([{ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }]);
    } finally { local = {}; }
  });

  test("a content script's resumePut binds to its own page too", async () => {
    local = { vaniBankHome: "mac-app" };
    try {
      const before = nativeSent.length;
      expect((await ask({ type: "resumePut", url: crossOrigin, name: "Resume_Test.pdf", pdf: btoa("%PDF-1.4\n%%EOF\n") }, { tab: { id: 3, url: own }, frameId: 0, url: own })).replies[0]).toMatchObject({ code: "bad_request" });
      expect(nativeSent.length).toBe(before);
      await ask({ type: "resumePut", name: "Resume_Test.pdf", pdf: btoa("%PDF-1.4\n%%EOF\n") }, { tab: { id: 3, url: own }, frameId: 0, url: own });
      expect(last()).toMatchObject({ op: "resumePut", key: own, name: "Resume_Test.pdf" });
    } finally { local = {}; }
  });

  test("resumeRecent asks for the newest resume's name with no key and no page URL; the page can name neither", async () => {
    const page = { tab: { id: 3, url: own }, frameId: 0, url: own };
    nativeReply = () => ({ found: true, name: "Resume_Synthetic.pdf", pickedAt: "2026-12-01T10:00:00Z" });
    try {
      const r = await ask({ type: "resumeRecent" }, page);
      expect(last()).toEqual({ op: "resumeRecent" });
      expect(r.replies).toEqual([{ found: true, name: "Resume_Synthetic.pdf", pickedAt: "2026-12-01T10:00:00Z" }]);
      const before = nativeSent.length;
      for (const claim of [{ url: claimed }, { tabId: 9 }]) {
        expect((await ask({ type: "resumeRecent", ...claim }, page)).replies[0]).toMatchObject({ code: "bad_request" });
      }
      expect((await ask({ type: "resumeRecent" }, {})).replies).toEqual([{ error: "resumeRecent is not accepted from the popup", code: "bad_request" }]);
      expect(nativeSent.length).toBe(before);
    } finally { nativeReply = undefined; }
  });

  test("resumeUseRecent binds under the sender's own frame URL, refuses a cross-origin URL, and is not accepted from the popup", async () => {
    local = { vaniBankHome: "mac-app" };
    try {
      const page = { tab: { id: 3, url: own }, frameId: 0, url: own };
      const before = nativeSent.length;
      for (const claim of [{ url: crossOrigin }, { tabId: 9 }]) {
        expect((await ask({ type: "resumeUseRecent", ...claim }, page)).replies[0]).toMatchObject({ code: "bad_request" });
      }
      expect((await ask({ type: "resumeUseRecent" }, {})).replies).toEqual([{ error: "resumeUseRecent is not accepted from the popup", code: "bad_request" }]);
      expect(nativeSent.length).toBe(before);
      const r = await ask({ type: "resumeUseRecent" }, page);
      expect(last()).toEqual({ op: "resumeUseRecent", key: own });
      await ask({ type: "resumeUseRecent", key: claimed }, page); // a key the page names is not read
      expect(last()).toEqual({ op: "resumeUseRecent", key: own });
      expect(r.replies).toEqual([{ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }]);
      // A form in an embedded frame binds under that frame's address, as resumePut does, so the next resumeGet finds it first.
      const embed = "https://boards.greenhouse.io/embed/job_app?for=acme&token=123";
      await ask({ type: "resumeUseRecent" }, { tab: { id: 3, url: "https://acme.example/careers" }, frameId: 4, url: embed });
      expect(last()).toEqual({ op: "resumeUseRecent", key: "https://boards.greenhouse.io/acme/jobs/123" });
    } finally { local = {}; }
  });

  test("the popup (no tab) names the page; it can never fetch the bytes", async () => {
    local = { vaniBankHome: "mac-app" };
    try {
      await ask({ type: "resumeInfo", url: claimed }, {});
      expect(last()).toEqual({ op: "resumeInfo", key: claimed });
      const before = nativeSent.length;
      const r = await ask({ type: "resumeGet", url: claimed }, {});
      expect(r.replies).toEqual([{ error: "resumeGet is not accepted from the popup", code: "bad_request" }]);
      expect(nativeSent.length).toBe(before);
    } finally { local = {}; }
  });

  test("View from the popup opens the active tab's resume, never a URL the message claims", async () => {
    activeTabs = [{ id: 1, url: own }];
    const r = await ask({ type: "resumePreview", url: claimed }, {});
    expect(last()).toEqual({ op: "resumeOpen", key: own });
    expect(r.replies).toEqual([{ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }]);
    activeTabs = [];
  });

  test("View with no active tab, or a page that is not a job, does not call the Mac app", async () => {
    activeTabs = [];
    const before = nativeSent.length;
    expect((await ask({ type: "resumePreview", url: own }, {})).replies).toEqual([{ found: false }]);
    activeTabs = [{ id: 1, url: "chrome://extensions" }];
    expect((await ask({ type: "resumePreview" }, {})).replies).toEqual([{ found: false }]);
    activeTabs = [{ id: 1 }];
    expect((await ask({ type: "resumePreview" }, {})).replies).toEqual([{ found: false }]);
    expect(nativeSent.length).toBe(before);
    activeTabs = [];
  });

  test("a content script's View uses its own frame URL", async () => {
    await ask({ type: "resumePreview" }, { tab: { id: 3, url: own }, frameId: 0, url: own });
    expect(last()).toEqual({ op: "resumeOpen", key: own });
    const before = nativeSent.length;
    for (const claim of [{ url: crossOrigin }, { key: claimed }, { tabId: 9 }]) {
      expect((await ask({ type: "resumePreview", ...claim }, { tab: { id: 3, url: own }, frameId: 0, url: own })).replies[0]).toMatchObject({ code: "bad_request" });
    }
    expect(nativeSent.length).toBe(before);
  });

  test("resumeShow from the popup is refused, and a page's bad PDF never reaches the Mac app", async () => {
    const before = nativeSent.length;
    const popup = await ask({ type: "resumeShow", name: "Resume_Synthetic.pdf", pdf: pdfOf(32) }, {});
    expect(popup.replies).toEqual([{ error: "resumeShow is not accepted from the popup", code: "bad_request" }]);
    const bad = await ask({ type: "resumeShow", name: "notes.docx", pdf: pdfOf(32) }, { tab: { id: 3, url: own }, frameId: 0, url: own });
    expect(bad.replies[0]).toMatchObject({ code: "bad_request" });
    const html = await ask({ type: "resumeShow", name: "r.pdf", pdf: btoa("<html>") }, { tab: { id: 3, url: own }, frameId: 0, url: own });
    expect(html.replies[0]).toMatchObject({ code: "bad_request" });
    expect(nativeSent.length).toBe(before);
  });

  test("resumeShow sends the checked PDF as resumeOpenData and not as a stored resume", async () => {
    const pdf = btoa("%PDF-1.4\n%%EOF\n");
    await ask({ type: "resumeShow", name: " Resume_Acme.pdf ", pdf }, { tab: { id: 3, url: own }, frameId: 0, url: own });
    expect(last()).toMatchObject({ op: "resumeOpenData", name: "Resume_Acme.pdf", pdf });
    expect(last()).not.toMatchObject({ op: "resumePut" });
  });

  test("a host that echoes the PDF does not get that echo through to the popup or the page", async () => {
    nativeReply = () => ({ ok: true, name: "Resume_Acme.pdf", bytes: 12, pdf: "SECRET" });
    try {
      activeTabs = [{ id: 1, url: own }];
      const popup = await ask({ type: "resumePreview", url: claimed }, {});
      expect(popup.replies).toEqual([{ ok: true, name: "Resume_Acme.pdf", bytes: 12 }]);
      expect(JSON.stringify(popup.replies)).not.toContain("SECRET");
      const page = await ask(
        { type: "resumeShow", name: "Resume_Acme.pdf", pdf: pdfOf(32) },
        { tab: { id: 3, url: own }, frameId: 0, url: own },
      );
      expect(page.replies).toEqual([{ ok: true, name: "Resume_Acme.pdf", bytes: 12 }]);
      expect(JSON.stringify(page.replies)).not.toContain("SECRET");
    } finally {
      nativeReply = undefined;
      activeTabs = [];
    }
  });

  test("a frame that is not the job falls back to the top page and still receives no PDF", async () => {
    const frame = "https://evil.example/pixel";
    nativeReply = m => {
      const key = (m as { key?: string }).key;
      return key === own
        ? { ok: true, name: "Resume_Acme.pdf", bytes: 20, pdf: "SECRET" }
        : { found: false };
    };
    try {
      const r = await ask(
        { type: "resumePreview" },
        { tab: { id: 3, url: own }, frameId: 4, url: frame },
      );
      expect(nativeSent.filter(m => (m as { op?: string }).op === "resumeOpen").map(m => (m as { key?: string }).key)).toContain(own);
      expect(r.replies).toEqual([{ ok: true, name: "Resume_Acme.pdf", bytes: 20 }]);
      expect(JSON.stringify(r.replies)).not.toContain("SECRET");
    } finally {
      nativeReply = undefined;
    }
  });

  const job = (n: number) => `https://boards.greenhouse.io/acme/jobs/${n}`;
  const topPage = "https://careers.acme.com/roles/1";

  async function forget(tabId: number): Promise<void> {
    for (const cb of updated) cb(tabId, { status: "loading" });
    await new Promise(r => setTimeout(r, 0));
  }

  test("a key or tab id from a content script is refused; it opens only its own frame", async () => {
    const before = nativeSent.length;
    const r = await ask(
      { type: "resumePreview", key: claimed, tabId: 99 },
      { tab: { id: 3, url: own }, frameId: 0, url: own },
    );
    expect(r.replies[0]).toMatchObject({ code: "bad_request" });
    expect(nativeSent.length).toBe(before);
    await ask({ type: "resumePreview" }, { tab: { id: 3, url: own }, frameId: 0, url: own });
    expect(nativeSent.slice(before)).toEqual([{ op: "resumeOpen", key: own }]);
  });

  test("a popup key that is not the tab the background reads, and not one of its frames, opens nothing", async () => {
    tabsById = [{ id: 7, url: job(2) }];
    const before = nativeSent.length;
    const r = await ask({ type: "resumePreview", key: own, tabId: 7 }, {});
    expect(r.replies).toEqual([{ found: false, changed: true }]);
    expect(nativeSent.length).toBe(before);
    tabsById = [];
  });

  test("the popup's tab id is re-read, and a URL in the message is not the page", async () => {
    tabsById = [{ id: 8, url: own }];
    nativeReply = m => (m as { key?: string }).key === own
      ? { found: true, name: "Resume_Acme.pdf", bytes: 20, pickedAt: "2026-10-19T00:00:00Z", pdf: "SECRET" }
      : { found: false };
    try {
      const r = await ask({ type: "resumeInfo", url: claimed, tabId: 8 }, {});
      expect(r.replies).toEqual([{ found: true, name: "Resume_Acme.pdf", bytes: 20, pickedAt: "2026-10-19T00:00:00Z", key: own }]);
      expect(JSON.stringify(r.replies)).not.toContain("SECRET");
      expect(nativeSent.filter(m => (m as { op?: string }).op === "resumeInfo").at(-1)).toEqual({ op: "resumeInfo", key: own });
    } finally {
      nativeReply = undefined;
      tabsById = [];
    }
  });

  test("a resume saved from a frame is shown when the top page has none", async () => {
    tabsById = [{ id: 40, url: topPage }];
    // A message that claims a different job is refused. Only the browser's frame URL is recorded.
    expect((await ask({ type: "frameReady", url: job(9) }, { tab: { id: 40 }, frameId: 4, url: job(2) })).replies[0]).toMatchObject({ code: "bad_request" });
    await ask({ type: "frameReady" }, { tab: { id: 40 }, frameId: 4, url: job(2) });
    nativeReply = m => {
      const key = (m as { key?: string }).key;
      const op = (m as { op?: string }).op;
      if (key === job(2) && op === "resumeInfo") return { found: true, name: "Resume_Other.pdf", bytes: 30, pickedAt: "2026-10-20T00:00:00Z", pdf: "SECRET" };
      if (key === job(2) && op === "resumeOpen") return { ok: true, name: "Resume_Other.pdf", bytes: 30, pdf: "SECRET" };
      return { found: false };
    };
    try {
      const info = await ask({ type: "resumeInfo", url: claimed, tabId: 40 }, {});
      expect(info.replies).toEqual([{ found: true, name: "Resume_Other.pdf", bytes: 30, pickedAt: "2026-10-20T00:00:00Z", key: job(2) }]);
      expect(JSON.stringify(info.replies)).not.toContain("SECRET");
      const before = nativeSent.length;
      const opened = await ask({ type: "resumePreview", key: job(2), tabId: 40 }, {});
      expect(opened.replies).toEqual([{ ok: true, name: "Resume_Other.pdf", bytes: 30 }]);
      expect(JSON.stringify(opened.replies)).not.toContain("SECRET");
      const openedKeys = nativeSent.slice(before).filter(m => (m as { op?: string }).op === "resumeOpen").map(m => (m as { key?: string }).key);
      expect(openedKeys).toEqual([job(2)]);
      const probed = nativeSent.filter(m => (m as { op?: string }).op === "resumeInfo").map(m => (m as { key?: string }).key);
      expect(probed).toContain(job(2));
      expect(probed).not.toContain(job(9));
    } finally {
      nativeReply = undefined;
      await forget(40);
      tabsById = [];
    }
  });

  test("the top page's resume wins over a frame, and two frames are not guessed", async () => {
    tabsById = [{ id: 41, url: own }];
    await ask({ type: "frameReady" }, { tab: { id: 41 }, frameId: 4, url: job(3) });
    nativeReply = () => ({ found: true, name: "Resume_Top.pdf", bytes: 11, pickedAt: "2026-10-19T00:00:00Z" });
    try {
      const info = await ask({ type: "resumeInfo", url: claimed, tabId: 41 }, {});
      expect(info.replies[0]).toMatchObject({ found: true, name: "Resume_Top.pdf", key: own });
      const infos = nativeSent.filter(m => (m as { op?: string }).op === "resumeInfo").map(m => (m as { key?: string }).key);
      expect(infos.at(-1)).toBe(own);
      expect(infos.filter(k => k === job(3)).length).toBe(0);
    } finally {
      nativeReply = undefined;
    }
    await forget(41);
    tabsById = [{ id: 42, url: topPage }];
    await ask({ type: "frameReady" }, { tab: { id: 42 }, frameId: 2, url: job(4) });
    await ask({ type: "frameReady" }, { tab: { id: 42 }, frameId: 3, url: job(5) });
    nativeReply = m => {
      const key = (m as { key?: string }).key;
      if (key === job(4) || key === job(5)) return { found: true, name: "Resume_Other.pdf", bytes: 10, pickedAt: "" };
      return { found: false };
    };
    try {
      const before = nativeSent.length;
      const r = await ask({ type: "resumePreview", tabId: 42 }, {});
      expect(r.replies).toEqual([{ found: false, several: true }]);
      const opens = nativeSent.slice(before).filter(m => (m as { op?: string }).op === "resumeOpen").map(m => (m as { key?: string }).key);
      expect(opens).toEqual([topPage]);
    } finally {
      nativeReply = undefined;
      await forget(41);
      await forget(42);
      tabsById = [];
    }
  });

  test("more frame resumes than the probe cap are not opened and are not all asked", async () => {
    tabsById = [{ id: 43, url: topPage }];
    for (let n = 2; n <= 11; n++) {
      await ask({ type: "frameReady" }, { tab: { id: 43 }, frameId: n, url: job(n) });
    }
    nativeReply = () => ({ found: false });
    try {
      const before = nativeSent.length;
      const r = await ask({ type: "resumeInfo", url: topPage, tabId: 43 }, {});
      expect(r.replies).toEqual([{ found: false, several: true }]);
      const asked = nativeSent.slice(before).filter(m => (m as { op?: string }).op === "resumeInfo");
      expect(asked).toEqual([{ op: "resumeInfo", key: topPage }]);
    } finally {
      nativeReply = undefined;
      await forget(43);
      tabsById = [];
    }
  });

  test("a successful popup open tells the page, with the file name and without the page URL", async () => {
    activeTabs = [{ id: 1, url: own }];
    nativeReply = () => ({ ok: true, name: "Resume_Acme.pdf", bytes: 12, pdf: "SECRET" });
    tabReply = () => ({ shown: true });
    const before = tabSent.length;
    try {
      await ask({ type: "resumePreview" }, {});
      const notes = tabSent.slice(before).filter(s => (s.msg as { type?: string }).type === "resumeNoted");
      expect(notes).toEqual([{ tabId: 1, msg: { type: "resumeNoted", name: "Resume_Acme.pdf" }, frameId: 0 }]);
      expect(JSON.stringify(notes)).not.toContain("SECRET");
      expect(JSON.stringify(notes)).not.toContain(own);
    } finally {
      nativeReply = undefined;
      activeTabs = [];
      tabReply = () => undefined;
    }
  });

  test("a page with no content script gets a toolbar badge, and a disguised name is not sent to the page", async () => {
    const badges: string[] = [];
    const chromeObj = g.chrome as { action?: { setBadgeText: (d: { tabId: number; text: string }) => Promise<void>; setBadgeBackgroundColor?: (d: unknown) => Promise<void>; getBadgeText?: (d: { tabId: number }) => Promise<string> } };
    chromeObj.action = {
      setBadgeText: async d => { badges.push(d.text); },
      setBadgeBackgroundColor: async () => undefined,
      getBadgeText: async () => badges.at(-1) ?? "",
    };
    activeTabs = [{ id: 1, url: own }];
    tabReply = () => { throw new Error("no receiver"); };
    nativeReply = () => ({ ok: true, name: "Resume_\u202Efdp.pdf", bytes: 12 });
    const before = tabSent.length;
    try {
      const r = await ask({ type: "resumePreview" }, {});
      expect(r.replies[0]).toMatchObject({ ok: true });
      const notes = tabSent.slice(before).filter(s => (s.msg as { type?: string }).type === "resumeNoted");
      expect(notes).toEqual([]);
      expect(badges).toContain("PDF");
    } finally {
      nativeReply = undefined;
      activeTabs = [];
      tabReply = () => undefined;
      chromeObj.action = undefined;
    }
  });

  test("a waiting question badge is not replaced by the PDF badge", async () => {
    const badges: string[] = [];
    const chromeObj = g.chrome as { action?: { setBadgeText: (d: { tabId: number; text: string }) => Promise<void>; setBadgeBackgroundColor?: (d: unknown) => Promise<void>; getBadgeText?: (d: { tabId: number }) => Promise<string> } };
    chromeObj.action = {
      setBadgeText: async d => { badges.push(d.text); },
      setBadgeBackgroundColor: async () => undefined,
      getBadgeText: async () => "✓?",
    };
    activeTabs = [{ id: 1, url: own }];
    tabReply = () => { throw new Error("no receiver"); };
    nativeReply = () => ({ ok: true, name: "Resume_Acme.pdf", bytes: 12 });
    try {
      const r = await ask({ type: "resumePreview" }, {});
      expect(r.replies[0]).toMatchObject({ ok: true });
      expect(badges).toEqual([]);
    } finally {
      nativeReply = undefined;
      activeTabs = [];
      tabReply = () => undefined;
      chromeObj.action = undefined;
    }
  });

  test("a resumePreview key that is not a string is refused before the Mac app is asked", async () => {
    const before = nativeSent.length;
    expect((await ask({ type: "resumePreview", key: 1 }, {})).replies).toEqual([{ error: "malformed resumePreview message" }]);
    expect((await ask({ type: "resumePreview", tabId: -1 }, {})).replies).toEqual([{ error: "malformed resumePreview message" }]);
    expect((await ask({ type: "resumeInfo", url: own, tabId: 1.5 }, {})).replies).toEqual([{ error: "malformed resumeInfo message" }]);
    expect(nativeSent.length).toBe(before);
  });
});

describe("ingestJobs", () => {
  const page = { url: "https://careers.acme.com/search?q=engineer", title: "Jobs at Acme" };
  const job = { title: "Staff Engineer", company: "Acme", location: "Remote", url: "https://careers.acme.com/jobs/1", snippet: "Build things" };

  test("is forwarded to the host as jobsIngest, with only the contract's fields", async () => {
    const r = await ask({ type: "ingestJobs", page: { ...page, extra: 1 }, saveSearch: true, jobs: [{ ...job, relevance: { score: 9 }, posted: "2026-10-01T00:00:00Z" }, job] });
    expect(nativeSent.at(-1)).toEqual({
      op: "jobsIngest",
      page,
      save_search: true,
      jobs: [{ ...job, posted: "2026-10-01T00:00:00Z" }, job],
    });
    // No Mac app here: the unreachable host is a coded reply, shown to the user rather than swallowed.
    expect(r.replies).toEqual([{ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }]);
  });

  test("a batch over a bound never reaches the host", async () => {
    const before = nativeSent.length;
    const r = await ask({ type: "ingestJobs", page, saveSearch: false, jobs: [{ ...job, url: "javascript:alert(1)" }] });
    expect(r.replies).toEqual([{ error: "malformed ingestJobs message" }]);
    expect(nativeSent.length).toBe(before);
  });

  test("store build rejects ingestJobs with unavailable and reaches no host", async () => {
    const before = nativeSent.length;
    g.VANI_STORE_BUILD = true;
    try {
      const r = await ask({ type: "ingestJobs", page, saveSearch: false, jobs: [job] });
      expect(r.replies).toEqual([{ error: "Job scraping is not part of this build.", code: "unavailable" }]);
      expect(nativeSent.length).toBe(before);
    } finally {
      delete g.VANI_STORE_BUILD;
    }
  });
});

describe("message checks", () => {
  test("every content message type is accepted with its own fields, and bad options are refused", () => {
    for (const m of [{ type: "scan" }, { type: "fill" }, { type: "fill", overwrite: true, typeahead: false }, { type: "capture" }, { type: "clearMarks" }, { type: "appliedShow" }, { type: "stillFilling" }, { type: "fillProbe" }, { type: "fillProbe", fillId: "f-1" }, { type: "resumeNoted", name: "Resume_Acme.pdf" }]) {
      expect(checkToContent(m)).toEqual({ msg: m as never });
    }
    expect(checkToContent({ type: "fillProbe", fillId: "bad id!" })).toEqual({ error: "malformed fillProbe message" });
    expect(checkToContent({ type: "resumeNoted", name: "" })).toEqual({ error: "malformed resumeNoted message" });
    expect(checkToContent({ type: "fill", overwrite: "yes" })).toEqual({ error: "malformed fill message" });
    const urls200 = Array.from({ length: 200 }, (_, i) => `https://www.linkedin.com/jobs/view/${i + 10000}/`);
    expect(checkToContent({ type: "crawlToVani", saveSearch: false, mode: "page", urls: urls200 })).toEqual({
      msg: { type: "crawlToVani", saveSearch: false, mode: "page", urls: urls200 } as never,
    });
    const urls201 = [...urls200, "https://www.linkedin.com/jobs/view/999999/"];
    expect(checkToContent({ type: "crawlToVani", saveSearch: false, mode: "page", urls: urls201 })).toEqual({
      error: "malformed crawlToVani message",
    });
  });

  test("editAnswer accepts key, value array, and optional review flag", () => {
    expect(checkToBackground({ type: "editAnswer", key: "phone", value: ["555-0100"] })).toEqual({ msg: { type: "editAnswer", key: "phone", value: ["555-0100"] } as never });
    expect(checkToBackground({ type: "editAnswer", key: "phone", value: ["555-0100"], review: true })).toEqual({ msg: { type: "editAnswer", key: "phone", value: ["555-0100"], review: true } as never });
    expect(checkToBackground({ type: "editAnswer", key: "phone", value: ["555-0100"], review: "yes" })).toEqual({ error: "malformed editAnswer message" });
  });

  test("background messages: the inherited Object keys are not message types", () => {
    for (const t of ["constructor", "hasOwnProperty", "valueOf"]) expect(checkToBackground({ type: t })).toEqual({ error: "unknown message type" });
    expect(checkToBackground({ type: "jobStart", kind: "rm", request: {} })).toEqual({ error: "malformed jobStart message" });
    // The keyed resume build is a job kind of its own, and its lookup is bounded like jobRow's.
    expect(checkToBackground({ type: "jobStart", kind: "resumeJob", request: { key: "gh:acme:1" } })).toEqual({ msg: { type: "jobStart", kind: "resumeJob", request: { key: "gh:acme:1" } } as never });
    // Review (autofilljob.ts) is a job kind of its own.
    expect(checkToBackground({ type: "jobStart", kind: "autofill", request: { v: 1 } })).toEqual({ msg: { type: "jobStart", kind: "autofill", request: { v: 1 } } as never });
    // The posting URL is the browser's sender URL: its bound is checked where it is read (jobRow and jobKey handlers).
    expect(checkToBackground({ type: "jobKey" })).toEqual({ msg: { type: "jobKey" } });
  });
});

// With the Mac app present: what the background asks it, and how often.
describe("Mac app bank round trips", () => {
  type Row = { key: string; fills: number; [k: string]: unknown };
  const host = {
    rev: 7,
    answers: {} as Record<string, Row>,
    calls: [] as Array<Record<string, unknown>>,
    /** Upcoming patches to refuse as a conflict, bumping the rev as a concurrent writer would. */
    conflicts: 0,
    failPatch: false,
    /** Upserted rows the host screens out as secret on the next patch (it stores the rest). */
    dropSecret: 0,
    /** What the concurrent writer saves when a conflict is refused (a person editing in the Mac app). */
    onConflict: undefined as (() => void) | undefined,
    /** The bank's settings.disabledHosts. */
    disabledHosts: [] as string[],
  };
  const ops = (): string[] => host.calls.map(c => String(c.op));
  const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));
  let originalSend: unknown;

  function row(key: string, fills = 0): Row {
    return { key, labels: [key], kind: "text", value: ["v"], sensitivity: "standard", signatures: [], uses: 1, fills, updatedAt: "2026-01-01T00:00:00Z", review: false };
  }

  function reply(m: Record<string, unknown>): unknown {
    switch (m.op) {
      case "ping": return { ok: true, protocol: 1, rev: host.rev };
      case "get": return { rev: host.rev, bank: { version: 1, answers: host.answers, settings: { captureSelfId: false, disabledHosts: host.disabledHosts } } };
      case "log": return { ok: true };
      case "patch": {
        if (host.failPatch) return { error: "disk full" };
        if (host.conflicts > 0) { host.conflicts--; host.onConflict?.(); host.rev++; return { conflict: true, rev: host.rev }; }
        if (m.baseRev !== undefined && m.baseRev !== host.rev) return { conflict: true, rev: host.rev };
        const upsert = m.upsert as Row[];
        const dropped = Math.min(host.dropSecret, upsert.length);
        for (const a of upsert.slice(dropped)) host.answers[a.key] = a;
        for (const k of m.delete as string[]) delete host.answers[k];
        host.rev++;
        return { rev: host.rev, droppedSecret: dropped };
      }
      default: return { error: "unknown op" };
    }
  }

  beforeAll(() => {
    const rt = (g.chrome as { runtime: { sendNativeMessage: unknown } }).runtime;
    originalSend = rt.sendNativeMessage;
    rt.sendNativeMessage = (_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) => {
      host.calls.push(m);
      queueMicrotask(() => cb(JSON.parse(JSON.stringify(reply(m)))));
    };
  });
  afterAll(() => { (g.chrome as { runtime: { sendNativeMessage: unknown } }).runtime.sendNativeMessage = originalSend; });

  async function reset(): Promise<void> {
    local = {};
    host.rev = 7;
    host.answers = { city: row("city", 2), zip: row("zip", 5), name: row("name", 0) };
    host.conflicts = 0;
    host.failPatch = false;
    host.dropSecret = 0;
    host.onConflict = undefined;
    host.disabledHosts = [];
    await ask({ type: "deleteAnswer", key: "nothing-here" }); // any write drops the memo
    host.calls.length = 0;
  }

  test("ten getBank calls inside the window make one native get, and the reply carries the revision", async () => {
    await reset();
    const rs = await Promise.all(Array.from({ length: 10 }, () => ask({ type: "getBank" })));
    for (const r of rs) expect(r.replies[0]).toMatchObject({ mode: "mac-app", rev: 8 });
    expect(ops().filter(o => o === "get").length).toBe(1);
  });

  test("the first getBank after the window asks again", async () => {
    await reset();
    await ask({ type: "getBank" });
    await ask({ type: "getBank" });
    expect(ops().filter(o => o === "get").length).toBe(1);
    await sleep(2_050);
    await ask({ type: "getBank" });
    expect(ops().filter(o => o === "get").length).toBe(2);
  });

  test("getBank with fresh asks the Mac app again inside the window and hands back what changed behind the memo", async () => {
    await reset();
    await ask({ type: "getBank" });
    host.answers.city = { ...row("city", 9), value: ["Munich"] }; // the Mac app edited it; nothing here saw that
    const stale = (await ask({ type: "getBank" })).replies[0] as { bank: { answers: Record<string, Row> } };
    expect(stale.bank.answers.city!.value).toEqual(["v"]); // the default is still the memo
    const fresh = (await ask({ type: "getBank", fresh: true })).replies[0] as { bank: { answers: Record<string, Row> } };
    expect(fresh.bank.answers.city!.value).toEqual(["Munich"]);
    expect(ops().filter(o => o === "get").length).toBe(2);
  });

  test("a fresh getBank says how long its native read took; a memoised one does not", async () => {
    await reset();
    const fresh = (await ask({ type: "getBank", fresh: true })).replies[0] as { native?: { ms: number; chunks: number } };
    expect(fresh.native?.chunks).toBe(1);
    expect(Number.isInteger(fresh.native?.ms)).toBe(true);
    const memo = (await ask({ type: "getBank" })).replies[0] as { native?: unknown };
    expect(memo.native).toBeUndefined();
  });

  test("getBank fresh must be a boolean", async () => {
    expect(await ask({ type: "getBank", fresh: "yes" })).toEqual({ async: false, replies: [{ error: "malformed getBank message" }] });
  });

  test("concurrent getBank calls make one native get", async () => {
    await reset();
    await Promise.all([ask({ type: "getBank" }), ask({ type: "getBank" }), ask({ type: "getBank" })]);
    expect(ops().filter(o => o === "get").length).toBe(1);
  });

  test("filled patches only the affected rows, counting a key once per use, against the revision it read", async () => {
    await reset();
    await ask({ type: "getBank" });
    host.calls.length = 0;
    expect((await ask({ type: "filled", keys: ["city", "city", "name"] }, content)).replies).toEqual([{ ok: true }]);
    expect(ops().filter(o => o !== "log")).toEqual(["patch"]); // no get, no put: the memo served the read
    const patch = host.calls.find(c => c.op === "patch")!;
    expect((patch.upsert as Row[]).map(r => [r.key, r.fills])).toEqual([["city", 4], ["name", 1]]);
    expect(patch.baseRev).toBe(8);
    expect(patch.delete).toEqual([]);
    expect(host.answers.zip!.fills).toBe(5);
    // The next read is the patched bank, from the memo.
    host.calls.length = 0;
    const next = (await ask({ type: "getBank" })).replies[0] as { bank: { answers: Record<string, Row> }; rev: number };
    expect(next.rev).toBe(9);
    expect(next.bank.answers.city!.fills).toBe(4);
    expect(ops()).toEqual([]);
  });

  test("a conflict drops the memo; filled reads once more, retries once, and loses nothing", async () => {
    await reset();
    await ask({ type: "getBank" });
    host.calls.length = 0;
    host.conflicts = 1; // someone else wrote since
    host.answers.city = row("city", 10); // and their row is what must be counted on
    expect((await ask({ type: "filled", keys: ["city"] }, content)).replies).toEqual([{ ok: true }]);
    expect(ops().filter(o => o !== "log")).toEqual(["patch", "get", "patch"]);
    expect(host.answers.city!.fills).toBe(11);
  });

  test("two conflicts in a row: the loss is logged with counts only and the page gets a reply, not a throw", async () => {
    await reset();
    await ask({ type: "getBank" });
    host.calls.length = 0;
    host.conflicts = 2;
    const r = await ask({ type: "filled", keys: ["city", "zip"] }, content);
    expect(r.replies).toEqual([{ ok: false, error: "fill counts were not saved" }]);
    await sleep(10);
    const logged = host.calls.filter(c => c.op === "log").map(c => c.entry as { event: string; counts: Record<string, number> });
    expect(logged.at(-1)).toEqual({ event: "fill", counts: { filled: 2, countsLost: 2 } });
    expect(JSON.stringify(host.calls.filter(c => c.op === "log"))).not.toContain("\"v\""); // no answer content
    expect(host.answers.city!.fills).toBe(2);
  });

  test("a host that refuses the patch is the same: logged, answered, not thrown", async () => {
    await reset();
    host.failPatch = true;
    const r = await ask({ type: "filled", keys: ["city"] }, content);
    expect(r.replies).toEqual([{ ok: false, error: "fill counts were not saved" }]);
    expect(host.answers.city!.fills).toBe(2);
  });

  test("a basics save the Mac app refuses is an error naming the Mac app and its reason", async () => {
    await reset();
    host.failPatch = true;
    const reply = (await ask({ type: "capture", host: "vani-basics", fields: [cityBasic] })).replies[0] as { error?: string; added?: number };
    expect(reply.added).toBeUndefined();
    expect(reply.error).toContain("the Mac app did not save it");
    expect(reply.error).toContain("disk full");
  });

  test("rows the Mac app drops as secret are not reported as saved", async () => {
    await reset();
    host.dropSecret = 1;
    const reply = (await ask({ type: "capture", host: "vani-basics", fields: [cityBasic, { ...cityBasic, label: "Country", autocomplete: "country-name", value: ["Testland"] }] })).replies[0];
    const r = reply as { added: number; updated: number; skippedSecret: number };
    expect(r.skippedSecret).toBe(1);
    expect(r.added + r.updated).toBe(1); // two sent, one stored
    expect(r.added).toBe(0); // a dropped row comes off the added count first
    expect(host.answers.country).toBeDefined(); // the host kept one of the two
    expect(host.answers.city!.value).toEqual(["v"]); // and dropped the other: the old row stands
    // Which row the app dropped is not said, so no row is claimed as stored (a "learned" fill-report row would hide an issue).
    expect((reply as { stored?: number[] }).stored).toEqual([]);
  });

  test("a capture writes against the revision its delta was read at, and reads again when the Mac app saved in between", async () => {
    await reset();
    host.conflicts = 1; // the person saved in the Mac app between the capture's read and its write
    // ...a wording of their own on the very answer this capture updates: a retry that reused its first delta would drop it.
    host.onConflict = () => { host.answers.city = { ...host.answers.city!, labels: ["city", "zqtown of residence"] }; };
    const reply = (await ask({ type: "capture", host: "vani-basics", fields: [cityBasic] })).replies[0] as { error?: string; updated?: number; added?: number };
    expect(reply.error).toBeUndefined();
    const patches = host.calls.filter(c => c.op === "patch");
    expect(patches.length).toBe(2);
    for (const p of patches) expect(typeof p.baseRev).toBe("number"); // never a blind write over the person's save
    expect(patches[1]!.baseRev).toBe(patches[0]!.baseRev as number + 1); // the retry read the moved bank
    expect(host.answers.city!.value).toEqual(cityBasic.value);
    expect(host.answers.city!.labels).toContain("zqtown of residence"); // the delta was computed again on the moved bank
  });

  test("a site turned off in the save that moved the bank refuses the retry", async () => {
    await reset();
    host.conflicts = 1;
    // The owner's concurrent save turns capture off for this site (the bank's settings.disabledHosts).
    host.onConflict = () => { host.disabledHosts = ["jobs.example"]; };
    const field = { kind: "text", label: "Favourite tool", name: "", autocomplete: "", automationId: "", options: [], required: false, value: ["Zqhammer"] };
    const r = (await ask({ type: "capture", fields: [field] }, { tab: { id: 9, url: "https://jobs.example/apply" }, frameId: 0, url: "https://jobs.example/apply" })).replies[0] as { error?: string; code?: string };
    expect(r.code).toBe("host_disabled");
    expect(host.calls.filter(c => c.op === "patch").length).toBe(1); // nothing written after the refusal
    expect(host.answers["favourite tool"]).toBeUndefined();
  });

  test("a bank that keeps moving under a capture is an error after a bounded number of tries, never a blind write", async () => {
    await reset();
    host.conflicts = 10;
    const reply = (await ask({ type: "capture", host: "vani-basics", fields: [cityBasic] })).replies[0] as { error?: string };
    expect(reply.error).toContain("the Mac app did not save it");
    expect(reply.error).toContain("changed concurrently");
    expect(host.calls.filter(c => c.op === "patch").length).toBe(3);
    expect(host.answers.city!.value).toEqual(["v"]);
  });

  test("a capture the app took whole names the rows it stored, by their index in the message", async () => {
    await reset();
    const reply = (await ask({ type: "capture", host: "jobs.example", fields: [
      { kind: "text", label: "Favourite tool", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [""] },
      { kind: "text", label: "Favourite tool brand", name: "", autocomplete: "", automationId: "", options: [], required: false, value: ["Acme"] },
    ] })).replies[0] as { added: number; stored?: number[] };
    expect(reply.added).toBe(1);
    expect(reply.stored).toEqual([1]); // the empty row was skipped
  });

  test("a key the bank no longer holds is not invented", async () => {
    await reset();
    expect((await ask({ type: "filled", keys: ["deleted-meanwhile"] }, content)).replies).toEqual([{ ok: true }]);
    expect(ops().includes("patch")).toBe(false);
  });
});

// Slice w2b (232): the background checks the owner's disabled sites itself. The host comes from the browser's
// sender (the frame's URL, and the tab's top URL for a sub-frame), never from the message body.
describe("capture from a page honours disabledHosts", () => {
  const field = { ...cityBasic };
  const bankWith = (hosts: string[]) => ({ version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: hosts } });
  const page = (url: string) => ({ tab: { id: 9, url }, frameId: 0, url });
  const stored = () => (local.vaniBank as { answers: Record<string, unknown> } | undefined)?.answers ?? {};
  beforeEach(async () => {
    // The browser-storage path: the Mac-app describe above leaves a host behind, and the store keeps trying it
    // until one read fails. Burn that failure here so the first test reads the browser bank.
    nativeReply = undefined;
    await ask({ type: "getBank", fresh: true });
  });

  test("a disabled host's capture is refused and stores nothing", async () => {
    local = { vaniBank: bankWith(["jobs.example"]) };
    const r = (await ask({ type: "capture", fields: [field] }, page("https://jobs.example/apply"))).replies[0];
    expect(r).toMatchObject({ code: "host_disabled" });
    expect(Object.keys(stored())).toEqual([]);
  });

  test("a page capture that supplies host is refused with bad_request and stores nothing", async () => {
    local = { vaniBank: bankWith([]) };
    for (const host of ["elsewhere.example", "jobs.example", "vani-basics", undefined]) {
      for (const sender of [page("https://other.example/apply"), { tab: { id: 9, url: "https://company.example/careers" }, frameId: 4, url: "https://boards.embed.example/form" }]) {
        const r = (await ask({ type: "capture", host, fields: [field] }, sender)).replies[0];
        expect(r, String(host)).toEqual({ error: "capture from a page carries no host", code: "bad_request" });
      }
    }
    expect(Object.keys(stored())).toEqual([]);
  });

  test("an enabled host saves under the browser sender's host", async () => {
    local = { vaniBank: bankWith(["jobs.example"]) };
    const namedField = { ...field, name: "city_input" };
    const ok = (await ask({ type: "capture", fields: [namedField] }, page("https://other.example/apply"))).replies[0];
    expect(ok).toMatchObject({ added: 1 });
    const city = stored().city as { signatures?: string[] } | undefined;
    expect(city?.signatures).toContain("other.example|city_input");
  });

  test("a prototype-inherited host on a page capture is ignored and cannot trigger BASICS_HOST deletion", async () => {
    local = {
      vaniBank: {
        version: 1,
        answers: {
          city: { key: "city", labels: ["City"], kind: "text", value: ["Testville"], sensitivity: "standard", uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", signatures: [] },
        },
        settings: { captureSelfId: false, disabledHosts: [] },
      },
    };
    const clearCity = { ...field, value: [""] };
    const msg = Object.assign(Object.create({ host: "vani-basics" }), { type: "capture", fields: [clearCity] });
    const r = (await ask(msg, page("https://other.example/apply"))).replies[0];
    expect(r).toMatchObject({ added: 0, updated: 0, skippedEmpty: 1 });
    expect((stored().city as { value: string[] } | undefined)?.value).toEqual(["Testville"]);
  });

  test("the list matches in any case and with a trailing dot, on either side", async () => {
    for (const [listed, url] of [["JOBS.Example", "https://jobs.example/a"], ["jobs.example.", "https://jobs.example/a"], [" jobs.example", "https://JOBS.EXAMPLE./a"]] as const) {
      local = { vaniBank: bankWith([listed]) };
      const r = (await ask({ type: "capture", fields: [field] }, page(url))).replies[0];
      expect(r, `${listed} vs ${url}`).toMatchObject({ code: "host_disabled" });
      expect(Object.keys(stored())).toEqual([]);
    }
  });

  test("rule: an iframe is refused when its own host or its tab's top host is disabled, and attributes signatures to its own frame host", async () => {
    const frame = (top: string) => ({ tab: { id: 9, url: top }, frameId: 4, url: "https://boards.embed.example/form" });
    local = { vaniBank: bankWith(["company.example"]) };
    expect((await ask({ type: "capture", fields: [field] }, frame("https://company.example/careers"))).replies[0]).toMatchObject({ code: "host_disabled" });
    expect(Object.keys(stored())).toEqual([]);
    local = { vaniBank: bankWith(["boards.embed.example"]) };
    expect((await ask({ type: "capture", fields: [field] }, frame("https://company.example/careers"))).replies[0]).toMatchObject({ code: "host_disabled" });
    local = { vaniBank: bankWith(["unrelated.example"]) };
    const namedField = { ...field, name: "city_input" };
    expect((await ask({ type: "capture", fields: [namedField] }, frame("https://company.example/careers"))).replies[0]).toMatchObject({ added: 1 });
    const city = stored().city as { signatures?: string[] } | undefined;
    expect(city?.signatures).toContain("embed.example|city_input");
    expect(city?.signatures?.some(s => s.startsWith("company.example|"))).toBe(false);
  });

  test("a bank that cannot be read refuses the capture instead of allowing it", async () => {
    local = { vaniBank: bankWith([]) };
    localGetFails = "storage unavailable";
    try {
      const r = (await ask({ type: "capture", fields: [field] }, page("https://jobs.example/apply"))).replies[0];
      expect(r).toMatchObject({ code: "bank_unreadable" });
    } finally {
      localGetFails = null;
    }
    expect(Object.keys(stored())).toEqual([]);
  });

  test("a page sender whose URL has no host is refused", async () => {
    local = { vaniBank: bankWith([]) };
    for (const url of [undefined, "", "not a url", "about:blank"]) {
      const r = (await ask({ type: "capture", fields: [field] }, { tab: { id: 9 }, frameId: 0, ...(url === undefined ? {} : { url }) })).replies[0];
      expect(r, String(url)).toMatchObject({ code: "bad_request" });
    }
    expect(Object.keys(stored())).toEqual([]);
  });

  test("the popup (no tab) is not subject to the page rule: the owner's own save and BASICS_HOST clear land", async () => {
    local = { vaniBank: bankWith(["vani-basics"]) };
    expect((await ask({ type: "capture", host: "vani-basics", fields: [field] })).replies[0]).toMatchObject({ added: 1 });
    expect((stored().city as { value: string[] } | undefined)?.value).toEqual(["Testville"]);
    // Clearing a basic from the popup (including when host is omitted and defaults to BASICS_HOST) removes it.
    expect((await ask({ type: "capture", fields: [{ ...field, value: [""] }] })).replies[0]).toMatchObject({ updated: 1 });
    expect(stored().city).toBeUndefined();
  });

  test("capture schema accepts absent or bounded host and rejects empty or oversized host", () => {
    expect(checkToBackground({ type: "capture", fields: [] })).toHaveProperty("msg");
    expect(checkToBackground({ type: "capture", host: "vani-basics", fields: [] })).toHaveProperty("msg");
    expect(checkToBackground({ type: "capture", host: "a".repeat(255), fields: [] })).toHaveProperty("msg");
    expect(checkToBackground({ type: "capture", host: "", fields: [] })).toEqual({ error: "malformed capture message" });
    expect(checkToBackground({ type: "capture", host: "a".repeat(256), fields: [] })).toEqual({ error: "malformed capture message" });
    expect(checkToBackground({ type: "capture", host: 123, fields: [] })).toEqual({ error: "malformed capture message" });
  });
});

// Card ft-8ab8faff3c5f2995adea11dd40bc17a4: the sender context is built once from the browser's sender, and a page message
// carries no URL or tab id. Every type x kind below runs through the real listener.
describe("sender context: no page message steers a native call", () => {
  const EVIL = "https://evil.example/steal";
  const A = "https://a.example/jobs/1";
  const B = "https://b.example/search?q=x";
  const senders: Record<SenderKind, object> = {
    popup: {},
    extensionTab: { tab: { id: 7, url: EXT + "popup.html" }, frameId: 0, url: EXT + "popup.html" },
    topFrame: { tab: { id: 5, url: A }, frameId: 0, url: A },
    subframe: { tab: { id: 5, url: A }, frameId: 3, url: A },
    unknown: { url: EVIL },
  };
  const kinds = Object.keys(senders) as SenderKind[];
  const keys = () => Object.keys(SENDER_POLICY) as PolicyKey[];
  const typeOf = (k: string) => k.split(".")[0]!;
  const pdf = btoa("%PDF-1.4\n%%EOF\n");
  const job = { title: "Staff Engineer", company: "Acme", location: "Remote", url: "https://a.example/jobs/1", snippet: "Build things" };
  const jobB = { title: "Staff Engineer", company: "Beta", location: "Remote", url: "https://b.example/jobs/1", snippet: "Build things" };
  /** One valid body per key; url and tabId fields are what a page must not send. */
  const body: Record<PolicyKey, Record<string, unknown>> = {
    getBank: {}, capture: { fields: [] }, filled: { keys: [] }, fillReport: { report: { v: 1, trigger: "fill", exit: "done", portal: "other", scan: { fields: 0, capped: false, nodesCapped: false, unread: 0 }, filled: 0, rowsDropped: 0, rows: [] } }, setSettings: { settings: { captureSelfId: true } },
    deleteAnswer: { key: "k" }, editAnswer: { key: "k", value: ["v"] }, replaceBank: { json: "{}" }, draft: { question: "Why?" },
    "contacts.get": { op: "get", key: "email" }, "contacts.choose": { op: "choose", label: "Email", kind: "email" },
    "contacts.put": { op: "put", key: "email", text: "synthetic@example.test" }, "contacts.list": { op: "list" },
    "contacts.import": { op: "import", items: [{ key: "email", text: "synthetic@example.test" }] },
    contactsCopied: {}, jobStart: { kind: "suggest", request: {} }, jobPoll: { job: "j1" }, similar: { texts: ["A", "B"], split: 1, private: false, minCos: 0.95 },
    appliedSignal: {}, appliedPending: {}, jobRow: {}, jobKey: {}, appliedMark: {}, appliedDismiss: {}, bootContent: {}, bootCrawler: {}, frameReady: {}, frames: {},
    ingestJobs: { page: { url: A, title: "Jobs" }, saveSearch: false, jobs: [job] },
    armSaveSearch: { tabId: 77, origin: "https://a.example" },
    coverGet: {}, coverInfo: { url: A }, coverOpen: { url: A }, resumeGet: {}, resumeRecent: {}, resumeUseRecent: {}, resumeLegacyInfo: {}, resumeUseLegacy: {}, resumeInfo: { url: A }, resumePut: { name: "R.pdf", pdf },
    resumeDelete: { url: A }, resumePreview: {}, resumeShow: { name: "R.pdf", pdf }, attachResume: { name: "R.pdf", pdf, pickedAt: "" },
    fillHeartbeat: {}, fillSettled: {}, fillRun: {},
    submitPage: { armed: true }, submitBegin: {}, submitConfirm: {}, submitUnconfirmed: {}, submitClear: {},
    vaultStatus: {}, vaultEnable: { passphrase: "correct horse battery staple" }, vaultUnlock: { passphrase: "correct horse battery staple" },
    vaultLock: {}, vaultDisable: { passphrase: "correct horse battery staple" }, vaultKeepOsDisk: {}, vaultReset: {},
    credCheck: {}, credGet: {}, credPut: { username: "synthetic@example.test", password: "synthetic-password-123" }, credDelete: {},
    credStatus: {}, credListOrigins: {}, credUnlock: { passphrase: "correct horse battery staple" }, credLock: {}, credReset: {},
    credMigrate: { passphrase: "correct horse battery staple" },
    exportDiagnosticBundle: {},
    flowStart: { maxSteps: 5 },
    flowStatus: {},
    flowStepChanged: { stepSignature: "step-2" },
    flowStop: {},
  };
  const WORDS: Record<SenderKind, string> = { popup: "the popup", extensionTab: "an extension page in a tab", topFrame: "a page", subframe: "a page", unknown: "an unrecognised sender" };

  test("every type x kind: refused exactly where the table says, and a refusal runs nothing", async () => {
    for (const k of keys()) {
      for (const kind of kinds) {
        const before = { local: JSON.stringify(local), natives: nativeSent.length, tabs: tabSent.length };
        const r = (await ask({ type: typeOf(k), ...body[k] }, senders[kind])).replies[0] as { error?: string; code?: string };
        const refusal = { error: `${k} is not accepted from ${WORDS[kind]}`, code: "bad_request" };
        if (SENDER_POLICY[k].includes(kind)) {
          expect([k, kind, r]).not.toEqual([k, kind, refusal]);
          expect([k, kind, r?.error]).not.toEqual([k, kind, UNKNOWN_MESSAGE]);
          // An allowed fillRun leaves a fire-and-forget silent-frame report behind (reportSilentFrames); let it land before the next refusal is measured.
          await new Promise(res => setTimeout(res, 20));
        } else {
          expect([k, kind, r]).toEqual([k, kind, refusal]);
          expect([k, kind, JSON.stringify(local), nativeSent.length, tabSent.length]).toEqual([k, kind, before.local, before.natives, before.tabs]);
        }
      }
    }
  }, 15_000);

  test("reconcileDynamicHostScripts is registered on onStartup, onInstalled, permissions.onRemoved, and permissions.onAdded", async () => {
    expect(startupListeners.length).toBeGreaterThan(0);
    expect(installedListeners.length).toBeGreaterThan(0);
    expect(permRemovedListeners.length).toBeGreaterThan(0);
    expect(permAddedListeners.length).toBeGreaterThan(0);

    // Simulate a granted custom origin, then trigger permissions.onAdded -> script is registered.
    grantedOrigins = ["https://careers.acme-custom.example/*"];
    registeredScripts = [];
    unregisteredScriptIds.length = 0;
    for (const cb of permAddedListeners) cb();
    await new Promise(res => setTimeout(res, 30));
    expect(registeredScripts.some(s => s.id.startsWith("vani-host-") && s.matches?.includes("https://careers.acme-custom.example/*"))).toBe(true);

    // Revoke the permission and trigger permissions.onRemoved -> stale vani-host-* script is unregistered.
    grantedOrigins = [];
    for (const cb of permRemovedListeners) cb();
    await new Promise(res => setTimeout(res, 30));
    expect(registeredScripts).toEqual([]);
    expect(unregisteredScriptIds.some(id => id.startsWith("vani-host-"))).toBe(true);

    // Verify onStartup and onInstalled also reconcile stale scripts.
    registeredScripts = [{ id: "vani-host-stale-1", matches: ["https://old.acme-custom.example/*"], js: ["content-boot.js"] }];
    for (const cb of startupListeners) cb();
    await new Promise(res => setTimeout(res, 30));
    expect(registeredScripts).toEqual([]);

    registeredScripts = [{ id: "vani-host-stale-2", matches: ["https://old2.acme-custom.example/*"], js: ["content-boot.js"] }];
    for (const cb of installedListeners) cb();
    await new Promise(res => setTimeout(res, 30));
    expect(registeredScripts).toEqual([]);
  });

  test("a page message that carries a URL or a tab id is refused for every type and both frame kinds, and no native call or frame ask follows", async () => {
    const natives0 = nativeSent.length;
    const tabs0 = tabSent.length;
    for (const k of keys()) {
      for (const kind of ["topFrame", "subframe"] as const) {
        for (const poison of [{ url: EVIL }, { tabId: 99 }, { url: EVIL, tabId: 99 }]) {
          const before = { local: JSON.stringify(local), natives: nativeSent.length, tabs: tabSent.length };
          const r = (await ask({ type: typeOf(k), ...body[k], ...poison }, senders[kind])).replies[0] as { code?: string; error?: string };
          expect([k, kind, poison, r.code]).toEqual([k, kind, poison, "bad_request"]);
          expect([k, kind, JSON.stringify(local), nativeSent.length, tabSent.length]).toEqual([k, kind, before.local, before.natives, before.tabs]);
        }
      }
    }
    expect(JSON.stringify(nativeSent.slice(natives0))).not.toContain("evil.example");
    expect(JSON.stringify(tabSent.slice(tabs0))).not.toContain("evil.example");
  });

  test("a page's clean messages reach the host under the browser's sender URL, never one a message names", async () => {
    nativeReply = () => ({ row: null });
    const natives0 = nativeSent.length;
    try {
      const sent = () => nativeSent.at(-1) as Record<string, unknown>;
      await ask({ type: "jobRow" }, senders.topFrame);
      expect(sent()).toMatchObject({ op: "jobFind", url: A });
      await ask({ type: "jobKey" }, senders.subframe);
      expect(sent()).toMatchObject({ op: "jobFind", url: A });
      await ask({ type: "coverGet" }, senders.topFrame);
      expect(JSON.stringify(sent())).toContain("a.example/jobs/1");
      expect(JSON.stringify(nativeSent.slice(natives0))).not.toContain("evil.example");
      // The sender's URL has the bound the message's had (2048): a longer one is refused, not sent.
      const long = { tab: { id: 5, url: A }, frameId: 0, url: A + "?q=" + "x".repeat(2100) };
      const before = nativeSent.length;
      for (const type of ["jobRow", "jobKey"]) expect((await ask({ type }, long)).replies[0]).toMatchObject({ code: "bad_request" });
      expect(nativeSent.length).toBe(before);
    } finally {
      nativeReply = undefined;
    }
  });

  test("[102] appliedSignal from a page asks the host about the sender's URL; appliedMark from a page acts on its own tab and refuses a named one", async () => {
    nativeReply = () => ({ row: null });
    try {
      const natives = nativeSent.length;
      const natives0 = natives;
      expect((await ask({ type: "appliedSignal", url: EVIL }, senders.topFrame)).replies[0]).toMatchObject({ code: "bad_request" });
      expect(nativeSent.length).toBe(natives);
      await ask({ type: "appliedSignal" }, senders.topFrame);
      expect(nativeSent.at(-1)).toMatchObject({ op: "jobFind", url: A });
      expect(JSON.stringify(nativeSent.slice(natives0))).not.toContain("evil.example");
      for (const k of ["appliedMark", "appliedDismiss", "appliedPending"]) {
        expect((await ask({ type: k, tabId: 9 }, senders.topFrame)).replies[0]).toMatchObject({ code: "bad_request" });
      }
    } finally {
      nativeReply = undefined;
    }
  });

  test("[101] ingestJobs from a page must name a page on the sender's origin; subframe and unarmed saveSearch are refused; popup-armed grant succeeds once", async () => {
    nativeReply = () => ({ ok: true });
    try {
      // Subframe is refused on ingestJobs and bootCrawler before reaching native host.
      const subNatives = nativeSent.length;
      expect((await ask({ type: "ingestJobs", page: { url: A, title: "Jobs" }, saveSearch: false, jobs: [job] }, senders.subframe)).replies[0]).toMatchObject({ code: "bad_request" });
      expect((await ask({ type: "bootCrawler" }, senders.subframe)).replies[0]).toMatchObject({ code: "bad_request" });
      expect(nativeSent.length).toBe(subNatives);

      for (const saveSearch of [true, false]) {
        const natives = nativeSent.length;
        const r = (await ask({ type: "ingestJobs", page: { url: B, title: "Jobs" }, saveSearch, jobs: [jobB] }, senders.topFrame)).replies[0];
        expect([saveSearch, r]).toEqual([saveSearch, { error: "ingestJobs page.url is not on the sender's origin", code: "bad_request" }]);
        expect(nativeSent.length).toBe(natives);
      }
      // Malformed, opaque and look-alike origins are refused too; the sender's own origin is accepted.
      for (const url of ["not a url", "about:blank", "https://a.example.evil.example/", "http://a.example/jobs/1", "https://a.example:8443/x"]) {
        const natives = nativeSent.length;
        const r = (await ask({ type: "ingestJobs", page: { url, title: "Jobs" }, saveSearch: false, jobs: [job] }, senders.topFrame)).replies[0] as { error?: string };
        expect([url, nativeSent.length, typeof r.error]).toEqual([url, natives, "string"]);
      }
      const noOrigin = { tab: { id: 5 }, frameId: 0, origin: "null", url: A };
      expect((await ask({ type: "ingestJobs", page: { url: A, title: "Jobs" }, saveSearch: true, jobs: [job] }, noOrigin)).replies[0]).toMatchObject({ code: "bad_request" });

      // Unarmed topFrame saveSearch: true is refused with bad_request and reaches no host.
      const beforeUnarmed = nativeSent.length;
      expect((await ask({ type: "ingestJobs", page: { url: "https://a.example/search?q=eng", title: "Jobs" }, saveSearch: true, jobs: [job] }, senders.topFrame)).replies[0]).toMatchObject({ code: "bad_request" });
      expect(nativeSent.length).toBe(beforeUnarmed);

      // Popup arms a single-use grant for (tabId=5, origin=https://a.example); topFrame succeeds once, then fails on replay.
      tabsById = [{ id: 5, url: A }];
      expect((await ask({ type: "armSaveSearch", tabId: 5, origin: "https://a.example" }, senders.popup)).replies[0]).toEqual({ ok: true });
      const natives = nativeSent.length;
      await ask({ type: "ingestJobs", page: { url: "https://a.example/search?q=eng", title: "Jobs" }, saveSearch: true, jobs: [job] }, senders.topFrame);
      expect(nativeSent.slice(natives).map(m => (m as { op?: string; save_search?: boolean }))).toMatchObject([{ op: "jobsIngest", save_search: true }]);
      expect((await ask({ type: "ingestJobs", page: { url: "https://a.example/search?q=eng", title: "Jobs" }, saveSearch: true, jobs: [job] }, senders.topFrame)).replies[0]).toMatchObject({ code: "bad_request" });

      // The popup is in no page: it names the page it means and can set saveSearch: true directly.
      await ask({ type: "ingestJobs", page: { url: B, title: "Jobs" }, saveSearch: true, jobs: [jobB] }, senders.popup);
      expect(nativeSent.at(-1)).toMatchObject({ op: "jobsIngest" });
    } finally {
      nativeReply = undefined;
      tabsById = [];
    }
  });

  test("[103] contacts: a page may only get and choose; every other operation is bad_request and reaches no host", async () => {
    nativeReply = () => ({ ok: true });
    try {
      for (const op of ["put", "list", "import"]) {
        for (const kind of ["topFrame", "subframe"] as const) {
          const natives = nativeSent.length;
          const r = (await ask({ type: "contacts", ...body[`contacts.${op}` as PolicyKey] }, senders[kind])).replies[0];
          expect([op, kind, r]).toEqual([op, kind, { error: `contacts.${op} is not accepted from a page`, code: "bad_request" }]);
          expect(nativeSent.length).toBe(natives);
        }
      }
      for (const op of ["get", "choose"]) {
        const natives = nativeSent.length;
        await ask({ type: "contacts", ...body[`contacts.${op}` as PolicyKey] }, senders.topFrame);
        expect(nativeSent.slice(natives)).toMatchObject([{ op: "contacts", request: { op } }]);
      }
      // What the popup does today still works: put, get, list, import.
      for (const op of ["put", "get", "list", "import"]) {
        const natives = nativeSent.length;
        await ask({ type: "contacts", ...body[`contacts.${op}` as PolicyKey] }, senders.popup);
        expect(nativeSent.slice(natives)).toMatchObject([{ op: "contacts", request: { op } }]);
      }
    } finally {
      nativeReply = undefined;
    }
  });

  test("an extension page in a tab acts for the tab it names (or the active one), never the tab it sits in", async () => {
    activeTabs = [{ id: 9 }];
    tabReply = () => ({ outcomes: [] });
    try {
      tabSent.length = 0;
      await ask({ type: "fillRun" }, senders.extensionTab);
      expect(tabSent.length).toBeGreaterThan(0);
      expect(tabSent.every(s => s.tabId === 9)).toBe(true);
      // Named by the extension page, validated: tab 8, not its own tab 7.
      tabSent.length = 0;
      tabsById = [{ id: 8, url: A }];
      await ask({ type: "fillRun", tabId: 8 }, senders.extensionTab);
      expect(tabSent.length).toBeGreaterThan(0);
      expect(tabSent.every(s => s.tabId === 8)).toBe(true);
      // appliedPending without a tabId is no tab (the popup's way), not the sitting tab.
      expect((await ask({ type: "appliedPending" }, senders.extensionTab)).replies).toEqual([{ offer: null }]);
    } finally {
      activeTabs = [];
      tabReply = () => undefined;
      tabsById = [];
    }
  });
});

describe("exportDiagnosticBundle", () => {
  test("refuses offline/browser-only mode before touching any frame DOM", async () => {
    tabsById = [{ id: 42, url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply" }];
    tabSent.length = 0;
    nativeReply = undefined;
    try {
      const r = await ask({ type: "exportDiagnosticBundle", tabId: 42 });
      expect(r.replies[0]).toMatchObject({ code: "offline" });
      expect(tabSent).toEqual([]);
    } finally {
      tabsById = [];
    }
  });

  test("reloads disabledHosts fresh from Mac app and refuses disabled host without asking frame DOM", async () => {
    const host = "disabled.wd5.myworkdayjobs.com";
    tabsById = [{ id: 43, url: `https://${host}/en-US/Careers/apply` }];
    tabSent.length = 0;
    let getCount = 0;
    nativeReply = msg => {
      const op = (msg as { op?: string }).op;
      if (op === "ping") return { ok: true, protocol: 1, rev: Math.max(1, getCount) };
      if (op === "get") {
        getCount++;
        return {
          rev: getCount,
          bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: getCount === 1 ? [] : [host] } },
        };
      }
      return { ok: true };
    };
    try {
      local = {};
      await ask({ type: "resetHome" });
      // Warm cache with empty disabledHosts.
      await ask({ type: "getBank", fresh: true });
      const before = getCount;
      // Export must do a fresh read (getCount -> before + 1) and refuse before calling captureDiagnostic.
      const r = await ask({ type: "exportDiagnosticBundle", tabId: 43 });
      expect(getCount).toBe(before + 1);
      expect(r.replies[0]).toMatchObject({ code: "disabled" });
      expect(tabSent).toEqual([]);
    } finally {
      nativeReply = undefined;
      tabsById = [];
    }
  });

  test("chunks capture payload to native host and returns local bundle path on success", async () => {
    tabsById = [{ id: 44, url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply" }];
    tabSent.length = 0;
    nativeSent.length = 0;
    const chunksSeen: string[] = [];
    nativeReply = msg => {
      const op = (msg as { op?: string }).op;
      if (op === "ping") return { ok: true, protocol: 1, rev: 1 };
      if (op === "get") {
        return { rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } };
      }
      if (op === "diagnosticBundleChunk") {
        chunksSeen.push(String((msg as { chunk?: string }).chunk ?? ""));
        return { ok: true };
      }
      if (op === "diagnosticBundleFinish") {
        return { ok: true, dir: "/tmp/support-bundle-20261219T000000Z", files: ["support-bundle.json", "fixture.html"] };
      }
      return { ok: true };
    };
    tabReply = () => ({
      version: 1,
      portal: "workday",
      host: "acme.wd5.myworkdayjobs.com",
      captured_at: "2026-12-19T00:00:00Z",
      html: "<!DOCTYPE html><html><body><label>First Name</label><input id=\"fn\"></body></html>",
      inventory: [{ kind: "text", widget: "native", cls: "standard", label: "First Name", name: "", automationId: "", autocomplete: "", required: false, options: 0 }],
    });
    try {
      local = {};
      await ask({ type: "resetHome" });
      await ask({ type: "frameReady" }, { tab: { id: 44, url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply" }, frameId: 0, url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply" });
      const r = await ask({ type: "exportDiagnosticBundle", tabId: 44 });
      expect(r.replies[0]).toMatchObject({ ok: true, dir: "/tmp/support-bundle-20261219T000000Z" });
      expect(chunksSeen.length).toBe(1);
      const parsed = JSON.parse(chunksSeen.join(""));
      expect(parsed.version).toBe(1);
      expect(parsed.portal).toBe("workday");
      expect(nativeSent.some(m => (m as { op?: string }).op === "diagnosticBundleFinish")).toBe(true);
    } finally {
      nativeReply = undefined;
      tabReply = () => undefined;
      tabsById = [];
    }
  });
});
