// In-browser checks for the dock's avoidance of the page's controls, run by opening test/dockavoid.html (a synthetic page with a
// sticky footer holding Next at the bottom right; invented values only). The real kit, the real layout: the fake-DOM twin of the
// placement math is pageui.test.ts. Writes PASS/FAIL lines into #results and sets document.title.
import { mountUi, notice, panel, type PanelHandle, type Ui } from "../src/pageui";

const lines: string[] = [];
let failed = 0;
function check(name: string, ok: boolean, detail = ""): void {
  if (!ok) failed++;
  lines.push((ok ? "PASS " : "FAIL ") + name + (ok || !detail ? "" : " :: " + detail));
}
const sleep = (ms: number) => new Promise<void>(r => setTimeout(r, ms));
async function until(fn: () => boolean, ms = 6000): Promise<boolean> {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (fn()) return true;
    await sleep(100);
  }
  return fn();
}
const J = (v: unknown): string => JSON.stringify(v);

interface Rect { left: number; top: number; right: number; bottom: number }
const rectOf = (e: Element): Rect => { const r = e.getBoundingClientRect(); return { left: r.left, top: r.top, right: r.right, bottom: r.bottom }; };
const meets = (a: Rect, b: Rect): boolean => Math.min(a.right, b.right) - Math.max(a.left, b.left) > 0 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 0;
/** What the dock covers: its notices and cards. */
function footprint(ui: Ui): Rect | null {
  const rs = [...Array.from(ui.notices.children), ...Array.from(ui.dock.children)].map(rectOf).filter(r => r.right > r.left && r.bottom > r.top);
  if (rs.length === 0) return null;
  return { left: Math.min(...rs.map(r => r.left)), top: Math.min(...rs.map(r => r.top)), right: Math.max(...rs.map(r => r.right)), bottom: Math.max(...rs.map(r => r.bottom)) };
}
/** Wait until the dock has stopped moving (its corner moves are a 0.2 s CSS transition): a rectangle read mid-flight is no placement. */
async function stable(ui: Ui, ms = 400): Promise<void> {
  const end = Date.now() + 6000;
  let last = J(footprint(ui));
  while (Date.now() < end) {
    await sleep(ms);
    const now = J(footprint(ui));
    if (now === last) return;
    last = now;
  }
}
const stackOf = (ui: Ui): Element => ui.root.querySelector(".stack")!;
const yielded = (ui: Ui): boolean => stackOf(ui).hasAttribute("data-yield");
const next = (): HTMLElement => document.getElementById("next")!;
const footer = (): HTMLElement | null => document.getElementById("footer");
const footerHtml = footer()!.outerHTML;
const fakeFooterBack = (): void => { if (!footer()) { const t = document.createElement("template"); t.innerHTML = footerHtml; document.body.append(t.content); } };

function build(ui: Ui, minimized: (m: boolean) => void): PanelHandle {
  const p = panel(document, {
    name: "Vani", portal: { text: "Example Portal", tone: "ok" }, shortcut: "Alt+F",
    onFill: () => {}, onSave: () => {}, onClear: () => {}, onSuggest: () => {}, onReview: () => {}, onUndo: () => {}, onClose: () => {},
    onMinimize: minimized
  });
  p.setStatus("Ready", "3 fields");
  ui.dock.append(p.el);
  ui.drag(p.dragHandle);
  return p;
}

/**
 * The footer as read live on the owner's page, in a viewport of exactly 1319x913 (live.ts sets it): a sticky div[data-automation-id=pageFooter]
 * at left 148, top 616, right 1172, bottom 697, holding Back (left 882, top 633) and Save and Continue (left 994, top 633). The runner FAILs
 * first if the fixture does not reproduce those numbers, so a green run cannot be a different geometry. The buttons' own sizes are the fixture's.
 */
async function liveFooter(): Promise<void> {
  document.body.classList.add("live");
  const spacer = document.createElement("div");
  spacer.style.height = "1300px";
  footer()!.before(spacer);
  footer()!.setAttribute("data-automation-id", "pageFooter");
  const back = document.getElementById("back")!;
  back.setAttribute("data-automation-id", "pageFooterBackButton");
  next().setAttribute("data-automation-id", "pageFooterNextButton");
  next().textContent = "Save and Continue";
  window.scrollTo(0, 0);
  await sleep(100);
  const f = rectOf(footer()!), b = rectOf(back), n = rectOf(next());
  check("fixture: the viewport is the live 1319x913", window.innerWidth === 1319 && window.innerHeight === 913, J([window.innerWidth, window.innerHeight]));
  check("fixture: the footer is sticky, at left 148 top 616 right 1172 bottom 697 (not at the viewport bottom)", getComputedStyle(footer()!).position === "sticky" && f.left === 148 && f.top === 616 && f.right === 1172 && f.bottom === 697, J(f));
  check("fixture: Back is at left 882 top 633 and Save and Continue at left 994 top 633", b.left === 882 && b.top === 633 && n.left === 994 && n.top === 633, J({ b, n }));

  const minimized: boolean[] = [];
  const ui = mountUi(document);
  const p = build(ui, m => minimized.push(m));
  ui.notices.append(notice(document, "Applied to Example Co?", { label: "Yes", onClick: () => {} }, { label: "No", onClick: () => {} }));
  const settled = await until(() => { const d = footprint(ui); return !!d && !meets(d, rectOf(next())) && !meets(d, rectOf(back)); });
  check("live footer: the dock settles clear of both buttons", settled, J({ dock: footprint(ui), back: rectOf(back), next: rectOf(next()) }));
  let worst = "";
  for (let i = 0; i < 40; i++) {
    const d = footprint(ui);
    if (!d || meets(d, rectOf(next())) || meets(d, rectOf(back))) worst = J({ at: i * 100, dock: d });
    await sleep(100);
  }
  check("live footer: over four seconds (timer, scroll and mutation rechecks included) the dock never covers Back or Save and Continue", worst === "", worst);
  for (const e of [back, next()]) {
    const r = rectOf(e);
    const hit = document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2);
    check("live footer: a click at the centre of " + (e.textContent ?? "") + " reaches it, not the Vani host", hit === e, String(hit && (hit as HTMLElement).outerHTML.slice(0, 80)));
  }
  check("live footer: the sticky footer was not taken for a bar (the dock is not lifted above its top)", (() => { const d = footprint(ui); return !!d && d.bottom > rectOf(footer()!).top - 1 || !!d && d.left > rectOf(footer()!).right; })(), J(footprint(ui)));
  check("live footer: auto placement neither folds the panel nor touches the minimised state", !yielded(ui) && !p.el.hasAttribute("data-min") && minimized.length === 0);
  ui.destroy();

  // dragged to a spot (bottom 120: the panel spans y 613..793) over Save and Continue (633..673): folded, as the person's spot is never moved; the pill (743..793) covers neither button
  const ui2 = mountUi(document, { getPos: () => ({ right: 100, bottom: 120 }), setPos: () => {} });
  const p2 = build(ui2, () => {});
  p2.fill.focus(); // a button of the panel has focus (a click on Fill, say): that must not hold the fold off
  check("live footer, dragged: the panel's Fill button has focus inside the shadow root", ui2.root.activeElement === p2.fill, String(ui2.root.activeElement));
  const folded = await until(() => yielded(ui2));
  check("live footer, dragged over Save and Continue: the panel folds although a button of it has focus", folded, J(footprint(ui2)));
  check("live footer, dragged: the focus went to the panel's expand button, not to the page's body", ui2.root.activeElement === p2.minimize && document.activeElement !== document.body, String(ui2.root.activeElement) + " / " + String(document.activeElement));
  const pill = footprint(ui2);
  check("live footer, dragged: the pill covers neither button", !!pill && !meets(pill, rectOf(next())) && !meets(pill, rectOf(back)), J(pill));
  ui2.destroy();
}

async function main(): Promise<void> {
  if (location.search === "?live") { await liveFooter(); return; }
  // --- placement: the dock is not on top of Next, and Next is what a click at its centre reaches ---
  let minimizedCalls: boolean[] = [];
  const ui = mountUi(document);
  const p = build(ui, m => minimizedCalls.push(m));
  ui.notices.append(notice(document, "Applied to Example Co?", { label: "Yes", onClick: () => {} }, { label: "No", onClick: () => {} }));
  const cleared = await until(() => { const f = footprint(ui); return !!f && !meets(f, rectOf(next())) && !meets(f, rectOf(document.getElementById("back")!)); });
  await stable(ui);
  const f1 = footprint(ui);
  check("sticky footer: the dock (panel and notice) does not meet Next or Back", cleared && !!f1 && !meets(f1, rectOf(next())) && !meets(f1, rectOf(document.getElementById("back")!)), J({ dock: f1, next: rectOf(next()) }));
  const c = rectOf(next());
  const hit = document.elementFromPoint((c.left + c.right) / 2, (c.top + c.bottom) / 2);
  check("sticky footer: a click at the centre of Next reaches Next, not the Vani host", hit === next(), String(hit && (hit as HTMLElement).outerHTML.slice(0, 80)));
  const fr = rectOf(footer()!);
  check("sticky footer: the dock sits just above the footer and keeps the right side", !!f1 && f1.bottom <= fr.top + 0.5 && f1.bottom >= fr.top - 40 && Math.abs(document.documentElement.clientWidth - f1.right - 16) < 1.5, J({ f1, fr, vw: document.documentElement.clientWidth }));
  check("sticky footer: the dock is fully on screen", !!f1 && f1.left >= 0 && f1.top >= 0 && f1.right <= document.documentElement.clientWidth && f1.bottom <= document.documentElement.clientHeight, J(f1));
  check("auto placement does not fold the panel or touch the minimised state", !yielded(ui) && !p.el.hasAttribute("data-min") && minimizedCalls.length === 0);

  // --- the footer goes away (a step change): the dock returns to the corner ---
  footer()!.remove();
  const home = await until(() => { const f = footprint(ui); return !!f && Math.abs(document.documentElement.clientHeight - f.bottom - 16) < 1.5; });
  check("footer gone: the dock is back in the bottom-right corner", home, J(footprint(ui)));
  fakeFooterBack();
  const lifted = await until(() => { const f = footprint(ui); return !!f && !meets(f, rectOf(next())); });
  check("footer back (a new step): the dock lifts clear of Next again", lifted, J(footprint(ui)));

  // --- a primary action with no bar: Next as a plain button in the corner makes the dock move to another corner ---
  footer()!.remove();
  const loose = document.createElement("button");
  loose.id = "loose-next"; loose.type = "button"; loose.textContent = "Save and Continue";
  loose.setAttribute("style", "position:absolute;right:40px;top:" + (window.innerHeight - 70) + "px;width:150px;height:40px");
  document.body.append(loose);
  const moved = await until(() => { const f = footprint(ui); return !!f && !meets(f, rectOf(loose)); });
  check("a primary action in the corner (no bar): the dock moves clear of it", moved, J({ dock: footprint(ui), button: rectOf(loose) }));
  const hit2 = document.elementFromPoint(rectOf(loose).left + 5, rectOf(loose).top + 5);
  check("that button is reachable at its corner", hit2 === loose);
  loose.remove();
  ui.destroy();
  check("destroy removes the host", !document.querySelector("[data-vani-ui]"));

  // --- a dragged position is the person's: the panel folds instead of moving, and returns ---
  fakeFooterBack();
  minimizedCalls = [];
  const ui2 = mountUi(document, { getPos: () => ({ right: 20, bottom: 20 }), setPos: () => {} });
  const p2 = build(ui2, m => minimizedCalls.push(m));
  const rulesText = (): string => ui2.root.querySelectorAll("style")[1]!.textContent ?? "";
  const folded = await until(() => yielded(ui2));
  check("dragged over Next: the panel folds to its pill", folded, J(footprint(ui2)));
  const fp = footprint(ui2);
  check("the pill is the header's width, not the 380 px card", !!fp && fp.right - fp.left < 300, J(fp));
  check("the dragged position was not moved", rulesText().includes("right: 20px") && rulesText().includes("bottom: 20px"), rulesText());
  check("a fold by the kit is not the person's minimise: no onMinimize, no data-min", minimizedCalls.length === 0 && !p2.el.hasAttribute("data-min"));
  check("nothing in the dock took keyboard focus", (ui2.root as ShadowRoot).activeElement === null && document.activeElement === document.body);
  footer()!.remove();
  const back = await until(() => !yielded(ui2) && (footprint(ui2)?.right ?? 0) - (footprint(ui2)?.left ?? 0) > 300);
  check("footer gone: the panel is expanded again at the same spot", back && rulesText().includes("right: 20px"), J(footprint(ui2)));
  check("still no onMinimize call", minimizedCalls.length === 0);

  // --- the person expands a folded panel over Next: it stays open ---
  fakeFooterBack();
  const folded2 = await until(() => yielded(ui2));
  check("footer back: folded again", folded2);
  p2.minimize.click();
  check("the minimise button on a folded panel expands it, leaving the remembered state alone", !yielded(ui2) && minimizedCalls.length === 0 && !p2.el.hasAttribute("data-min"));
  await sleep(2200);
  check("a panel the person expanded stays open over Next (the safety recheck does not refold it)", !yielded(ui2));

  // --- minimised by the person: the card is the pill too ---
  p2.minimize.click();
  check("the person's minimise reaches onMinimize", J(minimizedCalls) === J([true]) && p2.el.hasAttribute("data-min"));
  const pill = footprint(ui2);
  check("minimised: the card is as wide as its header", !!pill && pill.right - pill.left < 300, J(pill));
  p2.minimize.click();
  const wide = footprint(ui2);
  check("expanded again: the full width is back", !!wide && wide.right - wide.left > 300, J(wide));
  ui2.destroy();
}

main().catch(e => { check("dock avoidance page ran to the end", false, String(e && (e as Error).stack || e)); }).finally(() => {
  document.getElementById("results")!.textContent = lines.join("\n");
  document.title = (failed ? "FAIL " + failed : "PASS " + lines.length) + " dock avoidance checks";
});
