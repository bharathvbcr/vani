// Tests for the cross-world attachShadow bridge (pre-Safari 26), shared shadow-root traversal,
// data-vani-ui exclusion, shadow-DOM combobox isolation, and shadow-piercing submit confirmation.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { installShadowBridge } from "../src/shadow-bridge";
import { collectShadowRoots, querySelectorAllDeep, shadowRootOf } from "../src/domwidget";
import { scanForm } from "../src/extract";
import { fillRef } from "../src/fill";
import { confirmationFromMutations, hasConfirmationInDom, observeSubmitConfirmation, waitForSubmitConfirmation } from "../src/submit";
import { FDocument, FElement, type FNode, installGlobals, restoreGlobals } from "./wddom";

beforeAll(() => { installGlobals(); });
afterAll(() => { restoreGlobals(); });

/** Minimal EventTarget-backed ShadowRoot for testing open and closed shadow roots. */
class TestShadowRoot {
  nodeType = 11;
  childNodes: FNode[] = [];
  constructor(public host: EventedElement, public mode: "open" | "closed") {}
  get ownerDocument(): EventedDocument { return this.host.ownerDocument; }
  get children(): EventedElement[] {
    return this.childNodes.filter((n): n is EventedElement => n instanceof EventedElement);
  }
  append(...kids: FNode[]): void {
    for (const k of kids) {
      if (k instanceof EventedElement) {
        k.parentNode = null;
        bindRoot(k, this);
      } else {
        (k as { parentNode: unknown }).parentNode = this;
      }
      this.childNodes.push(k);
    }
  }
  querySelectorAll(sel: string): EventedElement[] {
    const out: EventedElement[] = [];
    for (const c of this.children) {
      if (c.matches(sel)) out.push(c);
      out.push(...c.querySelectorAll(sel));
    }
    return out;
  }
  getElementById(id: string): EventedElement | null {
    return this.querySelectorAll("[id]").find(e => e.getAttribute("id") === id) ?? null;
  }
}

type EvHandler = (ev: Event) => void;

class SimpleCustomEvent {
  type: string;
  detail: unknown;
  target: unknown = null;
  stopped = false;
  constructor(type: string, init?: { detail?: unknown }) {
    this.type = type;
    this.detail = init?.detail;
  }
  stopImmediatePropagation(): void { this.stopped = true; }
}

class EventedDocument extends FDocument {
  private capListeners = new Map<string, Set<EvHandler>>();
  declare defaultView: Record<string, unknown>;

  constructor() {
    super();
    this.defaultView = {
      ...(this.defaultView ?? {}),
      CustomEvent: SimpleCustomEvent,
      getComputedStyle: (el: FElement) => el.css,
    };
  }

  override el(tag: string, attrs: Record<string, string> = {}, ...kids: Array<FNode | string>): EventedElement {
    const e = new EventedElement(this, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    e.append(...kids);
    return e;
  }

  addEventListener(type: string, fn: EvHandler, capture?: boolean): void {
    if (!capture) return;
    let set = this.capListeners.get(type);
    if (!set) { set = new Set(); this.capListeners.set(type, set); }
    set.add(fn);
  }

  removeEventListener(type: string, fn: EvHandler, capture?: boolean): void {
    if (!capture) return;
    this.capListeners.get(type)?.delete(fn);
  }

  dispatchCapture(ev: SimpleCustomEvent, target: unknown): void {
    ev.target = target;
    const list = Array.from(this.capListeners.get(ev.type) ?? []);
    for (const fn of list) {
      if (ev.stopped) break;
      fn(ev as unknown as Event);
    }
  }

  dispatchEvent(ev: Event): boolean {
    this.dispatchCapture(ev as unknown as SimpleCustomEvent, this);
    return true;
  }
}

class EventedElement extends FElement {
  declare ownerDocument: EventedDocument;
  private ownListeners = new Map<string, Set<EvHandler>>();
  shadowRoot: TestShadowRoot | null = null;
  private hasShadow = false;
  renderedRects = true;

  getClientRects(): unknown[] {
    return this.renderedRects ? [{ width: 100, height: 24 }] : [];
  }

  attachShadow(init: ShadowRootInit): ShadowRoot {
    if (!init || (init.mode !== "open" && init.mode !== "closed")) {
      throw new TypeError("Failed to execute 'attachShadow' on 'Element': invalid mode.");
    }
    if (this.hasShadow) {
      throw new Error("DOMException: Shadow root cannot be created on a host which already hosts a shadow tree.");
    }
    if (this.localName === "input") {
      throw new Error("DOMException: This element does not support attachShadow.");
    }
    this.hasShadow = true;
    const sr = new TestShadowRoot(this, init.mode);
    if (init.mode === "open") this.shadowRoot = sr;
    return sr as unknown as ShadowRoot;
  }

  addEventListener(type: string, fn: EvHandler): void {
    let set = this.ownListeners.get(type);
    if (!set) { set = new Set(); this.ownListeners.set(type, set); }
    set.add(fn);
  }

  removeEventListener(type: string, fn: EvHandler): void {
    this.ownListeners.get(type)?.delete(fn);
  }

  dispatchEvent(ev: Event): boolean {
    const cev = ev as unknown as SimpleCustomEvent;
    cev.target = this;
    this.ownerDocument.dispatchCapture(cev, this);
    if (!cev.stopped) {
      for (const fn of Array.from(this.ownListeners.get(cev.type) ?? [])) {
        if (cev.stopped) break;
        fn(ev);
      }
    }
    return true;
  }
}

function bindRoot(el: EventedElement, sr: TestShadowRoot): void {
  Object.defineProperty(el, "getRootNode", { value: () => sr, configurable: true });
  Object.defineProperty(el, "isConnected", { get: () => sr.host.isConnected, configurable: true });
  for (const c of el.children) bindRoot(c as EventedElement, sr);
}

/** Run `fn` with chrome.dom and browser.dom temporarily replaced. */
function withNativeDomApi<T>(
  api: ((el: HTMLElement) => ShadowRoot | null) | undefined,
  fn: () => T,
): T {
  const g = globalThis as Record<string, unknown>;
  const savedChrome = g.chrome;
  const savedBrowser = g.browser;
  g.chrome = api ? { dom: { openOrClosedShadowRoot: api } } : {};
  g.browser = undefined;
  try {
    return fn();
  } finally {
    g.chrome = savedChrome;
    g.browser = savedBrowser;
  }
}

describe("MAIN-world attachShadow bridge (pre-Safari 26)", () => {
  test("captures script-created closed shadow roots when dom.openOrClosedShadowRoot is absent and preserves native attachShadow semantics", () => {
    const doc = new EventedDocument();
    const origDesc = Object.getOwnPropertyDescriptor(EventedElement.prototype, "attachShadow")!;
    const globalKeysBefore = new Set(Object.keys(globalThis));

    const bridge = installShadowBridge(
      doc as unknown as Document,
      EventedElement.prototype as unknown as typeof Element.prototype,
      SimpleCustomEvent as unknown as typeof CustomEvent,
    );
    expect(bridge.installed).toBe(true);

    try {
      // Descriptor, name, length, and global non-leakage invariants
      const wrappedDesc = Object.getOwnPropertyDescriptor(EventedElement.prototype, "attachShadow")!;
      expect(wrappedDesc.configurable).toBe(origDesc.configurable);
      expect(wrappedDesc.writable).toBe(origDesc.writable);
      expect(wrappedDesc.enumerable).toBe(origDesc.enumerable);
      expect(wrappedDesc.value.name).toBe("attachShadow");
      expect(wrappedDesc.value.length).toBe(1);
      expect(Object.keys(globalThis).filter(k => !globalKeysBefore.has(k))).toEqual([]);

      // Native error behavior preserved (invalid mode, unsupported tag, duplicate attachShadow)
      const host = doc.el("x-closed-field");
      const badInput = doc.el("input");
      expect(() => badInput.attachShadow({ mode: "closed" })).toThrow("does not support attachShadow");
      expect(() => host.attachShadow({ mode: "invalid" as "closed" })).toThrow("invalid mode");

      const closedRoot = host.attachShadow({ mode: "closed" }) as unknown as TestShadowRoot;
      expect(closedRoot.mode).toBe("closed");
      expect(host.shadowRoot).toBeNull(); // still closed to page scripts
      expect(() => host.attachShadow({ mode: "closed" })).toThrow("already hosts a shadow tree");

      const inp = doc.el("input", { type: "text", "aria-label": "Preferred Name" });
      closedRoot.append(inp);
      doc.body.append(host);

      // Without dom.openOrClosedShadowRoot, shadowRootOf and scanForm discover the closed shadow root via bridge
      withNativeDomApi(undefined, () => {
        expect(shadowRootOf(host as unknown as Element)).toBe(closedRoot as unknown as ShadowRoot);
        const refs = scanForm(doc as unknown as Document).refs;
        expect(refs.length).toBe(1);
        expect(refs[0]!.info.label).toBe("Preferred Name");
      });
    } finally {
      bridge.teardown();
    }
  });

  test("skips Vani's data-vani-ui host in both the attachShadow shim and shadowRootOf / scanForm", () => {
    const doc = new EventedDocument();
    const bridge = installShadowBridge(
      doc as unknown as Document,
      EventedElement.prototype as unknown as typeof Element.prototype,
      SimpleCustomEvent as unknown as typeof CustomEvent,
    );
    try {
      const vaniHost = doc.el("div", { "data-vani-ui": "" });
      const vaniRoot = vaniHost.attachShadow({ mode: "closed" }) as unknown as TestShadowRoot;
      vaniRoot.append(doc.el("input", { type: "text", "aria-label": "Vani Internal Input" }));
      vaniRoot.append(doc.el("div", { role: "status" }, "Thank you for your application!"));
      doc.body.append(vaniHost);

      const pageHost = doc.el("x-ats-form");
      const pageRoot = pageHost.attachShadow({ mode: "closed" }) as unknown as TestShadowRoot;
      pageRoot.append(doc.el("input", { type: "email", "aria-label": "Work Email" }));
      doc.body.append(pageHost);

      withNativeDomApi(undefined, () => {
        expect(shadowRootOf(vaniHost as unknown as Element)).toBeNull();
        expect(shadowRootOf(pageHost as unknown as Element)).toBe(pageRoot as unknown as ShadowRoot);
        const refs = scanForm(doc as unknown as Document).refs;
        expect(refs.map(r => r.info.label)).toEqual(["Work Email"]);
        expect(hasConfirmationInDom(doc as unknown as Document)).toBe(false);
      });

      // Even when native openOrClosedShadowRoot is present, data-vani-ui is still excluded
      withNativeDomApi(el => (el === (vaniHost as unknown as HTMLElement) ? vaniRoot as unknown as ShadowRoot : null), () => {
        expect(shadowRootOf(vaniHost as unknown as Element)).toBeNull();
        expect(hasConfirmationInDom(doc as unknown as Document)).toBe(false);
      });
    } finally {
      bridge.teardown();
    }
  });

  test("negative: ignores spoofed query events without the per-page token and rejects second handshake attempts", () => {
    const doc = new EventedDocument();
    const bridge = installShadowBridge(
      doc as unknown as Document,
      EventedElement.prototype as unknown as typeof Element.prototype,
      SimpleCustomEvent as unknown as typeof CustomEvent,
    );
    try {
      const host = doc.el("x-secret-form");
      const closedRoot = host.attachShadow({ mode: "closed" }) as unknown as TestShadowRoot;
      doc.body.append(host);

      // Legitimate handshake happens via shadowRootOf
      withNativeDomApi(undefined, () => {
        expect(shadowRootOf(host as unknown as Element)).toBe(closedRoot as unknown as ShadowRoot);
      });

      // Attacker tries to re-handshake with a chosen token -> must be ignored (no ack)
      const attackerToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
      let attackerAcked = false;
      doc.addEventListener("vani:sr:ack:" + attackerToken, () => { attackerAcked = true; }, true);
      doc.dispatchEvent(new SimpleCustomEvent("vani:sr:init", { detail: attackerToken }) as unknown as Event);
      expect(attackerAcked).toBe(false);

      // Attacker dispatches spoofed query event with attacker token or missing token -> must not receive root
      let leaked: unknown = null;
      host.addEventListener("vani:sr:r:" + attackerToken, ev => { leaked = (ev as CustomEvent).detail; });
      host.dispatchEvent(new SimpleCustomEvent("vani:sr:q:" + attackerToken, { detail: attackerToken }) as unknown as Event);
      host.dispatchEvent(new SimpleCustomEvent("vani:sr:q:" + attackerToken, { detail: null }) as unknown as Event);
      expect(leaked).toBeNull();
    } finally {
      bridge.teardown();
    }
  });

  test("falls back safely to open shadowRoot and dom.openOrClosedShadowRoot when bridge is absent or blocked", () => {
    const doc = new EventedDocument(); // no installShadowBridge -> simulates CSP/sandboxed iframe blocking MAIN-world hook
    const openHost = doc.el("x-open");
    const openRoot = openHost.attachShadow({ mode: "open" }) as unknown as TestShadowRoot;
    openRoot.append(doc.el("input", { type: "text", "aria-label": "Open Field" }));

    const closedHost = doc.el("x-closed");
    const closedRoot = closedHost.attachShadow({ mode: "closed" }) as unknown as TestShadowRoot;
    closedRoot.append(doc.el("input", { type: "text", "aria-label": "Closed Field" }));
    doc.body.append(openHost, closedHost);

    // Without native API and without bridge: degrades safely to open shadow root only
    withNativeDomApi(undefined, () => {
      expect(shadowRootOf(openHost as unknown as Element)).toBe(openRoot as unknown as ShadowRoot);
      expect(shadowRootOf(closedHost as unknown as Element)).toBeNull();
      expect(scanForm(doc as unknown as Document).refs.map(r => r.info.label)).toEqual(["Open Field"]);
    });

    // With native dom.openOrClosedShadowRoot (Chrome / Safari 26+): discovers both open and closed roots
    withNativeDomApi(el => (el === (closedHost as unknown as HTMLElement) ? closedRoot as unknown as ShadowRoot : null), () => {
      expect(shadowRootOf(closedHost as unknown as Element)).toBe(closedRoot as unknown as ShadowRoot);
      expect(scanForm(doc as unknown as Document).refs.map(r => r.info.label)).toEqual(["Open Field", "Closed Field"]);
    });
  });
});

describe("shadow-DOM combobox isolation (fill.ts watchList & foreignList)", () => {
  test("ignores pre-existing options in shadow root and refuses a foreign combobox's list inside a shadow root", async () => {
    const doc = new EventedDocument();
    const host = doc.el("x-combo-panel");
    const sr = host.attachShadow({ mode: "open" }) as unknown as TestShadowRoot;

    // Sibling combobox A already open inside the shadow root with aria-expanded="true" and aria-controls="sr-list-a"
    const otherTrigger = doc.el("button", {
      type: "button",
      role: "combobox",
      "aria-haspopup": "listbox",
      "aria-expanded": "true",
      "aria-controls": "sr-list-a",
      "aria-label": "Country",
    }, "Select");
    const listA = doc.el("div", { id: "sr-list-a", role: "listbox" });
    const preExistingOpt = doc.el("div", { role: "option" }, "Canada");
    listA.append(preExistingOpt);

    // Target combobox B inside the same shadow root: never sets aria-expanded="true", has no aria-controls,
    // and clicking it does NOT open its own list (only listA's late option "United States" appears).
    const targetTrigger = doc.el("button", {
      type: "button",
      "aria-haspopup": "listbox",
      "aria-expanded": "false",
      "aria-label": "Work Authorization",
    }, "Select");

    let clicked = "";
    const lateForeignOpt = doc.el("div", { role: "option" }, "United States");
    lateForeignOpt.renderedRects = false;
    lateForeignOpt.addEventListener("click", () => { clicked = "United States"; });
    listA.append(lateForeignOpt);

    // Clicking targetTrigger reveals a late option inside otherTrigger's controlled listbox
    targetTrigger.addEventListener("click", () => {
      lateForeignOpt.renderedRects = true;
    });

    sr.append(otherTrigger, listA, targetTrigger);
    doc.body.append(host);

    const refs = scanForm(doc as unknown as Document).refs;
    const targetRef = refs.find(r => r.info.label === "Work Authorization");
    expect(targetRef).toBeDefined();

    // fillRef must NOT adopt either preExistingOpt ("Canada") or lateForeignOpt ("United States") from otherTrigger!
    const match = {
      answer: { key: "work authorization", kind: "select" as const, values: ["United States"], labels: ["Work Authorization"], uses: 1, updated: 0 },
      via: "label" as const,
      score: 1,
      review: false,
    };
    const outcome = await fillRef(targetRef!, match);
    expect(outcome.filled).toBe(false);
    expect(clicked).toBe("");
  });
});

describe("shadow-piercing submit confirmation (submit.ts)", () => {
  test("detects confirmation text and live regions inside open and closed shadow roots", () => {
    const doc = new EventedDocument();
    const bridge = installShadowBridge(
      doc as unknown as Document,
      EventedElement.prototype as unknown as typeof Element.prototype,
      SimpleCustomEvent as unknown as typeof CustomEvent,
    );
    try {
      const host = doc.el("x-confirm-banner");
      const closedRoot = host.attachShadow({ mode: "closed" }) as unknown as TestShadowRoot;
      closedRoot.append(doc.el("div", { role: "status" }, "Thank you for your application!"));
      doc.body.append(host);

      withNativeDomApi(undefined, () => {
        expect(collectShadowRoots(doc as unknown as Document).length).toBe(1);
        expect(querySelectorAllDeep(doc as unknown as Document, '[role="status"]').length).toBe(1);
        expect(hasConfirmationInDom(doc as unknown as Document)).toBe(true);
      });
    } finally {
      bridge.teardown();
    }
  });

  test("rejects confirmation inside a hidden shadow host (hidden, display:none, aria-hidden)", () => {
    for (const hide of [
      (h: EventedElement) => { h.setAttribute("hidden", ""); },
      (h: EventedElement) => { h.css.display = "none"; },
      (h: EventedElement) => { h.setAttribute("aria-hidden", "true"); },
    ]) {
      const doc = new EventedDocument();
      const host = doc.el("x-hidden-banner");
      hide(host);
      const sr = host.attachShadow({ mode: "open" }) as unknown as TestShadowRoot;
      const msg = doc.el("div", { role: "status" }, "Your application has been submitted.");
      sr.append(msg);
      doc.body.append(host);

      expect(hasConfirmationInDom(doc as unknown as Document)).toBe(false);
      // Mutation record targeting the child inside the hidden shadow host must also be rejected
      expect(confirmationFromMutations([{
        type: "childList",
        target: sr as unknown as Node,
        addedNodes: [msg as unknown as Node] as unknown as NodeList,
      } as unknown as MutationRecord])).toBe(false);
    }
  });

  test("observeSubmitConfirmation and waitForSubmitConfirmation observe shadow roots for post-click confirmation mutations", async () => {
    const doc = new EventedDocument();
    const host = doc.el("x-async-confirm");
    const sr = host.attachShadow({ mode: "open" }) as unknown as TestShadowRoot;
    doc.body.append(host);

    const callbacks = new Map<Node, (records?: MutationRecord[]) => void>();
    class ShadowMO {
      private cb: (records?: MutationRecord[]) => void;
      constructor(cb: (records?: MutationRecord[]) => void) { this.cb = cb; }
      observe(target: Node): void { callbacks.set(target, this.cb); }
      disconnect(): void {}
      takeRecords(): MutationRecord[] { return []; }
    }

    const obs = observeSubmitConfirmation({
      docs: [doc as unknown as Document],
      startHref: "https://jobs.example.com/apply",
      href: () => "https://jobs.example.com/apply",
      timeoutMs: 400,
      pollMs: 0, // force mutation-only confirmation (no polling)
      MutationObserver: ShadowMO as unknown as typeof MutationObserver,
    });

    // Observer must be attached to both doc.body AND the shadow root
    expect(callbacks.has(sr as unknown as Node)).toBe(true);

    const waitP = obs.wait();
    const banner = doc.el("p", {}, "We have received your application.");
    sr.append(banner);
    callbacks.get(sr as unknown as Node)?.([{
      type: "childList",
      target: sr as unknown as Node,
      addedNodes: [banner as unknown as Node] as unknown as NodeList,
    } as unknown as MutationRecord]);

    const res = await waitP;
    expect(res).toEqual({ confirmed: true, via: "mutation" });

    // Also verify post-redirect waitForSubmitConfirmation attaches to shadow roots
    const postDoc = new EventedDocument();
    const postHost = postDoc.el("x-post-confirm");
    const postSr = postHost.attachShadow({ mode: "open" }) as unknown as TestShadowRoot;
    postDoc.body.append(postHost);
    const postCallbacks = new Map<Node, () => void>();
    class PostMO {
      private cb: () => void;
      constructor(cb: () => void) { this.cb = cb; }
      observe(target: Node): void { postCallbacks.set(target, this.cb); }
      disconnect(): void {}
    }

    const postP = waitForSubmitConfirmation({
      doc: postDoc as unknown as Document,
      href: () => "https://jobs.example.com/apply",
      timeoutMs: 400,
      pollMs: 0,
      MutationObserver: PostMO as unknown as typeof MutationObserver,
    });
    expect(postCallbacks.has(postSr as unknown as Node)).toBe(true);
    postSr.append(postDoc.el("div", {}, "Thank you for applying! Your application was received."));
    postCallbacks.get(postSr as unknown as Node)?.();
    const postRes = await postP;
    expect(postRes).toEqual({ confirmed: true, via: "mutation" });
  });
});
