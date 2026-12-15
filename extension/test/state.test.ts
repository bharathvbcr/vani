import { describe, expect, test } from "bun:test";
import { canUseEmbeddedState, extractAssignedJson, MAX_STATE_CHARS, queryChanged, resolveDocumentUrl } from "../src/state";

function stubDoc(matches: Record<string, boolean> = {}): Pick<Document, "querySelector"> {
  return {
    querySelector(sel: string) {
      return sel.split(",").some(part => matches[part.trim()]) ? ({} as Element) : null;
    },
  };
}

describe("extractAssignedJson", () => {
  test("parses __remixContext and __appData containing '};' inside JSON string values", () => {
    const remix = {
      state: {
        loaderData: {
          "routes/$url_token": {
            jobPost: {
              title: "Staff Engineer",
              company_name: "Acme",
              content: "We write code like function f() { return 1; }; and build systems.",
            },
          },
        },
      },
    };
    const rawRemix = `window.__remixContext = ${JSON.stringify(remix)}; console.log("ok");`;
    expect(extractAssignedJson(rawRemix, "__remixContext")).toEqual(remix);

    const appData = {
      organization: { name: "Beta }; Corp" },
      jobBoard: { jobPostings: [{ id: "1", title: "Engineer }; Lead" }] },
    };
    const rawApp = `window.__appData = ${JSON.stringify(appData)};`;
    expect(extractAssignedJson(rawApp, "__appData")).toEqual(appData);
  });

  test("rejects oversized scripts, missing markers, and malformed JSON", () => {
    expect(extractAssignedJson("a".repeat(MAX_STATE_CHARS + 1), "__appData")).toBeNull();
    expect(extractAssignedJson("window.other = {};", "__appData")).toBeNull();
    expect(extractAssignedJson("window.__appData = {bad json};", "__appData")).toBeNull();
  });
});

describe("canUseEmbeddedState", () => {
  test("allows unhydrated initial load and blocks route changes or hydrated DOM", () => {
    const unhydrated = stubDoc({});
    const hydratedRemix = stubDoc({ "tr.job-post": true });
    const hydratedAshby = stubDoc({ ".ashby-job-posting-brief": true });

    expect(canUseEmbeddedState(unhydrated, {
      href: "https://job-boards.greenhouse.io/acme",
      loadedHref: "https://job-boards.greenhouse.io/acme",
    }, "tr.job-post, main.job-post")).toBe(true);

    // Blocks stale state after SPA route change
    expect(canUseEmbeddedState(unhydrated, {
      href: "https://job-boards.greenhouse.io/acme/jobs/123",
      loadedHref: "https://job-boards.greenhouse.io/acme",
    }, "tr.job-post, main.job-post")).toBe(false);

    expect(canUseEmbeddedState(unhydrated, {
      href: "https://jobs.ashbyhq.com/acme/5c561bd0",
      loadedHref: "https://jobs.ashbyhq.com/acme",
    }, ".ashby-job-posting-brief")).toBe(false);

    // Blocks stale state when hydrated DOM is present
    expect(canUseEmbeddedState(hydratedRemix, {
      href: "https://job-boards.greenhouse.io/acme",
      loadedHref: "https://job-boards.greenhouse.io/acme",
    }, "tr.job-post, main.job-post")).toBe(false);

    expect(canUseEmbeddedState(hydratedAshby, {
      href: "https://jobs.ashbyhq.com/acme",
      loadedHref: "https://jobs.ashbyhq.com/acme",
    }, ".ashby-job-posting-brief")).toBe(false);
  });

  test("blocks non-tracking query changes while allowing fragments, parameter reordering, and tracking params", () => {
    const doc = stubDoc({});
    const base = "https://job-boards.greenhouse.io/acme";

    // Blocks client-side pagination and filter query changes
    expect(canUseEmbeddedState(doc, { href: `${base}?page=2`, loadedHref: base })).toBe(false);
    expect(canUseEmbeddedState(doc, { href: `${base}?departments[]=123`, loadedHref: base })).toBe(false);
    expect(canUseEmbeddedState(doc, { href: `${base}?keyword=go`, loadedHref: base })).toBe(false);

    // Direct load of a paginated or filtered URL matches its SSR state
    expect(canUseEmbeddedState(doc, { href: `${base}?page=2`, loadedHref: `${base}?page=2` })).toBe(true);

    // Allows fragment-only changes
    expect(canUseEmbeddedState(doc, { href: `${base}#jobs`, loadedHref: base })).toBe(true);
    expect(canUseEmbeddedState(doc, { href: `${base}?page=2#top`, loadedHref: `${base}?page=2` })).toBe(true);

    // Allows parameter reordering
    expect(canUseEmbeddedState(doc, {
      href: `${base}?keyword=go&page=2`,
      loadedHref: `${base}?page=2&keyword=go`,
    })).toBe(true);

    // Allows tracking parameter additions/changes (case-insensitive)
    expect(canUseEmbeddedState(doc, {
      href: `${base}?utm_source=linkedin&utm_medium=social&gclid=1&fbclid=2&msclkid=3&ref=abc&refid=def&trk=xyz&trackingid=9&gh_src=gh1&source=careers&UTM_CAMPAIGN=fall`,
      loadedHref: base,
    })).toBe(true);

    // Preserves repeated array parameter multiplicity while ignoring order
    expect(canUseEmbeddedState(doc, {
      href: `${base}?departments[]=1&departments[]=2`,
      loadedHref: `${base}?departments[]=1`,
    })).toBe(false);
    expect(canUseEmbeddedState(doc, {
      href: `${base}?departments[]=1&departments[]=1`,
      loadedHref: `${base}?departments[]=1`,
    })).toBe(false);
    expect(canUseEmbeddedState(doc, {
      href: `${base}?departments[]=2&departments[]=1`,
      loadedHref: `${base}?departments[]=1&departments[]=2`,
    })).toBe(true);

    // Malformed or non-HTTP URLs fall back to string equality without throwing
    expect(queryChanged("about:srcdoc", "about:srcdoc")).toBe(false);
    expect(queryChanged("about:srcdoc", "about:blank")).toBe(true);
    expect(queryChanged("not a url", base)).toBe(true);
    expect(queryChanged(base, "not a url")).toBe(true);
    expect(queryChanged(base, undefined)).toBe(false);
    expect(canUseEmbeddedState(doc, { href: "about:srcdoc", loadedHref: "about:srcdoc" })).toBe(true);
    expect(canUseEmbeddedState(doc, { href: "about:srcdoc", loadedHref: "about:blank" })).toBe(false);
  });
});

describe("resolveDocumentUrl", () => {
  test("resolves candidate against base and falls back to base, ignoring globalThis.location", () => {
    const prevLocation = (globalThis as Record<string, unknown>).location;
    (globalThis as Record<string, unknown>).location = { href: "https://listing-tab.example.com/jobs" };
    try {
      const base = "https://job-boards.greenhouse.io/acme/jobs/5183044008";
      expect(resolveDocumentUrl("/acme/jobs/999", base)).toBe("https://job-boards.greenhouse.io/acme/jobs/999");
      expect(resolveDocumentUrl("https://boards.greenhouse.io/acme/jobs/5183044008", base)).toBe("https://boards.greenhouse.io/acme/jobs/5183044008");
      expect(resolveDocumentUrl(undefined, base)).toBe(base);
      expect(resolveDocumentUrl(null, base)).toBe(base);
      expect(resolveDocumentUrl("", base)).toBe(base);
      expect(resolveDocumentUrl("javascript:alert(1)", base)).toBe(base);
      expect(resolveDocumentUrl("javascript:alert(1)", "javascript:void(0)")).toBe("");
    } finally {
      if (prevLocation === undefined) delete (globalThis as Record<string, unknown>).location;
      else (globalThis as Record<string, unknown>).location = prevLocation;
    }
  });
});
