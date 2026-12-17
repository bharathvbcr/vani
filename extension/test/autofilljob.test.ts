import { describe, expect, test } from "bun:test";
import {
  AUTOFILL_TIMEOUT_MS, MAX_BANK, MAX_FIELDS, MAX_OPTIONS, MAX_REQUEST_BYTES, PROVIDER_OPTIONS, PROVIDERS, REQUEST_BYTE_BUDGET, type ReviewSource,
  autofillFailure, buildAutofillRequest, canApply, fillState, parseAutofillReply, parseProvider, providerName, reasonsByLabel, retell,
  inApplyAll, reviewMatch, reviewTitle, saveAs, sendOptions, summaryLine, trimmedNote, type Proposal, changeText, proposedValue, settleApply,
} from "../src/autofilljob";
import { mergeCapture } from "../src/bank";
import type { Answer, Bank, FieldInfo, Match } from "../src/types";

const NOW = "2026-11-01T00:00:00.000Z";

function info(label: string, over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over };
}
function answer(key: string, value: string[], over: Partial<Answer> = {}): Answer {
  return { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: NOW, review: false, ...over };
}
function bankOf(answers: Answer[], captureSelfId = false): Bank {
  return { version: 1, answers: Object.fromEntries(answers.map(a => [a.key, a])), settings: { captureSelfId, disabledHosts: [] } };
}
function src(i: FieldInfo, over: Partial<ReviewSource> = {}): ReviewSource {
  return { info: i, value: i.value, ...over };
}
function match(key: string, over: Partial<Match> = {}): Match {
  return { answer: answer(key, ["x"]), via: "label", score: 0.9, value: ["x"], review: false, ...over };
}
const JOB = { company: "Acme", title: "Engineer", description: "Build things." };
const HREF = "https://boards.greenhouse.io/acme/jobs/1?token=secret#apply";

function build(sources: ReviewSource[], bank: Bank = bankOf([]), provider: "" | "claude-code" = "claude-code") {
  const r = buildAutofillRequest(sources, { provider, job: JOB, href: HREF, bank });
  if (!r.ok) throw new Error(r.error);
  return r.built;
}

describe("provider preference", () => {
  test("only known providers are read; anything else is Vani's default", () => {
    for (const p of PROVIDERS) expect(parseProvider(p)).toBe(p);
    for (const x of [undefined, null, 1, "Claude-Code", "openai", "manvi ", {}]) expect(parseProvider(x)).toBe("");
  });
  test("names, title and popup options", () => {
    expect(providerName("claude-code")).toBe("Claude Code");
    expect(providerName("antigravity")).toBe("Antigravity");
    expect(providerName("manvi")).toBe("Manvi");
    expect(providerName("anthropic")).toBe("Claude (Manvi)");
    expect(providerName("gemini")).toBe("Google AI Studio (Gemini)");
    expect(providerName("subq")).toBe("SubQ Snap");
    expect(providerName("openrouter")).toBe("Liquid (OpenRouter)");
    expect(providerName("gemini-decision")).toBe("Gemini Decision");
    expect(providerName("")).toBe("Vani's default provider");
    expect(reviewTitle("claude-code")).toBe("Ask Claude Code to check this form against your saved answers and fix what Fill got wrong");
    expect(PROVIDER_OPTIONS).toEqual({
      "": "Vani's configured autofill route",
      "claude-code": "Claude Code (your Claude login)",
      antigravity: "Antigravity (your Google login)",
      manvi: "Manvi (Vani's configured model, metered)",
      anthropic: "Claude via Manvi (Anthropic, metered)",
      gemini: "Gemini via Manvi (Google AI Studio, metered)",
      subq: "SubQ Snap (dedicated decision model, metered)",
      openrouter: "Liquid via OpenRouter (dedicated decision model, metered)",
      "gemini-decision": "Gemini Decision (dedicated decision model, metered)",
    });
    expect(AUTOFILL_TIMEOUT_MS).toBe(215_000);
  });
});

describe("fill state", () => {
  test("still Fill's value: confident or review, with the match's facts", () => {
    const m = match("email", { note: "saved 30 days ago" });
    expect(fillState(src(info("Email", { value: ["a@b.c"] }), { filledBy: { key: "email", review: false }, match: m })))
      .toEqual({ state: "confident", via: "label", score: 0.9, key: "email", note: "saved 30 days ago" });
    expect(fillState(src(info("Email", { value: ["a@b.c"] }), { filledBy: { key: "email", review: true } }))).toEqual({ state: "review", key: "email" });
    // A match for another answer than the one Fill wrote is not this fill's story.
    expect(fillState(src(info("Email", { value: ["a@b.c"] }), { filledBy: { key: "email", review: false }, match: match("other") }))).toEqual({ state: "confident", key: "email" });
  });
  test("empty: none, with the last Fill's reason and the match", () => {
    expect(fillState(src(info("Phone"), { reason: "no_option", match: match("phone", { via: "fuzzy", score: 0.7 }) })))
      .toEqual({ state: "none", via: "fuzzy", score: 0.7, key: "phone", reason: "no_option" });
    expect(fillState(src(info("Phone", { value: ["  "] }), { reason: "too_long" }))).toEqual({ state: "none", reason: "too_long" });
    // A reason that is not a code is not sent.
    expect(fillState(src(info("Phone"), { reason: "x y <b>" }))).toEqual({ state: "none" });
    // An unchecked single checkbox reads "no": it is empty, not the person's answer.
    expect(fillState(src(info("I agree", { kind: "checkbox", value: ["no"] })))).toEqual({ state: "none" });
  });
  test("a value Vani did not write is typed", () => {
    expect(fillState(src(info("Name", { value: ["Ada"] })))).toEqual({ state: "typed" });
    expect(fillState(src(info("I agree", { kind: "checkbox", value: ["yes"] })))).toEqual({ state: "typed" });
  });
});

describe("request", () => {
  test("shape: ids, label, options, limits, values, posting URL without query or fragment, provider", () => {
    const b = build([
      src(info("Years of Go", { required: true, maxChars: 80, value: ["7"] }), { filledBy: { key: "years of go", review: false } }),
      src(info("Country", { kind: "select", options: ["", "Canada", "Canada", "India"], multi: false })),
      src(info("Skills", { kind: "checkbox", options: ["Go", "Rust"] })),
    ], bankOf([answer("years of go", ["7"])]));
    expect(b.request).toEqual({
      v: 1, provider: "claude-code",
      job: { company: "Acme", title: "Engineer", description: "Build things.", url: "https://boards.greenhouse.io/acme/jobs/1" },
      fields: [
        { id: "a0", label: "Years of Go", kind: "text", required: true, max_chars: 80, value: ["7"], fill: { state: "confident", key: "years of go" } },
        { id: "a1", label: "Country", kind: "select", options: ["Canada", "India"], fill: { state: "none" } },
        { id: "a2", label: "Skills", kind: "checkbox", options: ["Go", "Rust"], multi: true, fill: { state: "none" } },
      ],
      bank: [{ key: "years of go", labels: ["years of go"], value: ["7"], kind: "text", updated_at: NOW }],
    });
    expect([...b.index]).toEqual([["a0", 0], ["a1", 1], ["a2", 2]]);
  });
  test("Vani's default sends no provider key", () => {
    expect("provider" in build([src(info("City"))], bankOf([]), "").request).toBe(false);
  });
  test("secret, self-ID (setting off), file/password/hidden and essay fields are not sent", () => {
    const sources = [
      src(info("Password", { kind: "password", value: ["hunter2"] })),
      src(info("Social Security Number", { value: ["123-45-6789"] })),
      src(info("Card", { autocomplete: "cc-number", value: ["4111"] })),
      src(info("Gender", { kind: "select", options: ["Female", "Male"] })),
      src(info("Resume", { kind: "file" })),
      src(info("token", { kind: "hidden", value: ["abc"] })),
      src(info("Why do you want to work at Acme?", { kind: "textarea" })),
      src(info("City", { value: ["Austin"] })),
    ];
    const b = build(sources);
    expect(b.request.fields.map(f => f.label)).toEqual(["City"]);
    expect(b.trimmed.excludedFields).toBe(7);
    const text = JSON.stringify(b.request);
    for (const s of ["hunter2", "123-45-6789", "4111", "abc"]) expect(text).not.toContain(s);
    // With self-ID on, the gender question goes.
    const on = build(sources, bankOf([], true));
    expect(on.request.fields.map(f => f.label)).toEqual(["Gender", "City"]);
  });
  test("secret, self-ID (setting off), untouchable and essay answers are not sent, whatever their stored sensitivity says", () => {
    const answers = [
      answer("ssn", ["123-45-6789"], { sensitivity: "secret" }),
      answer("passport number", ["X1234567"]), // saved as "standard" by an older rule: classified again
      answer("gender", ["Female"], { sensitivity: "self_id" }),
      answer("race", ["Decline"]), // stored standard, wording is self-ID
      answer("cover letter file", ["c.pdf"], { kind: "file" }),
      answer("why us", ["Because"], { labels: ["why do you want to work here"] }),
      answer("city", ["Austin"]),
    ];
    const b = build([src(info("City"))], bankOf(answers));
    expect(b.request.bank.map(a => a.key)).toEqual(["city"]);
    expect(b.trimmed.excludedAnswers).toBe(6);
    const text = JSON.stringify(b.request);
    for (const s of ["123-45-6789", "X1234567", "Female", "c.pdf", "Because"]) expect(text).not.toContain(s);
    const on = build([src(info("City"))], bankOf(answers, true));
    expect(on.request.bank.map(a => a.key).sort()).toEqual(["city", "gender", "race"]);
  });
  test("an answer too large to send whole is left out, never cut", () => {
    const b = build([src(info("City"))], bankOf([answer("bio", ["x".repeat(8001)]), answer("many", Array.from({ length: 51 }, (_, i) => `v${i}`)), answer("k".repeat(513), ["v"]), answer("ok", ["v"])]));
    expect(b.request.bank.map(a => a.key)).toEqual(["ok"]);
  });
  test("at most 150 fields and 500 answers, newest answers kept", () => {
    const sources = Array.from({ length: 160 }, (_, i) => src(info(`Question ${i}`)));
    const answers = Array.from({ length: 520 }, (_, i) => answer(`k${i}`, ["v"], { updatedAt: new Date(Date.UTC(2026, 0, 1, 0, 0, i)).toISOString() }));
    const b = build(sources, bankOf(answers));
    expect(b.request.fields.length).toBe(MAX_FIELDS);
    expect(b.request.bank.length).toBe(MAX_BANK);
    expect(b.request.bank[0]!.key).toBe("k519");
    expect(b.request.bank.some(a => a.key === "k0")).toBe(false);
    expect(b.trimmed).toMatchObject({ fields: 10, answers: 20 });
    expect(trimmedNote(b.trimmed)).toBe("10 fields past the limit not sent; 20 older saved answers not sent (too many to send at once)");
  });
  test("the byte cap: oldest answers go first, then the last fields", () => {
    // Eight values of 990 characters: each short enough to read for personal data (fieldtriage.MaxLabelRunes), about 8 KB an answer.
    const big = Array.from({ length: 8 }, (_, k) => `${k}${"y".repeat(989)}`);
    const answers = Array.from({ length: 200 }, (_, i) => answer(`k${i}`, big, { updatedAt: new Date(Date.UTC(2026, 0, 1, 0, 0, i)).toISOString() }));
    const b = build([src(info("City"))], bankOf(answers));
    expect(b.bytes).toBeLessThanOrEqual(REQUEST_BYTE_BUDGET);
    expect(REQUEST_BYTE_BUDGET).toBeLessThan(MAX_REQUEST_BYTES);
    expect(new TextEncoder().encode(JSON.stringify(b.request)).length).toBe(b.bytes);
    expect(b.request.bank.length).toBeGreaterThan(0);
    expect(b.request.bank.length).toBeLessThan(200);
    expect(b.request.bank[0]!.key).toBe("k199"); // the newest stay
    expect(b.trimmed.answers).toBe(200 - b.request.bank.length);
    // Fields alone over the budget: the last ones are left out.
    const fat = Array.from({ length: 150 }, (_, i) => src(info(`Q${i}`, { kind: "select", options: Array.from({ length: 40 }, (_, k) => `${i}-${k}-${"o".repeat(250)}`) })));
    const f = build(fat);
    expect(f.bytes).toBeLessThanOrEqual(REQUEST_BYTE_BUDGET);
    expect(f.request.fields.length).toBeLessThan(150);
    expect(f.trimmed.fields).toBe(150 - f.request.fields.length);
    expect(f.request.fields[0]!.id).toBe("a0");
  });
  test("labels, values and descriptions are clipped to vani's bounds; a long value is read for personal data, not withheld for its length", () => {
    const b = buildAutofillRequest([src(info("L".repeat(1200), { kind: "textarea" })), src(info("Summary", { kind: "textarea", value: ["v".repeat(9000)] }))], {
      provider: "", job: { ...JOB, description: "d".repeat(30_000) }, href: "javascript:alert(1)", bank: bankOf([]),
    });
    if (!b.ok) throw new Error(b.error);
    expect(b.built.request.fields[0]!.label.length).toBe(1000);
    // The value is clipped to 8000 and sent, read for personal data like any other; a 1200-character question cannot be read, so its value would be withheld.
    const f = b.built.request.fields[1]!;
    expect(f.value![0]!.length).toBe(8000);
    expect(f.value_withheld).toBeUndefined();
    expect(b.built.request.job.description.length).toBe(20_000);
    expect(b.built.request.job.url).toBe("");
  });
  test("past 200 options, the ones the field holds or the bank answers are kept, in page order", () => {
    const opts = Array.from({ length: 250 }, (_, i) => `Country ${i}`);
    const got = sendOptions(opts, ["Country 240"], new Set(["country249"]));
    expect(got.length).toBe(MAX_OPTIONS);
    expect(got).toContain("Country 240");
    expect(got).toContain("Country 249");
    expect(got.indexOf("Country 240")).toBeLessThan(got.indexOf("Country 249"));
    expect(sendOptions(["a", " a ", "", "x".repeat(301), "b"], [], new Set())).toEqual(["a", "b"]);
  });
  test("nothing to send is an error, not an empty job", () => {
    const r = buildAutofillRequest([src(info("Password", { kind: "password" }))], { provider: "", job: JOB, href: HREF, bank: bankOf([]) });
    expect(r.ok).toBe(false);
  });
  test("the last Fill's reasons by label; a label two fields share with different reasons is dropped", () => {
    const m = reasonsByLabel([
      { label: "A", filled: false, reason: "no_match" }, { label: "B", filled: true }, { label: "C", filled: false, reason: "no_option" },
      { label: "C", filled: false, reason: "too_long" }, { label: "C", filled: false, reason: "no_option" }, { label: "D", filled: false, reason: "no_match" },
      { label: "D", filled: false, reason: "no_match" },
    ]);
    expect([...m]).toEqual([["A", "no_match"], ["D", "no_match"]]);
  });
});

describe("reply", () => {
  // No personal data here: autofill-personal.test.ts covers withheld answers and fields.
  const sent = build([
    src(info("Notice period and start"), {}),                                                   // a0 text, empty
    src(info("Work arrangement", { kind: "select", options: ["Hybrid", "On site", "Fully remote"] })), // a1 choice
    src(info("Short", { maxChars: 5 })),                                                         // a2 text with a limit
    src(info("Preferred team", { value: ["Ace"] })),                                             // a3 typed
    src(info("Tools", { kind: "checkbox", options: ["Go", "Rust", "Zig"] })),                     // a4 multi
  ], bankOf([answer("notice", ["Two weeks"]), answer("start", ["2027-01-04"]), answer("arrangement", ["Fully remote"]), answer("short", ["abc"])]));
  const set = (over: Record<string, unknown>) => ({ action: "set", from: ["notice"], basis: "derived", confidence: "low", reason: "r", ...over });

  test("a good reply", () => {
    const r = parseAutofillReply({
      provider: "claude-code", model: "opus", ms: 1234, kept: 2, rejected: [{ id: "a9", why: "no such field" }],
      fields: [
        set({ id: "a0", text: "Two weeks; from 2027-01-04", from: ["notice", "start"], confidence: "high" }),
        { id: "a1", action: "set", option_indexes: [2], values: ["Fully remote"], from: ["arrangement"], basis: "bank", confidence: "high", reason: "saved arrangement" },
        { id: "a2", action: "flag", reason: "required, no saved answer" },
        { id: "a4", action: "keep" },
      ],
    }, sent, "claude-code");
    if (!r.ok) throw new Error(r.error);
    expect(r).toMatchObject({ provider: "claude-code", model: "opus", ms: 1234, kept: 2, rejected: [{ id: "a9", why: "no such field" }], dropped: [] });
    expect(r.proposals).toEqual([
      // A derived value is never sure, whatever the provider said.
      { id: "a0", action: "set", text: "Two weeks; from 2027-01-04", from: ["notice", "start"], basis: "derived", confidence: "low", reason: "r", copy: false },
      { id: "a1", action: "set", values: ["Fully remote"], from: ["arrangement"], basis: "bank", confidence: "high", reason: "saved arrangement", copy: true },
      { id: "a2", action: "flag", from: [], basis: "derived", confidence: "low", reason: "required, no saved answer", copy: false },
    ]);
    // a9 was never sent, so no sent field is unused: the two left are what vani counted as kept.
    expect(summaryLine(r, sent.request.fields)).toBe("Claude Code reviewed 5 fields: 2 changes, 1 flagged, 2 kept, 1 proposal not used");
  });
  test("an error reply is a failure in words", () => {
    const cases: Array<[string, string]> = [
      ["not_installed", "Claude Code is not installed on this Mac."],
      ["not_logged_in", "Claude Code is not logged in: run it once in Terminal and log in."],
      ["timeout", "Claude Code took too long to review this form, so nothing was changed. Try again."],
      ["bad_output", "Claude Code did not answer in the expected format, so nothing was changed. Try again."],
    ];
    for (const [code, text] of cases) expect(parseAutofillReply({ error: "raw", code, provider: "claude-code" }, sent, "")).toEqual({ ok: false, code, error: text });
    expect(parseAutofillReply({ error: "field a1 has 300 options", code: "bad_request" }, sent, "manvi")).toEqual({ ok: false, code: "bad_request", error: "Vani refused the review request: field a1 has 300 options" });
    expect(parseAutofillReply({ error: "HTTP 500", code: "provider" }, sent, "antigravity")).toEqual({ ok: false, code: "provider", error: "Antigravity failed: HTTP 500" });
    expect(parseAutofillReply({ error: "x", code: "config" }, sent, "manvi").ok).toBe(false);
    // The agent's own codes keep Suggest's sentences.
    expect(parseAutofillReply({ error: "no such job j1", code: "agent" }, sent, "").ok).toBe(false);
    // runJob's failures are retold: its timeout names the provider.
    expect(retell({ ok: false, code: "timeout", error: "Vani took too long. Try again." }, "antigravity").error).toBe("Antigravity took too long to review this form, so nothing was changed. Try again.");
    expect(retell({ ok: false, code: "busy", error: "busy text" }, "antigravity").error).toBe("busy text");
    // An unknown code with no text gets the general refusal (suggestjob.jobError).
    expect(autofillFailure("weird", "", "")).toEqual({ ok: false, code: "weird", error: "Vani refused the request." });
  });
  test("a reply that is not one is a failure, never zero changes", () => {
    for (const x of [null, "ok", [], { fields: "x" }, { provider: "claude-code" }]) {
      expect(parseAutofillReply(x, sent, "claude-code")).toEqual({ ok: false, code: "bad_reply", error: "Vani sent a reply that is not a review." });
    }
  });
  const drops = (fields: unknown[]) => {
    const r = parseAutofillReply({ provider: "manvi", fields }, sent, "manvi");
    if (!r.ok) throw new Error(r.error);
    return { kept: r.proposals.map(p => p.id), why: r.dropped.map(d => `${d.id}: ${d.why}`) };
  };
  test("unknown and repeated ids are dropped", () => {
    expect(drops([set({ id: "zz", text: "x" }), set({ id: "a0", text: "Two weeks" }), set({ id: "a0", text: "Two weeks" }), "junk"])).toEqual({
      kept: ["a0"], why: ["zz: no such field", "a0: a second proposal for the same field", ": not a proposal"],
    });
  });
  test("options out of range, repeated, several for a single choice, or values that disagree", () => {
    expect(drops([
      set({ id: "a1", option_indexes: [3], from: ["arrangement"] }),
    ]).why).toEqual(["a1: an option index out of range or repeated"]);
    expect(drops([set({ id: "a1", option_indexes: [-1], from: ["arrangement"] })]).kept).toEqual([]);
    expect(drops([set({ id: "a1", option_indexes: [0, 1], from: ["arrangement"] })]).why).toEqual(["a1: several options for a single choice"]);
    expect(drops([set({ id: "a1", option_indexes: [1], values: ["Hybrid"], from: ["arrangement"] })]).why).toEqual(["a1: its option texts do not match its option indexes"]);
    expect(drops([set({ id: "a1", option_indexes: [], from: ["arrangement"] })]).why).toEqual(["a1: a choice with no options"]);
    expect(drops([set({ id: "a4", option_indexes: [0, 0], from: ["arrangement"] })]).why).toEqual(["a4: an option index out of range or repeated"]);
    expect(drops([set({ id: "a4", option_indexes: [0, 2], from: ["arrangement"] })]).kept).toEqual(["a4"]);
  });
  test("text over the field's limit, empty text, or a bank value that is not the answer", () => {
    expect(drops([set({ id: "a2", text: "abcdef", from: ["short"] })]).why).toEqual(["a2: the value is 6 characters and the field takes 5"]);
    expect(drops([set({ id: "a0", text: "   " })]).why).toEqual(["a0: an empty value"]);
    expect(drops([set({ id: "a0", text: "x".repeat(8001) })]).why).toEqual(["a0: a value over 8000 characters"]);
    expect(drops([set({ id: "a0", text: "Three months", basis: "bank" })]).why).toEqual(["a0: basis is bank but the value is not one of the named saved answers"]);
    expect(drops([set({ id: "a0" })]).why).toEqual(["a0: a text field with no text"]);
  });
  test("a flag needs a reason; a set needs sent answers and a basis; a typed field is never set", () => {
    expect(drops([{ id: "a0", action: "flag", reason: "  " }]).why).toEqual(["a0: a flag with no reason"]);
    expect(drops([set({ id: "a0", text: "Two weeks", from: ["ssn"] })]).why).toEqual(["a0: it does not name saved answers that were sent"]);
    expect(drops([set({ id: "a0", text: "Two weeks", from: [] })]).why).toEqual(["a0: it does not name saved answers that were sent"]);
    expect(drops([set({ id: "a0", text: "Two weeks", basis: "guess" })]).why).toEqual(["a0: no basis"]);
    expect(drops([set({ id: "a3", text: "Two weeks" })]).why).toEqual(["a3: the person typed this value"]);
    expect(drops([{ id: "a3", action: "flag", reason: "looks wrong" }]).kept).toEqual(["a3"]);
    expect(drops([{ id: "a0", action: "delete", reason: "x" }]).why).toEqual(["a0: an action that is neither set nor flag"]);
  });
  test("a bank copy is checked: case and punctuation aside, the text is the answer's value", () => {
    const r = parseAutofillReply({ fields: [set({ id: "a0", text: "TWO WEEKS", from: ["notice"], basis: "bank", confidence: "high" })] }, sent, "manvi");
    if (!r.ok) throw new Error(r.error);
    expect(r.proposals[0]).toMatchObject({ basis: "bank", confidence: "high", copy: true });
    // A choice whose option Fill would not pick from the named answer is not a copy, so not saved as one.
    const c = parseAutofillReply({ fields: [set({ id: "a1", option_indexes: [0], from: ["arrangement"], basis: "bank", confidence: "high" })] }, sent, "manvi");
    if (!c.ok) throw new Error(c.error);
    expect(c.proposals[0]).toMatchObject({ values: ["Hybrid"], copy: false });
    expect(saveAs(c.proposals[0]!)).toBe("review");
  });
});

describe("applying", () => {
  test("only into an empty field or one still holding Fill's value; never over what the person typed", () => {
    expect(canApply(info("A"), [], "none")).toEqual({ ok: true, overwrite: false });
    expect(canApply(info("A"), [""], "changed")).toEqual({ ok: true, overwrite: false });
    expect(canApply(info("A", { kind: "checkbox" }), ["no"], "none")).toEqual({ ok: true, overwrite: false });
    expect(canApply(info("A"), ["Fill's"], "held")).toEqual({ ok: true, overwrite: true });
    expect(canApply(info("A"), ["typed"], "none").ok).toBe(false);
    expect(canApply(info("A"), ["edited after fill"], "changed")).toEqual({ ok: false, why: "You changed this field since Review read it, so it was left as you have it." });
  });
  test("the save decision: only a sure copy of a saved answer is saved as an answer", () => {
    expect(saveAs({ basis: "bank", confidence: "high", copy: true })).toBe("answer");
    expect(saveAs({ basis: "bank", confidence: "low", copy: true })).toBe("review");
    expect(saveAs({ basis: "derived", confidence: "high", copy: false })).toBe("review");
    expect(saveAs({ basis: "bank", confidence: "high", copy: false })).toBe("review");
  });
  test("the match it writes is yellow, in no bank, and carries the review note", () => {
    const m = reviewMatch("Full Name", "text", ["Ada Lovelace"], "claude-code", "first and last name", new Date(NOW));
    expect(m).toMatchObject({ via: "fuzzy", score: 0, review: true, value: ["Ada Lovelace"], note: "AI review (Claude Code): first and last name" });
    expect(m.answer.key).toBe("review:full name");
  });
  test("what is saved next time: a sure copy is saved as an answer, the rest for review (bank.mergeCapture)", () => {
    const bank = bankOf([answer("first name", ["Ada"])]);
    const at = new Date("2026-12-01T00:00:00.000Z");
    // As the tracker reads it after Review applied: no fill record (forgetFill), and no draft tag.
    const asAnswer = mergeCapture(bank, [info("Given name", { value: ["Ada"] })], "example.com", at).bank.answers["given name"];
    expect(asAnswer).toMatchObject({ value: ["Ada"], review: false });
    // Tagged a draft (data-vani-draft): saved for review only.
    const asReview = mergeCapture(bank, [info("Full name", { value: ["Ada Lovelace"], drafted: true })], "example.com", at).bank.answers["full name"];
    expect(asReview).toMatchObject({ value: ["Ada Lovelace"], review: true });
    // Had the fill record been kept, the value would be Vani's own fill coming back, and nothing new would be saved.
    const kept = mergeCapture(bank, [info("Given name", { value: ["Ada"], filledBy: { key: "review:given name", review: true } })], "example.com", at);
    expect(kept.bank.answers["given name"]).toBeUndefined();
  });
});

describe("inApplyAll", () => {
  test("a choice or an exact copy of a saved answer goes in; text the provider built does not", () => {
    expect(inApplyAll({ action: "set", values: ["United States"], copy: false })).toBe(true);
    expect(inApplyAll({ action: "set", copy: true })).toBe(true);
    expect(inApplyAll({ action: "set", copy: false })).toBe(false);
    expect(inApplyAll({ action: "flag", copy: true })).toBe(false);
    expect(inApplyAll({ action: "flag", values: ["x"], copy: false })).toBe(false);
  });
});

describe("a single checkbox", () => {
  const box = info("I agree to the terms", { kind: "checkbox", value: ["no"] });
  test("is sent as yes/no, so an index maps to what Fill sets, and is not multiple", () => {
    const b = build([src(box)]);
    const f = b.request.fields[0]!;
    expect(f.options).toEqual(["yes", "no"]);
    expect(f.multi).toBeUndefined();
    expect(f.options_unknown).toBeUndefined();
    const r = parseAutofillReply({ fields: [{ id: f.id, action: "set", option_indexes: [0], from: ["terms"], basis: "derived", confidence: "low", reason: "r" }] }, { fields: b.fields, bank: new Map([["terms", { key: "terms", value: ["yes"] }]]) }, "manvi");
    if (!r.ok) throw new Error(r.error);
    expect(r.proposals.map(p => p.values)).toEqual([["yes"]]);
    expect(r.dropped).toEqual([]);
  });
  test("both answers at once is not one choice", () => {
    const b = build([src(box)]);
    const r = parseAutofillReply({ fields: [{ id: "a0", action: "set", option_indexes: [0, 1], from: ["terms"], basis: "derived", confidence: "low", reason: "r" }] }, { fields: b.fields, bank: new Map([["terms", { key: "terms", value: ["yes"] }]]) }, "manvi");
    if (!r.ok) throw new Error(r.error);
    expect(r.proposals).toEqual([]);
    expect(r.dropped).toEqual([{ id: "a0", why: "several options for a single choice" }]);
  });
  test("a checkbox group keeps its own options and stays multiple", () => {
    const f = build([src(info("Tools", { kind: "checkbox", options: ["Go", "Rust"] }))]).request.fields[0]!;
    expect(f.options).toEqual(["Go", "Rust"]);
    expect(f.multi).toBe(true);
  });
});

describe("what an applied value turned out to be (settleApply)", () => {
  const p = (over: Partial<Proposal> = {}): Proposal => ({ id: "a0", action: "set", values: ["United States"], from: ["country"], basis: "bank", confidence: "high", reason: "r", copy: true, ...over });
  test("the field shows the proposal (case and spacing aside): saved as decided", () => {
    expect(settleApply(p(), [" united states "], false)).toEqual({ save: "answer", shows: true });
    expect(settleApply(p({ values: ["Go", "Rust"] }), ["rust", "go"], false)).toEqual({ save: "answer", shows: true });
    expect(settleApply(p({ basis: "derived", confidence: "low", copy: false }), ["United States"], false)).toEqual({ save: "review", shows: true });
  });
  test("the field shows something else, or Fill itself doubted the write: saved for review only", () => {
    expect(settleApply(p(), ["United States Minor Outlying Islands"], false)).toEqual({ save: "review", shows: false });
    expect(settleApply(p(), [], false)).toEqual({ save: "review", shows: false });
    expect(settleApply(p({ values: ["Go", "Rust"] }), ["Go"], false)).toEqual({ save: "review", shows: false });
    expect(settleApply(p(), ["United States"], true)).toEqual({ save: "review", shows: false });
    expect(settleApply(p({ values: undefined, text: "Ada" }), null, false)).toEqual({ save: "review", shows: false });
  });
  test("an option worded unlike the saved text (a lazily listed choice) is left for the person to check", () => {
    expect(settleApply(p({ values: undefined, text: "United States" }), ["United States of America"], false)).toEqual({ save: "review", shows: false });
  });
  test("a lone checkbox reads yes once checked", () => {
    expect(settleApply(p({ values: ["yes"], copy: false, basis: "derived", confidence: "low" }), ["yes"], false).shows).toBe(true);
    expect(settleApply(p({ values: ["yes"] }), ["no"], false).shows).toBe(false);
  });
});

describe("the preview's header and rows", () => {
  const sentReq = build([
    src(info("Notice period", { required: true })),         // a0 required, empty, set below
    src(info("Phone", { required: true })),                 // a1 required, empty, nothing proposed
    src(info("Middle name")),                               // a2 empty, not required, nothing proposed
    src(info("City", { value: ["Paris"] })),                // a3 typed
    src(info("Cover note", { required: true })),            // a4 required, empty, flagged
    src(info("Start date", { required: true })),            // a5 required, empty, rejected by vani
  ], bankOf([answer("notice", ["Two weeks"])]));
  const reply = (kept: number) => parseAutofillReply({
    provider: "claude-code", kept, rejected: [{ id: "a5", why: "x" }, { id: "a9", why: "no such field" }],
    fields: [
      { id: "a0", action: "set", text: "Two weeks", from: ["notice"], basis: "bank", confidence: "high", reason: "r" },
      { id: "a4", action: "flag", reason: "write it" },
    ],
  }, sentReq, "claude-code");
  test("kept is told apart from not mentioned, and required fields left empty are named", () => {
    const r = reply(1);
    if (!r.ok) throw new Error(r.error);
    expect(summaryLine(r, sentReq.request.fields)).toBe(
      'Claude Code reviewed 6 fields: 1 change, 1 flagged, 1 kept, 2 not mentioned, 2 proposals not used. Required and still empty: "Phone", "Start date"');
  });
  test("a kept count larger than the fields left is clamped", () => {
    const r = reply(40);
    if (!r.ok) throw new Error(r.error);
    expect(summaryLine(r, sentReq.request.fields)).toBe(
      'Claude Code reviewed 6 fields: 1 change, 1 flagged, 3 kept, 2 proposals not used. Required and still empty: "Phone", "Start date"');
  });
  test("past three names the rest are counted", () => {
    const many = build(["A", "B", "C", "D", "E"].map(l => src(info(l, { required: true }))));
    const r = parseAutofillReply({ provider: "manvi", kept: 0, fields: [] }, many, "manvi");
    if (!r.ok) throw new Error(r.error);
    expect(summaryLine(r, many.request.fields)).toBe('Manvi reviewed 5 fields: 0 changes, 0 flagged, 0 kept, 5 not mentioned. Required and still empty: "A", "B", "C" and 2 more');
  });
  test("the row's before is the live value when it could be read, else the value sent", () => {
    const r = reply(0);
    if (!r.ok) throw new Error(r.error);
    const set = r.proposals[0]!;
    const sent = sentReq.fields.get("a0")!;
    expect(changeText(set, sent, ["Two"])).toBe("Two → Two weeks");
    expect(changeText(set, sent, [])).toBe("(empty) → Two weeks");
    expect(changeText(set, { ...sent, value: ["sent"] }, null)).toBe("sent → Two weeks");
  });
});

describe("answers bound to another posting", () => {
  // A long answer saved for review on one posting (bank.mergeCapture binds it); not an essay, which is never sent at all.
  const essay = (postingKey?: string) => answer("relocation plans", ["Happy to move to Denver for this team."], { review: true, ...(postingKey ? { postingKey } : {}) });
  const req = (bank: Bank, pageKey: string | null) => {
    const r = buildAutofillRequest([src(info("Name"))], { provider: "manvi", job: JOB, href: HREF, bank, pageKey });
    if (!r.ok) throw new Error(r.error);
    return r.built;
  };
  test("a review answer saved for another posting is not sent, as Fill withholds it there", () => {
    const b = req(bankOf([essay("https://jobs.example/1"), answer("first name", ["Ada"])]), "https://jobs.example/2");
    expect([...b.bank.keys()]).toEqual(["first name"]);
    expect(b.trimmed.excludedAnswers).toBe(1);
  });
  test("the same posting, an unbound answer, or a page with no posting key: sent", () => {
    expect([...req(bankOf([essay("https://jobs.example/1")]), "https://jobs.example/1").bank.keys()]).toEqual(["relocation plans"]);
    expect([...req(bankOf([essay()]), "https://jobs.example/2").bank.keys()]).toEqual(["relocation plans"]);
    expect([...req(bankOf([essay("https://jobs.example/1")]), null).bank.keys()]).toEqual(["relocation plans"]);
  });
});

describe("machine hints and lazily listed options", () => {
  test("autocomplete and name go when the page has them, clipped to vani's limits", () => {
    const f = build([src(info("Email", { autocomplete: "email", name: "candidate[email]" })), src(info("Preferred team", { autocomplete: "a".repeat(150), name: "n".repeat(300) })), src(info("Bare"))]).request.fields;
    expect(f[0]).toMatchObject({ autocomplete: "email", name: "candidate[email]" });
    expect(f[1]!.autocomplete!.length).toBe(100);
    expect(f[1]!.name!.length).toBe(200);
    expect("autocomplete" in f[2]!).toBe(false);
    expect("name" in f[2]!).toBe(false);
  });
  test("a choice that lists no options is marked options_unknown; a text field, a single checkbox and a listed choice are not", () => {
    const f = build([
      src(info("Country", { kind: "select" })),
      src(info("Size", { kind: "radio" })),
      src(info("Name")),
      src(info("Agree", { kind: "checkbox", value: ["no"] })),
      src(info("Pick", { kind: "select", options: ["A", "B"] })),
    ]).request.fields;
    expect(f.map(x => x.options_unknown === true)).toEqual([true, true, false, false, false]);
    expect(f[0]!.options).toBeUndefined();
  });
  const lazy = build([src(info("Work arrangement", { kind: "select" }))], bankOf([answer("arrangement", ["Fully remote"]), answer("team", ["Platform"])]));
  const ask = (p: Record<string, unknown>) => parseAutofillReply({ fields: [{ id: "a0", action: "set", from: ["arrangement"], basis: "bank", confidence: "high", reason: "saved", ...p }] }, lazy, "manvi");
  test("such a field takes a saved answer's text as it is, applied by Fill and in Apply all", () => {
    const r = ask({ text: "Fully remote" });
    if (!r.ok) throw new Error(r.error);
    expect(r.proposals).toEqual([{ id: "a0", action: "set", text: "Fully remote", from: ["arrangement"], basis: "bank", confidence: "high", reason: "saved", copy: true }]);
    expect(proposedValue(r.proposals[0]!)).toEqual(["Fully remote"]);
    expect(inApplyAll(r.proposals[0]!)).toBe(true);
    expect(saveAs(r.proposals[0]!)).toBe("answer");
  });
  test("and nothing else: built text, indexes, a value not in the named answers, or no text", () => {
    const why = (p: Record<string, unknown>) => { const r = ask(p); if (!r.ok) throw new Error(r.error); expect(r.proposals).toEqual([]); return r.dropped[0]?.why; };
    expect(why({ text: "Fully remote", basis: "derived" })).toBeString();
    expect(why({ text: "Fully remote", option_indexes: [0] })).toBeString();
    expect(why({ text: "Platform" })).toBeString();
    expect(why({ text: "  " })).toBeString();
    expect(why({})).toBeString();
  });
});

describe("reply: a choice Fill would only infer is not a copy", () => {
  const yn = build([
    src(info("Do you have a Go certification?", { kind: "select", options: ["Yes", "No", "In progress"] })), // a0
  ], bankOf([answer("certifications", ["AWS Solutions Architect"])]));
  test("the provider's No from a saved list is checked, not saved as a copy", () => {
    const r = parseAutofillReply({ fields: [{ id: "a0", action: "set", option_indexes: [1], from: ["certifications"], basis: "bank", confidence: "high", reason: "r" }] }, yn, "claude-code");
    if (!r.ok) throw new Error(r.error);
    expect(r.proposals[0]).toMatchObject({ values: ["No"], copy: false });
    expect(saveAs(r.proposals[0]!)).toBe("review");
  });
});

// PR #636 round 3: a promoted combobox carries its search input's maxlength as max_chars. That bounds what is typed to
// search, not the option a withheld saved answer selects, so it does not drop the pick; a text field keeps its limit.
describe("reply: a withheld pick for a combobox whose options were not read ignores the search box's limit", () => {
  const sent = build([
    src(info("Which office region do you prefer?", { kind: "select", options: [], maxChars: 2 })), // a0
    src(info("Region code", { kind: "text", maxChars: 2 })), // a1
  ], bankOf([answer("office region", ["Canada"], { sensitivity: "self_id" })], true));
  const ask = (id: string) => parseAutofillReply({ fields: [{ id, action: "set", value_withheld: true, from: ["office region"], basis: "bank", confidence: "high", reason: "r" }] }, sent, "claude-code");
  test("the combobox takes the saved option; the text field still refuses a value over its limit", () => {
    const f = sent.fields.get("a0")!;
    expect(f.options_unknown).toBe(true);
    expect(f.max_chars).toBe(2);
    const combo = ask("a0");
    if (!combo.ok) throw new Error(combo.error);
    expect(combo.dropped).toEqual([]);
    expect(combo.proposals).toEqual([{ id: "a0", action: "set", text: "Canada", from: ["office region"], basis: "bank", confidence: "high", reason: "r", copy: true }]);
    const text = ask("a1");
    if (!text.ok) throw new Error(text.error);
    expect(text.proposals).toEqual([]);
    expect(text.dropped).toEqual([{ id: "a1", why: "the saved answer is 6 characters and the field takes 2" }]);
  });
});

describe("reply: self-identification (setting on) is never shown to the provider", () => {
  const yn = build([
    src(info("Are you Hispanic/Latino?", { kind: "select", options: ["Yes", "No", "Decline To Self Identify"] })), // a0
  ], bankOf([answer("ethnicity", ["Asian (Not Hispanic or Latino)"], { sensitivity: "self_id" })], true));
  test("the answer goes without its value; a pick by index is dropped, and so is a pick by key Fill would only infer", () => {
    expect(yn.request.bank).toEqual([{ key: "ethnicity", labels: ["ethnicity"], value_withheld: true, kind: "text", updated_at: NOW }]);
    const byIndex = parseAutofillReply({ fields: [{ id: "a0", action: "set", option_indexes: [1], from: ["ethnicity"], basis: "bank", confidence: "high", reason: "r" }] }, yn, "claude-code");
    if (!byIndex.ok) throw new Error(byIndex.error);
    expect(byIndex.proposals).toEqual([]);
    expect(byIndex.dropped).toEqual([{ id: "a0", why: "a value for a saved answer the provider was not shown" }]);
    const byKey = parseAutofillReply({ fields: [{ id: "a0", action: "set", value_withheld: true, from: ["ethnicity"], basis: "bank", confidence: "high", reason: "r" }] }, yn, "claude-code");
    if (!byKey.ok) throw new Error(byKey.error);
    expect(byKey.proposals).toEqual([]);
    expect(byKey.dropped).toEqual([{ id: "a0", why: "the saved answer is none of the field's options" }]);
  });
});
