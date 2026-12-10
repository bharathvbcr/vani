import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { activateModal, getActiveElement, getFocusableElements } from "../src/modal";

interface MockStyle {
  display?: string;
  visibility?: string;
}

class MockEvent {
  defaultPrevented = false;
  propagationStopped = false;
  key: string;
  shiftKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  metaKey: boolean;
  code: string;
  target: unknown;

  constructor(
    public type: string,
    init: {
      key?: string;
      shiftKey?: boolean;
      ctrlKey?: boolean;
      altKey?: boolean;
      metaKey?: boolean;
      code?: string;
      target?: unknown;
    } = {},
  ) {
    this.key = init.key ?? "";
    this.shiftKey = init.shiftKey ?? false;
    this.ctrlKey = init.ctrlKey ?? false;
    this.altKey = init.altKey ?? false;
    this.metaKey = init.metaKey ?? false;
    this.code = init.code ?? "";
    this.target = init.target ?? null;
  }

  preventDefault(): void {
    this.defaultPrevented = true;
  }

  stopPropagation(): void {
    this.propagationStopped = true;
  }
}

class MockWindow {
  private listeners = new Map<string, Array<{ fn: (e: MockEvent) => void; capture: boolean }>>();

  addEventListener(type: string, fn: (e: KeyboardEvent) => void, options?: boolean | AddEventListenerOptions): void {
    const capture = typeof options === "boolean" ? options : !!options?.capture;
    const list = this.listeners.get(type) ?? [];
    list.push({ fn: fn as unknown as (e: MockEvent) => void, capture });
    this.listeners.set(type, list);
  }

  removeEventListener(type: string, fn: (e: KeyboardEvent) => void, options?: boolean | EventListenerOptions): void {
    const capture = typeof options === "boolean" ? options : !!options?.capture;
    const list = this.listeners.get(type) ?? [];
    this.listeners.set(
      type,
      list.filter(entry => !(entry.fn === (fn as unknown as (e: MockEvent) => void) && entry.capture === capture)),
    );
  }

  dispatch(e: MockEvent): MockEvent {
    const list = [...(this.listeners.get(e.type) ?? [])];
    for (const entry of list) {
      entry.fn(e);
    }
    return e;
  }

  getComputedStyle(el: MockElement): MockStyle {
    return el.computedStyle;
  }
}

class MockDocument {
  activeElement: MockElement | null = null;
  defaultView: MockWindow;
  constructor(win = new MockWindow()) {
    this.defaultView = win;
  }
}

class MockShadowRoot {
  activeElement: MockElement | null = null;
}

class MockElement {
  children: MockElement[] = [];
  parentElement: MockElement | null = null;
  attrs = new Map<string, string>();
  hidden = false;
  disabled = false;
  inert = false;
  isConnected = true;
  rendered = true;
  computedStyle: MockStyle = { display: "block", visibility: "visible" };
  private clickListeners: Array<(e: MockEvent) => void> = [];
  focusCount = 0;

  constructor(
    public ownerDocument: MockDocument,
    public tagName: string,
    public id = "",
    public focusRoot: MockDocument | MockShadowRoot = ownerDocument,
  ) {
    this.tagName = tagName.toUpperCase();
  }

  get tabIndex(): number {
    const raw = this.attrs.get("tabindex");
    if (raw !== undefined) return Number(raw);
    return ["BUTTON", "INPUT", "SELECT", "TEXTAREA", "A", "AREA", "IFRAME"].includes(this.tagName) ? 0 : -1;
  }

  append(...nodes: MockElement[]): void {
    for (const node of nodes) {
      node.parentElement = this;
      this.children.push(node);
    }
  }

  contains(target: unknown): boolean {
    if (target === this) return true;
    for (const child of this.children) {
      if (child.contains(target)) return true;
    }
    return false;
  }

  hasAttribute(name: string): boolean {
    if (name === "hidden" && this.hidden) return true;
    if (name === "disabled" && this.disabled) return true;
    if (name === "inert" && this.inert) return true;
    return this.attrs.has(name);
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null;
  }

  setAttribute(name: string, value: string): void {
    this.attrs.set(name, value);
    if (name === "hidden") this.hidden = true;
    if (name === "disabled") this.disabled = true;
    if (name === "inert") this.inert = true;
  }

  removeAttribute(name: string): void {
    this.attrs.delete(name);
    if (name === "hidden") this.hidden = false;
    if (name === "disabled") this.disabled = false;
    if (name === "inert") this.inert = false;
  }

  closest(selector: string): MockElement | null {
    const checkHidden = selector.includes("[hidden]");
    const checkInert = selector.includes("[inert]");
    let cur: MockElement | null = this;
    while (cur) {
      if ((checkHidden && cur.hasAttribute("hidden")) || (checkInert && cur.hasAttribute("inert"))) {
        return cur;
      }
      cur = cur.parentElement;
    }
    return null;
  }

  getClientRects(): unknown[] {
    return this.rendered ? [{}] : [];
  }

  focus(): void {
    this.focusCount++;
    this.focusRoot.activeElement = this;
  }

  addEventListener(type: string, fn: (e: Event) => void): void {
    if (type === "click") this.clickListeners.push(fn as unknown as (e: MockEvent) => void);
  }

  removeEventListener(type: string, fn: (e: Event) => void): void {
    if (type === "click") {
      this.clickListeners = this.clickListeners.filter(f => f !== (fn as unknown as (e: MockEvent) => void));
    }
  }

  dispatchClick(target: MockElement = this): void {
    const ev = new MockEvent("click", { target });
    for (const fn of [...this.clickListeners]) fn(ev);
  }

  querySelectorAll(_selector: string): MockElement[] {
    const out: MockElement[] = [];
    const walk = (node: MockElement): void => {
      for (const child of node.children) {
        const tag = child.tagName;
        const isNativeFocusable =
          (tag === "BUTTON" && !child.disabled) ||
          (tag === "INPUT" && !child.disabled && child.getAttribute("type") !== "hidden") ||
          (tag === "SELECT" && !child.disabled) ||
          (tag === "TEXTAREA" && !child.disabled) ||
          ((tag === "A" || tag === "AREA") && child.hasAttribute("href")) ||
          tag === "IFRAME" ||
          (child.hasAttribute("contenteditable") && child.getAttribute("contenteditable") !== "false") ||
          (child.hasAttribute("tabindex") && child.getAttribute("tabindex") !== "-1");
        if (isNativeFocusable) out.push(child);
        walk(child);
      }
    };
    walk(this);
    return out;
  }
}

describe("shared ARIA modal controller (modal.ts)", () => {
  test("source file is strictly ASCII-only", () => {
    const src = readFileSync(join(import.meta.dir, "../src/modal.ts"), "utf8");
    expect(/[^\x00-\x7f]/.test(src)).toBe(false);
  });

  test("traps Tab and Shift+Tab between first and last focusable controls in light DOM", () => {
    const win = new MockWindow();
    const doc = new MockDocument(win);
    const opener = new MockElement(doc, "button", "open-btn");
    opener.focus();

    const backdrop = new MockElement(doc, "div", "modal-edit");
    const dialog = new MockElement(doc, "div", "modal-card");
    const closeBtn = new MockElement(doc, "button", "modal-edit-close");
    const textarea = new MockElement(doc, "textarea", "edit-value");
    const saveBtn = new MockElement(doc, "button", "modal-edit-save");
    dialog.append(closeBtn, textarea, saveBtn);
    backdrop.append(dialog);

    let closed = 0;
    const session = activateModal({
      dialog: dialog as unknown as HTMLElement,
      backdrop: backdrop as unknown as HTMLElement,
      root: doc as unknown as Document,
      win: win as unknown as Window,
      initialFocus: textarea as unknown as HTMLElement,
      onClose: () => { closed++; },
    });

    expect(doc.activeElement).toBe(textarea);

    // Interior Tab is not prevented
    const midTab = win.dispatch(new MockEvent("keydown", { key: "Tab" }));
    expect(midTab.defaultPrevented).toBe(false);

    // Tab on last focusable wraps to first
    saveBtn.focus();
    const wrapForward = win.dispatch(new MockEvent("keydown", { key: "Tab" }));
    expect(wrapForward.defaultPrevented).toBe(true);
    expect(doc.activeElement).toBe(closeBtn);

    // Shift+Tab on first focusable wraps to last
    const wrapBackward = win.dispatch(new MockEvent("keydown", { key: "Tab", shiftKey: true }));
    expect(wrapBackward.defaultPrevented).toBe(true);
    expect(doc.activeElement).toBe(saveBtn);

    // Escape invokes onClose and restores focus on close
    const esc = win.dispatch(new MockEvent("keydown", { key: "Escape" }));
    expect(esc.defaultPrevented).toBe(true);
    expect(esc.propagationStopped).toBe(true);
    expect(closed).toBe(1);

    session.close();
    expect(doc.activeElement).toBe(opener);
  });

  test("supports closed shadow roots by reading root.activeElement before document.activeElement", () => {
    const win = new MockWindow();
    const doc = new MockDocument(win);
    const shadow = new MockShadowRoot();

    const hostInput = new MockElement(doc, "input", "host-input", doc);
    const shadowTrigger = new MockElement(doc, "button", "shadow-view", shadow);
    doc.activeElement = hostInput;
    shadow.activeElement = shadowTrigger;

    expect(getActiveElement(shadow as unknown as ShadowRoot, doc as unknown as Document)).toBe(shadowTrigger as unknown as HTMLElement);

    const back = new MockElement(doc, "div", "rv-back", shadow);
    const box = new MockElement(doc, "div", "rv-box", shadow);
    const closeBtn = new MockElement(doc, "button", "rv-close", shadow);
    const pdf = new MockElement(doc, "embed", "rv-pdf", shadow);
    box.append(closeBtn, pdf);
    back.append(box);

    let closed = 0;
    const session = activateModal({
      dialog: box as unknown as HTMLElement,
      backdrop: back as unknown as HTMLElement,
      root: shadow as unknown as ShadowRoot,
      win: win as unknown as Window,
      initialFocus: closeBtn as unknown as HTMLElement,
      onClose: () => { closed++; },
    });

    // Only closeBtn is focusable (embed is excluded), so Tab and Shift+Tab keep focus on closeBtn
    expect(shadow.activeElement).toBe(closeBtn);
    const tabEv = win.dispatch(new MockEvent("keydown", { key: "Tab" }));
    expect(tabEv.defaultPrevented).toBe(true);
    expect(shadow.activeElement).toBe(closeBtn);

    const shiftTabEv = win.dispatch(new MockEvent("keydown", { key: "Tab", shiftKey: true }));
    expect(shiftTabEv.defaultPrevented).toBe(true);
    expect(shadow.activeElement).toBe(closeBtn);

    // Backdrop click closes; clicking inside box does not
    back.dispatchClick(box);
    expect(closed).toBe(0);
    back.dispatchClick(back);
    expect(closed).toBe(1);

    // Closing restores focus to the shadow root opener
    session.close();
    expect(shadow.activeElement).toBe(shadowTrigger);
  });

  test("falls back to document.activeElement when shadow root has no active element", () => {
    const win = new MockWindow();
    const doc = new MockDocument(win);
    const shadow = new MockShadowRoot();
    const hostBtn = new MockElement(doc, "button", "host-btn", doc);
    hostBtn.focus();

    const box = new MockElement(doc, "div", "rv-box", shadow);
    const closeBtn = new MockElement(doc, "button", "rv-close", shadow);
    box.append(closeBtn);

    const session = activateModal({
      dialog: box as unknown as HTMLElement,
      root: shadow as unknown as ShadowRoot,
      win: win as unknown as Window,
      initialFocus: closeBtn as unknown as HTMLElement,
      onClose: () => {},
    });

    expect(session.opener).toBe(hostBtn as unknown as HTMLElement);
    session.close();
    expect(hostBtn.focusCount).toBe(2);
    expect(doc.activeElement).toBe(hostBtn);
  });

  test("toggles inert on non-modal siblings and restores prior inert state on close", () => {
    const win = new MockWindow();
    const doc = new MockDocument(win);
    const header = new MockElement(doc, "header");
    const main = new MockElement(doc, "main");
    const alreadyInert = new MockElement(doc, "section");
    alreadyInert.inert = true;
    alreadyInert.setAttribute("inert", "");

    const overlay = new MockElement(doc, "div", "modal-add");
    const card = new MockElement(doc, "div", "modal-card");
    const input = new MockElement(doc, "input", "add-label");
    card.append(input);
    overlay.append(card);

    const session = activateModal({
      dialog: card as unknown as HTMLElement,
      backdrop: overlay as unknown as HTMLElement,
      root: doc as unknown as Document,
      win: win as unknown as Window,
      inertSiblings: [header, main, alreadyInert] as unknown as HTMLElement[],
      onClose: () => {},
    });

    expect(header.inert).toBe(true);
    expect(header.hasAttribute("inert")).toBe(true);
    expect(main.inert).toBe(true);
    expect(alreadyInert.inert).toBe(true);
    expect(overlay.inert).toBe(false);

    session.close();
    expect(header.inert).toBe(false);
    expect(header.hasAttribute("inert")).toBe(false);
    expect(main.inert).toBe(false);
    expect(alreadyInert.inert).toBe(true);
    expect(alreadyInert.hasAttribute("inert")).toBe(true);
  });

  test("restores focus to fallbackFocus when opener is detached after refresh()", () => {
    const win = new MockWindow();
    const doc = new MockDocument(win);
    const rowEditBtn = new MockElement(doc, "button", "row-edit");
    const addBtn = new MockElement(doc, "button", "add-btn");
    rowEditBtn.focus();

    const card = new MockElement(doc, "div", "modal-card");
    const saveBtn = new MockElement(doc, "button", "modal-edit-save");
    card.append(saveBtn);

    const session = activateModal({
      dialog: card as unknown as HTMLElement,
      root: doc as unknown as Document,
      win: win as unknown as Window,
      fallbackFocus: () => addBtn as unknown as HTMLElement,
      onClose: () => {},
    });

    // Simulate save -> close without restoring focus yet -> refresh() detaches rowEditBtn -> restoreFocus()
    session.close({ restoreFocus: false });
    rowEditBtn.isConnected = false;
    session.restoreFocus();

    expect(doc.activeElement).toBe(addBtn);
  });

  test("does not interfere with Alt+Shift+R global shortcut", () => {
    const win = new MockWindow();
    const doc = new MockDocument(win);
    let rescans = 0;
    win.addEventListener("keydown", (e: KeyboardEvent) => {
      if (e.altKey && e.shiftKey && e.code === "KeyR") rescans++;
    });

    const card = new MockElement(doc, "div", "modal-card");
    const btn = new MockElement(doc, "button", "ok");
    card.append(btn);

    let closed = 0;
    const session = activateModal({
      dialog: card as unknown as HTMLElement,
      root: doc as unknown as Document,
      win: win as unknown as Window,
      onClose: () => { closed++; },
    });

    const rescanEv = win.dispatch(new MockEvent("keydown", { key: "R", code: "KeyR", altKey: true, shiftKey: true }));
    expect(rescanEv.defaultPrevented).toBe(false);
    expect(rescans).toBe(1);
    expect(closed).toBe(0);
    session.close();
  });

  test("filters hidden, disabled, aria-hidden, unrendered, and tabindex=-1 elements", () => {
    const doc = new MockDocument();
    const dialog = new MockElement(doc, "div");
    const okBtn = new MockElement(doc, "button", "ok");
    const disabledBtn = new MockElement(doc, "button", "disabled");
    disabledBtn.disabled = true;
    const hiddenBtn = new MockElement(doc, "button", "hidden");
    hiddenBtn.hidden = true;
    const ariaHiddenBtn = new MockElement(doc, "button", "aria-hidden");
    ariaHiddenBtn.setAttribute("aria-hidden", "true");
    const negTab = new MockElement(doc, "button", "neg-tab");
    negTab.setAttribute("tabindex", "-1");
    const displayNone = new MockElement(doc, "button", "none");
    displayNone.computedStyle = { display: "none", visibility: "visible" };
    const unrendered = new MockElement(doc, "button", "unrendered");
    unrendered.rendered = false;
    const embed = new MockElement(doc, "embed", "pdf");

    dialog.append(okBtn, disabledBtn, hiddenBtn, ariaHiddenBtn, negTab, displayNone, unrendered, embed);
    const focusables = getFocusableElements(dialog as unknown as HTMLElement);
    expect(focusables).toEqual([okBtn as unknown as HTMLElement]);
  });
});

describe("modal ARIA attributes in popup.html and content.ts", () => {
  const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
  const contentSrc = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");

  test("#modal-edit and #modal-add expose dialog semantics and accessible close button labels", () => {
    expect(popupHtml).toContain('<div class="modal-card" role="dialog" aria-modal="true" aria-labelledby="modal-edit-title">');
    expect(popupHtml).toContain('<span id="modal-edit-title">Edit Answer</span>');
    expect(popupHtml).toContain('id="modal-edit-close" type="button" aria-label="Close Edit Answer dialog"');

    expect(popupHtml).toContain('<div class="modal-card" role="dialog" aria-modal="true" aria-labelledby="modal-add-title">');
    expect(popupHtml).toContain('<span id="modal-add-title">Add Saved Answer</span>');
    expect(popupHtml).toContain('id="modal-add-close" type="button" aria-label="Close Add Saved Answer dialog"');
  });

  test("showResumeOverlay sets dialog ARIA attributes, wires activateModal without host-page inert, and closeResumeOverlay revokes URL", () => {
    const showStart = contentSrc.indexOf("function showResumeOverlay(");
    const showEnd = contentSrc.indexOf("\n}\n", showStart);
    const showBody = contentSrc.slice(showStart, showEnd);
    expect(showBody).toContain('box.setAttribute("role", "dialog")');
    expect(showBody).toContain('box.setAttribute("aria-modal", "true")');
    expect(showBody).toContain('box.setAttribute("aria-labelledby", "vani-rv-title")');
    expect(showBody).toContain('title.id = "vani-rv-title"');
    expect(showBody).toContain("activateModal(");
    expect(showBody).toContain("root: u.root");
    expect(showBody).not.toContain("inertSiblings");

    const closeStart = contentSrc.indexOf("function closeResumeOverlay(");
    const closeEnd = contentSrc.indexOf("\n}\n", closeStart);
    const closeBody = contentSrc.slice(closeStart, closeEnd);
    expect(closeBody).toContain("URL.revokeObjectURL(view.url)");
    expect(closeBody).toContain("view.modal.close()");
  });
});
