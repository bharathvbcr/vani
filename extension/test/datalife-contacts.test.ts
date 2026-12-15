import { describe, expect, test } from "bun:test";
import { mergeContactsForExport, readGet } from "../src/contacts";

const NOW = "2026-12-14T00:00:00.000Z";

describe("mergeContactsForExport", () => {
  test("merges a value and does not count a contact that was never stored", () => {
    const r = mergeContactsForExport({}, [["email", readGet({ text: "jane@example.invalid" })], ["phone", readGet({ error: "not stored" })]], NOW);
    expect(r.unreachable).toBe(0);
    expect(r.answers.email?.value).toEqual(["jane@example.invalid"]);
    expect(r.answers.phone).toBeUndefined();
  });

  test("every other status counts as a failure, so the export is reported incomplete", () => {
    const replies = [
      ["email", readGet(null)], // the message failed
      ["phone", readGet({ error: "host exploded" })],
      ["city", readGet({ status: "not_run" })],
      ["country", readGet({ code: "unsupported", jarvis_owns_contacts: false })], // no Jarvis behind the host
      ["github", readGet({ status: "something-new" })],
      ["website", readGet("garbage")],
    ] as const;
    const r = mergeContactsForExport({}, replies, NOW);
    expect(r.unreachable).toBe(replies.length);
    expect(Object.keys(r.answers)).toEqual([]);
  });

  test("leaves the bank's own answers in place", () => {
    const own = { key: "city", labels: ["city"], kind: "text", value: ["Berlin"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: NOW, review: false } as const;
    const r = mergeContactsForExport({ city: own }, [["email", readGet(undefined)]], NOW);
    expect(r.answers.city).toEqual(own);
    expect(r.unreachable).toBe(1);
  });
});
