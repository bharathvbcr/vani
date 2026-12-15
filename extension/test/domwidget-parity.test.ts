// Parity tests for the unified composed-tree and widget visibility adapter layer:
// 1. Composed-tree helpers (parentOf, composedContains, sharedContainer with strict depth cap).
// 2. Shared custom listbox trigger descriptor ([role=button][aria-haspopup=listbox]).
// 3. Capture (strict: true) vs Fill (strict: false) visibility agreement on visibility:hidden choices.
// 4. Cross-shadow split date and split phone merging (mergeSplits / phonePair).
// 5. Wrapped file inputs inside visually hidden wrappers vs hard-inactive / hidden containers.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  CANDIDATE_SELECTOR,
  LISTBOX_TRIGGER_DESCRIPTOR,
  composedContains,
  isComboTrigger,
  isListboxValueButton,
  parentOf,
  sharedContainer,
} from "../src/domwidget";
import { scanForm } from "../src/extract";
import { hasHardInactiveAncestor, hasHiddenOrDisabledAncestor, uploadSeen, uploadWidget } from "../src/wdupload";
import { FDocument, FElement, type FNode, installGlobals, restoreGlobals } from "./wddom";

beforeAll(() => { installGlobals(); });
afterAll(() => { restoreGlobals(); });

/** Minimal open ShadowRoot for wddom.ts tests (nodeType 11, host, querySelectorAll, getElementById). */
class FShadowRoot {
  nodeType = 11;
  childNodes: FNode[] = [];
  constructor(public host: FElement) {}
  get ownerDocument(): FDocument { return this.host.ownerDocument; }
  get children(): FElement[] { return this.childNodes.filter((n): n is FElement => n instanceof FElement); }
  append(...kids: FElement[]): void {
    for (const k of kids) {
      k.parentNode = null;
      setShadowRoot(k, this);
      this.childNodes.push(k);
    }
  }
  querySelectorAll(sel: string): FElement[] {
    const out: FElement[] = [];
    for (const c of this.children) {
      if (c.matches(sel)) out.push(c);
      out.push(...c.querySelectorAll(sel));
    }
    return out;
  }
  getElementById(id: string): FElement | null {
    return this.querySelectorAll("[id]").find(e => e.getAttribute("id") === id) ?? null;
  }
}

function setShadowRoot(el: FElement, sr: FShadowRoot): void {
  Object.defineProperty(el, "getRootNode", { value: () => sr, configurable: true });
  Object.defineProperty(el, "isConnected", { get: () => sr.host.isConnected, configurable: true });
  for (const c of el.children) setShadowRoot(c, sr);
}

function attachShadow(host: FElement, ...kids: FElement[]): FShadowRoot {
  const sr = new FShadowRoot(host);
  (host as unknown as { shadowRoot: FShadowRoot }).shadowRoot = sr;
  sr.append(...kids);
  return sr;
}

describe("domwidget composed-tree helpers", () => {
  test("parentOf and composedContains traverse across open and nested shadow roots", () => {
    const doc = new FDocument();
    const outer = doc.el("div", { id: "outer" });
    const hostA = doc.el("x-outer");
    const hostB = doc.el("x-inner");
    const leaf = doc.el("input", { type: "text" });
    const innerWrap = doc.el("div", {}, leaf);
    attachShadow(hostB, innerWrap);
    attachShadow(hostA, hostB);
    outer.append(hostA);
    doc.body.append(outer);

    expect(parentOf(leaf as unknown as Element)).toBe(innerWrap as unknown as HTMLElement);
    expect(parentOf(innerWrap as unknown as Element)).toBe(hostB as unknown as HTMLElement);
    expect(parentOf(hostB as unknown as Element)).toBe(hostA as unknown as HTMLElement);
    expect(parentOf(hostA as unknown as Element)).toBe(outer as unknown as HTMLElement);

    expect(composedContains(outer as unknown as Element, leaf as unknown as Element)).toBe(true);
    expect(composedContains(hostA as unknown as Element, leaf as unknown as Element)).toBe(true);
    expect(composedContains(leaf as unknown as Element, leaf as unknown as Element)).toBe(true);
    expect(composedContains(leaf as unknown as Element, outer as unknown as Element)).toBe(false);
  });

  test("sharedContainer finds cross-shadow containers within depth cap and rejects distant nodes", () => {
    const doc = new FDocument();
    const row = doc.el("div", { class: "date-row" });
    const hostM = doc.el("x-month");
    const hostY = doc.el("x-year");
    const monthInput = doc.el("input", { type: "text" });
    const yearInput = doc.el("input", { type: "text" });
    attachShadow(hostM, doc.el("div", {}, monthInput));
    attachShadow(hostY, doc.el("div", {}, yearInput));
    row.append(hostM, hostY);
    doc.body.append(row);

    // Depth from each input to row is 3 (input -> div -> host -> row), within default maxDepth=4.
    expect(sharedContainer(monthInput as unknown as Element, yearInput as unknown as Element)).toBe(row as unknown as HTMLElement);
    // Stricter depth cap rejects the same pair.
    expect(sharedContainer(monthInput as unknown as Element, yearInput as unknown as Element, 3)).toBeNull();

    // Distant controls separated by 4+ wrapper levels never share a container at default depth.
    const deepA = doc.el("input", { type: "text" });
    const deepB = doc.el("input", { type: "text" });
    const wrapA = doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, deepA))));
    const wrapB = doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, deepB))));
    const form = doc.el("form", {}, wrapA, wrapB);
    doc.body.append(form);
    expect(sharedContainer(deepA as unknown as Element, deepB as unknown as Element)).toBeNull();
  });

  test("sharedContainer bounds only a's side: a part nested deep inside a's nearby row still pairs", () => {
    const doc = new FDocument();
    const near = doc.el("input", { type: "text" });
    const deep = doc.el("input", { type: "text" });
    const row = doc.el("div", { class: "date-row" }, near, doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, deep)))));
    doc.body.append(row);
    expect(sharedContainer(near as unknown as Element, deep as unknown as Element)).toBe(row as unknown as HTMLElement);
  });
});

describe("custom ARIA listbox button trigger descriptor", () => {
  test("CANDIDATE_SELECTOR, isComboTrigger, and isListboxValueButton agree on [role=button][aria-haspopup=listbox]", () => {
    const doc = new FDocument();
    const divBtn = doc.el("div", { role: "button", "aria-haspopup": "listbox", tabindex: "0" }, "United States");
    const nativeBtn = doc.el("button", { type: "button", "aria-haspopup": "listbox" }, "California");
    const plainRoleBtn = doc.el("div", { role: "button", tabindex: "0" }, "Submit");
    const combo = doc.el("div", { role: "combobox" });

    expect(LISTBOX_TRIGGER_DESCRIPTOR.haspopupRoles).toContain("button");
    expect(CANDIDATE_SELECTOR).toContain("[role=button][aria-haspopup=listbox]");

    expect(divBtn.matches(CANDIDATE_SELECTOR)).toBe(true);
    expect(isComboTrigger(divBtn as unknown as Element)).toBe(true);
    expect(isListboxValueButton(divBtn as unknown as Element)).toBe(true);

    expect(nativeBtn.matches(CANDIDATE_SELECTOR)).toBe(true);
    expect(isComboTrigger(nativeBtn as unknown as Element)).toBe(true);
    expect(isListboxValueButton(nativeBtn as unknown as Element)).toBe(true);

    expect(isComboTrigger(combo as unknown as Element)).toBe(true);
    expect(isListboxValueButton(combo as unknown as Element)).toBe(false);

    expect(isComboTrigger(plainRoleBtn as unknown as Element)).toBe(false);
    expect(isListboxValueButton(plainRoleBtn as unknown as Element)).toBe(false);
  });

  test("scanForm extracts [role=button][aria-haspopup=listbox] as combobox and strips button values from labels", () => {
    const doc = new FDocument();
    const lb1 = doc.el("span", { id: "q-country" }, "Country of residence");
    const trig1 = doc.el("div", {
      id: "country-btn",
      role: "button",
      "aria-haspopup": "listbox",
      "aria-labelledby": "q-country country-btn",
      tabindex: "0",
    }, "United States");
    const trig2 = doc.el("div", {
      id: "visa-btn",
      role: "button",
      "aria-haspopup": "listbox",
      "aria-label": "Work Authorization Select One Required",
      tabindex: "0",
    }, "Select One");
    doc.body.append(doc.el("div", { class: "field" }, lb1, trig1), doc.el("div", { class: "field" }, trig2));

    for (const strict of [false, true]) {
      const refs = scanForm(doc as unknown as Document, { strict }).refs;
      expect(refs.length).toBe(2);
      expect(refs[0]!.widget).toBe("combobox");
      expect(refs[0]!.info.kind).toBe("select");
      expect(refs[0]!.info.label).toBe("Country of residence");
      expect(refs[0]!.info.value).toEqual(["United States"]);

      expect(refs[1]!.widget).toBe("combobox");
      expect(refs[1]!.info.label).toBe("Work Authorization");
      expect(refs[1]!.info.value).toEqual([]);
    }
  });
});

describe("Capture vs Fill visibility parity on visibility:hidden choices", () => {
  test("strict and non-strict scans both accept visibility:hidden radios/checkboxes with visible labels and reject hidden-label ones", () => {
    const doc = new FDocument();

    // Visible-label visibility:hidden radio group
    const fsVis = doc.el("fieldset", {}, doc.el("legend", {}, "Need sponsorship?"));
    const rYes = doc.el("input", { type: "radio", name: "spons", id: "spons-yes" });
    rYes.css.visibility = "hidden";
    const lYes = doc.el("label", { for: "spons-yes" }, "Yes");
    const rNo = doc.el("input", { type: "radio", name: "spons", id: "spons-no" });
    rNo.css.visibility = "hidden";
    const lNo = doc.el("label", { for: "spons-no" }, "No");
    fsVis.append(lYes, rYes, lNo, rNo);

    // Visible-label visibility:hidden checkbox
    const cbVis = doc.el("input", { type: "checkbox", id: "agree-vis" });
    cbVis.css.visibility = "hidden";
    const lCbVis = doc.el("label", { for: "agree-vis" }, "I agree to terms");

    // Hidden-label visibility:hidden radio and checkbox (must be rejected in BOTH modes)
    const fsHid = doc.el("fieldset", {}, doc.el("legend", {}, "Hidden group"));
    const rHid = doc.el("input", { type: "radio", name: "hid", id: "hid-yes" });
    rHid.css.visibility = "hidden";
    const lRHid = doc.el("label", { for: "hid-yes" }, "Yes");
    lRHid.css.visibility = "hidden";
    fsHid.append(lRHid, rHid);

    const cbHid = doc.el("input", { type: "checkbox", id: "agree-hid" });
    cbHid.css.display = "none";
    const lCbHid = doc.el("label", { for: "agree-hid" }, "Hidden consent");
    lCbHid.css.visibility = "hidden";

    // Hidden text input with visible label (must still be rejected in BOTH modes)
    const txtHid = doc.el("input", { type: "text", id: "ghost-text" });
    txtHid.css.visibility = "hidden";
    const lTxt = doc.el("label", { for: "ghost-text" }, "Ghost text");

    doc.body.append(fsVis, lCbVis, cbVis, fsHid, lCbHid, cbHid, lTxt, txtHid);

    const fillRefs = scanForm(doc as unknown as Document, { strict: false }).refs;
    const capRefs = scanForm(doc as unknown as Document, { strict: true }).refs;

    expect(fillRefs.map(r => r.info.label)).toEqual(["Need sponsorship?", "I agree to terms"]);
    expect(capRefs.map(r => r.info.label)).toEqual(["Need sponsorship?", "I agree to terms"]);
    expect(fillRefs[0]!.info.options).toEqual(["Yes", "No"]);
    expect(capRefs[0]!.info.options).toEqual(["Yes", "No"]);
  });
});

describe("cross-shadow split date and split phone merging", () => {
  test("mergeSplits merges adjacent date parts across open shadow roots and finds light-DOM legend", () => {
    const doc = new FDocument();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Start date"));
    const row = doc.el("div", { class: "date-parts" });

    const monthHost = doc.el("x-date-month");
    const monthInput = doc.el("input", { type: "text", "aria-label": "Month", placeholder: "MM" });
    (monthInput as unknown as { value: string }).value = "05";
    attachShadow(monthHost, doc.el("div", {}, monthInput));

    const yearHost = doc.el("x-date-year");
    const yearInput = doc.el("input", { type: "text", "aria-label": "Year", placeholder: "YYYY" });
    (yearInput as unknown as { value: string }).value = "2024";
    attachShadow(yearHost, doc.el("div", {}, yearInput));

    row.append(monthHost, yearHost);
    fs.append(row);
    doc.body.append(fs);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.widget).toBe("split-date");
    expect(refs[0]!.parts).toEqual(["month", "year"]);
    expect(refs[0]!.info.label).toBe("Start date");
    expect(refs[0]!.info.value).toEqual(["2024-05"]);
  });

  test("phonePair merges country code and phone number across open shadow roots", () => {
    const doc = new FDocument();
    const row = doc.el("div", { class: "field phone-row" });

    const codeHost = doc.el("x-phone-code");
    const codeInput = doc.el("input", { type: "text", "aria-label": "Country code", autocomplete: "tel-country-code" });
    (codeInput as unknown as { value: string }).value = "+1";
    attachShadow(codeHost, doc.el("div", {}, codeInput));

    const numHost = doc.el("x-phone-number");
    const numInput = doc.el("input", { type: "tel", "aria-label": "Phone number" });
    (numInput as unknown as { value: string }).value = "555-0100";
    attachShadow(numHost, doc.el("div", {}, numInput));

    row.append(codeHost, numHost);
    doc.body.append(row);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.widget).toBe("split-phone");
    expect(refs[0]!.parts).toEqual(["code", "number"]);
    expect(refs[0]!.info.value).toEqual(["+1 555-0100"]);
  });

  test("distant cross-shadow date parts past the depth cap do not merge into a false split field", () => {
    const doc = new FDocument();
    const hostA = doc.el("x-a");
    const monthInput = doc.el("input", { type: "text", "aria-label": "Month" });
    attachShadow(hostA, doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, monthInput))));

    const hostB = doc.el("x-b");
    const yearInput = doc.el("input", { type: "text", "aria-label": "Year" });
    attachShadow(hostB, doc.el("div", {}, doc.el("div", {}, doc.el("div", {}, yearInput))));

    doc.body.append(doc.el("section", {}, hostA), doc.el("section", {}, hostB));

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(2);
    expect(refs.every(r => r.widget === "native")).toBe(true);
  });
});

describe("wrapped file inputs vs hard-inactive and hidden containers", () => {
  test("uploadWidget and scanForm accept a file input inside its own visually hidden wrapper beside a visible trigger", () => {
    for (const hide of [
      (w: FElement) => { w.css.display = "none"; },
      (w: FElement) => { w.css.visibility = "hidden"; },
      (w: FElement) => { w.setAttribute("hidden", ""); w.css.display = "none"; },
      (w: FElement) => { w.setAttribute("aria-hidden", "true"); },
      (w: FElement) => { w.css.opacity = "0"; },
    ]) {
      const doc = new FDocument();
      const group = doc.el("div", { role: "group", "aria-label": "Resume/CV" });
      const btn = doc.el("button", { type: "button" }, "Upload Resume");
      const hiddenWrap = doc.el("div", { class: "hidden-file-wrap" });
      hide(hiddenWrap);
      const inp = doc.el("input", { type: "file" });
      hiddenWrap.append(inp);
      group.append(btn, hiddenWrap);
      doc.body.append(group);

      expect(hasHardInactiveAncestor(inp as unknown as Element)).toBe(false);
      expect(hasHiddenOrDisabledAncestor(inp as unknown as Element)).toBe(true);
      expect(uploadWidget(inp as unknown as Element)).toBe(group as unknown as HTMLElement);
      expect(uploadSeen(inp as unknown as Element)).toBe(true);

      const refs = scanForm(doc as unknown as Document).refs;
      expect(refs.length).toBe(1);
      expect(refs[0]!.info.kind).toBe("file");
      expect(refs[0]!.info.label).toBe("Resume/CV");
    }
  });

  test("uploadWidget and scanForm still reject hidden modals, inactive tabs, inert subtrees, aria-disabled, and disabled fieldsets", () => {
    const cases: Array<{ name: string; build: (doc: FDocument) => FElement }> = [
      {
        name: "hidden modal wrapping both trigger and input",
        build: doc => {
          const modal = doc.el("div", { class: "modal" });
          modal.css.display = "none";
          const inp = doc.el("input", { type: "file" });
          modal.append(doc.el("button", { type: "button" }, "Upload Resume"), inp);
          doc.body.append(modal);
          return inp;
        },
      },
      {
        name: "inactive tabpanel with hidden attribute",
        build: doc => {
          const tab = doc.el("div", { role: "tabpanel", hidden: "" });
          tab.css.display = "none";
          const inp = doc.el("input", { type: "file" });
          tab.append(doc.el("button", { type: "button" }, "Upload Resume"), inp);
          doc.body.append(tab);
          return inp;
        },
      },
      {
        name: "inert wrapper even beside a visible trigger",
        build: doc => {
          const group = doc.el("div", { role: "group", "aria-label": "Resume" });
          const inertWrap = doc.el("div", { inert: "" });
          const inp = doc.el("input", { type: "file" });
          inertWrap.append(inp);
          group.append(doc.el("button", { type: "button" }, "Upload Resume"), inertWrap);
          doc.body.append(group);
          return inp;
        },
      },
      {
        name: "aria-disabled wrapper even beside a visible trigger",
        build: doc => {
          const group = doc.el("div", { role: "group", "aria-label": "Resume" });
          const disWrap = doc.el("div", { "aria-disabled": "true" });
          const inp = doc.el("input", { type: "file" });
          disWrap.append(inp);
          group.append(doc.el("button", { type: "button" }, "Upload Resume"), disWrap);
          doc.body.append(group);
          return inp;
        },
      },
      {
        name: "disabled fieldset wrapping file input",
        build: doc => {
          const fs = doc.el("fieldset", { disabled: "" });
          const inp = doc.el("input", { type: "file" });
          fs.append(doc.el("button", { type: "button" }, "Upload Resume"), inp);
          doc.body.append(fs);
          return inp;
        },
      },
    ];

    for (const tc of cases) {
      const doc = new FDocument();
      const inp = tc.build(doc);
      expect(uploadWidget(inp as unknown as Element), tc.name).toBeNull();
      expect(scanForm(doc as unknown as Document).refs.length, tc.name).toBe(0);
    }
  });
});
