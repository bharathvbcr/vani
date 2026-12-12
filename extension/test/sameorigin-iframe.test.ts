import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { collectSubmitControls, confirmedInDocuments, findSubmitTarget, frameRectInWindow, scopedSubmitDocuments } from "../src/iframes";
import { isFinalSubmit } from "../src/applied";
import { captureConfirmationBaseline, hasConfirmationInDom } from "../src/submit";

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

  test("scopedSubmitDocuments walks from target.ownerDocument through ancestors to topDoc and excludes sibling iframes", () => {
    const topDoc = fakeRoot([], "Careers Portal") as unknown as Document;
    const outerFrameEl = { ownerDocument: topDoc };
    const outerDoc = {
      ...fakeRoot([], "Outer Frame"),
      defaultView: { frameElement: outerFrameEl },
    } as unknown as Document;
    const innerFrameEl = { ownerDocument: outerDoc };
    const innerDoc = {
      ...fakeRoot([], "Inner Frame"),
      defaultView: { frameElement: innerFrameEl },
    } as unknown as Document;
    const siblingDoc = {
      ...fakeRoot([], "Thank you for your application!"),
      defaultView: { frameElement: { ownerDocument: topDoc } },
    } as unknown as Document;

    const innerTarget = { ownerDocument: innerDoc } as unknown as Element;
    const scoped = scopedSubmitDocuments(topDoc, innerTarget);
    expect(scoped).toEqual([innerDoc, outerDoc, topDoc]);
    expect(scoped).not.toContain(siblingDoc);

    // Cross-origin frameElement access throws are caught cleanly.
    const crossDoc = {
      ...fakeRoot([], "Cross Frame"),
      defaultView: {
        get frameElement() {
          throw new Error("SecurityError: cross-origin");
        },
      },
    } as unknown as Document;
    expect(scopedSubmitDocuments(topDoc, { ownerDocument: crossDoc } as unknown as Element)).toEqual([crossDoc, topDoc]);
  });

  test("confirmedInDocuments checks only scoped documents with visibility filter and baseline, ignoring sibling iframes and hidden templates", () => {
    const txt = (v: string) => ({ nodeType: 3, nodeValue: v });
    const siblingDoc = fakeRoot([], "Thank you for your application!") as unknown as Document;
    const topDoc = fakeRoot([], "Company Careers Shell", [{ contentDocument: siblingDoc }]) as unknown as Document;

    // Clicked iframe has only a hidden confirmation template and a validation error.
    const clickedIframeDoc = {
      nodeType: 9,
      defaultView: { frameElement: { ownerDocument: topDoc } },
      body: {
        nodeType: 1,
        tagName: "BODY",
        childNodes: [
          { nodeType: 1, tagName: "TEMPLATE", childNodes: [txt("Thank you for your application!")] },
          { nodeType: 1, tagName: "P", childNodes: [txt("Validation error: missing field")] },
        ],
      },
      querySelectorAll: () => [],
    } as unknown as Document;
    const target = { ownerDocument: clickedIframeDoc } as unknown as Element;

    const scopedDocs = scopedSubmitDocuments(topDoc, target);
    const baselines = new Map(scopedDocs.map(doc => [doc, captureConfirmationBaseline(doc)]));
    const isDocConfirmed = (doc: Document) => hasConfirmationInDom(doc, { baseline: baselines.get(doc) });

    // Sibling iframe has confirmation text, but it is outside scopedDocs -> false.
    expect(confirmedInDocuments(topDoc, isDocConfirmed, scopedDocs)).toBe(false);

    // Visible confirmation rendered inside the clicked iframe confirms -> true.
    (clickedIframeDoc.body as unknown as { childNodes: unknown[] }).childNodes.push({
      nodeType: 1,
      tagName: "DIV",
      childNodes: [txt("Your application has been submitted.")],
    });
    expect(confirmedInDocuments(topDoc, isDocConfirmed, scopedDocs)).toBe(true);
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
    expect(content).toContain("finals: finalLabels(scan.roots)");
    expect(content).toContain("findSubmitTarget(scan.roots, decision.label, appliedFinal, controlText)");
    expect(content).toContain("scopedSubmitDocuments(document, target)");
    expect(content).toContain("confirmedInDocuments(document, isDocConfirmed, scopedDocs)");
    expect(content).not.toContain("instanceof HTMLElement");
  });
});
