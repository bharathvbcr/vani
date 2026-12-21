// Automated redaction and multi-step wizard contact-retention tests for FillReport v2
// across all 12 real sanitized portal fixtures in extension/test/fixtures/*.labels.json.
import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { FieldRef } from "../src/extract";
import {
  MAX_CONTACT_TEXTS,
  bankAnswerValues,
  buildFillReport,
  errorOf,
  mergeContactTexts,
  personalValues,
  rowsFromFill,
  type FieldPair,
} from "../src/fillreport";
import { validateFillReport } from "../src/fillreportwire";
import type { Bank, FieldInfo } from "../src/types";

interface LabelFixtureField {
  step: number;
  match_name: string;
  match_label: string;
  category: string;
  widget?: string;
  expected?: string[];
  personal?: boolean;
}
interface LabelFixture {
  portal: string;
  fixture: string;
  host: string;
  fields: LabelFixtureField[];
}

const FIXTURES = join(import.meta.dir, "fixtures");
const LABEL_FILES = readdirSync(FIXTURES).filter(f => f.endsWith(".labels.json")).sort();
const rawPersona = JSON.parse(readFileSync(join(FIXTURES, "eval-persona-bank.json"), "utf8")) as { basics: Record<string, string> };
const personaBank: Bank = {
  version: 1,
  answers: Object.fromEntries(Object.entries(rawPersona.basics).map(([k, v]) => [k, { value: v, kind: "text", label: k, updatedAt: "2026-12-01T00:00:00Z" }])),
  settings: { captureSelfId: false, disabledHosts: [] },
};

function refFromFixture(f: LabelFixtureField, label: string, section?: string, entryIndex?: number): FieldRef {
  const kind = f.category === "file_upload" ? "file" : f.widget === "checkbox" ? "checkbox" : f.widget === "listbox" || f.widget === "prompt" ? "select" : "text";
  const widget: FieldRef["widget"] = f.widget === "listbox" || f.widget === "prompt" ? "combobox" : "native";
  const info: FieldInfo = {
    kind,
    label,
    name: f.match_name,
    autocomplete: "",
    automationId: f.match_name,
    options: widget === "combobox" ? ["Option A", "Option B"] : [],
    required: !f.personal,
    value: f.expected ?? [],
    ...(section ? { section } : {}),
    ...(entryIndex ? { entryIndex } : {}),
  };
  return { info, els: [], widget, manual: "" };
}

describe("FillReport v2 automated redaction across all 12 portal fixtures", () => {
  const secretContacts = ["Priya Subramanian", "priya.subramanian@example.org", "+1 (415) 555-0199", "742 Evergreen Terrace"];
  const personal = personalValues({ bank: personaBank, contacts: secretContacts });

  test("covers all 12 portal fixture sets", () => {
    expect(LABEL_FILES.length).toBeGreaterThanOrEqual(12);
  });

  for (const file of LABEL_FILES) {
    test(`${file}: complete v2 inventory validates and leaks zero personal data`, () => {
      const fx = JSON.parse(readFileSync(join(FIXTURES, file), "utf8")) as LabelFixture;
      expect(fx.fields.length).toBeGreaterThan(0);

      // Build complete inventory rows (filled, has_value, check, no_option) with adversarial personal-value echoes
      // in labels and section headers, plus repeating entryIndex values.
      const pairs: FieldPair[] = fx.fields.map((f, idx) => {
        const poisonedLabel = idx % 4 === 0
          ? `${f.match_label} (Priya Subramanian priya.subramanian@example.org 415-555-0199)`
          : f.match_label;
        const section = idx % 4 === 0 ? "Work Experience for Priya Subramanian" : f.step === 1 ? "Work Experience" : "Review";
        const entryIndex = f.step === 1 ? (idx % 2) + 1 : undefined;
        const ref = refFromFixture(f, poisonedLabel, section, entryIndex);
        const outcome =
          idx % 4 === 0 ? { label: poisonedLabel, filled: true, via: "label" as const, score: 0.95 } :
          idx % 4 === 1 ? { label: poisonedLabel, filled: false, reason: "has_value" as const } :
          idx % 4 === 2 ? { label: poisonedLabel, filled: true, check: true, via: "fuzzy" as const, score: 0.72 } :
          { label: poisonedLabel, filled: false, reason: "no_option" as const };
        return { ref, outcome, ms: 5 + (idx % 20), round: f.step, fieldIndex: idx };
      });

      const rows = rowsFromFill(pairs, personal);
      expect(rows.length).toBe(fx.fields.length);
      expect(rows.some(r => r.reason === "filled")).toBe(true);
      expect(rows.some(r => r.reason === "has_value")).toBe(true);

      const report = buildFillReport({
        trigger: "fill",
        exit: "done",
        portal: fx.portal,
        scan: { fields: fx.fields.length, capped: false, nodesCapped: false, unread: 0 },
        filled: pairs.filter(p => p.outcome.filled).length,
        rows,
        roundsDetail: [
          { scanned: fx.fields.length, untried: fx.fields.length, filled: pairs.filter(p => p.outcome.filled).length, mutated: true, fillMs: 45, settleMs: 15 },
          { scanned: fx.fields.length, untried: 0, filled: 0, mutated: false, stop: "quiet", fillMs: 5, settleMs: 0 },
        ],
        frameTopology: { frames: 1, crossOrigin: 0, shadowRoots: 0 },
      });
      expect(report).not.toBeNull();
      expect(report!.v).toBe(2);
      expect(validateFillReport(JSON.parse(JSON.stringify(report)))).toEqual(report);

      const serialized = JSON.stringify(report);
      // Zero personal values, emails, or 7+ digit phone numbers may appear anywhere in the serialized report.
      expect(serialized).not.toMatch(/priya|subramanian|evergreen|415-555-0199|555-0199/i);
      expect(serialized).not.toMatch(/[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/);
      for (const word of bankAnswerValues(personaBank).filter(w => w.length >= 4 && !/^(yes|true|false|none|united states|master|bachelor)$/i.test(w))) {
        expect(serialized.toLowerCase()).not.toContain(word.toLowerCase());
      }
      // Every non-standard (self_id / secret) row must have blanked label, name, automationId, autocomplete, and section.
      for (const r of report!.rows) {
        if (r.cls !== "standard") {
          expect(r.label).toBe("");
          expect(r.name).toBe("");
          expect(r.automationId).toBe("");
          expect(r.autocomplete).toBe("");
          expect(r.section ?? "").toBe("");
        }
      }
    });
  }
});

describe("multi-step wizard contact retention", () => {
  test("step-1 Jarvis contacts remain scrubbed on step 2 when step 2 fetches no new contacts", () => {
    const step1Contacts = mergeContactTexts([], ["Ada Lovelace", "Analytical Engine", "ada@example.com"]);
    const step2Contacts = mergeContactTexts(step1Contacts, []);
    expect(step2Contacts).toEqual(step1Contacts);

    const personal = personalValues({ bank: null, contacts: step2Contacts });
    const step2Field: FieldRef = {
      info: { kind: "text", label: "Confirm Ada Lovelace reference", name: "ref1", autocomplete: "", automationId: "ref1", options: [], required: false, value: [] },
      els: [],
      widget: "native",
      manual: "",
    };
    const rows = rowsFromFill([{ ref: step2Field, outcome: { label: "ref", filled: false, reason: "no_match" }, round: 1, fieldIndex: 0 }], personal);
    expect(rows[0]!.label).toBe("");
    expect(rows[0]!.name).toBe("");
    expect(rows[0]!.automationId).toBe("");

    const err = errorOf(new TypeError("Failed on Ada Lovelace at Analytical Engine"), personal);
    expect(err.message).not.toMatch(/ada|lovelace|analytical/i);
  });

  test("mergeContactTexts deduplicates and caps at MAX_CONTACT_TEXTS", () => {
    const first = Array.from({ length: 40 }, (_, i) => `Contact ${i}`);
    const second = ["Contact 0", "Contact 1", ...Array.from({ length: 40 }, (_, i) => `Contact ${40 + i}`)];
    const merged = mergeContactTexts(first, second);
    expect(merged).toHaveLength(MAX_CONTACT_TEXTS);
    expect(new Set(merged).size).toBe(MAX_CONTACT_TEXTS);
    expect(merged[0]).toBe("Contact 0");
  });
});
