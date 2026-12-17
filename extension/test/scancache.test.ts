// Unit tests for targeted scanForm traversal and shared mutation-invalidated ScanCoordinator.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { asFillPass, forgetFill, recordFill, scanForm } from "../src/extract";
import { SCAN_INVALIDATE_ATTRS, createScanCoordinator, getScanCoordinator } from "../src/scancache";
import { createTracker } from "../src/tracker";
import { emptyBank } from "../src/types";
import { FDocument, FElement, FEvent, FInput, installGlobals, restoreGlobals } from "./wddom";

/** Minimal open ShadowRoot for wddom.ts tests (nodeType 11, host, children, querySelectorAll, getElementById). */
class FShadowRoot {
  nodeType = 11;
  isConnected = true;
  childNodes: FElement[] = [];
  private ls = new Map<string, Array<(e: Event) => void>>();
  constructor(public host: FElement, public ownerDocument: FDocument) {}
  get parentNode(): FElement { return this.host; }
  get children(): FElement[] { return this.childNodes; }
  append(...kids: FElement[]): void {
    for (const k of kids) {
      k.parentNode = this as unknown as FElement;
      k.getRootNode = () => this as unknown as FDocument;
      this.childNodes.push(k);
    }
  }
  querySelectorAll(sel: string): FElement[] {
    const out: FElement[] = [];
    for (const c of this.children) {
      if (c.matches(sel)) out.push(c);
      out.push(...c.querySelectorAll(sel));
    }
    return out;
  }
  querySelector(sel: string): FElement | null { return this.querySelectorAll(sel)[0] ?? null; }
  getElementById(id: string): FElement | null {
    return this.querySelectorAll("[id]").find(e => e.getAttribute("id") === id) ?? null;
  }
  addEventListener(type: string, fn: (e: Event) => void): void {
    this.ls.set(type, [...(this.ls.get(type) ?? []), fn]);
  }
  removeEventListener(type: string, fn: (e: Event) => void): void {
    this.ls.set(type, (this.ls.get(type) ?? []).filter(f => f !== fn));
  }
}

function attachOpenShadow(host: FElement, ...kids: FElement[]): FShadowRoot {
  const sr = new FShadowRoot(host, host.ownerDocument);
  const tagSubtree = (el: FElement): void => {
    el.getRootNode = () => sr as unknown as FDocument;
    for (const c of el.children) tagSubtree(c);
  };
  for (const k of kids) {
    sr.append(k);
    tagSubtree(k);
  }
  (host as unknown as { shadowRoot: FShadowRoot }).shadowRoot = sr;
  return sr;
}

/** Controllable MutationObserver recording all observed targets and letting tests deliver MutationRecords. */
class TestMO {
  static instances: TestMO[] = [];
  target: unknown = null;
  options: MutationObserverInit | null = null;
  disconnected = false;
  pending: MutationRecord[] = [];
  constructor(private cb: (records: MutationRecord[]) => void) {
    TestMO.instances.push(this);
  }
  observe(target: unknown, options?: MutationObserverInit): void {
    this.target = target;
    this.options = options ?? null;
    this.disconnected = false;
  }
  disconnect(): void {
    this.disconnected = true;
    this.pending = [];
  }
  takeRecords(): MutationRecord[] {
    const out = this.pending;
    this.pending = [];
    return out;
  }
  deliver(records: Partial<MutationRecord>[]): void {
    if (this.disconnected) return;
    this.cb(records as MutationRecord[]);
  }
  static forTarget(target: unknown): TestMO[] {
    return TestMO.instances.filter(m => !m.disconnected && m.target === target);
  }
  static reset(): void {
    TestMO.instances = [];
  }
}

function makeLabeledInput(doc: FDocument, id: string, label: string, value = ""): FInput {
  const wrap = doc.el("div", { class: "field" });
  const lbl = doc.el("label", { for: id }, label);
  const inp = doc.el("input", { id, type: "text", name: id }) as FInput;
  if (value) inp.value = value;
  wrap.append(lbl, inp);
  doc.body.append(wrap);
  return inp;
}

describe("targeted scanForm traversal and 50,000-node completeness", () => {
  beforeAll(() => { installGlobals(); });
  afterAll(() => { restoreGlobals(); });

  test("finds all 49 controls on a 50,000-node page with nodesCapped: false", () => {
    const doc = new FDocument();
    // Place 40 controls before 50,000 non-control nodes, and 9 trailing controls after them.
    for (let i = 1; i <= 40; i++) {
      makeLabeledInput(doc, `early-${i}`, `Early Field ${i}`);
    }
    const filler = doc.el("div", { class: "filler" });
    for (let i = 0; i < 50_000; i++) {
      filler.childNodes.push(new FElement(doc, "span"));
    }
    filler.parentNode = doc.body;
    doc.body.childNodes.push(filler);
    for (let i = 41; i <= 49; i++) {
      makeLabeledInput(doc, `trailing-${i}`, `Trailing Field ${i}`);
    }

    const scan = scanForm(doc as unknown as Document);
    expect(scan.refs.length).toBe(49);
    expect(scan.nodesCapped).toBe(false);
    expect(scan.capped).toBe(false);
    expect(scan.refs[0]!.info.label).toBe("Early Field 1");
    expect(scan.refs[48]!.info.label).toBe("Trailing Field 49");
  });

  test("preserves exact document order across light DOM, open shadow roots, and same-origin iframes", () => {
    const doc = new FDocument();
    makeLabeledInput(doc, "f1", "Field 1 Light");

    const host = doc.el("x-widget", {});
    const shWrap = doc.el("div", {});
    const shInput = doc.el("input", { id: "f2", type: "text", name: "f2", "aria-label": "Field 2 Shadow" }) as FInput;
    shWrap.append(shInput);
    attachOpenShadow(host, shWrap);
    doc.body.append(host);

    makeLabeledInput(doc, "f3", "Field 3 Light");

    const iframeDoc = new FDocument();
    makeLabeledInput(iframeDoc, "f4", "Field 4 Iframe");
    const iframe = doc.el("iframe", {});
    (iframe as unknown as { contentDocument: FDocument }).contentDocument = iframeDoc;
    doc.body.append(iframe);

    makeLabeledInput(doc, "f5", "Field 5 Light");

    const scan = scanForm(doc as unknown as Document);
    expect(scan.refs.map(r => r.info.label)).toEqual([
      "Field 1 Light",
      "Field 2 Shadow",
      "Field 3 Light",
      "Field 4 Iframe",
      "Field 5 Light",
    ]);
    expect(scan.roots.length).toBe(3); // doc, shadowRoot, iframeDoc
  });
});

describe("shared ScanCoordinator caching, invalidation, shadow-host tracking, and observer sharing", () => {
  beforeEach(() => {
    installGlobals();
    (globalThis as Record<string, unknown>).MutationObserver = TestMO;
    TestMO.reset();
  });

  afterAll(() => {
    restoreGlobals();
  });

  test("caches repeated scans per strict mode and supports { fresh: true } bypass", () => {
    TestMO.reset();
    const doc = new FDocument();
    makeLabeledInput(doc, "name", "Full Name", "Ada");
    let qsaCount = 0;
    const origQsa = doc.querySelectorAll.bind(doc);
    doc.querySelectorAll = (sel: string) => { qsaCount++; return origQsa(sel); };

    const coord = createScanCoordinator(doc as unknown as Document);
    const s1 = coord.scan();
    const afterFirst = qsaCount;
    const s2 = coord.scan(); // cache hit (loose)
    expect(qsaCount).toBe(afterFirst);
    expect(s2.refs.length).toBe(1);
    expect(coord.stats()).toEqual({ hits: 1, misses: 1, invalidations: 0 });

    // Strict mode caches independently from loose mode.
    const strict1 = coord.scan({ strict: true });
    const afterStrict1 = qsaCount;
    expect(afterStrict1).toBeGreaterThan(afterFirst);
    const strict2 = coord.scan({ strict: true });
    expect(qsaCount).toBe(afterStrict1);
    expect(strict1.refs.length).toBe(1);
    expect(strict2.refs.length).toBe(1);
    expect(coord.stats()).toEqual({ hits: 2, misses: 2, invalidations: 0 });

    // { fresh: true } forces a live rescan.
    coord.scan({ fresh: true });
    expect(qsaCount).toBeGreaterThan(afterStrict1);
    expect(coord.stats().misses).toBe(3);

    coord.dispose();
  });

  test("invalidates cache on added, removed, disabled, hidden (class/style), input/change, iframe load, and fill writes", async () => {
    TestMO.reset();
    const doc = new FDocument();
    const inp = makeLabeledInput(doc, "email", "Email", "ada@example.invalid");
    const coord = createScanCoordinator(doc as unknown as Document);

    const expectMissAfter = (action: () => void, label: string) => {
      coord.scan(); // ensure warm cache
      const beforeMisses = coord.stats().misses;
      action();
      coord.scan();
      expect(coord.stats().misses, label).toBe(beforeMisses + 1);
    };

    const docMo = () => TestMO.forTarget(doc)[0]!;
    coord.scan();
    expect(docMo().options?.attributeFilter).toEqual([...SCAN_INVALIDATE_ATTRS]);

    // 1. Control added (childList)
    let addedInput: FInput | null = null;
    expectMissAfter(() => {
      addedInput = makeLabeledInput(doc, "phone", "Phone");
      docMo().deliver([{ type: "childList", addedNodes: [addedInput.parentElement!] as unknown as NodeList, removedNodes: [] as unknown as NodeList }]);
    }, "control added");
    expect(coord.scan().refs.length).toBe(2);

    // 2. Control removed (childList)
    expectMissAfter(() => {
      addedInput!.parentElement!.remove();
      docMo().deliver([{ type: "childList", addedNodes: [] as unknown as NodeList, removedNodes: [addedInput!.parentElement!] as unknown as NodeList }]);
    }, "control removed");
    expect(coord.scan().refs.length).toBe(1);

    // 3. Control disabled (attribute mutation)
    expectMissAfter(() => {
      inp.setAttribute("disabled", "");
      docMo().deliver([{ type: "attributes", attributeName: "disabled", target: inp as unknown as Node }]);
    }, "control disabled");
    expect(coord.scan().refs.length).toBe(0);

    // Re-enable for remaining checks
    inp.removeAttribute("disabled");
    docMo().deliver([{ type: "attributes", attributeName: "disabled", target: inp as unknown as Node }]);
    expect(coord.scan().refs.length).toBe(1);

    // 4. Hidden by class
    expectMissAfter(() => {
      inp.setAttribute("class", "hidden");
      docMo().deliver([{ type: "attributes", attributeName: "class", target: inp as unknown as Node }]);
    }, "hidden by class");

    // 5. Hidden by style
    expectMissAfter(() => {
      inp.css.display = "none";
      inp.setAttribute("style", "display:none");
      docMo().deliver([{ type: "attributes", attributeName: "style", target: inp as unknown as Node }]);
    }, "hidden by style");
    expect(coord.scan().refs.length).toBe(0);

    // Restore visibility
    delete inp.css.display;
    inp.removeAttribute("style");
    docMo().deliver([{ type: "attributes", attributeName: "style", target: inp as unknown as Node }]);
    expect(coord.scan().refs.length).toBe(1);

    // 6. Edited via input event
    expectMissAfter(() => {
      inp.value = "grace@example.invalid";
      doc.dispatch(inp, new FEvent("input", { bubbles: true }));
    }, "edited via input event");
    expect(coord.scan().refs[0]!.info.value).toEqual(["grace@example.invalid"]);

    // 7. Edited via change event
    expectMissAfter(() => {
      inp.value = "linus@example.invalid";
      doc.dispatch(inp, new FEvent("change", { bubbles: true }));
    }, "edited via change event");

    // 8. Programmatic fill write (recordFill / forgetFill / asFillPass)
    const ref = coord.scan().refs[0]!;
    expectMissAfter(() => {
      recordFill(ref, "email", false, false, ["linus@example.invalid"]);
    }, "recordFill");
    expectMissAfter(() => {
      forgetFill(ref);
    }, "forgetFill");
    const missesBeforePass = coord.stats().misses;
    await asFillPass(async () => { /* pass completes */ });
    coord.scan();
    expect(coord.stats().misses).toBe(missesBeforePass + 1);

    // 9. Frame load event
    expectMissAfter(() => {
      const iframe = doc.el("iframe", {});
      doc.body.append(iframe);
      doc.dispatch(iframe, new FEvent("load", { bubbles: false }));
    }, "iframe load");

    // 10. Disconnected element check (even without MO delivery)
    const beforeDisconnected = coord.stats().misses;
    inp.parentElement!.remove(); // sets isConnected = false
    coord.scan();
    expect(coord.stats().misses).toBe(beforeDisconnected + 1);

    coord.dispose();
  });

  test("refreshes info.value on cache hit when input.value changes silently without events", () => {
    TestMO.reset();
    const doc = new FDocument();
    const inp = makeLabeledInput(doc, "city", "City", "Boston");
    const coord = createScanCoordinator(doc as unknown as Document);

    const first = coord.scan();
    expect(first.refs[0]!.info.value).toEqual(["Boston"]);

    // Silent script mutation without input/change event or DOM mutation.
    inp.value = "Seattle";
    const second = coord.scan();
    expect(coord.stats().hits).toBe(1);
    expect(second.refs[0]!.info.value).toEqual(["Seattle"]);
    // Previous snapshot was not mutated in place.
    expect(first.refs[0]!.info.value).toEqual(["Boston"]);

    coord.dispose();
  });

  test("discovers new shadow hosts incrementally from MutationRecord.addedNodes", () => {
    TestMO.reset();
    const doc = new FDocument();
    makeLabeledInput(doc, "first", "First Name");
    const coord = createScanCoordinator(doc as unknown as Document);

    const initial = coord.scan();
    expect(initial.refs.map(r => r.info.label)).toEqual(["First Name"]);
    expect(coord.knownShadowHosts(doc as unknown as ParentNode)).toEqual([]);

    // Dynamically insert a custom element with an open shadowRoot after initial scan.
    const host = doc.el("x-extra-field", {});
    const shWrap = doc.el("div", {});
    const shInput = doc.el("input", { id: "dyn-sh", type: "text", name: "dyn-sh", "aria-label": "Dynamic Shadow Field" }) as FInput;
    shWrap.append(shInput);
    attachOpenShadow(host, shWrap);
    doc.body.append(host);

    const docMo = TestMO.forTarget(doc)[0]!;
    docMo.deliver([{ type: "childList", addedNodes: [host] as unknown as NodeList, removedNodes: [] as unknown as NodeList }]);

    expect(coord.knownShadowHosts(doc as unknown as ParentNode)).toEqual([host as unknown as Element]);

    const after = coord.scan();
    expect(after.refs.map(r => r.info.label)).toEqual(["First Name", "Dynamic Shadow Field"]);
    expect(coord.observedRoots()).toBe(2); // doc + newly discovered shadowRoot

    coord.dispose();
  });

  test("shares a single MutationObserver per root between tracker and ScanCoordinator", () => {
    TestMO.reset();
    const doc = new FDocument();
    doc.defaultView.location.href = "https://jobs.example.test/apply";
    doc.defaultView.location.hostname = "jobs.example.test";
    makeLabeledInput(doc, "f1", "First Name");
    makeLabeledInput(doc, "f2", "Last Name");
    makeLabeledInput(doc, "f3", "Email");

    const coord = getScanCoordinator(doc as unknown as Document);
    coord.acquire();
    const tracker = createTracker({
      doc: doc as unknown as Document,
      host: "jobs.example.test",
      getBank: async () => emptyBank(),
      send: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
    });

    // Both content-style loose scan and tracker strict snapshot run on the same doc.
    coord.scan();
    tracker.snapshot();
    // Back-to-back strict snapshot hits cache.
    tracker.snapshot();

    expect(TestMO.forTarget(doc).length).toBe(1);
    expect(tracker.observedRoots()).toBe(1);
    expect(coord.observedRoots()).toBe(1);
    expect(coord.stats().hits).toBeGreaterThanOrEqual(1);

    tracker.dispose();
    // Coordinator still alive because content consumer holds a reference.
    expect(TestMO.forTarget(doc).length).toBe(1);
    coord.release();
    // All observers disconnected once last consumer releases.
    expect(TestMO.forTarget(doc).length).toBe(0);
  });
});
