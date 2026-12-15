import { describe, expect, test } from "bun:test";
import type { ReviewSource } from "../src/autofilljob";
import { mergeCapture } from "../src/bank";
import { type FieldInfo, emptyBank } from "../src/types";
import { capturedFields } from "./eval-capture";

const NOW = new Date("2026-12-12T12:00:00.000Z");

function field(label: string, name: string, value: string[]): FieldInfo {
  return { kind: "text", label, name, autocomplete: "", automationId: "", options: [], required: false, value };
}

describe("eval harness capture between steps", () => {
  test("a value Fill wrote keeps its provenance, so the carried bank does not learn Vani's own fill", () => {
    const saved = field("Favourite tool", "tool", ["Hammer"]);
    const bank = mergeCapture(emptyBank(), [saved], "seed.example", NOW).bank;
    const key = Object.keys(bank.answers)[0]!;
    const before = structuredClone(bank.answers[key]!);

    const src: ReviewSource = { info: field("Favourite tool", "toolOnStep1", []), value: ["Hammer"], filledBy: { key, review: false } };
    const caps = capturedFields([src]);
    expect(caps).toHaveLength(1);
    expect(caps[0]!.filledBy).toEqual({ key, review: false });

    const after = mergeCapture(bank, caps, "portal.example", NOW).bank.answers[key]!;
    expect(after.uses).toBe(before.uses);
    expect(after.signatures).toEqual(before.signatures);
  });

  test("a value Fill did not write is captured as the person's, with no provenance", () => {
    const src: ReviewSource = { info: field("Favourite tool", "tool", []), value: ["Saw"] };
    const caps = capturedFields([src, { info: field("Empty", "empty", []), value: ["  "] }]);
    expect(caps).toHaveLength(1);
    expect(caps[0]!.value).toEqual(["Saw"]);
    expect("filledBy" in caps[0]!).toBe(false);
  });
});
