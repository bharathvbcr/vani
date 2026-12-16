// Tests for shared PageLifecycleState ("active" | "dismissed" | "hidden") in tracker.ts and content.ts.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { FDocument, FElement, FEvent, FInput, installGlobals, userEvent } from "./wddom";
import { emptyBank } from "../src/types";

describe("tracker lifecycle pause and resume", () => {
  test("hidden tab and dismissed panel disconnect MutationObservers while keeping input capture active, and resume triggers one coalesced checkRoute + onDom", async () => {
    installGlobals();
    const { createTracker } = await import("../src/tracker");

    const doc = new FDocument();
    const docRec = doc as unknown as Record<string, unknown>;
    docRec["hidden"] = false;
    docRec["visibilityState"] = "visible";

    // Build a form with a shadow root containing an input so tracker wires both document and shadow root.
    const hostEl = new FElement(doc, "div");
    doc.body.append(hostEl);
    const sr = new FElement(doc, "div");
    const srRec = sr as unknown as Record<string, unknown>;
    srRec["nodeType"] = 11;
    srRec["host"] = hostEl;
    Object.defineProperty(sr, "isConnected", { value: true, configurable: true });
    (hostEl as unknown as Record<string, unknown>)["shadowRoot"] = sr;

    const input = new FInput(doc, "input");
    input.setAttribute("name", "first_name");
    input.setAttribute("aria-label", "First Name");
    Object.defineProperty(input, "isConnected", { value: true, configurable: true });
    sr.append(input);
    for (const name of ["last_name", "email"]) {
      const f = new FInput(doc, "input");
      f.setAttribute("name", name);
      f.setAttribute("aria-label", name);
      doc.body.append(f);
    }

    let domCalls = 0;
    const steps: string[] = [];
    const t = createTracker({
      doc: doc as unknown as Document,
      host: "jobs.example",
      getBank: async () => emptyBank(),
      send: async f => ({ added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
      isTrusted: () => true,
      onDom: () => { domCalls++; },
      onStep: reason => { steps.push(reason); },
      commitMs: 10,
      domMs: 20,
      domMaxWaitMs: 50,
    });

    // Trigger initial scan so the shadow root is discovered and wired.
    t.snapshot();
    expect(t.lifecycleState()).toBe("active");
    expect(t.observedRoots()).toBe(2);

    // 1. Hide the tab via visibilitychange -> active MutationObservers drop to 0.
    docRec["hidden"] = true;
    docRec["visibilityState"] = "hidden";
    doc.run(new FEvent("visibilitychange"), "target");
    expect(t.lifecycleState()).toBe("hidden");
    expect(t.observedRoots()).toBe(0);

    // Lightweight input capture listener stays active while hidden.
    input.value = "Ada";
    userEvent(input, "input");
    expect(t.pendingCount()).toBeGreaterThan(0);

    // 2. Return to visible tab -> observers re-attach and trigger one coalesced checkRoute + onDom.
    const domBeforeVis = domCalls;
    (doc.defaultView as unknown as { location: { href: string } }).location.href = "https://jobs.example/apply/step-2";
    docRec["hidden"] = false;
    docRec["visibilityState"] = "visible";
    doc.run(new FEvent("visibilitychange"), "target");
    expect(t.lifecycleState()).toBe("active");
    expect(t.observedRoots()).toBe(2);
    expect(domCalls - domBeforeVis).toBe(1);
    expect(steps).toEqual(["route change"]);

    // 3. Dismiss panel -> active MutationObservers drop to 0.
    t.setLifecycle("dismissed");
    expect(t.lifecycleState()).toBe("dismissed");
    expect(t.observedRoots()).toBe(0);

    // Hiding and unhiding while dismissed keeps panel dismissed (no spurious resume).
    const domWhileDismissed = domCalls;
    docRec["hidden"] = true;
    docRec["visibilityState"] = "hidden";
    doc.run(new FEvent("visibilitychange"), "target");
    expect(t.lifecycleState()).toBe("hidden");
    expect(t.observedRoots()).toBe(0);

    docRec["hidden"] = false;
    docRec["visibilityState"] = "visible";
    doc.run(new FEvent("visibilitychange"), "target");
    expect(t.lifecycleState()).toBe("dismissed");
    expect(t.observedRoots()).toBe(0);
    expect(domCalls).toBe(domWhileDismissed);

    // 4. Reopen (setLifecycle("active")) -> observers re-attach and trigger one coalesced checkRoute + onDom.
    t.setLifecycle("active");
    expect(t.lifecycleState()).toBe("active");
    expect(t.observedRoots()).toBe(2);
    expect(domCalls - domWhileDismissed).toBe(1);

    t.dispose();
    expect(t.observedRoots()).toBe(0);
  });
});

describe("content.ts scheduleScan lifecycle gating", () => {
  test("scheduleScan checks hidden and panelDismissed before invoking scanRead", () => {
    const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
    const start = content.indexOf("async function scheduleScan(");
    const end = content.indexOf("/** The repeat-apply note", start);
    expect(start).toBeGreaterThan(0);
    expect(end).toBeGreaterThan(start);
    const body = content.slice(start, end);

    const hiddenIdx = body.indexOf('if (pageLifecycle() === "hidden") return;');
    const dismissedIdx = body.indexOf("if (panelDismissed)");
    const scanReadIdx = body.indexOf("await scanRead(true, opts)");

    expect(hiddenIdx).toBeGreaterThan(0);
    expect(dismissedIdx).toBeGreaterThan(0);
    expect(scanReadIdx).toBeGreaterThan(0);
    expect(hiddenIdx).toBeLessThan(scanReadIdx);
    expect(dismissedIdx).toBeLessThan(scanReadIdx);
  });
});
