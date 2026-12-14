// The Mac app binds a used cover letter under CoverBinding.targets(url, applyURL); the extension asks
// coverGet with coverKey(page). Both replay vectors/cover-binding.json (CoverBindingTests.swift is the
// twin), so the two sides cannot drift apart again (docs/FOLLOWUPS.md: letters were bound under the
// Vani job key and never reached the browser).
import { describe, expect, test } from "bun:test";
import { coverKey } from "../src/cover";
import vectors from "./vectors/cover-binding.json";

interface Case { name: string; url: string | null; applyURL: string | null; keys: string[]; skipped: number; pages: string[] }

describe("cover-letter binding keys (shared with the Mac app)", () => {
  const cases = vectors.cases as Case[];

  test("the vector file is not truncated", () => {
    expect(cases.length).toBeGreaterThanOrEqual(5);
  });

  for (const c of cases) {
    test(`${c.name}: the extension reduces each address to the keys the Mac app binds`, () => {
      const keys: string[] = [];
      let skipped = 0;
      for (const raw of [c.url, c.applyURL]) {
        if (raw === null || raw.trim() === "") continue;
        const k = coverKey(raw);
        if (k === null) skipped++;
        else if (!keys.includes(k)) keys.push(k);
      }
      expect(keys).toEqual(c.keys);
      expect(skipped).toBe(c.skipped);
    });

    test(`${c.name}: every page the letter is asked from finds a bound key`, () => {
      for (const page of c.pages) expect(c.keys).toContain(coverKey(page));
    });
  }
});
