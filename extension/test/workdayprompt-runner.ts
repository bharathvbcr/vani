// In-browser checks for Workday's search-and-pick prompts, run by opening test/workdayprompt.html (a synthetic page that
// behaves as a live Workday page was observed to; invented values only). Real scan, real fill, real events: the fake-DOM
// twin is workdayprompt.test.ts. Writes PASS/FAIL lines into #results and sets document.title.
import { readRefValue, scanForm } from "../src/extract";
import { beginFill, fillRef, peekLazyOptions, undoFill } from "../src/fill";
import { auditForm } from "../src/formaudit";
import { createTracker } from "../src/tracker";
import { type FieldInfo, emptyBank } from "../src/types";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const sleep = (ms: number) => new Promise<void>(r => setTimeout(r, ms));
const wdlog = (window as unknown as { __wdlog: string[] }).__wdlog;
const wdOpen = (window as unknown as { __wdOpen(name: string, q: string): void }).__wdOpen;
const J = (v: unknown): string => JSON.stringify(v);

const box = (name: string): HTMLElement => document.querySelector<HTMLElement>('[data-wd="' + name + '"]')!;
const input = (name: string): HTMLInputElement => box(name).querySelector<HTMLInputElement>("input[data-uxi-widget-type=selectinput]")!;
const chips = (name: string): string[] => [...box(name).querySelectorAll<HTMLElement>("[data-automation-id=selectedItem] [data-automation-label]")].map(p => p.dataset["automationLabel"]!);
const popups = (): number => document.querySelectorAll("[data-automation-id=responsiveMonikerPrompt]").length;
const answer = (key: string, value: string[]) => ({ key, labels: [], kind: "select" as const, value, sensitivity: "standard" as const, signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false });
const m = (key: string, value: string[]) => ({ answer: answer(key, value), via: "label" as const, score: 0.9, value, review: false });
const refOf = (name: string) => scanForm(document).refs.find(r => r.els[0] === input(name))!;

async function main(): Promise<void> {
  // --- scan ---
  const scan = scanForm(document);
  const labels = scan.refs.map(r => r.info.label);
  check("scan: the four prompts are four fields, labelled by their <label for>", scan.refs.length === 4 && J(labels) === J(["How Did You Hear About Us?", "Field of Study", "Type to Add Skills", "Referral Source"]), J(labels));
  check("scan: kind select, widget combobox (not text/native)", scan.refs.every(r => r.info.kind === "select" && r.widget === "combobox"), J(scan.refs.map(r => [r.info.kind, r.widget])));
  check("scan: the value is the chips (two skills), empty elsewhere", J(scan.refs.map(r => r.info.value)) === J([[], [], ["Skill Alpha", "Skill Beta"], []]), J(scan.refs.map(r => r.info.value)));
  check("scan: multi is open until a popup says single; more than one chip is multi", J(scan.refs.map(r => r.info.multi === true)) === J([true, true, true, true]), J(scan.refs.map(r => r.info.multi)));
  check("scan: the required prompt is required", scan.refs[0]!.info.required === true && scan.refs[2]!.info.required === false);

  wdOpen("skills", "");
  const withPopup = scanForm(document);
  check("scan: an open popup (its listbox, radios, checkboxes) adds no field", withPopup.refs.length === 4 && popups() === 1, withPopup.refs.length + " fields, " + popups() + " popups");
  document.querySelector("[data-uxi-widget-type=prompt]")!.parentElement!.remove();

  // --- text left in the box is not a value ---
  input("source").value = "Example Job Board";
  const junk = refOf("source");
  check("scan: text in the search box is not the value, and a required prompt holding only text is empty at the step",
    junk.info.value.length === 0 && readRefValue(junk).length === 0 && auditForm([junk]).missed.some(x => x.reason === "empty_required"), J(auditForm([junk]).missed));
  input("source").value = "";

  // --- fills ---
  beginFill();
  const peeked = await peekLazyOptions([refOf("source")]);
  check("review peek does not open a prompt", peeked.size === 0 && popups() === 0 && wdlog.length === 0, J(wdlog));

  const a = await fillRef(refOf("source"), m("source", ["Example Job Board"]));
  check("fill single: exact leaf is a green fill confirmed by the chip", a.filled === true && a.review === false && J(chips("source")) === J(["Example Job Board"]), J(a) + " " + J(chips("source")));
  check("fill single: the search box is empty and no popup is left", input("source").value === "" && popups() === 0 && document.activeElement !== input("source"), "value=" + input("source").value + " popups=" + popups());
  check("fill single: the page saw Enter, then a mousedown-click pick", wdlog.includes("enter:source") && wdlog.includes("pick:Example Job Board") && !wdlog.includes("ignored-click-without-mousedown"), J(wdlog));
  check("audit: the required prompt now holds its answer", !auditForm([refOf("source")]).missed.some(x => x.reason === "empty_required"));
  const again = await fillRef(refOf("source"), m("source", ["Example Careers Page"]));
  check("fill single: a field already holding a chip is left alone (has_value)", again.filled === false && again.reason === "has_value" && J(chips("source")) === J(["Example Job Board"]), J(again));

  const b = await fillRef(refOf("study"), m("study", ["Example Engineering"]));
  check("fill single: a near option is a yellow fill", b.filled === true && b.review === true && J(chips("study")) === J(["Example Engineering Technology"]), J(b) + J(chips("study")));

  const picks = wdlog.length;
  const d = await fillRef(refOf("referral"), m("referral", ["Example Referral Programme"]));
  check("fill: only categories offered is manual, nothing clicked, text cleared", d.filled === false && d.reason === "manual" && chips("referral").length === 0 && input("referral").value === "" && popups() === 0 && !wdlog.slice(picks).some(l => l.startsWith("pick:")), J(d) + J(wdlog.slice(picks)));
  check("scan: a prompt whose popup said single-select is single from then on, though it holds no chip", refOf("referral").info.multi !== true, J(refOf("referral").info));

  const c = await fillRef(refOf("skills"), m("skills", ["Skill Alpha", "Skill Gamma"]));
  check("fill multi: the chip already there is not clicked (it would be removed), the missing one is added", c.filled === true && c.review === false && J(chips("skills")) === J(["Skill Alpha", "Skill Beta", "Skill Gamma"]) && !wdlog.includes("removed:Skill Alpha"), J(c) + J(chips("skills")) + J(wdlog));
  const c2 = await fillRef(refOf("skills"), m("skills", ["Skill Alpha", "Skill Gamma"]));
  check("fill multi: every wanted value already shown is has_value", c2.filled === false && c2.reason === "has_value", J(c2));

  // --- undo: only what Fill added ---
  const u = await undoFill();
  check("undo: removes the chips Fill added in all three, keeps the ones that were there", J(chips("source")) === "[]" && J(chips("study")) === "[]" && J(chips("skills")) === J(["Skill Alpha", "Skill Beta"]) && u.restored === 3 && u.manual === 0, J(u) + J(chips("skills")));

  // --- the learn-on-submit tracker: a person's own pick in the popup ---
  const sent: FieldInfo[] = [];
  const t = createTracker({
    doc: document, host: "wd.example", getBank: async () => emptyBank(), commitMs: 5,
    isTrusted: ev => (ev as Event & { user?: boolean }).user === true,
    send: async f => { sent.push(...f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },
  });
  const user = (e: Element, type: string): void => { const ev = new MouseEvent(type, { bubbles: true, cancelable: true }); Object.assign(ev, { user: true }); e.dispatchEvent(ev); };
  wdOpen("study", "");
  const leaf = [...document.querySelectorAll<HTMLElement>("[data-automation-id=promptLeafNode]")].find(l => l.textContent === "Computer Science")!;
  for (const type of ["mousedown", "mouseup", "click"]) user(leaf, type);
  await sleep(40);
  await t.flush("picked");
  const learned = sent.find(f => f.label === "Field of Study");
  check("tracker: a person's own pick in a prompt popup is learned from the field's chips", !!learned && J(learned.value) === J(["Computer Science"]), J(sent.map(f => [f.label, f.value])));
  t.dispose();

  // --- a hostile page's popup cannot be mistaken for another field's ---
  const stray = document.createElement("div");
  stray.innerHTML = '<div data-automation-id="responsiveMonikerPrompt" data-associated-widget="no-such-box" data-uxi-widget-type="prompt" data-uxi-prompt-type="singleselect"><div data-uxi-widget-type="multiselectlist" data-uxi-multiselectlist-issearch="true"><div role="listbox"><div role="option" data-automation-id="menuItem"><div data-automation-id="promptLeafNode" data-uxi-multiselectlist-isselected="false"><div data-automation-id="promptOption" data-automation-label="Example Careers Page">Example Careers Page</div></div></div></div></div></div>';
  document.body.append(stray);
  let strayClicked = false;
  stray.addEventListener("click", () => { strayClicked = true; });
  const h = await fillRef(refOf("source"), m("source", ["Example Careers Page"]));
  check("fill: a popup tied to some other id is never this field's: its option is not clicked, the real one is", h.filled === true && J(chips("source")) === J(["Example Careers Page"]) && !strayClicked, J(h) + J(chips("source")) + strayClicked);
  stray.remove();

  // A page can wrap the whole form in an element that names itself a popup for one of the fields: a real click anywhere in
  // the form must not mark that field as one the person operated.
  const app = document.getElementById("app")!;
  const wrap = document.createElement("div");
  wrap.setAttribute("data-automation-id", "responsiveMonikerPrompt");
  wrap.setAttribute("data-associated-widget", box("skills").id);
  app.replaceWith(wrap);
  wrap.append(app);
  // the page then writes a value into that field with a script; only a person's touch may make it theirs
  const ul = box("skills").querySelector("ul")!;
  const li = document.createElement("li");
  li.innerHTML = '<div role="option" data-automation-id="selectedItem"><p data-automation-id="promptOption" data-automation-label="Forged Skill">Forged Skill</p></div>';
  ul.append(li);
  const sent2: FieldInfo[] = [];
  const t2 = createTracker({
    doc: document, host: "wd.example", getBank: async () => emptyBank(), commitMs: 5,
    isTrusted: ev => (ev as Event & { user?: boolean }).user === true,
    send: async f => { sent2.push(...f); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },
  });
  for (const type of ["mousedown", "mouseup", "click"]) user(app, type);
  await sleep(40);
  await t2.flush("wrapped");
  check("scan: a form wrapped in a page-made popup is still scanned", scanForm(document).refs.length === 4, String(scanForm(document).refs.length));
  check("tracker: a form wrapped in a page-made popup does not make its field the person's own", !sent2.some(f => f.label === "Type to Add Skills"), J(sent2.map(f => [f.label, f.value])));
  t2.dispose();

  // --- a prompt is never a split phone's code control ---
  const phone = document.createElement("div");
  phone.innerHTML = '<div data-automation-id="formField-phone"><label for="wd-cc">Country Phone Code</label>'
    + '<div id="wd-cc-box" data-uxi-widget-type="multiselect"><div><input id="wd-cc" data-uxi-widget-type="selectinput" autocomplete="off"></div>'
    + '<ul data-automation-id="selectedItemList"></ul></div>'
    + '<label for="wd-pn">Phone Number</label><input id="wd-pn" type="tel"></div>';
  document.body.append(phone);
  const ph = scanForm(document).refs;
  const codeRef = ph.find(r => r.els[0]!.id === "wd-cc");
  const numRef = ph.find(r => r.els[0]!.id === "wd-pn");
  check("scan: a prompt next to a phone number box is not paired into a split phone", !!codeRef && codeRef.widget === "combobox" && !!numRef && numRef.widget === "native" && !ph.some(r => r.widget === "split-phone"), J(ph.map(r => [r.info.label, r.widget])));
  if (numRef) {
    const out = await fillRef(numRef, m("phone", ["+1 555 010 0100"]));
    check("fill: the phone number box is filled alone and the prompt is not typed into", out.filled === true && (document.getElementById("wd-cc") as HTMLInputElement).value === "", J(out));
  }
  phone.remove();

  // --- an unlabelled role=group radio group inside a section fieldset keeps the label it had, not the section's legend ---
  const grp = document.createElement("div");
  // deeper than the five levels a question is looked for above a control, so only the legend of the fieldset could name it
  grp.innerHTML = '<fieldset><legend>Section Legend Text</legend>' + "<div>".repeat(6) + '<div role="group">'
    + '<label><input type="radio" name="wd-gx" value="a"> Option A</label><label><input type="radio" name="wd-gx" value="b"> Option B</label></div>' + "</div>".repeat(6) + '</fieldset>';
  document.body.append(grp);
  const gr = scanForm(document).refs.find(r => r.els[0]!.getAttribute("name") === "wd-gx");
  check("scan: a radio group inside a section fieldset is not relabelled as the section's legend", !!gr && gr.info.label !== "Section Legend Text" && gr.info.label === "wd gx", J(gr?.info.label));
  grp.remove();
}

main().catch(e => { check("workday prompt page ran to the end", false, String(e && (e as Error).stack || e)); }).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " workday prompt checks";
});
