// Option families (optionfamilies.ts): a saved degree or field of study in one site's wording takes the option of the same family on
// another site, checked; never on a list or question about something else. Wordings are the kinds real forms use; no personal data.
import { describe, expect, test } from "bun:test";
import { mapChoiceFor } from "../src/match";
import { familiesOf, familyOption, questionDomain, searchWordsFor } from "../src/optionfamilies";

const DEGREES = ["High School Diploma", "Associate's Degree", "Bachelor's Degree", "Master's Degree", "Doctorate (PhD)", "MBA"];
const ids = (t: string) => familiesOf(t).map(f => f.id).sort();

describe("degree families", () => {
  test("every master's wording takes Master's Degree, checked", () => {
    for (const v of ["MS", "M.S.", "Master", "Masters", "Master's", "MSc", "M.Eng", "Master of Science", "Master of Science in Computer Science", "Masters of Engineering", "Master's Degree or equivalent", "MCS", "MSEE"]) {
      expect([v, mapChoiceFor(v, DEGREES, "Degree")]).toEqual([v, { option: "Master's Degree", inferred: true }]);
    }
  });
  test("bachelor's, doctorate and the rest", () => {
    for (const [v, want] of [["BS", "Bachelor's Degree"], ["B.Tech", "Bachelor's Degree"], ["Bachelor of Engineering", "Bachelor's Degree"], ["Undergraduate", "Bachelor's Degree"],
      ["Ph.D.", "Doctorate (PhD)"], ["Doctor of Philosophy", "Doctorate (PhD)"], ["GED", "High School Diploma"], ["Master of Business Administration", "MBA"]] as const) {
      expect([v, mapChoiceFor(v, DEGREES, "Degree")?.option]).toEqual([v, want]);
    }
  });
  test("an MBA is never a master's, a master's never an MBA", () => {
    expect(mapChoiceFor("MBA", ["Master's Degree", "Bachelor's Degree"], "Degree")).toBeNull();
    expect(mapChoiceFor("MS", ["MBA", "Bachelor's Degree"], "Degree")).toBeNull();
  });
  test("two options of one level are a tie, not a pick", () => {
    expect(familyOption("Masters", ["Master of Arts", "Master of Science", "Bachelor of Arts"], "Degree")).toBeNull();
  });
  test("a single option is read as a degree only when the question asks for one", () => {
    expect(familyOption("MS", ["Master's Degree"], "Degree")).toBe("Master's Degree");
    expect(familyOption("MS", ["Master's Degree"], "Preferred office")).toBeNull();
  });
});

describe("field of study families", () => {
  const FIELDS = ["Biology", "Biomedical Engineering", "Computer Science", "Electrical Engineering", "Mechanical Engineering", "Mathematics"];
  test("abbreviations and other wordings take their field, checked", () => {
    for (const [v, want] of [["ECE", "Electrical Engineering"], ["EE", "Electrical Engineering"], ["Electronics and Communication Engineering", "Electrical Engineering"],
      ["Electrical & Electronics Engineering", "Electrical Engineering"], ["BME", "Biomedical Engineering"], ["Bioengineering", "Biomedical Engineering"],
      ["CS", "Computer Science"], ["Comp Sci", "Computer Science"], ["Mech", "Mechanical Engineering"], ["Applied Math", "Mathematics"]] as const) {
      expect([v, mapChoiceFor(v, FIELDS, "Field of Study")]).toEqual([v, { option: want, inferred: true }]);
    }
  });
  test("a site's other order and filler words", () => {
    expect(familyOption("Electrical Engineering", ["Engineering - Electrical", "Engineering - Civil"], "Major")).toBe("Engineering - Electrical");
    expect(familyOption("ECE", ["Electrical Engineering (General)", "Chemistry"], "Field of Study")).toBe("Electrical Engineering (General)");
    expect(familyOption("Major in Biomedical Engineering", ["BME", "Physics"], "Field of Study")).toBe("BME");
  });
  test("ECE on a list with electrical, computer and both takes both; with only the two it is a tie", () => {
    expect(familyOption("ECE", ["Electrical Engineering", "Computer Engineering", "Electrical and Computer Engineering"], "Field of Study")).toBe("Electrical and Computer Engineering");
    expect(familyOption("ECE", ["Electrical Engineering", "Computer Engineering"], "Field of Study")).toBeNull();
  });
  test("nothing narrower on the list: the wider Engineering", () => {
    expect(familyOption("Biomedical Engineering", ["Engineering", "Business", "Arts"], "Field of Study")).toBe("Engineering");
    // A narrow tie is not settled by the wider family.
    expect(familyOption("ECE", ["Electrical Engineering", "Computer Engineering", "Engineering"], "Field of Study")).toBeNull();
  });
  test("a degree's subject is its field", () => {
    expect(ids("Master of Science in Electrical Engineering")).toEqual(["electrical", "master"]);
  });
  test("no family pick on a question about something else", () => {
    expect(mapChoiceFor("ECE", ["Yes", "No"], "Do you have a degree in Electrical Engineering?")).toBeNull();
    expect(familyOption("CS", ["Computer Science"], "How did you hear about us?")).toBeNull();
    expect(familyOption("", FIELDS, "Field of Study")).toBeNull();
    expect(familyOption("x".repeat(500), FIELDS, "Field of Study")).toBeNull();
  });
  test("an exact option still wins, unchecked", () => {
    expect(mapChoiceFor("Electrical Engineering", FIELDS, "Field of Study")).toEqual({ option: "Electrical Engineering", inferred: false });
  });
});

describe("questions and search words", () => {
  test("questionDomain", () => {
    expect(questionDomain("Field of Study")).toBe("field");
    expect(questionDomain("Major (vani section 2)")).toBe("field");
    expect(questionDomain("Degree Type")).toBe("degree");
    expect(questionDomain("Highest level of education completed")).toBe("degree");
    expect(questionDomain("Why do you want to work here?")).toBeNull();
  });
  test("search words: the family's words, never the value again, bounded", () => {
    expect(searchWordsFor("ECE")).toEqual(["Electrical", "Electronics"]);
    expect(searchWordsFor("BME")).toEqual(["Biomedical", "Bioengineering"]);
    expect(searchWordsFor("Masters")).toEqual(["Master"]);
    expect(searchWordsFor("Something Unknown")).toEqual([]);
    expect(searchWordsFor("ECE", 1)).toHaveLength(1);
  });
});
