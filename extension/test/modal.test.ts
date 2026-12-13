import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createModalController } from "../src/modal";
import { PAGE_CSS } from "../src/pageui";

type Listener = (e: MockEvent) => void;

class MockEvent {
  type: string;
  target: unknown;
  key?: string;
  shiftKey?: boolean;
  defaultPrevented = false;
  propagationStopped = false;
  constructor(type: string, init: { target?: unknown; key?: string; shiftKey?: boolean } = {}) {
    this.type = type;
    this.target = init.target;
    this.key = init.key;
    this.shiftKey = init.shiftKey;
  }
  preventDefault(): void { this.defaultPrevented = true; }
  stopPropagation(): void { this.propagationStopped = true; }
}

class MockTarget {
  listeners = new Map<string, Array<{ fn: Listener; capture: boolean }>>();
  addEventListener(type: string, fn: Listener, capture = false): void {
    const list = this.listeners.get(type) ?? [];
    list.push({ fn, capture: Boolean(capture) });
    this.listeners.set(type, list);
  }
  removeEventListener(type: string, fn: Listener, capture = false): void {
    const list = this.listeners.get(type);
    if (!list) return;
    this.listeners.set(type, list.filter(l => !(l.fn === fn && l.capture === Boolean(capture))));
  }
  dispatch(e: MockEvent, capture?: boolean): MockEvent {
    for (const l of [...(this.listeners.get(e.type) ?? [])]) {
      if (capture === undefined || l.capture === capture) l.fn(e);
    }
    return e;
  }
}

class MockRoot {
  activeElement: MockEl | null = null;
}

class MockDoc extends MockRoot {
  defaultView = new MockTarget();
}

class MockEl extends MockTarget {
  isConnected = true;
  disabled = false;
  attrs = new Map<string, string>();
  focusCalls = 0;
  ownerDocument: MockDoc;
  root: MockRoot;
  parent: MockEl | null = null;

  constructor(doc: MockDoc, public tagName: string, root?: MockRoot) {
    super();
    this.ownerDocument = doc;
    this.root = root ?? doc;
  }
  focus(): void {
    this.focusCalls++;
    this.root.activeElement = this;
  }
  getRootNode(): MockRoot { return this.root; }
  getAttribute(name: string): string | null { return this.attrs.get(name) ?? null; }
  setAttribute(name: string, value: string): void { this.attrs.set(name, value); }
  hasAttribute(name: string): boolean { return this.attrs.has(name); }
  closest(sel: string): MockEl | null {
    if (sel !== "[hidden]") return null;
    let cur: MockEl | null = this;
    while (cur) {
      if (cur.hasAttribute("hidden")) return cur;
      cur = cur.parent;
    }
    return null;
  }
}

class MockDialog extends MockEl {
  open = false;
  showModalCalls = 0;
  closeCalls = 0;
  focusables: MockEl[] = [];

  constructor(doc: MockDoc, root?: MockRoot) {
    super(doc, "DIALOG", root);
  }
  showModal(): void {
    this.showModalCalls++;
    this.open = true;
  }
  close(): void {
    this.closeCalls++;
    this.open = false;
  }
  querySelectorAll(): MockEl[] {
    return this.focusables;
  }
}

describe("createModalController", () => {
  test("opens with showModal(), sets initial focus, and restores opener on close()", () => {
    const doc = new MockDoc();
    const trigger = new MockEl(doc, "BUTTON");
    trigger.focus();

    const dialog = new MockDialog(doc);
    const input = new MockEl(doc, "TEXTAREA");
    dialog.focusables = [input];

    let closedCount = 0;
    const modal = createModalController(dialog as unknown as HTMLDialogElement, {
      onClose: () => { closedCount++; },
    });

    modal.open({ initialFocus: input as unknown as HTMLElement });
    expect(dialog.showModalCalls).toBe(1);
    expect(dialog.open).toBe(true);
    expect(modal.isOpen()).toBe(true);
    expect(doc.activeElement).toBe(input);

    modal.close();
    expect(dialog.closeCalls).toBe(1);
    expect(dialog.open).toBe(false);
    expect(modal.isOpen()).toBe(false);
    expect(closedCount).toBe(1);
    expect(doc.activeElement).toBe(trigger);

    // Idempotent second close does not re-run onClose or re-focus
    modal.close();
    expect(closedCount).toBe(1);
    expect(trigger.focusCalls).toBe(2);
  });

  test("intercepts native cancel event (Escape), runs onClose, and restores focus", () => {
    const doc = new MockDoc();
    const trigger = new MockEl(doc, "BUTTON");
    trigger.focus();

    const dialog = new MockDialog(doc);
    const closeBtn = new MockEl(doc, "BUTTON");
    dialog.focusables = [closeBtn];

    let cleaned = false;
    const modal = createModalController(dialog as unknown as HTMLDialogElement, {
      onClose: () => { cleaned = true; },
    });

    modal.open({ initialFocus: closeBtn as unknown as HTMLElement });
    const cancelEv = dialog.dispatch(new MockEvent("cancel", { target: dialog }));
    expect(cancelEv.defaultPrevented).toBe(true);
    expect(cleaned).toBe(true);
    expect(dialog.open).toBe(false);
    expect(doc.activeElement).toBe(trigger);
  });

  test("backdrop click closes dialog while clicks on inner elements keep it open", () => {
    const doc = new MockDoc();
    const dialog = new MockDialog(doc);
    const card = new MockEl(doc, "DIV");
    let closed = 0;
    const modal = createModalController(dialog as unknown as HTMLDialogElement, {
      onClose: () => { closed++; },
    });

    modal.open();
    dialog.dispatch(new MockEvent("click", { target: card }));
    expect(dialog.open).toBe(true);
    expect(closed).toBe(0);

    dialog.dispatch(new MockEvent("click", { target: dialog }));
    expect(dialog.open).toBe(false);
    expect(closed).toBe(1);
  });

  test("cycles Tab and Shift+Tab strictly within dialog focusable elements", () => {
    const doc = new MockDoc();
    const dialog = new MockDialog(doc);
    const first = new MockEl(doc, "BUTTON");
    const middle = new MockEl(doc, "INPUT");
    const disabled = new MockEl(doc, "BUTTON");
    disabled.disabled = true;
    const hidden = new MockEl(doc, "BUTTON");
    hidden.setAttribute("hidden", "");
    const negTab = new MockEl(doc, "DIV");
    negTab.setAttribute("tabindex", "-1");
    const last = new MockEl(doc, "BUTTON");
    dialog.focusables = [first, middle, disabled, hidden, negTab, last];

    const modal = createModalController(dialog as unknown as HTMLDialogElement);
    modal.open({ initialFocus: first as unknown as HTMLElement });

    // Shift+Tab from first wraps to last
    const e1 = dialog.dispatch(new MockEvent("keydown", { key: "Tab", shiftKey: true }));
    expect(e1.defaultPrevented).toBe(true);
    expect(doc.activeElement).toBe(last);

    // Tab from last wraps to first
    const e2 = dialog.dispatch(new MockEvent("keydown", { key: "Tab", shiftKey: false }));
    expect(e2.defaultPrevented).toBe(true);
    expect(doc.activeElement).toBe(first);

    // Tab from middle allows natural browser progression
    middle.focus();
    const e3 = dialog.dispatch(new MockEvent("keydown", { key: "Tab", shiftKey: false }));
    expect(e3.defaultPrevented).toBe(false);

    modal.close();
  });

  test("records opener from shadow root activeElement first, falling back to document.activeElement", () => {
    const doc = new MockDoc();
    const shadow = new MockRoot();
    const hostEl = new MockEl(doc, "DIV");
    const shadowBtn = new MockEl(doc, "BUTTON", shadow);
    doc.activeElement = hostEl;
    shadow.activeElement = shadowBtn;

    const dialog = new MockDialog(doc, shadow);
    const closeBtn = new MockEl(doc, "BUTTON", shadow);
    dialog.focusables = [closeBtn];

    const modal = createModalController(dialog as unknown as HTMLDialogElement);
    modal.open({ initialFocus: closeBtn as unknown as HTMLElement });
    expect(shadow.activeElement).toBe(closeBtn);

    modal.close();
    expect(shadow.activeElement).toBe(shadowBtn);
    expect(shadowBtn.focusCalls).toBe(1);

    // When shadow.activeElement is null, falls back to document.activeElement (host page trigger)
    shadow.activeElement = null;
    const pageTrigger = new MockEl(doc, "BUTTON");
    doc.activeElement = pageTrigger;
    modal.open({ initialFocus: closeBtn as unknown as HTMLElement });
    modal.close();
    expect(pageTrigger.focusCalls).toBe(1);
  });

  test("uses fallback focus when opener is detached after refresh()", () => {
    const doc = new MockDoc();
    const rowEditBtn = new MockEl(doc, "BUTTON");
    rowEditBtn.focus();

    const rebuiltBtn = new MockEl(doc, "BUTTON");
    const defaultFallback = new MockEl(doc, "BUTTON");
    const dialog = new MockDialog(doc);

    const modal = createModalController(dialog as unknown as HTMLDialogElement, {
      fallbackFocus: () => defaultFallback as unknown as HTMLElement,
    });

    modal.open({ fallbackFocus: () => rebuiltBtn as unknown as HTMLElement });
    // Simulate refresh() detaching the original row button
    rowEditBtn.isConnected = false;

    modal.close();
    expect(doc.activeElement).toBe(rebuiltBtn);
    expect(rebuiltBtn.focusCalls).toBe(1);
    expect(defaultFallback.focusCalls).toBe(0);
  });

  test("captureEscape attaches and cleans up window capturing Escape listener", () => {
    const doc = new MockDoc();
    const trigger = new MockEl(doc, "BUTTON");
    trigger.focus();
    const dialog = new MockDialog(doc);
    let closed = 0;

    const modal = createModalController(dialog as unknown as HTMLDialogElement, {
      captureEscape: true,
      onClose: () => { closed++; },
    });

    modal.open();
    const esc = doc.defaultView.dispatch(new MockEvent("keydown", { key: "Escape" }), true);
    expect(esc.defaultPrevented).toBe(true);
    expect(esc.propagationStopped).toBe(true);
    expect(closed).toBe(1);
    expect(dialog.open).toBe(false);
    expect(doc.activeElement).toBe(trigger);

    // Listener was detached on close
    const escAfter = doc.defaultView.dispatch(new MockEvent("keydown", { key: "Escape" }), true);
    expect(escAfter.defaultPrevented).toBe(false);
    expect(closed).toBe(1);
  });

  test("defers focus restoration with close({ restoreFocus: false }) until restoreFocus() runs after DOM redraw", () => {
    const doc = new MockDoc();
    const oldRowBtn = new MockEl(doc, "BUTTON");
    oldRowBtn.focus();

    const dialog = new MockDialog(doc);
    const input = new MockEl(doc, "TEXTAREA");
    const modal = createModalController(dialog as unknown as HTMLDialogElement);

    modal.open({ initialFocus: input as unknown as HTMLElement });
    expect(doc.activeElement).toBe(input);

    // Close modal without restoring focus yet (table redraw is about to run)
    modal.close({ restoreFocus: false });
    expect(dialog.open).toBe(false);
    expect(oldRowBtn.focusCalls).toBe(1); // not re-focused before redraw

    // Simulate refresh() detaching oldRowBtn and rendering a fresh replacement button
    oldRowBtn.isConnected = false;
    const newRowBtn = new MockEl(doc, "BUTTON");

    modal.restoreFocus(() => newRowBtn as unknown as HTMLElement);
    expect(doc.activeElement).toBe(newRowBtn);
    expect(newRowBtn.focusCalls).toBe(1);

    // Second restoreFocus() is a no-op once pending state is cleared
    modal.restoreFocus(() => newRowBtn as unknown as HTMLElement);
    expect(newRowBtn.focusCalls).toBe(1);
  });

  test("closeAfter() closes dialog, awaits async DOM replacement, and restores fallback focus even on error", async () => {
    const doc = new MockDoc();
    const oldBtn = new MockEl(doc, "BUTTON");
    oldBtn.focus();

    const dialog = new MockDialog(doc);
    const input = new MockEl(doc, "TEXTAREA");
    const modal = createModalController(dialog as unknown as HTMLDialogElement);

    modal.open({ initialFocus: input as unknown as HTMLElement });

    let replacement: MockEl | null = null;
    await modal.closeAfter(async () => {
      expect(dialog.open).toBe(false);
      await Promise.resolve();
      oldBtn.isConnected = false;
      replacement = new MockEl(doc, "BUTTON");
    }, () => replacement as unknown as HTMLElement);

    expect(doc.activeElement).toBe(replacement);
    expect(replacement!.focusCalls).toBe(1);

    // When async work rejects, focus still restores in finally
    const opener2 = new MockEl(doc, "BUTTON");
    opener2.focus();
    const fallback2 = new MockEl(doc, "BUTTON");
    modal.open({ initialFocus: input as unknown as HTMLElement });

    await expect(modal.closeAfter(async () => {
      opener2.isConnected = false;
      throw new Error("refresh failed");
    }, () => fallback2 as unknown as HTMLElement)).rejects.toThrow("refresh failed");

    expect(doc.activeElement).toBe(fallback2);
    expect(fallback2.focusCalls).toBe(1);
  });
});

describe("modal source and resume overlay dialog contract", () => {
  test("extension/src/modal.ts is pure ASCII", () => {
    const bytes = readFileSync(join(import.meta.dir, "../src/modal.ts"));
    const nonAscii = bytes.findIndex(b => b > 0x7f);
    expect(nonAscii).toBe(-1);
  });

  test("resume overlay uses native <dialog>, aria-labelledby, and ::backdrop CSS", () => {
    const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
    const start = content.indexOf("function showResumeOverlay(");
    const end = content.indexOf("\n}\n", start);
    const fn = content.slice(start, end);
    expect(fn).toContain('document.createElement("dialog")');
    expect(fn).toContain('back.setAttribute("aria-labelledby", title.id)');
    expect(fn).toContain("createModalController(back");
    expect(fn).toContain("captureEscape: true");
    expect(fn).toContain("modal.open({ initialFocus: close })");
    expect(PAGE_CSS).toContain("dialog.rv-back");
    expect(PAGE_CSS).toContain("dialog.rv-back::backdrop");
  });
});
