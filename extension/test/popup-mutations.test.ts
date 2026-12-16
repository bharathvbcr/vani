// Integration tests for popup mutation failure handling, inline error banners, busy locking, and retry paths.
import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = ["chrome", "document", "window", "browser", "navigator", "confirm", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://jobs.example/4012/a";

function makeAnswer(key: string, val = "San Francisco", review = false): Answer {
  return { key, labels: [key], kind: "text", value: [val], sensitivity: "standard", signatures: [], uses: 1, fills: 1, updatedAt: "2026-05-01T00:00:00Z", review };
}

function makeBank(answers: Answer[]): Bank {
  const b = emptyBank();
  for (const a of answers) b.answers[a.key] = a;
  return b;
}

const settle = async (n = 25): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
let boots = 0;

interface Env {
  el: (sel: string) => Any;
  sent: Array<Record<string, unknown>>;
  setHandler: (type: string, fn: (m: Record<string, unknown>) => Promise<unknown>) => void;
  setBank: (b: Bank) => void;
}

async function boot(initialBank: Bank): Promise<Env> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const origCreate = fakePage.doc.createElement.bind(fakePage.doc);
  const docCreate = (tag: string): Any => {
    const node = origCreate(tag);
    node.focus = function (this: Any) { (g.document as Any).activeElement = this; };
    node.getRootNode = () => g.document;
    const origInsertBefore = node.insertBefore.bind(node);
    node.insertBefore = (k: Any, ref: Any) => {
      const doc = g.document as Any;
      const active = doc?.activeElement;
      const movedConnected = k && typeof k === "object" && k.parentNode === node;
      const res = origInsertBefore(k, ref);
      // Simulate real browser behavior: moving an existing node containing activeElement blurs to document.body.
      if (movedConnected && active && typeof k.contains === "function" && k.contains(active)) {
        doc.activeElement = doc.body;
      }
      return res;
    };
    return node;
  };
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = docCreate("div");
      if (sel.startsWith("#")) e.id = sel.slice(1);
      e.value = "";
      e.checked = false;
      e.hidden = sel.endsWith("-error") || sel.startsWith("#modal-") || sel === "#empty-answers";
      e.open = false;
      e.showModal = function (this: Any) { this.open = true; this.hidden = false; };
      e.close = function (this: Any) { this.open = false; this.hidden = true; };
      byId.set(sel, e);
    }
    return e;
  };
  g.document = { ...fakePage.doc, createElement: docCreate, querySelector: el, querySelectorAll: () => [], getElementById: el, body: el("body"), documentElement: el("html"), addEventListener() {} };
  g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  g.confirm = () => true;
  let bank = initialBank;
  const sent: Array<Record<string, unknown>> = [];
  const handlers = new Map<string, (m: Record<string, unknown>) => Promise<unknown>>();
  const scanReply = {
    fields: 0, matched: 0, host: "jobs.example", disabled: false,
    coverage: { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };
  g.chrome = {
    runtime: {
      sendMessage(m: Record<string, unknown>) {
        sent.push(m);
        const type = String(m.type);
        const custom = handlers.get(type);
        if (custom) return custom(m);
        if (type === "getBank") return Promise.resolve({ bank, mode: "mac-app" });
        if (type === "frames") return Promise.resolve({ frames: [0] });
        if (type === "contacts") return Promise.resolve({ keys: [] });
        if (type === "appliedPending") return Promise.resolve({ offer: null });
        if (type === "contactsCopied") return Promise.resolve({ copied: true });
        if (type === "capture") return Promise.resolve({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: async () => [{ id: 5, url: PAGE }],
      sendMessage: async (_id: number, m: { type: string }) => m.type === "scan" ? scanReply : { ok: true },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = class {};
  g.navigator = { clipboard: { writeText: async () => undefined } };
  await import(`../src/popup.ts?mut-${++boots}`);
  await settle();
  return {
    el,
    sent,
    setHandler: (type, fn) => { handlers.set(type, fn); },
    setBank: b => { bank = b; },
  };
}

function rowButtons(e: Env, rowIndex = 0): { copy: Any; edit: Any; del: Any } {
  const tr = e.el("#answers").kids[rowIndex];
  const actionsWrap = tr.kids[3].kids[0];
  return { copy: actionsWrap.kids[0], edit: actionsWrap.kids[1], del: actionsWrap.kids[2] };
}

afterEach(() => { for (const k of KEYS) g[k] = saved[k]; });

describe("popup.html inline error banner markup", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");

  test("declares role='alert' hidden inline error banners for answers, settings, edit modal, and add modal", () => {
    for (const id of ["answers-error", "settings-error", "modal-edit-error", "modal-add-error"]) {
      expect(html).toContain(`id="${id}" class="inline-error" role="alert" hidden`);
    }
    expect(html).toMatch(/<dialog\b[^>]*\bid="modal-edit"[^>]*\baria-modal="true"/);
    expect(html).toMatch(/<dialog\b[^>]*\bid="modal-add"[^>]*\baria-modal="true"/);
    const privacyStart = html.indexOf("Site & Privacy Settings");
    const aiReviewStart = html.indexOf("AI review");
    const settingsErrPos = html.indexOf('id="settings-error"');
    expect(settingsErrPos).toBeGreaterThan(privacyStart);
    expect(settingsErrPos).toBeLessThan(aiReviewStart);
  });

  test("caps .modal-card height to the viewport with vertical scroll and bounds .modal-field textarea height", () => {
    const modalCardMatch = html.match(/\.modal-card\s*\{[^}]*\}/);
    expect(modalCardMatch).not.toBeNull();
    const modalCardCss = modalCardMatch![0];
    expect(modalCardCss).toMatch(/max-height:\s*calc\(100vh\s*-\s*\d+px\)/);
    expect(modalCardCss).toMatch(/overflow-y:\s*auto/);

    const textareaMatch = html.match(/\.modal-field\s+textarea\s*\{[^}]*\}/);
    expect(textareaMatch).not.toBeNull();
    const textareaCss = textareaMatch![0];
    expect(textareaCss).toMatch(/resize:\s*vertical/);
    expect(textareaCss).toMatch(/max-height:\s*\d+px/);
  });
});

describe("vault control error ordering", () => {
  // PR #707 review: a failed unlock awaits a vault status refresh before it
  // shows its error; a retry that succeeds meanwhile must not get the stale
  // error painted beside its unlocked state.
  test("an earlier failed unlock does not show its error after a later unlock succeeds", async () => {
    const e = await boot(makeBank([]));
    let releaseStatus: ((v: unknown) => void) | null = null;
    let statusCalls = 0;
    e.setHandler("vaultStatus", () => {
      statusCalls++;
      if (statusCalls === 1) return new Promise(r => { releaseStatus = r; });
      return Promise.resolve({});
    });
    e.setHandler("vaultUnlock", async () => ({ error: "Wrong passphrase." }));

    e.el("#vault-passphrase").value = "not-it";
    e.el("#vault-unlock").onclick();
    await settle(5);
    expect(releaseStatus).not.toBeNull(); // attempt A waits on its status refresh

    e.setHandler("vaultUnlock", async () => ({ ok: true }));
    e.el("#vault-passphrase").value = "the-right-one";
    e.el("#vault-unlock").onclick();
    await settle();
    expect(e.el("#toast").textContent).toBe("Unlocked until the browser quits.");
    expect(e.el("#vault-error").hidden).toBe(true);

    releaseStatus!({});
    await settle();
    expect(e.el("#vault-error").hidden).toBe(true);
    expect(e.el("#vault-passphrase").getAttribute("aria-invalid")).not.toBe("true");
  });

  test("a failed unlock with no later attempt still shows its error", async () => {
    const e = await boot(makeBank([]));
    e.setHandler("vaultStatus", async () => ({}));
    e.setHandler("vaultUnlock", async () => ({ error: "Wrong passphrase." }));
    e.el("#vault-passphrase").value = "not-it";
    e.el("#vault-unlock").onclick();
    await settle();
    expect(e.el("#vault-error").hidden).toBe(false);
  });
});

describe("edit modal mutation error handling", () => {
  test("keeps modal open with typed text and review flag intact when editAnswer returns { error: 'storage full' }, then succeeds on retry", async () => {
    const e = await boot(makeBank([makeAnswer("city", "San Francisco", false)]));
    const { edit } = rowButtons(e, 0);
    edit.onclick();
    expect(e.el("#modal-edit").open).toBe(true);

    e.el("#edit-value").value = "Seattle";
    e.el("#edit-review").checked = true;

    let release: ((v: unknown) => void) | null = null;
    e.setHandler("editAnswer", () => new Promise(r => { release = r; }));

    const p1 = e.el("#modal-edit-save").onclick();
    await settle(5);
    // Button is locked while in flight and a second click does not send a duplicate write.
    expect(e.el("#modal-edit-save").disabled).toBe(true);
    void e.el("#modal-edit-save").onclick();
    expect(e.sent.filter(m => m.type === "editAnswer").length).toBe(1);

    release!({ error: "storage full" });
    await p1;
    await settle();

    expect(e.el("#modal-edit").open).toBe(true);
    expect(e.el("#edit-value").value).toBe("Seattle");
    expect(e.el("#edit-review").checked).toBe(true);
    expect(e.el("#modal-edit-save").disabled).toBe(false);
    expect(e.el("#modal-edit-error").hidden).toBe(false);
    expect(e.el("#modal-edit-error").textContent).toContain("Could not save");
    expect(e.el("#modal-edit-error").title).toBe("storage full");
    expect(e.el("#toast").textContent).not.toBe("Answer updated.");

    // Retry succeeds: banner clears, modal closes, toast appears, bank refreshes.
    e.setHandler("editAnswer", async () => ({ ok: true }));
    const readsBefore = e.sent.filter(m => m.type === "getBank").length;
    await e.el("#modal-edit-save").onclick();
    await settle();

    expect(e.el("#modal-edit").open).toBe(false);
    expect(e.el("#modal-edit-error").hidden).toBe(true);
    expect(e.el("#toast").textContent).toBe("Answer updated.");
    expect(e.sent.filter(m => m.type === "getBank").length).toBeGreaterThan(readsBefore);
  });

  test("rejects blank or whitespace-only edit values inline, focuses #edit-value, and skips editAnswer", async () => {
    const e = await boot(makeBank([makeAnswer("city", "San Francisco", false)]));
    rowButtons(e, 0).edit.onclick();
    expect(e.el("#modal-edit").open).toBe(true);

    e.el("#edit-value").value = "   ";
    e.el("#modal-edit-save").focus();
    await e.el("#modal-edit-save").onclick();
    await settle();

    expect(e.el("#modal-edit").open).toBe(true);
    expect(e.el("#modal-edit-error").hidden).toBe(true);
    expect(e.el("#edit-value-error").hidden).toBe(false);
    expect(e.el("#edit-value-error").textContent).toBe("Answer value is required.");
    expect(e.el("#edit-value").getAttribute("aria-invalid")).toBe("true");
    expect(e.el("#edit-value").getAttribute("aria-describedby")).toBe("edit-value-error");
    expect(e.el("#toast").textContent).toBe("");
    expect(e.sent.filter(m => m.type === "editAnswer").length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#edit-value"));
  });

  test("rejects comma-only multi-value edits inline, focuses #edit-value, and skips editAnswer", async () => {
    const multi: Answer = { ...makeAnswer("skills", "Go", false), kind: "checkbox", value: ["Go", "TypeScript"] };
    const e = await boot(makeBank([multi]));
    rowButtons(e, 0).edit.onclick();
    expect(e.el("#modal-edit").open).toBe(true);

    e.el("#edit-value").value = ", , ";
    e.el("#modal-edit-save").focus();
    await e.el("#modal-edit-save").onclick();
    await settle();

    expect(e.el("#modal-edit").open).toBe(true);
    expect(e.el("#modal-edit-error").hidden).toBe(true);
    expect(e.el("#edit-value-error").hidden).toBe(false);
    expect(e.el("#edit-value-error").textContent).toBe("Answer value is required.");
    expect(e.el("#edit-value").getAttribute("aria-invalid")).toBe("true");
    expect(e.el("#edit-value").getAttribute("aria-describedby")).toBe("edit-value-error");
    expect(e.el("#toast").textContent).toBe("");
    expect(e.sent.filter(m => m.type === "editAnswer").length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#edit-value"));
  });

  test("preserves the row Edit button node and keeps activeElement on it after refresh() without DOM churn", async () => {
    const alpha: Answer = { ...makeAnswer("alpha", "One", false), updatedAt: "2026-05-02T00:00:00Z" };
    const beta: Answer = { ...makeAnswer("beta", "Two", false), updatedAt: "2026-05-01T00:00:00Z" };
    const e = await boot(makeBank([alpha, beta]));

    const firstRowBefore = e.el("#answers").kids[0];
    const secondRowBefore = e.el("#answers").kids[1];
    const { edit: alphaEdit } = rowButtons(e, 0);
    const { edit: betaEdit, del: betaDel } = rowButtons(e, 1);

    alphaEdit.focus();
    alphaEdit.onclick();
    expect(e.el("#modal-edit").open).toBe(true);
    expect((g.document as Any).activeElement).toBe(e.el("#edit-value"));

    e.el("#edit-value").value = "One updated";
    e.el("#edit-review").checked = true;
    e.setHandler("editAnswer", async () => {
      e.setBank(makeBank([
        { ...alpha, labels: ["alpha", "Primary alpha"], value: ["One updated"], review: true, fills: 3, updatedAt: "2026-05-03T00:00:00Z" },
        beta,
      ]));
      return { ok: true };
    });

    await e.el("#modal-edit-save").onclick();
    await settle();

    expect(e.el("#modal-edit").open).toBe(false);
    expect(e.el("#answers").kids[0]).toBe(firstRowBefore);
    expect(e.el("#answers").kids[1]).toBe(secondRowBefore);
    expect(rowButtons(e, 0).edit).toBe(alphaEdit);
    expect(rowButtons(e, 1).edit).toBe(betaEdit);
    expect(rowButtons(e, 1).del).toBe(betaDel);
    expect(firstRowBefore.dataset.answerKey).toBe("alpha");
    expect(firstRowBefore.kids[0].kids.length).toBe(1); // +1 label badge added in place
    expect(firstRowBefore.kids[1].textContent).toBe("One updated");
    expect(firstRowBefore.kids[1].className).toBe("review");
    expect(firstRowBefore.kids[2].textContent).toBe("3");
    expect((g.document as Any).activeElement).toBe(alphaEdit);
  });

  test("preserves the row Edit button node and restores activeElement when activeSort reorders rows after save", async () => {
    const newer: Answer = { ...makeAnswer("newer", "First", false), updatedAt: "2026-05-02T00:00:00Z" };
    const older: Answer = { ...makeAnswer("older", "Second", true), updatedAt: "2026-05-01T00:00:00Z" };
    const e = await boot(makeBank([newer, older]));

    // Default activeSort is "recent": newer is index 0, older is index 1.
    const olderRowBefore = e.el("#answers").kids[1];
    const { edit: olderEdit } = rowButtons(e, 1);

    olderEdit.focus();
    olderEdit.onclick();
    expect(e.el("#modal-edit").open).toBe(true);

    e.el("#edit-value").value = "Second updated";
    e.el("#edit-review").checked = false;
    e.setHandler("editAnswer", async () => {
      // Editing bumps older.updatedAt so "recent" sort moves older ahead of newer.
      e.setBank(makeBank([
        newer,
        { ...older, value: ["Second updated"], review: false, updatedAt: "2026-05-05T00:00:00Z" },
      ]));
      return { ok: true };
    });

    await e.el("#modal-edit-save").onclick();
    await settle();

    expect(e.el("#answers").kids[0]).toBe(olderRowBefore);
    expect(rowButtons(e, 0).edit).toBe(olderEdit);
    expect(olderRowBefore.kids[1].textContent).toBe("Second updated");
    expect(olderRowBefore.kids[1].className).toBe("");
    expect((g.document as Any).activeElement).toBe(olderEdit);
  });
});

/** Del asks first (#modal-confirm); accept it and let the delete run. */
async function confirmDelete(e: Env, del: Any): Promise<void> {
  const pending = del.onclick();
  await settle(5);
  expect(e.el("#modal-confirm").open).toBe(true);
  e.el("#modal-confirm-ok").onclick();
  await pending;
  await settle();
}

describe("delete answer mutation error handling", () => {
  test("keeps row visible, skips toast, shows dismissible #answers-error with Retry, and succeeds on retry", async () => {
    const e = await boot(makeBank([makeAnswer("city", "San Francisco")]));
    expect(e.el("#answers").kids.length).toBe(1);

    e.setHandler("deleteAnswer", async () => ({ error: "disk full" }));
    const { del } = rowButtons(e, 0);
    await confirmDelete(e, del);

    expect(e.el("#answers").kids.length).toBe(1);
    expect(e.el("#toast").textContent).not.toBe("Answer deleted.");
    expect(e.el("#answers-error").hidden).toBe(false);
    expect(e.el("#answers-error-text").textContent).toContain('Could not delete "city"');
    expect(e.el("#answers-error").title).toBe("disk full");

    // Retry succeeds without re-prompting confirm.
    let confirmCalls = 0;
    g.confirm = () => { confirmCalls++; return true; };
    e.setHandler("deleteAnswer", async () => {
      e.setBank(makeBank([]));
      return { ok: true };
    });
    e.el("#answers-error-retry").onclick();
    await settle();

    expect(confirmCalls).toBe(0);
    expect(e.el("#answers-error").hidden).toBe(true);
    expect(e.el("#toast").textContent).toBe("Answer deleted.");
    expect(e.el("#answers").kids.length).toBe(0);
  });

  test("dismiss button hides #answers-error", async () => {
    const e = await boot(makeBank([makeAnswer("city", "San Francisco")]));
    e.setHandler("deleteAnswer", async () => ({ error: "boom" }));
    await confirmDelete(e, rowButtons(e, 0).del);
    expect(e.el("#answers-error").hidden).toBe(false);
    e.el("#answers-error-dismiss").onclick();
    expect(e.el("#answers-error").hidden).toBe(true);
  });

  test("moves focus to neighboring row Del button after delete, or #add-btn when no rows remain, and focuses #answers-error-retry on failure", async () => {
    const a1: Answer = { ...makeAnswer("first", "1"), updatedAt: "2026-05-03T00:00:00Z" };
    const a2: Answer = { ...makeAnswer("second", "2"), updatedAt: "2026-05-02T00:00:00Z" };
    const a3: Answer = { ...makeAnswer("third", "3"), updatedAt: "2026-05-01T00:00:00Z" };
    const e = await boot(makeBank([a1, a2, a3]));

    const thirdRow = e.el("#answers").kids[2];
    const { del: firstDel } = rowButtons(e, 0);
    const { del: secondDel } = rowButtons(e, 1);
    const { del: thirdDel } = rowButtons(e, 2);

    // 1. Delete failure focuses #answers-error-retry.
    e.setHandler("deleteAnswer", async () => ({ error: "disk busy" }));
    secondDel.focus();
    await confirmDelete(e, secondDel);
    expect(e.el("#answers-error").hidden).toBe(false);
    expect((g.document as Any).activeElement).toBe(e.el("#answers-error-retry"));

    // 2. Deleting middle row ("second") removes only that row and focuses next surviving row's Del ("third").
    e.setHandler("deleteAnswer", async () => {
      e.setBank(makeBank([a1, a3]));
      return { ok: true };
    });
    secondDel.focus();
    await confirmDelete(e, secondDel);
    expect(e.el("#answers").kids.length).toBe(2);
    expect(e.el("#answers").kids[1]).toBe(thirdRow);
    expect((g.document as Any).activeElement).toBe(thirdDel);

    // 3. Deleting last row ("third") focuses previous surviving row's Del ("first").
    e.setHandler("deleteAnswer", async () => {
      e.setBank(makeBank([a1]));
      return { ok: true };
    });
    thirdDel.focus();
    await confirmDelete(e, thirdDel);
    expect(e.el("#answers").kids.length).toBe(1);
    expect((g.document as Any).activeElement).toBe(firstDel);

    // 4. Deleting the final remaining row ("first") falls back to #add-btn.
    e.setHandler("deleteAnswer", async () => {
      e.setBank(makeBank([]));
      return { ok: true };
    });
    firstDel.focus();
    await confirmDelete(e, firstDel);
    expect(e.el("#answers").kids.length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#add-btn"));
  });
});

describe("privacy settings toggle mutation error handling", () => {
  test("#selfid disables while in flight, reverts checked on { error }, shows #settings-error with Retry, and succeeds on retry", async () => {
    const e = await boot(makeBank([makeAnswer("city")]));
    expect(e.el("#selfid").checked).toBe(false);

    let release: ((v: unknown) => void) | null = null;
    e.setHandler("setSettings", () => new Promise(r => { release = r; }));

    e.el("#selfid").checked = true;
    const p1 = e.el("#selfid").onchange();
    await settle(5);
    expect(e.el("#selfid").disabled).toBe(true);

    release!({ error: "mac app unreachable" });
    await p1;
    await settle();

    expect(e.el("#selfid").disabled).toBe(false);
    expect(e.el("#selfid").checked).toBe(false);
    expect(e.el("#settings-error").hidden).toBe(false);
    expect(e.el("#settings-error-text").textContent).toContain("Could not save");
    expect(e.el("#settings-error").title).toBe("mac app unreachable");

    // Retry succeeds: banner clears, checkbox stays checked, toast appears, bank refreshes.
    const nextBank = makeBank([makeAnswer("city")]);
    nextBank.settings.captureSelfId = true;
    e.setHandler("setSettings", async () => {
      e.setBank(nextBank);
      return { ok: true };
    });
    e.el("#settings-error-retry").onclick();
    await settle();

    expect(e.el("#settings-error").hidden).toBe(true);
    expect(e.el("#selfid").checked).toBe(true);
    expect(e.el("#toast").textContent).toContain("Voluntary Self-ID answers enabled");
  });

  test("#disabled reverts checked on { error }, shows #settings-error with Retry, and succeeds on retry", async () => {
    const e = await boot(makeBank([makeAnswer("city")]));
    expect(e.el("#disabled").checked).toBe(false);

    e.setHandler("setSettings", async () => ({ error: "write refused" }));
    e.el("#disabled").checked = true;
    await e.el("#disabled").onchange();
    await settle();

    expect(e.el("#disabled").checked).toBe(false);
    expect(e.el("#disabled").disabled).toBe(false);
    expect(e.el("#settings-error").hidden).toBe(false);
    expect(e.el("#settings-error").title).toBe("write refused");

    const nextBank = makeBank([makeAnswer("city")]);
    nextBank.settings.disabledHosts = ["jobs.example"];
    e.setHandler("setSettings", async () => {
      e.setBank(nextBank);
      return { ok: true };
    });
    e.el("#settings-error-retry").onclick();
    await settle();

    expect(e.el("#settings-error").hidden).toBe(true);
    expect(e.el("#disabled").checked).toBe(true);
    expect(e.el("#toast").textContent).toContain("Disabled on jobs.example");
  });
});

describe("add modal mutation error handling", () => {
  test("reports partial failure inline when review is checked and follow-up editAnswer fails, preserving inputs", async () => {
    const e = await boot(makeBank([makeAnswer("city")]));
    e.el("#add-btn").onclick();
    expect(e.el("#modal-add").open).toBe(true);

    e.el("#add-label").value = "Portfolio";
    e.el("#add-value").value = "https://example.test";
    e.el("#add-review").checked = true;

    e.setHandler("editAnswer", async () => ({ error: "review write failed" }));
    await e.el("#modal-add-save").onclick();
    await settle();

    expect(e.el("#modal-add").open).toBe(true);
    expect(e.el("#add-label").value).toBe("Portfolio");
    expect(e.el("#add-value").value).toBe("https://example.test");
    expect(e.el("#add-review").checked).toBe(true);
    expect(e.el("#modal-add-error").hidden).toBe(false);
    expect(e.el("#modal-add-error").textContent).toContain("review flag could not be set");
    expect(e.el("#modal-add-error").title).toBe("review write failed");
    expect(e.el("#toast").textContent).not.toBe("Answer added to bank.");

    // Retry succeeds: modal closes and confirmation toast appears.
    e.setHandler("editAnswer", async () => ({ ok: true }));
    await e.el("#modal-add-save").onclick();
    await settle();

    expect(e.el("#modal-add").open).toBe(false);
    expect(e.el("#modal-add-error").hidden).toBe(true);
    expect(e.el("#toast").textContent).toBe("Answer added to bank.");
  });

  test("shows inline modal error when capture fails and preserves inputs", async () => {
    const e = await boot(makeBank([makeAnswer("city")]));
    e.el("#add-btn").onclick();
    e.el("#add-label").value = "Portfolio";
    e.el("#add-value").value = "https://example.test";
    e.setHandler("capture", async () => ({ error: "bank full" }));

    await e.el("#modal-add-save").onclick();
    await settle();

    expect(e.el("#modal-add").open).toBe(true);
    expect(e.el("#add-label").value).toBe("Portfolio");
    expect(e.el("#add-value").value).toBe("https://example.test");
    expect(e.el("#modal-add-error").hidden).toBe(false);
    expect(e.el("#modal-add-error").title).toBe("bank full");
    expect(e.el("#toast").textContent).not.toBe("Answer added to bank.");
  });

  test("shows inline validation error and focuses #add-label when label is missing without sending capture or showing toast", async () => {
    const e = await boot(makeBank([makeAnswer("city")]));
    e.el("#add-btn").onclick();
    expect(e.el("#modal-add").open).toBe(true);

    e.el("#add-label").value = "   ";
    e.el("#add-value").value = "";
    e.el("#modal-add-save").focus();
    await e.el("#modal-add-save").onclick();
    await settle();

    expect(e.el("#modal-add").open).toBe(true);
    expect(e.el("#modal-add-error").hidden).toBe(true);
    expect(e.el("#add-label-error").hidden).toBe(false);
    expect(e.el("#add-label-error").textContent).toBe("Question or field label is required.");
    expect(e.el("#add-label").getAttribute("aria-invalid")).toBe("true");
    expect(e.el("#add-label").getAttribute("aria-describedby")).toBe("add-label-error");
    expect(e.el("#add-value-error").hidden).toBe(false);
    expect(e.el("#add-value-error").textContent).toBe("Answer value is required.");
    expect(e.el("#add-value").getAttribute("aria-invalid")).toBe("true");
    expect(e.el("#toast").textContent).toBe("");
    expect(e.sent.filter(m => m.type === "capture").length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#add-label"));
  });

  test("shows inline validation error and focuses #add-value when label is present and value is missing", async () => {
    const e = await boot(makeBank([makeAnswer("city")]));
    e.el("#add-btn").onclick();
    expect(e.el("#modal-add").open).toBe(true);

    e.el("#add-label").value = "Portfolio Website";
    e.el("#add-value").value = "   ";
    e.el("#modal-add-save").focus();
    await e.el("#modal-add-save").onclick();
    await settle();

    expect(e.el("#modal-add").open).toBe(true);
    expect(e.el("#modal-add-error").hidden).toBe(true);
    expect(e.el("#add-label-error").hidden).toBe(true);
    expect(e.el("#add-label").getAttribute("aria-invalid")).toBeNull();
    expect(e.el("#add-value-error").hidden).toBe(false);
    expect(e.el("#add-value-error").textContent).toBe("Answer value is required.");
    expect(e.el("#add-value").getAttribute("aria-invalid")).toBe("true");
    expect(e.el("#add-value").getAttribute("aria-describedby")).toBe("add-value-error");
    expect(e.el("#toast").textContent).toBe("");
    expect(e.sent.filter(m => m.type === "capture").length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#add-value"));
  });
});
