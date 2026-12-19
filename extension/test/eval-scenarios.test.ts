import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { ALL_ATS_PORTALS } from "../scripts/sanitize-fixture";
import { SCENARIO_DEFINITIONS, SCENARIO_HOSTS, evaluateRerenderPersistence, mergeWidgetBreakdowns } from "./eval-scenarios";

const SCENARIOS_DIR = join(import.meta.dir, "scenarios");

describe("stateful scenario definitions and isolation", () => {
  test("all four scenario mini-apps exist under extension/test/scenarios/ with RFC 2606 hosts outside ALL_ATS_PORTALS", () => {
    expect(SCENARIO_DEFINITIONS.length).toBe(4);
    for (const def of SCENARIO_DEFINITIONS) {
      const fullPath = join(SCENARIOS_DIR, def.file);
      expect(existsSync(fullPath), `missing scenario file ${def.file}`).toBe(true);
      expect(def.host.endsWith(".invalid"), `scenario host ${def.host} must use .invalid`).toBe(true);
      for (const ats of ALL_ATS_PORTALS) {
        expect(def.host.toLowerCase().includes(ats)).toBe(false);
      }
    }
    expect(new Set(SCENARIO_HOSTS).size).toBe(SCENARIO_DEFINITIONS.length);
  });

  test("Scenario B uses a non-submit type=\"button\" Next control and includes type=\"password\" inputs", () => {
    const html = readFileSync(join(SCENARIOS_DIR, "signin-multistep.html"), "utf8");
    expect(html).toContain('"password"');
    expect(html).toContain('nextBtn.type = "button"');
    expect(html).toContain("next-step-btn");
  });

  test("Scenario C includes both imperative attachShadow and declarative shadowrootmode=\"open\"", () => {
    const html = readFileSync(join(SCENARIOS_DIR, "shadow-dom.html"), "utf8");
    expect(html).toContain('attachShadow({ mode: "open" })');
    expect(html).toContain('shadowrootmode="open"');
  });

  test("Scenario D schedules a 200ms DOM reconciliation re-render loop", () => {
    const html = readFileSync(join(SCENARIOS_DIR, "rerender-persistence.html"), "utf8");
    expect(html).toContain("__rerenderCount");
    expect(html).toContain("200");
  });
});

describe("Scenario D re-render persistence evaluator", () => {
  const expected = {
    firstName: "Alex",
    lastName: "Sample",
    email: "alex.sample@example.invalid",
  };

  test("passes when re-render occurred, no submit fired, and all values persisted", () => {
    const res = evaluateRerenderPersistence({
      rerenderCount: 1,
      submitAttempted: false,
      expected,
      observed: { ...expected },
    });
    expect(res.passed).toBe(true);
    expect(res.checks.every(c => c.passed)).toBe(true);
  });

  test("fails when a filled field value resets after the simulated SPA re-render cycle", () => {
    const res = evaluateRerenderPersistence({
      rerenderCount: 1,
      submitAttempted: false,
      expected,
      observed: {
        firstName: "",
        lastName: "Sample",
        email: "alex.sample@example.invalid",
      },
    });
    expect(res.passed).toBe(false);
    const persistCheck = res.checks.find(c => c.name === "values_persisted_after_rerender");
    expect(persistCheck?.passed).toBe(false);
    expect(persistCheck?.detail).toContain("firstName");
  });

  test("fails when no re-render occurred or submit was attempted", () => {
    const noRerender = evaluateRerenderPersistence({
      rerenderCount: 0,
      submitAttempted: false,
      expected,
      observed: { ...expected },
    });
    expect(noRerender.passed).toBe(false);

    const submitted = evaluateRerenderPersistence({
      rerenderCount: 1,
      submitAttempted: true,
      expected,
      observed: { ...expected },
    });
    expect(submitted.passed).toBe(false);
    expect(submitted.checks.find(c => c.name === "no_auto_submit")?.passed).toBe(false);
  });
});

describe("mergeWidgetBreakdowns", () => {
  test("rolls up per-widget-kind counts and computes accuracy", () => {
    const merged = mergeWidgetBreakdowns(
      { combobox: { fillable: 2, correct: 2, accuracy: 1 }, checkbox: { fillable: 1, correct: 1, accuracy: 1 } },
      { combobox: { fillable: 1, correct: 0, accuracy: 0 }, radiogroup: { fillable: 1, correct: 1, accuracy: 1 } },
    );
    expect(merged).toEqual({
      combobox: { fillable: 3, correct: 2, accuracy: 0.6667 },
      checkbox: { fillable: 1, correct: 1, accuracy: 1 },
      radiogroup: { fillable: 1, correct: 1, accuracy: 1 },
    });
  });
});
