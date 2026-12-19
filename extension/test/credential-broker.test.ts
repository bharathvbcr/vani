import { describe, expect, test } from "bun:test";
import { checkSender, checkToBackground, senderContext } from "../src/messages";
import { requestOriginCredential } from "../src/store";

describe("credentialGet message sender policy", () => {
  const ownURL = "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/";

  test("accepts credentialGet from topFrame on https origin", () => {
    const checked = checkToBackground({ type: "credentialGet" });
    expect("msg" in checked).toBe(true);
    if (!("msg" in checked)) return;
    const ctx = senderContext(
      { tab: { id: 7, url: "https://acme.myworkdayjobs.com/login" }, url: "https://acme.myworkdayjobs.com/login", frameId: 0 },
      ownURL,
    );
    expect(checkSender(checked.msg, ctx)).toBeNull();
  });

  test("accepts credentialGet from same-origin subframe", () => {
    const checked = checkToBackground({ type: "credentialGet" });
    expect("msg" in checked).toBe(true);
    if (!("msg" in checked)) return;
    const ctx = senderContext(
      { tab: { id: 7, url: "https://acme.myworkdayjobs.com/apply" }, url: "https://acme.myworkdayjobs.com/signin-frame", frameId: 2 },
      ownURL,
    );
    expect(checkSender(checked.msg, ctx)).toBeNull();
  });

  test("refuses credentialGet from cross-origin subframe", () => {
    const checked = checkToBackground({ type: "credentialGet" });
    expect("msg" in checked).toBe(true);
    if (!("msg" in checked)) return;
    const ctx = senderContext(
      { tab: { id: 7, url: "https://acme.myworkdayjobs.com/apply" }, url: "https://evil.example.test/signin", frameId: 2 },
      ownURL,
    );
    expect(checkSender(checked.msg, ctx)?.code).toBe("bad_request");
  });

  test("refuses credentialGet from popup, extensionTab, or unknown sender", () => {
    const checked = checkToBackground({ type: "credentialGet" });
    expect("msg" in checked).toBe(true);
    if (!("msg" in checked)) return;
    const popupCtx = senderContext({ url: `${ownURL}popup.html` }, ownURL);
    const extTabCtx = senderContext({ tab: { id: 1, url: `${ownURL}popup.html` }, url: `${ownURL}popup.html`, frameId: 0 }, ownURL);
    const unknownCtx = senderContext({ url: "https://other.example.test" }, ownURL);
    expect(checkSender(checked.msg, popupCtx)?.code).toBe("bad_request");
    expect(checkSender(checked.msg, extTabCtx)?.code).toBe("bad_request");
    expect(checkSender(checked.msg, unknownCtx)?.code).toBe("bad_request");
  });

  test("refuses credentialGet carrying page-supplied url or tabId", () => {
    const withUrl = checkToBackground({ type: "credentialGet", url: "https://other.example.test" });
    const withTab = checkToBackground({ type: "credentialGet", tabId: 5 });
    const ctx = senderContext(
      { tab: { id: 7, url: "https://acme.myworkdayjobs.com/login" }, url: "https://acme.myworkdayjobs.com/login", frameId: 0 },
      ownURL,
    );
    if ("msg" in withUrl) expect(checkSender(withUrl.msg, ctx)?.code).toBe("bad_request");
    if ("msg" in withTab) expect(checkSender(withTab.msg, ctx)?.code).toBe("bad_request");
  });
});

describe("requestOriginCredential one-shot native broker", () => {
  test("browser-only mode pauses cleanly with browser_only and never touches native transport or storage", async () => {
    let transportCalls = 0;
    const storageWrites: unknown[] = [];
    const prevChrome = (globalThis as { chrome?: unknown }).chrome;
    (globalThis as { chrome?: unknown }).chrome = {
      storage: {
        local: { set: async (x: unknown) => { storageWrites.push(x); }, get: async () => ({}) },
        session: { set: async (x: unknown) => { storageWrites.push(x); }, get: async () => ({}) },
      },
    };
    try {
      const res = await requestOriginCredential("https://acme.myworkdayjobs.com", {
        mode: async () => "browser",
        transport: async () => { transportCalls++; return {}; },
      });
      expect(res).toEqual({
        ok: false,
        code: "browser_only",
        error: "Mac Keychain broker requires Vani Apply Mac app.",
      });
      expect(transportCalls).toBe(0);
      expect(storageWrites).toEqual([]);
    } finally {
      (globalThis as { chrome?: unknown }).chrome = prevChrome;
    }
  });

  test("mac-app mode forwards exact origin over native transport and never writes credentials to browser storage", async () => {
    const sent: unknown[] = [];
    const storageWrites: unknown[] = [];
    const prevChrome = (globalThis as { chrome?: unknown }).chrome;
    (globalThis as { chrome?: unknown }).chrome = {
      storage: {
        local: { set: async (x: unknown) => { storageWrites.push(x); }, get: async () => ({}) },
        session: { set: async (x: unknown) => { storageWrites.push(x); }, get: async () => ({}) },
      },
    };
    try {
      const res = await requestOriginCredential("https://acme.myworkdayjobs.com", {
        mode: async () => "mac-app",
        transport: async msg => {
          sent.push(msg);
          return {
            found: true,
            origin: "https://acme.myworkdayjobs.com",
            username: "applicant@example.test",
            password: "synthetic-keychain-pass",
          };
        },
      });
      expect(sent).toEqual([{ op: "credentialGet", origin: "https://acme.myworkdayjobs.com" }]);
      expect(res).toEqual({
        ok: true,
        found: true,
        origin: "https://acme.myworkdayjobs.com",
        username: "applicant@example.test",
        password: "synthetic-keychain-pass",
      });
      expect(storageWrites).toEqual([]);
    } finally {
      (globalThis as { chrome?: unknown }).chrome = prevChrome;
    }
  });

  test("fails closed when native reply origin does not match requested origin", async () => {
    const res = await requestOriginCredential("https://acme.myworkdayjobs.com", {
      mode: async () => "mac-app",
      transport: async () => ({
        found: true,
        origin: "https://other.myworkdayjobs.com",
        username: "applicant@example.test",
        password: "synthetic-keychain-pass",
      }),
    });
    expect(res.ok).toBe(false);
    if (!res.ok) expect(res.code).toBe("unavailable");
  });

  test("fails closed on user_denied and malformed origins", async () => {
    const denied = await requestOriginCredential("https://acme.myworkdayjobs.com", {
      mode: async () => "mac-app",
      transport: async () => ({ error: "Keychain access was denied", code: "user_denied" }),
    });
    expect(denied).toEqual({ ok: false, code: "user_denied", error: "Keychain access was denied" });

    const withPath = await requestOriginCredential("https://acme.myworkdayjobs.com/login", {
      mode: async () => "mac-app",
      transport: async () => { throw new Error("must not be called"); },
    });
    expect(withPath.ok).toBe(false);
    if (!withPath.ok) expect(withPath.code).toBe("bad_request");
  });
});
