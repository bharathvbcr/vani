// Review findings on PR #43, each with vani's twin in internal/autofill/personal_review43_test.go. Synthetic values only.
import { describe, expect, test } from "bun:test";
import { holdsIdentifying, identifyingWords, personalAnswer, residenceWording } from "../src/autofilljob";
import type { Answer } from "../src/types";

const answer = (key: string, labels: string[], value: string[], kind: Answer["kind"] = "text"): Answer =>
  ({ key, labels, kind, value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-09T00:00:00Z", review: false });

describe("a residence wording withholds its answer", () => {
  test("as vani reads it (residence_wordings)", async () => {
    const v = await Bun.file(new URL("./vectors/personal-containment.json", import.meta.url)).json() as { residence_wordings: { text: string; residence: boolean }[] };
    expect(v.residence_wordings.length).toBeGreaterThan(5);
    for (const c of v.residence_wordings) expect([c.text, residenceWording(c.text)]).toEqual([c.text, c.residence]);
  });
  test("an answer to Where do you live? is personal", () => {
    expect(personalAnswer(answer("q_1", ["Where do you live?"], ["Zqtown"]))).toBe(true);
    expect(personalAnswer(answer("years of go", ["Years of Go"], ["7"]))).toBe(false);
  });
});

describe("the identifying words fail closed past their bound", () => {
  const bank = (n: number): Answer[] => Array.from({ length: n }, (_, i) => answer(`q_${i}`, ["Email"], [`zqcontact${i}value`]));
  test("under the bound the last value is found, and everyday text holds none", () => {
    const ids = identifyingWords(bank(2000));
    expect(holdsIdentifying("write to zqcontact1999value", ids)).toBe(true);
    expect(holdsIdentifying("Years of Go", ids)).toBe(false);
  });
  test("past it, every non-empty text holds one", () => {
    const ids = identifyingWords(bank(2001));
    expect(holdsIdentifying("Years of Go", ids)).toBe(true);
    expect(holdsIdentifying("  ", ids)).toBe(false);
  });
});

describe("a name's words are read as words", () => {
  test("punctuation beside a part of the name does not hide it", () => {
    const ids = identifyingWords([answer("q_1", ["Full name"], ["Zqeda, Zqlovel"])]);
    expect(holdsIdentifying("Thanks Zqeda", ids)).toBe(true);
    expect(holdsIdentifying("zqlovel", ids)).toBe(true);
  });
});

describe("accents and decomposed spellings (accent-fold.json, vani reads the same file)", () => {
  test("a decomposed spelling of a saved name is found", async () => {
    const v = await Bun.file(new URL("./vectors/accent-fold.json", import.meta.url)).json() as { texts: { text: string; words: string }[] };
    expect(v.texts.length).toBeGreaterThan(5);
    for (const c of v.texts) {
      const want = c.words;
      if (want.length >= 3) expect([c.text, holdsIdentifying(c.text, [want])]).toEqual([c.text, true]);
    }
    const ids = identifyingWords([answer("q_1", ["Full name"], ["Zq\u00e9da Zqlovel"])]);
    expect(holdsIdentifying("Hello Zqe\u0301da", ids)).toBe(true);
  });
});

describe("a field named for a residence", () => {
  test("is withheld whatever its label says", () => {
    for (const n of ["hometown", "current_city", "cityOfResidence"]) expect([n, residenceWording(n)]).toEqual([n, true]);
    expect(residenceWording("yearsOfGo")).toBe(false);
  });
});

describe("the engine's NFKC still agrees with vani's compatFold vector", () => {
  test("compat-fold.json", async () => {
    const v = await Bun.file(new URL("./vectors/compat-fold.json", import.meta.url)).json() as { cases: { in: string; nfkc: string }[] };
    expect(v.cases.length).toBeGreaterThan(800);
    for (const c of v.cases) expect([c.in, c.in.normalize("NFKC")]).toEqual([c.in, c.nfkc]);
  });
});
