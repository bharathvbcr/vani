import { describe, expect, test } from "bun:test";
import { auditForm } from "../src/formaudit";
import { decideSubmit } from "../src/submit";
import { validateFillReport } from "../src/fillreportwire";
import { gateNotice } from "../src/pageui";
import { classify, untouchable } from "../src/classify";
import type { GateBlocker } from "../src/gatedetect";

describe("gate blockers in auditForm and decideSubmit", () => {
  const blockers: GateBlocker[] = ["captcha", "mfa", "signin"];

  for (const blocker of blockers) {
    test(`auditForm marks isReadyToSubmit false with blocker=${blocker} even with 0 missed fields`, () => {
      const report = auditForm([], { blocker });
      expect(report.missedCount).toBe(0);
      expect(report.blocker).toBe(blocker);
      expect(report.isReadyToSubmit).toBe(false);
    });

    test(`decideSubmit returns click=false with code=${blocker} even when all required fields are filled`, () => {
      const decision = decideSubmit({
        armed: true,
        missed: 0,
        finals: ["Submit Application"],
        writes: [{ label: "First Name", held: true }],
        cover: "attached",
        unconfirmed: false,
        blocker,
      });
      expect(decision.click).toBe(false);
      if (!decision.click) {
        expect(decision.code).toBe(blocker);
        expect(decision.detail.length).toBeGreaterThan(0);
      }
    });

    test(`validateFillReport accepts redacted submit gate=${blocker} with zero values or PII`, () => {
      const report = validateFillReport({
        v: 1,
        trigger: "submit",
        exit: "done",
        portal: "workday",
        scan: { fields: 2, capped: false, nodesCapped: false, unread: 0 },
        filled: 0,
        rowsDropped: 0,
        rows: [],
        submit: { outcome: "blocked", gate: blocker, controls: 1 },
      });
      expect(report).not.toBeNull();
      expect(report?.submit?.gate).toBe(blocker);
      const serialized = JSON.stringify(report);
      expect(serialized).not.toMatch(/password|username|@/);
    });
  }

  test("decideSubmit still allows submit when blocker is absent and all checks pass", () => {
    const decision = decideSubmit({
      armed: true,
      missed: 0,
      finals: ["Submit Application"],
      writes: [{ label: "First Name", held: true }],
      cover: "absent",
      unconfirmed: false,
    });
    expect(decision).toEqual({ click: true, label: "Submit Application" });
  });
});

describe("standard Q&A autofill keeps password and one-time-code secret and untouchable", () => {
  test("classify marks password and one-time-code as secret", () => {
    expect(classify({ kind: "password", label: "Password", name: "password", autocomplete: "current-password" })).toBe("secret");
    expect(classify({ kind: "text", label: "Code", name: "otp", autocomplete: "one-time-code" })).toBe("secret");
    expect(untouchable("password")).toBe(true);
  });
});

describe("pageui gateNotice", () => {
  function makeMiniDoc() {
    const makeNode = (tag: string): any => {
      const attrs: Record<string, string> = {};
      const listeners: Record<string, Array<(ev: any) => void>> = {};
      const children: any[] = [];
      return {
        tagName: tag.toUpperCase(),
        attrs,
        children,
        childNodes: children,
        textContent: "",
        setAttribute(k: string, v: string) { attrs[k] = v; },
        getAttribute(k: string) { return attrs[k] ?? null; },
        append(...nodes: any[]) { children.push(...nodes); },
        addEventListener(ev: string, fn: (e: any) => void) { (listeners[ev] ??= []).push(fn); },
        dispatch(ev: string, eventObj: any) { for (const fn of listeners[ev] ?? []) fn(eventObj); },
      };
    };
    return { createElement: makeNode } as unknown as Document;
  }

  test("signin gateNotice displays exact origin and requires trusted click for Keychain button", () => {
    const doc = makeMiniDoc();
    let clicked = 0;
    const card: any = gateNotice(doc, {
      blocker: "signin",
      origin: "https://acme.myworkdayjobs.com",
      onRequestKeychain: () => { clicked++; },
    });
    const text = card.children[1].textContent as string;
    expect(text).toContain("https://acme.myworkdayjobs.com");
    const btn = card.children[2].children[0];
    expect(btn.textContent).toBe("Fill from Mac Keychain");
    // Untrusted synthetic click from page script must be ignored.
    btn.dispatch("click", { isTrusted: false });
    expect(clicked).toBe(0);
    // Trusted user click triggers Keychain request.
    btn.dispatch("click", { isTrusted: true });
    expect(clicked).toBe(1);
  });

  test("captcha and mfa gateNotice never render fill/keychain/bypass buttons", () => {
    const doc = makeMiniDoc();
    for (const blocker of ["captcha", "mfa"] as const) {
      const card: any = gateNotice(doc, {
        blocker,
        origin: "https://acme.myworkdayjobs.com",
        onRequestKeychain: () => { throw new Error("must not be attached"); },
      });
      // Only header and paragraph; no action buttons row when onDismiss is omitted.
      expect(card.children.length).toBe(2);
    }
  });
});
