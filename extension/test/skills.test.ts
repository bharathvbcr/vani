// Skills as a basic (intents.ts "Skills", basics.ts listValues) and the shortcut label a Mac keyboard reads. Synthetic values only.
import { describe, expect, test } from "bun:test";
import { BASICS, basicsFields, listValues, MAX_LIST_ITEMS } from "../src/basics";
import { intentOf } from "../src/intents";
import { valueChoice } from "../src/match";
import { fillShortcutLabel, isMacPlatform } from "../src/pageui";
import type { Answer, FieldInfo } from "../src/types";

describe("the Skills intent", () => {
  test("skill questions, as forms word them", () => {
    for (const l of ["Skills", "Type to Add Skills", "Skills*", "Key Skills", "Technical Skills", "Your skills", "Skill set", "Skillsets", "Skills and Expertise", "Top skills (optional)"]) {
      expect([l, intentOf(l)]).toEqual([l, "skills"]);
    }
  });
  test("questions that only mention skills are not the list", () => {
    for (const l of ["How many years of experience do you have with these skills?", "Describe your skills", "Which skills make you a fit for this role?",
      "Skillsets (hold ctrl for multi select) this will help map you to future roles", "Skills (vani section 2)", ""]) {
      expect([l, intentOf(l)]).toEqual([l, ""]);
    }
  });
});

describe("listValues", () => {
  test("comma, semicolon and line separated; trimmed; repeats in any case dropped", () => {
    expect(listValues(" Go, Rust ;python\nGO,, ,  Machine   Learning ")).toEqual(["Go", "Rust", "python", "Machine Learning"]);
  });
  test("empty and oversized", () => {
    expect(listValues("")).toEqual([]);
    expect(listValues(" , ; \n")).toEqual([]);
    expect(listValues(Array.from({ length: 100 }, (_, i) => `s${i}`).join(","))).toHaveLength(MAX_LIST_ITEMS);
    expect(listValues("x".repeat(500))[0]).toHaveLength(80);
  });
});

describe("the Skills basic", () => {
  const skills = BASICS.find(b => b.label === "Skills")!;
  test("is a list in the work group", () => { expect({ group: skills.group, list: skills.list }).toEqual({ group: "work", list: true }); });
  test("saves one value per skill", () => {
    const f = basicsFields({ [skills.id]: "Go, Rust, SQL" }).find(x => x.label === "Skills")!;
    expect(f.value).toEqual(["Go", "Rust", "SQL"]);
  });
  test("only separators neither saves nor clears the list; an emptied box clears it", () => {
    expect(basicsFields({ [skills.id]: " ,,; " }, { [skills.id]: "Go, Rust" }).find(x => x.label === "Skills")).toBeUndefined();
    expect(basicsFields({ [skills.id]: "" }, { [skills.id]: "Go, Rust" }).find(x => x.label === "Skills")?.value).toEqual([]);
  });
  test("the saved list typed again in other spacing is no change; a new skill is", () => {
    expect(basicsFields({ [skills.id]: "Go,Rust" }, { [skills.id]: "Go, Rust" }).find(x => x.label === "Skills")).toBeUndefined();
    expect(basicsFields({ [skills.id]: "Go, Rust, SQL" }, { [skills.id]: "Go, Rust" }).find(x => x.label === "Skills")?.value).toEqual(["Go", "Rust", "SQL"]);
  });
});

describe("how a saved skills list fills", () => {
  const a: Answer = { key: "skills", labels: ["skills"], kind: "select", value: ["Go", "Rust", "SQL"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-08T00:00:00Z", review: false };
  const f = (over: Partial<FieldInfo>): FieldInfo => ({ kind: "select", label: "Type to Add Skills", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over });
  test("a chip picker takes every skill", () => { expect(valueChoice(f({ multi: true }), a)?.value).toEqual(["Go", "Rust", "SQL"]); });
  test("a text box takes them joined", () => { expect(valueChoice(f({ kind: "text", label: "Skills" }), a)?.value).toEqual(["Go, Rust, SQL"]); });
  test("a checkbox list ticks the skills it offers", () => {
    expect(valueChoice(f({ kind: "checkbox", options: ["Go", "Java", "SQL"] }), a)?.value).toEqual(["Go", "SQL"]);
  });
});

describe("the Fill shortcut label", () => {
  test("a Mac reads Option, others Alt", () => {
    expect(fillShortcutLabel(true)).toBe("\u2325\u21e7F");
    expect(fillShortcutLabel(false)).toBe("Alt+Shift+F");
  });
  test("platform detection", () => {
    expect(isMacPlatform({ userAgentData: { platform: "macOS" } })).toBe(true);
    expect(isMacPlatform({ platform: "MacIntel" })).toBe(true);
    expect(isMacPlatform({ userAgent: "Mozilla/5.0 (iPad; CPU OS 18_0 like Mac OS X)" })).toBe(true);
    expect(isMacPlatform({ platform: "Win32" })).toBe(false);
    expect(isMacPlatform({})).toBe(false);
    expect(isMacPlatform(null)).toBe(false);
  });
});
