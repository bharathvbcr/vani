// The real content script's Fill, wired to the real background over a Mac app that holds the answers and has
// stopped answering: the read fails, so Fill stops with no_bank and says it could not read the saved answers,
// rather than running over an empty bank and reporting every field as unmatched.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { isFillReply } from "../src/messages";

const LABEL = "Preferred name";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

class Ev {
  constructor(public type: string, public init?: unknown) {}
}

class InputEl {
  nodeType = 1;
  localName = "input";
  isConnected = true;
  attrs: Record<string, string> = { type: "text", "aria-label": LABEL };
  style: Record<string, string> = {};
  handlers = new Map<string, Array<(e: { type: string }) => void>>();
  private v = "";
  ownerDocument!: Doc;
  constructor(doc: Doc) { this.ownerDocument = doc; }
  get type(): string { return "text"; }
  get maxLength(): number { return -1; }
  get value(): string { return this.v; }
  set value(x: string) { this.v = x; }
  get tabIndex(): number { return 0; }
  get parentElement(): InputEl | null { return null; }
  get textContent(): string { return ""; }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  getRootNode(): Doc { return this.ownerDocument; }
  getClientRects(): unknown[] { return [{}]; }
  matches(sel: string): boolean { return sel.includes("input"); }
  closest(): null { return null; }
  focus(): void { this.ownerDocument.activeElement = this; }
  blur(): void { if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = null; }
  dispatchEvent(e: { type: string }): boolean {
    for (const h of this.handlers.get(e.type) ?? []) h(e);
    return true;
  }
  addEventListener(type: string, fn: (e: { type: string }) => void): void {
    const list = this.handlers.get(type) ?? [];
    list.push(fn);
    this.handlers.set(type, list);
  }
}

class Doc {
  nodeType = 9;
  hidden = false;
  visibilityState = "visible";
  title = "";
  activeElement: InputEl | null = null;
  documentElement = { appendChild() {} };
  body: InputEl | null = null;
  defaultView!: View;
  input: InputEl;
  constructor() { this.input = new InputEl(this); }
  addEventListener(): void {}
  removeEventListener(): void {}
  createElement(): InputEl { return new InputEl(this); }
  querySelector(): null { return null; }
  querySelectorAll(sel: string): unknown[] {
    if (sel === "*" || sel.includes("contenteditable")) return [this.input];
    return [];
  }
}

class View {
  Event = Ev;
  InputEvent = Ev;
  KeyboardEvent = Ev;
  MouseEvent = Ev;
  PointerEvent = Ev;
  HTMLInputElement = InputEl;
  HTMLTextAreaElement = InputEl;
  location = { href: "https://jobs.example/role", hostname: "jobs.example", origin: "https://jobs.example" };
  requestAnimationFrame(fn: () => void): number { fn(); return 1; }
  addEventListener(): void {}
  removeEventListener(): void {}
  getComputedStyle(): { visibility: string } { return { visibility: "visible" }; }
  MutationObserver = class {
    observe(): void {}
    disconnect(): void {}
  };
}

const g = globalThis as Record<string, unknown>;
const savedGlobals = { window: g.window, document: g.document, location: g.location, MutationObserver: g.MutationObserver, chrome: g.chrome, browser: g.browser };

const doc = new Doc();
const view = new View();
doc.defaultView = view;

const listeners: Listener[] = [];
let local: Record<string, unknown> = {};
let hostGone = false;
const reports: Array<{ exit?: string; trigger?: string; filled?: number }> = [];
const PAGE = { tab: { id: 7, url: "https://jobs.example/role" }, frameId: 0, url: "https://jobs.example/role" };

function host(m: Record<string, unknown>): unknown {
  switch (m.op) {
    case "ping": return { ok: true, protocol: 1, rev: 1 };
    case "get": return { rev: 1, bank: { version: 1, answers: { [LABEL]: { key: LABEL, labels: [LABEL], kind: "text", value: ["Sam"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false } }, settings: { captureSelfId: false, disabledHosts: [] } } };
    default: return { ok: true };
  }
}

/** One message to the background as the page's frame would send it. */
function toBackground(msg: unknown): Promise<unknown> {
  return new Promise(resolve => {
    const bg = listeners[0]!;
    if (bg(msg, PAGE, r => resolve(r)) !== true) return;
  });
}

function ask(msg: unknown): Promise<unknown[]> {
  const replies: unknown[] = [];
  let done = (): void => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listeners[1]!(msg, {}, r => { replies.push(r); done(); });
  return answered.then(() => replies);
}

beforeAll(async () => {
  g.window = view;
  g.document = doc;
  g.location = view.location;
  g.MutationObserver = view.MutationObserver;
  g.browser = undefined;
  (view as unknown as { parent: unknown; top: unknown }).parent = view;
  (view as unknown as { top: unknown }).top = view;
  const on = { addListener() {} };
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listeners.push(cb); } },
      sendMessage(msg: { type?: string }) {
        if (msg.type === "getBank") return toBackground(msg);
        if (msg.type === "fillReport") { reports.push((msg as unknown as { report: { exit?: string } }).report); return Promise.resolve({ ok: true }); }
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        return Promise.resolve({ ok: true });
      },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
        if (hostGone) {
          runtime.lastError = { message: "host not found" };
          cb(undefined);
          runtime.lastError = undefined;
          return;
        }
        queueMicrotask(() => cb(JSON.parse(JSON.stringify(host(m)))));
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/" + p,
      getManifest: () => ({ version: "9.8.7" }),
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: undefined,
    },
    tabs: { onUpdated: on, onRemoved: on, query: async () => [], get: async () => { throw new Error("No tab"); }, sendMessage: async () => undefined },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?content-bank-unreachable");
  // The store module is shared with other test files in this process: a failed call ends any trusted window they left.
  hostGone = true;
  await toBackground({ type: "getBank", fresh: true });
  hostGone = false;
  local = {};
  await import("../src/content.ts?content-bank-unreachable");
  await new Promise(r => setTimeout(r, 50));
  expect(listeners).toHaveLength(2);
});

afterAll(async () => {
  hostGone = true;
  local = {};
  await toBackground({ type: "getBank", fresh: true });
  g.window = savedGlobals.window;
  g.document = savedGlobals.document;
  g.location = savedGlobals.location;
  g.MutationObserver = savedGlobals.MutationObserver;
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
});

describe("Fill when the Mac app holding the answers does not answer", () => {
  test("it fills while the Mac app answers, then stops with no_bank once it does not", async () => {
    doc.input.value = "";
    const ok = await ask({ type: "fill", overwrite: true });
    expect(ok[0]).toMatchObject({ exit: "done", outcomes: [{ label: LABEL, filled: true }] });
    expect(doc.input.value).toBe("Sam");

    hostGone = true;
    // Stands in for the 30 s after which the last ping is no longer trusted: the next read pings first.
    await toBackground({ type: "getBank", fresh: true });
    doc.input.value = "";
    reports.length = 0;
    const stopped = await ask({ type: "fill", overwrite: true });
    expect(stopped).toEqual([{ outcomes: [], exit: "no_bank", fields: 0 }]);
    expect(isFillReply(stopped[0])).toBe(true);
    expect(doc.input.value).toBe("");
    for (let i = 0; i < 40 && reports.length === 0; i++) await new Promise(r => setTimeout(r, 5));
    expect(reports.map(r => r.exit)).toEqual(["no_bank"]);
    expect(local.vaniBank).toBeUndefined();
  });
});
