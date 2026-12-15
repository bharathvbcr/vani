import { polarityOf } from "../src/polarity";
import { describe, expect, test } from "bun:test";
import { mapChoice, mapChoiceFor, matchField, valueChoice } from "../src/match";
import { type Answer, type FieldInfo, emptyBank, TYPEAHEAD_KEY, TYPE_CITY_KEY, parseTypeCity, parseTypeahead } from "../src/types";

// Option lists as job-boards.greenhouse.io showed them on a live posting (SpaceX, 2026-12-02). Values: test only.
const VETERAN = ["I am not a protected veteran", "I identify as one or more of the classifications of a protected veteran", "I don't wish to answer"];
const YES_NO_DECLINE = ["Yes", "No", "Decline To Self Identify"];
const AUTH = [
  "I am authorized to work in the United States for any employer",
  "I am authorized to work in the United States for my present employer only",
  "I require sponsorship to work in the United States",
  "I am not authorized to work in the United States",
  "My status to work in the United States is unknown",
];

function field(p: Partial<FieldInfo>): FieldInfo {
  return { kind: "select", label: "", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p };
}
function answer(key: string, value: string[], labels: string[] = [key]): Answer {
  return { key, labels, kind: "select", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false };
}

describe("mapChoice: unchanged behaviour", () => {
  test("literal, normalized, dialling code, yes/no and close wording still map, and are not inferred", () => {
    expect(mapChoiceFor(AUTH[0]!, AUTH)).toEqual({ option: AUTH[0]!, inferred: false });
    expect(mapChoiceFor("USA", ["United States +1", "United Kingdom +44"])).toEqual({ option: "United States +1", inferred: false });
    expect(mapChoiceFor("No", ["Yes, I will", "No, I will not"])).toEqual({ option: "No, I will not", inferred: false });
    expect(mapChoiceFor("United States", ["Canada", "United States of America"])).toEqual({ option: "United States of America", inferred: false });
    expect(mapChoice("Decline to answer", YES_NO_DECLINE)).toBe("Decline To Self Identify");
    expect(mapChoice("Yes", ["I am authorized", "I am not authorized"])).toBe(null);
  });
});

describe("mapChoiceFor: an option that only resembles the saved value is checked", () => {
  test("most of the words in common picks the option, for review", () => {
    // Before: a 0.6 word overlap filled green, as sure as the saved text itself.
    expect(mapChoiceFor("alpha beta gamma", ["alpha beta gamma delta", "omega"])).toEqual({ option: "alpha beta gamma delta", inferred: true });
    expect(mapChoiceFor("Senior Software Engineer", ["Software Engineer Senior Level", "Staff Engineer"])).toEqual({ option: "Software Engineer Senior Level", inferred: true });
  });
  test("the same words once folded stay confident", () => {
    expect(mapChoiceFor("United States", ["Canada", "United States of America"])).toEqual({ option: "United States of America", inferred: false });
  });
});

describe("mapChoice: a negation is never crossed", () => {
  test("a positive answer does not take the option that says not", () => {
    // Before: both mapped onto the "not" option (token overlap ignored the negation), inverting the answer.
    expect(mapChoice("I am a protected veteran", VETERAN)).not.toBe("I am not a protected veteran");
    expect(mapChoice("I will require sponsorship", ["I will not require sponsorship", "Sponsorship needed"])).toBe(null);
    expect(mapChoice("Yes, I will require sponsorship", ["No, I will not require sponsorship", "Yes, I will require sponsorship now or in the future"]))
      .toBe("Yes, I will require sponsorship now or in the future");
  });

  test("a negative answer does not take a positive option", () => {
    expect(mapChoice("I am not a protected veteran (other)", ["I am a protected veteran (other)", "Something else"])).toBe(null);
    expect(mapChoice("I do not require sponsorship", ["I require sponsorship", "Other"])).toBe(null);
  });

  test("a match that involves a negation is inferred, so Fill writes it yellow", () => {
    expect(mapChoiceFor("I am not a veteran", VETERAN)).toEqual({ option: "I am not a protected veteran", inferred: true });
  });
});

describe("mapChoice: run-together values", () => {
  test("an ATS id like NotProtectedVeteran reads as words", () => {
    expect(mapChoiceFor("NotProtectedVeteran", VETERAN)).toEqual({ option: "I am not a protected veteran", inferred: true });
  });
  test("ordinary words and text with spaces are untouched", () => {
    expect(mapChoice("iPhone", ["iPhone", "Android"])).toBe("iPhone");
    expect(mapChoice("ProtectedVeteran", VETERAN)).not.toBe("I am not a protected veteran");
  });
});

describe("mapChoice: yes/no self-identification questions", () => {
  const hispanic = "Are you Hispanic/Latino?";
  test("a saved category settles the question, inferred", () => {
    expect(mapChoiceFor("Asian (Not Hispanic or Latino) (United States of America)", YES_NO_DECLINE, hispanic)).toEqual({ option: "No", inferred: true });
    expect(mapChoiceFor("Hispanic or Latino", YES_NO_DECLINE, hispanic)).toEqual({ option: "Yes", inferred: true });
    expect(mapChoiceFor("I am not a protected veteran", ["Yes", "No"], "Are you a protected veteran?")).toEqual({ option: "No", inferred: true });
    expect(mapChoiceFor("NotProtectedVeteran", ["Yes", "No"], "Are you a protected veteran?")).toEqual({ option: "No", inferred: true });
    expect(mapChoiceFor("No, I do not have a disability", ["Yes", "No"], "Do you have a disability?")).toEqual({ option: "No", inferred: true });
  });
  test("a decline still takes the decline option", () => {
    expect(mapChoice("I do not wish to answer", YES_NO_DECLINE, hispanic)).toBe("Decline To Self Identify");
  });
  test("without the question, or when the value is about something else, nothing is inferred", () => {
    expect(mapChoice("Asian (Not Hispanic or Latino) (United States of America)", YES_NO_DECLINE)).toBe(null);
    expect(mapChoice("Asian", YES_NO_DECLINE, hispanic)).toBe(null);
    expect(mapChoice("Male", YES_NO_DECLINE, hispanic)).toBe(null);
  });
  test("work authorization and sponsorship are never inferred to yes or no", () => {
    expect(mapChoice("I require sponsorship to work in the United States", ["Yes", "No"], "Are you legally authorized to work in the United States?")).toBe(null);
    expect(mapChoice("I am authorized to work in the United States for any employer", ["Yes", "No"], "Will you now or in the future require sponsorship?")).toBe(null);
  });
  test("a list with no yes and no option is not given one", () => {
    expect(mapChoice("Hispanic or Latino", ["Male", "Female"], hispanic)).toBe(null);
  });
  test("empty and oversized inputs map to nothing rather than throwing", () => {
    expect(mapChoice("", YES_NO_DECLINE, hispanic)).toBe(null);
    expect(mapChoice("x".repeat(100_000), YES_NO_DECLINE, "y".repeat(100_000))).toBe(null);
    expect(mapChoice("Hispanic", [], hispanic)).toBe(null);
  });
});

describe("matchField: an inferred choice fills yellow", () => {
  test("a native select whose option was inferred is a review match", () => {
    const bank = emptyBank();
    bank.settings.captureSelfId = true; // self-ID answers fill only when the owner turned that on
    bank.answers["are you hispanic latino"] = { ...answer("are you hispanic latino", ["Asian (Not Hispanic or Latino) (United States of America)"]), sensitivity: "self_id" };
    const f = field({ label: "Are you Hispanic/Latino?", options: YES_NO_DECLINE });
    const m = matchField(f, bank, "job-boards.greenhouse.io");
    expect(m?.value).toEqual(["No"]);
    expect(m?.review).toBe(true);
  });
  test("an exact option stays confident", () => {
    const a = answer("authorized to work", [AUTH[0]!]);
    expect(valueChoice(field({ label: "Are you legally authorized to work in the United States?", options: AUTH }), a)).toEqual({ value: [AUTH[0]!], inferred: false });
  });
});

describe("typeahead preference", () => {
  test("only a stored true turns it on", () => {
    expect(TYPEAHEAD_KEY).toBe("vaniTypeahead");
    expect(parseTypeahead(true)).toBe(true);
    for (const x of [undefined, null, false, "true", 1, {}, []]) expect(parseTypeahead(x)).toBe(false);
  });
});

describe("city typing preference", () => {
  test("on unless a stored false turns it off", () => {
    expect(TYPE_CITY_KEY).toBe("vaniTypeCity");
    expect(parseTypeCity(false)).toBe(false);
    for (const x of [undefined, null, true, "false", 0, {}, []]) expect(parseTypeCity(x)).toBe(true);
  });
});

describe("mapChoiceFor: a place saved as its leading parts", () => {
  const places = ["Springfield, Illinois, United States", "Springfield, Missouri, United States", "Springfield, Oregon, United States", "West Springfield, Massachusetts, United States"];
  test("\"City, State\" takes the one option it begins, for review", () => {
    expect(mapChoiceFor("Springfield, Missouri", places)).toEqual({ option: "Springfield, Missouri, United States", inferred: true });
    expect(mapChoiceFor("springfield,  oregon", places)?.option).toBe("Springfield, Oregon, United States");
  });
  test("a bare city that begins several options takes none", () => {
    expect(mapChoiceFor("Springfield", places)).toBe(null);
  });
  test("parts that begin no option, or two, take none", () => {
    expect(mapChoiceFor("Springfield, Texas", places)).toBe(null);
    expect(mapChoiceFor("Springfield, Illinois", [...places, "Springfield, Illinois, USA"])).toBe(null);
  });
  test("the whole option still matches exactly and confidently", () => {
    expect(mapChoiceFor("Springfield, Oregon, United States", places)).toEqual({ option: "Springfield, Oregon, United States", inferred: false });
  });
  test("empty and comma-only values take nothing", () => {
    expect(mapChoiceFor(",", places)).toBe(null);
    expect(mapChoiceFor(", ,", places)).toBe(null);
  });
});

describe("mapChoiceFor and valueChoice: verbose polarity matching", () => {
  test("unambiguous leading Yes/No verbose answers map to plain Yes/No options as inferred", () => {
    expect(mapChoiceFor("No, I will not require sponsorship", ["Yes", "No"], "Do you require visa sponsorship?"))
      .toEqual({ option: "No", inferred: true });
    expect(mapChoiceFor("Yes, I am legally authorized", ["Yes", "No"], "Are you legally authorized to work in the United States?"))
      .toEqual({ option: "Yes", inferred: true });
    expect(mapChoiceFor("No, I am a US citizen", ["Yes", "No"], "Do you require visa sponsorship?"))
      .toEqual({ option: "No", inferred: true });
  });

  test("caveated, uncertain, opposite-cue, and truncated verbose answers are rejected", () => {
    const rejected = [
      "No, but I will require it after OPT",
      "Yes, however I need sponsorship later",
      "No, except for H-1B transfers",
      "Yes, unless remote is allowed",
      "Yes, depends on the location",
      "No, unsure",
      "No, not sure",
      "Yes, unknown",
      "No, N/A",
      "Yes / No",
      "No / Yes",
      "Yes, I disagree",
      "No, I agree",
      "Yes, I do not",
      "No, I do",
      "Prefer not to say",
      "Yes, " + "authorized ".repeat(30) + "but maybe not",
    ];
    for (const value of rejected) {
      expect(mapChoiceFor(value, ["Yes", "No"], "Do you require visa sponsorship?")).toBe(null);
    }
  });

  test("single checkbox valueChoice maps exact polarity confidently, verbose polarity as inferred, and rejects caveats", () => {
    const cb = field({ kind: "checkbox", label: "Are you legally authorized to work in the United States?", options: [] });
    expect(valueChoice(cb, answer("authorized to work", ["Yes"]))).toEqual({ value: ["yes"], inferred: false });
    expect(valueChoice(cb, answer("authorized to work", ["No"]))).toEqual({ value: ["no"], inferred: false });
    expect(valueChoice(cb, answer("authorized to work", ["Yes, I am legally authorized"]))).toEqual({ value: ["yes"], inferred: true });
    expect(valueChoice(cb, answer("visa sponsorship", ["No, I will not require sponsorship"]))).toEqual({ value: ["no"], inferred: true });
    expect(valueChoice(cb, answer("visa sponsorship", ["No, but I will require it after OPT"]))).toBe(null);
    expect(valueChoice(cb, answer("visa sponsorship", ["Prefer not to say"]))).toBe(null);
  });

  test("verbose polarity does not blindly guess when multiple target options share the same polarity", () => {
    expect(mapChoiceFor(
      "Yes, I will need sponsorship later",
      ["Yes, I require sponsorship now", "Yes, I will require sponsorship in the future", "No"],
      "Do you require visa sponsorship?",
    )).toBe(null);
  });
});

describe("polarityOf: conditional, modal and negated tails are not a polarity", () => {
  test("conditional or modal wording after a leading yes/no is rejected", () => {
    for (const v of [
      "Yes, if relocation assistance is provided",
      "Yes, provided relocation assistance",
      "Yes, I may require sponsorship",
      "Yes, I might need a visa later",
      "No, not until next year",
      "Yes, once my visa is approved",
    ]) expect(polarityOf(v), v).toBeNull();
  });
  test("a negated tail contradicts a leading yes", () => {
    for (const v of ["Yes, I do not agree", "Yes, I don't agree", "Yes, I cannot relocate", "Yes, never"]) expect(polarityOf(v), v).toBeNull();
    expect(mapChoiceFor("Yes, I do not agree", ["Yes", "No"])).toBeNull();
  });
  test("plain verbose answers keep their polarity", () => {
    expect(polarityOf("No, I will not require sponsorship")).toEqual({ polarity: "no", verbose: true });
    expect(polarityOf("Yes, I am authorized to work")).toEqual({ polarity: "yes", verbose: true });
    expect(polarityOf("No, I do not need visa sponsorship")).toEqual({ polarity: "no", verbose: true });
  });
  test("question-aware polarity rejects leading 'no' tails that affirmatively repeat a core question verb", () => {
    expect(polarityOf("No, I do require sponsorship", "Do you require visa sponsorship?")).toBeNull();
    expect(polarityOf("No, I need sponsorship", "Do you require visa sponsorship?")).toBeNull();
    expect(polarityOf("No, I am authorized to work", "Are you legally authorized to work in the United States?")).toBeNull();
    expect(polarityOf("No, I will relocate", "Are you willing to relocate?")).toBeNull();

    // Negated tails and non-contradictory explanations still keep their polarity.
    expect(polarityOf("No, I will not require sponsorship", "Do you require visa sponsorship?"))
      .toEqual({ polarity: "no", verbose: true });
    expect(polarityOf("No, I do not need sponsorship", "Do you require visa sponsorship?"))
      .toEqual({ polarity: "no", verbose: true });
    expect(polarityOf("No, I am a US citizen", "Do you require visa sponsorship?"))
      .toEqual({ polarity: "no", verbose: true });
    expect(polarityOf("No, I am authorized to work in the US", "Will you now or in the future require sponsorship to work in the United States?"))
      .toEqual({ polarity: "no", verbose: true });
  });
});

describe("mapChoiceFor and matchField: legal review gates on yes/no questions", () => {
  test("non-literal yes/no mapping on work authorization or sponsorship questions is marked inferred and review: true", () => {
    const q = "Will you now or in the future require visa sponsorship?";
    const opts = ["Yes, I will require sponsorship", "No, I will not require sponsorship"];
    expect(mapChoiceFor("No", opts, q)).toEqual({ option: "No, I will not require sponsorship", inferred: true });

    const bank = emptyBank();
    bank.answers["visa sponsorship"] = answer("visa sponsorship", ["No"]);
    const m = matchField(field({ label: q, options: opts }), bank, "jobs.lever.co");
    expect(m?.value).toEqual(["No, I will not require sponsorship"]);
    expect(m?.review).toBe(true);

    const authQ = "Are you legally authorized to work in the United States?";
    const authOpts = ["Yes, I am authorized to work in the US", "No, I am not authorized to work in the US"];
    bank.answers["authorized to work"] = answer("authorized to work", ["Yes"]);
    const authM = matchField(field({ label: authQ, options: authOpts }), bank, "jobs.lever.co");
    expect(authM?.value).toEqual(["Yes, I am authorized to work in the US"]);
    expect(authM?.review).toBe(true);
  });

  test("mapChoiceFor returns null when multiple options share the target polarity or only a caveated/contradictory option exists", () => {
    const q = "Do you require visa sponsorship?";
    // Multiple same-polarity options (even for plain short "No"/"Yes").
    expect(mapChoiceFor("No", ["No, I am a US citizen", "No, I have a green card", "Yes"], q)).toBeNull();
    expect(mapChoiceFor("Yes", ["Yes, now", "Yes, in the future", "No"], q)).toBeNull();
    // Only a caveated option for the target polarity.
    expect(mapChoiceFor("No", ["Yes", "No, but I will require it after OPT"], q)).toBeNull();
    // Only a contradictory option for the target polarity.
    expect(mapChoiceFor("No", ["Yes", "No, I do require sponsorship"], q)).toBeNull();
  });
});

describe("per-clause contradiction and shared refusal words", () => {
  test("shared refusal/negation words stop an acknowledgement mapping onto a refusal wording", () => {
    expect(mapChoiceFor("Yes", ["I won't agree"])).toBeNull();
    expect(mapChoiceFor("Yes", ["I cannot accept"])).toBeNull();
    expect(mapChoiceFor("Yes", ["I can't agree"])).toBeNull();
    expect(mapChoiceFor("Yes", ["I will never consent"])).toBeNull();
    expect(mapChoiceFor("Yes", ["I agree", "I won't agree"])).toEqual({ option: "I agree", inferred: false });
  });

  test("polarityOf splits on clause punctuation so a negated clause cannot mask an affirmative contradiction in another", () => {
    expect(polarityOf("No, I am not a US citizen, I require sponsorship", "Do you require visa sponsorship?")).toBeNull();
    expect(polarityOf("No, I am not a US citizen; I seek sponsorship", "Do you seek sponsorship?")).toBeNull();
    expect(polarityOf("No, I am not a US citizen. I seek sponsorship", "Do you seek sponsorship?")).toBeNull();
    expect(polarityOf("No: I seek sponsorship", "Do you seek sponsorship?")).toBeNull();
    expect(polarityOf("No / I seek sponsorship", "Do you seek sponsorship?")).toBeNull();
    expect(polarityOf("No, I seek sponsorship", "Do you seek sponsorship?")).toBeNull();
    expect(mapChoiceFor("No, I am not a US citizen, I require sponsorship", ["Yes", "No"], "Do you require visa sponsorship?")).toBeNull();
    // Explanations that do not contradict the question, and locally negated clauses, keep their polarity.
    expect(polarityOf("No, I am a US citizen", "Do you require visa sponsorship?")).toEqual({ polarity: "no", verbose: true });
    expect(polarityOf("No, I am authorized to work in the US", "Will you now or in the future require sponsorship to work in the United States?"))
      .toEqual({ polarity: "no", verbose: true });
    expect(polarityOf("No, I do not seek sponsorship", "Do you seek sponsorship?")).toEqual({ polarity: "no", verbose: true });
  });

  test("a saved Yes on an authorization question does not pick \"Yes, with sponsorship\" among several Yes wordings", () => {
    const q = "Are you authorized to work in the US?";
    expect(mapChoiceFor("Yes", ["Yes, without sponsorship", "Yes, with sponsorship", "No"], q)).toBeNull();
  });

  test("a plain No on a legal question maps onto \"No, I will not ...\" and is marked for review (FOLLOWUPS: #232)", () => {
    const q = "Are you legally authorized to work in the United States?";
    const m = mapChoiceFor("No", ["Yes", "No, I will not work in the United States"], q);
    expect(m?.option).toBe("No, I will not work in the United States");
    expect(m?.inferred).toBe(true);
  });
});

describe("mapChoiceFor: punctuation-preserving exactLabel matching", () => {
  test("case-variant and NFKC symbol-bearing values match without normalized collision", () => {
    expect(mapChoiceFor("c++", ["C", "C++"])).toEqual({ option: "C++", inferred: false });
    expect(mapChoiceFor("C++", ["C", "C++", "C#"])).toEqual({ option: "C++", inferred: false });
    expect(mapChoiceFor("c#", ["C", "C++", "C#"])).toEqual({ option: "C#", inferred: false });
    expect(mapChoiceFor("f#", ["F", "F#"])).toEqual({ option: "F#", inferred: false });
    expect(mapChoiceFor(".net", ["NET", ".NET"])).toEqual({ option: ".NET", inferred: false });
    expect(mapChoiceFor("\uFF23++", ["C", "C++"])).toEqual({ option: "C++", inferred: false });
  });

  test("ambiguous punctuation collisions without an exactLabel match fail closed", () => {
    expect(mapChoiceFor("C++", ["C", "C#"])).toBeNull();
    expect(mapChoiceFor("F#", ["F", "F++"])).toBeNull();
  });
});


