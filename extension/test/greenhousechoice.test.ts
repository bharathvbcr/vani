import { describe, expect, test } from "bun:test";
import { mapChoiceFor, matchField } from "../src/match";
import { genericFollowUp } from "../src/intents";
import { authorizationWording } from "../src/legal";
import { answerExcluded, fieldExcluded } from "../src/autofilljob";
import { similarAllowed } from "../src/similar";
import { mayAskContactKey } from "../src/contacts";
import { signature } from "../src/normalize";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";

// Greenhouse option lists (SpaceX posting, 2026-12-04) and saved wordings from Workday. Synthetic values only.
const DEGREES = ["Associate's Degree", "Bachelor's Degree", "Doctor of Medicine (M.D.)", "Doctor of Philosophy (Ph.D.)", "High School", "Juris Doctor (J.D.)", "Master of Business Administration (M.B.A.)", "Master's Degree", "Not Applicable", "Other"];

function field(p: Partial<FieldInfo>): FieldInfo {
  return { kind: "select", label: "", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p };
}
function answer(key: string, value: string[], p: Partial<Answer> = {}): Answer {
  return { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false, ...p };
}

describe("mapChoiceFor: degree levels read across wordings (inferred)", () => {
  test("Workday wording lands on the Greenhouse level, yellow", () => {
    const want: Array<[string, string]> = [
      ["Bachelors", "Bachelor's Degree"], ["B.S.", "Bachelor's Degree"], ["BSc", "Bachelor's Degree"], ["B.Tech", "Bachelor's Degree"], ["Bachelor of Science in Physics", "Bachelor's Degree"],
      ["Masters", "Master's Degree"], ["MS", "Master's Degree"], ["M.Sc.", "Master's Degree"], ["MEng", "Master's Degree"], ["Master of Science", "Master's Degree"],
      ["PhD", "Doctor of Philosophy (Ph.D.)"], ["Ph.D.", "Doctor of Philosophy (Ph.D.)"], ["Doctorate", "Doctor of Philosophy (Ph.D.)"], ["Doctor of Philosophy", "Doctor of Philosophy (Ph.D.)"],
      ["MBA", "Master of Business Administration (M.B.A.)"], ["MD", "Doctor of Medicine (M.D.)"], ["JD", "Juris Doctor (J.D.)"],
      ["Associate", "Associate's Degree"], ["High School Diploma", "High School"],
    ];
    for (const [v, o] of want) expect([v, mapChoiceFor(v, DEGREES, "Degree")]).toEqual([v, { option: o, inferred: true }]);
  });
  test("the other direction: a Greenhouse level on a Workday list", () => {
    const wd = ["Bachelors", "Masters", "PhD", "Associate", "High School"];
    expect(mapChoiceFor("Bachelor's Degree", wd, "Degree")).toEqual({ option: "Bachelors", inferred: true });
    expect(mapChoiceFor("Master's Degree", wd, "Degree")).toEqual({ option: "Masters", inferred: true });
    expect(mapChoiceFor("Doctor of Philosophy (Ph.D.)", wd, "Degree")).toEqual({ option: "PhD", inferred: true });
  });
  test("MBA, MD and JD are their own levels: never a plain master or doctorate", () => {
    expect(mapChoiceFor("Masters", ["Bachelor's Degree", "Master of Business Administration (M.B.A.)"], "Degree")).toBe(null);
    expect(mapChoiceFor("MBA", ["Bachelor's Degree", "Master's Degree"], "Degree")).toBe(null);
    expect(mapChoiceFor("PhD", ["Doctor of Medicine (M.D.)", "Juris Doctor (J.D.)"], "Degree")).toBe(null);
    expect(mapChoiceFor("Doctor", DEGREES, "Degree")).toBe(null);
  });
  test("two options of one level are not a unique hit, and the word rules below still decide", () => {
    expect(mapChoiceFor("Masters", ["Master of Science", "Master of Arts"], "Degree")).toBe(null);
    // Two bachelor's options: the level rule gives way to the closest-words rule, as before it existed.
    expect(mapChoiceFor("Bachelor of Science in Computer Science", ["Bachelor of Arts", "Bachelor of Science", "Master of Science"], "Degree")).toEqual({ option: "Bachelor of Science", inferred: true });
  });
  test("a yes/no question about a degree is never touched", () => {
    expect(mapChoiceFor("Bachelors", ["Yes", "No"], "Do you have a bachelor's degree?")).toBe(null);
    expect(mapChoiceFor("Bachelors", ["Yes, I do", "No, I do not"], "Do you have a bachelor's degree?")).toBe(null);
  });
  test("a level the form lacks maps to nothing", () => {
    expect(mapChoiceFor("PhD", ["Bachelor's Degree", "Master's Degree"], "Degree")).toBe(null);
  });
});

describe("mapChoiceFor: a legal question is never settled by word overlap", () => {
  const CITIZEN = ["U.S. Citizen or National", "Lawful Permanent Resident", "Other"];
  test("the Jaccard tail does not pick", () => {
    expect(mapChoiceFor("U.S. Citizen", CITIZEN, "What is your citizenship status?")).toBe(null);
    expect(mapChoiceFor("U.S. Citizen", CITIZEN, "Employment eligibility")).toBe(null);
  });
  test("an exact or normalized-exact option still maps", () => {
    expect(mapChoiceFor("U.S. Citizen or National", CITIZEN, "What is your citizenship status?")).toEqual({ option: CITIZEN[0]!, inferred: false });
    expect(mapChoiceFor("U.S. CITIZEN OR NATIONAL", CITIZEN, "What is your citizenship status?")).toEqual({ option: CITIZEN[0]!, inferred: false });
    expect(mapChoiceFor("Yes", ["Yes", "No"], "Are you a US citizen?")).toEqual({ option: "Yes", inferred: false });
  });
  test("a career section's name is not a legal question", () => {
    expect(authorizationWording("Certification")).toBe(false);
    expect(mapChoiceFor("AWS Certified Solutions Architect", ["AWS Certified Solutions Architect Associate", "AWS Certified Developer"], "Certification")).toEqual({ option: "AWS Certified Solutions Architect Associate", inferred: true });
    expect(authorizationWording("Do you certify that the above is true?")).toBe(true);
  });
  test("a question that is not legal keeps the near pick", () => {
    expect(mapChoiceFor("U.S. Citizen", CITIZEN, "Which group fits you best?")).toEqual({ option: CITIZEN[0]!, inferred: true });
  });
});

describe("mapChoiceFor: a legal question blocks only resemblance picks", () => {
  test("a folded-equal country on a citizenship list is still taken, as the answer", () => {
    expect(mapChoiceFor("United States", ["Canada", "United States of America"], "Country of citizenship")).toEqual({ option: "United States of America", inferred: false });
    expect(mapChoiceFor("United States", ["Canada", "United States of America"], "Nationality")).toEqual({ option: "United States of America", inferred: false });
  });
  test("a resemblance on the same list is still refused", () => {
    expect(mapChoiceFor("United States Citizen", ["Canada", "United States of America"], "Country of citizenship")).toBe(null);
  });
});

describe("mapChoiceFor: the degree rule needs a list of degree levels", () => {
  test("a lone degree-looking option can not take a two-letter code", () => {
    expect(mapChoiceFor("BE", ["Alpha Team (BE)", "Beta Team"], "Which team?")).toBe(null);
    expect(mapChoiceFor("MD", ["Clinic (MD)", "Hospital"], "Which site?")).toBe(null);
  });
});

describe("mapChoiceFor: head rule precedence and legal questions", () => {
  test("a unique equal-count head wins over a longer head", () => {
    expect(mapChoiceFor("Gamma City, TX", ["Gamma City, Texas", "Gamma City, Texas, United States"])).toEqual({ option: "Gamma City, Texas", inferred: true });
  });
  test("with no unique equal-count head the unique longer head is taken, as on main", () => {
    expect(mapChoiceFor("Gamma City, TX", ["Gamma City, Texas, United States", "Gamma City, Ohio, United States"])).toEqual({ option: "Gamma City, Texas, United States", inferred: true });
  });
  test("a legal question takes no inferred head pick either", () => {
    expect(mapChoiceFor("Gamma Land, Norte", ["Gamma Land, Norte, Region"], "Country of citizenship")).toBe(null);
    expect(mapChoiceFor("Gamma Land, Norte", ["Gamma Land, Norte, Region"], "Which place?")).toEqual({ option: "Gamma Land, Norte, Region", inferred: true });
  });
});

describe("mapChoiceFor: a place's state may be its postal code", () => {
  test("City, TX takes City, Texas, United States", () => {
    expect(mapChoiceFor("Austin, TX", ["Austin, Minnesota, United States", "Austin, Texas, United States"])).toEqual({ option: "Austin, Texas, United States", inferred: true });
    expect(mapChoiceFor("Austin, Texas", ["Austin, MN, United States", "Austin, TX, United States"])).toEqual({ option: "Austin, TX, United States", inferred: true });
  });
  test("a different state is no match", () => {
    expect(mapChoiceFor("Austin, TX", ["Austin, Minnesota, United States"])).toBe(null);
  });
});

describe("generic follow-up labels", () => {
  test("patterns", () => {
    for (const l of ["Please specify", "please specify:", "Please explain", "If other, please specify", "If (f) Other, please explain", "If yes, please explain", "If yes please explain *", "Other", "Explain", "Comments", "Other (please specify)", "Specify"]) expect([l, genericFollowUp(l)]).toEqual([l, true]);
    for (const l of ["Please specify your desired salary", "Why do you want to work here", "Other languages you speak", "Explain your most complex project and the tradeoffs you made", "Degree", ""]) expect([l, genericFollowUp(l)]).toEqual([l, false]);
  });
  test("such a label matches only through the site's own field signature", () => {
    const bank = emptyBank();
    const f = field({ kind: "text", label: "Please specify", name: "referral_detail" });
    bank.answers["please specify"] = answer("please specify", ["Podcast"]);
    expect(matchField(f, bank, "boards.example.test")).toBe(null);
    const signed = emptyBank();
    signed.answers["please specify"] = answer("please specify", ["Podcast"], { signatures: [signature("boards.example.test", f)] });
    const m = matchField(f, signed, "boards.example.test");
    expect(m?.via).toBe("signature");
    expect(m?.value).toEqual(["Podcast"]);
  });
  test("by intent or autocomplete neither", () => {
    const bank = emptyBank();
    for (const [k, v] of [["other", "Podcast"], ["explain", "x"], ["comments", "y"]] as const) bank.answers[k] = answer(k, [v]);
    for (const label of ["Other", "Explain", "Comments", "If yes, please explain"]) expect([label, matchField(field({ kind: "text", label }), bank, "h.example.test")]).toEqual([label, null]);
  });
  test("Review/Apply never sends such a field or such an answer wording", () => {
    expect(fieldExcluded({ kind: "text", label: "If yes, please explain", name: "", autocomplete: "" }, false)).toBe(true);
    expect(fieldExcluded({ kind: "text", label: "Preferred team", name: "", autocomplete: "" }, false)).toBe(false);
    expect(answerExcluded({ key: "if yes please explain", labels: [], kind: "text", sensitivity: "standard" }, false)).toBe(true);
    expect(answerExcluded({ key: "preferred team", labels: ["Preferred team"], kind: "text", sensitivity: "standard" }, false)).toBe(false);
  });
  test("the meaning path and the contact ask never take it", () => {
    expect(similarAllowed(field({ kind: "text", label: "Please specify" }))).toBe(false);
    expect(similarAllowed(field({ kind: "text", label: "Preferred team" }))).toBe(true);
    expect(mayAskContactKey(field({ kind: "text", label: "Please explain" }))).toBe(false);
    expect(mayAskContactKey(field({ kind: "text", label: "Preferred team" }))).toBe(true);
  });
});
