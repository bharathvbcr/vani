import { describe, expect, test } from "bun:test";
import { mergeCapture } from "../src/bank";
import { emptyBank } from "../src/types";
import { heldReview, matchField, reviewHeld } from "../src/match";
import { postingKey } from "../src/applied";
import type { FieldInfo } from "../src/types";

const NOW = new Date("2026-11-08T12:00:00Z");
const SAME = "https://boards.example/acme/jobs/1";
const OTHER = "https://boards.example/other/jobs/2";

function field(label: string, value: string[] = []): FieldInfo {
  return { kind: "textarea", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value };
}

describe("a review answer stays on its posting", () => {
  test("the same posting key fills yellow, a different key stays empty and can be used", () => {
    const text = "s".repeat(300);
    const bank = mergeCapture(emptyBank(), [field("Describe a project you built", [text])], "boards.example", NOW, SAME).bank;
    const saved = Object.values(bank.answers)[0]!;
    expect(saved.review).toBe(true);
    expect(saved.postingKey).toBe(SAME);

    const again = matchField(field("Describe a project you built"), bank, "boards.example", NOW.getTime(), SAME);
    expect(again?.value).toEqual([text]);
    expect(again?.review).toBe(true);

    const elsewhere = matchField(field("Describe a project you built"), bank, "boards.example", NOW.getTime(), OTHER);
    expect(elsewhere).toBeNull();
    const offer = heldReview(field("Describe a project you built"), bank, "boards.example", OTHER, NOW.getTime());
    expect(offer?.value).toEqual([text]);
    expect(offer?.review).toBe(true);
  });

  test("a page with no posting key keeps today's yellow fill", () => {
    const text = "s".repeat(300);
    const bank = mergeCapture(emptyBank(), [field("Describe a project you built", [text])], "boards.example", NOW, SAME).bank;
    const open = matchField(field("Describe a project you built"), bank, "boards.example", NOW.getTime(), null);
    expect(open?.value).toEqual([text]);
    expect(open?.review).toBe(true);
    expect(heldReview(field("Describe a project you built"), bank, "boards.example", null)).toBeNull();
  });

  test("an empty posting key on the answer does not invent a hold", () => {
    const text = "short note";
    const bank = mergeCapture(emptyBank(), [field("Nickname", [text])], "boards.example", NOW, SAME).bank;
    const saved = Object.values(bank.answers)[0]!;
    expect(saved.review).toBe(false);
    expect(saved.postingKey).toBeUndefined();
    expect(matchField(field("Nickname"), bank, "boards.example", NOW.getTime(), OTHER)?.value).toEqual([text]);
  });
});

describe("a review answer saved under main's Workday posting key (before ID segments were kept)", () => {
  // Main's applied.ts postingKey for these routes was scheme://host/site/job/Title (legacyPostingKey); answers
  // captured then carry it. Reading it is the same posting; nothing is written under it again.
  const MAIN_KEY = "https://acme.wd5.myworkdayjobs.com/careers/job/Engineer";
  const NEW_URL = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply";
  const text = "s".repeat(300);
  const label = "Describe a project you built";
  const saved = () => mergeCapture(emptyBank(), [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, MAIN_KEY).bank;

  test("is the same posting from the new key of a route main folded to it", () => {
    const page = postingKey(NEW_URL);
    expect(page).toBe("https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Engineer");
    const bank = saved();
    const m = matchField(field(label), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime(), page);
    expect(m?.value).toEqual([text]);
    expect(m?.review).toBe(true);
    expect(heldReview(field(label), bank, "acme.wd5.myworkdayjobs.com", page, NOW.getTime())).toBeNull();
  });

  test("a different requisition with a different title is still another posting", () => {
    const page = postingKey("https://acme.wd5.myworkdayjobs.com/careers/job/JR-2002/Designer");
    const bank = saved();
    expect(matchField(field(label), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime(), page)).toBeNull();
    expect(heldReview(field(label), bank, "acme.wd5.myworkdayjobs.com", page, NOW.getTime())?.value).toEqual([text]);
  });

  test("an answer saved under the new key does not reach another requisition through main's key", () => {
    const own = postingKey("https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Engineer")!;
    const bank = mergeCapture(emptyBank(), [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, own).bank;
    const other = postingKey("https://acme.wd5.myworkdayjobs.com/careers/job/JR-2002/Engineer");
    expect(matchField(field(label), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime(), other)).toBeNull();
  });

  test("a capture on the new route binds the answer to the new key, never main's", () => {
    const page = postingKey(NEW_URL)!;
    const again = mergeCapture(saved(), [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, page).bank;
    expect(Object.values(again.answers).map(a => a.postingKey)).toEqual([page]);
  });

  // PR #383 review: main kept a segment's escapes as the page wrote them, and the current key decodes unreserved ones, so
  // the legacy key derived from the current key read %2D as "-" and withheld the answer on its own posting.
  test("an answer saved under main's key with a page's escapes is the same posting on that page", () => {
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Engineer%2DII_JR1001/apply";
    const mainKey = "https://acme.wd5.myworkdayjobs.com/careers/job/Engineer%2DII_JR1001"; // main's applied.ts postingKey(url)
    const bank = mergeCapture(emptyBank(), [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, mainKey).bank;
    const page = postingKey(url);
    expect(page).toBe("https://acme.wd5.myworkdayjobs.com/careers/job/Engineer-II_JR1001");
    expect(reviewHeld(Object.values(bank.answers)[0]!, page)).toBe(false);
    expect(matchField(field(label), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime(), page)?.value).toEqual([text]);
    // Lower-case hex is main's too (Role%2fA): the escape it keeps compares the same.
    const kept = mergeCapture(emptyBank(), [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, "https://acme.wd5.myworkdayjobs.com/careers/job/Role%2fA_JR123").bank;
    expect(reviewHeld(Object.values(kept.answers)[0]!, postingKey("https://acme.wd5.myworkdayjobs.com/careers/job/Role%2fA_JR123"))).toBe(false);
    // Another title is still another posting, whatever its spelling.
    expect(reviewHeld(Object.values(bank.answers)[0]!, postingKey("https://acme.wd5.myworkdayjobs.com/careers/job/Engineer%2DIII_JR1002"))).toBe(true);
  });

  test("off Workday nothing changes: another key is another posting", () => {
    const bank = mergeCapture(emptyBank(), [field(label, [text])], "boards.example", NOW, SAME).bank;
    expect(reviewHeld(Object.values(bank.answers)[0]!, OTHER)).toBe(true);
    expect(reviewHeld(Object.values(bank.answers)[0]!, SAME)).toBe(false);
  });
});
