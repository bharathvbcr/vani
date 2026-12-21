import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { collectSubmitControls, confirmedInDocuments, findSubmitTarget, frameRectInWindow, scopedSubmitDocuments } from "../src/iframes";
import { isFinalSubmit } from "../src/applied";
import { looksConfirmed } from "../src/submit";

async function runTrackerSuite(): Promise<Record<string, Record<string, unknown>>> {
  const p = Bun.spawn([process.execPath, "run", join(import.meta.dir, "sameorigin-iframe-run.ts")], { stdout: "pipe", stderr: "pipe" });
  const [text, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
  expect(await p.exited, err).toBe(0);
  return JSON.parse(text.trim().split("\n").pop() ?? "{}") as Record<string, Record<string, unknown>>;
}

describe("same-origin iframe lifecycle and observer pruning", () => {
  test("iframe load triggers onDom, ignores resource loads, coalesces bursts, and wires new documents via onRoot", async () => {
    const res = await runTrackerSuite();
    expect(res.stepNav).toEqual({
      domAfterResources: 0,
      domAfterFrameLoad: 1,
      wiredTop: true,
      wiredStep1: true,
      wiredStep2: true,
      step2WiredOnce: 1,
      observedRoots: 2,
    });
  });

  test("75 consecutive iframe navigations prune stale observers and keep observedRoots constant below MAX_OBSERVED_ROOTS", async () => {
    const res = await runTrackerSuite();
    expect(res.pruning75).toEqual({
      observedAfter75: 2,
      maxObserved: 2,
      activeMOs: 2,
      disconnectedMOs: 75,
      latestObserved: true,
      domFiredOn75thMutation: true,
    });
  });

  test("disconnected ShadowRoot observers are pruned before enforcing MAX_OBSERVED_ROOTS", async () => {
    const res = await runTrackerSuite();
    expect(res.shadowPruning).toEqual({
      observedAfter70: 2,
      activeMOs: 2,
    });
  });

  test("trusted file change inside a same-origin iframe marks the file uploaded even after input.files is cleared", async () => {
    const res = await runTrackerSuite();
    expect(res.iframeUpload).toEqual({
      hasValueAfterClear: true,
      missedCount: 0,
      fileMissing: false,
    });
  });
});

describe("tooltip coordinate translation across same-origin iframes", () => {
  test("top-level element keeps its own coordinates", () => {
    const topWin = {} as Window;
    const el = {
      ownerDocument: { defaultView: topWin },
      getBoundingClientRect: () => ({ left: 120, top: 80, bottom: 110 }),
    } as unknown as Element;
    expect(frameRectInWindow(el, topWin)).toEqual({ left: 120, top: 80, bottom: 110 });
  });

  test("nested same-origin iframes accumulate each frameElement's left and top offsets", () => {
    const topWin = {} as Window;
    const outerFrameEl = {
      ownerDocument: { defaultView: topWin },
      getBoundingClientRect: () => ({ left: 200, top: 100 }),
    };
    const outerWin = { frameElement: outerFrameEl } as unknown as Window;
    const innerFrameEl = {
      ownerDocument: { defaultView: outerWin },
      getBoundingClientRect: () => ({ left: 40, top: 30 }),
    };
    const innerWin = { frameElement: innerFrameEl } as unknown as Window;
    const target = {
      ownerDocument: { defaultView: innerWin },
      getBoundingClientRect: () => ({ left: 15, top: 25, bottom: 55 }),
    } as unknown as Element;

    expect(frameRectInWindow(target, topWin)).toEqual({ left: 255, top: 155, bottom: 185 });
  });

  test("cross-origin frameElement access errors are caught safely", () => {
    const topWin = {} as Window;
    const crossWin = {
      get frameElement() {
        throw new Error("Blocked a frame with origin from accessing a cross-origin frame.");
      },
    } as unknown as Window;
    const target = {
      ownerDocument: { defaultView: crossWin },
      getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40 }),
    } as unknown as Element;

    expect(frameRectInWindow(target, topWin)).toEqual({ left: 10, top: 20, bottom: 40 });
  });

  test("translates rect.right alongside left across nested same-origin iframes", () => {
    const topWin = {} as Window;
    const frameEl = {
      ownerDocument: { defaultView: topWin },
      getBoundingClientRect: () => ({ left: 150, top: 60 }),
    };
    const childWin = { frameElement: frameEl } as unknown as Window;
    const target = {
      ownerDocument: { defaultView: childWin },
      getBoundingClientRect: () => ({ left: 20, right: 320, top: 10, bottom: 500 }),
    } as unknown as Element;

    expect(frameRectInWindow(target, topWin)).toEqual({ left: 170, right: 470, top: 70, bottom: 560 });
  });
});

describe("same-origin iframe submission and confirmation", () => {
  function fakeRoot(controls: unknown[], bodyText = "", frames: unknown[] = []): ParentNode {
    return {
      nodeType: 9,
      body: { innerText: bodyText, textContent: bodyText },
      querySelectorAll: (sel: string) => {
        if (sel.includes("iframe")) return frames;
        return controls;
      },
    } as unknown as ParentNode;
  }

  const textOf = (el: Element) => ((el as unknown as { textContent?: string }).textContent ?? "").trim();

  test("finds and clicks a realm-foreign submit button inside a same-origin iframe without instanceof HTMLElement", () => {
    let clicked = 0;
    const nextBtn = { textContent: "Next", click: () => { clicked += 10; } };
    // Plain object (not instanceof HTMLElement) simulating a cross-realm iframe button.
    const submitBtn = { textContent: "Submit application", click: () => { clicked++; } };
    const topDoc = fakeRoot([nextBtn], "Careers Portal");
    const iframeDoc = fakeRoot([submitBtn], "Step 3 of 3");

    const controls = collectSubmitControls([topDoc, iframeDoc]);
    expect(controls.length).toBe(2);

    const target = findSubmitTarget([topDoc, iframeDoc], "Submit application", isFinalSubmit, textOf);
    expect(target).not.toBeNull();
    target!.click();
    expect(clicked).toBe(1);
  });

  test("collectSubmitControls and findSubmitTarget ignore hidden, ancestor-hidden, and disabled controls using each element's own defaultView", () => {
    let iframeStyleChecks = 0;
    const makeBtn = (
      text: string,
      opts: {
        attrs?: Record<string, string>;
        disabled?: boolean;
        parent?: unknown;
        view?: unknown;
      } = {},
    ) => ({
      textContent: text,
      disabled: opts.disabled ?? false,
      parentElement: opts.parent ?? null,
      ownerDocument: opts.view ? { defaultView: opts.view } : null,
      getAttribute: (k: string) => opts.attrs?.[k] ?? null,
      click: () => {},
    });

    const iframeView = {
      getComputedStyle: (el: { _computed?: Record<string, string> }) => {
        iframeStyleChecks++;
        return el._computed ?? { display: "block", visibility: "visible", opacity: "1" };
      },
    };
    const topView = {
      getComputedStyle: () => ({ display: "block", visibility: "visible", opacity: "1" }),
    };

    const hiddenAncestor = {
      parentElement: null,
      ownerDocument: { defaultView: topView },
      getAttribute: (k: string) => (k === "style" ? "display: none" : null),
    };
    const computedHiddenBtn = Object.assign(makeBtn("Submit", { view: iframeView }), {
      _computed: { display: "none", visibility: "visible", opacity: "1" },
    });
    const computedVisHiddenBtn = Object.assign(makeBtn("Submit", { view: iframeView }), {
      _computed: { display: "block", visibility: "hidden", opacity: "1" },
    });
    const visibleTopBtn = makeBtn("Submit application", { view: topView });
    const visibleIframeBtn = makeBtn("Complete Application", { view: iframeView });

    const topDoc = fakeRoot([
      makeBtn("Submit", { attrs: { hidden: "" }, view: topView }),
      makeBtn("Submit", { attrs: { "aria-hidden": "true" }, view: topView }),
      makeBtn("Submit", { attrs: { style: "display: none" }, view: topView }),
      makeBtn("Submit", { attrs: { style: "visibility: hidden" }, view: topView }),
      makeBtn("Submit", { parent: hiddenAncestor, view: topView }),
      makeBtn("Submit", { disabled: true, view: topView }),
      makeBtn("Submit", { attrs: { disabled: "" }, view: topView }),
      makeBtn("Submit", { attrs: { "aria-disabled": "true" }, view: topView }),
      visibleTopBtn,
    ]);
    const iframeDoc = fakeRoot([
      computedHiddenBtn,
      computedVisHiddenBtn,
      makeBtn("Submit", { attrs: { "aria-disabled": "true" }, view: iframeView }),
      visibleIframeBtn,
    ]);

    const controls = collectSubmitControls([topDoc, iframeDoc]);
    expect(controls).toEqual([visibleTopBtn as unknown as Element, visibleIframeBtn as unknown as Element]);
    expect(iframeStyleChecks).toBeGreaterThanOrEqual(3);

    expect(findSubmitTarget([topDoc, iframeDoc], "Submit", isFinalSubmit, textOf)).toBeNull();
    expect(findSubmitTarget([topDoc, iframeDoc], "Submit application", isFinalSubmit, textOf)).toBe(visibleTopBtn as unknown as HTMLElement);
    expect(findSubmitTarget([topDoc, iframeDoc], "Complete Application", isFinalSubmit, textOf)).toBe(visibleIframeBtn as unknown as HTMLElement);
  });

  test("confirmedInDocuments checks top-level and same-origin iframe bodies while ignoring cross-origin throws", () => {
    const crossOriginFrame = {
      get contentDocument() {
        throw new Error("SecurityError: cross-origin");
      },
    };
    const iframeDoc = fakeRoot([], "Thank you for your application! We have received your submission.");
    const topDoc = fakeRoot([], "Company Careers Shell", [crossOriginFrame, { contentDocument: iframeDoc }]);

    expect(confirmedInDocuments(topDoc as unknown as Document, [topDoc, iframeDoc], looksConfirmed)).toBe(true);

    const unconfirmedIframe = fakeRoot([], "Still on step 2");
    const unconfirmedTop = fakeRoot([], "Company Careers Shell", [crossOriginFrame]);
    expect(confirmedInDocuments(unconfirmedTop as unknown as Document, [unconfirmedTop, unconfirmedIframe], looksConfirmed)).toBe(false);
  });

  test("scopedSubmitDocuments returns only the submit target's document and its ancestors, excluding sibling iframes", () => {
    const topDoc = { nodeType: 9 } as unknown as Document;
    const outerFrameEl = { ownerDocument: topDoc };
    const outerDoc = { nodeType: 9, defaultView: { frameElement: outerFrameEl } } as unknown as Document;
    const innerFrameEl = { ownerDocument: outerDoc };
    const innerDoc = { nodeType: 9, defaultView: { frameElement: innerFrameEl } } as unknown as Document;
    const siblingFrameEl = { ownerDocument: topDoc };
    const siblingDoc = { nodeType: 9, defaultView: { frameElement: siblingFrameEl } } as unknown as Document;

    const topBtn = { ownerDocument: topDoc } as unknown as Element;
    expect(scopedSubmitDocuments(topDoc, topBtn)).toEqual([topDoc]);

    const innerBtn = { ownerDocument: innerDoc } as unknown as Element;
    const scoped = scopedSubmitDocuments(topDoc, innerBtn);
    expect(scoped).toEqual([innerDoc, outerDoc, topDoc]);
    expect(scoped).not.toContain(siblingDoc);

    // Cross-origin frameElement throw and null target still safely return the reachable documents.
    const crossDoc = {
      nodeType: 9,
      defaultView: {
        get frameElement() {
          throw new Error("SecurityError");
        },
      },
    } as unknown as Document;
    expect(scopedSubmitDocuments(topDoc, { ownerDocument: crossDoc } as unknown as Element)).toEqual([crossDoc, topDoc]);
    expect(scopedSubmitDocuments(topDoc, null)).toEqual([topDoc]);
  });
});

describe("content.ts same-origin iframe wiring pins", () => {
  const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");

  test("wires uploads, tooltips, and live-input listeners per Document via WeakSet guard from both onRoot and scanRead", () => {
    expect(content).toContain("const wiredDocs = new WeakSet<Document>()");
    expect(content).toContain("const tooltipDocs = new WeakSet<Document>()");
    expect(content).toContain("wireDocuments(s.roots)");
    expect(content).toContain("onRoot: root => { if (root.nodeType === 9) wireDocument(root as Document); }");
    expect(content).toContain('doc.addEventListener("input", onLiveInput, true)');
    expect(content).toContain('doc.addEventListener("change", onLiveInput, true)');
    expect(content).toContain("watchUploads(doc)");
    expect(content).toContain("wireTooltips(doc)");
  });

  test("uses frameRectInWindow in showFieldTooltip and realm-safe multi-root submit in submitThisPage", () => {
    expect(content).toContain("frameRectInWindow(target, window)");
    expect(content).toContain("const finals = finalLabels(scan.roots, portal, hasForm)");
    expect(content).toContain("findSubmitTarget(scan.roots, decision.label, isFinalEl, controlText)");
    // The clicked control is the one re-found after submitBegin (#334), so the scope follows it.
    expect(content).toContain("scopedSubmitDocuments(document, freshTarget)");
    expect(content).toContain("observeSubmitConfirmation(");
    expect(content).not.toContain("confirmedInDocuments");
    expect(content).not.toContain("instanceof HTMLElement");
  });
});
