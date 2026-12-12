import { describe, expect, test } from "bun:test";
import {
  type ButtonGroupAdapter,
  activeAdaptersFor,
  ariaPressedAdapter,
  ashbyAdapter,
  getButtonGroupAdapter,
  isExcludedButton,
  registerButtonGroupAdapter,
} from "../src/buttongroups";
import { readRefValue, scanForm } from "../src/extract";
import { fillAll, fillRef } from "../src/fill";
import { auditForm, hasValue } from "../src/formaudit";
import { askableChoice } from "../src/suggest";
import { validateFillReport } from "../src/fillreportwire";
import { createTracker } from "../src/tracker";
import { mergeCapture } from "../src/bank";
import { emptyBank, type FieldInfo } from "../src/types";
import { FDocument, FElement, installGlobals, userEvent } from "./wddom";

installGlobals();

function makeDoc(hostname: string): FDocument {
  const doc = new FDocument();
  doc.defaultView.location = { href: `https://${hostname}/apply`, hostname };
  return doc;
}

/** Build an Ashby-style yes/no button group field entry wired with click handlers that toggle `_active_y2cw4_58`. */
function addAshbyYesNo(
  doc: FDocument,
  parent: FElement,
  opts: {
    id: string;
    question: string;
    required?: boolean;
    initial?: "Yes" | "No" | null;
    options?: string[];
  },
): { entry: FElement; group: FElement; buttons: FElement[] } {
  const labels = opts.options ?? ["Yes", "No"];
  const titleCls = opts.required
    ? "ashby-application-form-question-title _heading_1abc_1 _required_1abc_9"
    : "ashby-application-form-question-title _heading_1abc_1";
  const label = doc.el("label", { class: titleCls, for: opts.id }, opts.question);
  const buttons = labels.map(text => {
    const active = opts.initial === text ? " _active_y2cw4_58" : "";
    return doc.el("button", { type: "button", class: `_option_y2cw4_12 _yesno_y2cw4_3${active}` }, text);
  });
  const group = doc.el("div", { class: "_yesno_y2cw4_3 _container_y2cw4_1", id: `${opts.id}-group` }, ...buttons);
  for (const btn of buttons) {
    btn.addEventListener("click", () => {
      for (const other of buttons) {
        const base = (other.getAttribute("class") ?? "").replace(/\s*_active_y2cw4_58\b/g, "").trim();
        other.setAttribute("class", other === btn ? `${base} _active_y2cw4_58` : base);
      }
    });
  }
  const entry = doc.el("div", { class: "ashby-application-form-field-entry _fieldEntry_1abc_2" }, label, group);
  parent.append(entry);
  return { entry, group, buttons };
}

/** Build a generic standards-compliant aria-pressed button group wired with click handlers. */
function addAriaPressedGroup(
  doc: FDocument,
  parent: FElement,
  opts: {
    id: string;
    question: string;
    required?: boolean;
    initial?: string | null;
    options?: string[];
  },
): { fieldset: FElement; buttons: FElement[] } {
  const labels = opts.options ?? ["Yes", "No"];
  const legend = doc.el("legend", {}, opts.question);
  const buttons = labels.map(text =>
    doc.el("button", { type: "button", "aria-pressed": opts.initial === text ? "true" : "false" }, text),
  );
  const attrs: Record<string, string> = { id: opts.id };
  if (opts.required) attrs["aria-required"] = "true";
  const fieldset = doc.el("fieldset", attrs, legend, ...buttons);
  for (const btn of buttons) {
    btn.addEventListener("click", () => {
      for (const other of buttons) {
        other.setAttribute("aria-pressed", other === btn ? "true" : "false");
      }
    });
  }
  parent.append(fieldset);
  return { fieldset, buttons };
}

describe("ButtonGroupAdapter registry & host matching", () => {
  test("Ashby adapter matches ashbyhq.com on label boundaries only", () => {
    expect(ashbyAdapter.matchesHost("jobs.ashbyhq.com")).toBe(true);
    expect(ashbyAdapter.matchesHost("ashbyhq.com")).toBe(true);
    expect(ashbyAdapter.matchesHost("JOBS.ASHBYHQ.COM")).toBe(true);
    expect(ashbyAdapter.matchesHost("evil-ashbyhq.com")).toBe(false);
    expect(ashbyAdapter.matchesHost("careers.acme.com")).toBe(false);
  });

  test("activeAdaptersFor activates Ashby on ashbyhq.com and embedded Ashby DOM markers, but not generic sites", () => {
    const ashbyDoc = makeDoc("jobs.ashbyhq.com");
    expect(activeAdaptersFor(ashbyDoc as unknown as ParentNode).map(a => a.key)).toEqual(["ashby", "aria-pressed"]);

    const genericDoc = makeDoc("careers.acme.com");
    expect(activeAdaptersFor(genericDoc as unknown as ParentNode).map(a => a.key)).toEqual(["aria-pressed"]);

    // Embedded Ashby form on a company domain detected via DOM markers
    const embedDoc = makeDoc("careers.acme.com");
    embedDoc.body.append(embedDoc.el("div", { "data-ashby-embed": "true", class: "ashby-application-form-root" }));
    expect(activeAdaptersFor(embedDoc as unknown as ParentNode).map(a => a.key)).toEqual(["ashby", "aria-pressed"]);
  });

  test("custom ATS adapter can be registered and used without modifying extract.ts or fill.ts", async () => {
    const customAdapter: ButtonGroupAdapter = {
      key: "custom-ats",
      matchesHost: h => h === "apply.custom-ats.example",
      findGroups: root => {
        const out = [];
        for (const g of Array.from(root.querySelectorAll<HTMLElement>("[data-custom-choice-group]"))) {
          const btns = Array.from(g.querySelectorAll<HTMLElement>("button[data-choice]"));
          if (btns.length >= 2) out.push({ group: g, buttons: btns, label: g.getAttribute("data-question") ?? "" });
        }
        return out;
      },
      isSelected: el => el.getAttribute("data-picked") === "1",
      isRequired: g => g.getAttribute("data-req") === "1",
      matchesClickTarget: el => el.closest?.("button[data-choice]") !== null,
    };

    const unregister = registerButtonGroupAdapter(customAdapter);
    try {
      expect(getButtonGroupAdapter("custom-ats")).toBe(customAdapter);
      const doc = makeDoc("apply.custom-ats.example");
      const b1 = doc.el("button", { type: "button", "data-choice": "y", "data-picked": "0" }, "Yes");
      const b2 = doc.el("button", { type: "button", "data-choice": "n", "data-picked": "0" }, "No");
      for (const b of [b1, b2]) {
        b.addEventListener("click", () => {
          b1.setAttribute("data-picked", b === b1 ? "1" : "0");
          b2.setAttribute("data-picked", b === b2 ? "1" : "0");
        });
      }
      const g = doc.el("div", { "data-custom-choice-group": "1", "data-question": "Open to hybrid?", "data-req": "1" }, b1, b2);
      doc.body.append(g);

      const refs = scanForm(doc as unknown as ParentNode).refs;
      expect(refs.length).toBe(1);
      const ref = refs[0]!;
      expect(ref.widget).toBe("button-group");
      expect(ref.adapterKey).toBe("custom-ats");
      expect(ref.info.kind).toBe("radio");
      expect(ref.info.required).toBe(true);
      expect(ref.info.options).toEqual(["Yes", "No"]);

      const outcome = await fillRef(ref, {
        answer: {
          key: "open to hybrid", labels: ["open to hybrid"], kind: "radio", value: ["Yes"],
          sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: new Date().toISOString(),
        },
        via: "label", score: 1, value: ["Yes"], review: false,
      });
      expect(outcome.filled).toBe(true);
      expect(b1.getAttribute("data-picked")).toBe("1");
      expect(readRefValue(ref)).toEqual(["Yes"]);
    } finally {
      unregister();
    }
    expect(getButtonGroupAdapter("custom-ats")).toBeUndefined();
  });
});

describe("Ashby adapter in isolation and end-to-end", () => {
  test("scans Ashby yes/no groups with CSS active classes, required state, and ignores non-form buttons", () => {
    const doc = makeDoc("jobs.ashbyhq.com");
    const form = doc.el("form", { class: "ashby-application-form-root" });
    doc.body.append(form);

    // Real Ashby yes/no questions
    addAshbyYesNo(doc, form, {
      id: "work-auth",
      question: "Are you legally authorized to work in the United States?",
      required: true,
      initial: "Yes",
    });
    addAshbyYesNo(doc, form, {
      id: "sponsorship",
      question: "Will you now or in the future require sponsorship?",
      required: true,
      initial: null,
    });

    // Non-form buttons that MUST NOT be matched
    const nav = doc.el("nav", {}, doc.el("button", { type: "button" }, "Jobs"), doc.el("button", { type: "button" }, "Culture"));
    const upload = doc.el(
      "div",
      { class: "ashby-application-form-field-entry" },
      doc.el("input", { type: "file" }),
      doc.el("button", { type: "button" }, "Upload Resume"),
      doc.el("button", { type: "button" }, "Autofill from Resume"),
    );
    const submitRow = doc.el(
      "div",
      { class: "ashby-application-form-submit-row" },
      doc.el("button", { type: "button" }, "Cancel"),
      doc.el("button", { type: "submit" }, "Submit Application"),
    );
    const modal = doc.el(
      "div",
      { role: "dialog" },
      doc.el("button", { type: "button", "data-close": "1" }, "×"),
      doc.el("button", { type: "button" }, "Close"),
    );
    doc.body.append(nav, upload, submitRow, modal);

    // Direct isolated adapter test
    const groups = ashbyAdapter.findGroups(doc as unknown as ParentNode);
    expect(groups.length).toBe(2);
    expect(groups[0]!.label).toBe("Are you legally authorized to work in the United States?");
    expect(ashbyAdapter.isRequired(groups[0]!.group)).toBe(true);
    expect(ashbyAdapter.isSelected(groups[0]!.buttons[0]!, groups[0]!.group)).toBe(true);
    expect(ashbyAdapter.isSelected(groups[0]!.buttons[1]!, groups[0]!.group)).toBe(false);
    expect(ashbyAdapter.isSelected(groups[1]!.buttons[0]!, groups[1]!.group)).toBe(false);

    // Excluded buttons check
    for (const btn of [...nav.querySelectorAll("button"), ...submitRow.querySelectorAll("button"), ...modal.querySelectorAll("button")]) {
      expect(ashbyAdapter.matchesClickTarget(btn as unknown as Element)).toBe(false);
    }

    // Full scanForm test
    const refs = scanForm(doc as unknown as ParentNode).refs.filter(r => r.widget === "button-group");
    expect(refs.length).toBe(2);
    expect(refs[0]!.adapterKey).toBe("ashby");
    expect(refs[0]!.info.kind).toBe("radio");
    expect(refs[0]!.info.value).toEqual(["Yes"]);
    expect(refs[0]!.info.required).toBe(true);
    expect(refs[1]!.info.value).toEqual([]);
    expect(refs[1]!.info.required).toBe(true);
  });

  test("fills Ashby yes/no button groups from bank and audits required empty groups", async () => {
    const doc = makeDoc("jobs.ashbyhq.com");
    const form = doc.el("form", { class: "ashby-application-form-root" });
    doc.body.append(form);

    const q1 = addAshbyYesNo(doc, form, {
      id: "relocate",
      question: "Are you willing to relocate?",
      required: true,
      initial: null,
    });
    const q2 = addAshbyYesNo(doc, form, {
      id: "clearance",
      question: "Do you hold an active security clearance?",
      required: true,
      initial: null,
    });

    const refs = scanForm(doc as unknown as ParentNode).refs;
    expect(refs.length).toBe(2);

    // Before fill: both required groups are flagged by auditForm
    const beforeAudit = auditForm(refs);
    expect(beforeAudit.isReadyToSubmit).toBe(false);
    expect(beforeAudit.missedCount).toBe(2);
    expect(beforeAudit.missed.every(m => m.reason === "empty_required")).toBe(true);

    // Build a bank with only the first answer saved
    const bank = mergeCapture(emptyBank(), [{
      kind: "radio",
      label: "Are you willing to relocate?",
      name: "relocate",
      autocomplete: "",
      automationId: "",
      options: ["Yes", "No"],
      required: true,
      value: ["No"],
    }], "jobs.ashbyhq.com", new Date()).bank;

    const outcomes = await fillAll(refs, bank, "jobs.ashbyhq.com");
    expect(outcomes.find(o => o.label === "Are you willing to relocate?")?.filled).toBe(true);
    expect(q1.buttons[1]!.getAttribute("class")).toContain("_active_y2cw4_58");
    expect(readRefValue(refs[0]!)).toEqual(["No"]);
    expect(hasValue(refs[0]!)).toBe(true);

    // After fill: only q2 remains empty_required
    const afterAudit = auditForm(refs);
    expect(afterAudit.missedCount).toBe(1);
    expect(afterAudit.missed[0]!.label).toBe("Do you hold an active security clearance?");
    expect(hasValue(refs[1]!)).toBe(false);
    expect(q2.buttons.every(b => !ashbyAdapter.isSelected(b as unknown as HTMLElement))).toBe(true);
  });

  test("tracker captures manual click on Ashby yes/no button group and flushes on submit", async () => {
    const doc = makeDoc("jobs.ashbyhq.com");
    const form = doc.el("form", { class: "ashby-application-form-root" });
    doc.body.append(form);

    // Add 3 fields so MIN_FORM_FIELDS (3) is met
    const nameIn = doc.el("input", { type: "text", name: "name", id: "name" });
    form.append(doc.el("label", { for: "name" }, "Full Name"), nameIn);
    const emailIn = doc.el("input", { type: "email", name: "email", id: "email" });
    form.append(doc.el("label", { for: "email" }, "Email"), emailIn);
    const q = addAshbyYesNo(doc, form, {
      id: "relocate",
      question: "Are you willing to relocate?",
      required: true,
      initial: null,
    });
    const submitBtn = doc.el("button", { type: "submit" }, "Submit Application");
    form.append(submitBtn);

    let sentFields: FieldInfo[] = [];
    const tracker = createTracker({
      doc: doc as unknown as Document,
      host: "jobs.ashbyhq.com",
      getBank: async () => emptyBank(),
      send: async fields => {
        sentFields = fields;
        return { stored: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0 };
      },
      isTrusted: ev => (ev as unknown as { trusted?: boolean }).trusted === true,
    });

    // User clicks "Yes" on Ashby button group
    userEvent(q.buttons[0]!, "pointerdown");
    userEvent(q.buttons[0]!, "click");
    // User clicks Submit Application
    userEvent(submitBtn, "click");
    await new Promise(r => setTimeout(r, 20));

    tracker.dispose();

    const captured = sentFields.find(f => f.label === "Are you willing to relocate?");
    expect(captured).toBeDefined();
    expect(captured!.kind).toBe("radio");
    expect(captured!.value).toEqual(["Yes"]);
  });

  test("Ashby active-class check does not false-positive on inactive/unselected classes", () => {
    const doc = makeDoc("jobs.ashbyhq.com");
    const inactive = doc.el("button", { type: "button", class: "_option_123 _inactive_123 unselected not-active" }, "No");
    const active = doc.el("button", { type: "button", class: "_option_123 _active_999" }, "Yes");
    expect(ashbyAdapter.isSelected(inactive as unknown as HTMLElement)).toBe(false);
    expect(ashbyAdapter.isSelected(active as unknown as HTMLElement)).toBe(true);
  });
});

describe("Generic aria-pressed fallback adapter & non-Ashby guardrails", () => {
  test("on non-Ashby sites, handles button[aria-pressed] groups and ignores plain non-ARIA buttons", async () => {
    const doc = makeDoc("careers.unknown-react-site.com");
    const form = doc.el("form");
    doc.body.append(form);

    // Standards-compliant aria-pressed button group
    const ariaGroup = addAriaPressedGroup(doc, form, {
      id: "work-mode",
      question: "Preferred work arrangement",
      required: true,
      initial: null,
      options: ["Remote", "Hybrid", "On-site"],
    });

    // Single standalone toggle button (must NOT be treated as a choice group)
    form.append(doc.el("div", {}, doc.el("button", { type: "button", "aria-pressed": "false" }, "Dark mode")));

    // Plain non-ARIA yes/no buttons on an unknown site (MUST NOT be touched)
    form.append(
      doc.el(
        "div",
        { class: "plain-buttons" },
        doc.el("label", {}, "Do you like cookies?"),
        doc.el("button", { type: "button" }, "Yes"),
        doc.el("button", { type: "button" }, "No"),
      ),
    );

    const refs = scanForm(doc as unknown as ParentNode).refs;
    expect(refs.length).toBe(1);
    const ref = refs[0]!;
    expect(ref.widget).toBe("button-group");
    expect(ref.adapterKey).toBe("aria-pressed");
    expect(ref.info.label).toBe("Preferred work arrangement");
    expect(ref.info.options).toEqual(["Remote", "Hybrid", "On-site"]);
    expect(ref.info.required).toBe(true);
    expect(ref.info.value).toEqual([]);

    // Fill via bank
    const bank = mergeCapture(emptyBank(), [{
      kind: "radio",
      label: "Preferred work arrangement",
      name: "work-mode",
      autocomplete: "",
      automationId: "",
      options: ["Remote", "Hybrid", "On-site"],
      required: true,
      value: ["Remote"],
    }], "careers.unknown-react-site.com", new Date()).bank;

    const outcomes = await fillAll(refs, bank, "careers.unknown-react-site.com");
    expect(outcomes[0]!.filled).toBe(true);
    expect(ariaGroup.buttons[0]!.getAttribute("aria-pressed")).toBe("true");
    expect(ariaGroup.buttons[1]!.getAttribute("aria-pressed")).toBe("false");
    expect(readRefValue(ref)).toEqual(["Remote"]);
    expect(auditForm(refs).isReadyToSubmit).toBe(true);
  });

  test("isExcludedButton rejects submit, reset, disabled, navigation, upload, and popup trigger buttons", () => {
    const doc = makeDoc("careers.acme.com");
    const submit = doc.el("button", { type: "submit" }, "Submit");
    const disabled = doc.el("button", { type: "button", disabled: "" }, "Yes");
    (disabled as unknown as { disabled: boolean }).disabled = true;
    const popup = doc.el("button", { type: "button", "aria-haspopup": "listbox" }, "Choose");
    const tab = doc.el("button", { type: "button", role: "tab" }, "Overview");
    const upload = doc.el("button", { type: "button" }, "Upload Resume");
    const normal = doc.el("button", { type: "button", "aria-pressed": "false" }, "Yes");
    doc.body.append(submit, disabled, popup, tab, upload, normal);

    expect(isExcludedButton(submit as unknown as HTMLElement)).toBe(true);
    expect(isExcludedButton(disabled as unknown as HTMLElement)).toBe(true);
    expect(isExcludedButton(popup as unknown as HTMLElement)).toBe(true);
    expect(isExcludedButton(tab as unknown as HTMLElement)).toBe(true);
    expect(isExcludedButton(upload as unknown as HTMLElement)).toBe(true);
    expect(isExcludedButton(normal as unknown as HTMLElement)).toBe(false);
  });

  test("ariaPressedAdapter.matchesClickTarget only matches buttons inside multi-button aria-pressed groups", () => {
    const doc = makeDoc("careers.acme.com");
    const group = addAriaPressedGroup(doc, doc.body, {
      id: "g1",
      question: "Authorized?",
      options: ["Yes", "No"],
    });
    const lone = doc.el("div", {}, doc.el("button", { type: "button", "aria-pressed": "false" }, "Mute"));
    const plain = doc.el("div", {}, doc.el("button", { type: "button" }, "Yes"), doc.el("button", { type: "button" }, "No"));
    doc.body.append(lone, plain);

    expect(ariaPressedAdapter.matchesClickTarget(group.buttons[0] as unknown as Element)).toBe(true);
    expect(ariaPressedAdapter.matchesClickTarget(lone.querySelector("button") as unknown as Element)).toBe(false);
    expect(ariaPressedAdapter.matchesClickTarget(plain.querySelector("button") as unknown as Element)).toBe(false);
  });
});

describe("Wire contract & Suggest integration for button-group", () => {
  test("fillreportwire validates reports with widget: 'button-group'", () => {
    const report = {
      v: 1,
      trigger: "fill",
      exit: "done",
      portal: "ashby",
      scan: { fields: 2, capped: false, nodesCapped: false, unread: 0 },
      filled: 1,
      rowsDropped: 0,
      rows: [{
        reason: "no_match",
        kind: "radio",
        widget: "button-group",
        cls: "standard",
        label: "Are you willing to relocate?",
        name: "relocate",
        automationId: "",
        autocomplete: "",
        required: true,
        options: 2,
      }],
    };
    const validated = validateFillReport(report);
    expect(validated).not.toBeNull();
    expect(validated!.rows[0]!.widget).toBe("button-group");
  });

  test("suggest.askableChoice includes unanswered standard button-group radio fields", () => {
    const doc = makeDoc("jobs.ashbyhq.com");
    const form = doc.el("form", { class: "ashby-application-form-root" });
    doc.body.append(form);
    addAshbyYesNo(doc, form, {
      id: "relocate",
      question: "Are you willing to relocate?",
      required: true,
      initial: null,
    });
    const [ref] = scanForm(doc as unknown as ParentNode).refs;
    expect(ref).toBeDefined();
    expect(askableChoice(ref!)).toEqual(["Yes", "No"]);

    // Already-answered button group is not asked again
    ref!.info.value = ["Yes"];
    expect(askableChoice(ref!)).toBeNull();
  });
});
