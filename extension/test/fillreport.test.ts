import { describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import { KEPT_NOT, PAGE_REFUSED_FILE, TYPE_TO_SEARCH, type FillOutcome } from "../src/fill";
import { NOT_RUN_NOTE } from "../src/contacts";
import type { FormAuditReport } from "../src/formaudit";
import { BASICS_HOST, basicsFields } from "../src/basics";
import { mergeCapture } from "../src/bank";
import { type FieldInfo, emptyBank } from "../src/types";
import { MAX_LABEL, MAX_ROWS, MAX_SLOW, MAX_REPORT_BYTES, validateFillReport, type FillReportRow } from "../src/fillreportwire";
import {
  bankAnswerValues, buildFillReport, detailOf, errorOf, initialIfFresh, learnableSubmit, mergeContactTexts, personalValues, rowOf, rowsFromAudit, rowsFromFill, scrubPersonal, scrubReport, slowest, type BuildInput, type FillPair,
} from "../src/fillreport";

// Synthetic owner values only.
const PERSONAL = ["Ada Lovelace", "ada@example.com", "Ada", "Lovelace"];

function info(p: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label: "Question", name: "q", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p };
}
function ref(p: Partial<FieldInfo> = {}, widget: FieldRef["widget"] = "native"): FieldRef {
  return { info: info(p), els: [], widget, manual: "" };
}
const outcome = (o: Partial<FillOutcome>): FillOutcome => ({ label: "x", filled: false, ...o });
const pair = (r: FieldRef, o: Partial<FillOutcome>, ms = 10, round = 1): FillPair => ({ ref: r, outcome: outcome(o), round, ms });

const scan = { fields: 5, capped: false, nodesCapped: false, unread: 0 };
const input = (rows: FillReportRow[], p: Partial<BuildInput> = {}): BuildInput => ({ trigger: "fill", exit: "done", portal: "workday", scan, filled: 3, rows, ...p });
const distinct = (n: number): FillReportRow[] => Array.from({ length: n }, (_, i) => rowOf(ref({ label: `Question ${i}`, name: `q${i}` }), "no_match", {}, []));

describe("learned rows", () => {
  test("a learned row is a row of its own reason, with labels and ids and never a value", () => {
    const f = info({ label: "Favourite colour", name: "colour", value: ["teal-green"] });
    const row = rowOf({ info: f }, "learned", {}, []);
    expect(row).toMatchObject({ reason: "learned", label: "Favourite colour", name: "colour", cls: "standard", widget: "" });
    expect(JSON.stringify(row)).not.toContain("teal-green");
    const report = buildFillReport({ trigger: "capture", exit: "done", portal: "other", scan, filled: 0, rows: [row] });
    expect(report?.trigger).toBe("capture");
    expect(report?.rows).toEqual([row]);
  });
  test("a label that carries the owner's own value is scrubbed like any other row's", () => {
    const row = rowOf({ info: info({ label: "Is your name Ada Lovelace? ada@example.com" }) }, "learned", {}, PERSONAL);
    expect(row.label).not.toMatch(/Ada|Lovelace|ada@/);
    expect(row.label).toContain("[you]");
    expect(rowOf({ info: info({ label: "Call 555 123 4567 back" }) }, "learned", {}, []).label).toBe("Call [number] back");
  });
  test("a self-ID or secret field's label is withheld, its class says what it was", () => {
    expect(rowOf({ info: info({ label: "Gender", name: "gender", kind: "select" }) }, "learned", {}, [])).toMatchObject({ cls: "self_id", label: "" });
    expect(rowOf({ info: info({ label: "Password", name: "pw", kind: "password" }) }, "learned", {}, [])).toMatchObject({ cls: "secret", label: "" });
  });
  test("more learned rows than MAX_ROWS are counted, not sent", () => {
    const rows = Array.from({ length: MAX_ROWS + 20 }, (_, i) => rowOf({ info: info({ label: `Question ${i}`, name: `q${i}` }) }, "learned", {}, []));
    const report = buildFillReport({ trigger: "capture", exit: "done", portal: "other", scan, filled: 0, rows })!;
    expect(report.rows.length).toBe(MAX_ROWS);
    expect(report.rowsDropped).toBe(20);
  });
});

describe("scrubPersonal", () => {
  test("replaces whole words in any case, longest value first", () => {
    expect(scrubPersonal("Is ADA LOVELACE your name?", PERSONAL)).toBe("Is [you] your name?");
    expect(scrubPersonal("Mail ada@example.com now", PERSONAL)).toBe("Mail [you] now");
  });
  test("a value inside a longer word is left alone", () => {
    expect(scrubPersonal("Adapt to Adaptive", ["Ada"])).toBe("Adapt to Adaptive");
    expect(scrubPersonal("x1Adax", ["Ada"])).toBe("x1Adax");
    expect(scrubPersonal("(Ada), Ada.", ["Ada"])).toBe("([you]), [you].");
  });
  test("short, over-long, blank and non-string values are ignored", () => {
    expect(scrubPersonal("Al is ok", ["Al", "  ", "", "Al "])).toBe("Al is ok");
    const long = "a".repeat(201);
    expect(scrubPersonal(long, [long])).toBe(long);
    expect(scrubPersonal("Ada", [undefined as unknown as string, 7 as unknown as string])).toBe("Ada");
  });
  test("regex metacharacters in a value are literal", () => {
    expect(scrubPersonal("call (555) 0100 now", ["(555) 0100"])).toBe("call [you] now");
    expect(scrubPersonal("anything", [".*+?^${}()|[]\\"])).toBe("anything");
  });
  test("at most 200 values are used", () => {
    const values = Array.from({ length: 300 }, (_, i) => `value${String(i).padStart(3, "0")}`);
    expect(scrubPersonal("value000 value250", values)).toBe("[you] value250");
  });
  test("empty inputs", () => {
    expect(scrubPersonal("", PERSONAL)).toBe("");
    expect(scrubPersonal("Ada", [])).toBe("Ada");
  });
});

describe("detailOf", () => {
  test("maps each constant fill.ts uses", () => {
    expect(detailOf(KEPT_NOT)).toBe("kept_not");
    expect(detailOf(TYPE_TO_SEARCH)).toBe("type_to_search");
    expect(detailOf(NOT_RUN_NOTE)).toBe("not_run");
    expect(detailOf(`Jarvis: ${NOT_RUN_NOTE} (timeout)`)).toBe("not_run");
    expect(detailOf("no cover letter chosen for this job")).toBe("none_chosen");
    expect(detailOf("the used letter has no PDF")).toBe("no_pdf");
    expect(detailOf("the used letter has no text")).toBe("no_text");
    expect(detailOf("this page did not take the file; attach it by hand")).toBe("page_refused");
    expect(detailOf("this page did not take the cover letter; attach it by hand")).toBe("page_refused");
  });
  test("unknown or empty text is dropped, never passed on", () => {
    expect(detailOf("resume Ada_Lovelace_CV.pdf is missing")).toBeUndefined();
    expect(detailOf("")).toBeUndefined();
    expect(detailOf(undefined)).toBeUndefined();
    expect(detailOf(`${KEPT_NOT} extra`)).toBeUndefined();
  });
});

describe("rowOf", () => {
  test("no ref: empty kind and widget, label from extra", () => {
    const r = rowOf(undefined, "empty_required", { label: "Why us?" }, []);
    expect(r).toEqual({ reason: "empty_required", kind: "", widget: "", cls: "standard", label: "Why us?", name: "", automationId: "", autocomplete: "", required: false, options: 0 });
    expect(validateFillReport({ v: 1, trigger: "fill", exit: "done", portal: "other", scan, filled: 0, rowsDropped: 0, rows: [r] })).not.toBeNull();
  });
  test("no ref and no label", () => {
    expect(rowOf(undefined, "no_match", {}, []).label).toBe("");
  });
  test("takes kind, widget, options, required and ids from the ref", () => {
    const r = rowOf(ref({ kind: "select", label: "Source", name: "src", automationId: "srcDD", autocomplete: "off", options: ["a", "b", "c"], required: true }, "combobox"), "no_option", {}, []);
    expect(r).toMatchObject({ kind: "select", widget: "combobox", name: "src", automationId: "srcDD", autocomplete: "off", options: 3, required: true, label: "Source", cls: "standard" });
  });
  test("scrubs the owner's name and email out of a label", () => {
    const r = rowOf(ref({ label: "Hi Ada Lovelace, confirm ada@example.com" }), "manual", {}, PERSONAL);
    expect(r.label).not.toMatch(/ada|lovelace|example\.com/i);
    expect(r.label).toContain("[you]");
  });
  test("a word that merely contains a name stays", () => {
    expect(rowOf(ref({ label: "Adapt to change" }), "manual", {}, PERSONAL).label).toBe("Adapt to change");
  });
  test("a 10 000-character label is clipped to MAX_LABEL", () => {
    const r = rowOf(ref({ label: "x".repeat(10_000) }), "manual", {}, PERSONAL);
    expect(Array.from(r.label).length).toBeLessThanOrEqual(MAX_LABEL);
    expect(r.label.length).toBeGreaterThan(0);
  });
  test("a self-ID field's label is withheld", () => {
    const r = rowOf(ref({ label: "Gender", kind: "select", options: ["F", "M"] }), "no_option", {}, []);
    expect(r).toMatchObject({ cls: "self_id", label: "" });
  });
  test("an iCIMS veteran checkbox's label is withheld: it says Vet, not veteran", () => {
    for (const [label, name] of [["Active Vet", "icims_f_Active_Vet"], ["Not A Vet", "icims_f_Not_a_Vet"], ["Separated Vet", "icims_f_Separated_Vet"]] as const) {
      expect(rowOf(ref({ label, name, kind: "checkbox" }), "manual", {}, [])).toMatchObject({ cls: "self_id", label: "" });
    }
    expect(rowOf(ref({ label: "Vetting process", name: "vetting" }), "manual", {}, [])).toMatchObject({ cls: "standard", label: "Vetting process" });
  });
  test("a secret field's label is withheld", () => {
    expect(rowOf(ref({ label: "Pick one", kind: "password" }), "untouchable", {}, [])).toMatchObject({ cls: "secret", label: "" });
    expect(rowOf(ref({ label: "Social security number" }), "manual", {}, [])).toMatchObject({ cls: "secret", label: "" });
    expect(rowOf(ref({ label: "Birthday" }), "manual", {}, [])).toMatchObject({ cls: "secret", label: "" });
    expect(rowOf(ref({ label: "Your birthday" }), "manual", {}, [])).toMatchObject({ cls: "secret", label: "" });
    expect(rowOf(ref({ label: "Birth day" }), "manual", {}, [])).toMatchObject({ cls: "secret", label: "" });
  });
  test("a withheld label with no ref is withheld too", () => {
    expect(rowOf(undefined, "invalid", { label: "Veteran status" }, [])).toMatchObject({ cls: "self_id", label: "" });
  });
  test("band comes from the score and is omitted without one", () => {
    const f = ref();
    expect(rowOf(f, "check", { score: 0.9 }, []).band).toBe("high");
    expect(rowOf(f, "check", { score: 0.89 }, []).band).toBe("mid");
    expect(rowOf(f, "check", { score: 0.7 }, []).band).toBe("mid");
    expect(rowOf(f, "check", { score: 0.69 }, []).band).toBe("low");
    expect(rowOf(f, "check", { score: 0 }, []).band).toBe("low");
    expect("band" in rowOf(f, "check", {}, [])).toBe(false);
    expect("band" in rowOf(f, "check", { score: Number.NaN }, [])).toBe(false);
  });
  test("via, round and ms pass through, clamped", () => {
    expect(rowOf(ref(), "check", { via: "fuzzy", round: 2, ms: 12.6 }, [])).toMatchObject({ via: "fuzzy", round: 2, ms: 13 });
    expect(rowOf(ref(), "check", { round: 99, ms: 9e9 }, [])).toMatchObject({ round: 8, ms: 600_000 });
    expect(rowOf(ref(), "check", { round: 0, ms: -5 }, [])).toMatchObject({ round: 1, ms: 0 });
  });
  test("detail is the enum, never the free text", () => {
    expect(rowOf(ref(), "manual", { detail: KEPT_NOT }, []).detail).toBe("kept_not");
    expect("detail" in rowOf(ref(), "manual", { detail: "Ada_Lovelace_CV.pdf" }, [])).toBe(false);
  });
  test("hostile ids are emptied", () => {
    const r = rowOf(ref({ name: "a b<script>", automationId: "ok_id" }), "manual", {}, []);
    expect(r.name).toBe("");
    expect(r.automationId).toBe("ok_id");
  });
  test("name and automationId scrub personal values and clear remaining identifying values or contact shapes", () => {
    const personal = ["Ada Lovelace", "Ada", "Lovelace", "742 Evergreen Terrace", "94107"];
    // Word-bounded personal values in snake_case / hyphenated ids are scrubbed to [you]
    const scrubbed = rowOf(ref({ label: "Notes", name: "candidate_Ada_notes", automationId: "zip-94107-input" }), "no_match", {}, personal);
    expect(scrubbed.name).toBe("candidate_[you]_notes");
    expect(scrubbed.automationId).toBe("zip-[you]-input");
    // CamelCase identifying values that scrubPersonal cannot word-split are cleared via holdsIdentifying
    const camel = rowOf(ref({ label: "Notes", name: "candidateAdaLovelace", automationId: "adaLovelaceField" }), "no_match", {}, personal);
    expect(camel.name).toBe("");
    expect(camel.automationId).toBe("");
    // Contact shapes (email, URL, phone) in name or automationId are cleared even without personal list
    const shaped = rowOf(ref({ label: "Notes", name: "user_ada@example.com", automationId: "www.example.com" }), "no_match", {}, []);
    expect(shaped.name).toBe("");
    expect(shaped.automationId).toBe("");
    const phone = rowOf(ref({ label: "Notes", name: "cb_555-1234", automationId: "ok_id" }), "no_match", {}, []);
    expect(phone.name).toBe("");
    expect(phone.automationId).toBe("ok_id");
  });
});

describe("rowsFromFill", () => {
  test("skips filled and has_value, keeps every other reason, adds check rows", () => {
    const f = ref({ label: "A" });
    const rows = rowsFromFill([
      pair(f, { filled: true }),
      pair(f, { reason: "has_value" }),
      pair(f, { reason: "no_option" }, 40, 2),
      pair(f, { reason: "manual", detail: KEPT_NOT, via: "label", score: 0.95 }),
      pair(f, { filled: true, check: true, via: "intent", score: 0.75 }),
      pair(f, {}),
    ], []);
    expect(rows.map(r => r.reason)).toEqual(["no_option", "manual", "check", "no_match"]);
    expect(rows[0]).toMatchObject({ round: 2, ms: 40 });
    expect(rows[1]).toMatchObject({ detail: "kept_not", via: "label", band: "high" });
    expect(rows[2]).toMatchObject({ via: "intent", band: "mid" });
  });
  test("empty", () => expect(rowsFromFill([], [])).toEqual([]));
  test("a resume box left empty is a row for its reason, with the page-refused detail by code and never the file's name", () => {
    const f = ref({ kind: "file", label: "Resume/CV", name: "", automationId: "file-upload-input-ref" });
    const rows = rowsFromFill([
      pair(f, { reason: "no_resume", detail: "no resume chosen for this job (choose one in the Vani Apply popup)" }),
      pair(f, { reason: "resume_unavailable", detail: "the Vani Apply Mac app isn't reachable" }),
      pair(f, { reason: "refused", detail: PAGE_REFUSED_FILE }),
      pair(f, { reason: "refused", detail: "the page did not take Resume_Test.pdf" }),
      pair(f, { reason: "has_value" }),
    ], []);
    expect(rows.map(r => r.reason)).toEqual(["no_resume", "resume_unavailable", "refused", "refused"]);
    expect(rows[3]!.detail).toBeUndefined(); // free text with a file name is not one of the report's codes, so it is dropped
    expect(rows.every(r => r.kind === "file" && r.label === "Resume/CV" && r.automationId === "file-upload-input-ref")).toBe(true);
    expect(rows[2]).toMatchObject({ detail: "page_refused" });
    expect(JSON.stringify(rows)).not.toContain(".pdf");
  });
  test("a prompt's code is the row's detail; its joined free text, which detailOf cannot match, is never passed on", () => {
    const f = ref({ label: "Field of Study", kind: "select" }, "combobox");
    const rows = rowsFromFill([
      pair(f, { reason: "manual", code: "no_option_matched", detail: "none of the choices read like the saved answer; the choices stayed open after the pick" }),
      pair(f, { reason: "manual", code: "only_categories" }),
      pair(f, { reason: "manual", code: "prompt_slow" }),
      pair(f, { reason: "manual", code: "prompt_stuck" }),
      pair(f, { reason: "manual", code: "prompt_gone" }),
      pair(f, { reason: "manual", detail: TYPE_TO_SEARCH }),
      pair(f, { reason: "manual" }),
    ], []);
    expect(rows.map(r => r.detail)).toEqual(["no_option_matched", "only_categories", "prompt_slow", "prompt_stuck", "prompt_gone", "type_to_search", undefined]);
    expect(JSON.stringify(rows)).not.toContain("stayed open");
    expect(rows.every(r => validateFillReport(buildFillReport(input([r]))) !== null)).toBe(true);
  });
  test("scrubs labels with the personal list", () => {
    const [r] = rowsFromFill([pair(ref({ label: "Ada Lovelace's CV" }), { reason: "refused" })], PERSONAL);
    expect(r!.label).not.toMatch(/ada|lovelace/i);
  });
});

describe("rowsFromAudit", () => {
  const refs = [ref({ label: "One" }), ref({ label: "Two" })];
  const missed = (reason: FormAuditReport["missed"][number]["reason"], refIndex: number) => ({ id: "i", label: "audit label", kind: "text", reason, description: "d", refIndex });
  const audit = (m: FormAuditReport["missed"]): FormAuditReport => ({ totalFields: 2, missedCount: m.length, missed: m, fileMissing: false, isReadyToSubmit: false });
  test("one row per missed entry, using the audit reason", () => {
    const rows = rowsFromAudit(refs, audit([missed("empty_required", 0), missed("too_long", 1), missed("unattached_file", 0), missed("manual_action", 1)]), []);
    expect(rows.map(r => [r.reason, r.label])).toEqual([["empty_required", "One"], ["too_long", "Two"], ["unattached_file", "One"], ["manual_action", "Two"]]);
  });
  test("invalid on a field Fill wrote is rejected_value; others stay invalid", () => {
    const rows = rowsFromAudit(refs, audit([missed("invalid", 0), missed("invalid", 1), missed("empty_required", 0)]), [], { held: r => r === refs[0] });
    expect(rows.map(r => r.reason)).toEqual(["rejected_value", "invalid", "empty_required"]);
  });
  test("a stale refIndex falls back to the audit's own label and never throws", () => {
    const rows = rowsFromAudit(refs, audit([missed("empty_required", 9), missed("invalid", -1)]), [], { held: () => true });
    expect(rows.map(r => [r.reason, r.label, r.kind])).toEqual([["empty_required", "audit label", ""], ["invalid", "audit label", ""]]);
  });
  test("empty audit", () => expect(rowsFromAudit([], audit([]), [])).toEqual([]));
});

describe("errorOf", () => {
  test("a TypeError keeps its name, a clean message and only the extension's own frames, as file:line:col", () => {
    const e = new TypeError("x is undefined for ada@example.com");
    e.stack = [
      "TypeError: x is undefined",
      "    at fillOne (chrome-extension://abcdefghijklmnop/content.js:10:20)",
      "    at https://jobs.example.com/static/app.js:1:2",
      "    at async run (safari-web-extension://UUID-1234/assets/content.js:300:4)",
      "    at weird (chrome-extension://abc/dir/sub/other.js:7:8)",
      "    at bare chrome-extension://abc/last.js:1:1",
    ].join("\n");
    const out = errorOf(e);
    expect(out.name).toBe("TypeError");
    expect(out.message).toBe("x is undefined for [email]");
    expect(out.at).toEqual(["content.js:10:20", "content.js:300:4", "other.js:7:8", "last.js:1:1"]);
  });
  test("at most 5 frames", () => {
    const e = new Error("boom");
    e.stack = Array.from({ length: 30 }, (_, i) => `    at f${i} (chrome-extension://id/a.js:${i + 1}:1)`).join("\n");
    expect(errorOf(e).at).toHaveLength(5);
  });
  test("non-errors, odd names and a hostile object never throw", () => {
    expect(errorOf("just a string")).toEqual({ name: "Error", message: "just a string", at: [] });
    expect(errorOf(undefined)).toEqual({ name: "Error", message: "", at: [] });
    expect(errorOf(null).name).toBe("Error");
    expect(errorOf({ name: "Bad Name 1", message: 5 }).name).toBe("Error");
    const hostile = { get message(): string { throw new Error("no"); } };
    expect(errorOf(hostile).name).toBe("Error");
    class SyncError extends Error {}
    expect(errorOf(new SyncError("m")).name).toBe("SyncError");
  });
  test("a huge message is bounded", () => {
    expect(Array.from(errorOf(new Error("m".repeat(100_000))).message).length).toBeLessThanOrEqual(200);
  });
  test("the result validates inside a report", () => {
    const e = new RangeError("r");
    e.stack = "RangeError: r\n    at f (chrome-extension://id/c.js:3:4)";
    const rep = buildFillReport(input([], { exit: "threw", error: errorOf(e) }));
    expect(rep?.error).toEqual({ name: "RangeError", message: "r", at: ["c.js:3:4"] });
  });
});

describe("slowest", () => {
  test("top n by ms with filled or the row reason, has_value left out", () => {
    const f = ref({ kind: "select" }, "combobox");
    const pairs = [pair(f, { filled: true }, 5), pair(f, { reason: "no_option" }, 90), pair(f, { reason: "has_value" }, 999), pair(f, { filled: true }, 50), pair(f, {}, 1)];
    expect(slowest(pairs, 2)).toEqual([
      { widget: "combobox", kind: "select", ms: 90, reason: "no_option" },
      { widget: "combobox", kind: "select", ms: 50, reason: "filled" },
    ]);
  });
  test("default n is MAX_SLOW; n is never above it or below 0; empty is empty", () => {
    const pairs = Array.from({ length: 12 }, (_, i) => pair(ref(), { filled: true }, i));
    expect(slowest(pairs)).toHaveLength(MAX_SLOW);
    expect(slowest(pairs, 50)).toHaveLength(MAX_SLOW);
    expect(slowest(pairs, -1)).toEqual([]);
    expect(slowest([])).toEqual([]);
  });
});

describe("personalValues", () => {
  const bank = mergeCapture(emptyBank(), basicsFields({
    first: "Ada", last: "Byron Lovelace", email: "ada@example.com", phone: "+1 555 555 0100", city: "Testville", country: "United States",
  }), BASICS_HOST, new Date("2026-10-19T12:00:00Z")).bank;
  test("the bank's contact answers, name parts, and fetched contact texts", () => {
    const v = personalValues({ bank, contacts: ["Grace Hopper", "grace@example.com"] });
    for (const want of ["Ada", "Byron Lovelace", "Byron", "Lovelace", "ada@example.com", "Testville", "Grace Hopper", "Grace", "Hopper", "grace@example.com"]) expect(v).toContain(want);
    expect(v).not.toContain("Yes");
  });
  test("a label holding any of them is scrubbed end to end", () => {
    const v = personalValues({ bank, contacts: [] });
    expect(rowOf(ref({ label: "Hello Byron, is ada@example.com right?" }), "manual", {}, v).label).toBe("Hello [you], is [email] right?");
  });
  test("null bank and no contacts is empty", () => {
    expect(personalValues({ bank: null, contacts: [] })).toEqual([]);
  });
  test("bounded: at most 200 values, over-long and blank contacts dropped, no duplicates", () => {
    const many = Array.from({ length: 500 }, (_, i) => `person-${i}`);
    expect(personalValues({ bank: null, contacts: many }).length).toBeLessThanOrEqual(200);
    const v = personalValues({ bank: null, contacts: ["x".repeat(201), "  ", "ab", "Ada", "ada"] });
    expect(v).toEqual(["Ada"]);
  });
  test("collects full name, street address, address line 2, state, postal code, and identifying answers without generic words", () => {
    const b = emptyBank();
    const put = (key: string, value: string[], kind: FieldInfo["kind"] = "text", labels = [key]) => {
      b.answers[key] = { key, labels, kind, value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-19T12:00:00Z", review: false };
    };
    put("full name", ["Ada Lovelace"]);
    put("street address", ["742 Evergreen Terrace"]);
    put("address line 2", ["Apt 4B"]);
    put("state", ["California"]);
    put("postal code", ["94107"]);
    put("preferred name", ["Addie"]);
    put("current company", ["Acme Corp"]);
    put("authorized to work", ["Yes"]);
    put("phone device type", ["Mobile"]);
    const v = personalValues({ bank: b, contacts: ["Grace Hopper"] });
    for (const want of ["Ada Lovelace", "Ada", "Lovelace", "742 Evergreen Terrace", "Apt 4B", "California", "94107", "Addie", "Grace Hopper", "Grace", "Hopper"]) {
      expect(v).toContain(want);
    }
    for (const generic of ["Yes", "No", "Mobile", "Acme Corp"]) {
      expect(v).not.toContain(generic);
    }
  });
  test("mergeContactTexts accumulates across pages without duplicates, and scrubReport scrubs earlier-page contacts", () => {
    const merged = mergeContactTexts(["Ada Lovelace", "ada@example.com"], ["ada@example.com", "742 Evergreen Terrace", "  ", "ab"]);
    expect(merged).toEqual(["Ada Lovelace", "ada@example.com", "742 Evergreen Terrace"]);
    const raw = buildFillReport(input([
      rowOf(ref({ label: "Welcome back Ada Lovelace at 742 Evergreen Terrace", name: "candidateAdaLovelace", automationId: "addr_Ada" }), "no_match", {}, []),
    ]))!;
    const scrubbed = scrubReport(raw, personalValues({ bank: null, contacts: merged }));
    expect(scrubbed.rows[0]!.label).toBe("Welcome back [you] at [you]");
    expect(scrubbed.rows[0]!.name).toBe("");
    expect(scrubbed.rows[0]!.automationId).toBe("addr_[you]");
  });
});

describe("buildFillReport", () => {
  test("a plain report validates and keeps its fields", () => {
    const rows = distinct(2);
    const rep = buildFillReport(input(rows, { meaning: { state: "ran", omitted: 1 }, calls: { contacts: 1, choose: 0, similar: 2 } }));
    expect(rep).not.toBeNull();
    expect(rep).toMatchObject({ v: 1, trigger: "fill", exit: "done", portal: "workday", filled: 3, rowsDropped: 0, meaning: { state: "ran", omitted: 1 } });
    expect(rep!.rows).toHaveLength(2);
    expect(validateFillReport(JSON.parse(JSON.stringify(rep)))).toEqual(rep);
  });
  test("200 distinct rows: 80 kept and rowsDropped 120", () => {
    const rep = buildFillReport(input(distinct(200)))!;
    expect(rep.rows).toHaveLength(MAX_ROWS);
    expect(rep.rowsDropped).toBe(120);
  });
  test("exactly MAX_ROWS drops none; empty rows is a valid report", () => {
    expect(buildFillReport(input(distinct(MAX_ROWS)))!.rowsDropped).toBe(0);
    expect(buildFillReport(input([]))!.rows).toEqual([]);
  });
  test("duplicate rows keep the first and are not counted as dropped", () => {
    const a = rowOf(ref({ label: "Same", name: "n" }), "no_match", { ms: 1 }, []);
    const b = rowOf(ref({ label: "Same", name: "n" }), "no_match", { ms: 2 }, []);
    const c = rowOf(ref({ label: "Same", name: "n" }), "manual", {}, []);
    const rep = buildFillReport(input([a, b, c]))!;
    expect(rep.rows).toEqual([a, c]);
    expect(rep.rowsDropped).toBe(0);
  });
  test("portal is normalised", () => {
    expect(buildFillReport(input([], { portal: "Work Day!" }))!.portal).toBe("other");
    expect(buildFillReport(input([], { portal: "" }))!.portal).toBe("other");
    expect(buildFillReport(input([], { portal: "x".repeat(33) }))!.portal).toBe("other");
    expect(buildFillReport(input([], { portal: "smart-recruiters_1" }))!.portal).toBe("smart-recruiters_1");
  });
  test("counts and times are rounded and clamped into bounds", () => {
    const rep = buildFillReport(input([], {
      filled: 1e9, scan: { fields: -4, capped: true, nodesCapped: false, unread: 2.6 },
      meaning: { state: "down", omitted: Number.NaN },
      calls: { contacts: 1.4, choose: 1e12, similar: -1 },
      ms: { total: 1e9, firstWrite: -1, bank: 3.5, scan: 0, meaning: 0, contacts: 0, choose: 0, rounds: Array.from({ length: 20 }, () => ({ fill: 1.6, settle: 1e9 })) },
    }))!;
    expect(rep.filled).toBe(100_000);
    expect(rep.scan).toEqual({ fields: 0, capped: true, nodesCapped: false, unread: 3 });
    expect(rep.meaning).toEqual({ state: "down", omitted: 0 });
    expect(rep.calls).toEqual({ contacts: 1, choose: 100_000, similar: 0 });
    expect(rep.ms!.total).toBe(600_000);
    expect(rep.ms!.firstWrite).toBe(0);
    expect(rep.ms!.bank).toBe(4);
    expect(rep.ms!.rounds).toHaveLength(8);
    expect(rep.ms!.rounds[0]).toEqual({ fill: 2, settle: 600_000 });
  });
  test("slow is capped at MAX_SLOW", () => {
    const slow = Array.from({ length: 9 }, (_, i) => ({ widget: "native" as const, kind: "text", ms: i, reason: "filled" as const }));
    expect(buildFillReport(input([], { slow }))!.slow).toHaveLength(MAX_SLOW);
  });
  test("a report too big for the wire sheds rows into rowsDropped and still validates", () => {
    const fat = Array.from({ length: 80 }, (_, i) => rowOf(ref({ label: `L${i} ` + "word ".repeat(40), name: `n${i}_` + "a".repeat(70), automationId: "b".repeat(80), autocomplete: "c".repeat(70) }), "manual", { ms: 5, round: 1 }, []));
    const rep = buildFillReport(input(fat))!;
    expect(rep).not.toBeNull();
    expect(new TextEncoder().encode(JSON.stringify(rep)).length).toBeLessThanOrEqual(MAX_REPORT_BYTES);
    expect(rep.rows.length + rep.rowsDropped).toBe(80);
    expect(rep.rowsDropped).toBeGreaterThan(0);
  });
  test("a self-ID row's withheld label survives the build", () => {
    const rep = buildFillReport(input([rowOf(ref({ label: "Gender" }), "no_option", {}, [])]))!;
    expect(rep.rows[0]).toMatchObject({ cls: "self_id", label: "" });
  });
  test("never throws on malformed input; returns null when it cannot validate", () => {
    expect(() => buildFillReport(undefined as unknown as BuildInput)).not.toThrow();
    expect(buildFillReport(undefined as unknown as BuildInput)).toBeNull();
    expect(buildFillReport(input([], { trigger: "bogus" as never }))).toBeNull();
    expect(buildFillReport(input([{ reason: "bogus" } as unknown as FillReportRow]))).toBeNull();
  });
  test("a whole fill end to end validates", () => {
    const personal = personalValues({ bank: null, contacts: ["Ada Lovelace"] });
    const pairs = [
      pair(ref({ label: "Ada Lovelace signature", kind: "text" }), { reason: "manual", detail: TYPE_TO_SEARCH }, 30),
      pair(ref({ label: "Race", kind: "select", options: ["a"] }, "combobox"), { reason: "no_option" }, 80),
      pair(ref({ label: "Country" }), { filled: true, check: true, via: "label", score: 0.8 }, 12),
    ];
    const rep = buildFillReport(input(rowsFromFill(pairs, personal), { slow: slowest(pairs, 3) }))!;
    expect(rep).not.toBeNull();
    expect(JSON.stringify(rep)).not.toMatch(/ada|lovelace/i);
    expect(rep.rows.map(r => r.reason)).toEqual(["manual", "no_option", "check"]);
    expect(rep.slow![0]).toEqual({ widget: "combobox", kind: "select", ms: 80, reason: "no_option" });
  });
});

describe("learnableSubmit", () => {
  const missedRow = (reason: FormAuditReport["missed"][number]["reason"]) => ({ id: "i", label: "L", kind: "text", reason, description: "d", refIndex: 0 });
  const auditOf = (...reasons: FormAuditReport["missed"][number]["reason"][]): FormAuditReport =>
    ({ totalFields: 3, missedCount: reasons.length, missed: reasons.map(missedRow), fileMissing: false, isReadyToSubmit: reasons.length === 0 });

  test("a clean form is learnable", () => {
    expect(learnableSubmit(auditOf())).toBe(true);
  });
  test("an invalid field or an empty required one is not", () => {
    expect(learnableSubmit(auditOf("invalid"))).toBe(false);
    expect(learnableSubmit(auditOf("empty_required"))).toBe(false);
    expect(learnableSubmit(auditOf("manual_action", "invalid"))).toBe(false);
  });
  test("what the page does not refuse a submit for does not block learning", () => {
    expect(learnableSubmit(auditOf("manual_action", "unattached_file", "too_long"))).toBe(true);
  });
  test("a malformed audit is not learnable", () => {
    expect(learnableSubmit(undefined as unknown as FormAuditReport)).toBe(false);
    expect(learnableSubmit({} as FormAuditReport)).toBe(false);
    expect(learnableSubmit({ missed: "x" } as unknown as FormAuditReport)).toBe(false);
  });
});

describe("initialIfFresh", () => {
  const refOf = (...connected: boolean[]) => ({ els: connected.map(isConnected => ({ isConnected })) });
  test("every element still attached keeps the first scan", () => {
    const refs = [refOf(true), refOf(true, true)];
    const out = initialIfFresh(refs);
    expect(out).toEqual(refs);
    expect(out![0]).toBe(refs[0]!);
  });
  test("one detached element anywhere sends the caller back to scan again", () => {
    expect(initialIfFresh([refOf(true), refOf(true, false)])).toBeUndefined();
    expect(initialIfFresh([refOf(false)])).toBeUndefined();
  });
  test("an empty scan, and a field with no elements, are fresh", () => {
    expect(initialIfFresh([])).toEqual([]);
    expect(initialIfFresh([refOf()])).toHaveLength(1);
  });
});

describe("an error never carries a saved value", () => {
  const bank = () => {
    const b = emptyBank();
    b.answers.salary = { key: "salary", labels: ["Salary"], kind: "text", value: ["184000 USD", "ab"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", review: false };
    b.answers.pitch = { key: "pitch", labels: ["Pitch"], kind: "textarea", value: ["Rust and Go systems"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", review: true };
    return b;
  };
  test("bankAnswerValues lists every answer's values, and nothing without a bank", () => {
    expect(bankAnswerValues(bank())).toEqual(["184000 USD", "ab", "Rust and Go systems"]);
    expect(bankAnswerValues(null)).toEqual([]);
  });
  test("errorOf replaces each saved value of 3 or more characters, whole word, in any case", () => {
    const e = new Error("Invalid value '184000 usd' for input; rust and go systems; ab stays; 184000 USDX");
    const out = errorOf(e, bankAnswerValues(bank()));
    expect(out.message).toBe("Invalid value '[value]' for input; [value]; ab stays; 184000 USDX");
    expect(out.message).not.toContain("184000 usd");
  });
  test("a value past the clip point is scrubbed too, because the scrub runs before the clip", () => {
    const e = new Error("x".repeat(190) + " 184000 USD");
    const out = errorOf(e, ["184000 USD"]);
    expect(out.message).not.toContain("1840");
    expect(Array.from(out.message).length).toBeLessThanOrEqual(200);
  });
  test("with no values given the message is only cleaned, as before", () => {
    expect(errorOf(new Error("plain")).message).toBe("plain");
  });
});
