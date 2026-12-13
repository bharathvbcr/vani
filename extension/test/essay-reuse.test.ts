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
  // Unmigrated pre-#366 Workday legacy keys (no ID segments, no query) carry no requisition identity.
  // Live lookup no longer auto-fills them: they are withheld for explicit Use via heldReview, and
  // unambiguous single-requisition entries are migrated to full postingKeys by the Mac app.
  const MAIN_KEY = "https://acme.wd5.myworkdayjobs.com/careers/job/Engineer";
  const NEW_URL = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply";
  const text = "s".repeat(300);
  const label = "Describe a project you built";
  const saved = () => mergeCapture(emptyBank(), [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, MAIN_KEY).bank;

  test("is withheld on a requisition route (never auto-filled) and offered for explicit Use", () => {
    const page = postingKey(NEW_URL);
    expect(page).toBe("https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Engineer");
    const bank = saved();
    expect(matchField(field(label), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime(), page)).toBeNull();
    const offer = heldReview(field(label), bank, "acme.wd5.myworkdayjobs.com", page, NOW.getTime());
    expect(offer?.value).toEqual([text]);
    expect(offer?.review).toBe(true);
  });

  test("a reuseOnly quarantined legacy answer is always withheld (even on matching key or null pageKey) and offered for explicit Use", () => {
    const bank = saved();
    const a = Object.values(bank.answers)[0]!;
    a.reuseOnly = true;
    expect(reviewHeld(a, MAIN_KEY)).toBe(true);
    expect(reviewHeld(a, null)).toBe(true);
    expect(matchField(field(label), bank, "acme.wd5.myworkdayjobs.com", NOW.getTime(), MAIN_KEY)).toBeNull();
    expect(heldReview(field(label), bank, "acme.wd5.myworkdayjobs.com", MAIN_KEY, NOW.getTime())?.value).toEqual([text]);
    // Re-capturing on a real posting clears reuseOnly and binds to the new full postingKey.
    const page = postingKey(NEW_URL)!;
    const rebound = mergeCapture(bank, [field(label, [text])], "acme.wd5.myworkdayjobs.com", NOW, page).bank;
    const updated = Object.values(rebound.answers)[0]!;
    expect(updated.postingKey).toBe(page);
    expect(updated.reuseOnly).toBeUndefined();
    expect(reviewHeld(updated, page)).toBe(false);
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

  test("off Workday nothing changes: another key is another posting", () => {
    const bank = mergeCapture(emptyBank(), [field(label, [text])], "boards.example", NOW, SAME).bank;
    expect(reviewHeld(Object.values(bank.answers)[0]!, OTHER)).toBe(true);
    expect(reviewHeld(Object.values(bank.answers)[0]!, SAME)).toBe(false);
  });
});
