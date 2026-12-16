// The Workday date widget the date tests drive, on the fake DOM (test/wddom.ts). Shared by wddates-run.ts and by parity probes that run
// the same page against another copy of src. The markup is read from a saved live page, 2026-12-05 (values and counters synthetic);
// every event behaviour, the input's CSS and the naming variants other than "legend" are INFERRED shape, not read live (see each type).
import { FDocument, FElement, FInput, userEvent } from "./wddom";

/** How the widget takes a value. events: typing inserts and fires input (today's model). keys: the widget handles keydown itself
 * (preventDefault, sets .value from script, no input event: H2). inert: no key and no script's input event changes its state; a
 * person's (trusted) input event is taken and shown in the display box, as a person typing on the real page is (added with #648, whose
 * reads trust the display box over input.value). */
export type Behaviour = "events" | "keys" | "inert";
/** How the real input is laid out. visible; overlay: transparent (opacity 0) under/over the display box; offscreen: 0 px wide,
 * parked outside the viewport. The display box and the wrapper stay visible in all three (H1). */
export type Layout = "visible" | "overlay" | "offscreen";
/**
 * Where the group's accessible name points. The markup itself is read from a saved live page, 2026-12-05 (values and counters
 * synthetic): formField > fieldset > legend > label, then div > div holding the value announcement (a div before the wrapper, the
 * wrapper's only aria-labelledby target), the role=group wrapper, and a hidden helpText div.
 *   legend: the real page: the announcement is aria-hidden. That does not keep it out of a name read through aria-labelledby (the
 *     browser counts a hidden element it is pointed at, and extract's byIds reads its text too), so the group's own name is still the
 *     announcement and only the legend holds the question.
 *   announce: INFERRED (not seen): the same markup with the announcement not aria-hidden. Both read the same to extract; what sets the
 *     tenants the fill reports labelled "From" apart from those labelled "current value is MM/YYYY" is not known.
 *   both: INFERRED: the wrapper named by the legend's label and the (not hidden) announcement.
 *   none: INFERRED: the announcing markup with no legend at all.
 */
export type Naming = "legend" | "announce" | "both" | "none";

export interface DateWidget { field: FElement; wrapper: FElement; parts: FInput[]; displays: FElement[]; icon: FElement | null; roles: Array<"month" | "year">; ann: FElement; typed: string[] }
/** keysOnly: the keys widget takes digits but ignores Backspace (and, like every keys widget, the setter). yearIgnores: the year part of
 * a keys widget takes no key at all. yearResetsMonth: a keys widget clears its month when the year's last digit lands.
 * replacesMonthDisplay: the same, by putting a new month display node (showing its mask) in place of the old one, which keeps its
 * digits off the page. monthSetsYear: a keys widget sets its year to this whenever a month digit lands and the month reads 1-12 (a later part's write
 * moving a part already written). displayOnly: a keys widget updates displays[i].textContent while keeping p.value empty.
 * All INFERRED failure shapes for the write and put-back paths, not read live. */
export interface PageOpts { behaviour: Behaviour; layout: Layout; naming: Naming; counters: number[]; eduCounters: number[]; host: string; prefill?: Record<string, string>; keysOnly?: boolean; yearIgnores?: boolean; monthSetsYear?: string; noFieldset?: boolean; fullIgnores?: boolean; yearResetsMonth?: boolean; replacesMonthDisplay?: boolean; displayOnly?: boolean }
export interface Page { doc: FDocument; we: Array<{ from: DateWidget; to: DateWidget }>; edu: Array<{ from: DateWidget; to: DateWidget }>; next: FElement }

export const MASK: Record<"month" | "year", string> = { month: "MM", year: "YYYY" };
export const MAXLEN: Record<"month" | "year", number> = { month: 2, year: 4 };
let uid = 0;

/** The announcement as the real page words it: "current value is 6/2020" (month not padded), the mask where empty ("current value is YYYY"). */
export function announce(w: DateWidget, displayOnly = false): string {
  const parts = w.roles.map((r, i) => { const v = displayOnly ? held(r, w.typed[i]!) : w.parts[i]!.value; return v ? String(Number(v)) : MASK[r]; });
  return `current value is ${parts.join("/")}`;
}

/** What the real page shows and holds: the display box zero-pads the month ("06") while the input's value is unpadded ("6"). */
export function sync(w: DateWidget, doc: FDocument, displayOnly = false): void {
  w.roles.forEach((r, i) => {
    const v = displayOnly ? held(r, w.typed[i]!) : w.parts[i]!.value;
    w.displays[i]!.textContent = v === "" ? MASK[r] : r === "month" && /^\d+$/.test(v) ? v.padStart(2, "0") : v;
    w.parts[i]!.setAttribute("aria-valuetext", v === "" ? MASK[r] : v);
    if (v === "") w.parts[i]!.removeAttribute("aria-valuenow"); else w.parts[i]!.setAttribute("aria-valuenow", v);
  });
  w.ann.textContent = announce(w, displayOnly);
  void doc;
}

/** The value a part holds for typed digits: the month unpadded ("05" typed holds "5"), the year as typed. */
export const held = (role: "month" | "year", digits: string): string => digits === "" ? "" : role === "month" ? String(Number(digits)) : digits;

export function dateWidget(doc: FDocument, o: PageOpts, field: string, prefix: string, legend: string, roles: Array<"month" | "year">): DateWidget {
  const n = ++uid;
  const id = `${prefix}--${field}`;
  const ff = doc.el("div", { "data-automation-id": `formField-${field}`, "data-fkit-id": id });
  // noFieldset: the date's wrapper sits straight in its form field, with no fieldset and no legend (a shape INFERRED from fill-report
  // arithmetic for year-only Education dates, not read live).
  const set = o.noFieldset === true ? ff : doc.el("fieldset");
  const labelId = `label${n}`;
  // Real: a month+year date's label holds a span with the text and a hidden "*"; a year-only date's label holds the text directly.
  const labelBody = roles.length > 1 ? [doc.el("span", {}, legend, doc.el("abbr", { "aria-hidden": "true" }, "*"))] : [legend];
  if (o.naming !== "none" && o.noFieldset !== true) set.append(doc.el("legend", {}, doc.el("label", { id: labelId }, ...labelBody)));
  if (set !== ff) ff.append(set);
  const annId = `hiddenDateValueId-${id}`;
  const ann = doc.el("div", { id: annId, ...(o.naming === "legend" ? { "aria-hidden": "true" } : {}) }, "");
  const lb = o.naming === "both" ? `${labelId} ${annId}` : annId;
  const wrapper = doc.el("div", { id, "aria-labelledby": lb, role: "group", "data-automation-id": "dateInputWrapper" });
  const help = doc.el("div", { hidden: "", id: `helpText-${id}` }, "use right and left arrows to navigate spin buttons");
  set.append(doc.el("div", {}, doc.el("div", {}, ann, wrapper, help)));
  const inner = doc.el("div", { tabindex: "-1" });
  wrapper.append(inner);
  const parts: FInput[] = [], displays: FElement[] = [];
  roles.forEach((r, i) => {
    const Part = r === "month" ? "Month" : "Year";
    const seg = doc.el("div", { id: `${id}-dateSection${Part}` });
    const display = doc.el("div", { "aria-hidden": "true", id: `${id}-dateSection${Part}-display`, "data-automation-id": `dateSection${Part}-display` }, MASK[r]);
    // Real: no type attribute; the first part carries the helpText and tabindex 0, a month+year date's year has tabindex -1 (roving).
    const input = doc.el("input", {
      role: "spinbutton", ...(i === 0 ? { "aria-describedby": `helpText-${id}` } : {}), "aria-label": Part, "aria-valuemax": r === "month" ? "12" : "9999", "aria-valuemin": "1",
      "aria-valuetext": MASK[r], "aria-required": roles.length > 1 ? "true" : "false", id: `${id}-dateSection${Part}-input`, tabindex: i === 0 ? "0" : "-1", "data-automation-id": `dateSection${Part}-input`,
    }) as FInput;
    if (o.layout === "overlay") input.css.opacity = "0";
    if (o.layout === "offscreen") { input.box = { x: -10000, y: 10, w: 0, h: 24 }; input.css.position = "absolute"; }
    seg.append(display, input);
    if (i > 0) inner.append(doc.el("div", {}, "/"));
    inner.append(seg);
    parts.push(input); displays.push(display);
  });
  // Real: the calendar icon is inside the wrapper, after the parts, on month+year dates only.
  const icon = roles.includes("month") ? doc.el("div", { "aria-label": "Calendar", "aria-describedby": "", "data-automation-id": "dateIcon", role: "button", tabindex: "0" }) : null;
  if (icon) wrapper.append(icon);
  const typed = roles.map(() => "");
  const w: DateWidget = { field: ff, wrapper, parts, displays, icon, roles, ann, typed };
  // The widget's own handlers (the page's React code), on each part, bubble phase. All INFERRED (event behaviour was not saved).
  parts.forEach((p, i) => {
    const role = roles[i]!;
    if (o.behaviour === "keys" && !(o.yearIgnores === true && role === "year")) {
      p.addEventListener("keydown", e => {
        // Backspace deletes the last digit (a spinbutton segment's usual key; INFERRED for Workday, not read live).
        if (e.key === "Backspace" && o.keysOnly !== true) { e.preventDefault(); typed[i] = typed[i]!.slice(0, -1); if (o.displayOnly !== true) p.value = held(role, typed[i]!); sync(w, doc, o.displayOnly === true); return; }
        if (!/^\d$/.test(e.key ?? "")) return;
        e.preventDefault();
        // fullIgnores: a segment that already holds all its digits takes no more until cleared (INFERRED, not read live).
        if (o.fullIgnores === true && typed[i]!.length >= MAXLEN[role]) return;
        typed[i] = (typed[i]! + e.key).slice(-MAXLEN[role]);
        if (o.displayOnly !== true) p.value = held(role, typed[i]!); // from script: no input event follows
        const mi = roles.indexOf("month");
        const yi = roles.indexOf("year");
        if (o.monthSetsYear !== undefined && role === "month" && Number(typed[i]) >= 1 && Number(typed[i]) <= 12 && yi >= 0) { typed[yi] = o.monthSetsYear; if (o.displayOnly !== true) parts[yi]!.value = held("year", o.monthSetsYear); }
        if (o.yearResetsMonth === true && role === "year" && typed[i]!.length === MAXLEN.year && mi >= 0) { typed[mi] = ""; if (o.displayOnly !== true) parts[mi]!.value = held("month", ""); }
        if (o.replacesMonthDisplay === true && role === "year" && typed[i]!.length === MAXLEN.year && mi >= 0) {
          const old = displays[mi]!, parent = old.parentElement!;
          const fresh = doc.el("div", { "aria-hidden": "true", "data-automation-id": "dateSectionMonth-display" }, MASK.month);
          parent.childNodes = parent.childNodes.map(c => (c === old ? fresh : c));
          fresh.parentNode = parent;
          old.parentNode = null;
          displays[mi] = fresh;
          typed[mi] = ""; if (o.displayOnly !== true) parts[mi]!.value = held("month", "");
        }
        sync(w, doc, o.displayOnly === true);
      });
    }
    if (o.behaviour === "events") p.addEventListener("input", () => { typed[i] = p.value; sync(w, doc); });
    if (o.behaviour === "inert") p.addEventListener("input", e => { if (!e.trusted) return; typed[i] = p.value; sync(w, doc); });
  });
  // The calendar (H3, INFERRED): a trusted click on the icon opens a popup appended to the body, outside the field; a click on a day
  // sets every part from script, with no input event.
  icon?.addEventListener("click", e => {
    if (!e.trusted) return;
    const pop = doc.el("div", { "data-automation-id": "datePickerPopup", role: "dialog" });
    const day = doc.el("button", { "data-automation-id": "datePickerDay", type: "button" }, "15");
    day.addEventListener("click", () => {
      const iso = pop.getAttribute("data-test-pick") ?? "";
      const [y = "", m = ""] = iso.split("-");
      roles.forEach((r, k) => { typed[k] = r === "year" ? y : m; if (o.displayOnly !== true) parts[k]!.value = held(r, typed[k]!); });
      sync(w, doc, o.displayOnly === true);
      pop.remove();
    });
    pop.append(day);
    doc.body.append(pop);
  });
  const pre = o.prefill?.[id];
  if (pre) { const [y = "", m = ""] = pre.split("-"); roles.forEach((r, k) => { typed[k] = r === "year" ? y : m; if (o.displayOnly !== true) parts[k]!.value = held(r, typed[k]!); }); }
  sync(w, doc, o.displayOnly === true);
  return w;
}

export function section(doc: FDocument, name: string): FElement {
  const slug = name.replace(/\s+/g, "-");
  const g = doc.el("div", { role: "group", "aria-labelledby": `${slug}-section` }, doc.el("h3", { id: `${slug}-section` }, name));
  doc.body.append(g);
  g.append(doc.el("button", { "data-automation-id": "add-button", type: "button" }, "Add Another"));
  return g;
}

export function entry(doc: FDocument, sec: FElement, name: string, n: number): FElement {
  const slug = name.replace(/\s+/g, "-");
  const e = doc.el("div", { role: "group", "aria-labelledby": `${slug}-${n}-panel` }, doc.el("div", {}, doc.el("h4", { id: `${slug}-${n}-panel` }, `${name} ${n}`), doc.el("button", { type: "button" }, "Delete")));
  sec.append(e);
  return e;
}

export function page(o: PageOpts): Page {
  const doc = new FDocument();
  doc.defaultView.location.href = `https://${o.host}/en-US/careers/job/apply`;
  doc.defaultView.location.hostname = o.host;
  const weSec = section(doc, "Work Experience");
  // Real: the panel is numbered by position (Work-Experience-1-panel) while the field ids carry the page's own counter.
  const we = o.counters.map((c, i) => {
    const e = entry(doc, weSec, "Work Experience", i + 1);
    const from = dateWidget(doc, o, "startDate", `workExperience-${c}`, "From", ["month", "year"]);
    const to = dateWidget(doc, o, "endDate", `workExperience-${c}`, "To", ["month", "year"]);
    e.append(from.field, to.field);
    return { from, to };
  });
  const eduSec = section(doc, "Education");
  const edu = o.eduCounters.map((c, i) => {
    const e = entry(doc, eduSec, "Education", i + 1);
    const from = dateWidget(doc, o, "firstYearAttended", `education-${c}`, "From", ["year"]);
    const to = dateWidget(doc, o, "lastYearAttended", `education-${c}`, "To (Actual or Expected)", ["year"]);
    e.append(from.field, to.field);
    return { from, to };
  });
  const next = doc.el("button", { "data-automation-id": "pageFooterNextButton", type: "button" }, "Save and Continue");
  doc.body.append(next);
  return { doc, we, edu, next };
}

// --- a person ----------------------------------------------------------------------------------------

export function typeKey(doc: FDocument, el: FInput, ch: string): void {
  doc.activeElement = el;
  const kd = userEvent(el, "keydown", { key: ch });
  if (!kd.defaultPrevented) { el.value = el.value + ch; userEvent(el, "input", { inputType: "insertText", data: ch }); }
  userEvent(el, "keyup", { key: ch });
}

/** A person enters `iso` ("2019-05" or "2016") the way the mode says; `via` is what they click first. */
export function enter(doc: FDocument, w: DateWidget, iso: string, how: "type" | "calendar", layout: Layout): void {
  const [y = "", m = ""] = iso.split("-");
  // A year-only date has no calendar icon (real page): the person types its year.
  if (how === "calendar" && w.icon) {
    userEvent(w.icon, "pointerdown"); userEvent(w.icon, "mousedown"); userEvent(w.icon, "click");
    const pop = doc.querySelector("[data-automation-id=datePickerPopup]");
    pop?.setAttribute("data-test-pick", iso);
    const day = pop?.querySelector("[data-automation-id=datePickerDay]");
    if (day) { userEvent(day, "pointerdown"); userEvent(day, "mousedown"); userEvent(day, "click"); }
    return;
  }
  w.roles.forEach((r, i) => {
    const input = w.parts[i]!;
    // Over a hidden input the person clicks the display box they see; the widget then focuses the input.
    const target = layout === "visible" ? input : w.displays[i]!;
    userEvent(target, "pointerdown"); userEvent(target, "mousedown"); userEvent(target, "click");
    doc.activeElement = input;
    for (const ch of r === "year" ? y : m) typeKey(doc, input, ch);
    userEvent(input, "focusout");
  });
}
