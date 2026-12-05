// Non-Workday parity scenarios for wddates.test.ts: forms that are not Workday's, whose labels, capture and scan work must read
// exactly as on main (9bd44002). The expected values in wddates.test.ts were produced by running these same functions against
// main's extract.ts / tracker.ts (review copy, 2026-12-05); synthetic fields only. Imported by wddates-run.ts, which passes in
// the modules under test, so the same scenario can be run against any copy of src.
import type { FDocument, FEvent, FInput } from "./wddom";

type ScanForm = (root: ParentNode) => { refs: Array<{ widget: string; info: { kind: string; label: string; value: string[] }; parts?: string[] }> };
type Doc = InstanceType<typeof FDocument>;
type UserEvent = (target: Parameters<Doc["dispatch"]>[0], type: string, init?: { key?: string; inputType?: string; data?: string }) => InstanceType<typeof FEvent>;

const asRoot = (d: Doc): ParentNode => d as unknown as ParentNode;

/** Labels of forms that are not Workday's: the review's inputs and short numeric labels. */
export function nonWorkdayLabels(newDoc: () => Doc, scanForm: ScanForm): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  { // a generic split date whose parts are labelled only "MM" / "DD" / "YYYY" under a fieldset legend
    const doc = newDoc();
    doc.body.append(doc.el("fieldset", {}, doc.el("legend", {}, "Graduation date"),
      doc.el("label", { for: "a1" }, "MM"), doc.el("input", { id: "a1", type: "text", name: "q12_a" }),
      doc.el("label", { for: "a2" }, "DD"), doc.el("input", { id: "a2", type: "text", name: "q12_b" }),
      doc.el("label", { for: "a3" }, "YYYY"), doc.el("input", { id: "a3", type: "text", name: "q12_c" })));
    out.graduation = scanForm(asRoot(doc)).refs.map(r => `${r.widget}:${r.info.label}:${(r.parts ?? []).join("/")}`);
  }
  { // the same without a legend, in a .question container
    const doc = newDoc();
    doc.body.append(doc.el("div", { class: "question" }, doc.el("label", {}, "Start date"),
      doc.el("div", {}, doc.el("label", { for: "b1" }, "MM"), doc.el("input", { id: "b1", type: "text", name: "f_1" }),
        doc.el("label", { for: "b3" }, "YYYY"), doc.el("input", { id: "b3", type: "text", name: "f_2" }))));
    out.startNoLegend = scanForm(asRoot(doc)).refs.map(r => `${r.widget}:${r.info.label}:${(r.parts ?? []).join("/")}`);
  }
  { // single controls whose only label is short, numeric or date-like
    const doc = newDoc();
    const short = ["DD-214", "4.0", "2.5", "12", "1-10", "11-50", "2024-2025"];
    doc.body.append(
      doc.el("div", {}, doc.el("label", { for: "c1" }, "MM/DD/YYYY"), doc.el("input", { id: "c1", type: "text", name: "fld7" })),
      doc.el("div", {}, doc.el("label", { for: "c2" }, "2024"), doc.el("input", { id: "c2", type: "checkbox", name: "yr2024" })),
      doc.el("div", {}, doc.el("label", { for: "c3" }, "401(k)"), doc.el("input", { id: "c3", type: "text", name: "k" })),
      doc.el("div", {}, doc.el("input", { id: "c4", type: "text", "aria-label": "Notice period current value is", name: "np" })),
      doc.el("div", {}, doc.el("input", { id: "c5", type: "text", name: "dob", placeholder: "MM/DD/YYYY" })),
      doc.el("div", { class: "question" }, doc.el("label", { for: "c6" }, "What is the current value of your equity? (USD)"), doc.el("input", { id: "c6", type: "text" })),
      doc.el("div", { class: "question" }, doc.el("input", { id: "c7", type: "text", "aria-label": "Current value is required" })),
      doc.el("fieldset", {}, doc.el("legend", {}, "2025"), doc.el("input", { type: "radio", name: "g", id: "r1" }), doc.el("label", { for: "r1" }, "Yes"),
        doc.el("input", { type: "radio", name: "g", id: "r2" }), doc.el("label", { for: "r2" }, "No")),
      ...short.map((t, i) => doc.el("div", {}, doc.el("label", { for: `s${i}` }, t), doc.el("input", { id: `s${i}`, type: "text", name: `short_${i}` }))),
      ...short.map((t, i) => doc.el("div", {}, doc.el("input", { id: `al${i}`, type: "text", "aria-label": t, name: `al_${i}` }))),
    );
    out.single = scanForm(asRoot(doc)).refs.map(r => `${r.info.kind}:${r.info.label}`);
  }
  { // checkboxes labelled by ranges inside a question container
    const doc = newDoc();
    doc.body.append(doc.el("div", { class: "question" }, doc.el("label", {}, "Company size"),
      doc.el("label", { for: "k1" }, "1-10"), doc.el("input", { id: "k1", type: "checkbox", name: "size_a" }),
      doc.el("label", { for: "k2" }, "11-50"), doc.el("input", { id: "k2", type: "checkbox", name: "size_b" })));
    out.checks = scanForm(asRoot(doc)).refs.map(r => `${r.info.kind}:${r.info.label}`);
  }
  return out;
}

interface TrackerApi { dispose(): void }
type CreateTracker = (d: {
  doc: Document; host: string; getBank: () => Promise<unknown>; commitMs: number; isTrusted: (e: Event) => boolean;
  send: (fields: Array<{ label: string; value: string[] }>) => Promise<unknown>;
}) => TrackerApi;

/**
 * A form that is not Workday's, with a generic split date: the person types (keydown, input, keyup) into a name box and the date's
 * parts (whose year a page script then rewrites, followed by a trusted focusout), clicks into a dialog and a grid outside every
 * field, releases keys on rewritten fields and on an option no field owns, then submits. What is sent and how many times the page is queried
 * (doc.querySelectorAll, which every scan starts with) must be main's.
 */
export async function nonWorkdayCapture(newDoc: () => Doc, createTracker: CreateTracker, emptyBank: () => unknown, userEvent: UserEvent): Promise<{ sent: string[]; queries: number }> {
  const doc = newDoc();
  doc.defaultView.location.href = "https://jobs.example.test/apply";
  doc.defaultView.location.hostname = "jobs.example.test";
  const form = doc.el("form", {},
    doc.el("div", {}, doc.el("label", { for: "n1" }, "Preferred name"), doc.el("input", { id: "n1", type: "text", name: "pname" })),
    doc.el("div", {}, doc.el("label", { for: "n2" }, "City"), doc.el("input", { id: "n2", type: "text", name: "city" })),
    doc.el("fieldset", {}, doc.el("legend", {}, "Graduation date"),
      doc.el("label", { for: "g1" }, "MM"), doc.el("input", { id: "g1", type: "text", name: "grad_m" }),
      doc.el("label", { for: "g2" }, "DD"), doc.el("input", { id: "g2", type: "text", name: "grad_d" }),
      doc.el("label", { for: "g3" }, "YYYY"), doc.el("input", { id: "g3", type: "text", name: "grad_y" })));
  const dialog = doc.el("div", { role: "dialog" }, doc.el("button", { type: "button" }, "15"));
  const grid = doc.el("div", { role: "grid" }, doc.el("div", { role: "gridcell" }, "16"));
  // A list no field owns: an option in it is field-like (tracker FIELDISH) but never indexed.
  const list = doc.el("div", { role: "listbox" }, doc.el("div", { role: "option", tabindex: "0" }, "Remote"));
  // The same with an id, which no combobox names: a lookup for its owner would search the whole page (tracker popupOwner).
  const namedList = doc.el("div", { role: "listbox", id: "lb-hybrid" }, doc.el("div", { role: "option", tabindex: "0" }, "Hybrid"));
  // An option in no listbox at all: no field holds it, so any lookup for it would rescan the page.
  const looseOption = doc.el("div", { role: "option", tabindex: "0" }, "Onsite");
  doc.body.append(form, dialog, grid, list, namedList, looseOption);
  let queries = 0;
  const qsa = doc.querySelectorAll.bind(doc);
  doc.querySelectorAll = (sel: string) => { queries++; return qsa(sel); };
  const sent: string[] = [];
  const t = createTracker({
    doc: doc as unknown as Document, host: "jobs.example.test", getBank: async () => emptyBank(), commitMs: 10,
    isTrusted: (e: Event) => (e as unknown as { trusted?: boolean }).trusted === true,
    send: async fields => { for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}`); return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) }; },
  });
  const type = (el: InstanceType<typeof FInput>, text: string): void => {
    userEvent(el, "pointerdown"); userEvent(el, "click"); doc.activeElement = el;
    for (const ch of text) {
      const kd = userEvent(el, "keydown", { key: ch });
      if (!kd.defaultPrevented) { el.value = el.value + ch; userEvent(el, "input", { inputType: "insertText", data: ch }); }
      userEvent(el, "keyup", { key: ch });
    }
    userEvent(el, "focusout");
  };
  const byId = (id: string): InstanceType<typeof FInput> => doc.getElementById(id) as InstanceType<typeof FInput>;
  type(byId("n1"), "Sam");
  type(byId("g1"), "06"); type(byId("g2"), "15"); type(byId("g3"), "2016");
  // The page's own script rewrites the year, then focus leaves it again (a trusted focusout): main keeps what the person typed.
  byId("g3").value = "1999";
  userEvent(byId("g3"), "focusout");
  // Let the commit the typing scheduled run first, so a click below that schedules its own read shows up in the count.
  await new Promise(r => setTimeout(r, 100));
  for (const target of [dialog.querySelector("button")!, grid.querySelector("[role=gridcell]")!]) { userEvent(target, "pointerdown"); userEvent(target, "mousedown"); userEvent(target, "click"); }
  // Keys released outside Workday dates: on a box and a date part a script rewrote (main has no keyup listener, so neither
  // rewrite is taken as typed), and a bare keyup (Tab released) on the unowned option (main does no lookup for it).
  byId("n1").value = "Bob";
  userEvent(byId("n1"), "keyup", { key: "Tab" });
  byId("g1").value = "07";
  userEvent(byId("g1"), "keyup", { key: "Tab" });
  userEvent(list.querySelector("[role=option]")!, "keyup", { key: "Tab" });
  // The same on the named list's option and on the loose one: main does no lookup for either.
  userEvent(namedList.querySelector("[role=option]")!, "keyup", { key: "Tab" });
  userEvent(looseOption, "keyup", { key: "Tab" });
  await new Promise(r => setTimeout(r, 200));
  userEvent(form, "submit");
  await new Promise(r => setTimeout(r, 60));
  t.dispose();
  return { sent: sent.sort(), queries };
}
