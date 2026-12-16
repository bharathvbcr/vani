import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  addDescribedBy,
  clearFieldError,
  clearOnInput,
  removeDescribedBy,
  setFieldError,
  validateFields,
} from "../src/formvalidation";

type Listener = () => void;

class MockEl {
  id: string;
  hidden = false;
  textContent = "";
  title = "";
  focusCalls = 0;
  attrs = new Map<string, string>();
  listeners = new Map<string, Listener[]>();

  constructor(id = "") {
    this.id = id;
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null;
  }
  setAttribute(name: string, value: string): void {
    this.attrs.set(name, value);
  }
  removeAttribute(name: string): void {
    this.attrs.delete(name);
  }
  focus(): void {
    this.focusCalls++;
  }
  addEventListener(type: string, fn: Listener): void {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }
  removeEventListener(type: string, fn: Listener): void {
    const list = this.listeners.get(type);
    if (!list) return;
    this.listeners.set(type, list.filter(l => l !== fn));
  }
  dispatchInput(): void {
    for (const fn of [...(this.listeners.get("input") ?? [])]) fn();
  }
}

describe("formvalidation helper", () => {
  test("addDescribedBy and removeDescribedBy merge and restore tokens without overwriting static helper IDs", () => {
    const input = new MockEl("vault-passphrase");
    input.setAttribute("aria-describedby", "vault-desc vault-passphrase-hint");

    addDescribedBy(input as unknown as Element, "vault-error");
    expect(input.getAttribute("aria-describedby")).toBe("vault-desc vault-passphrase-hint vault-error");

    // Idempotent when called twice
    addDescribedBy(input as unknown as Element, "vault-error");
    expect(input.getAttribute("aria-describedby")).toBe("vault-desc vault-passphrase-hint vault-error");

    // Removing the dynamic error restores only the static helper IDs
    removeDescribedBy(input as unknown as Element, "vault-error");
    expect(input.getAttribute("aria-describedby")).toBe("vault-desc vault-passphrase-hint");
  });

  test("removeDescribedBy deletes the attribute when no tokens remain", () => {
    const input = new MockEl("jobsite-q");
    addDescribedBy(input as unknown as Element, "jobsite-error");
    expect(input.getAttribute("aria-describedby")).toBe("jobsite-error");

    removeDescribedBy(input as unknown as Element, "jobsite-error");
    expect(input.getAttribute("aria-describedby")).toBeNull();
  });

  test("setFieldError and clearFieldError manage aria-invalid, aria-describedby, textEl, title, hidden, and focus", () => {
    const pass = new MockEl("vault-passphrase");
    pass.setAttribute("aria-describedby", "vault-desc vault-passphrase-hint");
    const errBox = new MockEl("vault-error");
    errBox.hidden = true;
    const errText = new MockEl("vault-error-text");

    setFieldError(
      pass as unknown as HTMLElement,
      errBox as unknown as HTMLElement,
      "The passphrase needs at least 8 characters.",
      { textEl: errText as unknown as HTMLElement, detail: "min-length", focus: true },
    );

    expect(pass.getAttribute("aria-invalid")).toBe("true");
    expect(pass.getAttribute("aria-describedby")).toBe("vault-desc vault-passphrase-hint vault-error");
    expect(pass.focusCalls).toBe(1);
    expect(errBox.hidden).toBe(false);
    expect(errBox.title).toBe("min-length");
    expect(errText.textContent).toBe("The passphrase needs at least 8 characters.");

    clearFieldError(
      pass as unknown as HTMLElement,
      errBox as unknown as HTMLElement,
      { textEl: errText as unknown as HTMLElement },
    );

    expect(pass.getAttribute("aria-invalid")).toBeNull();
    expect(pass.getAttribute("aria-describedby")).toBe("vault-desc vault-passphrase-hint");
    expect(errBox.hidden).toBe(true);
    expect(errBox.title).toBe("");
    expect(errText.textContent).toBe("");
  });

  test("clearOnInput clears invalid state on user input and supports unsubscribe", () => {
    const input = new MockEl("add-label");
    const err = new MockEl("add-label-error");
    err.hidden = true;

    const unsub = clearOnInput(input as unknown as HTMLElement, err as unknown as HTMLElement);
    setFieldError(input as unknown as HTMLElement, err as unknown as HTMLElement, "Question or field label is required.");
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(err.hidden).toBe(false);

    input.dispatchInput();
    expect(input.getAttribute("aria-invalid")).toBeNull();
    expect(input.getAttribute("aria-describedby")).toBeNull();
    expect(err.hidden).toBe(true);
    expect(err.textContent).toBe("");

    // After unsubscribe, input events no longer clear errors
    unsub();
    setFieldError(input as unknown as HTMLElement, err as unknown as HTMLElement, "Required again");
    input.dispatchInput();
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(err.hidden).toBe(false);
  });

  test("validateFields flags only missing inputs and focuses the first invalid control", () => {
    const label = new MockEl("add-label");
    const labelErr = new MockEl("add-label-error");
    labelErr.hidden = true;
    const value = new MockEl("add-value");
    const valueErr = new MockEl("add-value-error");
    valueErr.hidden = true;

    // Both missing: both flagged, focus moves to first (#add-label)
    expect(validateFields([
      { control: label as unknown as HTMLElement, errorEl: labelErr as unknown as HTMLElement, message: "Label required." },
      { control: value as unknown as HTMLElement, errorEl: valueErr as unknown as HTMLElement, message: "Value required." },
    ])).toBe(false);
    expect(label.getAttribute("aria-invalid")).toBe("true");
    expect(label.getAttribute("aria-describedby")).toBe("add-label-error");
    expect(labelErr.hidden).toBe(false);
    expect(value.getAttribute("aria-invalid")).toBe("true");
    expect(value.getAttribute("aria-describedby")).toBe("add-value-error");
    expect(valueErr.hidden).toBe(false);
    expect(label.focusCalls).toBe(1);
    expect(value.focusCalls).toBe(0);

    // Only second missing: first cleared, only second flagged and focused
    expect(validateFields([
      { control: label as unknown as HTMLElement, errorEl: labelErr as unknown as HTMLElement, message: null },
      { control: value as unknown as HTMLElement, errorEl: valueErr as unknown as HTMLElement, message: "Value required." },
    ])).toBe(false);
    expect(label.getAttribute("aria-invalid")).toBeNull();
    expect(label.getAttribute("aria-describedby")).toBeNull();
    expect(labelErr.hidden).toBe(true);
    expect(value.getAttribute("aria-invalid")).toBe("true");
    expect(valueErr.hidden).toBe(false);
    expect(label.focusCalls).toBe(1);
    expect(value.focusCalls).toBe(1);

    // Both valid: both cleared, returns true without stealing focus
    expect(validateFields([
      { control: label as unknown as HTMLElement, errorEl: labelErr as unknown as HTMLElement, message: null },
      { control: value as unknown as HTMLElement, errorEl: valueErr as unknown as HTMLElement, message: "" },
    ])).toBe(true);
    expect(label.getAttribute("aria-invalid")).toBeNull();
    expect(value.getAttribute("aria-invalid")).toBeNull();
    expect(valueErr.hidden).toBe(true);
    expect(label.focusCalls).toBe(1);
    expect(value.focusCalls).toBe(1);
  });

  test("handles null controls and empty IDs safely without throwing", () => {
    expect(() => addDescribedBy(null, "x")).not.toThrow();
    expect(() => removeDescribedBy(null, "x")).not.toThrow();
    expect(() => setFieldError(null, null, "msg", { focus: true })).not.toThrow();
    expect(() => clearFieldError(null, null)).not.toThrow();
    const unsub = clearOnInput(null, null);
    expect(() => unsub()).not.toThrow();
    expect(validateFields([{ control: null, errorEl: null, message: "err" }])).toBe(true);
  });
});

describe("popup five-workflow validation and persistent instructions contract", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
  const popupTs = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf-8");

  test("extension/src/formvalidation.ts is pure ASCII", () => {
    const bytes = readFileSync(join(import.meta.dir, "../src/formvalidation.ts"));
    expect(bytes.findIndex(b => b > 0x7f)).toBe(-1);
  });

  test("vault controls validate passphrase length before clearing pass.value and clear on input", () => {
    const vaultSrc = popupTs.slice(popupTs.indexOf("function wireVaultControls("));
    expect(vaultSrc).toContain("clearOnInput(pass, vaultError, { textEl: vaultErrorText })");
    const enableBlock = vaultSrc.slice(vaultSrc.indexOf('$("#vault-enable").onclick'), vaultSrc.indexOf('$("#vault-unlock").onclick'));
    expect(enableBlock.indexOf("pass.value.length < 8")).toBeGreaterThan(-1);
    expect(enableBlock.indexOf("pass.value.length < 8")).toBeLessThan(enableBlock.indexOf("take()"));
    expect(enableBlock).toContain("{ invalid: true, focus: true }");

    // Background errors mark passphrase invalid and focus it
    const runBlock = vaultSrc.slice(vaultSrc.indexOf("const run = async"), vaultSrc.indexOf('$("#vault-enable").onclick'));
    expect(runBlock).toContain("setVaultError(res.error, { invalid: markPassphrase, focus: markPassphrase })");
  });

  test("edit and add modals use validateFields, clearOnInput, and clear errors on open and close", () => {
    const modalSrc = popupTs.slice(popupTs.indexOf("const editValueInput ="), popupTs.indexOf("// --- your basics"));
    expect(modalSrc).toContain("clearOnInput(editValueInput, editValueError)");
    expect(modalSrc).toContain("clearOnInput(addLabelInput, addLabelError)");
    expect(modalSrc).toContain("clearOnInput(addValueInput, addValueError)");
    expect(modalSrc).toContain("clearEditFieldErrors()");
    expect(modalSrc).toContain("clearAddFieldErrors()");
    expect(modalSrc).toContain("validateFields([");
    expect(modalSrc).toContain("Question or field label is required.");
    expect(modalSrc).toContain("Answer value is required.");
  });

  test("buildBasics renders a persistent comma-separated hint linked via aria-describedby for list fields", () => {
    const basicsSrc = popupTs.slice(popupTs.indexOf("function buildBasics("), popupTs.indexOf("function renderBasics("));
    expect(basicsSrc).toContain("if (b.list)");
    expect(basicsSrc).toContain("hint.id = `basic-${b.id}-hint`");
    expect(basicsSrc).toContain('hint.className = "field-hint grid-hint"');
    expect(basicsSrc).toContain('hint.textContent = "Comma-separated, such as Go, Rust, SQL"');
    expect(basicsSrc).toContain("addDescribedBy(box, hint.id)");
  });

  test("initJobSites wires clearOnInput and reports keyword errors inline with focus return", () => {
    const jobSrc = popupTs.slice(popupTs.indexOf("function initJobSites("), popupTs.indexOf("function initScraper("));
    expect(jobSrc).toContain("clearOnInput(q, errEl)");
    expect(jobSrc).toContain("setFieldError(q, errEl, msg, { focus: true })");
    expect(jobSrc).toContain("clearFieldError(q, errEl)");
  });

  test("popup.html defines shared invalid-control and hint styles using Vani design tokens", () => {
    const style = html.slice(html.indexOf("<style>"), html.indexOf("</style>"));
    expect(style).toContain('.field-hint');
    expect(style).toContain('.field-error');
    expect(style).toContain('.required-mark');
    expect(style).toContain('input[aria-invalid="true"]');
    expect(style).toContain('textarea[aria-invalid="true"]');
    expect(style).toContain('#vault-passphrase[aria-invalid="true"]');
    expect(style).toContain('border-color: var(--danger);');
    expect(style).toContain('background: var(--danger-bg);');
  });
});
