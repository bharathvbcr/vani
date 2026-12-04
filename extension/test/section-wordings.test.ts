// A later entry of a repeated section reads through the other wordings of its question (match.ts otherWordingEntries):
// "Degree (vani section 2)" finds the answer saved as "degree type vani section 2".
import { describe, expect, test } from "bun:test";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";
import { matchField } from "../src/match";
import { assignSections } from "../src/sections";
import { intentOf } from "../src/intents";

const NOW = new Date("2026-10-18T12:00:00Z");

function ans(key: string, value: string, labels: string[] = [key], over: Partial<Answer> = {}): Answer {
  return { key, labels, kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-01T00:00:00.000Z", review: false, ...over };
}
function bankOf(...as: Answer[]) {
  const b = emptyBank();
  for (const a of as) b.answers[a.key] = a;
  return b;
}
function field(label: string, over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over };
}
const read = (label: string, bank: ReturnType<typeof bankOf>) => matchField(field(label), bank, "x.example", NOW.getTime());

const DEGREE = () => [
  ans("degree type", "Entry One Degree", ["degree type", "degree"]),
  ans("degree type vani section 2", "Entry Two Degree", ["degree type vani section 2"]),
  ans("degree type vani section 3", "Entry Three Degree", ["degree type vani section 3"]),
];

describe("section entries read through another wording of the question", () => {
  test("the page's wording is a label of entry 1: entry 2 is the answer saved under the key's entry 2", () => {
    const bank = bankOf(...DEGREE());
    const m = read("Degree (vani section 2)", bank);
    expect(m?.value).toEqual(["Entry Two Degree"]);
    expect(m?.answer.key).toBe("degree type vani section 2");
    // Another wording is a borrowed reading, not the page's own: the fill is yellow, so it is looked at.
    expect(m?.review).toBe(true);
  });

  test("the page's wording is the key itself: the label-only entry is found too", () => {
    const bank = bankOf(ans("degree type", "One", ["degree type", "degree"]), ans("degree vani section 2", "Two", ["degree vani section 2"]));
    expect(read("Degree Type (vani section 2)", bank)?.value).toEqual(["Two"]);
  });

  test("entry N finds entry N, never another", () => {
    const bank = bankOf(...DEGREE());
    expect(read("Degree (vani section 3)", bank)?.value).toEqual(["Entry Three Degree"]);
    expect(read("Degree (vani section 4)", bank)).toBeNull();
  });

  test("entry 1 keeps entry 1's answer", () => {
    expect(read("Degree", bankOf(...DEGREE()))?.value).toEqual(["Entry One Degree"]);
  });

  test("entry 2 is never filled with entry 1's value when entry 2 was not saved", () => {
    const bank = bankOf(ans("degree type", "Entry One Degree", ["degree type", "degree"]));
    expect(read("Degree (vani section 2)", bank)).toBeNull();
    expect(read("Degree (vani section 7)", bank)).toBeNull();
  });

  test("a wording no answer has finds nothing, and no value is invented", () => {
    const bank = bankOf(...DEGREE());
    expect(read("Honours Classification (vani section 2)", bank)).toBeNull();
  });

  test("another question's entry 2 is not borrowed", () => {
    const bank = bankOf(ans("degree type", "One", ["degree type", "degree"]), ans("school vani section 2", "Example University", ["school vani section 2"]));
    expect(read("Degree (vani section 2)", bank)).toBeNull();
  });

  test("an exact entry answer still outranks the cross-wording one", () => {
    const bank = bankOf(...DEGREE(), ans("degree vani section 2", "Exact Two", ["degree vani section 2"]));
    expect(read("Degree (vani section 2)", bank)?.value).toEqual(["Exact Two"]);
  });

  test("the page cannot forge a marker: a label ending in the reserved words is stripped before matching", () => {
    const bank = bankOf(...DEGREE());
    const f = field("Degree (vani section 3)");
    assignSections([f]); // the only field of its kind and wording: entry 1, marker removed
    expect(f.label).toBe("Degree");
    expect(matchField(f, bank, "x.example", NOW.getTime())?.value).toEqual(["Entry One Degree"]);
    // A doubled marker is stripped down to the plain question too.
    const g = field("Degree (vani section 2) (vani section 3)");
    assignSections([g]);
    expect(g.label).toBe("Degree");
  });

  test("a marked wording in the bank is an entry, not a question another entry reads through", () => {
    const bank = bankOf(ans("degree type", "One", ["degree type", "degree vani section 2"]), ans("degree vani section 2 vani section 2", "Nested", ["x"]));
    expect(read("Degree (vani section 2)", bank)?.value).not.toEqual(["Nested"]);
  });

  test("empty and oversized labels", () => {
    const bank = bankOf(...DEGREE());
    expect(read("(vani section 2)", bank)).toBeNull();
    expect(read("", bank)).toBeNull();
    const long = "degree ".repeat(80) + "(vani section 2)";
    expect(() => read(long, bank)).not.toThrow();
    expect(read(long, bank)?.answer.key).not.toBe("degree type vani section 2");
  });

  test("a secret answer is never reached through another wording", () => {
    const bank = bankOf(ans("degree type", "One", ["degree type", "degree"]), ans("degree type vani section 2", "Hidden", ["degree type vani section 2"], { sensitivity: "secret" }));
    expect(read("Degree (vani section 2)", bank)).toBeNull();
  });

  test("a borrowed entry that cannot map the field's options does not end the search: a later candidate can still fill (yellow)", () => {
    const bank = bankOf(
      ans("degree type", "One", ["degree type", "degree"]),
      ans("degree type vani section 2", "Doctorate", ["degree type vani section 2"]),
      ans("the degree vani section 2", "Master of Science", ["the degree vani section 2"]),
    );
    const f = field("Degree (vani section 2)", { kind: "select", options: ["Bachelor of Science", "Master of Science"] });
    const m = matchField(f, bank, "x.example", NOW.getTime());
    expect(m?.value).toEqual(["Master of Science"]);
  });

  test("a borrowed entry that maps is found and is always checked, whatever it says", () => {
    const bank = bankOf(ans("degree type", "One", ["degree type", "degree"]), ans("degree type vani section 2", "Master of Science", ["degree type vani section 2"]));
    const m = matchField(field("Degree (vani section 2)", { kind: "select", options: ["Bachelor of Science", "Master of Science"] }), bank, "x.example", NOW.getTime());
    expect(m?.value).toEqual(["Master of Science"]);
    expect(m?.review).toBe(true);
    expect(m!.score).toBeLessThan(0.85);
  });

  test("an intent's wordings count as the same question", () => {
    // "Where will you work from" and "your location" are one intent; entry 2 of one finds entry 2 saved under the other.
    expect(intentOf("Where are you located")).toBe(intentOf("Your current location"));
    const bank = bankOf(ans("where are you located", "Springfield", ["where are you located"]), ans("your current location", "Springfield", ["your current location"]), ans("your current location vani section 2", "Shelbyville", ["your current location vani section 2"]));
    expect(read("Where are you located (vani section 2)", bank)?.value).toEqual(["Shelbyville"]);
    expect(read("Where are you located (vani section 3)", bank)).toBeNull();
  });
});
