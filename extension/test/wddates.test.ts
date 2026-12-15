// Workday split dates (Work Experience month + year, Education year): learned when the person enters them by hand, labelled by
// their question and never by the widget's value announcement, written only when the widget's own state shows the value, and
// filled on another tenant into the same entry and the same end of the period. The scenarios run in wddates-run.ts (its own
// bun process: it installs DOM globals) against the fake DOM in wddom.ts; the widget there is INFERRED shape (see its header).
// Synthetic values only.
import { beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";

type Capture = { sent: string[]; incomplete: number | null };
type FillRow = { matched: boolean; filled?: boolean; reason?: string; values?: string[]; displays?: string[]; writes?: number[] };
let got: Record<string, unknown> = {};

beforeAll(async () => {
  const p = Bun.spawn([process.execPath, "run", join(import.meta.dir, "wddates-run.ts")], { stdout: "pipe", stderr: "pipe" });
  const [text, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
  if ((await p.exited) !== 0) throw new Error(`wddates-run.ts failed:\n${err}`);
  got = JSON.parse(text.trim().split("\n").pop() ?? "{}") as Record<string, unknown>;
}, 90_000);

const cap = (k: string): Capture => got[k] as Capture;
// Every date of two Work Experience entries and one Education entry, under the label the scan gives it, kind date, the saved
// form splitDateValue makes, and the form-field id (numbered by entry) as its site signature.
const ALL = [
  "Education From|date|2012|formField-firstYearAttended",
  "Education To (Actual or Expected)|date|2016|formField-lastYearAttended",
  "Work Experience From (vani section 2)|date|2016-01|formField-startDate@2",
  "Work Experience From|date|2019-05|formField-startDate",
  "Work Experience To (vani section 2)|date|2019-04|formField-endDate@2",
  "Work Experience To|date|2021-06|formField-endDate",
];

describe("A: a date the person entered by hand is captured at Save and Continue", () => {
  test("typed, with input events (today's model)", () => { expect(cap("plain").sent).toEqual(ALL); });
  test("H1: the inputs are transparent under a visible display box", () => { expect(cap("h1Overlay").sent).toEqual(ALL); });
  test("H1: the inputs are 0 px wide and outside the viewport", () => { expect(cap("h1Offscreen").sent).toEqual(ALL); });
  test("H2: the widget takes the keydown itself and sets the value from script (no input event)", () => { expect(cap("h2Keys").sent).toEqual(ALL); });
  test("H1 + H2 together", () => { expect(cap("h2KeysOffscreen").sent).toEqual(ALL); });
  test("H3: picked from the calendar (a click on the icon, then on a day in a popup outside the field)", () => { expect(cap("h3Calendar").sent).toEqual(ALL); });
  test("on a tenant whose group announces the value, the stored label is still the question's", () => { expect(cap("announceKeys").sent).toEqual(ALL); });
});

describe("A: the visibility exception belongs to a Workday date part in a visible wrapper", () => {
  test("hidden part, wrapper on the page: read; wrapper hidden: not; a stray hidden input in the wrapper: not", () => {
    expect(got.visibility).toEqual({ shown: true, wrapperHidden: false, notAPart: false });
  });
});

describe("A: the other capture triggers", () => {
  for (const trigger of ["route", "pagehide"]) {
    test(`H2 typed dates are already held at a ${trigger}`, () => { expect(cap(`h2Keys_${trigger}`).sent).toEqual(ALL); });
    test(`H3 calendar picks are re-read after the click on the day, so a ${trigger} carries them`, () => { expect(cap(`h3Calendar_${trigger}`).sent).toEqual(ALL); });
  }
});

// The owner's decision (2026-12-08): a value the page filled and the person moved on with is learned, for review only, and only where
// no answer holds the question (bank.mergeCapture). It is sent marked "|page"; it is never sent as the person's own answer.
const PAGE = [
  "Education From|date|2011|formField-firstYearAttended|page",
  "Work Experience From|date|2018-02|formField-startDate|page",
  "Work Experience To|date|2020-03|formField-endDate|page",
];
describe("A: a date the person did not enter is learned only for review, never as theirs", () => {
  test("dates the resume parser put there, untouched", () => { expect(cap("prefilledUntouched").sent).toEqual(PAGE); });
  // Tabbing through holds each date to the person's first-event value (absorb), so it is no longer the page's alone: not learned
  // from the page, and, unchanged, not sent as theirs either.
  test("the same dates with the person tabbing through them", () => { expect(cap("prefilledTabbed").sent).toEqual([]); });
  test("a page script's values and events: for review, never as the person's", () => {
    expect(cap("scriptOnly").sent).toEqual(["Work Experience From|date|2019-05|formField-startDate|page"]);
  });
  test("the control: the same whole date with trusted events is learned (so trust, not the date, is what the line above tests)", () => {
    expect(cap("scriptTrusted").sent).toEqual(["Work Experience From|date|2019-05|formField-startDate"]);
  });
  test("a prefilled date the person changed is learned as theirs; the others only for review", () => {
    expect(cap("prefilledEdited").sent).toEqual(["Education From|date|2011|formField-firstYearAttended|page", "Work Experience From|date|2018-07|formField-startDate", "Work Experience To|date|2020-03|formField-endDate|page"]);
  });
  test("a date left half entered is not stored, and is counted", () => {
    expect(cap("incomplete").sent).toEqual([]);
    expect(cap("incomplete").incomplete).toBe(1);
  });
});

describe("B: a date's label is its question, never the widget's value announcement", () => {
  const LEGEND = [
    "Work Experience From|formField-startDate", "Work Experience To|formField-endDate",
    "Work Experience From (vani section 2)|formField-startDate@2", "Work Experience To (vani section 2)|formField-endDate@2",
    "Education From|formField-firstYearAttended", "Education To (Actual or Expected)|formField-lastYearAttended",
  ];
  const labels = (): Record<string, string[]> => got.labels as Record<string, string[]>;
  test("the legend, as one tenant's page gave it (read from a saved live page, 2026-12-05: the announcement aria-hidden), empty and filled", () => {
    expect(labels().legend).toEqual(LEGEND);
    expect(labels().legendFilled).toEqual(LEGEND);
  });
  test("a group named by \"current value is MM/YYYY\" reads From / To", () => { expect(labels().announceEmpty).toEqual(LEGEND); });
  test("the same group once a value is typed: the same labels, so the same keys, and no digits", () => {
    expect(labels().announceFilled).toEqual(LEGEND);
    for (const l of labels().announceFilled!) expect(l.split("|")[0]).not.toMatch(/\d{2,}|\d\//);
  });
  test("aria-labelledby naming both the legend's label and the announcement keeps the label only", () => {
    expect(labels().both).toEqual(LEGEND);
    expect(labels().bothFilled).toEqual(LEGEND);
  });
  test("with no question text at all, the form-field id keeps From and To apart (never \"Date\" for both)", () => {
    const want = ["Work Experience From|formField-startDate", "Work Experience To|formField-endDate", "Work Experience From (vani section 2)|formField-startDate@2",
      "Work Experience To (vani section 2)|formField-endDate@2", "Education From|formField-firstYearAttended", "Education To|formField-lastYearAttended"];
    expect(labels().none).toEqual(want);
    expect(labels().noneFilled).toEqual(want);
  });
  test("other forms: a real question with the same words keeps its wording; an announcement alone is no label", () => {
    expect(got.otherLabels).toEqual([
      "What is the current value of your equity? (USD)",
      "Current value is required",
      "MM/DD/YYYY", // a lone box whose only label is its placeholder keeps it, as on main (the stricter reading is for a split date's group only)
      "Start date", // a duplicated id resolves to the first element, as the browser does
      "Preferred name", // an empty aria-labelledby is ignored
      "graduation note", // labelled only by an announcement: the name, never "current value is 05/2020"
      "Date of birth", // a split date whose parts read the legend as their own label keeps the legend
    ]);
  });
});

describe("C: a Workday date is reported filled only when the widget shows it", () => {
  const fill = (): Record<string, FillRow> => got.fill as Record<string, FillRow>;
  test("a widget that takes input events (today's model) fills once, with no doubled digits", () => {
    const r = fill().events!;
    expect(r).toMatchObject({ matched: true, filled: true, values: ["05", "2019"], displays: ["05", "2019"] });
    expect(r.writes).toEqual([1, 1]);
  });
  test("a widget that ignores .value and takes keystrokes fills, and shows the date (INFERRED widget; live behaviour unverified)", () => {
    expect(fill().keys).toMatchObject({ matched: true, filled: true, values: ["5", "2019"], displays: ["05", "2019"] });
  });
  test("a widget that takes neither is not counted filled, is reported for a hand fill, and is left as it was", () => {
    expect(fill().inert).toMatchObject({ matched: true, filled: false, reason: "manual", values: ["", ""], displays: ["MM", "YYYY"] });
  });
  test("Overwrite on a date already showing digits: typing that changes nothing is followed by the setter", () => {
    expect(fill().overwriteEvents).toMatchObject({ matched: true, filled: true, values: ["05", "2019"], displays: ["05", "2019"] });
  });
  test("with the tracker attached, Fill's own focus moves never make its values the person's; a hand entry afterwards is theirs", () => {
    const ft = got.fillTracked as Record<string, Record<string, string[]>>;
    // First that Fill did what the attribution is about: wrote the date on the keys widget, and could not on the inert one.
    expect(ft.keys!.shownAfterFill).toEqual(["05/2019"]);
    expect(ft.inert!.shownAfterFill).toEqual(["MM/YYYY"]);
    for (const b of ["keys", "inert"]) expect(ft[b]!.afterFill!.filter(s => s.endsWith("|own")), b).toEqual([]);
    expect(ft.inert!.afterHand).toEqual(["Work Experience From|2017-09|own"]);
    expect(ft.keys!.afterHand).toEqual(["Work Experience From|2017-09|own"]);
  });
  test("a date with no display box to read keeps today's write and check (the setter, input.value)", () => {
    expect(fill().noDisplayInert).toMatchObject({ matched: true, filled: true, values: ["05", "2019"], writes: [1, 1] });
  });
});

describe("D: learned on tenant A, filled on tenant B", () => {
  test("each date goes to its own entry and its own end of the period; Education and Work Experience never cross", () => {
    const e = got.e2e as { captured: string[]; rows: string[] };
    expect(e.captured).toEqual(ALL);
    expect(e.rows).toEqual([
      "Work Experience From|work experience from|filled|2019-05",
      "Work Experience To|work experience to|filled|2021-06",
      "Work Experience From (vani section 2)|work experience from vani section 2|filled|2016-01",
      "Work Experience To (vani section 2)|work experience to vani section 2|filled|2019-04",
      "Education From|education from|filled|2012",
      "Education To (Actual or Expected)|education to actual or expected|filled|2016",
    ]);
  });
});

// --- Review findings, each pinned -------------------------------

describe("forms that are not Workday's read exactly as on main", () => {
  // Produced by wdparity.ts against main's src (9bd44002); the same functions run here against this branch.
  const MAIN = {
    "labels": {
      "graduation": [
        "split-date:Graduation date:month/day/year"
      ],
      "startNoLegend": [
        "split-date:Start date:month/year"
      ],
      "single": [
        "text:MM/DD/YYYY",
        "checkbox:2024",
        "text:401(k)",
        "text:Notice period current value is",
        "text:MM/DD/YYYY (vani section 2)",
        "text:What is the current value of your equity? (USD)",
        "text:Current value is required",
        "radio:2025",
        "text:DD-214",
        "text:4.0",
        "text:2.5",
        "text:12",
        "text:1-10",
        "text:11-50",
        "text:2024-2025",
        "text:DD-214 (vani section 2)",
        "text:4.0 (vani section 2)",
        "text:2.5 (vani section 2)",
        "text:12 (vani section 2)",
        "text:1-10 (vani section 2)",
        "text:11-50 (vani section 2)",
        "text:2024-2025 (vani section 2)"
      ],
      "checks": [
        "checkbox:1-10",
        "checkbox:11-50"
      ]
    },
    "capture": {
      "sent": [
        "Graduation date|2016-06-15",
        "Preferred name|Sam"
      ],
      "queries": 18
    }
  };
  const parity = (): typeof MAIN => got.parity as typeof MAIN;
  test("a generic split date labelled MM / DD / YYYY merges under its legend or question", () => {
    expect(parity().labels.graduation).toEqual(MAIN.labels.graduation);
    expect(parity().labels.startNoLegend).toEqual(MAIN.labels.startNoLegend);
  });
  test("short, numeric and date-like labels are kept, a lone date box keeps its placeholder, the equity guards hold", () => {
    expect(parity().labels.single).toEqual(MAIN.labels.single);
    expect(parity().labels.checks).toEqual(MAIN.labels.checks);
  });
  test("typing, a script's rewrite followed by a focusout, and clicks in a dialog and a grid outside Workday dates: the same capture and the same page queries as main", () => {
    expect(parity().capture).toEqual(MAIN.capture);
  });
});

describe("the two readings of page text", () => {
  const P = (): string[][] => got.phrases as string[][];
  test("any question: only a trailing \"current value is <date or mask>\" goes; a split date's own group: cut at the words, and a bare date or mask is no name", () => {
    expect(P()).toEqual([
      ["Work Experience current value is MM/YYYY", "Work Experience", "Work Experience"],
      ["Work Experience current value is 6/2026", "Work Experience", "Work Experience"],
      ["Work Experience current value is June 2026", "Work Experience current value is June 2026", "Work Experience"],
      ["Work Experience current value is 6/2026 Required", "Work Experience current value is 6/2026 Required", "Work Experience"],
      ["Work Experience current value is 5/", "Work Experience current value is 5/", "Work Experience"],
      ["From current value is 06/15/2026", "From", "From"],
      ["What is the current value of your equity? (USD)", "What is the current value of your equity? (USD)", "What is the current value of your equity? (USD)"],
      ["Current value is required", "Current value is required", ""],
      ["Notice period current value is", "Notice period current value is", "Notice period"],
      ["MM/YYYY", "MM/YYYY", ""],
      ["2014", "2014", ""],
      ["DD-214", "DD-214", ""],
      ["4.0", "4.0", ""],
      ["1-10", "1-10", ""],
      ["Q3", "Q3", "Q3"],
      ["Required", "Required", "Required"],
    ]);
  });
  test("the four wordings the widget says: gone whole in both readings, bare or after a name", () => {
    const rows: string[][] = [];
    for (const s of ["current value is 6/2020", "current value is 12/2020", "current value is YYYY", "current value is MM/YYYY"]) {
      rows.push([s, "", ""], [`Work Experience ${s}`, "Work Experience", "Work Experience"], [`From ${s}`, "From", "From"]);
    }
    expect(got.realPhrases).toEqual(rows);
  });
});

describe("Fill's value is Fill's on every flush path, even on a date the person clicked first", () => {
  const tf = (): Record<string, string[]> => got.touchFirst as Record<string, string[]>;
  for (const via of ["fillAll", "fillRef"]) {
    for (const trigger of ["next", "submit"]) {
      test(`${via}, then ${trigger}: re-read and sent as Fill's`, () => { expect(tf()[`${via}_${trigger}`]).toEqual(["Work Experience From|2019-05|fill"]); });
    }
    for (const trigger of ["route", "pagehide"]) {
      test(`${via}, then ${trigger}: nothing held as the person's (these flushes read no page)`, () => { expect(tf()[`${via}_${trigger}`]).toEqual([]); });
    }
    for (const trigger of ["next", "submit", "route", "pagehide"]) {
      test(`${via}, then ${trigger}: Fill did write the date (so the attribution above is about Fill's value)`, () => {
        expect((got.touchFirstShown as Record<string, string>)[`${via}_${trigger}`]).toBe("05/2019");
      });
    }
  }
});

describe("a Workday date goes back through the channel it was written by, judged by its boxes", () => {
  type Shown = { values: string[]; displays: string[] };
  type Undo = { res: Record<string, unknown>; afterFill: Shown; rep: Record<string, number>; afterUndo: Shown };
  test("month takes keys, year takes nothing: not filled, and the month is cleared by keys", () => {
    expect(got.lostRestore).toEqual({ res: { filled: false, reason: "manual", detail: "the page did not keep the value" }, values: ["", ""], displays: ["MM", "YYYY"] });
  });
  test("a month that cannot be cleared: not filled, and its input still agrees with the box (never claimed as put back)", () => {
    expect(got.lostStuck).toEqual({ res: { filled: false, reason: "manual", detail: "the page did not keep the value" }, values: ["5", ""], displays: ["05", "YYYY"] });
  });
  test("Undo on the keystroke model clears the boxes and says restored", () => {
    const u = got.undoKeys as Undo;
    expect(u.afterFill.displays).toEqual(["05", "2019"]);
    expect(u.rep).toEqual({ restored: 1, edited: 0, manual: 0, gone: 0 });
    expect(u.afterUndo).toEqual({ values: ["", ""], displays: ["MM", "YYYY"] });
  });
  test("Undo on a widget that takes no clearing key: reported manual, never restored, and the date still shows", () => {
    const u = got.undoStuck as Undo;
    expect(u.rep).toEqual({ restored: 0, edited: 0, manual: 1, gone: 0 });
    expect(u.afterUndo).toEqual({ values: ["5", "2019"], displays: ["05", "2019"] });
  });
  test("Overwrite where a full segment ignores digits until cleared: cleared first, 05/2019 without stacked digits, and Undo puts 03/2018 back", () => {
    const u = got.overwriteFull as Undo;
    expect(u.res).toEqual({ filled: true, reason: "", detail: "" });
    expect(u.afterFill).toEqual({ values: ["5", "2019"], displays: ["05", "2019"] });
    expect(u.rep).toEqual({ restored: 1, edited: 0, manual: 0, gone: 0 });
    expect(u.afterUndo).toEqual({ values: ["3", "2018"], displays: ["03", "2018"] });
  });
  test("Overwrite on the keystroke model, then Undo: 03/2018 becomes 05/2019 and comes back", () => {
    const u = got.overwriteKeys as Undo;
    expect(u.res).toEqual({ filled: true, reason: "", detail: "" });
    expect(u.afterFill).toEqual({ values: ["5", "2019"], displays: ["05", "2019"] });
    expect(u.rep).toEqual({ restored: 1, edited: 0, manual: 0, gone: 0 });
    expect(u.afterUndo).toEqual({ values: ["3", "2018"], displays: ["03", "2018"] });
  });
});

describe("a part removed while Fill waits is not written and the date is not filled", () => {
  test("the year leaves the page during the month's write: detached, and the month is put back", () => {
    expect(got.detached).toEqual({ res: { filled: false, reason: "detached", detail: "" }, monthValue: "", monthDisplay: "MM", yearConnected: false });
  });
});

describe("year-only Education dates on a tenant with no fieldset around the date (INFERRED shape, not read live)", () => {
  type NoFs = { labels: string[]; oldBankFill: { filled: number; eduValues: string[] }; captured: string[]; rows: string[]; shownB: { we: string[]; edu: string[] }; stray: string; capturedNoFs: string[]; incompleteNoFs: number | null; back: string[] };
  const nf = (): NoFs => got.noFieldset as NoFs;
  test("a lone year part of its wrapper is a date, named From/To by its id inside each Education entry; Work Experience is unchanged", () => {
    expect(nf().labels).toEqual([
      "Work Experience From|date|formField-startDate",
      "Work Experience To|date|formField-endDate",
      "Education From|date|formField-firstYearAttended",
      "Education To|date|formField-lastYearAttended",
      "Education From (vani section 2)|date|formField-firstYearAttended@2",
      "Education To (vani section 2)|date|formField-lastYearAttended@2",
    ]);
  });
  test("the old bare 'year' text answers no longer fill these boxes", () => {
    expect(nf().oldBankFill).toEqual({ filled: 0, eduValues: ["", "", "", ""] });
  });
  test("entered by hand on the fieldset tenant, filled on the no-fieldset tenant: each year in its own entry and direction", () => {
    expect(nf().captured).toContain("Education From|date|2012|formField-firstYearAttended");
    expect(nf().captured).toContain("Education From (vani section 2)|date|2017|formField-firstYearAttended@2");
    expect(nf().rows).toEqual([
      "Work Experience From|filled|2019-05",
      "Work Experience To|filled|2021-06",
      "Education From|filled|2012",
      "Education To|filled|2016",
      "Education From (vani section 2)|filled|2017",
      "Education To (vani section 2)|filled|2019",
    ]);
    expect(nf().shownB).toEqual({ we: ["05/2019", "06/2021"], edu: ["2012", "2016", "2017", "2019"] });
  });
  test("typed by hand on the no-fieldset tenant: the tracker learns each lone year as a dated From/To of its entry", () => {
    expect(nf().capturedNoFs).toEqual([
      "Education From (vani section 2)|date|2017|formField-firstYearAttended@2",
      "Education From|date|2012|formField-firstYearAttended",
      "Education To (vani section 2)|date|2019|formField-lastYearAttended@2",
      "Education To|date|2016|formField-lastYearAttended",
    ]);
    expect(nf().incompleteNoFs ?? 0).toBe(0);
  });
  test("learned there, filled on the fieldset tenant: each year in its own entry and direction", () => {
    expect(nf().back).toEqual([
      "Education From|filled|2012",
      "Education To (Actual or Expected)|filled|2016",
      "Education From (vani section 2)|filled|2017",
      "Education To (Actual or Expected) (vani section 2)|filled|2019",
    ]);
  });
  test("a lone year box that is not a Workday date part stays a question", () => {
    expect(nf().stray).toBe("Year|text|native");
  });
});

describe("a correction typed while a Fill pass waits is the person's", () => {
  type Row = { sent: string[]; corrections: number };
  const dp = (k: string): Row => (got.duringPass as Record<string, Row>)[k]!;
  for (const trigger of ["next", "route", "submit"]) {
    test(`another date typed during the pass, then ${trigger}: learned as theirs, reported as a correction`, () => {
      expect(dp(`other_${trigger}`)).toEqual({ sent: ["Work Experience From|2017-09|own"], corrections: 1 });
    });
    test(`Fill's own value typed again during the pass, then ${trigger}: still Fill's`, () => {
      expect(dp(`same_${trigger}`)).toEqual({ sent: trigger === "route" ? [] : ["Work Experience From|2019-05|fill"], corrections: 0 });
    });
    test(`nothing typed, then ${trigger}: Fill's, as before`, () => {
      expect(dp(`none_${trigger}`)).toEqual({ sent: trigger === "route" ? [] : ["Work Experience From|2019-05|fill"], corrections: 0 });
    });
  }
  test("a plain text box retyped during the pass: sent as theirs, and Undo leaves the person's text alone", () => {
    const t = got.duringPassText as Record<string, { sent: string[]; corrections: number; undo: Record<string, unknown> }>;
    expect(t.other!.sent).toEqual(["Preferred name|Alex|own"]);
    expect(t.other!.undo).toEqual({ restored: 1, edited: 1, manual: 0, gone: 0, name: "Alex" });
    expect(t.none!.undo).toEqual({ restored: 2, edited: 0, manual: 0, gone: 0, name: "" });
  });
});

describe("overlapping Fill passes keep watching for the person's input until the last ends", () => {
  type Row = { filledBy: unknown; sent: string[]; undo: { edited: number; name: string }; watchers: number };
  const ow = (): { rows: Record<string, Row>; orders: Record<string, number[]> } => got.overlapWatch as { rows: Record<string, Row>; orders: Record<string, number[]> };
  for (const k of ["plain", "overlap"]) {
    test(`${k === "overlap" ? "a fillRef starts and ends inside a fillAll's hold" : "one pass"}, the person retypes a field Fill wrote: theirs, kept by Undo, sent as own`, () => {
      expect(ow().rows[k]).toEqual({ filledBy: null, sent: ["Preferred name|Alex|own"], undo: { edited: 1, name: "Alex" }, watchers: 0 });
    });
  }
  test("three overlapping passes ending in any order: the watch count falls to 0 and stays there", () => {
    for (const order of ["012", "210", "102"]) expect(ow().orders[order]).toEqual([3, 2, 1, 0, 0]);
  });
});

describe("guards: one wrapper per date part, shown-only values, page hidden mid-pass", () => {
  test("one wrapper per part (Month, Year apart): no year-only date, no orphaned month; the scan is main's", () => {
    expect(got.wrapperPerPart).toEqual({ field: ["native:Month:", "native:Year:"], noField: ["native:Month:", "native:Year:"] });
  });
  test("boxes show 03/2018 while inputs read empty: without Overwrite the date holds a value and is left alone", () => {
    expect((got.shownOnly as Record<string, unknown>).plain).toEqual({ res: { filled: false, reason: "has_value", detail: "" }, values: ["", ""], displays: ["03", "2018"] });
  });
  test("the same with Overwrite: replaced as before", () => {
    expect((got.shownOnly as Record<string, unknown>).overwrite).toEqual({ res: { filled: true, reason: "", detail: "" }, values: ["5", "2019"], displays: ["05", "2019"] });
  });
  test("the page goes away while Fill waits: a date typed meanwhile that Fill had not started on goes out as the person's", () => {
    expect((got.goneMidPass as Record<string, string[]>).other).toEqual(["Education To (Actual or Expected)|2016|own"]);
  });
  test("the page goes away while Fill waits: the date Fill already wrote is not sent then, whatever it holds", () => {
    expect((got.goneMidPass as Record<string, string[]>).same).toEqual([]);
  });
});

describe("the step ends at every flush, sent or not", () => {
  test("a date only clicked, then Next with nothing to send: a dialog click on the next step reads nothing (the same click on the step does)", () => {
    expect(got.stepReset).toEqual({ queriesNextStep: 0, queriesSameStep: 1 });
  });
});

describe("Fill's lost write after the person's click: what Fill left on the page is not sent as theirs", () => {
  type Res = { sent: string[]; incomplete: number | null; shown: string };
  for (const trigger of ["next", "route", "pagehide", "submit"]) {
    test(`month kept, year refused (05/YYYY left), then ${trigger}: nothing sent, and no half date counted as the person's`, () => {
      const r = (got.residue as Record<string, Res>)[trigger]!;
      expect(r.shown).toBe("05/YYYY");
      expect(r.sent).toEqual([]);
      expect(r.incomplete ?? 0).toBe(0);
    });
  }
});

describe("a Fill or Undo pass that outlasts the tracker's delayed read: the person's click before it never makes Fill's value theirs", () => {
  type Held = { sent: string[]; passMs: number; commitMs: number; from: string; inWindow: boolean };
  const hp = (k: string): Held => (got.heldPass as Record<string, Held>)[k]!;
  for (const trigger of ["next", "route", "pagehide", "submit"]) {
    test(`click the empty date, Fill held past commitMs, then ${trigger}: never sent as the person's`, () => {
      const h = hp(`fill_${trigger}`);
      expect(h.from).toBe("5-2019"); // Fill wrote the date: the attribution below is about its value
      expect(h.passMs).toBeGreaterThan(h.commitMs);
      expect(h.sent.some(s => s.endsWith("|own"))).toBe(false);
      // A click or a submit reads the page again, so the date goes out as Fill's (learn-on-submit rules); a route change or
      // pagehide reads nothing new, so nothing goes out.
      expect(h.sent).toEqual(trigger === "next" || trigger === "submit" ? ["Work Experience From|2019-05|fill"] : []);
    });
    test(`click the date Fill overwrote, then ${trigger} while Undo is half done (old year, Fill's month): the mix is never the person's`, () => {
      const h = hp(`undo_${trigger}`);
      expect(h.inWindow).toBe(true);
      expect(h.passMs).toBeGreaterThan(h.commitMs);
      // The real widget holds the month unpadded ("1", shown "01"), so Undo puts back exactly the "1" it found.
      expect(h.from).toBe("1-2017");
      expect(h.sent.some(s => s.endsWith("|own"))).toBe(false);
      // What goes out is the value Fill wrote, read as Fill's before Undo began (learn-on-submit rules), never 2017-05.
      expect(h.sent).toEqual(["Work Experience From|2019-05|fill"]);
    });
    test(`the person edits the date after a held Fill, then ${trigger}: learned as theirs`, () => {
      expect(hp(`editAfter_${trigger}`).sent).toEqual(["Work Experience From|2018-03|own"]);
    });
  }
});

describe("Undo's own focus moves are Fill's too: touch first, Fill, Undo, then each trigger", () => {
  const tu = (): Record<string, { sent: string[]; incomplete: number | null }> => got.touchUndo as Record<string, { sent: string[]; incomplete: number | null }>;
  for (const trigger of ["next", "route", "pagehide", "submit"]) {
    test(`undone on the keystroke model, then ${trigger}: nothing sent, no half date counted`, () => {
      expect(tu()[`keys_${trigger}`]!.sent).toEqual([]);
      expect(tu()[`keys_${trigger}`]!.incomplete ?? 0).toBe(0);
    });
  }
  for (const trigger of ["next", "submit"]) {
    test(`Undo could not clear the widget, then ${trigger}: the date on the page is still Fill's, and is read as Fill's`, () => {
      expect(tu()[`stuck_${trigger}`]).toEqual({ sent: ["Work Experience From|2019-05|fill"], incomplete: 0 });
    });
  }
  for (const trigger of ["route", "pagehide"]) {
    test(`Undo could not clear the widget, then ${trigger}: nothing was held from Undo's focus moves`, () => {
      expect(tu()[`stuck_${trigger}`]!.sent).toEqual([]);
    });
  }
});


describe("PR review: each claim reproduced, then fixed", () => {
  type U = { res: Record<string, unknown>; afterFill: string[]; rep: Record<string, number>; afterUndo: string[] };
  const rv = (): Record<string, unknown> => got.review as Record<string, unknown>;
  // Chosen behaviour (kept on purpose): once the person types in a date Fill is writing, the date is theirs as it stands, Fill's part
  // included. Fill stops (has_value), Undo leaves it, and it is learned as they leave it: the rule for a text field they retype
  // mid-pass, and putting Fill's part back would move focus while they type.
  test("chosen: the person types the month while Fill still writes the year: the date is theirs as it stands, and Undo leaves it", () => {
    const r = rv().stampDuring as U;
    // Fill stops at the person's keys and does not claim the date: it is theirs, as a date that held a value.
    expect(r.res).toEqual({ filled: false, reason: "has_value", detail: "" });
    expect(r.afterFill).toEqual(["07", "2019"]);
    expect(r.rep).toEqual({ restored: 0, edited: 0, manual: 0, gone: 0 });
    expect(r.afterUndo).toEqual(["07", "2019"]);
  });
  test("chosen: the person types the year while Fill still writes the month: Fill stops, keeps its month there, never types over their year", () => {
    const r = rv().stopDuring as U;
    expect(r.res).toEqual({ filled: false, reason: "has_value", detail: "" });
    // The month Fill had written stays on screen (Fill writes nothing more in a date the person is entering); the year is theirs.
    expect(r.afterFill).toEqual(["05", "2024"]);
    expect(r.rep).toEqual({ restored: 0, edited: 0, manual: 0, gone: 0 });
    expect(r.afterUndo).toEqual(["05", "2024"]);
  });
  test("a text field the person retypes while Fill's write settles: their text is not recorded as Fill's, and Undo keeps it", () => {
    expect(rv().textSettle).toEqual({ hooked: true, outcome: ["filled"], afterFill: null, rep: { restored: 0, edited: 0, manual: 0, gone: 0 }, afterUndo: "Alex" });
  });
  test("a year whose last digit clears the month (INFERRED widget): not reported filled, and the date is put back", () => {
    expect(rv().yearResets).toEqual({ res: { filled: false, reason: "manual", detail: "the page did not keep the value" }, afterFill: ["MM", "YYYY"] });
  });
  test("a hidden tab whose page clears the year before the late check: not filled, and Fill's month is put back too", () => {
    expect(rv().lateLost).toEqual({ checkpoint: "late check", res: { filled: false, reason: "manual", detail: "the page did not keep the value" }, afterFill: ["MM", "YYYY"] });
  });
  test("boxes showing 03/2018 over empty inputs: Overwrite, then Undo shows 03/2018 again", () => {
    const r = rv().shownUndo as U;
    expect(r.afterFill).toEqual(["05", "2019"]);
    expect(r.rep).toEqual({ restored: 1, edited: 0, manual: 0, gone: 0 });
    expect(r.afterUndo).toEqual(["03", "2018"]);
  });
  test("the person types while Undo puts the date back: Undo stops, keeps their month, and counts the date edited", () => {
    const r = rv().undoDuring as U;
    expect(r.afterFill).toEqual(["05", "2019"]);
    expect(r.rep).toEqual({ restored: 0, edited: 1, manual: 0, gone: 0 });
    // The year Undo had already put back stays put back; the month is the person's.
    expect(r.afterUndo).toEqual(["08", "YYYY"]);
  });
  test("a prefilled date Fill overwrote, clicked once, then Undo: the prefilled date is not learned as the person's", () => {
    expect(rv().undoBaseline).toEqual({ afterFill: "05/2019", rep: { restored: 2, edited: 0, manual: 0, gone: 0 }, afterUndo: "03/2018", sent: [] });
  });
  test("a prefilled date changed, saved, then changed back: the return is learned too", () => {
    expect(rv().aba).toEqual(["Work Experience From|2018-07|own", "Work Experience From|2018-03|own"]);
  });
  test("a date Fill visited and left, edited by the person while the pass runs, then pagehide: their date is sent", () => {
    const r = rv().skippedTouched as { outcomes: string[]; sent: string[] };
    expect(r.outcomes.slice(0, 2)).toEqual(["Work Experience From|has_value", "Work Experience To|filled"]);
    expect(r.sent).toEqual(["Work Experience From|2018-07|own"]);
  });
  test("the person enters another date while Fill holds its pass, then Next: their date is sent at Next", () => {
    const r = rv().nextDuring as { outcomes: string[]; atNext: string[]; afterPass: string[] };
    expect(r.outcomes.slice(0, 2)).toEqual(["Work Experience From|filled", "Work Experience To|has_value"]);
    expect(r.atNext).toEqual(["Work Experience To|2018-07|own"]);
    expect(r.afterPass).toEqual(["Work Experience To|2018-07|own"]);
  });
  test("the person retypes the date Fill just wrote, then Next while the pass runs: sent once the pass is over, with no second Next", () => {
    expect(rv().nextTouched).toEqual({ atNext: [], afterPass: ["Work Experience From|2018-07|own"] });
  });
  test("Save between the month and the year of Fill's overwrite: the new month with the old year is never sent", () => {
    // mid proves the Save landed on the mix; Fill's finished date is its own, never the person's.
    // The pass-end re-run reads only the deferred dates and sends none Fill wrote (a Fill-tagged row entrenches nothing on receipt).
    expect(rv().saveDuring).toEqual({ mid: "05/2018", shown: "05/2019", sent: [] });
  });
  test("the final Submit pressed while a pass holds the date Fill wrote: the pass-end re-run never sends a final capture, and not Fill's date", () => {
    expect(rv().finalDuring).toEqual({ atSubmit: [], afterPass: [] });
  });
  test("a trusted input with no key or pointer press (voice control, a browser's autofill) on the month while Fill writes the year: theirs, never wiped", () => {
    const r = rv().voiceDuringDate as U;
    expect(r.res).toEqual({ filled: false, reason: "has_value", detail: "" });
    expect(r.afterFill).toEqual(["07", "2019"]);
    expect(r.rep).toEqual({ restored: 0, edited: 0, manual: 0, gone: 0 });
    expect(r.afterUndo).toEqual(["07", "2019"]);
  });
  test("the same input with no press on a text field during Fill's write: not recorded as Fill's, and Undo keeps it", () => {
    expect(rv().voiceDuringText).toEqual({ hooked: true, outcome: ["filled"], afterFill: null, rep: { restored: 0, edited: 0, manual: 0, gone: 0 }, afterUndo: "Alex" });
  });
  test("a split date whose question says \"current value is\" before \"date of birth\" is still secret (its name is cut, its sensitivity is not)", () => {
    expect(got.dobDate).toEqual(["If the current value is wrong, enter your date of birth|secret", "Date of birth|secret", "Graduation date|standard"]);
  });
  test("a half date typed while a batch is being sent is reported by that flush, and again by the next flush of the same step", () => {
    expect(rv().halfDuringSend).toEqual({ typedDuringSend: true, halves: [1, 1] });
  });
  test("Undo puts From back, then the person enters a new From while Undo waits on To: counted edited, not restored, and learned at Next", () => {
    expect(rv().editAfterRestore).toEqual({ afterFill: ["05/2019", "06/2021"], rep: { restored: 1, edited: 1, manual: 0, gone: 0 }, afterUndo: ["07/2018", "MM/YYYY"], sent: ["Work Experience From|2018-07|own"] });
  });
  test("a date changed with no event on it (a calendar pick) after Undo put it back, while Undo waits on another: edited, not restored", () => {
    expect(rv().pickAfterRestore).toEqual({ rep: { restored: 1, edited: 1, manual: 0, gone: 0 }, edited: ["Work Experience From"], afterUndo: ["07/2018", "MM/YYYY"] });
  });
  test("the person retypes the date Fill wrote during the hold, then the final Submit: the correction is sent once after the pass, final false", () => {
    expect(rv().finalRetyped).toEqual({ atSubmit: [], afterPass: ["Work Experience From|2018-07|own|step"] });
  });
  test("the final Submit pressed while a pass holds the date, then the page moves to another step before the pass ends: nothing final is sent", () => {
    expect(rv().finalMoved).toEqual({ afterPass: [] });
  });
  test("the person's own date, overwritten by Fill and put back by Undo, is still theirs and learned at Next", () => {
    expect(rv().ownRestored).toEqual({ afterFill: "05/2019", rep: { restored: 1, edited: 0, manual: 0, gone: 0 }, afterUndo: "07/2018", sent: ["Work Experience From|2018-07|own"] });
  });
  test("a date's name found by the cut is secret while the whole inner text reads as self-ID: the stricter, secret, wins", () => {
    expect(got.dobInner).toEqual({ found: "Date of birth|secret", wholeReads: "self_id" });
  });
  test("the person clears the month during Fill's first settle: no setter retry over their clear", () => {
    expect(rv().clearDuringSettle).toEqual({ res: { filled: false, reason: "has_value", detail: "" }, afterFill: ["MM", "YYYY"] });
  });
  test("the person moves focus to another field while a date part settles: focus stays where they put it", () => {
    expect(rv().focusMoved).toEqual({ filled: true, shown: "05/2019", where: "to month (where the person put it)" });
  });
  test("the page puts a new month display in place of the one Fill wrote through (INFERRED widget): judged by the new one, not filled, put back", () => {
    expect(rv().displaySwapped).toEqual({ res: { filled: false, reason: "manual", detail: "the page did not keep the value" }, afterFill: ["MM", "YYYY"] });
  });
  test("Save while Fill writes another date, on a prefilled date the person clicked and left: the Save itself captures it, as outside a pass", () => {
    expect(rv().saveUntouched).toEqual({ outside: ["Work Experience From|2018-03|own"], during: ["Work Experience From|2018-03|own"], clickDuring: ["Work Experience From|2018-03|own"] });
  });
  test("a hidden tab: a date the late check accepted, then taken back while another date is put back, is checked again: not filled, put back", () => {
    expect(rv().lateAfterRollback).toEqual({ checkpoint: "late check", fromCleared: true, outcomes: ["Work Experience From|manual", "Work Experience To|manual"], shown: ["MM/YYYY", "MM/YYYY"] });
  });
  test("a page script changes the date after the person's pick and fires pagehide itself: nothing fresh is read; the browser's pagehide sends the pick", () => {
    expect(rv().pagehideTrust).toEqual({ page: [], browser: ["Work Experience From|2019-05|own"] });
  });
  test("Undo whose month write moves the year (03/2019, not the 03/2018 before Fill): manual, Fill's record kept; the control is restored", () => {
    expect(rv().wrongRestore).toEqual({
      control: { afterFill: "05/2019", rep: { restored: 1, edited: 0, manual: 0, gone: 0 }, afterUndo: "03/2018", outlined: false },
      moves: { afterFill: "05/2019", rep: { restored: 0, edited: 0, manual: 1, gone: 0 }, afterUndo: "03/2019", outlined: true },
    });
  });
  test("the person finishes a date while Fill writes another, the page hides it, then Save: its deferred read is kept and it is sent", () => {
    expect(rv().hiddenDuringSave).toEqual({ atSave: ["Work Experience From|2018-07|own"] });
  });
  test("Save during a pass, then a new step with an untouched prefill before the pass ends: the re-run does not capture it (a Save there does)", () => {
    expect(rv().saveScope).toEqual({ afterPass: [], control: ["Team name|Synthetic Team|own"] });
  });
  test("a date Fill's failed write or Undo's failed put-back leaves as a mix is nobody's: never sent as the person's (INFERRED widgets)", () => {
    const m = rv().mixedDate as Record<string, { outcome: string[]; atNext: string[]; rep: Record<string, number>; afterUndoNext: string[] }>;
    // (a) The clicked prefill under a failed overwrite whose put-back fails too (Fill's month over the old year): nothing at Next.
    expect(m["yearIgnores+keysOnly"]).toMatchObject({ outcome: ["manual"], afterFill: "57/2018", atNext: [], afterUndoNext: [] });
    // Fill's write holds, Undo's put-back leaves a mix (manual): the Next after Undo sends nothing.
    expect(m["monthSetsYear+keysOnly"]).toMatchObject({ outcome: ["filled"], atNext: ["Work Experience From|2019-05|fill"], rep: { restored: 0, edited: 0, manual: 1, gone: 0 }, afterUndoNext: [] });
    // Controls: a put-back that reads as before is not a mix, and sends nothing either.
    for (const k of ["yearIgnores", "yearResetsMonth+keysOnly"]) expect(m[k]).toMatchObject({ outcome: ["manual"], afterFill: "07/2018", atNext: [], afterUndoNext: [] });
  });
  test("the person's own sent date, then a failed overwrite leaves a mix: the mix is not sent; their next own entry is", () => {
    expect(rv().mixedOwn).toEqual({ typedBox: "07/2018", first: ["Work Experience From|2018-07|own"], outcome: ["manual"], afterFill: "57/2018", mixed: [], retyped: "02/2020", again: ["Work Experience From|2020-02|own"] });
  });
  test("a calendar pick, then pagehide before the delayed commit: the pick is sent", () => {
    expect(rv().calendarHide).toEqual({ shown: "05/2019", sent: ["Work Experience From|2019-05|own"] });
  });
  test("the half-date notice is said with a refusal, a failure and a full bank, and alone", () => {
    const n = rv().notice as string[];
    expect(n.slice(0, 4).every(s => s.endsWith("; 1 date not saved: incomplete"))).toBe(true);
    expect(n[0]).toStartWith("Not saved: the host is disabled");
    expect(n[1]).toStartWith("Could not save answers");
    expect(n[2]).toStartWith("Not saved: the answer bank is full");
    expect(n[3]).toStartWith("Saved 1 answers (next)");
    expect(n[4]).toBe("Not saved: 1 date not saved: incomplete");
    expect(n[5]).toBe("");
  });
});

describe("display-only Workday dates: extract reads dateSection<Part>-display when input.value stays empty", () => {
  type DisplayOnly = {
    scan: { emptyScan: string[]; emptyRead: string[]; filledScan: string[]; filledRead: string[]; filledValues: string[]; filledDisplays: string[]; staleClearedRead: string[] };
    capture: Capture;
    readback: { filled: boolean; valuesAfterFill: string[]; afterFill: Array<{ label: string; held: boolean }>; afterClear: Array<{ label: string; held: boolean }> };
    undo: { filled: boolean; beforeUndo: { values: string[]; displays: string[]; read: string[] }; rep: Record<string, number>; afterUndo: { values: string[]; displays: string[]; read: string[] } };
  };
  const d = (): DisplayOnly => got.displayOnly as DisplayOnly;

  test("scanForm and readRefValue read display digits while input.value is empty, and return [] when masked or cleared over stale input.value", () => {
    expect(d().scan).toEqual({
      emptyScan: [],
      emptyRead: [],
      filledScan: ["2019-05"],
      filledRead: ["2019-05"],
      filledValues: ["", ""],
      filledDisplays: ["05", "2019"],
      staleClearedRead: [],
    });
  });

  test("capture on a display-only keys widget sends all entered dates", () => {
    expect(d().capture.sent).toEqual(ALL);
  });

  test("evaluateWrites reports held: true after fill and held: false after the display boxes are cleared", () => {
    expect(d().readback).toEqual({
      filled: true,
      valuesAfterFill: ["", ""],
      afterFill: [{ label: "Work Experience From", held: true }],
      afterClear: [{ label: "Work Experience From", held: false }],
    });
  });

  test("undoFill after a manual display edit leaves the person's edit untouched and reports edited: 1", () => {
    expect(d().undo).toEqual({
      filled: true,
      beforeUndo: { values: ["", ""], displays: ["07", "2018"], read: ["2018-07"] },
      rep: { restored: 0, edited: 1, manual: 0, gone: 0 },
      afterUndo: { values: ["", ""], displays: ["07", "2018"], read: ["2018-07"] },
    });
  });
});
