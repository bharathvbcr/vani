import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { FDocument, FElement, installGlobals, restoreGlobals } from "./wddom";
import { scanForm } from "../src/extract";
import { matchField, provenanceOf } from "../src/match";
import { detectPortal } from "../src/portal";
import { captureRedactedSnapshot, redactText, synthesizeSelectors } from "../src/diag-capture";
import { verifyBundlePrivacy } from "../src/diag-privacy";
import { createDiagStore } from "../src/diag-store";
import { buildFillTraceV2, normalizeFailureCode } from "../src/fillreport";
import { type FillTraceV2, validateFillTraceV2 } from "../src/fillreportwire";
import { DRAFT_VALUE_ATTR, evaluateWriteDiagnostics } from "../src/readback";
import { formatBundleFilename, formatBundlePrivacySummary } from "../src/support";
import { emptyBank } from "../src/types";

beforeAll(() => {
  installGlobals();
  if (!Object.getOwnPropertyDescriptor(FElement.prototype, "attributes")) {
    Object.defineProperty(FElement.prototype, "attributes", {
      configurable: true,
      get(this: FElement) {
        return Array.from(this.attrs.entries(), ([name, value]) => ({ name, value }));
      },
    });
  }
});

afterAll(() => {
  restoreGlobals();
});

function asDoc(doc: FDocument): Document {
  return doc as unknown as Document;
}

describe("Requirement 1: structured field inventory, provenance, and multi-portal page/step IDs", () => {
  test("scanForm captures raw accessibility metadata, disabled controls, and shadow-DOM host paths", () => {
    const doc = new FDocument();
    const form = doc.el("form", {});
    const fnLabel = doc.el("label", { for: "fn" }, "First Name");
    const fnInput = doc.el("input", {
      id: "fn",
      name: "first_name",
      type: "text",
      placeholder: "e.g. Alex",
      "aria-describedby": "fn-help",
      required: "",
    });
    const fnHelp = doc.el("span", { id: "fn-help" }, "Legal given name");
    const roLabel = doc.el("label", { for: "ro" }, "Employee ID");
    const roInput = doc.el("input", { id: "ro", name: "emp_id", type: "text", disabled: "" });
    const shadowHost = doc.el("div", { id: "shadow-host" });
    const shadowRoot = doc.el("div", {});
    const sLabel = doc.el("label", { for: "shadow-city" }, "City");
    const sInput = doc.el("input", { id: "shadow-city", name: "city", type: "text", "aria-label": "Preferred City" });
    shadowRoot.append(sLabel, sInput);
    shadowRoot.parentNode = shadowHost;
    (shadowHost as unknown as { shadowRoot: FElement }).shadowRoot = shadowRoot;

    form.append(fnLabel, fnInput, fnHelp, roLabel, roInput, shadowHost);
    doc.body.append(form);

    // Default scan skips disabled controls
    const activeOnly = scanForm(asDoc(doc));
    expect(activeOnly.refs.some(r => r.info.name === "emp_id")).toBe(false);

    // Diagnostic scan with includeDisabled captures disabled controls + metadata + shadowPath
    const full = scanForm(asDoc(doc), { includeDisabled: true });
    const fn = full.refs.find(r => r.info.name === "first_name")!;
    expect(fn).toBeDefined();
    expect(fn.info.tagName).toBe("input");
    expect(fn.info.inputType).toBe("text");
    expect(fn.info.placeholder).toBe("e.g. Alex");
    expect(fn.info.helpText).toBe("Legal given name");
    expect(fn.info.accessibleName).toBe("First Name");
    expect(fn.info.visibleLabel).toBe("First Name");

    const disabledRef = full.refs.find(r => r.info.name === "emp_id")!;
    expect(disabledRef).toBeDefined();
    expect(disabledRef.disabled).toBe(true);
    expect(disabledRef.info.disabled).toBe(true);

    const shadowRef = full.refs.find(r => r.info.name === "city")!;
    expect(shadowRef).toBeDefined();
    expect(shadowRef.shadowPath).toEqual(["div#shadow-host"]);
    expect(shadowRef.info.accessibleName).toBe("Preferred City");
  });

  test("matchField and provenanceOf record mapped, unmapped, and runner-up provenance", () => {
    const bank = emptyBank();
    bank.answers.first_name = {
      key: "first_name",
      labels: ["First Name"],
      kind: "text",
      value: ["Jordan"],
      sensitivity: "standard",
      signatures: [],
      uses: 2,
      fills: 1,
      updatedAt: "2026-12-01T00:00:00Z",
    };
    bank.answers.preferred_first_name = {
      key: "preferred_first_name",
      labels: ["First Name (Preferred)"],
      kind: "text",
      value: ["Jordy"],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: "2026-12-01T00:00:00Z",
    };

    const m = matchField({
      kind: "text", label: "First Name", name: "first_name", autocomplete: "given-name",
      automationId: "", options: [], required: true, value: [],
    }, bank, "jobs.acme.example");
    const prov = provenanceOf(m);
    expect(prov.status).toBe("mapped");
    expect(prov.targetKey).toBe("first_name");
    expect(prov.score).toBeGreaterThan(0);
    expect(prov.rule).toBeDefined();

    const unmapped = provenanceOf(null);
    expect(unmapped).toEqual({ status: "unmapped" });
  });

  test("detectPortal identifies stepInfo and stable pageId across multi-step portals", () => {
    const doc = new FDocument();
    const nav = doc.el("nav", { "aria-label": "Application progress" },
      doc.el("ol", { class: "steps" },
        doc.el("li", {}, "My Information"),
        doc.el("li", { "aria-current": "step" }, "My Experience"),
        doc.el("li", {}, "Review"),
      ),
    );
    doc.body.append(nav, doc.el("form", {}, doc.el("input", { name: "company", type: "text" })));

    const info = detectPortal(asDoc(doc), "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/12345/apply");
    expect(info.id).toBe("workday");
    expect(info.isMultiStep).toBe(true);
    expect(info.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "My Experience" });
    expect(info.pageId).toBe("workday:step-2-my-experience");

    const ghDoc = new FDocument();
    ghDoc.body.append(ghDoc.el("form", {}, ghDoc.el("input", { name: "first_name" })));
    const ghInfo = detectPortal(asDoc(ghDoc), "https://job-boards.greenhouse.io/acme/jobs/9876543");
    expect(ghInfo.id).toBe("greenhouse");
    expect(ghInfo.pageId).toBe("greenhouse:acme/jobs");
  });
});

describe("Requirement 2: on-demand redacted DOM snapshot & selector capture", () => {
  test("synthesizeSelectors produces primary and fallback selectors", () => {
    const doc = new FDocument();
    const input = doc.el("input", {
      id: "first_name",
      name: "first_name",
      type: "text",
      "data-automation-id": "legalNameSection_firstName",
      "aria-label": "First Name",
    });
    doc.body.append(doc.el("form", {}, input));
    const sel = synthesizeSelectors(input as unknown as HTMLElement);
    expect(sel.primary).toBe('input[data-automation-id="legalNameSection_firstName"]');
    expect(sel.fallbacks).toContain("#first_name");
    expect(sel.fallbacks.some(f => f.includes('name="first_name"'))).toBe(true);
  });

  test("redactText replaces emails, phones, SSNs, and URLs with type tokens", () => {
    const raw = "Contact jordan.rivera@private.org, 415-867-5309, SSN 123-45-6789, https://private.example/p";
    const redacted = redactText(raw);
    expect(redacted).not.toContain("jordan.rivera@private.org");
    expect(redacted).not.toContain("415-867-5309");
    expect(redacted).not.toContain("123-45-6789");
    expect(redacted).not.toContain("https://private.example");
    expect(redacted).toContain("[email]");
    expect(redacted).toContain("[phone]");
    expect(redacted).toContain("[ssn]");
    expect(redacted).toContain("[url]");
    expect(redactText("Free form text", true)).toBe("[text]");
  });

  test("captureRedactedSnapshot strips scripts, remote URLs, CSRF inputs, and personal values", () => {
    const doc = new FDocument();
    const form = doc.el("form", { action: "https://jobs.acme.example/submit" },
      doc.el("script", {}, 'window.secret = "leak";'),
      doc.el("input", { type: "hidden", name: "csrf_token", value: "tok-secret-123" }),
      doc.el("label", { for: "em" }, "Email Address"),
      doc.el("input", { id: "em", name: "email", type: "email", value: "jordan@private.org" }),
      doc.el("label", { for: "bio" }, "About You"),
      doc.el("textarea", { id: "bio", name: "bio" }, "My personal bio with 415-867-5309"),
    );
    doc.body.setAttribute("onload", "evil()");
    doc.body.append(form);

    const snap = captureRedactedSnapshot(asDoc(doc));
    expect(snap.domFingerprint).toHaveLength(16);
    expect(snap.html).not.toContain("<script");
    expect(snap.html).not.toContain("onload=");
    expect(snap.html).not.toContain("csrf_token");
    expect(snap.html).not.toContain("jordan@private.org");
    expect(snap.html).not.toContain("415-867-5309");
    expect(snap.html).not.toContain("https://jobs.acme.example");
    expect(snap.html).toContain('name="email"');
    expect(snap.html).toContain('name="bio"');
  });
});

describe("Requirement 3: FillTraceV2 schema, repeating sections, and failure normalization", () => {
  test("buildFillTraceV2 preserves filled, has_value, disabled, and repeating-section rows without collapsing", () => {
    const doc = new FDocument();
    doc.body.append(doc.el("form", {},
      doc.el("label", { for: "fn" }, "First Name"),
      doc.el("input", { id: "fn", name: "first_name", type: "text" }),
      doc.el("label", { for: "ro" }, "Disabled Field"),
      doc.el("input", { id: "ro", name: "disabled_field", type: "text", disabled: "" }),
    ));
    const refs = scanForm(asDoc(doc), { includeDisabled: true }).refs;
    const fnRef = refs.find(r => r.info.name === "first_name")!;
    const disRef = refs.find(r => r.info.name === "disabled_field")!;

    const row1Ref = { ...fnRef, entry: { section: "work", n: 1, repeated: true as const } };
    const row2Ref = { ...fnRef, entry: { section: "work", n: 2, repeated: true as const } };

    const trace = buildFillTraceV2({
      id: "run-123",
      extensionVersion: "1.2.3",
      trigger: "fill",
      exit: "done",
      portal: "workday",
      pageId: "workday:step-2-my-experience",
      stepInfo: { currentStep: 2, totalSteps: 3, stepName: "My Experience" },
      domFingerprint: "abcdef0123456789",
      scan: { fields: 3, capped: false, nodesCapped: false, unread: 0 },
      refs: [row1Ref, row2Ref, disRef],
      pairs: [
        {
          ref: row1Ref,
          outcome: {
            label: "First Name", filled: true, via: "exact", score: 1,
            trace: { action: "set", valueKind: "short-text", lengthClass: "1-10", events: ["input", "change"], readback: "kept" },
          },
          round: 1,
          ms: 4,
        },
        {
          ref: row2Ref,
          outcome: {
            label: "First Name", filled: false, reason: "has_value",
            trace: { action: "conflict", valueKind: "short-text", lengthClass: "1-10", events: [], readback: "kept" },
          },
          round: 1,
          ms: 1,
        },
        {
          ref: disRef,
          outcome: { label: "Disabled Field", filled: false, reason: "manual" },
          round: 1,
          ms: 0,
        },
      ],
      personal: ["Jordan"],
    })!;

    expect(trace).not.toBeNull();
    expect(trace.v).toBe(2);
    expect(trace.schemaVersion).toBe(2);
    expect(trace.inventory).toHaveLength(3);
    expect(trace.attempts).toHaveLength(3);
    // Repeating rows are NOT collapsed
    expect(trace.inventory[0]!.entry).toEqual({ section: "work", n: 1, repeated: true });
    expect(trace.inventory[1]!.entry).toEqual({ section: "work", n: 2, repeated: true });
    expect(trace.attempts[0]!.filled).toBe(true);
    expect(trace.attempts[0]!.valueKind).toBe("short-text");
    expect(trace.attempts[0]!.lengthClass).toBe("1-10");
    expect(trace.attempts[1]!.reason).toBe("has_value");
    expect(trace.attempts[2]!.reason).toBe("disabled");
    expect(validateFillTraceV2(trace)).not.toBeNull();
  });

  test("normalizeFailureCode and evaluateWriteDiagnostics map to normalized codes", () => {
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "no_match" })).toBe("mapping-miss");
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "no_option" })).toBe("mapping-miss");
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "detached" })).toBe("selector-miss");
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "manual" })).toBe("unsupported-widget");
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "manual", detail: "kept_not" })).toBe("overwritten");
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "manual", code: "prompt_slow" })).toBe("timeout");
    expect(normalizeFailureCode({ label: "X", filled: false, reason: "refused" })).toBe("validation-error");
    const doc = new FDocument();
    const inp = doc.el("input", { id: "w", name: "first_name", type: "text" });
    doc.body.append(doc.el("form", {}, doc.el("label", { for: "w" }, "First Name"), inp));
    const [ref] = scanForm(asDoc(doc)).refs;
    expect(ref).toBeDefined();
    inp.setAttribute("data-vani-draft", "1");
    inp.setAttribute(DRAFT_VALUE_ATTR, JSON.stringify(["Alex"]));
    // Value is empty while data-vani-wrote expects "Alex" -> overwritten
    const lost = evaluateWriteDiagnostics([ref!]);
    expect(lost).toHaveLength(1);
    expect(lost[0]!.held).toBe(false);
    expect(lost[0]!.readback).toBe("lost");
    expect(lost[0]!.failureCode).toBe("overwritten");
    // Value matches -> kept, no failureCode
    (inp as unknown as { value: string }).value = "Alex";
    const kept = evaluateWriteDiagnostics([ref!]);
    expect(kept[0]!.held).toBe(true);
    expect(kept[0]!.readback).toBe("kept");
    expect(kept[0]!.failureCode).toBeUndefined();
  });
});

describe("Requirement 4: bounded IndexedDB ring buffer (50 runs, 10 MiB, 14-day TTL)", () => {
  function sampleTrace(id: string, createdAt: string, pad = ""): FillTraceV2 {
    return {
      v: 2,
      schemaVersion: 2,
      extensionVersion: "1.0.0",
      id,
      createdAt,
      trigger: "fill",
      exit: "done",
      portal: "lever",
      pageId: pad || "lever:apply",
      scan: { fields: 0, disabled: 0, capped: false, nodesCapped: false, unread: 0 },
      filled: 0,
      inventory: [],
      attempts: [],
    };
  }

  test("evicts oldest runs beyond maxRuns, enforces maxBytes ceiling, and drops records past 14-day TTL", async () => {
    let clock = Date.parse("2026-12-15T12:00:00Z");
    const store = createDiagStore({ idb: null, now: () => clock, maxRuns: 3, maxBytes: 4000, ttlMs: 14 * 24 * 60 * 60 * 1000 });

    await store.put(sampleTrace("r1", "2026-12-10T00:00:00Z"));
    await store.put(sampleTrace("r2", "2026-12-11T00:00:00Z"));
    await store.put(sampleTrace("r3", "2026-12-12T00:00:00Z"));
    await store.put(sampleTrace("r4", "2026-12-13T00:00:00Z"));

    const afterCount = await store.list();
    expect(afterCount.map(r => r.id)).toEqual(["r4", "r3", "r2"]);
    expect((await store.latest())?.id).toBe("r4");

    // Advance clock by 15 days -> all records expire past 14-day TTL
    clock += 15 * 24 * 60 * 60 * 1000;
    expect(await store.list()).toEqual([]);

    // Enforce byte ceiling by adding records that exceed maxBytes
    const bigStore = createDiagStore({ idb: null, now: () => clock, maxRuns: 50, maxBytes: 1200, ttlMs: 14 * 24 * 60 * 60 * 1000 });
    await bigStore.put(sampleTrace("b1", new Date(clock - 2000).toISOString(), "x".repeat(400)));
    await bigStore.put(sampleTrace("b2", new Date(clock - 1000).toISOString(), "y".repeat(400)));
    await bigStore.put(sampleTrace("b3", new Date(clock).toISOString(), "z".repeat(400)));
    const kept = await bigStore.list();
    expect(kept.length).toBeLessThan(3);
    expect(kept[0]!.id).toBe("b3");
  });
});

describe("Requirement 5: fail-closed privacy verifier and export formatting", () => {
  test("verifyBundlePrivacy passes clean redacted bundles and blocks PII, identifying words, and secrets", () => {
    const clean = JSON.stringify({
      bundleVersion: 1,
      trace: { portal: "greenhouse", inventory: [{ label: "First Name", name: "first_name" }] },
      snapshot: { html: '<form><input name="first_name" value=""></form>' },
    });
    const ok = verifyBundlePrivacy(clean, ["Jordan", "Rivera"]);
    expect(ok.passed).toBe(true);
    expect(ok.violations).toEqual([]);
    expect(formatBundlePrivacySummary(ok)).toContain("Privacy check passed");

    // Bank identifying word
    expect(verifyBundlePrivacy('{"note":"Jordan worked here"}', ["Jordan"]).passed).toBe(false);
    // Overflow sentinel fails closed
    expect(verifyBundlePrivacy(clean, ["\u0000overflow"]).passed).toBe(false);
    // Email, phone, SSN
    expect(verifyBundlePrivacy('{"v":"candidate@private.org"}').passed).toBe(false);
    expect(verifyBundlePrivacy('{"v":"415-867-5309"}').passed).toBe(false);
    expect(verifyBundlePrivacy('{"v":"123-45-6789"}').passed).toBe(false);
    // Dynamically constructed synthetic JWT and Bearer header
    const synthJwt = ["eyJhbGciOiJIUzI1NiJ9", "eyJzdWIiOiIxMjM0NTY3ODkwIn0", "abc123def456ghi789"].join(".");
    expect(verifyBundlePrivacy(JSON.stringify({ h: synthJwt })).passed).toBe(false);
    const synthBearer = ["Bearer", "abcdefghijklmnopqrstuvwxyz123456"].join(" ");
    const blocked = verifyBundlePrivacy(JSON.stringify({ h: synthBearer }));
    expect(blocked.passed).toBe(false);
    expect(formatBundlePrivacySummary(blocked)).toContain("Export blocked");
  });

  test("formatBundleFilename produces deterministic .vani-bundle.json filenames", () => {
    expect(formatBundleFilename("Workday", "2026-12-15T09:30:45.123Z")).toBe(
      "vani-diag-workday-2026-12-15T09-30-45.vani-bundle.json",
    );
  });
});
