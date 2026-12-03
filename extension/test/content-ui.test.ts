import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { FILL_BUSY, contentListener, releaseFillClaim } from "../src/frames";

// content.ts has no DOM harness (it runs against a live page), so what it injects is pinned by reading its source, and the
// one behaviour a unit can reach, the busy refusal of a message-driven Fill, is run for real. These pins show how the code
// is built; they do not show a panel on a page.
const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
function between(start: string, end: string): string {
  const a = content.indexOf(start);
  const b = content.indexOf(end, a + start.length);
  if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
  return content.slice(a, b);
}

describe("everything injected shares one host, with no inline style", () => {
  test("one mountUi call and no shadow root, style attribute or markup string of its own", () => {
    expect(content.match(/mountUi\(/g)?.length).toBe(1);
    for (const banned of ["attachShadow", "cssText", "innerHTML", ".style.", "style=", "data-vani-panel", "data-vani-applied", "data-vani-resume"]) {
      expect({ banned, found: content.includes(banned) }).toEqual({ banned, found: false });
    }
  });

  test("no emoji or pictograph in the source", () => {
    expect(/\p{Extended_Pictographic}/u.test(content)).toBe(false);
  });

  test("the offers, notes and result cards go through the notice stack, the tooltip and preview through the overlay", () => {
    expect(content).toContain("createNoticeStack(() => getUi().notices)");
    expect(between("function showFieldTooltip(", "function hideFieldTooltip(")).toContain("u.overlay.append(tipEl)");
    expect(between("function showResumeOverlay(", "\n}\n")).toContain("u.overlay.append(back)");
    expect(content).not.toContain("ensureAppliedBar");
    expect(content).not.toContain("ensureResumeBar");
    expect(content).not.toContain("ensureTooltip");
  });

  test("the applied offer says 'Mark applied' in sentence case", () => {
    expect(content).toContain('label: "Mark applied"');
    expect(content).not.toContain("Mark Applied");
  });
});

describe("closing the panel sticks", () => {
  test("dismissPanel records it and a scan stops before it would build the panel again", () => {
    expect(between("function dismissPanel(", "function syncBadge(")).toContain("panelDismissed = true");
    const scan = between("async function scheduleScan(", "/** The repeat-apply note");
    expect(scan.indexOf("if (panelDismissed)")).toBeGreaterThan(0);
    expect(scan.indexOf("if (panelDismissed)")).toBeLessThan(scan.indexOf("ensurePanel()"));
    expect(between("function ensurePanel(", "const h = buildPanel").indexOf("if (panelDismissed) return;")).toBeGreaterThan(0);
  });

  test("only a route change or a request for Vani brings it back", () => {
    // The declaration, then the resets: fill(), ensurePanel's own reopen flag, and the route change. Reopens: a draft the popup asked for, Review's reply, the two crawl modes.
    expect(content.match(/panelDismissed = false/g)?.length).toBe(4);
    expect(content.match(/ensurePanel\(true\)/g)?.length).toBe(4);
    expect(between("onStep: reason", "reportStep(")).toContain("panelDismissed = false");
    expect(between("async function fill(", "if (fillInvokedByHolder())")).toContain("panelDismissed = false");
  });

  test("the position and the minimised state live outside the panel, so a rebuilt panel keeps them", () => {
    expect(content).toMatch(/^let savedPos: Pos \| null = null;$/m);
    expect(content).toMatch(/^let savedMin = false;$/m);
    expect(between("function ensurePanel(", "/** The cards that hold an offer")).toContain("h.setMinimized(savedMin)");
    expect(content).toContain("getPos: () => savedPos, setPos: p => { savedPos = p; }");
  });
});

describe("the crawl button and the repeat-apply card", () => {
  test("the crawl button's tooltip says Workday reads the API and elsewhere fetches same-origin postings", () => {
    const tip = between("crawlGo.title = ", "crawlGo.disabled");
    expect(tip).toContain("Workday");
    expect(tip).toContain("same-origin");
    expect(tip).not.toContain("elsewhere a job carries what its listing shows");
  });

  test("the panel's Stop button calls stopCrawl", () => {
    expect(between("onStop:", "},")).toContain("stopCrawl()");
  });

  test("the repeat card is the tested createRepeatNote over the one notice stack, called only with the scan's note", () => {
    expect(content).toContain("const repeatNote = createRepeatNote(document, notices);");
    expect(between("function showRepeat(", "\n}\n")).toContain("repeatNote.show(note, page)");
    expect(content).toContain("const notices = createNoticeStack(() => getUi().notices);");
    expect(between("function putNotice(", "\n}\n")).toContain("notices.put(key, card)");
  });
});

describe("a message-driven Fill refused for a held claim is reported busy", () => {
  test("contentListener tells the page, then still answers FILL_BUSY", async () => {
    releaseFillClaim();
    let busy = 0;
    let fills = 0;
    const listener = contentListener({
      scan: async () => { throw new Error("unused"); },
      fill: () => new Promise(() => { fills++; }), // holds the claim for good
      capture: async () => { throw new Error("unused"); },
      fillBusy: () => { busy++; },
    } as unknown as Parameters<typeof contentListener>[0]);
    const replies: unknown[] = [];
    const msg = { type: "fill", overwrite: false, typeahead: false };
    expect(listener(msg, {} as chrome.runtime.MessageSender, r => replies.push(r))).toBe(true);
    expect(listener(msg, {} as chrome.runtime.MessageSender, r => replies.push(r))).toBe(false);
    await new Promise(r => setTimeout(r, 0));
    expect(busy).toBe(1);
    expect(replies).toEqual([{ error: FILL_BUSY }]);
    expect(fills).toBe(1);
    releaseFillClaim();
  });
});

describe("what a report or a learn may carry", () => {
  test("submitted goes with the capture only when learnableSubmit says the audit at that flush is clean", () => {
    const send = between("send: async (fields, ctx)", "bankMemo.invalidate()");
    expect(send).toContain("ctx?.final && learnableNow()");
    expect(send).toContain("submitted: true");
    expect(between("function learnableNow(", "\n}\n")).toContain("learnableSubmit(auditForm(scanForm(document).refs))");
    // A check that cannot run is not a yes.
    expect(between("function learnableNow(", "\n}\n")).toContain("catch { return false; }");
  });

  test("round 1 uses the first scan only while initialIfFresh says it is whole, and carries the matches either way", () => {
    expect(content).toContain("const fresh = initialIfFresh(first.refs);");
    expect(content).toContain("...(fresh ? { initial: fresh } : {}),");
    expect(content).toContain("carryMatches(refs, { refs: first.refs, matches: settled })");
  });

  test("every error a report carries is scrubbed against the saved values", () => {
    const sends = content.split("\n").filter(l => l.includes("errorOf("));
    expect(sends.length).toBe(2);
    for (const l of sends) expect(l).toContain("bankAnswerValues(");
    expect(content).toContain("values: bankAnswerValues(b)");
  });
});
