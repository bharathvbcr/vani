import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { MAX_ANSWERS, MAX_BANK_BYTES, bankBytes } from "../src/bank";
import { BROWSER_QUOTA_BYTES, formatStorageBytes, quotaMeter, quotaMeters, storageCapBytes } from "../src/quota";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = [
  "chrome",
  "document",
  "window",
  "browser",
  "navigator",
  "HTMLSelectElement",
  "HTMLInputElement",
  "HTMLTextAreaElement",
  "HTMLButtonElement",
  "HTMLElement",
];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://boards.greenhouse.io/acme/jobs/123";
const settle = async (n = 25): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};
let boots = 0;

function makeAnswer(overrides: Partial<Answer> & { key: string; value: string[] }): Answer {
  return {
    labels: [overrides.key],
    kind: "text",
    sensitivity: "standard",
    signatures: [],
    uses: 2,
    fills: 1,
    updatedAt: "2026-05-01T00:00:00Z",
    review: false,
    ...overrides,
  };
}

function bankWith(answers: Answer[]): Bank {
  const b = emptyBank();
  for (const a of answers) b.answers[a.key] = a;
  return b;
}

async function bootPopup(bank: Bank, mode: "browser" | "mac-app" = "browser"): Promise<{ el: (sel: string) => Any }> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = fakePage.doc.createElement("div");
      e.value = "";
      e.checked = false;
      byId.set(sel, e);
    }
    return e;
  };
  g.document = {
    ...fakePage.doc,
    querySelector: el,
    querySelectorAll: () => [],
    getElementById: el,
    body: el("body"),
    documentElement: el("html"),
    addEventListener() {},
  };
  g.window = { addEventListener() {}, location: { href: "chrome-extension://x/popup.html" } };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      sendMessage(m: { type: string }) {
        if (m.type === "getBank") return Promise.resolve({ bank, mode });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: async () => [{ id: 1, url: PAGE }],
      sendMessage: async () => ({
        fields: 0,
        matched: 0,
        host: "boards.greenhouse.io",
        disabled: false,
        coverage: {
          found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0,
          capped: false, unread: 0, unknownLabels: [], unknownListed: 0,
          questions: [], manualLabels: [], manualQuestions: [], held: [],
        },
        portal: { id: "greenhouse", name: "Greenhouse", badge: "", isJobBoard: false },
      }),
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    g[name] = class {};
  }
  g.navigator = { clipboard: { writeText: async () => undefined } };
  await import(`../src/popup.ts?cards-meters-${++boots}`);
  await settle();
  return { el };
}

afterEach(() => {
  for (const k of KEYS) g[k] = saved[k];
});

describe("popup.html stacked answer cards, unified selects, and dual meters markup", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");

  test("replaces the 4-column answers table with a stacked .answer-list inside .scroll", () => {
    expect(html).not.toContain("<table");
    expect(html).not.toContain("<tbody id=\"answers\"");
    expect(html).toContain('<div id="answers" class="answer-list"></div>');
    expect(html).toContain('id="empty-answers"');
    expect(html).toMatch(/\.scroll\s*\{[^}]*max-height\s*:\s*340px/);
    expect(html).toMatch(/body\s*\{[^}]*width\s*:\s*494px/);
    expect(html).toMatch(/\.answer-card-actions\s*\{[^}]*gap\s*:\s*6px/);
    expect(html).toMatch(/button\.answer-copy-btn\s*\{[^}]*min-width\s*:\s*\d+px/);
  });

  test("defines a unified base select rule and has zero inline styles on any <select>", () => {
    expect(html).toMatch(/\bselect\s*\{[^}]*font-size\s*:\s*12px[^}]*padding\s*:\s*5px 8px[^}]*border-radius\s*:\s*6px/s);
    expect(html).toMatch(/\bselect:focus[^{]*\{[^}]*border-color\s*:\s*var\(--accent-text\)/s);

    const selectTags = [...html.matchAll(/<select\b[^>]*>/gi)].map(m => m[0]);
    expect(selectTags.length).toBeGreaterThanOrEqual(2);
    for (const tag of selectTags) {
      expect(tag).not.toMatch(/\bstyle\s*=/i);
    }
    expect(html).toContain('<select id="sort-answers">');
    expect(html).toContain('<select id="autofill-provider"></select>');
  });

  test("declares two accessible role=progressbar meters in Settings with semantic tone colors", () => {
    expect(html).not.toContain('id="quota-fill"');
    expect(html).toContain('id="quota-count-bar" class="quota-bar-track" role="progressbar"');
    expect(html).toContain('id="quota-size-bar" class="quota-bar-track" role="progressbar"');
    expect(html).toContain('id="quota-count-fill"');
    expect(html).toContain('id="quota-size-fill"');
    expect(html).toContain('id="size"');
    expect(html).toContain('.quota-bar-fill[data-tone="warn"]');
    expect(html).toContain('background: var(--rev)');
    expect(html).toContain('.quota-bar-fill[data-tone="danger"]');
    expect(html).toContain('background: var(--danger)');
  });
});

describe("quota meter math (quota.ts)", () => {
  test("uses 10 MB in browser mode and MAX_BANK_BYTES (50 MB) in Mac app mode", () => {
    expect(storageCapBytes("browser")).toBe(BROWSER_QUOTA_BYTES);
    expect(storageCapBytes("browser")).toBe(10_000_000);
    expect(storageCapBytes("mac-app")).toBe(MAX_BANK_BYTES);
    expect(storageCapBytes("mac-app")).toBe(50_000_000);
  });

  test("applies 0% for zero, 2% minimum visible width for small non-zero values, and clamps at 100%", () => {
    expect(quotaMeter(0, MAX_ANSWERS, "0", "0").widthPct).toBe(0);
    expect(quotaMeter(1, MAX_ANSWERS, "1", "1").widthPct).toBe(2);
    expect(quotaMeter(500, BROWSER_QUOTA_BYTES, "1 KB", "1 KB").widthPct).toBe(2);
    expect(quotaMeter(1000, MAX_ANSWERS, "1000", "1000").widthPct).toBe(50);
    expect(quotaMeter(MAX_ANSWERS + 50, MAX_ANSWERS, "over", "over").widthPct).toBe(100);
  });

  test("switches semantic tones at 75% (warn / --rev) and 90% (danger / --danger)", () => {
    expect(quotaMeter(1499, MAX_ANSWERS, "", "").tone).toBe("ok");
    expect(quotaMeter(1500, MAX_ANSWERS, "", "").tone).toBe("warn");
    expect(quotaMeter(1799, MAX_ANSWERS, "", "").tone).toBe("warn");
    expect(quotaMeter(1800, MAX_ANSWERS, "", "").tone).toBe("danger");
    expect(quotaMeter(2000, MAX_ANSWERS, "", "").tone).toBe("danger");
  });

  test("formats KB and MB storage labels cleanly", () => {
    expect(formatStorageBytes(0)).toBe("0 KB");
    expect(formatStorageBytes(18_400)).toBe("18 KB");
    expect(formatStorageBytes(1_250_000)).toBe("1.3 MB");
    expect(formatStorageBytes(10_000_000)).toBe("10 MB");
    expect(formatStorageBytes(50_000_000)).toBe("50 MB");
  });

  test("builds dual meters with mode-specific caps", () => {
    const browser = quotaMeters(12, 18_000, "browser");
    expect(browser.count.label).toBe("12 / 2,000");
    expect(browser.count.max).toBe(MAX_ANSWERS);
    expect(browser.count.widthPct).toBe(2);
    expect(browser.size.label).toBe("18 KB / 10 MB");
    expect(browser.size.max).toBe(10_000_000);
    expect(browser.size.widthPct).toBe(2);

    const mac = quotaMeters(12, 18_000, "mac-app");
    expect(mac.size.label).toBe("18 KB / 50 MB");
    expect(mac.size.max).toBe(MAX_BANK_BYTES);
  });
});

describe("popup.ts rendered .answer-card items and dual progress bars", () => {
  test("renders stacked .answer-card with header, +N wording badge, fill count pill, review badge, and row-scoped button labels", async () => {
    const bank = bankWith([
      makeAnswer({
        key: "Work Authorization",
        labels: ["Work Authorization", "Authorized to work in the US", "US work permit"],
        value: ["Yes, authorized to work in the United States"],
        fills: 8,
        uses: 10,
        review: false,
        updatedAt: "2026-05-02T00:00:00Z",
      }),
      makeAnswer({
        key: "Expected Salary",
        labels: ["Expected Salary"],
        value: ["$165,000"],
        fills: 1,
        uses: 1,
        review: true,
        updatedAt: "2026-05-01T00:00:00Z",
      }),
    ]);

    const { el } = await bootPopup(bank, "browser");
    const cards = el("#answers").kids as Any[];
    expect(cards.length).toBe(2);

    // Card 1: normal card with +2 wording badge and 8 fills
    const card1 = cards[0];
    expect(card1.className).toBe("answer-card");
    const head1 = card1.kids[0];
    const titleWrap1 = head1.kids[0];
    expect(titleWrap1.kids[0].textContent).toBe("Work Authorization");
    expect(titleWrap1.kids[1].textContent).toBe("+2");
    expect(head1.kids[1].textContent).toBe("8 fills");
    expect(card1.kids[1].textContent).toBe("Yes, authorized to work in the United States");

    const actions1 = card1.kids[2];
    expect(actions1.className).toBe("answer-card-actions");
    const [copy1, edit1, del1] = actions1.kids;
    expect(copy1.className).toContain("answer-copy-btn");
    expect(copy1.getAttribute("aria-label")).toBe("Copy answer for Work Authorization");
    expect(edit1.getAttribute("aria-label")).toBe("Edit answer for Work Authorization");
    expect(edit1.title).toBe("Edit answer for Work Authorization");
    expect(del1.getAttribute("aria-label")).toBe("Delete answer for Work Authorization");

    // Card 2: review card with left amber border class, Review badge, and singular "1 fill"
    const card2 = cards[1];
    expect(card2.className).toBe("answer-card review");
    expect(card2.kids[0].kids[1].textContent).toBe("1 fill");
    expect(card2.kids[1].kids.some((k: Any) => k.textContent === "Review" && k.className.includes("badge-rev"))).toBe(true);

    // Dual meters in browser mode
    const expectedBytes = bankBytes(bank);
    expect(el("#quota-count").textContent).toBe("2 / 2,000");
    expect(el("#quota-count-bar").getAttribute("aria-valuenow")).toBe("2");
    expect(el("#quota-count-bar").getAttribute("aria-valuemax")).toBe(String(MAX_ANSWERS));
    expect(el("#quota-count-fill").style.width).toBe("2%");
    expect(el("#quota-count-fill").dataset.tone).toBe("ok");

    expect(el("#size").textContent).toBe(`${formatStorageBytes(expectedBytes)} / 10 MB`);
    expect(el("#quota-size-bar").getAttribute("aria-valuenow")).toBe(String(expectedBytes));
    expect(el("#quota-size-bar").getAttribute("aria-valuemax")).toBe(String(BROWSER_QUOTA_BYTES));
    expect(el("#quota-size-fill").style.width).toBe("2%");
    expect(el("#quota-size-fill").dataset.tone).toBe("ok");
  });

  test("reflects Mac app 50 MB storage cap on #quota-size-bar", async () => {
    const bank = bankWith([makeAnswer({ key: "City", value: ["Seattle"] })]);
    const { el } = await bootPopup(bank, "mac-app");
    expect(el("#size").textContent).toContain("/ 50 MB");
    expect(el("#quota-size-bar").getAttribute("aria-valuemax")).toBe(String(MAX_BANK_BYTES));
    expect(el("#quota-size-fill").style.width).toBe("2%");
  });
});
