// The popup's sign-in card, driven through popup.ts over a bare document: what it shows when the list of saved
// credentials could not be read, when a migration half-failed, and when only a legacy store is left to reset.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";

type El = ReturnType<typeof newEl>;
const els = new Map<string, El>();

function newEl(sel: string) {
  const el = {
    disabled: false, hidden: false, textContent: "", value: "", checked: false, className: "", title: "", innerHTML: "",
    open: false, placeholder: "",
    style: { setProperty() {} }, dataset: {}, attrs: {} as Record<string, string>,
    onclick: null as null | (() => unknown),
    items: [] as unknown[],
    classList: { add() {}, remove() {}, toggle() { return false; }, contains() { return false; } },
    querySelector(s: string) { return makeEl(sel + " " + s); },
    querySelectorAll() { return []; },
    setAttribute(n: string, v: string) { el.attrs[n] = v; },
    removeAttribute(n: string) { delete el.attrs[n]; },
    getAttribute(n: string) { return el.attrs[n] ?? null; },
    append(...n: unknown[]) { el.items.push(...n); },
    appendChild() {}, remove() {}, click() {}, focus() {}, showModal() {}, close() {},
    getRootNode: () => ({ activeElement: null }),
    replaceChildren() { el.items = []; },
    addEventListener() {}, removeEventListener() {},
    children: [], childElementCount: 0,
  };
  return el;
}
function makeEl(sel: string): El {
  let el = els.get(sel);
  if (!el) els.set(sel, el = newEl(sel));
  return el;
}

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser, document: g.document, window: g.window, addEventListener: g.addEventListener };
const addedCtors: string[] = [];
let replies: Record<string, () => unknown> = {};
let sent: string[] = [];
let generation = 0;

beforeAll(() => {
  for (const n of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    if (!(n in g)) { g[n] = class {}; addedCtors.push(n); }
  }
  g.browser = undefined;
  g.window = g;
  g.addEventListener = () => undefined;
  g.document = {
    querySelector: (sel: string) => makeEl(sel),
    querySelectorAll: () => [],
    getElementById: (id: string) => makeEl("#" + id),
    createElement: (tag: string) => newEl(tag),
    createTextNode: (t: string) => ({ textContent: t }),
    addEventListener: () => undefined,
    documentElement: makeEl("html"),
  };
  const none = { addListener() {} };
  g.chrome = {
    runtime: {
      sendMessage: async (msg: { type: string }) => {
        sent.push(msg.type);
        return replies[msg.type]?.() ?? {};
      },
      onMessage: none,
      lastError: undefined,
      getURL: (p: string) => "chrome-extension://x/" + p,
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, onChanged: none },
    tabs: { query: async () => [], onUpdated: none, onRemoved: none, onActivated: none },
    commands: { getAll: async () => [] },
  };
});

afterAll(() => {
  for (const n of addedCtors.splice(0)) delete g[n];
  Object.assign(g, saved);
});

const settle = () => new Promise(r => setTimeout(r, 40));

/** Open a fresh popup over the given background replies. */
async function openPopup(next: Record<string, () => unknown>): Promise<void> {
  els.clear();
  sent = [];
  replies = next;
  await import(`../src/popup.ts?signin${++generation}`);
  await settle();
}

const status = (over: Record<string, unknown>) => () => ({
  ok: true,
  credentials: { mode: "mac-app", locked: false, initialized: false, migrationPending: false, ...over },
});
const badge = () => makeEl("#signin-status-badge").textContent;

describe("a list of saved sign-ins that could not be read", () => {
  const failures: Array<[string, () => unknown]> = [
    ["an error reply", () => ({ error: "Vani Apply Mac app is unreachable", code: "unreachable" })],
    ["a reply with no list", () => ({ ok: true })],
    ["no reply at all", () => { throw new Error("port closed"); }],
  ];
  for (const [name, list] of failures) {
    test(`${name} reads as unavailable, never as zero saved`, async () => {
      await openPopup({ credStatus: status({}), credListOrigins: list });
      expect(badge()).toBe("Keychain unavailable");
      expect(makeEl("#signin-manager").hidden).toBe(true);
      expect(makeEl("#signin-list").items).toEqual([]);
      expect(makeEl("#signin-error").hidden).toBe(false);
    });
  }

  test("an unlocked browser store whose list fails does not read as Unlocked (0)", async () => {
    await openPopup({
      credStatus: status({ mode: "browser", initialized: true }),
      credListOrigins: () => ({ error: "Could not decrypt", code: "vault_decrypt_failed" }),
    });
    expect(badge()).toBe("Unavailable");
    expect(makeEl("#signin-manager").hidden).toBe(true);
  });

  test("a status that cannot be read is not shown as Off", async () => {
    await openPopup({ credStatus: () => ({ error: "storage unavailable" }) });
    expect(badge()).toBe("Unavailable");
  });

  test("a readable empty list still says zero", async () => {
    await openPopup({ credStatus: status({}), credListOrigins: () => ({ ok: true, origins: [], items: [] }) });
    expect(badge()).toBe("Keychain (0)");
    expect(makeEl("#signin-manager").hidden).toBe(false);
  });
});

describe("a half-failed migration", () => {
  test("shows what the store said, not only that something failed", async () => {
    const said = "Moved 1 saved sign-in(s) to macOS Keychain, but the older sign-in store was not moved (wrong passphrase).";
    await openPopup({
      credStatus: status({ migrationPending: true, legacyMigrationPending: true }),
      credListOrigins: () => ({ ok: true, origins: [], items: [] }),
      credMigrate: () => ({ error: said, code: "vault_decrypt_failed" }),
    });
    makeEl("#signin-passphrase").value = Array(3).fill("melon").join("-");
    makeEl("#signin-migrate").onclick!();
    await settle();
    expect(makeEl("#signin-error-text").textContent).toBe(said);
  });
});

describe("Reset reaches a legacy store", () => {
  for (const mode of ["browser", "mac-app"]) {
    test(`${mode}: offered when only the legacy store is left, and sent only once confirmed`, async () => {
      await openPopup({
        credStatus: status({ mode, locked: mode === "browser", legacyMigrationPending: true, migrationPending: mode === "mac-app" }),
        credListOrigins: () => ({ ok: true, origins: [], items: [] }),
        credReset: () => ({ ok: true }),
      });
      const reset = makeEl("#signin-reset");
      expect(reset.hidden).toBe(false);
      void reset.onclick!();
      await settle();
      expect(sent).not.toContain("credReset");
      expect(makeEl("#modal-confirm-body").textContent).toContain("older sign-in store");
      makeEl("#modal-confirm-ok").onclick!();
      await settle();
      expect(sent).toContain("credReset");
    });
  }

  test("is not offered when the browser holds nothing", async () => {
    await openPopup({ credStatus: status({}), credListOrigins: () => ({ ok: true, origins: [], items: [] }) });
    expect(makeEl("#signin-reset").hidden).toBe(true);
  });
});
