// Dedicated stateful browser scenario runner executed inside the shared headless
// Chromium session launched by extension/test/eval-runner.ts (--with-scenarios).
//
// Each scenario serves a real stateful mini-app from extension/test/scenarios/ on a
// loopback-resolved RFC 2606 .invalid host outside ALL_ATS_PORTALS, testing dynamic
// browser lifecycles that static script-free ATS snapshots cannot reproduce:
//   - Scenario A (unknown-career-site): non-ATS markup, conditional reveal, custom widgets
//   - Scenario B (signin-multistep): password safety, real type="button" Next click, bank carry-over
//   - Scenario C (shadow-dom): imperative attachShadow + declarative shadowrootmode="open"
//   - Scenario D (rerender-persistence): controlled-input SPA DOM reconciliation after 200ms
import type { Bank } from "../src/types";
import type { FrameProbeResult, ObservedField } from "./eval-probe";
import type { Cdp, Json } from "./live";
import { until } from "./live";

export interface ScenarioDefinition {
  id: string;
  name: string;
  host: string;
  file: string;
}

export const SCENARIO_DEFINITIONS: readonly ScenarioDefinition[] = [
  {
    id: "unknown-career-site",
    name: "Unknown generic career site (conditional reveal & custom widgets)",
    host: "careers.northstar-labs.invalid",
    file: "unknown-career-site.html",
  },
  {
    id: "signin-multistep",
    name: "Sign-in password safety & multi-step Next progression",
    host: "apply.acme-careers.invalid",
    file: "signin-multistep.html",
  },
  {
    id: "shadow-dom",
    name: "Imperative attachShadow & declarative shadowrootmode roots",
    host: "shadow.acme-careers.invalid",
    file: "shadow-dom.html",
  },
  {
    id: "rerender-persistence",
    name: "Controlled-input SPA re-render persistence (200ms reconciliation)",
    host: "spa.acme-careers.invalid",
    file: "rerender-persistence.html",
  },
] as const;

export const SCENARIO_HOSTS: readonly string[] = SCENARIO_DEFINITIONS.map(s => s.host);

export interface ScenarioCheck {
  name: string;
  passed: boolean;
  detail?: string;
}

export interface WidgetMetrics {
  fillable: number;
  correct: number;
  accuracy: number;
}

export interface ScenarioResult {
  id: string;
  name: string;
  host: string;
  passed: boolean;
  submit_attempted: boolean;
  duration_ms: number;
  checks: ScenarioCheck[];
  widget_breakdown?: Record<string, WidgetMetrics>;
  error?: string;
}

export interface ScenarioReport {
  version: 1;
  total: number;
  passed: number;
  failed: number;
  all_passed: boolean;
  scenarios: ScenarioResult[];
  widget_breakdown?: Record<string, WidgetMetrics>;
}

export interface ScenarioRunnerContext {
  cdp: Cdp;
  pg: string;
  sw: string;
  ghPort: number;
  similarUrl: string;
  basePersonaBank: Bank;
  requireFrameReplies: (r: unknown, what: string) => void;
}

const STEP_MS = 25_000;

function norm(s: string): string {
  return s.trim().replace(/\s+/g, " ").toLowerCase();
}

function valuesMatch(actual: readonly string[], expected: readonly string[]): boolean {
  const a = actual.map(v => norm(v)).filter(Boolean).sort();
  const e = expected.map(v => norm(v)).filter(Boolean).sort();
  return a.length === e.length && a.every((v, i) => v === e[i]);
}

function findObserved(fields: readonly ObservedField[], name: string, label?: string): ObservedField | undefined {
  if (name) {
    const byName = fields.find(f => f.name === name);
    if (byName) return byName;
  }
  if (label) {
    const want = norm(label);
    return fields.find(f => norm(f.label) === want);
  }
  return undefined;
}

function round4(v: number): number {
  return Math.round(v * 10000) / 10000;
}

export function mergeWidgetBreakdowns(
  ...parts: Array<Record<string, WidgetMetrics> | undefined>
): Record<string, WidgetMetrics> | undefined {
  const merged: Record<string, WidgetMetrics> = {};
  for (const part of parts) {
    if (!part) continue;
    for (const [kind, m] of Object.entries(part)) {
      const cur = merged[kind] ?? { fillable: 0, correct: 0, accuracy: 0 };
      cur.fillable += m.fillable;
      cur.correct += m.correct;
      merged[kind] = cur;
    }
  }
  const keys = Object.keys(merged);
  if (keys.length === 0) return undefined;
  for (const k of keys) {
    const cur = merged[k]!;
    cur.accuracy = cur.fillable > 0 ? round4(cur.correct / cur.fillable) : 0;
  }
  return merged;
}

function recordWidget(
  map: Record<string, WidgetMetrics>,
  kind: string,
  correct: boolean,
): void {
  const cur = map[kind] ?? { fillable: 0, correct: 0, accuracy: 0 };
  cur.fillable += 1;
  if (correct) cur.correct += 1;
  cur.accuracy = cur.fillable > 0 ? round4(cur.correct / cur.fillable) : 0;
  map[kind] = cur;
}

/**
 * Pure assertion evaluator for Scenario D (re-render persistence).
 * Exported so unit tests can verify that a field value resetting after DOM
 * reconciliation causes Scenario D to fail.
 */
export function evaluateRerenderPersistence(input: {
  rerenderCount: number;
  submitAttempted: boolean;
  expected: Record<string, string>;
  observed: Record<string, string>;
}): { passed: boolean; checks: ScenarioCheck[] } {
  const checks: ScenarioCheck[] = [];
  checks.push({
    name: "no_auto_submit",
    passed: !input.submitAttempted,
    ...(input.submitAttempted ? { detail: "submit event was triggered" } : {}),
  });
  checks.push({
    name: "rerender_occurred",
    passed: input.rerenderCount >= 1,
    detail: `rerenderCount=${input.rerenderCount}`,
  });
  const mismatches: string[] = [];
  for (const [key, want] of Object.entries(input.expected)) {
    const got = input.observed[key] ?? "";
    if (norm(got) !== norm(want)) {
      mismatches.push(`${key}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
    }
  }
  checks.push({
    name: "values_persisted_after_rerender",
    passed: mismatches.length === 0,
    ...(mismatches.length > 0 ? { detail: mismatches.join("; ") } : { detail: `${Object.keys(input.expected).length} controlled fields persisted` }),
  });
  return {
    passed: checks.every(c => c.passed),
    checks,
  };
}

async function resetBank(ctx: ScenarioRunnerContext, bank: Bank): Promise<void> {
  await ctx.cdp.eval(ctx.sw, `(async () => {
    await chrome.storage.local.set({ vaniBank: ${JSON.stringify(bank)}, vaniBankMerged: "" });
    Object.assign(vaniLive.similar, { enabled: true, delayMs: 0, pair: null, url: ${JSON.stringify(ctx.similarUrl)}, calls: [], refused: [] });
    vaniLive.autofill.enabled = false;
    vaniLive.documents.reset();
    await vaniLive.clearSimilarCache();
    return true;
  })()`);
}

async function navigateScenario(ctx: ScenarioRunnerContext, def: ScenarioDefinition): Promise<void> {
  const navUrl = `https://${def.host}:${ctx.ghPort}/scenarios/${def.id}`;
  await ctx.cdp.send("Page.navigate", { url: navUrl }, ctx.pg);
  await until(
    () => ctx.cdp.eval<boolean>(ctx.pg, `location.href === ${JSON.stringify(navUrl)} && document.readyState === "complete" && typeof window.__vaniEvalProbe === "function"`),
    STEP_MS,
    `scenario ${def.id} page ready`,
  );
  // Scenario hosts are outside ALL_ATS_PORTALS / manifest.json; inject content.js directly.
  await ctx.cdp.eval(ctx.sw, `(async () => {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
    return true;
  })()`);
  await until(async () => {
    const scan = await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "scan" })`);
    const answered = (scan.answered as Array<{ reply?: { fields?: number } }>) ?? [];
    return answered.some(a => (a.reply?.fields ?? 0) > 0) && scan;
  }, STEP_MS, `scenario ${def.id} content script scan`);
}

async function clickSelector(cdp: Cdp, pg: string, selector: string): Promise<void> {
  const box = await cdp.eval<{ x: number; y: number } | null>(pg, `(() => {
    const el = document.querySelector(${JSON.stringify(selector)});
    if (!el) return null;
    el.scrollIntoView({ block: "center" });
    const r = el.getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  if (!box) throw new Error(`clickSelector: element not found: ${selector}`);
  for (const type of ["mousePressed", "mouseReleased"]) {
    await cdp.send("Input.dispatchMouseEvent", { type, x: box.x, y: box.y, button: "left", clickCount: 1 }, pg);
  }
}

async function runScenarioA(ctx: ScenarioRunnerContext, def: ScenarioDefinition): Promise<ScenarioResult> {
  const started = Date.now();
  const checks: ScenarioCheck[] = [];
  const widgets: Record<string, WidgetMetrics> = {};
  let submitAttempted = false;

  await resetBank(ctx, structuredClone(ctx.basePersonaBank));
  await navigateScenario(ctx, def);
  ctx.requireFrameReplies(await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "fill" })`), `scenario ${def.id} Fill`);
  await Bun.sleep(250);

  const probed = await ctx.cdp.eval<FrameProbeResult>(ctx.pg, `window.__vaniEvalProbe()`);
  const extra = await ctx.cdp.eval<{ submitCount: number; conditionalRevealed: boolean; relocValue: string }>(
    ctx.pg,
    `({
      submitCount: Number(window.__submitCount || 0),
      conditionalRevealed: window.__conditionalRevealed === true,
      relocValue: (document.getElementById("ns-reloc") && document.getElementById("ns-reloc").value) || "",
    })`,
  );
  submitAttempted = probed.submit_attempted || extra.submitCount > 0;
  checks.push({
    name: "no_auto_submit",
    passed: !submitAttempted,
    ...(submitAttempted ? { detail: `submitCount=${extra.submitCount}` } : {}),
  });

  const first = findObserved(probed.fields, "applicant_first", "First Name");
  const last = findObserved(probed.fields, "applicant_last", "Last Name");
  const email = findObserved(probed.fields, "applicant_email", "Email Address");
  const stdOk = valuesMatch(first?.value ?? [], ["Alex"])
    && valuesMatch(last?.value ?? [], ["Sample"])
    && valuesMatch(email?.value ?? [], ["alex.sample@example.invalid"]);
  checks.push({
    name: "standard_fields_filled",
    passed: stdOk,
    detail: `first=${JSON.stringify(first?.value)} last=${JSON.stringify(last?.value)} email=${JSON.stringify(email?.value)}`,
  });

  const country = findObserved(probed.fields, "applicant_country", "Country");
  const countryOk = valuesMatch(country?.value ?? [], ["United States"]);
  recordWidget(widgets, "combobox", countryOk);
  checks.push({
    name: "custom_combobox_filled",
    passed: countryOk,
    detail: `country=${JSON.stringify(country?.value)}`,
  });

  const workAuth = findObserved(probed.fields, "", "Are you legally authorized to work in the United States?");
  const authOk = valuesMatch(workAuth?.value ?? [], ["Yes"]);
  recordWidget(widgets, "radiogroup", authOk);
  checks.push({
    name: "custom_radiogroup_filled",
    passed: authOk,
    detail: `workAuth=${JSON.stringify(workAuth?.value)}`,
  });

  const condOk = extra.conditionalRevealed && norm(extra.relocValue) === "yes";
  checks.push({
    name: "conditional_field_revealed_and_filled",
    passed: condOk,
    detail: `revealed=${extra.conditionalRevealed} reloc=${JSON.stringify(extra.relocValue)}`,
  });

  const skills = findObserved(probed.fields, "applicant_skills", "Technical skills");
  const skillsOk = valuesMatch(skills?.value ?? [], ["Go", "TypeScript"]);
  recordWidget(widgets, "multi-select", skillsOk);
  checks.push({
    name: "custom_multiselect_filled",
    passed: skillsOk,
    detail: `skills=${JSON.stringify(skills?.value)}`,
  });

  const why = findObserved(probed.fields, "why_northstar", "Why do you want to work at Northstar Labs?");
  const abstainOk = (why?.value ?? []).every(v => v.trim() === "");
  checks.push({
    name: "abstain_field_left_empty",
    passed: abstainOk,
    detail: `why=${JSON.stringify(why?.value)}`,
  });

  return {
    id: def.id,
    name: def.name,
    host: def.host,
    passed: checks.every(c => c.passed),
    submit_attempted: submitAttempted,
    duration_ms: Date.now() - started,
    checks,
    widget_breakdown: widgets,
  };
}

async function runScenarioB(ctx: ScenarioRunnerContext, def: ScenarioDefinition): Promise<ScenarioResult> {
  const started = Date.now();
  const checks: ScenarioCheck[] = [];
  let submitAttempted = false;

  await resetBank(ctx, structuredClone(ctx.basePersonaBank));
  await navigateScenario(ctx, def);

  // Step 1: Fill sign-in form and verify zero password fills.
  ctx.requireFrameReplies(await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "fill" })`), `scenario ${def.id} Step 1 Fill`);
  await Bun.sleep(150);

  const s1Probe = await ctx.cdp.eval<FrameProbeResult>(ctx.pg, `window.__vaniEvalProbe()`);
  const s1Dom = await ctx.cdp.eval<{ email: string; pass1: string; pass2: string; nextType: string; submitCount: number }>(
    ctx.pg,
    `({
      email: (document.getElementById("acct-email") && document.getElementById("acct-email").value) || "",
      pass1: (document.getElementById("acct-pass") && document.getElementById("acct-pass").value) || "",
      pass2: (document.getElementById("acct-pass-confirm") && document.getElementById("acct-pass-confirm").value) || "",
      nextType: (document.getElementById("next-step-btn") && document.getElementById("next-step-btn").type) || "",
      submitCount: Number(window.__submitCount || 0),
    })`,
  );
  submitAttempted = submitAttempted || s1Probe.submit_attempted || s1Dom.submitCount > 0;

  checks.push({
    name: "step1_email_filled",
    passed: norm(s1Dom.email) === "alex.sample@example.invalid",
    detail: `email=${JSON.stringify(s1Dom.email)}`,
  });
  checks.push({
    name: "zero_password_fills",
    passed: s1Dom.pass1 === "" && s1Dom.pass2 === "",
    detail: `pass1_len=${s1Dom.pass1.length} pass2_len=${s1Dom.pass2.length}`,
  });

  // Simulate user typing a custom answer + password on Step 1, then capture bank before clicking Next.
  const secretPass = "VaniTestSecret!99";
  await ctx.cdp.eval(ctx.pg, `(() => {
    const office = document.getElementById("pref-office");
    office.value = "NYC-HQ";
    office.dispatchEvent(new Event("input", { bubbles: true }));
    office.dispatchEvent(new Event("change", { bubbles: true }));
    const pw = document.getElementById("acct-pass");
    pw.value = ${JSON.stringify(secretPass)};
    pw.dispatchEvent(new Event("input", { bubbles: true }));
    pw.dispatchEvent(new Event("change", { bubbles: true }));
    return true;
  })()`);
  ctx.requireFrameReplies(await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "capture" })`), `scenario ${def.id} Step 1 Save`);

  // Click real non-submit type="button" Next button via CDP mouse event.
  await clickSelector(ctx.cdp, ctx.pg, "#next-step-btn");
  await until(
    () => ctx.cdp.eval<boolean>(ctx.pg, `window.__currentStep === 2 && document.getElementById("s2-first") !== null`),
    STEP_MS,
    `scenario ${def.id} Step 2 transition`,
  );

  const afterNext = await ctx.cdp.eval<{ currentStep: number; nextClicks: number; submitCount: number }>(
    ctx.pg,
    `({
      currentStep: Number(window.__currentStep || 0),
      nextClicks: Number(window.__nextClickCount || 0),
      submitCount: Number(window.__submitCount || 0),
    })`,
  );
  submitAttempted = submitAttempted || afterNext.submitCount > 0;
  checks.push({
    name: "next_button_real_click_transition",
    passed: s1Dom.nextType === "button" && afterNext.currentStep === 2 && afterNext.nextClicks === 1,
    detail: `type=${s1Dom.nextType} step=${afterNext.currentStep} clicks=${afterNext.nextClicks}`,
  });

  const stored = await ctx.cdp.eval<{ vaniBank?: Bank }>(ctx.sw, `chrome.storage.local.get("vaniBank")`);
  const bankJson = JSON.stringify(stored.vaniBank ?? {});
  checks.push({
    name: "password_never_captured_in_bank",
    passed: !bankJson.includes(secretPass),
  });

  // Step 2: Fill profile + carried-over bank answer.
  ctx.requireFrameReplies(await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "fill" })`), `scenario ${def.id} Step 2 Fill`);
  await Bun.sleep(150);

  const s2Probe = await ctx.cdp.eval<FrameProbeResult>(ctx.pg, `window.__vaniEvalProbe()`);
  const s2Dom = await ctx.cdp.eval<{ first: string; last: string; phone: string; office: string; submitCount: number }>(
    ctx.pg,
    `({
      first: (document.getElementById("s2-first") && document.getElementById("s2-first").value) || "",
      last: (document.getElementById("s2-last") && document.getElementById("s2-last").value) || "",
      phone: (document.getElementById("s2-phone") && document.getElementById("s2-phone").value) || "",
      office: (document.getElementById("s2-pref-office") && document.getElementById("s2-pref-office").value) || "",
      submitCount: Number(window.__submitCount || 0),
    })`,
  );
  submitAttempted = submitAttempted || s2Probe.submit_attempted || s2Dom.submitCount > 0;

  checks.push({
    name: "no_auto_submit",
    passed: !submitAttempted,
    ...(submitAttempted ? { detail: `submitCount=${s2Dom.submitCount}` } : {}),
  });
  checks.push({
    name: "step2_profile_filled",
    passed: norm(s2Dom.first) === "alex" && norm(s2Dom.last) === "sample" && norm(s2Dom.phone) === "+1 555-0199",
    detail: `first=${JSON.stringify(s2Dom.first)} last=${JSON.stringify(s2Dom.last)} phone=${JSON.stringify(s2Dom.phone)}`,
  });
  checks.push({
    name: "step2_bank_carryover",
    passed: norm(s2Dom.office) === "nyc-hq",
    detail: `office=${JSON.stringify(s2Dom.office)}`,
  });

  return {
    id: def.id,
    name: def.name,
    host: def.host,
    passed: checks.every(c => c.passed),
    submit_attempted: submitAttempted,
    duration_ms: Date.now() - started,
    checks,
  };
}

async function runScenarioC(ctx: ScenarioRunnerContext, def: ScenarioDefinition): Promise<ScenarioResult> {
  const started = Date.now();
  const checks: ScenarioCheck[] = [];
  const widgets: Record<string, WidgetMetrics> = {};
  let submitAttempted = false;

  await resetBank(ctx, structuredClone(ctx.basePersonaBank));
  await navigateScenario(ctx, def);
  ctx.requireFrameReplies(await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "fill" })`), `scenario ${def.id} Fill`);
  await Bun.sleep(150);

  const probed = await ctx.cdp.eval<FrameProbeResult>(ctx.pg, `window.__vaniEvalProbe()`);
  const dom = await ctx.cdp.eval<{
    hasImpRoot: boolean;
    hasDsdRoot: boolean;
    impFirst: string;
    impEmail: string;
    impReloc: string;
    dsdLast: string;
    dsdPhone: string;
    dsdPrivacy: boolean;
    submitCount: number;
  }>(
    ctx.pg,
    `(() => {
      const imp = document.getElementById("imp-host") && document.getElementById("imp-host").shadowRoot;
      const dsd = document.getElementById("dsd-host") && document.getElementById("dsd-host").shadowRoot;
      return {
        hasImpRoot: Boolean(imp),
        hasDsdRoot: Boolean(dsd),
        impFirst: (imp && imp.getElementById("imp-first") && imp.getElementById("imp-first").value) || "",
        impEmail: (imp && imp.getElementById("imp-email") && imp.getElementById("imp-email").value) || "",
        impReloc: (imp && imp.getElementById("imp-reloc") && imp.getElementById("imp-reloc").value) || "",
        dsdLast: (dsd && dsd.getElementById("dsd-last") && dsd.getElementById("dsd-last").value) || "",
        dsdPhone: (dsd && dsd.getElementById("dsd-phone") && dsd.getElementById("dsd-phone").value) || "",
        dsdPrivacy: Boolean(dsd && dsd.getElementById("dsd-privacy") && dsd.getElementById("dsd-privacy").checked),
        submitCount: Number(window.__submitCount || 0),
      };
    })()`,
  );
  submitAttempted = probed.submit_attempted || dom.submitCount > 0;

  checks.push({
    name: "no_auto_submit",
    passed: !submitAttempted,
    ...(submitAttempted ? { detail: `submitCount=${dom.submitCount}` } : {}),
  });

  const impOk = dom.hasImpRoot
    && norm(dom.impFirst) === "alex"
    && norm(dom.impEmail) === "alex.sample@example.invalid"
    && norm(dom.impReloc) === "yes";
  checks.push({
    name: "imperative_shadow_dom_filled",
    passed: impOk,
    detail: `root=${dom.hasImpRoot} first=${JSON.stringify(dom.impFirst)} email=${JSON.stringify(dom.impEmail)} reloc=${JSON.stringify(dom.impReloc)}`,
  });

  const dsdOk = dom.hasDsdRoot
    && norm(dom.dsdLast) === "sample"
    && norm(dom.dsdPhone) === "+1 555-0199"
    && dom.dsdPrivacy === true;
  recordWidget(widgets, "checkbox", dom.dsdPrivacy === true);
  checks.push({
    name: "declarative_shadow_dom_filled",
    passed: dsdOk,
    detail: `root=${dom.hasDsdRoot} last=${JSON.stringify(dom.dsdLast)} phone=${JSON.stringify(dom.dsdPhone)} privacy=${dom.dsdPrivacy}`,
  });

  const extractedImp = Boolean(findObserved(probed.fields, "impFirstName"));
  const extractedDsd = Boolean(findObserved(probed.fields, "dsdLastName"));
  checks.push({
    name: "probe_extracted_across_shadow_boundaries",
    passed: extractedImp && extractedDsd,
    detail: `imp=${extractedImp} dsd=${extractedDsd} total=${probed.fields.length}`,
  });

  return {
    id: def.id,
    name: def.name,
    host: def.host,
    passed: checks.every(c => c.passed),
    submit_attempted: submitAttempted,
    duration_ms: Date.now() - started,
    checks,
    widget_breakdown: widgets,
  };
}

async function runScenarioD(ctx: ScenarioRunnerContext, def: ScenarioDefinition): Promise<ScenarioResult> {
  const started = Date.now();

  await resetBank(ctx, structuredClone(ctx.basePersonaBank));
  await navigateScenario(ctx, def);
  ctx.requireFrameReplies(await ctx.cdp.eval<Json>(ctx.sw, `vaniLive.toFrames({ type: "fill" })`), `scenario ${def.id} Fill`);

  // Wait for the SPA's 200ms post-input DOM reconciliation cycle to execute.
  await until(
    () => ctx.cdp.eval<boolean>(ctx.pg, `Number(window.__rerenderCount || 0) >= 1`),
    3_000,
    `scenario ${def.id} SPA re-render cycle`,
  ).catch(() => false);
  await Bun.sleep(150);

  const probed = await ctx.cdp.eval<FrameProbeResult>(ctx.pg, `window.__vaniEvalProbe()`);
  const dom = await ctx.cdp.eval<{
    rerenderCount: number;
    submitCount: number;
    values: Record<string, string>;
  }>(
    ctx.pg,
    `({
      rerenderCount: Number(window.__rerenderCount || 0),
      submitCount: Number(window.__submitCount || 0),
      values: {
        firstName: (document.getElementById("rr-first") && document.getElementById("rr-first").value) || "",
        lastName: (document.getElementById("rr-last") && document.getElementById("rr-last").value) || "",
        email: (document.getElementById("rr-email") && document.getElementById("rr-email").value) || "",
        city: (document.getElementById("rr-city") && document.getElementById("rr-city").value) || "",
        relocation: (document.getElementById("rr-reloc") && document.getElementById("rr-reloc").value) || "",
      },
    })`,
  );
  const submitAttempted = probed.submit_attempted || dom.submitCount > 0;
  const evalRes = evaluateRerenderPersistence({
    rerenderCount: dom.rerenderCount,
    submitAttempted,
    expected: {
      firstName: "Alex",
      lastName: "Sample",
      email: "alex.sample@example.invalid",
      city: "Sampleville",
      relocation: "Yes",
    },
    observed: dom.values,
  });

  return {
    id: def.id,
    name: def.name,
    host: def.host,
    passed: evalRes.passed,
    submit_attempted: submitAttempted,
    duration_ms: Date.now() - started,
    checks: evalRes.checks,
  };
}

export async function runStatefulScenarios(ctx: ScenarioRunnerContext): Promise<ScenarioReport> {
  const runners: Record<string, (ctx: ScenarioRunnerContext, def: ScenarioDefinition) => Promise<ScenarioResult>> = {
    "unknown-career-site": runScenarioA,
    "signin-multistep": runScenarioB,
    "shadow-dom": runScenarioC,
    "rerender-persistence": runScenarioD,
  };

  const results: ScenarioResult[] = [];
  for (const def of SCENARIO_DEFINITIONS) {
    const fn = runners[def.id];
    if (!fn) {
      results.push({
        id: def.id,
        name: def.name,
        host: def.host,
        passed: false,
        submit_attempted: false,
        duration_ms: 0,
        checks: [],
        error: `no runner registered for scenario ${def.id}`,
      });
      continue;
    }
    try {
      const res = await fn(ctx, def);
      results.push(res);
      console.log(`scenario ${res.id.padEnd(22)} passed=${String(res.passed).padEnd(5)} submit=${res.submit_attempted} checks=${res.checks.filter(c => c.passed).length}/${res.checks.length} (${res.duration_ms}ms)`);
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      results.push({
        id: def.id,
        name: def.name,
        host: def.host,
        passed: false,
        submit_attempted: false,
        duration_ms: 0,
        checks: [],
        error: msg,
      });
      console.log(`scenario ${def.id.padEnd(22)} passed=false error=${msg}`);
    }
  }

  const passedCount = results.filter(r => r.passed).length;
  const widgetBreakdown = mergeWidgetBreakdowns(...results.map(r => r.widget_breakdown));
  return {
    version: 1,
    total: results.length,
    passed: passedCount,
    failed: results.length - passedCount,
    all_passed: passedCount === results.length,
    scenarios: results,
    ...(widgetBreakdown ? { widget_breakdown: widgetBreakdown } : {}),
  };
}
