import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { FILL_BUSY, contentListener, releaseFillClaim } from "../src/frames";

// content.ts has no DOM harness (it runs against a live page), so what it injects is pinned by reading its source, and the
// one behaviour a unit can reach, the busy refusal of a message-driven Fill, is run for real. These pins show how the code
// is built; they do not show a panel on a page.
const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
const crawlerEntry = readFileSync(join(import.meta.dir, "../src/crawler-entry.ts"), "utf8");
function between(start: string, end: string, src: string = content): string {
  const a = src.indexOf(start);
  const b = src.indexOf(end, a + start.length);
  if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
  return src.slice(a, b);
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
    // The resume offer's buttons bind, attach or build (which spends): a person's click only, never a page script's.
    expect(between("function resumeCard(", "\n}\n")).toContain("trusted: true");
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
    // The declaration, then the resets: fill(), ensurePanel's own reopen flag, and the route change. Reopens: a draft the popup asked for, Review's reply, crawlerHost.ensurePanelExpanded (called by the two crawl modes in crawler-entry.ts).
    expect(content.match(/panelDismissed = false/g)?.length).toBe(4);
    expect(content.match(/ensurePanel\(true\)/g)?.length).toBe(3);
    expect(crawlerEntry.match(/host\.ensurePanelExpanded\(\)/g)?.length).toBe(2);
    expect(between("onStep: reason", "reportStep(")).toContain("panelDismissed = false");
    // Only where the background says so (reopen): the popup's and the shortcut's Fill in every frame, a panel's own press in its own frame. A fill message that does not say so leaves a closed panel closed.
    expect(between("async function fill(", "if (fillInvokedByHolder())")).toContain("if (reopen) panelDismissed = false;");
  });

  test("a frame with no field sends no fill report, and says so in the one it replies; the top frame reports the empty tab once", () => {
    const perform = between("async function performFill(", "/** The panel's Undo fill button");
    expect(perform).toContain('if (reply.exit === "done") sendReport(');
    expect(perform).not.toContain('exit: first.refs.length === 0 ? "no_fields"');
    expect(perform).toContain('exit: "no_bank", fields: 0');
    expect(perform).toContain('exit: "disabled", fields: 0');
    expect(between("function noFieldsReport(", "/** Fill has run")).toContain('exit: "no_fields"');
    expect(content).toContain("noFields: () => { sendReport(noFieldsReport); toast(NO_FIELDS_TEXT); }");
  });

  test("the position and the minimised state live outside the panel, so a rebuilt panel keeps them", () => {
    expect(content).toMatch(/^let savedPos: Pos \| null = null;$/m);
    expect(content).toMatch(/^let savedMin = false;$/m);
    expect(between("function ensurePanel(", "/** The cards that hold an offer")).toContain("h.setMinimized(savedMin)");
    expect(content).toContain("getPos: () => savedPos, setPos: p => { savedPos = p; }");
  });

  test("dismissPanel and notice/overlay close tear down an idle UI host only when dock, notices, and overlay are all empty", () => {
    const teardown = between("function destroyIdleUi(", "function details(");
    expect(teardown).toContain("ui.dock.children.length > 0 || ui.notices.children.length > 0 || ui.overlay.children.length > 0");
    expect(teardown).toContain("ui.destroy()");
    expect(teardown).toContain("ui = null");
    expect(between("function dismissPanel(", "function syncBadge(")).toContain("destroyIdleUi()");
    expect(between("const notices = createNoticeStack", "function putNotice(")).toContain("if (!card) destroyIdleUi()");
    expect(between("function hideFieldTooltip(", "function wireTooltips(")).toContain("destroyIdleUi()");
    // closeResumeOverlay closes the modal (#47); every close path (Close, Escape, backdrop) runs the modal's onClose, which tears down.
    expect(between("function closeResumeOverlay(", "/**\n * The PDF")).toContain("resumeView.modal.close()");
    expect(between("onClose: () => {\n      URL.revokeObjectURL(url);", "resumeView = { back, url, modal }")).toContain("destroyIdleUi()");
  });

  test("watchUploads(document) is gated behind !window.__vaniApply && !coveredByParent()", () => {
    // Since #168 the owning frame wires each same-origin document once through wireDocument, which is where
    // watchUploads runs; the top document is wired only inside the startup guard.
    const guardStart = content.indexOf("if (!window.__vaniApply && !coveredByParent())");
    const wireIdx = content.indexOf("wireDocument(document)");
    expect(guardStart).toBeGreaterThan(0);
    expect(wireIdx).toBeGreaterThan(guardStart);
    expect(content.match(/wireDocument\(document\)/g)?.length).toBe(1);
    expect(content.match(/watchUploads\(/g)?.length).toBe(1);
    expect(between("function wireDocument(", "function wireDocuments(")).toContain("watchUploads(doc)");
  });
});

describe("the crawl button and the repeat-apply card", () => {
  test("the crawl button's tooltip says Workday reads the API and elsewhere fetches same-origin postings", () => {
    const tip = between("crawlGo.title = ", "crawlGo.disabled", crawlerEntry);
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

describe("the Fill's toasts: said at once, and ended on every exit", () => {
  const perform = between("async function performFill(", "/** The panel's Undo fill");
  test("performFill says Filling before its first await, and the phase moves through reading, meaning and writing", () => {
    expect(perform.indexOf("beginFillToast();")).toBeGreaterThan(0);
    expect(perform.indexOf("beginFillToast();")).toBeLessThan(perform.indexOf("await "));
    for (const phase of ['"reading saved answers"', "reading ${late} questions by meaning", 'fillPhase.set("writing")', 'fillPhase.set("")']) expect(perform).toContain(phase);
    expect(perform).toContain("} finally {\n    fillPhase.set(\"\");");
  });

  test("performFill starts the meaning phase without waiting for it: round 1 writes the early fields, holds, and the wait is off the rounds' clock", () => {
    expect(perform).not.toContain("meaning = await settleBySimilarity");
    for (const wired of ["const meaningRun = settleBySimilarity(", "awaitsMeaning(r, carried, overwrite)", "early: (r: FieldRef) => early.has(r)", "await clock.excluding(meaningRun);", "now: clock.now,", "Filled ${filled}, reading ${late} questions by meaning…"]) expect(perform, wired).toContain(wired);
    // The option picker waits for the phase too: it shares the phase's report and ask limit.
    expect(between("const pickOption = async", "};")).toContain("await clock.excluding(meaningRun)");
  });

  test("every exit of performFill ends in a toast: no saved answers, turned off here, no field in this frame, done, and a throw", () => {
    expect(between("if (!b) {", "if (disabledHere(b))")).toContain('toast("Fill stopped: Vani could not read your saved answers.")');
    expect(between("if (disabledHere(b)) {", "const bk = b;")).toContain('toast("Vani is turned off on this site.")');
    // One definition of "no field in this frame" for the reply, the report and this toast (replyOf: nothing scanned and nothing filled by any round).
    expect(perform).toContain('if (reply.exit === "no_fields") endFillToast();');
    expect(perform).toContain("else toast(totalsText(totals)");
    expect(perform.slice(perform.lastIndexOf("} catch (e) {"))).toContain('toast("Fill failed.")'); // performFill's own catch (fill() has one before it, for the panel's own result)
    // endFillToast gives the status line back; the held toast would otherwise stand for HOLD_MS.
    expect(between("function endFillToast(", "\n}\n")).toContain("heldUntil = 0");
  });

  test("the panel's Fill takes no lock and no claim of its own: it asks for the tab-wide fill", () => {
    const fillFn = between("async function fill(", "const fillPhase");
    // The message-driven path still tells the background when a frame settled (fillSettled); only the panel's own claim is gone.
    for (const gone of ["tryClaimFill", "releaseFillClaim", '"fillClaim"']) expect(content.includes(gone), gone).toBe(false);
    expect(fillFn).not.toContain("fillSettled");
    expect(fillFn).toContain("await panelFill.run(overwrite, typeahead)");
    expect(between("const panelFill = createPanelFill({", "});")).toContain("send: m => send<unknown>(m)");
  });

  test("a refused second press in the message path, and the background's notice, both toast the phase", () => {
    expect(content).toContain("fillBusy: () => { sendReport(busyReport); toast(stillFillingNow()); },");
    expect(between("stillFilling: () => {", "},")).toContain("toast(stillFillingNow())");
  });
});

describe("a notice that a Fill is running", () => {
  const handlers = (filling: boolean) => ({ scan: async () => { throw new Error("unused"); }, fill: async () => { throw new Error("unused"); }, capture: async () => { throw new Error("unused"); }, stillFilling: () => filling }) as unknown as Parameters<typeof contentListener>[0];
  const ask = (h: Parameters<typeof contentListener>[0], msg: unknown) => {
    const replies: unknown[] = [];
    const async = contentListener(h)(msg, {} as chrome.runtime.MessageSender, r => replies.push(r));
    return { async, replies };
  };
  test("a frame that is filling says it shown, one that is not stays silent, and a throwing handler is silent too", () => {
    expect(ask(handlers(true), { type: "stillFilling" })).toEqual({ async: false, replies: [{ shown: true }] });
    expect(ask(handlers(false), { type: "stillFilling" })).toEqual({ async: false, replies: [{ shown: false }] });
    const throwing = { ...handlers(true), stillFilling: () => { throw new Error("boom"); } } as unknown as Parameters<typeof contentListener>[0];
    expect(ask(throwing, { type: "stillFilling" })).toEqual({ async: false, replies: [{ shown: false }] });
    const bare = { scan: async () => { throw new Error("unused"); }, fill: async () => { throw new Error("unused"); }, capture: async () => { throw new Error("unused"); } } as unknown as Parameters<typeof contentListener>[0];
    expect(ask(bare, { type: "stillFilling" })).toEqual({ async: false, replies: [{ shown: false }] });
  });
  test("it takes no fill lock and starts no fill", () => {
    releaseFillClaim();
    let fills = 0;
    const h = { ...handlers(true), fill: async () => { fills++; return { outcomes: [] }; } } as unknown as Parameters<typeof contentListener>[0];
    ask(h, { type: "stillFilling" });
    expect(fills).toBe(0);
    expect(ask({ ...h }, { type: "fill" }).async).toBe(true); // the lock was free
    releaseFillClaim();
  });
});

describe("what a report or a learn may carry", () => {
  test("submitted goes with the capture only when learnableSubmit says the audit at that flush is clean", () => {
    const send = between("send: async (fields, ctx)", "bankMemo.invalidate()");
    expect(send).toContain("ctx?.final && learnableNow()");
    expect(send).toContain("submitted: true");
    const learnableBody = between("function learnableNow(", "\n}\n");
    expect(learnableBody).toContain("const s = scanDoc();");
    expect(learnableBody).toContain("learnableSubmit(auditForm(s.refs, s.roots))");
    // A check that cannot run is not a yes.
    expect(learnableBody).toContain("catch { return false; }");
  });

  test("round 1 uses the first scan only while initialIfFresh says it is whole, and carries the matches either way", () => {
    expect(content).toContain("const fresh = initialIfFresh(first.refs);");
    expect(content).toContain("...(fresh ? { initial: fresh } : {}),");
    expect(content).toContain("carryMatches(refs, { refs: first.refs, matches: settled })");
  });

  test("every error a report carries is scrubbed against the saved values", () => {
    const sends = content.split("\n").filter(l => l.includes("errorOf("));
    expect(sends.length).toBe(3);
    for (const l of sends) expect(l).toContain("bankAnswerValues(");
    expect(content).toContain("values: bankAnswerValues(b)");
  });
});

describe("accessible field tooltips, live announcements, and outline patterns", () => {
  const tipSection = between("// --- field tooltips", "// --- build or choose a resume");
  const wire = between("function wireTooltips(", "// --- build or choose a resume");

  test("wireTooltips listens for pointerover, pointerout, focusin, focusout, capture-phase Escape, scroll, and resize", () => {
    // Wired once per same-origin Document (#168 frames), so the listeners hang off the `doc` parameter.
    expect(wire).toContain("function wireTooltips(doc: Document)");
    expect(wire).toContain('doc.addEventListener("pointerover"');
    expect(wire).toContain('doc.addEventListener("pointerout"');
    expect(wire).toContain('doc.addEventListener("focusin"');
    expect(wire).toContain('doc.addEventListener("focusout"');
    expect(wire).toContain('doc.addEventListener("keydown"');
    expect(wire).toContain('e.key !== "Escape" || !tipEl');
    expect(wire).toContain("tipDismissedTarget = tipTarget");
    expect(wire).toContain('doc.addEventListener("scroll", dismissOnMove, { capture: true, passive: true })');
    expect(wire).toContain('doc.defaultView?.addEventListener("resize", dismissOnMove, { passive: true })');
    expect(wire).toContain("if (tipEl) hideFieldTooltip();");
  });

  test("showFieldTooltip passes matching ok/rev badge tone, measures bounds before placement, and wires hover persistence", () => {
    const show = between("function showFieldTooltip(", "function hideFieldTooltip(");
    expect(show).toContain('fillType === "ok" ? "ok" : "rev"');
    expect(show).toContain("tooltip(document,");
    expect(show).toContain('tipEl.addEventListener("pointerenter"');
    expect(show).toContain('tipEl.addEventListener("pointerleave"');
    expect(show).toContain("u.placeTip(0, 0)");
    expect(show).toContain("tipEl.getBoundingClientRect()");
    expect(show).toContain("computeTipPosition(");
    expect(show).toContain("u.placeTip(left, top)");
    expect(tipSection).toContain("scheduleHideTooltip");
  });

  test("focusin announces status and reason in the closed shadow live region, and focusout or Escape clears it", () => {
    expect(tipSection).toContain("getUi().announce(");
    expect(tipSection).toContain('ui?.announce("")');
    expect(wire).toContain("announceFieldStatus(target)");
    expect(wire).toContain("clearFieldAnnouncement()");
  });

  test("fill.ts uses 2px solid #2e8b57 for ok and 2px dashed #b45309 for review, and unmark clears outlines", () => {
    const fillSrc = readFileSync(join(import.meta.dir, "../src/fill.ts"), "utf8");
    expect(fillSrc).toContain('const COLORS = { ok: "#2e8b57", review: "#b45309" } as const;');
    expect(fillSrc).not.toContain("#d4a017");
    expect(fillSrc).toContain("review ? `2px dashed ${COLORS.review}` : `2px solid ${COLORS.ok}`");
    expect(fillSrc).toContain('el.style.outline = "";');
    expect(fillSrc).toContain('el.style.outlineOffset = "";');
  });

  test("popup.html legend describes both outline pattern and color", () => {
    const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
    expect(popupHtml).toContain("Dashed amber outline means review it before you submit.");
    expect(popupHtml).toContain("Solid green outline = match, dashed amber outline = review.");
  });

  test("popup.html and picker.html declare scroll-padding-top for sticky headers", () => {
    const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
    const pickerHtml = readFileSync(join(import.meta.dir, "../static/picker.html"), "utf8");
    expect(popupHtml).toMatch(/#tab-scraper\s*\{[^}]*scroll-padding-top:\s*96px;/);
    expect(popupHtml).toMatch(/\.scroll\s*\{[^}]*scroll-padding-top:\s*40px;/);
    expect(pickerHtml).toMatch(/html\s*\{[^}]*scroll-padding-top:\s*68px;/);
  });

  test("focusin between two filled fields with empty dock and notices preserves shadow host and liveRegion, and focusout or Escape tears down idle UI", async () => {
    // Minimal DOM stub to execute wireTooltips from content.ts without triggering startup side effects.
    class MiniNode {
      attrs = new Map<string, string>();
      children: MiniNode[] = [];
      listeners = new Map<string, Array<(e: unknown) => void>>();
      parent: MiniNode | null = null;
      shadow: MiniNode | null = null;
      own = "";
      rect = { left: 100, top: 200, right: 300, bottom: 230, width: 200, height: 30 };
      constructor(public tagName: string) {}
      get isConnected(): boolean { let n: MiniNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
      get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
      set textContent(v: string) { this.own = v; this.children = []; }
      setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
      removeAttribute(k: string): void { this.attrs.delete(k); }
      hasAttribute(k: string): boolean { return this.attrs.has(k); }
      getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
      getBoundingClientRect() { return this.rect; }
      querySelector(sel: string): MiniNode | null {
        for (const c of this.children) { if (c.tagName === sel) return c; const d = c.querySelector(sel); if (d) return d; }
        return null;
      }
      closest(sel: string): MiniNode | null {
        if (sel === "[data-vani-fill]") {
          let n: MiniNode | null = this;
          while (n) { if (n.attrs.has("data-vani-fill")) return n; n = n.parent; }
        }
        return null;
      }
      append(...nodes: MiniNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
      remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
      attachShadow(): MiniNode { this.shadow = new MiniNode("#shadow-root"); this.shadow.parent = this; return this.shadow; }
      addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
      removeEventListener(): void {}
    }

    const g = globalThis as Record<string, unknown>;
    const saved = { window: g.window, document: g.document, location: g.location };
    const docRoot = new MiniNode("#document-root");
    const body = new MiniNode("body");
    docRoot.append(body);
    const docListeners = new Map<string, Array<(e: unknown) => void>>();
    const fakeWin = { __vaniApply: true, innerWidth: 1280, innerHeight: 800, frameElement: null } as Record<string, unknown>;
    fakeWin.parent = fakeWin;
    const fakeDoc = {
      documentElement: docRoot,
      body,
      defaultView: null,
      createElement: (t: string) => new MiniNode(t),
      createElementNS: (_ns: string, t: string) => new MiniNode(t),
      addEventListener: (t: string, fn: (e: unknown) => void) => { docListeners.set(t, [...(docListeners.get(t) ?? []), fn]); },
      removeEventListener: () => {},
    };
    const fire = (type: string, ev: Record<string, unknown>) => {
      for (const fn of docListeners.get(type) ?? []) fn(ev);
    };
    const makeField = (fillType: string, why: string) => {
      const f = new MiniNode("input");
      f.setAttribute("data-vani-fill", fillType);
      f.setAttribute("data-vani-why", why);
      body.append(f);
      return f;
    };

    try {
      g.window = fakeWin;
      g.document = fakeDoc;
      g.location = { href: "https://jobs.example/apply", hostname: "jobs.example" };
      const { __tooltipTest } = await import("../src/content.ts?tooltip-live-region");
      __tooltipTest.wireTooltips(fakeDoc as unknown as Document);

      const fieldA = makeField("ok", "Matched email");
      const fieldB = makeField("rev", "Check phone number");

      // Focus field A with empty dock and notices
      fire("focusin", { target: fieldA });
      const ui1 = __tooltipTest.getUi();
      expect(ui1).not.toBeNull();
      expect(ui1!.dock.children.length).toBe(0);
      expect(ui1!.notices.children.length).toBe(0);
      expect(ui1!.host.isConnected).toBe(true);
      expect(ui1!.live.textContent).toBe("Confident: Matched email");

      // Move focusin directly to field B: host stays mounted (same instance) and liveRegion updates
      fire("focusin", { target: fieldB });
      const ui2 = __tooltipTest.getUi();
      expect(ui2).toBe(ui1);
      expect(ui2!.host.isConnected).toBe(true);
      expect(ui2!.live.textContent).toBe("Review: Check phone number");

      // focusout clears announcement and tears down idle UI
      fire("focusout", { target: fieldB, relatedTarget: null });
      expect(ui2!.live.textContent).toBe("");
      expect(ui2!.host.isConnected).toBe(false);
      expect(__tooltipTest.getUi()).toBeNull();

      // Re-focus field A, then press Escape: clears announcement and tears down idle UI
      fire("focusin", { target: fieldA });
      const ui3 = __tooltipTest.getUi();
      expect(ui3).not.toBeNull();
      expect(ui3!.live.textContent).toBe("Confident: Matched email");
      let stopped = 0;
      fire("keydown", { key: "Escape", stopPropagation: () => { stopped++; } });
      expect(stopped).toBe(1);
      expect(ui3!.live.textContent).toBe("");
      expect(ui3!.host.isConnected).toBe(false);
      expect(__tooltipTest.getUi()).toBeNull();

      // A notice is announced through the live region; clearing the last notice still tears down the idle UI
      // (the announcement left in the live region must not pin an empty host, its observers and its timers).
      const card = new MiniNode("div");
      const para = new MiniNode("p");
      para.textContent = "Applied to Acme?";
      card.append(para);
      __tooltipTest.putNotice("applied", card as unknown as HTMLElement);
      const ui4 = __tooltipTest.getUi();
      expect(ui4).not.toBeNull();
      expect(ui4!.live.textContent).toBe("Applied to Acme?");
      __tooltipTest.putNotice("applied", null);
      expect(ui4!.host.isConnected).toBe(false);
      expect(__tooltipTest.getUi()).toBeNull();

      // While a field's status is announced (focus kept, pointer left), the UI stays even with nothing shown.
      fire("focusin", { target: fieldB }); // fieldA was dismissed with Escape above
      const ui5 = __tooltipTest.getUi();
      expect(ui5).not.toBeNull();
      __tooltipTest.putNotice("applied", card as unknown as HTMLElement);
      __tooltipTest.putNotice("applied", null);
      expect(ui5!.host.isConnected).toBe(true);
      fire("focusout", { target: fieldB, relatedTarget: null });
      expect(ui5!.host.isConnected).toBe(false);

      // Focus on a wide tall textarea where all 4 sides overlap: .tip is omitted on focus while live region still announces.
      const tallWide = makeField("review", "Check cover letter");
      tallWide.rect = { left: 40, top: 20, right: 1240, bottom: 780, width: 1200, height: 760 };
      fire("focusin", { target: tallWide });
      const ui6 = __tooltipTest.getUi();
      expect(ui6).not.toBeNull();
      expect(ui6!.overlay.children.length).toBe(0);
      expect(ui6!.live.textContent).toBe("Review: Check cover letter");
      fire("focusout", { target: tallWide, relatedTarget: null });
      expect(ui6!.host.isConnected).toBe(false);
    } finally {
      g.window = saved.window;
      g.document = saved.document;
      g.location = saved.location;
    }
  });

  test("focusin mounts hidden light-DOM description span, preserves aria-describedby tokens, and cleans up on focusout, Escape, unmark, and destroyIdleUi", async () => {
    class MiniNode {
      attrs = new Map<string, string>();
      children: MiniNode[] = [];
      listeners = new Map<string, Array<(e: unknown) => void>>();
      parent: MiniNode | null = null;
      shadow: MiniNode | null = null;
      own = "";
      style: Record<string, string> = {};
      ownerDocument: unknown = null;
      rect = { left: 100, top: 200, right: 300, bottom: 230, width: 200, height: 30 };
      constructor(public tagName: string) {}
      get isConnected(): boolean { let n: MiniNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
      get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
      set textContent(v: string) { this.own = v; this.children = []; }
      setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
      removeAttribute(k: string): void { this.attrs.delete(k); }
      hasAttribute(k: string): boolean { return this.attrs.has(k); }
      getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
      getBoundingClientRect() { return this.rect; }
      querySelector(sel: string): MiniNode | null {
        for (const c of this.children) { if (c.tagName === sel) return c; const d = c.querySelector(sel); if (d) return d; }
        return null;
      }
      querySelectorAll(sel: string): MiniNode[] {
        const out: MiniNode[] = [];
        const walk = (n: MiniNode) => {
          for (const c of n.children) {
            if (sel === "[data-vani-fill]" ? c.attrs.has("data-vani-fill") : c.tagName === sel) out.push(c);
            walk(c);
          }
        };
        walk(this);
        return out;
      }
      closest(sel: string): MiniNode | null {
        if (sel === "[data-vani-fill]") {
          let n: MiniNode | null = this;
          while (n) { if (n.attrs.has("data-vani-fill")) return n; n = n.parent; }
        }
        return null;
      }
      append(...nodes: MiniNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
      remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
      attachShadow(): MiniNode { this.shadow = new MiniNode("#shadow-root"); this.shadow.parent = this; return this.shadow; }
      addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
      removeEventListener(): void {}
    }

    const g = globalThis as Record<string, unknown>;
    const saved = { window: g.window, document: g.document, location: g.location };
    const docRoot = new MiniNode("#document-root");
    const body = new MiniNode("body");
    docRoot.append(body);
    const docListeners = new Map<string, Array<(e: unknown) => void>>();
    const findById = (n: MiniNode, id: string): MiniNode | null => {
      if (n.getAttribute("id") === id) return n;
      for (const c of n.children) {
        const hit = findById(c, id);
        if (hit) return hit;
      }
      return null;
    };
    const fakeWin = { __vaniApply: true, innerWidth: 1280, innerHeight: 800, frameElement: null } as Record<string, unknown>;
    fakeWin.parent = fakeWin;
    const fakeDoc: Record<string, unknown> = {
      documentElement: docRoot,
      body,
      defaultView: null,
      createElement: (t: string) => { const n = new MiniNode(t); n.ownerDocument = fakeDoc; return n; },
      createElementNS: (_ns: string, t: string) => { const n = new MiniNode(t); n.ownerDocument = fakeDoc; return n; },
      getElementById: (id: string) => findById(docRoot, id),
      querySelectorAll: (sel: string) => docRoot.querySelectorAll(sel),
      addEventListener: (t: string, fn: (e: unknown) => void) => { docListeners.set(t, [...(docListeners.get(t) ?? []), fn]); },
      removeEventListener: () => {},
    };
    const fire = (type: string, ev: Record<string, unknown>) => {
      for (const fn of docListeners.get(type) ?? []) fn(ev);
    };
    const makeField = (fillType: string, why: string, existingDescribedBy?: string) => {
      const f = new MiniNode("input");
      f.ownerDocument = fakeDoc;
      f.setAttribute("data-vani-fill", fillType);
      f.setAttribute("data-vani-why", why);
      if (existingDescribedBy !== undefined) f.setAttribute("aria-describedby", existingDescribedBy);
      body.append(f);
      return f;
    };

    try {
      g.window = fakeWin;
      g.document = fakeDoc;
      g.location = { href: "https://jobs.example/apply", hostname: "jobs.example" };
      const { __tooltipTest } = await import("../src/content.ts?field-describedby");
      const { clearMarks } = await import("../src/fill.ts");
      __tooltipTest.wireTooltips(fakeDoc as unknown as Document);

      const fieldA = makeField("ok", "Matched email\u0000 " + "a".repeat(500), "hint-1 hint-2");
      const fieldB = makeField("rev", "Check phone");

      // focusin mounts hidden span and appends its id without clobbering existing tokens
      fire("focusin", { target: fieldA });
      const span = findById(docRoot, "vani-field-desc");
      expect(span).not.toBeNull();
      expect(span!.tagName).toBe("span");
      expect(span!.hasAttribute("hidden")).toBe(true);
      expect(span!.textContent).toContain("Confident: Matched email");
      expect(span!.textContent).not.toContain("\u0000");
      expect(span!.textContent.length).toBeLessThanOrEqual(401);
      expect(fieldA.getAttribute("aria-describedby")).toBe("hint-1 hint-2 vani-field-desc");

      // Moving focusin to fieldB reuses the single span and restores fieldA's aria-describedby
      fire("focusin", { target: fieldB });
      expect(body.children.filter(c => c.getAttribute("id") === "vani-field-desc")).toHaveLength(1);
      expect(fieldA.getAttribute("aria-describedby")).toBe("hint-1 hint-2");
      expect(fieldB.getAttribute("aria-describedby")).toBe("vani-field-desc");
      expect(span!.textContent).toBe("Review: Check phone");

      // focusout restores aria-describedby, clears span, and destroyIdleUi removes the span
      fire("focusout", { target: fieldB, relatedTarget: null });
      expect(fieldB.getAttribute("aria-describedby")).toBeNull();
      expect(span!.textContent).toBe("");
      expect(findById(docRoot, "vani-field-desc")).toBeNull();

      // Re-focus fieldA, press Escape -> restores aria-describedby and removes span on idle teardown
      fire("focusin", { target: fieldA });
      expect(fieldA.getAttribute("aria-describedby")).toBe("hint-1 hint-2 vani-field-desc");
      expect(findById(docRoot, "vani-field-desc")).not.toBeNull();
      fire("keydown", { key: "Escape", stopPropagation: () => {} });
      expect(fieldA.getAttribute("aria-describedby")).toBe("hint-1 hint-2");
      expect(findById(docRoot, "vani-field-desc")).toBeNull();

      // While UI is non-idle (notice mounted), focusout clears span text without removing it until destroyIdleUi()
      const notice = new MiniNode("div");
      const p = new MiniNode("p");
      p.textContent = "Notice active";
      notice.append(p);
      __tooltipTest.putNotice("applied", notice as unknown as HTMLElement);
      fire("focusin", { target: fieldB });
      const activeSpan = findById(docRoot, "vani-field-desc");
      expect(activeSpan).not.toBeNull();
      expect(activeSpan!.textContent).toBe("Review: Check phone");
      fire("focusout", { target: fieldB, relatedTarget: null });
      expect(fieldB.getAttribute("aria-describedby")).toBeNull();
      expect(activeSpan!.textContent).toBe("");
      expect(findById(docRoot, "vani-field-desc")).not.toBeNull();
      __tooltipTest.putNotice("applied", null);
      expect(findById(docRoot, "vani-field-desc")).toBeNull();

      // unmark (clearMarks) removes token while preserving pre-existing tokens and clears span text
      const fieldC = makeField("ok", "Matched city", "city-help");
      fire("focusin", { target: fieldC });
      const spanC = findById(docRoot, "vani-field-desc");
      expect(fieldC.getAttribute("aria-describedby")).toBe("city-help vani-field-desc");
      expect(spanC!.textContent).toBe("Confident: Matched city");
      clearMarks(fakeDoc as unknown as ParentNode, { forget: false });
      expect(fieldC.getAttribute("aria-describedby")).toBe("city-help");
      expect(spanC!.textContent).toBe("");
      fire("focusout", { target: fieldC, relatedTarget: null });
      expect(findById(docRoot, "vani-field-desc")).toBeNull();
    } finally {
      g.window = saved.window;
      g.document = saved.document;
      g.location = saved.location;
    }
  });

  test("appliedUi.done, resumeUi.done, and showResumeNote render a Dismiss button, do not auto-dismiss, and clear on click", async () => {
    class MiniNode {
      attrs = new Map<string, string>();
      children: MiniNode[] = [];
      listeners = new Map<string, Array<(e: unknown) => void>>();
      parent: MiniNode | null = null;
      shadow: MiniNode | null = null;
      own = "";
      constructor(public tagName: string) {}
      get isConnected(): boolean { let n: MiniNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
      get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
      set textContent(v: string) { this.own = v; this.children = []; }
      setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
      removeAttribute(k: string): void { this.attrs.delete(k); }
      hasAttribute(k: string): boolean { return this.attrs.has(k); }
      getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
      querySelector(sel: string): MiniNode | null {
        for (const c of this.children) { if (c.tagName === sel) return c; const d = c.querySelector(sel); if (d) return d; }
        return null;
      }
      querySelectorAll(sel: string): MiniNode[] {
        const out: MiniNode[] = [];
        const walk = (n: MiniNode) => {
          for (const c of n.children) {
            if (c.tagName === sel) out.push(c);
            walk(c);
          }
        };
        walk(this);
        return out;
      }
      append(...nodes: MiniNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
      remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
      attachShadow(): MiniNode { this.shadow = new MiniNode("#shadow-root"); this.shadow.parent = this; return this.shadow; }
      addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
      removeEventListener(): void {}
      click(): void { for (const fn of this.listeners.get("click") ?? []) fn({ isTrusted: true }); }
    }

    const g = globalThis as Record<string, unknown>;
    const saved = { window: g.window, document: g.document, location: g.location, setTimeout: g.setTimeout };
    const docRoot = new MiniNode("#document-root");
    const body = new MiniNode("body");
    docRoot.append(body);
    const fakeWin = { __vaniApply: true, innerWidth: 1280, innerHeight: 800, frameElement: null } as Record<string, unknown>;
    fakeWin.parent = fakeWin;
    const fakeDoc = {
      documentElement: docRoot,
      body,
      defaultView: null,
      createElement: (t: string) => new MiniNode(t),
      createElementNS: (_ns: string, t: string) => new MiniNode(t),
      addEventListener: () => {},
      removeEventListener: () => {},
    };
    const scheduledDelays: number[] = [];
    const scheduledFns: Array<() => void> = [];
    const fakeSetTimeout = ((fn: () => void, ms?: number) => {
      scheduledDelays.push(ms ?? 0);
      scheduledFns.push(fn);
      return scheduledFns.length;
    }) as unknown as typeof setTimeout;

    const findDismiss = (noticesEl: unknown): MiniNode | undefined => {
      const root = noticesEl as MiniNode;
      return root.querySelectorAll("button").find(b => b.textContent === "Dismiss");
    };

    try {
      g.window = fakeWin;
      g.document = fakeDoc;
      g.location = { href: "https://jobs.example/apply", hostname: "jobs.example" };
      g.setTimeout = fakeSetTimeout;

      const { __tooltipTest } = await import("../src/content.ts?persistent-notices");

      // 1. appliedUi.done
      __tooltipTest.appliedUi.done({ key: "k", company: "Acme", role: "Engineer", url: "https://jobs.example/1" });
      const uiApplied = __tooltipTest.getUi();
      expect(uiApplied).not.toBeNull();
      expect(uiApplied!.notices.children.length).toBe(1);
      expect(scheduledDelays).toEqual([]);
      const dismissApplied = findDismiss(uiApplied!.notices);
      expect(dismissApplied).toBeDefined();
      dismissApplied!.click();
      expect(__tooltipTest.getUi()).toBeNull();

      // 2. resumeUi.done
      __tooltipTest.resumeUi.done("Attached resume.pdf");
      const uiResume = __tooltipTest.getUi();
      expect(uiResume).not.toBeNull();
      expect(uiResume!.notices.children.length).toBe(1);
      expect(scheduledDelays).toEqual([]);
      const dismissResume = findDismiss(uiResume!.notices);
      expect(dismissResume).toBeDefined();
      dismissResume!.click();
      expect(__tooltipTest.getUi()).toBeNull();

      // 3. showResumeNote
      __tooltipTest.showResumeNote("resume.pdf");
      const uiNote = __tooltipTest.getUi();
      expect(uiNote).not.toBeNull();
      expect(uiNote!.notices.children.length).toBe(1);
      expect(scheduledDelays).toEqual([]);
      const dismissNote = findDismiss(uiNote!.notices);
      expect(dismissNote).toBeDefined();
      dismissNote!.click();
      expect(__tooltipTest.getUi()).toBeNull();
    } finally {
      g.window = saved.window;
      g.document = saved.document;
      g.location = saved.location;
      g.setTimeout = saved.setTimeout;
    }
  });

  test("resumeUi announces transitions via getUi().announce while filtering per-second build ticks", () => {
    const resumeSection = between("const resumeUi: OfferUi = {", "let resumeView:");
    expect(resumeSection).toContain("getUi().announce(text)");
    expect(resumeSection).toContain("lastResumeBusy");
    expect(resumeSection).toContain("/\\s+\\d+\\s*s$/");
  });

  test("showResumeOverlay passes deterministic fallbackFocus to createModalController", () => {
    const overlay = between("function showResumeOverlay(", "/** A file input");
    expect(overlay).toContain("fallbackFocus:");
    expect(overlay).toContain('ui?.notices.querySelector<HTMLElement>("button:not([disabled])")');
    expect(overlay).toContain("panelH?.minimize");
  });
});

describe("structured crawl outcomes in content script", () => {
  test("drawer crawl handler checks isCrawlSendOk and distinguishes partial sends from full success", () => {
    const drawerCrawl = between('crawlGo.addEventListener("click", () => {', "const actions = doc.createElement", crawlerEntry);
    expect(drawerCrawl).toContain("const ok = isCrawlSendOk(r);");
    expect(drawerCrawl).toContain('r.sendStatus === "partial"');
    expect(drawerCrawl).toContain('ok ? "Crawl finished; see the list for what Vani took."');
  });

  test("crawlToVani message handler forwards sendStatus and sentCount", () => {
    const handler = between("async crawlToVani(", "openScrapedDrawer(", crawlerEntry);
    expect(handler).toContain("sendStatus: r.sendStatus");
    expect(handler).toContain("sentCount: r.sentCount");
  });
});

describe("focus restoration and PDF preview labels", () => {
  test("Escape never discards work: only the panel's own Escape minimises; a draft, Review's list, scraped jobs and notices close by their own buttons", () => {
    // #602 bound Escape anywhere in the stack to close the open draft (losing an edited or in-flight model draft), Review's
    // list, the scraped jobs and the newest notice (removing the applied offer without telling AppliedFlow). Not ported.
    expect(between("function getUi(", "/**\n * True while")).not.toContain("onEscape");
    expect(content).not.toContain("handleStackEscape");
    expect(content).not.toContain("activeDraftClose");
  });

  test("startDraft guards focus calls behind ui?.root.activeElement and announces via ui?.announce when focus is elsewhere", () => {
    const draft = between("async function startDraft(", "/** One draft through the agent");
    expect(draft).toContain("if (ui?.root.activeElement)");
    // Focus moves inside the Questions list's own scrollport, so the control is revealed there (focusInList scrolls it into view
    // with block "nearest"); a bare preventScroll focus left a new draft box below the list's 240px fold.
    expect(draft).toContain("focusInList(kept ? regen : retry)");
    expect(draft).toContain("focusInList(ta)");
    expect(draft).not.toContain("focus({ preventScroll: true })");
    const reveal = between("function focusInList(", "\n}\n");
    expect(reveal).toContain("focus({ preventScroll: true })");
    expect(reveal).toContain('scrollIntoView({ block: "nearest" })');
    expect(draft).toContain("ui?.announce(");
    expect(draft).toContain("const hadFocus = hasFocusWithin(box);");
    expect(draft).toContain("restorePanelFocus(");
  });

  test("dismissPanel restores previously focused host element and Scraped Jobs drawer restores panel focus via CrawlerUiHost.restoreFocus", () => {
    const dismiss = between("function dismissPanel(", "/** The panel's badge slot");
    expect(dismiss).toContain("restoreHostFocus()");
    // Success only when focus landed: a custom element's host takes focus() and does nothing, and a true there would skip the
    // notice-button fallback.
    const restore = between("function restoreHostFocus(", "\n}\n");
    expect(restore).toContain("return focusLanded(target, { preventScroll: true });");
    expect(restore).not.toContain("return true;");
    expect(between("function crawlerHost(", "/** Inject crawler.js")).toContain("restoreFocus:");
    expect(between("const close = host.makeBtn", "card.append(", crawlerEntry)).toContain("host.restoreFocus()");
  });

  test("a control the person left inside a same-origin frame is restorable: no realm-bound instanceof check", () => {
    const valid = between("function isValidHostFocusTarget(", "\n}\n");
    expect(valid).not.toContain("instanceof HTMLElement");
    expect(valid).toContain("el.nodeType !== 1");
  });

  test("showResumeOverlay sets descriptive title and aria-label with filename on embed.rv-pdf", () => {
    const overlay = between("function showResumeOverlay(", "/** A file input");
    expect(overlay).toContain("const pdfLabel = `Resume preview: ${name}`;");
    expect(overlay).toContain('pdf.setAttribute("title", pdfLabel);');
    expect(overlay).toContain('pdf.setAttribute("aria-label", pdfLabel);');
  });
});
