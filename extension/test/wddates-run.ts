// Helper for wddates.test.ts (not collected: no .test.). Run as its own bun process because it installs DOM globals
// (wddom.installGlobals). Real extract.scanForm, tracker.createTracker, bank.mergeCapture, match.matchField and fill.fillRef run
// against Workday-shaped date widgets on the fake DOM (test/wddom.ts). Prints one JSON line of observations; the test asserts.
//
// The widget (test/wdpage.ts) is the markup read from a saved live page, 2026-12-05, values and counters synthetic:
// formField-startDate > fieldset > legend > label, then div > div holding the aria-hidden value announcement
// (div#hiddenDateValueId-<prefix>, "current value is 6/2020", the wrapper's only aria-labelledby target), the role=group
// dateInputWrapper (Month and Year role=spinbutton inputs with no type, the month held unpadded "6" under a display box showing
// "06", the year input roving tabindex -1, the dateIcon inside the wrapper on month+year dates only), and a hidden helpText div.
// Education dates are year-only (formField-firstYearAttended / lastYearAttended), label text straight in the label, no icon.
// Still INFERRED, not read live, each labelled where it is modelled: the announcing tenants of the fill reports (the same markup with
// the announcement not aria-hidden), the no-fieldset year-only shape, one wrapper per part, the input's CSS (overlay, offscreen),
// and every event behaviour. How a person's typing reaches the page (trusted input events, or keydown handled by the widget with no
// input event) and whether the calendar popup sets the value without one are the open hypotheses H1-H3: each has its own mode below.
import { FDocument, FElement, FEvent, FInput, installGlobals, userEvent } from "./wddom";
import { enter, held, page, sync, typeKey } from "./wdpage";
import type { Behaviour, DateWidget, Layout, Page, PageOpts } from "./wdpage";

installGlobals();
const { scanForm, readRefValue, visibleForCapture } = await import("../src/extract");
const { createTracker, flushNotice } = await import("../src/tracker");
const { mergeCapture } = await import("../src/bank");
const { matchField } = await import("../src/match");
const { fillRef, fillAll, beginFill, undoFill } = await import("../src/fill");
const { evaluateWrites } = await import("../src/readback");
const { withoutAnnouncement, dateGroupText } = await import("../src/extract");
const { nonWorkdayLabels, nonWorkdayCapture } = await import("./wdparity");
const { emptyBank } = await import("../src/types");
type FieldInfo = import("../src/types").FieldInfo;
type Bank = import("../src/types").Bank;
// --- capture ---------------------------------------------------------------------------------------

interface Sent { label: string; kind: string; value: string[]; automationId: string; pageFilled?: boolean }
interface CaptureRun { sent: Sent[]; incomplete: number | null; bank: Bank }

const DATES = { we: [["2019-05", "2021-06"], ["2016-01", "2019-04"]], edu: [["2012", "2016"]] } as const;

/** How the step ends: the person's Save and Continue click, a route change the page makes, or the page going away. */
type Trigger = "next" | "route" | "pagehide";

async function capture(o: PageOpts, act: (p: Page) => void, trigger: Trigger = "next", settleMs = 30): Promise<CaptureRun> {
  const p = page(o);
  const sent: Sent[] = [];
  let incomplete: number | null = null;
  let bank = emptyBank();
  const t = createTracker({
    doc: p.doc as unknown as Document, host: o.host, getBank: async () => bank, commitMs: 10,
    isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
    send: async (fields: FieldInfo[]) => {
      for (const f of fields) sent.push({ label: f.label, kind: f.kind, value: f.value, automationId: f.automationId, ...(f.pageFilled === true ? { pageFilled: true } : {}) });
      bank = mergeCapture(bank, fields, o.host, new Date("2026-12-05T12:00:00Z")).bank;
      return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
    },
    onResult: r => { const n = (r as { incompleteDates?: unknown }).incompleteDates; incomplete = typeof n === "number" ? n : null; },
  });
  act(p);
  await new Promise(r => setTimeout(r, settleMs));
  if (trigger === "next") { userEvent(p.next, "pointerdown"); userEvent(p.next, "mousedown"); userEvent(p.next, "click"); }
  else if (trigger === "route") { p.doc.defaultView.location.href += "/step2"; p.doc.defaultView.run(new FEvent("popstate"), "bubble"); }
  else p.doc.defaultView.run(new FEvent("pagehide"), "bubble");
  await new Promise(r => setTimeout(r, 60));
  t.dispose();
  return { sent, incomplete, bank };
}

const A_HOST = "acme.wd5.myworkdayjobs.com";
const B_HOST = "globex.wd1.myworkdayjobs.com";
const base = (over: Partial<PageOpts>): PageOpts => ({ behaviour: "events", layout: "visible", naming: "legend", counters: [10, 11], eduCounters: [4], host: A_HOST, ...over });
const enterAll = (how: "type" | "calendar", layout: Layout) => (p: Page): void => {
  p.we.forEach((e, i) => { enter(p.doc, e.from, DATES.we[i]![0], how, layout); enter(p.doc, e.to, DATES.we[i]![1], how, layout); });
  p.edu.forEach((e, i) => { enter(p.doc, e.from, DATES.edu[i]![0], how, layout); enter(p.doc, e.to, DATES.edu[i]![1], how, layout); });
};

const out: Record<string, unknown> = {};
// A value the page filled itself and the person moved on with is sent for review only: it ends in "|page" (FieldInfo.pageFilled).
const view = (r: CaptureRun) => ({ sent: r.sent.map(s => `${s.label}|${s.kind}|${s.value.join(",")}|${s.automationId}${s.pageFilled === true ? "|page" : ""}`).sort(), incomplete: r.incomplete });

// A: one row per hypothesis.
out.plain = view(await capture(base({}), enterAll("type", "visible")));
out.h1Overlay = view(await capture(base({ layout: "overlay" }), enterAll("type", "overlay")));
out.h1Offscreen = view(await capture(base({ layout: "offscreen" }), enterAll("type", "offscreen")));
out.h2Keys = view(await capture(base({ behaviour: "keys" }), enterAll("type", "visible")));
out.h2KeysOffscreen = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), enterAll("type", "offscreen")));
out.h3Calendar = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), enterAll("calendar", "offscreen")));
// The other triggers: a route change and pagehide read nothing from the page, so the date must already be held. A calendar pick
// is re-read 150 ms after the click on the day (tracker onClick), so the trigger here waits past that.
for (const trigger of ["route", "pagehide"] as const) {
  out[`h2Keys_${trigger}`] = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), enterAll("type", "offscreen"), trigger));
  out[`h3Calendar_${trigger}`] = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), p => { enterAll("calendar", "offscreen")(p); }, trigger, 250));
}
// The capture of an announcing tenant (the label must not carry the typed value).
out.announceKeys = view(await capture(base({ behaviour: "keys", layout: "offscreen", naming: "announce" }), enterAll("type", "offscreen")));
// Learned for review only (|page), never as the person's: dates the resume parser put there (no interaction), the same with the person
// tabbing through them, and a script's values (owner's decision 2026-12-08: learn page-filled values).
const PREFILL = { "workExperience-10--startDate": "2018-02", "workExperience-10--endDate": "2020-03", "education-4--firstYearAttended": "2011" };
out.prefilledUntouched = view(await capture(base({ behaviour: "keys", layout: "offscreen", prefill: PREFILL }), () => undefined));
out.prefilledTabbed = view(await capture(base({ behaviour: "keys", layout: "offscreen", prefill: PREFILL }), p => {
  for (const w of [p.we[0]!.from, p.we[0]!.to, p.edu[0]!.from]) for (const part of w.parts) { p.doc.activeElement = part; userEvent(part, "keydown", { key: "Tab" }); userEvent(part, "keyup", { key: "Tab" }); userEvent(part, "focusout"); }
}));
out.prefilledEdited = view(await capture(base({ behaviour: "keys", layout: "offscreen", prefill: PREFILL }), p => {
  const w = p.we[0]!.from; // the person retypes the month only: 02 -> 07
  userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "click"); p.doc.activeElement = w.parts[0]!;
  typeKey(p.doc, w.parts[0]!, "0"); typeKey(p.doc, w.parts[0]!, "7"); userEvent(w.parts[0]!, "focusout");
}));
// A whole, valid date (05/2019) written with a script's events; the control writes the same date the same way with trusted events, so
// the only difference between the two runs is the events' trust.
const scriptDate = (trusted: boolean) => (p: Page): void => {
  const w = p.we[0]!.from;
  w.parts.forEach((part, i) => {
    const role = w.roles[i]!;
    const ev = (t: string): void => { if (trusted) userEvent(part, t); else part.dispatchEvent(new FEvent(t, { bubbles: true })); };
    ev("keydown");
    part.value = held(role, role === "year" ? "2019" : "05");
    sync(w, p.doc);
    for (const t of ["input", "change", "focusout"]) ev(t);
  });
};
out.scriptOnly = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), scriptDate(false)));
out.scriptTrusted = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), scriptDate(true)));
// Incomplete: the month typed, the year left empty.
out.incomplete = view(await capture(base({ behaviour: "keys", layout: "offscreen" }), p => {
  const w = p.we[0]!.from;
  userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "click"); p.doc.activeElement = w.parts[0]!;
  typeKey(p.doc, w.parts[0]!, "0"); typeKey(p.doc, w.parts[0]!, "5"); userEvent(w.parts[0]!, "focusout");
}));

// --- B: labels ---------------------------------------------------------------------------------------

const dateLabels = (o: PageOpts, fill?: boolean): string[] => {
  const p = page(o);
  if (fill) { p.we.forEach(e => { for (const w of [e.from, e.to]) { w.parts[0]!.value = held("month", "06"); if (w.parts[1]) w.parts[1].value = "2026"; sync(w, p.doc); } }); p.edu.forEach(e => { for (const w of [e.from, e.to]) { w.parts[0]!.value = "2014"; sync(w, p.doc); } }); }
  return scanForm(p.doc as unknown as ParentNode).refs.filter(r => r.widget === "split-date").map(r => `${r.info.label}|${r.info.automationId}`);
};
out.labels = {
  legend: dateLabels(base({})),
  legendFilled: dateLabels(base({}), true),
  announceEmpty: dateLabels(base({ naming: "announce" })),
  announceFilled: dateLabels(base({ naming: "announce" }), true),
  both: dateLabels(base({ naming: "both" })),
  bothFilled: dateLabels(base({ naming: "both" }), true),
  none: dateLabels(base({ naming: "none" })),
  noneFilled: dateLabels(base({ naming: "none" }), true),
};
// Not Workday: a question that uses the same words keeps its wording; a format hint or a bare mask is not a label.
{
  const doc = new FDocument();
  const q = doc.el("div", { class: "question" }, doc.el("label", { for: "eq" }, "What is the current value of your equity? (USD)"), doc.el("input", { id: "eq", type: "text" }));
  const cv = doc.el("div", { class: "question" }, doc.el("input", { id: "cv", type: "text", "aria-label": "Current value is required" }));
  const mask = doc.el("div", {}, doc.el("input", { id: "dob", type: "text", name: "dob", placeholder: "MM/DD/YYYY" }));
  const dupA = doc.el("span", { id: "dup" }, "Start date"), dupB = doc.el("span", { id: "dup" }, "current value is 05/2020");
  const dup = doc.el("div", {}, dupA, dupB, doc.el("input", { id: "d2", type: "text", "aria-labelledby": "dup" }));
  const emptyLb = doc.el("div", { class: "field" }, doc.el("label", {}, "Preferred name"), doc.el("input", { id: "e1", type: "text", "aria-labelledby": "" }));
  const ann = doc.el("div", {}, doc.el("span", { id: "ann-only" }, "current value is 05/2020"), doc.el("input", { id: "a1", type: "text", name: "graduation_note", "aria-labelledby": "ann-only" }));
  // A split date whose parts have no label of their own: each part reads the legend as its label, and the date keeps it.
  const dob = doc.el("fieldset", {}, doc.el("legend", {}, "Date of birth"), doc.el("input", { type: "text", name: "dob_month" }), doc.el("input", { type: "text", name: "dob_year" }));
  doc.body.append(q, cv, mask, dup, emptyLb, ann, dob);
  out.otherLabels = scanForm(doc as unknown as ParentNode).refs.map(r => r.info.label);
}

// The visibility exception is the date's: a hidden Workday part counts only while its wrapper is on the page, and a hidden
// input that is not a Workday date part gets nothing from sitting in one.
{
  const p = page(base({ layout: "offscreen" }));
  const part = p.we[0]!.from.parts[0]!;
  const shown = visibleForCapture(part as unknown as HTMLElement);
  p.we[0]!.from.wrapper.css.opacity = "0";
  const wrapperHidden = visibleForCapture(part as unknown as HTMLElement);
  const other = p.doc.el("input", { type: "text", id: "stray" }) as FInput;
  other.box = { x: -10000, y: 10, w: 0, h: 24 };
  p.we[0]!.to.wrapper.append(other);
  out.visibility = { shown, wrapperHidden, notAPart: visibleForCapture(other as unknown as HTMLElement) };
}

// --- C: the write ------------------------------------------------------------------------------------

async function fillOneDate(behaviour: Behaviour, value: string, noDisplay = false, prefill?: string): Promise<Record<string, unknown>> {
  // The legend tenant, so this checks the write alone (D fills the announcing tenant).
  const p = page(base({ behaviour, layout: "offscreen", naming: "legend", counters: [3], eduCounters: [], host: B_HOST, ...(prefill ? { prefill: { "workExperience-3--startDate": prefill } } : {}) }));
  // dom.html's older Workday model: the automation ids, no display box. The write and its check are then today's.
  if (noDisplay) for (const e of p.we) for (const w of [e.from, e.to]) for (const d of w.displays) d.remove();
  const ref = scanForm(p.doc as unknown as ParentNode).refs.find(r => r.widget === "split-date" && r.info.automationId === "formField-startDate")!;
  const bank = emptyBank();
  bank.answers["work experience from"] = { key: "work experience from", labels: ["Work Experience From"], kind: "date", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
  const m = matchField(ref.info, bank, B_HOST, Date.parse("2026-12-05T00:00:00Z"), null);
  if (!m) return { matched: false, label: ref.info.label };
  beginFill();
  const res = await fillRef(ref, m, { host: B_HOST, ...(prefill ? { overwrite: true } : {}) });
  const w = p.we[0]!.from;
  return { matched: true, filled: res.filled, reason: res.reason ?? "", values: w.parts.map(x => x.value), displays: w.displays.map(d => d.textContent), writes: w.parts.map(x => x.writes.length), read: readRefValue(ref) };
}
out.fill = {
  events: await fillOneDate("events", "2019-05"), keys: await fillOneDate("keys", "2019-05"), inert: await fillOneDate("inert", "2019-05"),
  noDisplayInert: await fillOneDate("inert", "2019-05", true),
  // Overwrite on a date that already shows digits: typing changes nothing in this widget, so the setter still runs.
  overwriteEvents: await fillOneDate("events", "2019-05", false, "2018-03"),
};

/**
 * Fill with the tracker attached, as on a live page: Fill's own focus moves (trusted focusout in a browser) must not make its
 * values the person's. The tracker's bank is empty, so anything it holds goes out at the route change. Then, on the widget
 * that took nothing, the person types the date by hand: that is captured.
 */
async function fillWithTracker(behaviour: Behaviour): Promise<Record<string, string[]>> {
  // An Education entry too: a page with fewer than MIN_FORM_FIELDS questions is not a form, and is never flushed on its own.
  const p = page(base({ behaviour, layout: "offscreen", naming: "legend", counters: [3], eduCounters: [5], host: B_HOST }));
  const sent: string[] = [];
  const t = createTracker({
    doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 10,
    isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
    send: async (fields: FieldInfo[]) => {
      for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
      return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
    },
  });
  const bank = emptyBank();
  for (const [key, v] of [["work experience from", "2019-05"], ["work experience to", "2021-06"]] as const) {
    bank.answers[key] = { key, labels: [], kind: "date", value: [v], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
  }
  beginFill();
  for (const r of scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date")) {
    const m = matchField(r.info, bank, B_HOST, Date.parse("2026-12-05T00:00:00Z"), null);
    if (m) await fillRef(r, m, { host: B_HOST });
  }
  p.doc.defaultView.location.href += "/step2"; p.doc.defaultView.run(new FEvent("popstate"), "bubble");
  await new Promise(r => setTimeout(r, 60));
  const afterFill = [...sent];
  const shownAfterFill = p.we[0]!.from.displays.map(d => d.textContent).join("/");
  enter(p.doc, p.we[0]!.from, "2017-09", "type", "offscreen");
  await new Promise(r => setTimeout(r, 30));
  userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
  await new Promise(r => setTimeout(r, 60));
  t.dispose();
  return { afterFill, afterHand: sent.slice(afterFill.length), shownAfterFill: [shownAfterFill] };
}
out.fillTracked = { keys: await fillWithTracker("keys"), inert: await fillWithTracker("inert") };

// --- D: end to end: capture on tenant A (legend labels), Fill on tenant B (announcing labels, other counters) ------------

{
  const a = await capture(base({ behaviour: "keys", layout: "offscreen", naming: "legend", counters: [10, 11], eduCounters: [4] }), enterAll("type", "offscreen"));
  const pb = page(base({ behaviour: "keys", layout: "offscreen", naming: "announce", counters: [37, 38], eduCounters: [21], host: B_HOST }));
  const refs = scanForm(pb.doc as unknown as ParentNode).refs.filter(r => r.widget === "split-date");
  beginFill();
  const rows: string[] = [];
  for (const r of refs) {
    const m = matchField(r.info, a.bank, B_HOST, Date.parse("2026-12-05T00:00:00Z"), null);
    const res = m ? await fillRef(r, m, { host: B_HOST }) : null;
    rows.push(`${r.info.label}|${m?.answer.key ?? "-"}|${res?.filled === true ? "filled" : res?.reason ?? "no match"}|${readRefValue(r).join(",")}`);
  }
  out.e2e = { captured: view(a).sent, rows };
}

// --- Review findings, each as a scenario -----------------------------------------------

// Forms that are not Workday's read as on main (wdparity.ts; the expected values come from main's code).
out.parity = { labels: nonWorkdayLabels(() => new FDocument(), scanForm), capture: await nonWorkdayCapture(() => new FDocument(), createTracker as never, emptyBank, userEvent) };

// The two readings of page text: any question's (anchored, date or mask only) and a split date's own group name (cut at the words).
const WORDINGS = [
  "Work Experience current value is MM/YYYY", "Work Experience current value is 6/2026", "Work Experience current value is June 2026",
  "Work Experience current value is 6/2026 Required", "Work Experience current value is 5/", "From current value is 06/15/2026",
  "What is the current value of your equity? (USD)", "Current value is required", "Notice period current value is",
  "MM/YYYY", "2014", "DD-214", "4.0", "1-10", "Q3", "Required",
];
out.phrases = WORDINGS.map(s => [s, withoutAnnouncement(s), dateGroupText(s)]);
// The four announcement wordings the date widget is known to say, bare (the aria-hidden div's own text, read from a saved live page,
// 2026-12-05, plus the empty month+year wording from the fill reports), and after a section or legend name.
// A split date whose question uses the words "current value is" before its subject: the date's name is cut at the words, but its
// sensitivity is read from the whole question, so a date of birth stays secret. Synthetic generic markup.
{
  const { classify } = await import("../src/classify");
  const rows: string[] = [];
  for (const legend of ["If the current value is wrong, enter your date of birth", "Date of birth", "Graduation date"]) {
    const doc = new FDocument();
    doc.body.append(doc.el("fieldset", {}, doc.el("legend", {}, legend),
      doc.el("label", { for: "a" }, "MM"), doc.el("input", { id: "a", type: "text", name: "q_a" }),
      doc.el("label", { for: "b" }, "DD"), doc.el("input", { id: "b", type: "text", name: "q_b" }),
      doc.el("label", { for: "c" }, "YYYY"), doc.el("input", { id: "c", type: "text", name: "q_c" })));
    const r = scanForm(doc as unknown as ParentNode).refs.find(x => x.widget === "split-date");
    rows.push(r ? `${r.info.label}|${classify(r.info)}` : "none");
  }
  out.dobDate = rows;
  // The other direction: the name found by the cut (the legend, "Date of birth") is secret, while the whole text of an inner group,
  // which the cut skips, reads as self-ID. The stricter one wins: still secret.
  const doc = new FDocument();
  doc.body.append(doc.el("fieldset", {}, doc.el("legend", {}, "Date of birth"),
    doc.el("div", { role: "group", "aria-label": "current value is voluntary self identification" },
      doc.el("label", { for: "a" }, "MM"), doc.el("input", { id: "a", type: "text", name: "q_a" }),
      doc.el("label", { for: "b" }, "DD"), doc.el("input", { id: "b", type: "text", name: "q_b" }),
      doc.el("label", { for: "c" }, "YYYY"), doc.el("input", { id: "c", type: "text", name: "q_c" }))));
  const inner = scanForm(doc as unknown as ParentNode).refs.find(x => x.widget === "split-date");
  const { withoutAnnouncement: wa } = await import("../src/extract");
  out.dobInner = { found: inner ? `${inner.info.label}|${classify(inner.info)}` : "none", wholeReads: classify({ kind: "date", label: wa("current value is voluntary self identification"), name: "", autocomplete: "" }) };
}
const REAL_WORDINGS = ["current value is 6/2020", "current value is 12/2020", "current value is YYYY", "current value is MM/YYYY"];
out.realPhrases = REAL_WORDINGS.flatMap(s => [s, `Work Experience ${s}`, `From ${s}`]).map(s => [s, withoutAnnouncement(s), dateGroupText(s)]);

const mk = (o: Partial<PageOpts>): PageOpts => base({ behaviour: "keys", layout: "offscreen", naming: "legend", counters: [3], eduCounters: [5], host: B_HOST, ...o });
function bankWith(): Bank {
  const bank = emptyBank();
  for (const [key, v] of [["work experience from", "2019-05"], ["work experience to", "2021-06"]] as const) {
    bank.answers[key] = { key, labels: [], kind: "date", value: [v], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
  }
  return bank;
}
function attribution(p: Page, sent: string[], commitMs = 10) {
  return createTracker({
    doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs,
    isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
    send: async (fields: FieldInfo[]) => {
      for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
      return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
    },
  });
}

// Item 4: the person clicks the empty From date (no typing), presses Fill, and the step ends by each trigger. Fill's value must never
// go out as the person's.
const touchFirst: Record<string, string[]> = {};
/** What the From date's boxes showed once Fill was done, per run: the proof Fill wrote the date the attribution is about. */
const touchFirstShown: Record<string, string> = {};
for (const via of ["fillAll", "fillRef"] as const) {
  for (const trigger of ["next", "route", "pagehide", "submit"] as const) {
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const w = p.we[0]!.from;
    userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
    p.doc.activeElement = w.parts[0]!;
    await new Promise(r => setTimeout(r, 30));
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    beginFill();
    if (via === "fillAll") await fillAll(refs, bankWith(), B_HOST, { host: B_HOST });
    else for (const r of refs) { const m = matchField(r.info, bankWith(), B_HOST, Date.parse("2026-12-05T00:00:00Z"), null); if (m) await fillRef(r, m, { host: B_HOST }); }
    touchFirstShown[`${via}_${trigger}`] = w.displays.map(d => d.textContent).join("/");
    if (trigger === "next") { userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); }
    else if (trigger === "route") { p.doc.defaultView.location.href += "/step2"; p.doc.defaultView.run(new FEvent("popstate"), "bubble"); }
    else if (trigger === "pagehide") p.doc.defaultView.run(new FEvent("pagehide"), "bubble");
    else { const form = p.doc.el("form"); p.doc.body.append(form); userEvent(form, "submit"); }
    await new Promise(r => setTimeout(r, 80));
    touchFirst[`${via}_${trigger}`] = [...sent];
    t.dispose();
  }
}
out.touchFirst = touchFirst;
out.touchFirstShown = touchFirstShown;

/** Fill the first From date of a fresh page; then the parts and the boxes. */
async function fillFirst(o: Partial<PageOpts>, overwrite = false, arm?: (w: DateWidget) => void): Promise<{ p: Page; res: Record<string, unknown>; values: string[]; displays: string[] }> {
  const p = page(mk({ counters: [3], eduCounters: [], ...o }));
  const w = p.we[0]!.from;
  arm?.(w);
  const ref = scanForm(p.doc as unknown as ParentNode).refs.find(r => r.widget === "split-date" && r.info.automationId === "formField-startDate")!;
  const m = matchField(ref.info, bankWith(), B_HOST, Date.parse("2026-12-05T00:00:00Z"), null)!;
  beginFill();
  const res = await fillRef(ref, m, { host: B_HOST, ...(overwrite ? { overwrite: true } : {}) });
  return { p, res: { filled: res.filled, reason: res.reason ?? "", detail: res.detail ?? "" }, values: w.parts.map(x => x.value), displays: w.displays.map(d => d.textContent) };
}
/** The browser's own pagehide as the page goes (trusted): a page script's dispatch of one is not. */
function browserHide(p: Page): void { const e = new FEvent("pagehide"); e.trusted = true; p.doc.defaultView.run(e, "bubble"); }
/** The fake document a widget lives in. */
const r0doc = (w: DateWidget): FDocument => w.parts[0]!.ownerDocument as unknown as FDocument;
const shown = (p: Page): { values: string[]; displays: string[] } => ({ values: p.we[0]!.from.parts.map(x => x.value), displays: p.we[0]!.from.displays.map(d => d.textContent) });

// Item 5a: the month takes keys, the year takes nothing: not filled, and the month is put back through its keys.
{ const r = await fillFirst({ yearIgnores: true }); out.lostRestore = { res: r.res, values: r.values, displays: r.displays }; }
// The same with a month that cannot be cleared (no Backspace, no setter): not filled, and the box still shows it; never "as it was".
{ const r = await fillFirst({ yearIgnores: true, keysOnly: true }); out.lostStuck = { res: r.res, values: r.values, displays: r.displays }; }
// Item 5b: Undo on the keystroke model is judged by the boxes.
{
  const r = await fillFirst({});
  const rep = await undoFill();
  out.undoKeys = { res: r.res, afterFill: { values: r.values, displays: r.displays }, rep, afterUndo: shown(r.p) };
}
{
  const r = await fillFirst({ keysOnly: true });
  const rep = await undoFill();
  out.undoStuck = { res: r.res, afterFill: { values: r.values, displays: r.displays }, rep, afterUndo: shown(r.p) };
}
{ // Overwrite on the keystroke model: 03/2018 becomes 05/2019, and Undo puts 03/2018 back.
  const r = await fillFirst({ prefill: { "workExperience-3--startDate": "2018-03" } }, true);
  const rep = await undoFill();
  out.overwriteKeys = { res: r.res, afterFill: { values: r.values, displays: r.displays }, rep, afterUndo: shown(r.p) };
}
{ // Overwrite where a full segment ignores digits until cleared: the write clears it first, never stacking digits.
  const r = await fillFirst({ prefill: { "workExperience-3--startDate": "2018-03" }, fullIgnores: true }, true);
  const rep = await undoFill();
  out.overwriteFull = { res: r.res, afterFill: { values: r.values, displays: r.displays }, rep, afterUndo: shown(r.p) };
}
// The boxes show 03/2018 while the inputs read "": the date holds a value. Without Overwrite it is left alone (has_value);
// with Overwrite it is replaced as before.
for (const overwrite of [false, true]) {
  const r = await fillFirst({}, overwrite, w => { w.displays[0]!.textContent = "03"; w.displays[1]!.textContent = "2018"; });
  (out.shownOnly ??= {} as Record<string, unknown>);
  (out.shownOnly as Record<string, unknown>)[overwrite ? "overwrite" : "plain"] = { res: r.res, values: r.values, displays: r.displays };
}
// Item 7: the year part is re-rendered away while Fill writes the month (the page's keydown handler removes it).
{
  const r = await fillFirst({}, false, w => {
    w.parts[0]!.addEventListener("keydown", () => { w.parts[1]!.parentElement?.remove(); });
  });
  out.detached = { res: r.res, monthValue: r.values[0], monthDisplay: r.displays[0], yearConnected: r.p.we[0]!.from.parts[1]!.isConnected };
}

// Item 4 for Undo: the person clicks the empty From date, Fill writes it, Undo puts it back (its own focus moves), then the step
// ends. keysOnly: the put-back cannot clear the widget, so the date stays Fill's value. Nothing may go out as the person's, and no
// half date may be counted as theirs.
const touchUndo: Record<string, { sent: string[]; incomplete: number | null }> = {};
for (const stuck of [false, true]) {
  for (const trigger of ["next", "route", "pagehide", "submit"] as const) {
    const p = page(mk({ ...(stuck ? { keysOnly: true } : {}) }));
    const sent: string[] = [];
    let incomplete: number | null = null;
    const t = createTracker({
      doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 10,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[]) => {
        for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
      onResult: r => { incomplete = r.incompleteDates; },
    });
    const w = p.we[0]!.from;
    userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
    p.doc.activeElement = w.parts[0]!;
    await new Promise(r => setTimeout(r, 30));
    beginFill();
    await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date"), bankWith(), B_HOST, { host: B_HOST });
    await undoFill();
    if (trigger === "next") { userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); }
    else if (trigger === "route") { p.doc.defaultView.location.href += "/step2"; p.doc.defaultView.run(new FEvent("popstate"), "bubble"); }
    else if (trigger === "pagehide") p.doc.defaultView.run(new FEvent("pagehide"), "bubble");
    else { const form = p.doc.el("form"); p.doc.body.append(form); userEvent(form, "submit"); }
    await new Promise(r => setTimeout(r, 80));
    touchUndo[`${stuck ? "stuck" : "keys"}_${trigger}`] = { sent: [...sent], incomplete };
    t.dispose();
  }
}
out.touchUndo = touchUndo;


// Year-only Education dates on a tenant with no fieldset around the date: the wrapper alone, its accessible name a value
// announcement. INFERRED shape, not read live.
{
  const NOFS = (o: Partial<PageOpts>): PageOpts => base({ behaviour: "keys", layout: "offscreen", naming: "none", noFieldset: true, counters: [3], eduCounters: [5, 6], host: B_HOST, ...o });
  const refsOf = (p: Page) => scanForm(p.doc as unknown as ParentNode).refs.filter(r => r.widget === "split-date");
  const labels = refsOf(page(NOFS({}))).map(r => `${r.info.label}|${r.info.kind}|${r.info.automationId}`);
  // A bank holding only the answers the old scan made of these boxes: the bare "year" text questions.
  const oldBank = emptyBank();
  for (const [i, key] of ["year", "year vani section 2", "year vani section 3", "year vani section 4"].entries()) {
    oldBank.answers[key] = { key, labels: [], kind: "text", value: [String(2010 + i)], sensitivity: "standard", signatures: [`myworkdayjobs.com|dateSectionYear-input[@${i + 1}]`], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
  }
  const po = page(NOFS({}));
  const all = scanForm(po.doc as unknown as ParentNode).refs;
  beginFill();
  const oldRows = await fillAll(all, oldBank, B_HOST, { host: B_HOST });
  const oldBankFill = { filled: oldRows.filter(x => x.filled).length, eduValues: po.edu.flatMap(e => [e.from, e.to]).map(w => w.parts[0]!.value) };
  // Entered by hand on the fieldset tenant (two Education entries), filled on the no-fieldset tenant (other counters).
  const a = await capture(base({ behaviour: "keys", layout: "offscreen", naming: "legend", counters: [10], eduCounters: [4, 7] }), p => {
    enter(p.doc, p.we[0]!.from, "2019-05", "type", "offscreen"); enter(p.doc, p.we[0]!.to, "2021-06", "type", "offscreen");
    enter(p.doc, p.edu[0]!.from, "2012", "type", "offscreen"); enter(p.doc, p.edu[0]!.to, "2016", "type", "offscreen");
    enter(p.doc, p.edu[1]!.from, "2017", "type", "offscreen"); enter(p.doc, p.edu[1]!.to, "2019", "type", "offscreen");
  });
  const pb = page(NOFS({ counters: [37], eduCounters: [21, 22] }));
  beginFill();
  const rows: string[] = [];
  for (const r of refsOf(pb)) {
    const m = matchField(r.info, a.bank, B_HOST, Date.parse("2026-12-05T00:00:00Z"), null);
    const res = m ? await fillRef(r, m, { host: B_HOST }) : null;
    rows.push(`${r.info.label}|${res?.filled === true ? "filled" : res?.reason ?? "no match"}|${readRefValue(r).join(",")}`);
  }
  const shownB = { we: [pb.we[0]!.from, pb.we[0]!.to].map(w => w.displays.map(d => d.textContent).join("/")), edu: pb.edu.flatMap(e => [e.from, e.to]).map(w => w.displays[0]!.textContent) };
  // A lone year box that is not a Workday date part stays a question.
  const pq = page(NOFS({ counters: [3], eduCounters: [] }));
  const stray = pq.doc.el("div", { "data-automation-id": "formField-graduationYear" }, pq.doc.el("label", { for: "gy" }, "Year"), pq.doc.el("input", { type: "text", id: "gy", "aria-label": "Year" }));
  pq.doc.body.append(stray);
  const strayRef = scanForm(pq.doc as unknown as ParentNode).refs.find(r => r.els[0]?.getAttribute("id") === "gy");
  // The other direction: typed by hand on the no-fieldset tenant (the tracker's capture of a lone year), filled on the fieldset tenant.
  const c = await capture(NOFS({ counters: [10], eduCounters: [4, 7], host: A_HOST }), p => {
    enter(p.doc, p.edu[0]!.from, "2012", "type", "offscreen"); enter(p.doc, p.edu[0]!.to, "2016", "type", "offscreen");
    enter(p.doc, p.edu[1]!.from, "2017", "type", "offscreen"); enter(p.doc, p.edu[1]!.to, "2019", "type", "offscreen");
  });
  const pf = page(base({ behaviour: "keys", layout: "offscreen", naming: "legend", counters: [], eduCounters: [21, 22], host: B_HOST }));
  beginFill();
  const back: string[] = [];
  for (const r of refsOf(pf)) {
    const m = matchField(r.info, c.bank, B_HOST, Date.parse("2026-12-05T00:00:00Z"), null);
    const res = m ? await fillRef(r, m, { host: B_HOST }) : null;
    back.push(`${r.info.label}|${res?.filled === true ? "filled" : res?.reason ?? "no match"}|${readRefValue(r).join(",")}`);
  }
  out.noFieldset = { labels, oldBankFill, captured: view(a).sent, rows, shownB, stray: strayRef ? `${strayRef.info.label}|${strayRef.info.kind}|${strayRef.widget ?? ""}` : "none",
    capturedNoFs: view(c).sent, incompleteNoFs: c.incomplete, back };
}

// The person clicks an empty date (no typing), then a Fill or Undo pass lasts longer than the tracker's commitMs, so
// its delayed read lands while the pass is still writing. Ended by each trigger, nothing Fill wrote may go out as the person's; an
// edit the person makes after the pass is theirs.
async function endStep(p: Page, trigger: "next" | "route" | "pagehide" | "submit"): Promise<void> {
  if (trigger === "next") { userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); }
  else if (trigger === "route") { p.doc.defaultView.location.href += "/step2"; p.doc.defaultView.run(new FEvent("popstate"), "bubble"); }
  else if (trigger === "pagehide") p.doc.defaultView.run(new FEvent("pagehide"), "bubble");
  else { const form = p.doc.el("form"); p.doc.body.append(form); userEvent(form, "submit"); }
  await new Promise(r => setTimeout(r, 80));
}
const heldPass: Record<string, { sent: string[]; passMs: number; commitMs: number; from: string; inWindow: boolean }> = {};
for (const mode of ["fill", "undo", "editAfter"] as const) {
  for (const trigger of ["next", "route", "pagehide", "submit"] as const) {
    // Fill is held 400 ms against the default-like 250 ms; Undo has no hold, so its read is made due 1 ms after the click.
    const commitMs = mode === "undo" ? 1 : 250;
    const p = page(mk(mode === "undo" ? { prefill: { "workExperience-3--startDate": "2017-01" } } : {}));
    const sent: string[] = [];
    const t = attribution(p, sent, commitMs);
    const w = p.we[0]!.from;
    userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
    p.doc.activeElement = w.parts[0]!;
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    beginFill();
    let t0 = performance.now();
    let window_ = false;
    if (mode === "undo") {
      // Overwrite then Undo: Undo puts the year back first, so mid-pass the date reads the old year with Fill's month (2017-05), a
      // whole date neither Fill wrote nor the person entered. The step ends inside that window, before Undo's later reads.
      await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, overwrite: true });
      userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
      t0 = performance.now();
      const mixed = (): boolean => w.parts[0]!.value === "5" && w.parts[1]!.value === "2017";
      // Undo puts the year back first; its first key into the month starts the month's put-back. The step ends right there, inside the
      // window, from Undo's own event (no clock): the click's read (commitMs 1) has run during the year's put-back by then.
      let ended: Promise<void> | null = null;
      // Heard on the wrapper in the capture phase: before the widget's own handler on the month has acted on the key.
      w.wrapper.addEventListener("keydown", e => {
        if (ended || e.trusted || e.target !== w.parts[0]) return;
        window_ = mixed();
        ended = endStep(p, trigger);
      }, true);
      await undoFill();
      await (ended ?? endStep(p, trigger));
    } else {
      const first = refs[0];
      await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === first, hold: () => new Promise(r => setTimeout(r, 400)) });
    }
    const passMs = Math.round(performance.now() - t0);
    if (mode === "editAfter") {
      w.roles.forEach((role, i) => {
        userEvent(w.displays[i]!, "pointerdown"); userEvent(w.displays[i]!, "mousedown"); userEvent(w.displays[i]!, "click");
        for (const ch of role === "year" ? "2018" : "03") typeKey(p.doc, w.parts[i]!, ch);
        userEvent(w.parts[i]!, "focusout");
      });
      await new Promise(r => setTimeout(r, 30));
    }
    if (mode !== "undo") await endStep(p, trigger);
    heldPass[`${mode}_${trigger}`] = { sent: [...sent], passMs, commitMs, from: shown(p).values.join("-"), inWindow: window_ };
    t.dispose();
  }
}
out.heldPass = heldPass;

// Residue: the person clicks the empty From date, then Fill's write is lost (the month took its keys and cannot be cleared,
// the year took nothing), so the page is left showing 05/YYYY that Fill typed. Ended by each trigger, that residue is never the
// person's: no own row, no half date counted as theirs.
const residue: Record<string, { sent: string[]; incomplete: number | null; shown: string }> = {};
for (const trigger of ["next", "route", "pagehide", "submit"] as const) {
  const p = page(mk({ yearIgnores: true, keysOnly: true }));
  const sent: string[] = [];
  let incomplete: number | null = null;
  const t = createTracker({
    doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 250,
    isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
    send: async (fields: FieldInfo[]) => {
      for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
      return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
    },
    onResult: r => { incomplete = r.incompleteDates; },
  });
  const w = p.we[0]!.from;
  userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
  p.doc.activeElement = w.parts[0]!;
  const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
  beginFill();
  const first = refs[0];
  await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === first, hold: () => new Promise(r => setTimeout(r, 400)) });
  await endStep(p, trigger);
  residue[trigger] = { sent: [...sent], incomplete, shown: w.displays.map(d => d.textContent).join("/") };
  t.dispose();
}
out.residue = residue;

// A step whose flush sends nothing (the person only clicked into a date, then Next) still ends that step: a click in a
// dialog on the next step is not a calendar pick for a date operated on the last one, so it reads nothing (counted as page queries).
{
  const p = page(mk({}));
  const t = attribution(p, []);
  const w = p.we[0]!.from;
  userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
  await new Promise(r => setTimeout(r, 30));
  userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
  await new Promise(r => setTimeout(r, 60));
  let queries = 0;
  const qsa = p.doc.querySelectorAll.bind(p.doc);
  p.doc.querySelectorAll = (sel: string) => { queries++; return qsa(sel); };
  const dialog = p.doc.el("div", { role: "dialog" }, p.doc.el("button", { type: "button" }, "15"));
  p.doc.body.append(dialog);
  const day = dialog.querySelector("button")!;
  userEvent(day, "pointerdown"); userEvent(day, "mousedown"); userEvent(day, "click");
  await new Promise(r => setTimeout(r, 250));
  // The control: the same click while the date is touched on this step does read.
  let queriesSameStep = 0;
  {
    const p2 = page(mk({}));
    const t2 = attribution(p2, []);
    const w2 = p2.we[0]!.from;
    userEvent(w2.displays[0]!, "pointerdown"); userEvent(w2.displays[0]!, "mousedown"); userEvent(w2.displays[0]!, "click");
    await new Promise(r => setTimeout(r, 30));
    const qsa2 = p2.doc.querySelectorAll.bind(p2.doc);
    p2.doc.querySelectorAll = (sel: string) => { queriesSameStep++; return qsa2(sel); };
    const d2 = p2.doc.el("div", { role: "dialog" }, p2.doc.el("button", { type: "button" }, "15"));
    p2.doc.body.append(d2);
    const b2 = d2.querySelector("button")!;
    userEvent(b2, "pointerdown"); userEvent(b2, "mousedown"); userEvent(b2, "click");
    await new Promise(r => setTimeout(r, 250));
    t2.dispose();
  }
  out.stepReset = { queriesNextStep: queries, queriesSameStep };
  t.dispose();
}

// One dateInputWrapper per part (Month and Year each in its own, too far apart to pair): the year is not a year-only date,
// so no month is orphaned; the scan is main's. With and without the formField around them (a fieldset then). INFERRED shape.
{
  const part = (doc: FDocument, P: string, id: string): FElement => doc.el("input", { type: "text", "aria-label": P, id, "data-automation-id": `dateSection${P}-input` });
  const deep = (doc: FDocument, inner: FElement, n: number): FElement => { let x = inner; for (let i = 0; i < n; i++) x = doc.el("div", {}, x); return x; };
  const shape = (withField: boolean): string[] => {
    const doc = new FDocument();
    const set = doc.el("fieldset", {}, doc.el("legend", {}, "From"),
      deep(doc, doc.el("div", { "data-automation-id": "dateInputWrapper" }, part(doc, "Month", "m1")), 4),
      deep(doc, doc.el("div", { "data-automation-id": "dateInputWrapper" }, part(doc, "Year", "y1")), 4));
    doc.body.append(withField ? doc.el("div", { "data-automation-id": "formField-startDate" }, set) : set);
    return scanForm(doc as unknown as ParentNode).refs.map(r => `${r.widget ?? ""}:${r.info.label}:${(r.parts ?? []).join("/")}`);
  };
  out.wrapperPerPart = { field: shape(true), noField: shape(false) };
}

// The page goes away (pagehide) while a Fill pass waits. A date the person typed meanwhile that the pass has not started on
// goes out at that pagehide as theirs; the date the pass already wrote is never sent then (it may hold Fill's half-done work).
const goneMidPass: Record<string, string[]> = {};
for (const typed of ["other", "same"] as const) {
  const p = page(mk({}));
  const sent: string[] = [];
  const t = attribution(p, sent, 250);
  const w = p.we[0]!.from;
  userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
  const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
  const first = refs[0];
  let atHide: string[] = [];
  beginFill();
  await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === first, hold: async () => {
    await new Promise(r => setTimeout(r, 50));
    if (typed === "other") enter(p.doc, p.edu[0]!.to, "2016", "type", "offscreen");
    else enter(p.doc, w, "2017-09", "type", "offscreen");
    await new Promise(r => setTimeout(r, 300)); // past commitMs: the read lands inside the pass
    browserHide(p);
    await new Promise(r => setTimeout(r, 30));
    atHide = [...sent];
  } });
  goneMidPass[typed] = atHide;
  t.dispose();
}
out.goneMidPass = goneMidPass;

// The person corrects a field DURING a Fill pass (after Fill wrote it, while Fill waits in hold). What Fill wrote is what
// is recorded as Fill's, never the person's later value: their correction is theirs (and reported as a correction); typing Fill's
// own value again is still Fill's; no typing stays Fill's.
const duringPass: Record<string, { sent: string[]; corrections: number }> = {};
for (const typed of ["none", "same", "other"] as const) {
  for (const trigger of ["next", "route", "submit"] as const) {
    const p = page(mk({}));
    const sent: string[] = [];
    let corrections = 0;
    const t = createTracker({
      doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 250,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[]) => {
        for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
      onCorrection: () => { corrections++; },
    });
    const w = p.we[0]!.from;
    userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const first = refs[0];
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === first, hold: async () => {
      await new Promise(r => setTimeout(r, 50));
      if (typed !== "none") enter(p.doc, w, typed === "same" ? "2019-05" : "2017-09", "type", "offscreen");
      await new Promise(r => setTimeout(r, 300));
    } });
    await endStep(p, trigger);
    duringPass[`${typed}_${trigger}`] = { sent: [...sent], corrections };
    t.dispose();
  }
}
out.duringPass = duringPass;

// The same for a plain text box (the owner, fill.remember, is shared by every widget): the person retypes it during the hold.
{
  const rows: Record<string, { sent: string[]; corrections: number; undo: unknown }> = {};
  for (const typed of ["none", "other"] as const) {
    const doc = new FDocument();
    doc.defaultView.location.href = "https://jobs.example.test/apply";
    doc.defaultView.location.hostname = "jobs.example.test";
    const box = (id: string, label: string): FInput => { const i = doc.el("input", { id, type: "text", name: id }) as FInput; doc.body.append(doc.el("div", {}, doc.el("label", { for: id }, label), i)); return i; };
    const name = box("pn", "Preferred name"); box("city", "City"); const later = box("team", "Team");
    const sent: string[] = [];
    let corrections = 0;
    const t = createTracker({
      doc: doc as unknown as Document, host: "jobs.example.test", getBank: async () => emptyBank(), commitMs: 250,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[]) => {
        for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
      onCorrection: () => { corrections++; },
    });
    const bank = emptyBank();
    for (const [key, v] of [["preferred name", "Sam"], ["team", "Platform"]] as const) bank.answers[key] = { key, labels: [], kind: "text", value: [v], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
    const refs = scanForm(doc as unknown as ParentNode).refs;
    beginFill();
    await fillAll(refs, bank, "jobs.example.test", { host: "jobs.example.test", early: r => r.els[0] === (name as unknown as HTMLElement), hold: async () => {
      if (typed === "other") {
        userEvent(name, "pointerdown"); userEvent(name, "click"); doc.activeElement = name;
        name.value = ""; userEvent(name, "input", { inputType: "deleteContentBackward" });
        for (const ch of "Alex") typeKey(doc, name, ch);
      }
      await new Promise(r => setTimeout(r, 50));
    } });
    void later;
    const form = doc.el("form"); doc.body.append(form); userEvent(form, "submit");
    await new Promise(r => setTimeout(r, 80));
    const undo = await undoFill();
    rows[typed] = { sent: [...sent], corrections, undo: { ...undo, name: name.value } };
    t.dispose();
  }
  out.duringPassText = rows;
}

// Passes overlap (a panel's fillRef starts and ends while a fillAll waits in hold). The person-input watch must outlive the
// inner pass: the person's retyped text stays theirs. Then three overlapping passes ending in different orders leave no watcher.
{
  const { personWatchers } = await import("../src/fill");
  const { filledBy } = await import("../src/extract");
  const rows: Record<string, unknown> = {};
  for (const overlap of [false, true]) {
    const doc = new FDocument();
    doc.defaultView.location.href = "https://jobs.example.test/apply";
    doc.defaultView.location.hostname = "jobs.example.test";
    const box = (id: string, label: string): FInput => { const i = doc.el("input", { id, type: "text", name: id }) as FInput; doc.body.append(doc.el("div", {}, doc.el("label", { for: id }, label), i)); return i; };
    const nameIn = box("pn", "Preferred name"); box("city", "City"); box("hobby", "Hobby");
    const sent: string[] = [];
    const t = createTracker({
      doc: doc as unknown as Document, host: "jobs.example.test", getBank: async () => emptyBank(), commitMs: 250,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[]) => {
        for (const f of fields) sent.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
    });
    const all = scanForm(doc as unknown as ParentNode).refs;
    const nameRef = all.find(r => r.info.label === "Preferred name")!;
    const hobbyRef = all.find(r => r.info.label === "Hobby")!;
    const bank = emptyBank();
    bank.answers["preferred name"] = { key: "preferred name", labels: [], kind: "text", value: ["Sam"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
    const hobby = emptyBank();
    hobby.answers["hobby"] = { key: "hobby", labels: [], kind: "text", value: ["chess"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
    beginFill();
    await fillAll(all.filter(r => r !== hobbyRef), bank, "jobs.example.test", { host: "jobs.example.test", early: r => r === nameRef, hold: async () => {
      if (overlap) { const m = matchField(hobbyRef.info, hobby, "jobs.example.test", Date.parse("2026-12-05T00:00:00Z"), null); if (m) await fillRef(hobbyRef, m, { host: "jobs.example.test" }); }
      userEvent(nameIn, "pointerdown"); userEvent(nameIn, "click"); doc.activeElement = nameIn;
      nameIn.value = ""; userEvent(nameIn, "input", { inputType: "deleteContentBackward" });
      for (const ch of "Alex") typeKey(doc, nameIn, ch);
      await new Promise(r => setTimeout(r, 30));
    } });
    const fb = filledBy(nameIn as unknown as Element, readRefValue(nameRef)) ?? null;
    userEvent(doc.body, "pointerdown");
    const next = doc.el("button", { type: "button" }, "Next"); doc.body.append(next);
    userEvent(next, "pointerdown"); userEvent(next, "click");
    await new Promise(r => setTimeout(r, 80));
    const undo = await undoFill();
    rows[overlap ? "overlap" : "plain"] = { filledBy: fb, sent: sent.filter(s => s.startsWith("Preferred")), undo: { edited: undo.edited, name: nameIn.value }, watchers: personWatchers(doc as unknown as Document) };
    t.dispose();
  }
  // Three overlapping passes on one page, ending in different orders: the watch count goes back to 0.
  const orders: Record<string, number[]> = {};
  for (const order of [[0, 1, 2], [2, 1, 0], [1, 0, 2]]) {
    const doc = new FDocument();
    for (let i = 0; i < 6; i++) { const el = doc.el("input", { id: `f${i}`, type: "text" }); doc.body.append(doc.el("div", {}, doc.el("label", { for: `f${i}` }, `Field ${i}`), el)); }
    const refs = scanForm(doc as unknown as ParentNode).refs;
    const releases: Array<() => void> = [];
    const counts: number[] = [];
    // Each pass holds two fields, the first early, so it waits in hold until released.
    const passes = [0, 1, 2].map(i => fillAll([refs[2 * i]!, refs[2 * i + 1]!], emptyBank(), "x.example", { host: "x.example", early: r => r === refs[2 * i], hold: () => new Promise<void>(res => { releases[i] = res; }) }));
    await new Promise(r => setTimeout(r, 10));
    counts.push(personWatchers(doc as unknown as Document));
    for (const i of order) { releases[i]?.(); await new Promise(r => setTimeout(r, 10)); counts.push(personWatchers(doc as unknown as Document)); }
    await Promise.all(passes);
    counts.push(personWatchers(doc as unknown as Document));
    orders[order.join("")] = counts;
  }
  out.overlapWatch = { rows, orders };
}

// --- PR review: each claim reproduced on the fake widget ------------------------------------------------------------------
{
  const review: Record<string, unknown> = {};
  const box = (w: DateWidget): string => w.displays.map(d => d.textContent).join("/");
  /** The next untrusted keydown on `el` (one of Fill's or Undo's own keys) runs `fn` first, once. */
  const onNextScriptKey = (el: FInput, fn: () => void): void => {
    let done = false;
    el.addEventListener("keydown", e => { if (done || e.trusted) return; done = true; fn(); });
  };
  { // The person types the month while Fill is still writing the year: their month is theirs, and Undo leaves it.
    const r = await fillFirst({}, false, w => onNextScriptKey(w.parts[1]!, () => { for (const ch of "07") typeKey(r0doc(w), w.parts[0]!, ch); }));
    const rep = await undoFill();
    review.stampDuring = { res: r.res, afterFill: r.displays, rep, afterUndo: shown(r.p).displays };
  }
  { // The person types the year while Fill is still writing the month: Fill stops, and never types over their year.
    const r = await fillFirst({}, false, w => onNextScriptKey(w.parts[0]!, () => { for (const ch of "2024") typeKey(r0doc(w), w.parts[1]!, ch); }));
    const rep = await undoFill();
    review.stopDuring = { res: r.res, afterFill: r.displays, rep, afterUndo: shown(r.p).displays };
  }
  { // A plain text field: the person retypes it while Fill's write settles. Their text is never recorded as Fill's, and Undo keeps it.
    const { filledBy } = await import("../src/extract");
    const doc = new FDocument();
    const name = doc.el("input", { id: "pn", type: "text", name: "pn" }) as FInput;
    doc.body.append(doc.el("div", {}, doc.el("label", { for: "pn" }, "Preferred name"), name));
    const bank = emptyBank();
    bank.answers["preferred name"] = { key: "preferred name", labels: [], kind: "text", value: ["Sam"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
    let hooked = false;
    name.addEventListener("input", e => {
      if (hooked || e.trusted) return;
      hooked = true;
      queueMicrotask(() => { doc.activeElement = name; name.value = ""; userEvent(name, "input", { inputType: "deleteContentBackward" }); for (const ch of "Alex") typeKey(doc, name, ch); });
    });
    const refs = scanForm(doc as unknown as ParentNode).refs;
    beginFill();
    const outs = await fillAll(refs, bank, "jobs.example.test", { host: "jobs.example.test" });
    const fb = filledBy(name as unknown as Element, readRefValue(refs[0]!)) ?? null;
    const rep = await undoFill();
    review.textSettle = { hooked, outcome: outs.map(o => `${o.filled ? "filled" : o.reason ?? ""}`), afterFill: fb, rep, afterUndo: name.value };
  }
  { // The year's last digit clears the month (INFERRED widget shape): the date is not reported filled, and is put back.
    const r = await fillFirst({ yearResetsMonth: true });
    review.yearResets = { res: r.res, afterFill: r.displays };
  }
  { // A hidden tab: the page clears the year after Fill's first check, before its late one. Not filled, and the month put back too.
    // No timer: the year is cleared at a checkpoint, the late check's first read of the year box (the check made as it was written
    // has passed by then), and the checkpoint records that it ran inside the late check.
    let checkpoint = "";
    const r = await fillFirst({}, false, w => {
      const doc = r0doc(w);
      doc.hidden = true;
      const yi = w.roles.indexOf("year");
      const yearBox = w.displays[yi]!;
      const boxText = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(yearBox), "textContent")!;
      Object.defineProperty(yearBox, "textContent", {
        configurable: true,
        get(): string {
          if (checkpoint === "" && w.typed[yi]!.length === 4 && /confirmLate/.test(new Error().stack ?? "")) {
            checkpoint = "late check";
            w.typed[yi] = ""; w.parts[yi]!.value = held("year", ""); sync(w, doc);
          }
          return boxText.get!.call(this) as string;
        },
        set(t: string) { boxText.set!.call(this, t); },
      });
    });
    r0doc(r.p.we[0]!.from).hidden = false;
    review.lateLost = { checkpoint, res: r.res, afterFill: r.displays };
  }
  { // Voice control or a browser's own autofill: a trusted input with no key or pointer press lands on the month while Fill writes
    // the year. It is the person's: Fill stops there, and their month is never put back or overwritten.
    const r = await fillFirst({}, false, w => onNextScriptKey(w.parts[1]!, () => {
      w.parts[0]!.value = held("month", "07"); w.typed[0] = "07"; sync(w, r0doc(w));
      userEvent(w.parts[0]!, "input", { inputType: "insertText", data: "07" });
    }));
    const rep = await undoFill();
    review.voiceDuringDate = { res: r.res, afterFill: r.displays, rep, afterUndo: shown(r.p).displays };
  }
  { // The same with no press on a plain text field, inside Fill's write: never recorded as Fill's, and Undo keeps it.
    const { filledBy } = await import("../src/extract");
    const doc = new FDocument();
    const name = doc.el("input", { id: "pn", type: "text", name: "pn" }) as FInput;
    doc.body.append(doc.el("div", {}, doc.el("label", { for: "pn" }, "Preferred name"), name));
    const bank = emptyBank();
    bank.answers["preferred name"] = { key: "preferred name", labels: [], kind: "text", value: ["Sam"], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false };
    let hooked = false;
    name.addEventListener("input", e => {
      if (hooked || e.trusted) return;
      hooked = true;
      queueMicrotask(() => { name.value = "Alex"; userEvent(name, "input", { inputType: "insertText", data: "Alex" }); });
    });
    const refs = scanForm(doc as unknown as ParentNode).refs;
    beginFill();
    const outs = await fillAll(refs, bank, "jobs.example.test", { host: "jobs.example.test" });
    const fb = filledBy(name as unknown as Element, readRefValue(refs[0]!)) ?? null;
    const rep = await undoFill();
    review.voiceDuringText = { hooked, outcome: outs.map(o => `${o.filled ? "filled" : o.reason ?? ""}`), afterFill: fb, rep, afterUndo: name.value };
  }
  { // Undo puts From back, then waits on To; meanwhile the person enters a new From. It is theirs: counted edited, never restored,
    // and learned at Next (Undo does not make it the date's untouched baseline).
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const from = p.we[0]!.from, to = p.we[0]!.to;
    beginFill();
    await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date"), bankWith(), B_HOST, { host: B_HOST });
    const afterFill = [box(from), box(to)];
    onNextScriptKey(to.parts[1]!, () => { enter(p.doc, from, "2018-07", "type", "offscreen"); });
    const rep = await undoFill();
    await new Promise(r => setTimeout(r, 30));
    userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
    await new Promise(r => setTimeout(r, 80));
    review.editAfterRestore = { afterFill, rep, afterUndo: [box(from), box(to)], sent: [...sent] };
    t.dispose();
  }
  { // The person enters 2018-07, Fill overwrites it, Undo puts 2018-07 back: still the person's date, learned at Next.
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const from = p.we[0]!.from;
    enter(p.doc, from, "2018-07", "type", "offscreen");
    await new Promise(r => setTimeout(r, 30));
    beginFill();
    await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date" && x.els[0] === from.parts[0]), bankWith(), B_HOST, { host: B_HOST, overwrite: true });
    const afterFill = box(from);
    const rep = await undoFill();
    await new Promise(r => setTimeout(r, 30));
    userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
    await new Promise(r => setTimeout(r, 80));
    review.ownRestored = { afterFill, rep, afterUndo: box(from), sent: [...sent] };
    t.dispose();
  }
  { // Undo puts From back, then waits on To; meanwhile From changes with no event on it (a pick in its calendar popup, INFERRED: the
    // popup's own clicks land outside the date). From no longer shows what was put back: counted edited, never restored.
    const p = page(mk({}));
    const from = p.we[0]!.from;
    beginFill();
    await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date"), bankWith(), B_HOST, { host: B_HOST });
    const to = p.we[0]!.to;
    onNextScriptKey(to.parts[1]!, () => {
      from.roles.forEach((r, i) => { const v = r === "year" ? "2018" : "07"; from.typed[i] = v; from.parts[i]!.value = held(r, v); });
      sync(from, p.doc);
    });
    const edited: string[] = [];
    const rep = await undoFill(undefined, ref => { edited.push(ref.info.label); });
    review.pickAfterRestore = { rep, edited, afterUndo: [box(from), box(to)] };
  }
  { // The page does not take Fill's typed digits; during the first settle the person clears the month. Fill's setter retry never
    // writes over their clear: the month stays as they left it.
    const r = await fillFirst({ behaviour: "events" }, false, w => {
      let done = false;
      w.parts[0]!.addEventListener("input", e => {
        if (done || e.trusted) return;
        done = true;
        queueMicrotask(() => { w.parts[0]!.value = ""; userEvent(w.parts[0]!, "input", { inputType: "deleteContentBackward" }); });
      });
    });
    review.clearDuringSettle = { res: r.res, afterFill: r.displays };
  }
  { // Focus was on the To date's year when Fill began; during a settle the person moves it to the To month. It stays there.
    let where = "";
    const p = page(mk({ counters: [3], eduCounters: [] }));
    const from = p.we[0]!.from, to = p.we[0]!.to;
    p.doc.activeElement = to.parts[1]!;
    onNextScriptKey(from.parts[1]!, () => { p.doc.activeElement = to.parts[0]!; userEvent(to.parts[0]!, "focusin"); });
    const ref = scanForm(p.doc as unknown as ParentNode).refs.find(x => x.widget === "split-date" && x.els[0] === from.parts[0])!;
    const m = matchField(ref.info, bankWith(), B_HOST, Date.parse("2026-12-05T00:00:00Z"), null)!;
    beginFill();
    const res = await fillRef(ref, m, { host: B_HOST });
    where = p.doc.activeElement === to.parts[0] ? "to month (where the person put it)" : p.doc.activeElement === to.parts[1] ? "to year (before Fill)" : "elsewhere";
    review.focusMoved = { filled: res.filled, shown: box(from), where };
  }
  { // The year's last digit makes the page put a new month display (its mask) in place of the old one (INFERRED widget): the date
    // is judged by the display on the page now, so it is not reported filled, and it is put back.
    const r = await fillFirst({ replacesMonthDisplay: true });
    review.displaySwapped = { res: r.res, afterFill: r.displays };
  }
  { // A prefilled date the person clicked but did not change, then Save while Fill writes another date it has not touched: Save
    // reads every field, so the date is captured, as the same Save outside a pass does (the control).
    // `clickDuring`: the person's first click in the date lands while the pass writes another date (the read is deferred), then Save.
    const rows: Record<string, string[]> = {};
    for (const mode of ["outside", "during", "clickDuring"] as const) {
      const during = mode !== "outside";
      const p = page(mk({ prefill: { "workExperience-3--startDate": "2018-03" } }));
      const sent: string[] = [];
      const t = attribution(p, sent);
      const from = p.we[0]!.from, to = p.we[0]!.to;
      let atSave: string[] = [];
      // The person clicks into the month and tabs on: a trusted event in the date (its baseline is taken), no change.
      const clickFrom = async (): Promise<void> => {
        p.doc.activeElement = from.parts[0]!;
        userEvent(from.parts[0]!, "pointerdown"); userEvent(from.parts[0]!, "click");
        userEvent(from.parts[0]!, "keydown", { key: "Tab" }); userEvent(from.parts[0]!, "keyup", { key: "Tab" });
        await new Promise(r => setTimeout(r, 30));
      };
      if (mode !== "clickDuring") await clickFrom();
      if (during) {
        // Fill writes To first and holds; From is not among its fields (another date, Education's, comes after the hold).
        const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date" && x.els[0] !== from.parts[0]);
        beginFill();
        await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r.els[0] === to.parts[0], hold: async () => { if (mode === "clickDuring") await clickFrom(); await t.flush("save", true); atSave = [...sent]; } });
      } else { await t.flush("save", true); atSave = [...sent]; }
      // What the Save itself sent (a later trigger may send the date anyway; the Save the person pressed must).
      rows[mode] = atSave.filter(s => s.startsWith("Work Experience From"));
      t.dispose();
    }
    review.saveUntouched = rows;
  }
  { // A hidden tab: the late check accepts From, then puts To back (the page cleared To's year); while that put-back waits, the
    // page clears From's year too. From is checked again after the put-back: not reported filled, and put back.
    // No timer: To's year is cleared at a checkpoint, the late check's first read of From's year box (both dates have passed the
    // checks made as they were written by then), so To is lost to the late check and From's second late check is the one exercised.
    const p = page(mk({ counters: [3], eduCounters: [] }));
    const doc = p.doc;
    const from = p.we[0]!.from, to = p.we[0]!.to;
    doc.hidden = true;
    const yi = to.roles.indexOf("year");
    let toCleared = false, fromCleared = false, checkpoint = "";
    const fromYearBox = from.displays[from.roles.indexOf("year")]!;
    const boxText = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(fromYearBox), "textContent")!;
    Object.defineProperty(fromYearBox, "textContent", {
      configurable: true,
      get(): string {
        if (!toCleared && to.typed[yi]!.length === 4) {
          toCleared = true;
          checkpoint = /confirmLate/.test(new Error().stack ?? "") ? "late check" : "elsewhere";
          to.typed[yi] = ""; to.parts[yi]!.value = held("year", ""); sync(to, doc);
        }
        return boxText.get!.call(this) as string;
      },
      set(t: string) { boxText.set!.call(this, t); },
    });
    to.parts[0]!.addEventListener("keydown", e => {
      if (e.trusted || !toCleared || fromCleared) return;
      fromCleared = true;
      const fy = from.roles.indexOf("year");
      from.typed[fy] = ""; from.parts[fy]!.value = held("year", ""); sync(from, doc);
    });
    beginFill();
    const outs = await fillAll(scanForm(doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date"), bankWith(), B_HOST, { host: B_HOST });
    doc.hidden = false;
    review.lateAfterRollback = { checkpoint, fromCleared, outcomes: outs.map(o => `${o.label}|${o.filled ? "filled" : o.reason ?? ""}`), shown: [box(from), box(to)] };
  }
  { // The boxes show 03/2018 while the inputs read "": Overwrite, then Undo puts 03/2018 back on screen.
    const r = await fillFirst({}, true, w => { w.displays[0]!.textContent = "03"; w.displays[1]!.textContent = "2018"; });
    const rep = await undoFill();
    review.shownUndo = { res: r.res, afterFill: r.displays, rep, afterUndo: shown(r.p).displays };
  }
  { // The person types while Undo puts the date back: Undo stops and leaves their month.
    const r = await fillFirst({});
    const w = r.p.we[0]!.from;
    onNextScriptKey(w.parts[1]!, () => { for (const ch of "08") typeKey(r.p.doc, w.parts[0]!, ch); });
    const rep = await undoFill();
    review.undoDuring = { res: r.res, afterFill: r.displays, rep, afterUndo: shown(r.p).displays };
  }
  { // A resume-prefilled date Fill overwrote, clicked by the person for the first time, then Undo: never learned as theirs.
    const p = page(mk({ prefill: { "workExperience-3--startDate": "2018-03" } }));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const w = p.we[0]!.from;
    beginFill();
    await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date"), bankWith(), B_HOST, { host: B_HOST, overwrite: true });
    const afterFill = box(w);
    userEvent(w.displays[0]!, "pointerdown"); userEvent(w.displays[0]!, "mousedown"); userEvent(w.displays[0]!, "click");
    await new Promise(r => setTimeout(r, 30));
    const rep = await undoFill();
    await new Promise(r => setTimeout(r, 30));
    userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
    await new Promise(r => setTimeout(r, 80));
    review.undoBaseline = { afterFill, rep, afterUndo: box(w), sent: [...sent] };
    t.dispose();
  }
  { // A prefilled date changed by the person, saved, then changed back: the return is learned too.
    const p = page(mk({ prefill: { "workExperience-3--startDate": "2018-03" } }));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const w = p.we[0]!.from;
    for (const iso of ["2018-07", "2018-03"]) {
      enter(p.doc, w, iso, "type", "offscreen");
      await new Promise(r => setTimeout(r, 30));
      userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
      await new Promise(r => setTimeout(r, 80));
    }
    review.aba = [...sent];
    t.dispose();
  }
  { // Fill visits a prefilled date and leaves it (has_value); the person edits it while the pass still runs; the page goes.
    const p = page(mk({ prefill: { "workExperience-3--startDate": "2018-03" } }));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const w = p.we[0]!.from;
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const fromRef = refs.find(r => r.els[0] === w.parts[0]);
    beginFill();
    const outs = await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === fromRef, hold: async () => {
      enter(p.doc, w, "2018-07", "type", "offscreen");
      await new Promise(r => setTimeout(r, 30));
      browserHide(p);
    } });
    await new Promise(r => setTimeout(r, 80));
    review.skippedTouched = { outcomes: outs.map(o => `${o.label}|${o.filled ? "filled" : o.reason ?? ""}`), sent: [...sent] };
    t.dispose();
  }
  { // The person enters the To date while Fill works on From, and presses Next before the pass ends: their date is sent.
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const from = p.we[0]!.from, to = p.we[0]!.to;
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const fromRef = refs.find(r => r.els[0] === from.parts[0]);
    let atNext: string[] = [];
    beginFill();
    const outs = await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === fromRef, hold: async () => {
      enter(p.doc, to, "2018-07", "type", "offscreen");
      await new Promise(r => setTimeout(r, 30));
      userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
      await new Promise(r => setTimeout(r, 80));
      atNext = [...sent];
    } });
    await new Promise(r => setTimeout(r, 80));
    review.nextDuring = { outcomes: outs.map(o => `${o.label}|${o.filled ? "filled" : o.reason ?? ""}`), atNext, afterPass: [...sent] };
    t.dispose();
  }
  { // The person retypes the From date Fill just wrote, and presses Next before the pass ends: sent once the pass is over.
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const from = p.we[0]!.from;
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const fromRef = refs.find(r => r.els[0] === from.parts[0]);
    let atNext: string[] = [];
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === fromRef, hold: async () => {
      enter(p.doc, from, "2018-07", "type", "offscreen");
      await new Promise(r => setTimeout(r, 30));
      userEvent(p.next, "pointerdown"); userEvent(p.next, "click");
      await new Promise(r => setTimeout(r, 80));
      atNext = [...sent];
    } });
    await new Promise(r => setTimeout(r, 80));
    review.nextTouched = { atNext, afterPass: [...sent] };
    t.dispose();
  }
  { // The final Submit pressed while a Fill pass holds the date it wrote (the person had clicked it first): the pass-end re-run reads
    // only the deferred date, finds it Fill's, and sends nothing; it never sends a final (submitted) capture.
    const p = page(mk({}));
    const sends: string[] = [];
    const t = createTracker({
      doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 10,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[], ctx?: { final: boolean }) => {
        for (const f of fields) sends.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}|${ctx?.final === true ? "final" : "step"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
    });
    const from = p.we[0]!.from;
    userEvent(from.displays[0]!, "pointerdown"); userEvent(from.displays[0]!, "click"); p.doc.activeElement = from.parts[0]!;
    const submit = p.doc.el("button", { type: "button" }, "Submit"); p.doc.body.append(submit);
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const fromRef = refs.find(r => r.els[0] === from.parts[0]);
    let atSubmit: string[] = [];
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === fromRef, hold: async () => {
      userEvent(submit, "pointerdown"); userEvent(submit, "click");
      await new Promise(r => setTimeout(r, 80));
      atSubmit = [...sends];
    } });
    await new Promise(r => setTimeout(r, 80));
    review.finalDuring = { atSubmit, afterPass: [...sends] };
    t.dispose();
  }
  { // As finalDuring, but the person retypes the date Fill wrote during the hold, then presses the final Submit: their correction is
    // deferred (the pass is on that date), and once the pass is over it is sent exactly once, as a step (final false).
    const p = page(mk({}));
    const sends: string[] = [];
    const t = createTracker({
      doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 10,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[], ctx?: { final: boolean }) => {
        for (const f of fields) sends.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}|${ctx?.final === true ? "final" : "step"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
    });
    const from = p.we[0]!.from;
    const submit = p.doc.el("button", { type: "button" }, "Submit"); p.doc.body.append(submit);
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const fromRef = refs.find(r => r.els[0] === from.parts[0]);
    let atSubmit: string[] = [];
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === fromRef, hold: async () => {
      enter(p.doc, from, "2018-07", "type", "offscreen");
      await new Promise(r => setTimeout(r, 30));
      userEvent(submit, "pointerdown"); userEvent(submit, "click");
      await new Promise(r => setTimeout(r, 80));
      atSubmit = [...sends];
    } });
    await new Promise(r => setTimeout(r, 120));
    review.finalRetyped = { atSubmit, afterPass: sends.filter(s => s.startsWith("Work Experience From")) };
    t.dispose();
  }
  { // As finalDuring, but the page moves to another step before the pass ends (a single-page app: a new address, the Submit gone):
    // nothing final is sent.
    const p = page(mk({}));
    const sends: string[] = [];
    const t = createTracker({
      doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 10,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      send: async (fields: FieldInfo[], ctx?: { final: boolean }) => {
        for (const f of fields) sends.push(`${f.label}|${f.value.join(",")}|${f.filledBy ? "fill" : f.pageFilled ? "page" : "own"}|${ctx?.final === true ? "final" : "step"}`);
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
    });
    const from = p.we[0]!.from;
    userEvent(from.displays[0]!, "pointerdown"); userEvent(from.displays[0]!, "click"); p.doc.activeElement = from.parts[0]!;
    const submit = p.doc.el("button", { type: "button" }, "Submit"); p.doc.body.append(submit);
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    const fromRef = refs.find(r => r.els[0] === from.parts[0]);
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r === fromRef, hold: async () => {
      userEvent(submit, "pointerdown"); userEvent(submit, "click");
      await new Promise(r => setTimeout(r, 30));
      submit.remove();
      p.doc.defaultView.location.href = p.doc.defaultView.location.href + "/review";
    } });
    await new Promise(r => setTimeout(r, 80));
    review.finalMoved = { afterPass: sends.filter(s => s.startsWith("Work Experience From")) };
    t.dispose();
  }
  { // Save pressed while Fill overwrites a prefilled date, between its month and its year: the mix is never sent.
    const p = page(mk({ prefill: { "workExperience-3--startDate": "2018-03" } }));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const w = p.we[0]!.from;
    let mid = "";
    // Fill's own click on the year's box starts its year write: the month is Fill's by then, the year still the prefill's.
    w.displays[1]!.addEventListener("click", e => { if (mid || e.trusted) return; mid = box(w); void t.flush("save", true); });
    beginFill();
    await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date"), bankWith(), B_HOST, { host: B_HOST, overwrite: true });
    await new Promise(r => setTimeout(r, 80));
    review.saveDuring = { mid, shown: box(w), sent: [...sent] };
    t.dispose();
  }
  { // A half date typed while the step's batch is being sent: the flush in flight reports it (its count is read when its send
    // returns), and so does the next flush of the same step (it re-reads the date the person operated). Counts [1, 1].
    const p = page(mk({}));
    const halves: number[] = [];
    let typedDuringSend = false;
    const to = p.we[0]!.to;
    const t = createTracker({
      doc: p.doc as unknown as Document, host: B_HOST, getBank: async () => emptyBank(), commitMs: 10,
      isTrusted: (e: Event) => (e as unknown as FEvent).trusted === true,
      onResult: r => { halves.push(r.incompleteDates); },
      send: async (fields: FieldInfo[]) => {
        if (!typedDuringSend) {
          typedDuringSend = true;
          userEvent(to.displays[0]!, "pointerdown"); userEvent(to.displays[0]!, "click"); p.doc.activeElement = to.parts[0]!;
          typeKey(p.doc, to.parts[0]!, "0"); typeKey(p.doc, to.parts[0]!, "5"); userEvent(to.parts[0]!, "focusout");
          await new Promise(r => setTimeout(r, 30));
        }
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: fields.map((_, i) => i) };
      },
    });
    enter(p.doc, p.we[0]!.from, "2019-05", "type", "offscreen");
    await new Promise(r => setTimeout(r, 30));
    for (let i = 0; i < 2; i++) { userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); await new Promise(r => setTimeout(r, 80)); }
    review.halfDuringSend = { typedDuringSend, halves };
    t.dispose();
  }
  { // A calendar pick, then the page goes before the delayed commit (150 ms) has run.
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    enter(p.doc, p.we[0]!.from, "2019-05", "calendar", "offscreen");
    browserHide(p);
    await new Promise(r => setTimeout(r, 80));
    review.calendarHide = { shown: box(p.we[0]!.from), sent: [...sent] };
    t.dispose();
  }
  { // A page script changes the date after the person's calendar pick and fires pagehide itself (untrusted), before the delayed
    // commit: a page-made pagehide reads nothing fresh, so nothing goes out. The browser's own pagehide still sends the pick.
    const rows: Record<string, string[]> = {};
    for (const who of ["page", "browser"] as const) {
      const p = page(mk({}));
      const sent: string[] = [];
      const t = attribution(p, sent);
      const from = p.we[0]!.from;
      enter(p.doc, from, "2019-05", "calendar", "offscreen");
      if (who === "page") {
        from.roles.forEach((r, i) => { const v = r === "year" ? "2020" : "01"; from.typed[i] = v; from.parts[i]!.value = held(r, v); });
        sync(from, p.doc);
        p.doc.defaultView.run(new FEvent("pagehide"), "bubble");
      } else browserHide(p);
      rows[who] = [...sent];
      await new Promise(r => setTimeout(r, 300)); // past the delayed commit: no flush of its own follows here
      t.dispose();
    }
    review.pagehideTrust = rows;
  }
  { // Undo puts a prefilled date back, last part first; the widget's month write moves the year (INFERRED): the date reads 03/2019,
    // not the 03/2018 it held before Fill. Not restored: manual, and Fill's record and outline stay. The control widget restores.
    const rows: Record<string, unknown> = {};
    for (const moves of [false, true]) {
      const p = page(mk({ counters: [3], eduCounters: [], prefill: { "workExperience-3--startDate": "2018-03" }, ...(moves ? { monthSetsYear: "2019" } : {}) }));
      const from = p.we[0]!.from;
      beginFill();
      await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date" && x.els[0] === from.parts[0]), bankWith(), B_HOST, { host: B_HOST, overwrite: true });
      const afterFill = box(from);
      const rep = await undoFill();
      rows[moves ? "moves" : "control"] = { afterFill, rep, afterUndo: box(from), outlined: p.doc.querySelector("[data-vani-fill]") !== null };
    }
    review.wrongRestore = rows;
  }
  { // The person finishes From while Fill writes To (the read is deferred); the page then hides From without clearing it, and the
    // person presses Save: Save's scan does not fold a hidden date, so its deferred read stays and is read: From is sent.
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const from = p.we[0]!.from, to = p.we[0]!.to;
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date" && x.els[0] !== from.parts[0]);
    let atSave: string[] = [];
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r.els[0] === to.parts[0], hold: async () => {
      enter(p.doc, from, "2018-07", "type", "offscreen");
      await new Promise(r => setTimeout(r, 30));
      from.field.css.display = "none";
      await t.flush("save", true);
      atSave = sent.filter(s => s.startsWith("Work Experience From"));
    } });
    review.hiddenDuringSave = { atSave };
    t.dispose();
  }
  { // Save pressed while Fill holds a date it wrote (its read is deferred); before the pass ends the page puts a new step in place
    // with a prefilled question the person never touched. The pass-end re-run reads only the deferred date: the new step's prefill
    // is not captured. The control: a Save the person presses on the new step does capture it.
    const p = page(mk({}));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const from = p.we[0]!.from;
    const refs = scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date");
    beginFill();
    await fillAll(refs, bankWith(), B_HOST, { host: B_HOST, early: r => r.els[0] === from.parts[0], hold: async () => {
      await t.flush("save", true);
      const input = p.doc.el("input", { id: "st-team", name: "st-team", type: "text" }) as FInput;
      input.value = "Synthetic Team";
      p.doc.body.append(p.doc.el("div", { class: "question" }, p.doc.el("label", { for: "st-team" }, "Team name"), input));
    } });
    await new Promise(r => setTimeout(r, 80));
    const afterPass = sent.filter(s => s.startsWith("Team name"));
    await t.flush("save", true);
    review.saveScope = { afterPass, control: sent.filter(s => s.startsWith("Team name")) };
    t.dispose();
  }
  { // A Workday date left as neither Fill's nor as before (INFERRED widgets: a year that takes no key, Backspace ignored, a month write
    // that moves the year) is nobody's. (a) The person clicked a prefilled From (no change), Fill's overwrite fails partway and so does
    // its put-back: Next sends nothing. Undo: Fill's write holds, Undo's put-back leaves a mix: the Next after Undo sends nothing.
    const rows: Record<string, unknown> = {};
    const cases = [["yearIgnores", { yearIgnores: true }], ["yearIgnores+keysOnly", { yearIgnores: true, keysOnly: true }], ["yearResetsMonth+keysOnly", { yearResetsMonth: true, keysOnly: true }], ["monthSetsYear+keysOnly", { monthSetsYear: "2030", keysOnly: true }]] as const;
    for (const [name, o] of cases) {
      const p = page(mk({ prefill: { "workExperience-3--startDate": "2018-07" }, ...o }));
      const sent: string[] = [];
      const t = attribution(p, sent);
      const w = p.we[0]!.from;
      p.doc.activeElement = w.parts[0]!; userEvent(w.parts[0]!, "pointerdown"); userEvent(w.parts[0]!, "click"); userEvent(w.parts[0]!, "focusout");
      beginFill();
      const outs = await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date" && x.els[0] === w.parts[0]), bankWith(), B_HOST, { host: B_HOST, overwrite: true });
      const afterFill = box(w);
      await new Promise(r => setTimeout(r, 30));
      userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); await new Promise(r => setTimeout(r, 150));
      const atNext = [...sent];
      const rep = await undoFill();
      const afterUndo = box(w);
      await new Promise(r => setTimeout(r, 30));
      userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); await new Promise(r => setTimeout(r, 150));
      rows[name] = { outcome: outs.map(x => x.filled ? "filled" : x.reason ?? ""), afterFill, atNext, rep, afterUndo, afterUndoNext: sent.slice(atNext.length) };
      t.dispose();
    }
    review.mixedDate = rows;
  }
  { // (b) The person's own typed date, sent at Next; then Fill's overwrite fails and leaves a mix: the mix is never sent. (c) The person
    // then enters the date again, properly: their own, sent at the next Next.
    const p = page(mk({ yearIgnores: true, keysOnly: true }));
    const sent: string[] = [];
    const t = attribution(p, sent);
    const w = p.we[0]!.from;
    const own = (iso: string): void => {
      // The year part takes no script key (yearIgnores; Backspace is ignored too, keysOnly); the person's own typing reaches it as native input (value and a trusted input).
      w.roles.forEach((r, i) => {
        const input = w.parts[i]!;
        userEvent(w.displays[i]!, "pointerdown"); userEvent(w.displays[i]!, "click"); p.doc.activeElement = input;
        const v = r === "year" ? iso.slice(0, 4) : iso.slice(5, 7);
        if (r === "year") { w.typed[i] = v; input.value = held(r, v); sync(w, p.doc); userEvent(input, "input", { inputType: "insertText", data: v }); userEvent(input, "keyup", { key: v.slice(-1) }); }
        else for (const ch of v) typeKey(p.doc, input, ch);
        userEvent(input, "focusout");
      });
    };
    const step = async (): Promise<string[]> => { const n = sent.length; await new Promise(r => setTimeout(r, 30)); userEvent(p.next, "pointerdown"); userEvent(p.next, "click"); await new Promise(r => setTimeout(r, 150)); return sent.slice(n); };
    own("2018-07");
    const typedBox = box(w);
    const first = await step();
    beginFill();
    const outs = await fillAll(scanForm(p.doc as unknown as ParentNode).refs.filter(x => x.widget === "split-date" && x.els[0] === w.parts[0]), bankWith(), B_HOST, { host: B_HOST, overwrite: true });
    const afterFill = box(w);
    const mixed = await step();
    own("2020-02");
    const again = await step();
    review.mixedOwn = { typedBox, first, outcome: outs.map(x => x.filled ? "filled" : x.reason ?? ""), afterFill, mixed, retyped: box(w), again };
    t.dispose();
  }
  { // The half-date notice is said alongside a refusal, a failure and a full bank.
    const base = { added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0, reason: "next", failed: false, notSent: 0, incompleteDates: 1 };
    review.notice = [
      flushNotice({ ...base, refused: "the host is disabled" }),
      flushNotice({ ...base, failed: true }),
      flushNotice({ ...base, skippedFull: 2 }),
      flushNotice({ ...base, added: 1 }),
      flushNotice(base),
      flushNotice({ ...base, incompleteDates: 0, reason: "route change" }),
    ];
  }
  { // Display-only Workday dates: keys update displays[i].textContent while input.value stays "".
    // 1) scanForm and readRefValue read displayed digits (and [] for masked/half-filled or stale input.value over cleared display).
    const pScan = page(mk({ displayOnly: true, counters: [3], eduCounters: [] }));
    const wScan = pScan.we[0]!.from;
    const refEmpty = scanForm(pScan.doc as unknown as ParentNode).refs.find(r => r.widget === "split-date" && r.info.automationId === "formField-startDate")!;
    const emptyScan = refEmpty.info.value;
    const emptyRead = readRefValue(refEmpty);
    enter(pScan.doc, wScan, "2019-05", "type", "offscreen");
    const refFilled = scanForm(pScan.doc as unknown as ParentNode).refs.find(r => r.widget === "split-date" && r.info.automationId === "formField-startDate")!;
    const filledScan = refFilled.info.value;
    const filledRead = readRefValue(refFilled);
    const filledValues = wScan.parts.map(x => x.value);
    const filledDisplays = wScan.displays.map(d => d.textContent);
    // Stale input.value under a cleared display box must not hide the clear.
    wScan.parts[0]!.value = "5";
    wScan.parts[1]!.value = "2019";
    wScan.displays[0]!.textContent = "MM";
    wScan.displays[1]!.textContent = "YYYY";
    const staleClearedRead = readRefValue(refFilled);

    // 2) Capture on a display-only keys widget sends all entered dates.
    const capDisplayOnly = view(await capture(base({ behaviour: "keys", layout: "offscreen", displayOnly: true }), enterAll("type", "offscreen")));

    // 3) evaluateWrites: after fill on display-only widget -> held: true; after clearing display boxes -> held: false.
    const pEval = page(mk({ displayOnly: true, counters: [3], eduCounters: [] }));
    const wEval = pEval.we[0]!.from;
    const evalRefs = scanForm(pEval.doc as unknown as ParentNode).refs.filter(r => r.widget === "split-date");
    const evalFrom = evalRefs.find(r => r.info.automationId === "formField-startDate")!;
    const evalMatch = matchField(evalFrom.info, bankWith(), B_HOST, Date.parse("2026-12-05T00:00:00Z"), null)!;
    beginFill();
    const evalFillRes = await fillRef(evalFrom, evalMatch, { host: B_HOST });
    const writesAfterFill = evaluateWrites(evalRefs);
    const evalValuesAfterFill = wEval.parts.map(x => x.value);
    // Clear display boxes back to mask while input.value remains "".
    wEval.displays[0]!.textContent = "MM";
    wEval.displays[1]!.textContent = "YYYY";
    const writesAfterClear = evaluateWrites(evalRefs);

    // 4) undoFill after a manual display edit on a display-only widget preserves the manual edit.
    const pUndo = page(mk({ displayOnly: true, counters: [3], eduCounters: [] }));
    const wUndo = pUndo.we[0]!.from;
    const undoFrom = scanForm(pUndo.doc as unknown as ParentNode).refs.find(r => r.widget === "split-date" && r.info.automationId === "formField-startDate")!;
    const undoMatch = matchField(undoFrom.info, bankWith(), B_HOST, Date.parse("2026-12-05T00:00:00Z"), null)!;
    beginFill();
    const undoFillRes = await fillRef(undoFrom, undoMatch, { host: B_HOST });
    // User manually edits the date via keys (displayOnly keeps input.value empty).
    enter(pUndo.doc, wUndo, "2018-07", "type", "offscreen");
    const beforeUndo = { values: wUndo.parts.map(x => x.value), displays: wUndo.displays.map(d => d.textContent), read: readRefValue(undoFrom) };
    const undoRep = await undoFill();
    const afterUndo = { values: wUndo.parts.map(x => x.value), displays: wUndo.displays.map(d => d.textContent), read: readRefValue(undoFrom) };

    out.displayOnly = {
      scan: { emptyScan, emptyRead, filledScan, filledRead, filledValues, filledDisplays, staleClearedRead },
      capture: capDisplayOnly,
      readback: { filled: evalFillRes.filled, valuesAfterFill: evalValuesAfterFill, afterFill: writesAfterFill, afterClear: writesAfterClear },
      undo: { filled: undoFillRes.filled, beforeUndo, rep: undoRep, afterUndo },
    };
  }
  out.review = review;
}

console.log(JSON.stringify(out));
