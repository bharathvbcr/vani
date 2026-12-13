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

async function boot(
  initialBank: Bank,
  opts?: {
    audit?: Record<string, unknown>;
    tabSend?: (id: number, m: Record<string, unknown>, options?: Record<string, unknown>) => Promise<unknown>;
  },
): Promise<Env> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) { e = fakePage.doc.createElement("div"); e.value = ""; e.checked = false; e.hidden = true; e.open = false; e.showModal = function (this: Any) { this.open = true; }; e.close = function (this: Any) { this.open = false; }; e.focus = function (this: Any) { (g.document as Any).activeElement = this; }; byId.set(sel, e); }
    return e;
  };
  g.document = { ...fakePage.doc, querySelector: el, querySelectorAll: () => [], getElementById: el, body: el("body"), documentElement: el("html"), addEventListener() {} };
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
    ...(opts?.audit ? { audit: opts.audit } : {}),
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
      sendMessage: async (id: number, m: Record<string, unknown>, options?: Record<string, unknown>) => {
        if (m.type === "scan") return scanReply;
        if (opts?.tabSend) return opts.tabSend(id, m, options);
        return { ok: true };
      },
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
  const actTd = tr.kids[3];
  return { copy: actTd.kids[0], edit: actTd.kids[1], del: actTd.kids[2] };
}

afterEach(() => { for (const k of KEYS) g[k] = saved[k]; });

describe("popup.html inline error banner markup", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");

  test("declares role='alert' hidden inline error banners for answers, settings, missed, edit modal, and add modal", () => {
    for (const id of ["answers-error", "settings-error", "missed-error", "modal-edit-error", "modal-add-error"]) {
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
    expect(e.el("#modal-edit-error").hidden).toBe(false);
    expect(e.el("#modal-edit-error").textContent).toBe("Answer value is required.");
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
    expect(e.el("#modal-edit-error").hidden).toBe(false);
    expect(e.el("#modal-edit-error").textContent).toBe("Answer value is required.");
    expect(e.el("#toast").textContent).toBe("");
    expect(e.sent.filter(m => m.type === "editAnswer").length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#edit-value"));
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
    expect(e.el("#modal-add-error").hidden).toBe(false);
    expect(e.el("#modal-add-error").textContent).toBe("Question label and answer value are required.");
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
    expect(e.el("#modal-add-error").hidden).toBe(false);
    expect(e.el("#modal-add-error").textContent).toBe("Question label and answer value are required.");
    expect(e.el("#toast").textContent).toBe("");
    expect(e.sent.filter(m => m.type === "capture").length).toBe(0);
    expect((g.document as Any).activeElement).toBe(e.el("#add-value"));
  });
});

describe("missed required fields Jump error handling", () => {
  const sampleAudit = {
    missedCount: 1,
    missed: [
      { label: "Phone", description: "Phone is required", reason: "missing", refIndex: 2 },
    ],
  };

  test("catches tab messaging error without unhandled rejection, shows #missed-error with Retry, and succeeds on retry", async () => {
    let attempts = 0;
    const e = await boot(makeBank([makeAnswer("city")]), {
      audit: sampleAudit,
      tabSend: async (_id, m) => {
        if (m.type === "jumpToMissed") {
          attempts++;
          if (attempts === 1) {
            throw new Error("Could not establish connection. Receiving end does not exist.");
          }
          return { ok: true };
        }
        return { ok: true };
      },
    });

    const list = e.el("#missed-list");
    expect(list.kids.length).toBe(1);
    const jumpBtn = list.kids[0].kids[1];

    await jumpBtn.onclick();
    await settle();

    expect(attempts).toBe(1);
    expect(e.el("#missed-error").hidden).toBe(false);
    expect(e.el("#missed-error-text").textContent).toContain("Reload the tab");
    expect(e.el("#missed-error-retry").hidden).toBe(false);

    // Retry re-invokes jumpToMissed and clears the banner on success.
    e.el("#missed-error-retry").onclick();
    await settle();

    expect(attempts).toBe(2);
    expect(e.el("#missed-error").hidden).toBe(true);
    expect(e.el("#toast").textContent).toBe('Jumped to "Phone"');
  });

  test("dismiss button hides #missed-error", async () => {
    const e = await boot(makeBank([makeAnswer("city")]), {
      audit: sampleAudit,
      tabSend: async (_id, m) => {
        if (m.type === "jumpToMissed") {
          throw new Error("Receiving end does not exist.");
        }
        return { ok: true };
      },
    });

    const jumpBtn = e.el("#missed-list").kids[0].kids[1];
    await jumpBtn.onclick();
    await settle();

    expect(e.el("#missed-error").hidden).toBe(false);
    e.el("#missed-error-dismiss").onclick();
    expect(e.el("#missed-error").hidden).toBe(true);
  });

  test("treats resolved { error } response from jumpToMissed as failure instead of success", async () => {
    let attempts = 0;
    const e = await boot(makeBank([makeAnswer("city")]), {
      audit: sampleAudit,
      tabSend: async (_id, m) => {
        if (m.type === "jumpToMissed") {
          attempts++;
          if (attempts === 1) {
            return { error: "Field is no longer in the DOM." };
          }
          return { ok: true };
        }
        return { ok: true };
      },
    });

    const jumpBtn = e.el("#missed-list").kids[0].kids[1];
    await jumpBtn.onclick();
    await settle();

    expect(attempts).toBe(1);
    expect(e.el("#missed-error").hidden).toBe(false);
    expect(e.el("#missed-error-text").textContent).toBe("Could not jump to that field on this page.");
    expect(e.el("#toast").textContent).not.toBe('Jumped to "Phone"');

    e.el("#missed-error-retry").onclick();
    await settle();

    expect(attempts).toBe(2);
    expect(e.el("#missed-error").hidden).toBe(true);
    expect(e.el("#toast").textContent).toBe('Jumped to "Phone"');
  });
});
