// Follow-ups from PR #43's last review pass (2026-12-09). Synthetic values only.
import { describe, expect, test } from "bun:test";
import { holdsIdentifying, identifyingWords, personalField } from "../src/autofilljob";
import { mergeCapture } from "../src/bank";
import { pendingDiff } from "../src/capture";
import { signature } from "../src/normalize";
import { type Answer, type Bank, type FieldInfo, emptyBank } from "../src/types";

const HOST = "jobs.example";
const NOW = new Date("2026-12-09T12:00:00Z");
const field = (label: string, value: string[], over: Partial<FieldInfo> = {}): FieldInfo =>
  ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value, ...over });
const answer = (key: string, value: string[], over: Partial<Answer> = {}): Answer =>
  ({ key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false, ...over });
const bankWith = (...as: Answer[]): Bank => ({ ...emptyBank(), answers: Object.fromEntries(as.map(a => [a.key, a])) });

describe("a camelCase name attribute is read as words", () => {
  const pf = (name: string) => personalField({ kind: "text", label: "Required response", name, autocomplete: "" }, ["Zqhouse Zqroad"], undefined, new Set(), new Set());
  test("streetAddress under a generic label is personal", () => {
    expect(pf("streetAddress")).toBe(true);
    expect(pf("homePhoneNumber")).toBe(true);
  });
  test("an unrelated name is not", () => {
    expect(pf("yearsOfGo")).toBe(false);
    expect(pf("favouriteTool")).toBe(false);
  });
});

describe("a saved value longer than the identifier bound", () => {
  const site = "https://zqexample.test/" + "zqsegment-".repeat(40);
  const ids = identifyingWords([answer("website", [site], { kind: "url", labels: ["Website"] })]);
  test("is still looked for, by its leading words", () => {
    expect(ids.length).toBe(1);
    expect(ids[0]!.length).toBeLessThanOrEqual(200);
    expect(holdsIdentifying("Portfolio: " + site + " (see there)", ids)).toBe(true);
    expect(holdsIdentifying("We build developer tools.", ids)).toBe(false);
  });
  test("one with no word break inside the bound makes every text count as identifying (fails closed)", () => {
    const ids2 = identifyingWords([answer("website", ["z".repeat(300)], { kind: "url", labels: ["Website"] })]);
    expect(holdsIdentifying("We build developer tools.", ids2)).toBe(true);
    expect(holdsIdentifying("   ", ids2)).toBe(false);
  });
});

describe("the bound counts as vani does (UTF-16 code units)", () => {
  test("150 letters past U+FFFF with no word break fail closed", () => {
    const ids = identifyingWords([answer("q_1", ["\u{10330}".repeat(150)], { labels: ["Full name"] })]);
    expect(holdsIdentifying("We build developer tools.", ids)).toBe(true);
  });
});

describe("a page-filled value is not reported as learned", () => {
  test("it is saved for review, and its row is not among the stored ones", () => {
    const r = mergeCapture(emptyBank(), [field("Favourite colour", ["blue"], { pageFilled: true }), field("Favourite tool", ["Zqhammer"])], HOST, NOW);
    expect(r.bank.answers["favourite colour"]!.review).toBe(true);
    expect(r.stored).toEqual([1]);
  });
});

describe("the person's own value confirms a review answer", () => {
  const b = bankWith(answer("favourite colour", ["blue"], { review: true, labels: ["favourite colour"] }));
  test("a field with no site id that reads the same is still sent, and the capture makes it confident", () => {
    const f = field("Favourite colour", ["blue"]);
    const d = pendingDiff(b, [f], HOST, true);
    expect(d.send.length).toBe(1);
    const r = mergeCapture(b, d.send, HOST, NOW);
    expect(r.bank.answers["favourite colour"]!.review).toBe(false);
  });
  test("the page's value, Fill's write, a draft or long text does not confirm it, even on Save", () => {
    for (const over of [{ pageFilled: true }, { drafted: true }, { aiApplied: true }, { filledBy: { key: "favourite colour", review: true } }] as Partial<FieldInfo>[]) {
      expect([over, pendingDiff(b, [field("Favourite colour", ["blue"], over)], HOST, true).send.length]).toEqual([over, 0]);
    }
    const long = "x".repeat(400);
    const bl = bankWith(answer("why us", [long], { review: true, labels: ["why us"] }));
    expect(pendingDiff(bl, [field("Why us", [long])], HOST, true).send.length).toBe(0);
  });
  test("a value the person changed after the provider's Apply is theirs, and their Save confirms it", () => {
    const f = field("Favourite colour", ["blue"], { aiApplied: true, aiValue: ["teal"] });
    const d = pendingDiff(b, [f], HOST, true);
    expect(d.send.length).toBe(1);
    expect(mergeCapture(b, d.send, HOST, NOW).bank.answers["favourite colour"]!.review).toBe(false);
  });
  test("a confirmation carries the answer it saw, and lands only while that answer is unchanged", () => {
    const d = pendingDiff(b, [field("Favourite colour", ["blue"])], HOST, true);
    expect(d.send[0]!.confirms).toEqual({ key: "favourite colour", value: ["blue"] });
    // Edited in the Mac app meanwhile: the person's newer answer stays.
    const edited = bankWith(answer("favourite colour", ["green"], { review: false, labels: ["favourite colour"] }));
    expect(mergeCapture(edited, d.send, HOST, NOW).bank.answers["favourite colour"]).toEqual(edited.answers["favourite colour"]);
    // Deleted meanwhile: nothing comes back.
    expect(mergeCapture(emptyBank(), d.send, HOST, NOW).bank.answers).toEqual({});
    // Confirmed elsewhere meanwhile (now green): nothing to do.
    const green = bankWith(answer("favourite colour", ["blue"], { labels: ["favourite colour"] }));
    expect(mergeCapture(green, d.send, HOST, NOW)).toMatchObject({ added: 0, updated: 0 });
  });
  test("a confirmation changes exactly the row it confirms, and only with the value it confirmed", () => {
    const sib = bankWith(
      answer("favourite colour", ["blue"], { review: true, labels: ["favourite colour"] }),
      answer("preferred colour", ["green"], { labels: ["preferred colour", "favourite colour"] }),
    );
    const f = { ...field("Favourite colour", ["blue"]), confirms: { key: "favourite colour", value: ["blue"] } };
    const r = mergeCapture(sib, [f], HOST, NOW);
    expect(r.bank.answers["favourite colour"]!.review).toBe(false);
    expect(r.bank.answers["preferred colour"]).toEqual(sib.answers["preferred colour"]);
    expect(r.stored).toEqual([0]);
    // A field whose value is not the one confirmed changes nothing (a forged or mismatched marker narrows, never widens).
    const odd = { ...field("Favourite colour", ["red"]), confirms: { key: "favourite colour", value: ["blue"] } };
    const r2 = mergeCapture(b, [odd], HOST, NOW);
    expect(r2.bank.answers).toEqual(b.answers);
    expect(r2.stored).toEqual([]);
  });
  test("a confirmation does not move a site id off another answer", () => {
    const sig = signature(HOST, { name: "favColour", automationId: "" });
    expect(sig).not.toBe("");
    const two = bankWith(
      answer("favourite colour", ["blue"], { review: true, labels: ["favourite colour"] }),
      answer("colour", ["green"], { signatures: [sig] }),
    );
    const f = { ...field("Favourite colour", ["blue"], { name: "favColour" }), confirms: { key: "favourite colour", value: ["blue"] } };
    const r = mergeCapture(two, [f], HOST, NOW);
    expect(r.bank.answers["favourite colour"]!.review).toBe(false);
    expect(r.bank.answers.colour!.signatures).toEqual([sig]);
    expect(r.bank.answers["favourite colour"]!.signatures).toEqual([]);
  });
  test("a Save that changes the value carries no confirmation: it is the person's new answer", () => {
    const d = pendingDiff(b, [field("Favourite colour", ["red"])], HOST, true);
    expect(d.send[0]!.confirms).toBeUndefined();
    expect(mergeCapture(b, d.send, HOST, NOW).bank.answers["favourite colour"]!.value).toEqual(["red"]);
  });
  test("only an explicit Save confirms: a step past the field (a re-rendered field Fill wrote reads as unmarked) does not", () => {
    expect(pendingDiff(b, [field("Favourite colour", ["blue"])], HOST, false)).toMatchObject({ send: [], unchanged: 1 });
  });
  test("a confident answer that reads the same is unchanged, as before", () => {
    const bc = bankWith(answer("favourite colour", ["blue"], { labels: ["favourite colour"] }));
    expect(pendingDiff(bc, [field("Favourite colour", ["blue"])], HOST, false)).toMatchObject({ send: [], unchanged: 1 });
  });
});
