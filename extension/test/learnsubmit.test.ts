// Learn on submit: a field left as Fill wrote it, in a form the person submitted, teaches the bank (its host|id signature
// and wording), so the next visit fills it as a confident match. Without the submit flag the old rule holds: nothing.
import { describe, expect, test } from "bun:test";
import { mergeCapture, mergeCaptureDelta } from "../src/bank";
import { matchField } from "../src/match";
import { type Answer, type Bank, type FieldInfo, emptyBank } from "../src/types";

const HOST = "jobs.example.com";
const NOW = new Date("2026-12-03T12:00:00Z");
const WORDING = "How did you first learn of this opening?";

function answer(key: string, labels: string[], value: string[], over: Partial<Answer> = {}): Answer {
  return { key, labels, kind: "text", value, sensitivity: "standard", signatures: [], uses: 2, fills: 0, updatedAt: "2026-11-01T00:00:00.000Z", review: false, ...over };
}
function field(label: string, value: string[], over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "src_q7", automationId: "", autocomplete: "", options: [], required: false, value, ...over };
}
function bankOf(...answers: Answer[]): Bank {
  return { ...emptyBank(), answers: Object.fromEntries(answers.map(a => [a.key, a])) };
}
const heard = () => answer("heard", ["Where did you hear about us?"], ["LinkedIn"]);
const filled = (over: Partial<FieldInfo> = {}) => field(WORDING, ["LinkedIn"], { filledBy: { key: "heard", review: true, meaning: true }, ...over });

describe("learn on submit", () => {
  test("a meaning fill left as written and submitted: the next visit matches by signature, confidently", () => {
    const bank = bankOf(heard());
    const before = matchField(field(WORDING, []), bank, HOST, NOW.getTime());
    expect(before?.via === "signature").toBe(false);
    const r = mergeCapture(bank, [filled()], HOST, NOW, null, true);
    const a = r.bank.answers.heard!;
    expect(a.signatures).toEqual(["example.com|src_q7"]);
    expect(a.labels).toContain("how did you first learn of this opening");
    expect(a.uses).toBe(2);
    expect(a.updatedAt).toBe("2026-11-01T00:00:00.000Z");
    expect(a.value).toEqual(["LinkedIn"]);
    const next = matchField(field(WORDING, []), r.bank, HOST, NOW.getTime());
    expect(next?.answer.key).toBe("heard");
    expect(next?.via).toBe("signature");
    expect(next?.review).toBe(false);
  });

  test("without the submit flag nothing is learned (the old rule)", () => {
    const bank = bankOf(heard());
    const r = mergeCapture(bank, [filled()], HOST, NOW);
    expect(r.bank.answers.heard).toEqual(bank.answers.heard!);
    expect(mergeCapture(bank, [filled()], HOST, NOW, null, false).bank.answers.heard).toEqual(bank.answers.heard!);
  });

  test("a review answer is not learned", () => {
    const bank = bankOf(answer("essay", ["Why us?"], ["Because."], { review: true }));
    const r = mergeCapture(bank, [field(WORDING, ["Because."], { filledBy: { key: "essay", review: true, meaning: true } })], HOST, NOW, null, true);
    expect(r.bank.answers.essay).toEqual(bank.answers.essay!);
  });

  test("a self-identification field is not learned", () => {
    const bank = { ...bankOf(answer("gender", ["Gender"], ["Female"], { sensitivity: "self_id" })), };
    bank.settings = { ...bank.settings, captureSelfId: true };
    const f = field("Gender", ["Female"], { filledBy: { key: "gender", review: false } });
    const r = mergeCapture(bank, [f], HOST, NOW, null, true);
    expect(r.bank.answers.gender).toEqual(bank.answers.gender!);
  });

  test("a value Review's provider wrote is not learned", () => {
    const bank = bankOf(heard());
    const r = mergeCapture(bank, [filled({ aiApplied: true })], HOST, NOW, null, true);
    expect(r.bank.answers.heard).toEqual(bank.answers.heard!);
  });

  test("a drafted field is not learned", () => {
    const bank = bankOf(heard());
    const r = mergeCapture(bank, [filled({ drafted: true })], HOST, NOW, null, true);
    expect(r.bank.answers.heard).toEqual(bank.answers.heard!);
  });

  test("a meaning fill across choice and text kinds is not learned; a compatible one is", () => {
    const bank = bankOf(answer("heard", ["Where did you hear about us?"], ["LinkedIn"], { kind: "radio" }));
    const r = mergeCapture(bank, [filled()], HOST, NOW, null, true);
    expect(r.bank.answers.heard).toEqual(bank.answers.heard!);
    const sel = mergeCapture(bank, [filled({ kind: "select" })], HOST, NOW, null, true);
    expect(sel.bank.answers.heard!.signatures).toEqual(["example.com|src_q7"]);
  });

  test("a field with no stable id is not learned", () => {
    const bank = bankOf(heard());
    for (const name of ["", "q_12345678"]) {
      const r = mergeCapture(bank, [filled({ name })], HOST, NOW, null, true);
      expect(r.bank.answers.heard).toEqual(bank.answers.heard!);
    }
  });

  test("a signature held by another answer moves to the learned one", () => {
    const other = answer("other", ["Something else"], ["x"], { signatures: ["example.com|src_q7", "example.com|keep"] });
    const bank = bankOf(heard(), other);
    const r = mergeCapture(bank, [filled()], HOST, NOW, null, true);
    expect(r.bank.answers.heard!.signatures).toEqual(["example.com|src_q7"]);
    expect(r.bank.answers.other!.signatures).toEqual(["example.com|keep"]);
  });

  test("a wording another answer holds is not taken", () => {
    const bank = bankOf(heard(), answer("other", ["how did you first learn of this opening"], ["x"]));
    const r = mergeCapture(bank, [filled()], HOST, NOW, null, true);
    expect(r.bank.answers.heard!.signatures).toEqual(["example.com|src_q7"]);
    expect(r.bank.answers.heard!.labels).toEqual(["Where did you hear about us?"]);
    expect(r.bank.answers.other!.labels).toEqual(["how did you first learn of this opening"]);
  });

  test("a second submit changes nothing", () => {
    const once = mergeCapture(bankOf(heard()), [filled()], HOST, NOW, null, true);
    const twice = mergeCapture(once.bank, [filled()], HOST, new Date(NOW.getTime() + 60_000), null, true);
    expect(twice.bank.answers.heard).toEqual(once.bank.answers.heard!);
    expect(twice.updated).toBe(0);
  });

  test("the Mac-app delta upserts exactly what the browser merge stored", () => {
    const other = answer("other", ["Something else"], ["x"], { signatures: ["example.com|src_q7"] });
    const bank = bankOf(heard(), other);
    const merged = mergeCapture(bank, [filled()], HOST, NOW, null, true);
    const delta = mergeCaptureDelta(bank, [filled()], HOST, NOW, null, true);
    expect(delta.deleteKeys).toEqual([]);
    expect(Object.fromEntries(delta.upsert.map(a => [a.key, a]))).toEqual({ heard: merged.bank.answers.heard!, other: merged.bank.answers.other! });
    expect(mergeCaptureDelta(bank, [filled()], HOST, NOW).upsert).toEqual([]);
  });

  test("a different host does not get the signature", () => {
    const r = mergeCapture(bankOf(heard()), [filled()], HOST, NOW, null, true);
    const there = matchField(field(WORDING, []), r.bank, "careers.other.org", NOW.getTime());
    expect(there?.via === "signature").toBe(false);
  });

  test("a yellow fuzzy fill of a confident answer, submitted, becomes confident instead of marking the answer for review", () => {
    const bank = bankOf(heard());
    const OWN = "Where did you hear about us?";
    const f = field(OWN, ["LinkedIn"], { filledBy: { key: "heard", review: true } });
    const r = mergeCapture(bank, [f], HOST, NOW, null, true);
    expect(r.bank.answers.heard!.review).toBe(false);
    expect(r.bank.answers.heard!.signatures).toEqual(["example.com|src_q7"]);
    expect(matchField(field(OWN, []), r.bank, HOST, NOW.getTime())?.via).toBe("signature");
    expect(mergeCapture(bank, [f], HOST, NOW).bank.answers.heard!.review).toBe(true);
  });
});
