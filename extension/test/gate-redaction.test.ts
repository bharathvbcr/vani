import { describe, expect, test } from "bun:test";
import { validateFillReport, SUBMIT_GATES } from "../src/fillreportwire";
import { buildFillReport, errorOf, rowOf } from "../src/fillreport";
import { fillCredentialsExplicitly } from "../src/credfill";

describe("gate redaction and fillReport wire contract", () => {
  test("SUBMIT_GATES includes redacted gate reason codes captcha, mfa, signin", () => {
    expect(SUBMIT_GATES).toContain("captcha");
    expect(SUBMIT_GATES).toContain("mfa");
    expect(SUBMIT_GATES).toContain("signin");
  });

  test("validateFillReport accepts redacted captcha, mfa, signin submit reports with zero personal data", () => {
    for (const gate of ["captcha", "mfa", "signin"] as const) {
      const built = buildFillReport({
        trigger: "submit",
        exit: "done",
        portal: "workday",
        scan: { fields: 2, capped: false, nodesCapped: false, unread: 0 },
        filled: 0,
        rows: [],
        submit: { outcome: "blocked", gate, controls: 1 },
      });
      expect(built).not.toBeNull();
      const validated = validateFillReport(built);
      expect(validated).not.toBeNull();
      expect(validated!.submit?.gate).toBe(gate);
      expect(validated!.rows).toEqual([]);
    }
  });

  test("password and one-time-code rows have all labels and attributes withheld in fillReport", () => {
    const pwRow = rowOf(
      {
        info: {
          kind: "password",
          label: "Password for alex.sample@example.invalid",
          name: "user_password",
          autocomplete: "current-password",
          automationId: "passwordInput",
          options: [],
          required: true,
          value: ["SuperSecretPass!99"],
        },
        widget: "native",
      },
      "untouchable",
      {},
      ["Alex Sample", "alex.sample@example.invalid"],
    );
    expect(pwRow.cls).toBe("secret");
    expect(pwRow.label).toBe("");
    expect(pwRow.name).toBe("");
    expect(pwRow.automationId).toBe("");
    expect(pwRow.autocomplete).toBe("");
    expect(JSON.stringify(pwRow)).not.toContain("SuperSecretPass!99");
    expect(JSON.stringify(pwRow)).not.toContain("alex.sample@example.invalid");

    const otpRow = rowOf(
      {
        info: {
          kind: "text",
          label: "One-time verification code",
          name: "otp_code",
          autocomplete: "one-time-code",
          automationId: "mfaCode",
          options: [],
          required: true,
          value: ["482910"],
        },
        widget: "native",
      },
      "untouchable",
      {},
      [],
    );
    expect(otpRow.cls).toBe("secret");
    expect(otpRow.label).toBe("");
    expect(otpRow.name).toBe("");
    expect(JSON.stringify(otpRow)).not.toContain("482910");
  });

  test("errorOf scrubs credential-like values and personal emails from error messages", () => {
    const err = new Error("Failed filling alex.sample@example.invalid with SecretPassphrase42");
    const summary = errorOf(err, ["SecretPassphrase42"]);
    expect(summary.message).not.toContain("alex.sample@example.invalid");
    expect(summary.message).not.toContain("SecretPassphrase42");
    expect(summary.message).toContain("[email]");
    expect(summary.message).toContain("[value]");
  });

  test("fillCredentialsExplicitly emits zero console logs and returns no credential material", () => {
    const logged: string[] = [];
    const origLog = console.log;
    const origWarn = console.warn;
    const origError = console.error;
    console.log = (...a: unknown[]) => { logged.push(a.map(String).join(" ")); };
    console.warn = (...a: unknown[]) => { logged.push(a.map(String).join(" ")); };
    console.error = (...a: unknown[]) => { logged.push(a.map(String).join(" ")); };
    try {
      const fakeDoc = {
        location: { origin: "https://acme.wd5.myworkdayjobs.com" },
        defaultView: null,
        querySelectorAll: () => [],
      } as unknown as Document;
      const res = fillCredentialsExplicitly(
        fakeDoc,
        "https://acme.wd5.myworkdayjobs.com",
        { origin: "https://acme.wd5.myworkdayjobs.com", username: "secret.user@example.invalid", password: "TopSecretPassword!88" },
        { userApproved: true },
      );
      expect(JSON.stringify(res)).not.toContain("secret.user@example.invalid");
      expect(JSON.stringify(res)).not.toContain("TopSecretPassword!88");
      expect(logged.join("\n")).not.toContain("secret.user@example.invalid");
      expect(logged.join("\n")).not.toContain("TopSecretPassword!88");
    } finally {
      console.log = origLog;
      console.warn = origWarn;
      console.error = origError;
    }
  });
});
