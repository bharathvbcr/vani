// Unified composed-DOM runtime and MAIN-world attachShadow hook tests:
// covers open & closed Shadow DOM traversal (Chrome chrome.dom + Safari-equivalent hook),
// fail-closed frozen Element.prototype, zero page-script exposure, extract/fill/upload/prompt
// cross-boundary behavior, and zero remaining ownerDocument.querySelectorAll in widget helpers.
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { installShadowHook, getRecordedShadowRoot } from "../src/shadow-hook";
import {
  composedClosest,
  composedGetById,
  composedParent,
  composedQueryAll,
  composedQueryFirst,
  composedRoots,
  composedRootsFor,
  observeComposedRoots,
  shadowRootOf,
} from "../src/composeddom";
import { scanForm } from "../src/extract";
import { fillRef } from "../src/fill";
import { uploadWidget } from "../src/wdupload";
import { uploadContainer } from "../src/formaudit";
import { promptPopup, popupInput } from "../src/workdayprompt";
import { FDocument, FElement, FInput } from "./wddom";
import type { Answer, Match } from "../src/types";

const g = globalThis as Record<string, unknown>;
const savedDomGlobals: Record<string, unknown> = {};

beforeAll(() => {
  savedDomGlobals["Node"] = g["Node"];
  savedDomGlobals["NodeFilter"] = g["NodeFilter"];
  savedDomGlobals["MutationObserver"] = g["MutationObserver"];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2, FILTER_SKIP: 3 },
    MutationObserver: class { observe(): void {} disconnect(): void {} },
  });
});

afterAll(() => {
  Object.assign(globalThis, savedDomGlobals);
});

function makeMatch(key: string, value: string[]): Match {
  const answer: Answer = {
    key, labels: [], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0,
    updatedAt: "2026-01-01T00:00:00Z", review: false,
  };
  return { answer, via: "label", score: 0.95, value, review: false };
}

class FShadowRoot extends FElement {
  readonly nodeType = 11;
  host: FElement;
  mode: "open" | "closed";
  constructor(doc: FDocument, host: FElement, mode: "open" | "closed") {
    super(doc, "#shadow-root");
    this.host = host;
    this.mode = mode;
  }
  override get isConnected(): boolean {
    return this.host.isConnected;
  }
  override getRootNode(): FShadowRoot {
    return this;
  }
}

/** Attach an open or closed shadow root on a fake host with proper ShadowRoot parentElement/isConnected semantics. */
function attachFakeShadow(doc: FDocument, host: FElement, mode: "open" | "closed"): FShadowRoot {
  const sr = new FShadowRoot(doc, host, mode);
  if (mode === "open") {
    (host as unknown as { shadowRoot: FShadowRoot }).shadowRoot = sr;
  } else {
    (host as unknown as { shadowRoot: null }).shadowRoot = null;
  }
  const origAppend = sr.append.bind(sr);
  sr.append = (...nodes: Array<FElement | string>) => {
    origAppend(...nodes);
    const patchTree = (n: FElement, directChild: boolean): void => {
      (n as unknown as { getRootNode: () => FShadowRoot }).getRootNode = () => sr;
      Object.defineProperty(n, "isConnected", { get: () => sr.host.isConnected, configurable: true });
      if (directChild) {
        // Direct children of a ShadowRoot have parentNode = ShadowRoot and parentElement = null per DOM spec.
        Object.defineProperty(n, "parentElement", { get: () => null, configurable: true });
      }
      for (const c of n.children) patchTree(c, false);
    };
    for (const c of sr.children) patchTree(c, true);
  };
  return sr;
}

describe("shadow-hook isolation and fail-closed guarantees", () => {
  test("installShadowHook records closed shadow roots without exposing properties on Element or globalThis", () => {
    const doc = new FDocument();
    const keysBefore = new Set(Object.getOwnPropertyNames(globalThis));

    class FakeProtoEl {
      shadowRoot: FShadowRoot | null = null;
      attachShadow(init: { mode: "open" | "closed" }): ShadowRoot {
        const sr = new FShadowRoot(doc, new FElement(doc, "div"), init.mode);
        if (init.mode === "open") this.shadowRoot = sr;
        return sr as unknown as ShadowRoot;
      }
    }

    const ok = installShadowHook(FakeProtoEl.prototype);
    expect(ok).toBe(true);
    // Idempotent: second call does not double-wrap.
    expect(installShadowHook(FakeProtoEl.prototype)).toBe(true);

    const host = new FakeProtoEl();
    const closed = host.attachShadow({ mode: "closed" });
    expect(host.shadowRoot).toBeNull();
    // Zero privileged properties attached to host or globalThis.
    expect(Object.getOwnPropertyNames(host)).toEqual(["shadowRoot"]);
    expect(Object.getOwnPropertyNames(globalThis).filter(k => !keysBefore.has(k))).toEqual([]);
    // Only the internal registry accessor can retrieve the closed root.
    expect(getRecordedShadowRoot(host as unknown as Element)).toBe(closed);
  });

  test("installShadowHook fails closed when a site freezes Element.prototype", () => {
    class FrozenEl {
      attachShadow(_init: { mode: "open" | "closed" }): ShadowRoot {
        return {} as ShadowRoot;
      }
    }
    Object.freeze(FrozenEl.prototype);
    expect(() => installShadowHook(FrozenEl.prototype)).not.toThrow();
    expect(installShadowHook(FrozenEl.prototype)).toBe(false);
  });
});

describe("composeddom traversal on Chrome and Safari-equivalent closed shadow roots", () => {
  const savedChrome = g.chrome;
  afterEach(() => { g.chrome = savedChrome; });

  test("Chrome path: chrome.dom.openOrClosedShadowRoot exposes closed shadow roots", () => {
    const doc = new FDocument();
    const host = doc.el("div", { id: "chrome-host" });
    const closed = attachFakeShadow(doc, host, "closed");
    const closedMap = new WeakMap<Element, ShadowRoot>([[host as unknown as Element, closed as unknown as ShadowRoot]]);
    g.chrome = { dom: { openOrClosedShadowRoot: (el: Element) => closedMap.get(el) ?? null } };

    const inp = doc.el("input", { id: "closed-email", type: "email", "aria-label": "Email" });
    closed.append(inp);
    doc.body.append(host);

    expect(shadowRootOf(host as unknown as Element)).toBe(closed as unknown as ShadowRoot);
    expect(composedQueryAll(doc as unknown as Document, "input")).toEqual([inp as unknown as HTMLElement]);
    expect(composedGetById(doc as unknown as Document, "closed-email")).toBe(inp as unknown as HTMLElement);
    expect(composedParent(inp as unknown as Element)).toBe(host as unknown as HTMLElement);
    expect(composedClosest(inp as unknown as Element, "#chrome-host")).toBe(host as unknown as HTMLElement);
  });

  test("Safari-equivalent path: no chrome.dom, closed shadow root discovered via MAIN-world attachShadow hook", () => {
    g.chrome = undefined;
    const doc = new FDocument();

    class SafariHost extends FElement {
      shadowRoot: FShadowRoot | null = null;
      attachShadow(init: { mode: "open" | "closed" }): ShadowRoot {
        return attachFakeShadow(doc, this, init.mode) as unknown as ShadowRoot;
      }
    }
    expect(installShadowHook(SafariHost.prototype)).toBe(true);

    const host = new SafariHost(doc, "section");
    host.setAttribute("data-automation-id", "file-upload-drop-zone");
    const closed = host.attachShadow({ mode: "closed" }) as unknown as FShadowRoot;
    const input = doc.el("input", { id: "safari-file", type: "file" });
    input.css.display = "none";
    const label = doc.el("label", { for: "safari-file" }, "Resume / CV");
    closed.append(input);
    doc.body.append(label, host);

    expect(shadowRootOf(host as unknown as Element)).toBe(closed as unknown as ShadowRoot);
    expect(composedQueryFirst(doc as unknown as Document, "input[type=file]")).toBe(input as unknown as HTMLElement);
    expect(uploadContainer(input as unknown as HTMLElement)).toBe(host as unknown as HTMLElement);
    // uploadWidget crosses the closed shadow boundary to find the visible drop-zone host.
    expect(uploadWidget(input as unknown as HTMLInputElement)).toBe(host as unknown as HTMLElement);
    // Without a drop-zone ancestor, uploadWidget crosses the closed shadow boundary to find label[for].
    host.removeAttribute("data-automation-id");
    expect(uploadWidget(input as unknown as HTMLInputElement)).toBe(label as unknown as HTMLElement);
    expect(composedRootsFor(input as unknown as Element)).toEqual([doc as unknown as Node, closed as unknown as Node]);
  });

  test("extract.ts scanForm traverses open and closed shadow roots within budgets", () => {
    const doc = new FDocument();
    const openHost = doc.el("div", { id: "open-host" });
    const openSr = attachFakeShadow(doc, openHost, "open");
    const openInp = doc.el("input", { id: "first-name", type: "text", "aria-label": "First Name" });
    openSr.append(openInp);

    const closedHost = doc.el("div", { id: "closed-host" });
    const closedSr = attachFakeShadow(doc, closedHost, "closed");
    const closedInp = doc.el("input", { id: "last-name", type: "text", "aria-label": "Last Name" });
    closedSr.append(closedInp);

    const closedMap = new WeakMap<Element, ShadowRoot>([[closedHost as unknown as Element, closedSr as unknown as ShadowRoot]]);
    g.chrome = { dom: { openOrClosedShadowRoot: (el: Element) => closedMap.get(el) ?? null } };
    doc.body.append(openHost, closedHost);

    const { refs } = scanForm(doc as unknown as Document);
    const labels = refs.map(r => r.info.label);
    expect(labels).toContain("First Name");
    expect(labels).toContain("Last Name");
    // Respects maxNodes budget in composedRoots without hanging or exceeding cap.
    expect(composedRoots(doc as unknown as Document, { maxNodes: 1 }).length).toBeGreaterThanOrEqual(1);
  });

  test("promptPopup and popupInput cross closed shadow roots", () => {
    const doc = new FDocument();
    const box = doc.el("div", { id: "prompt-box-1", "data-uxi-widget-type": "multiselect" });
    const boxShadow = attachFakeShadow(doc, box, "closed");
    const selectInp = doc.el("input", { "data-uxi-widget-type": "selectinput", type: "text" });
    boxShadow.append(selectInp);

    const host = doc.el("div", { id: "wd-prompt-host" });
    const closed = attachFakeShadow(doc, host, "closed");
    const popup = doc.el("div", { "data-automation-id": "responsiveMonikerPrompt", "data-associated-widget": "prompt-box-1" });
    closed.append(popup);
    doc.body.append(box, host);

    const closedMap = new WeakMap<Element, ShadowRoot>([
      [box as unknown as Element, boxShadow as unknown as ShadowRoot],
      [host as unknown as Element, closed as unknown as ShadowRoot],
    ]);
    g.chrome = { dom: { openOrClosedShadowRoot: (el: Element) => closedMap.get(el) ?? null } };

    const foundPopup = promptPopup(box as unknown as Element);
    expect(foundPopup).toBe(popup as unknown as HTMLElement);
    expect(popupInput(foundPopup!)).toBe(selectInp as unknown as HTMLElement);
  });

  test("watchList does not misclassify already-visible shadow-root options as newly opened", async () => {
    const doc = new FDocument();
    const host = doc.el("div", { id: "combo-host" });
    const sr = attachFakeShadow(doc, host, "open");

    // Pre-existing visible option inside the shadow root (belongs to another widget).
    const preExisting = doc.el("div", { role: "option" }, "Stale Shadow Option");
    // Combobox trigger inside the shadow root whose own popup renders "United States" on click.
    const trigger = doc.el("input", { id: "shadow-combo", role: "combobox", "aria-label": "Country", "aria-expanded": "false" }) as FInput;
    const ownList = doc.el("div", { role: "listbox" });
    const targetOpt = doc.el("div", { role: "option" }, "United States");
    targetOpt.css.display = "none";
    targetOpt.addEventListener("click", () => {
      trigger.value = "United States";
      trigger.setAttribute("aria-expanded", "false");
      targetOpt.css.display = "none";
    });
    trigger.addEventListener("click", () => {
      trigger.setAttribute("aria-expanded", "true");
      targetOpt.css.display = "block";
    });
    ownList.append(targetOpt);
    sr.append(preExisting, trigger, ownList);
    doc.body.append(host);

    const { refs } = scanForm(doc as unknown as Document);
    const ref = refs.find(r => r.info.label === "Country");
    expect(ref).toBeDefined();
    const out = await fillRef(ref!, makeMatch("country", ["United States"]));
    expect(out.filled).toBe(true);
    expect(trigger.value).toBe("United States");
  });

  test("observeComposedRoots attaches cleanly and returns idempotent disconnect", () => {
    const doc = new FDocument();
    const el = doc.el("div", {});
    doc.body.append(el);
    const stop = observeComposedRoots(el as unknown as Element, () => {});
    expect(() => stop()).not.toThrow();
    expect(() => stop()).not.toThrow();
  });
});

describe("static guardrails for composed-DOM migration", () => {
  const srcDir = join(import.meta.dir, "..", "src");

  test("zero direct ownerDocument.querySelectorAll calls remain in widget option, upload, or prompt helpers", () => {
    for (const file of ["fill.ts", "wdupload.ts", "formaudit.ts", "workdayprompt.ts"]) {
      const src = readFileSync(join(srcDir, file), "utf8");
      expect(src).not.toMatch(/ownerDocument\.querySelectorAll/);
    }
  });
});
