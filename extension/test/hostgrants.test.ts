import { describe, expect, test } from "bun:test";
import {
  collectCrossOriginIframeOrigins,
  dynamicScriptId,
  formatHostGrantPrompt,
  normalizeGrantOrigins,
  originToMatchPattern,
  patternCoveredByStatic,
  syncAddedHostPermissions,
  syncRemovedHostPermissions,
  unscriptedIframeOrigins,
} from "../src/hostgrants";
import { unreadSite } from "../src/jobsites";
import { detectPortal } from "../src/portal";
import { isScanReply } from "../src/messages";

function fakeIframeDoc(srcs: Array<string | null>) {
  return {
    querySelectorAll: () => srcs.map(src => ({ getAttribute: (name: string) => (name === "src" ? src : null) })),
  };
}

describe("cross-origin iframe origin collection", () => {
  test("collects unique cross-origin https:// iframe origins and ignores same-origin, http, about:blank, and invalid src", () => {
    const doc = fakeIframeDoc([
      "https://apply.custom-ats.example/embed/123",
      "https://careers.acme.com/same-origin-frame",
      "/relative/path",
      "http://insecure.example/form",
      "about:blank",
      "javascript:void(0)",
      "https://apply.custom-ats.example/other",
      "https://forms.partner-ats.io/apply?job=42",
      "not a valid url://??",
      null,
    ]);
    expect(collectCrossOriginIframeOrigins(doc, "https://careers.acme.com")).toEqual([
      "https://apply.custom-ats.example",
      "https://forms.partner-ats.io",
    ]);
  });

  test("unscriptedIframeOrigins filters out origins already registered in frameRegistry", () => {
    expect(
      unscriptedIframeOrigins(
        ["https://boards.greenhouse.io", "https://apply.custom-ats.example"],
        ["https://careers.acme.com", "https://boards.greenhouse.io"],
      ),
    ).toEqual(["https://apply.custom-ats.example"]);
  });

  test("ScanReply validator accepts optional iframeOrigins and rejects malformed values", () => {
    expect(isScanReply({ fields: 0, matched: 0, host: "careers.acme.com", disabled: false, iframeOrigins: ["https://apply.custom-ats.example"] })).toBe(true);
    expect(isScanReply({ fields: 0, matched: 0, host: "careers.acme.com", disabled: false, iframeOrigins: [42] })).toBe(false);
  });
});

describe("optional host grant normalization and dynamic registration", () => {
  test("originToMatchPattern normalizes https URLs and rejects non-https or wildcard hosts", () => {
    expect(originToMatchPattern("https://careers.acme.com/jobs/123")).toBe("https://careers.acme.com/*");
    expect(originToMatchPattern("https://careers.acme.com/*")).toBe("https://careers.acme.com/*");
    expect(originToMatchPattern("https://*/*")).toBeNull();
    expect(originToMatchPattern("https://*.acme.com/*")).toBeNull();
    expect(originToMatchPattern("http://careers.acme.com/jobs")).toBeNull();
    expect(originToMatchPattern("chrome://extensions")).toBeNull();
  });

  test("patternCoveredByStatic matches exact and wildcard static manifest patterns", () => {
    const statics = ["https://jobs.lever.co/*", "https://*.taleo.net/*", "https://*.myworkday.com/*"];
    expect(patternCoveredByStatic("https://jobs.lever.co/*", statics)).toBe(true);
    expect(patternCoveredByStatic("https://acme.taleo.net/*", statics)).toBe(true);
    expect(patternCoveredByStatic("https://wd5.myworkday.com/*", statics)).toBe(true);
    expect(patternCoveredByStatic("https://nottaleo.net/*", statics)).toBe(false);
    expect(patternCoveredByStatic("https://careers.acme.com/*", statics)).toBe(false);
  });

  test("normalizeGrantOrigins filters static patterns, wildcards, and duplicates", () => {
    const statics = ["https://*.oraclecloud.com/*"];
    expect(
      normalizeGrantOrigins(
        ["https://careers.acme.com/*", "https://careers.acme.com/apply", "https://fa.oraclecloud.com/*", "https://*/*", "<all_urls>"],
        statics,
      ),
    ).toEqual(["https://careers.acme.com/*"]);
  });

  test("dynamicScriptId produces deterministic ASCII IDs", () => {
    expect(dynamicScriptId("https://careers.acme.com/*")).toBe("vani-opt-careers.acme.com");
    expect(dynamicScriptId("https://careers.acme.com:8443/*")).toBe("vani-opt-careers.acme.com_8443");
  });

  test("syncAddedHostPermissions and syncRemovedHostPermissions fall back safely when Safari lacks dynamic registration APIs", async () => {
    expect(await syncAddedHostPermissions(undefined, ["https://careers.acme.com/*"], [])).toEqual({
      supported: false,
      registered: [],
    });
    expect(await syncRemovedHostPermissions({}, ["https://careers.acme.com/*"])).toEqual({
      supported: false,
      unregistered: [],
    });
  });

  test("formatHostGrantPrompt describes top site, embedded iframe, or both", () => {
    const both = formatHostGrantPrompt("https://careers.acme.com/*", ["https://apply.custom-ats.example/*"]);
    expect(both.text).toContain("careers.acme.com");
    expect(both.text).toContain("apply.custom-ats.example");
    expect(both.button).toBe("Enable site & embed");

    const embedOnly = formatHostGrantPrompt(null, ["https://apply.custom-ats.example/*"]);
    expect(embedOnly.text).toContain("apply.custom-ats.example");
    expect(embedOnly.button).toBe("Enable embedded form");

    const topOnly = formatHostGrantPrompt("https://careers.acme.com/*", []);
    expect(topOnly.text).toContain("careers.acme.com");
    expect(topOnly.button).toBe("Enable on this site");
  });

  test("Glassdoor and Naukri remain excluded from page reading even if host permission is granted", () => {
    expect(unreadSite("www.glassdoor.com")?.id).toBe("glassdoor");
    expect(unreadSite("www.naukri.com")?.id).toBe("naukri");
    expect(detectPortal(null, "https://www.glassdoor.com/Job/jobs.htm").id).toBe("glassdoor");
    expect(detectPortal(null, "https://www.naukri.com/engineer-jobs").id).toBe("naukri");
  });
});
