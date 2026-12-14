import { describe, expect, test } from "bun:test";
import { type LdBudget, collectJsonLdPostings, formatJsonLdLocation, isJobPostingType } from "../src/jsonld";

const post = (n: number) => ({ "@type": "JobPosting", title: "Engineer " + n });

describe("jsonld.ts (the one collector jobinfo, detail and scraper share)", () => {
  test("finds postings in arrays, @graph and ItemList, and counts the ones past the budget", () => {
    const out: Record<string, unknown>[] = [];
    const budget: LdBudget = { left: 3, over: 0 };
    collectJsonLdPostings([post(1), { "@graph": [post(2), { "@type": "ItemList", itemListElement: [{ item: post(3) }, post(4), "text", null] }] }, post(5)], out, budget);
    expect(out.map(p => p.title)).toEqual(["Engineer 1", "Engineer 2", "Engineer 3"]);
    expect(budget).toEqual({ left: 0, over: 2 });
  });

  test("stops at depth 6 and ignores non-objects", () => {
    let deep: unknown = post(1);
    for (let i = 0; i < 8; i++) deep = { "@graph": deep };
    const out: Record<string, unknown>[] = [];
    collectJsonLdPostings(deep, out, { left: 5, over: 0 });
    expect(out).toEqual([]);
    collectJsonLdPostings("x", out, { left: 5, over: 0 });
    collectJsonLdPostings(null, out, { left: 5, over: 0 });
    expect(out).toEqual([]);
  });

  test("a type array that names JobPosting counts", () => {
    expect(isJobPostingType(["Thing", "JobPosting"])).toBe(true);
    expect(isJobPostingType("jobposting")).toBe(false);
  });

  test("places: dedupe, bounded to 200, TELECOMMUTE fallback, caller's tidy", () => {
    expect(formatJsonLdLocation([{ name: "Austin, TX" }, "Austin, TX", { address: { addressLocality: "Berlin", addressCountry: "DE" } }])).toBe("Austin, TX; Berlin, DE");
    expect(formatJsonLdLocation(undefined, "telecommute")).toBe("Remote");
    expect(formatJsonLdLocation(undefined, undefined)).toBe("");
    const many = Array.from({ length: 500 }, (_, i) => "City" + i);
    expect(formatJsonLdLocation(many).split("; ").length).toBe(200);
    expect(formatJsonLdLocation("Austin", "TELECOMMUTE", () => "")).toBe("Remote");
    expect(formatJsonLdLocation("Austin", undefined, s => s.toUpperCase())).toBe("AUSTIN");
  });
});
