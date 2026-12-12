import { describe, expect, test } from "bun:test";
import { accentFoldGo, accentTable } from "../scripts/accentfold-table";

describe("vani's accent table (internal/textfold/accentfold.go)", () => {
  test("is what this engine's NFKD gives: regenerate with bun scripts/accentfold-table.ts --write", async () => {
    const committed = await Bun.file(new URL("../../internal/textfold/accentfold.go", import.meta.url)).text();
    expect(committed).toBe(accentFoldGo());
  });
  test("covers letters past Latin: Greek, Cyrillic, Devanagari", () => {
    const m = new Map(accentTable());
    expect(m.get(0x3ac)).toBe("\u03b1"); // ά
    expect(m.get(0x439)).toBe("\u0438"); // й
    expect(m.get(0x958)).toBe("\u0915"); // क़
    expect(m.get(0xe9)).toBe("e");
    // Compatibility letters with no mark in their NFKD (the Latin table before this one held them too).
    expect(m.get(0x133)).toBe("ij"); // ĳ
    expect(m.get(0x17f)).toBe("s"); // ſ
    expect(m.get(0x1c7)).toBe("LJ"); // Ǉ
    expect(m.has(0xac00)).toBe(false); // Hangul syllables are read whole
  });
});
