import { describe, expect, test } from "bun:test";
import { DialogController } from "../src/dialog";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any

function makeHarness() {
  const attrs = new Map<string, string>();
  const keyListeners: Array<(e: KeyboardEvent) => void> = [];
  let activeElement: Any = null;

  const makeEl = (name: string, disabled = false) => {
    const el: Any = {
      name,
      hidden: false,
      disabled,
      isConnected: true,
      style: {},
      getAttribute: (k: string) => attrs.get(`${name}:${k}`) ?? null,
      setAttribute: (k: string, v: string) => attrs.set(`${name}:${k}`, v),
      focus() { activeElement = el; },
    };
    return el;
  };

  const trigger = makeEl("trigger");
  const first = makeEl("close-btn");
  const input = makeEl("textarea");
  const save = makeEl("save-btn");

  const dialogAttrs = new Map<string, string>();
  const dialogEl: Any = {
    hidden: true,
    getAttribute: (k: string) => dialogAttrs.get(k) ?? null,
    setAttribute: (k: string, v: string) => dialogAttrs.set(k, v),
    querySelectorAll: () => [first, input, save],
    focus() { activeElement = dialogEl; },
  };

  const doc: Any = {
    get activeElement() { return activeElement; },
    addEventListener(type: string, fn: (e: KeyboardEvent) => void) {
      if (type === "keydown") keyListeners.push(fn);
    },
    removeEventListener(type: string, fn: (e: KeyboardEvent) => void) {
      if (type === "keydown") {
        const i = keyListeners.indexOf(fn);
        if (i >= 0) keyListeners.splice(i, 1);
      }
    },
  };

  const fireKey = (key: string, shiftKey = false) => {
    let prevented = false;
    const ev: Any = {
      key,
      shiftKey,
      preventDefault() { prevented = true; },
      stopPropagation() {},
    };
    for (const fn of [...keyListeners]) fn(ev);
    return prevented;
  };

  return { dialogEl, dialogAttrs, doc, trigger, first, input, save, fireKey, getActive: () => activeElement, listenerCount: () => keyListeners.length };
}

describe("DialogController", () => {
  test("sets ARIA dialog attributes, focuses initial element, and restores trigger focus on Escape", () => {
    const h = makeHarness();
    let closedCount = 0;
    const ctrl = new DialogController(h.dialogEl, { doc: h.doc, onClose: () => { closedCount++; } });

    expect(h.dialogAttrs.get("role")).toBe("dialog");
    expect(h.dialogAttrs.get("aria-modal")).toBe("true");
    expect(ctrl.isOpen()).toBe(false);

    h.trigger.focus();
    ctrl.open(h.input, h.trigger);
    expect(ctrl.isOpen()).toBe(true);
    expect(h.dialogEl.hidden).toBe(false);
    expect(h.getActive()).toBe(h.input);
    expect(h.listenerCount()).toBe(1);

    const prevented = h.fireKey("Escape");
    expect(prevented).toBe(true);
    expect(ctrl.isOpen()).toBe(false);
    expect(h.dialogEl.hidden).toBe(true);
    expect(closedCount).toBe(1);
    expect(h.getActive()).toBe(h.trigger);
    expect(h.listenerCount()).toBe(0);
  });

  test("traps Tab and Shift+Tab focus within the modal", () => {
    const h = makeHarness();
    const ctrl = new DialogController(h.dialogEl, { doc: h.doc });

    ctrl.open(h.first, h.trigger);
    expect(h.getActive()).toBe(h.first);

    // Shift+Tab from first wraps to last
    expect(h.fireKey("Tab", true)).toBe(true);
    expect(h.getActive()).toBe(h.save);

    // Tab from last wraps to first
    expect(h.fireKey("Tab", false)).toBe(true);
    expect(h.getActive()).toBe(h.first);

    // Tab from middle element does not get prevented (native focus order proceeds)
    h.input.focus();
    expect(h.fireKey("Tab", false)).toBe(false);

    ctrl.close();
  });
});
