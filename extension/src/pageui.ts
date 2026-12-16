// One in-page UI kit for everything the content script puts on a job page: a single closed shadow root
// styled with the toolbar popup's design tokens, with three layers (dock, notices, overlay).
// Pure: the DOM is reached only through the Document passed in, and page-derived text only ever goes in
// through textContent. No inline style attributes (hidden uses the [hidden] attribute, positions are rules in a
// <style> inside the shadow root), no web-accessible resources, and no non-ASCII characters in this file.

import { renderTokenCss } from "./tokens";

const SVG_NS = "http://www.w3.org/2000/svg";
const HOST_ATTR = "data-vani-ui";

/** Longest text any builder writes into one node. Page text is untrusted and unbounded; this bounds it. */
export const MAX_TEXT = 400;
const MAX_COORD = 20000;

export const PAGE_CSS = [
  renderTokenCss(":host", { extraRootDecls: ["all: initial;"] }),
  "* { box-sizing: border-box; }",
  "[hidden] { display: none !important; }",
  ".stack { position: fixed; right: 16px; bottom: 16px; z-index: 2147483647; display: flex; flex-direction: column;",
  "  align-items: flex-end; gap: var(--s2); width: min(380px, calc(100vw - 32px)); max-height: calc(100vh - 32px);",
  "  overflow-y: auto; overscroll-behavior: contain;",
  "  font: 13px/1.5 -apple-system, BlinkMacSystemFont, \"Segoe UI\", Roboto, system-ui, sans-serif; letter-spacing: -0.005em;",
  "  color: var(--text); pointer-events: none; }",
  ".stack > * { pointer-events: auto; width: 100%; flex-shrink: 0; }",
  ".stack { transition: right 0.2s cubic-bezier(0.4, 0, 0.2, 1), bottom 0.2s cubic-bezier(0.4, 0, 0.2, 1); }",
  ".stack[data-drag] { transition: none; }",
  // The dock holds the panel and its cards; a folded panel (the pill) is as wide as its header, at the stack's edge.
  ".dock { display: flex; flex-direction: column; align-items: flex-end; }",
  ".stack[data-side=\"left\"] .dock { align-items: flex-start; }",
  ".dock > * { width: 100%; }",
  ".dock > .panel[data-min], .stack[data-yield] .dock > .panel { width: auto; max-width: 100%; }",
  ".stack[data-yield] .extra, .stack[data-yield] .panel .body { display: none; }",
  ".stack[data-yield] .panel .card-head { margin-bottom: 0; }",
  ".notices { display: flex; flex-direction: column; gap: var(--s2); }",
  ".notices:empty { display: none; }",
  ".overlay { position: fixed; inset: 0; z-index: 2147483647; pointer-events: none; font: 13px/1.5 -apple-system, BlinkMacSystemFont, \"Segoe UI\", Roboto, system-ui, sans-serif; color: var(--text); }",
  ".overlay > * { pointer-events: auto; }",
  ".card { background: var(--surface-card); border: 1px solid var(--border); border-radius: var(--radius); padding: var(--s3); margin-bottom: 0; box-shadow: var(--shadow); }",
  ".card-head { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); margin-bottom: var(--s2); }",
  ".card-title { margin: 0; font-size: 12px; font-weight: 700; color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }",
  ".card-note { margin: var(--s2) 0 0; font-size: 12px; color: var(--muted); }",
  ".card-actions { display: flex; align-items: center; flex-wrap: wrap; gap: var(--s2); }",
  ".panel { padding: var(--s3); }",
  ".panel .card-head { margin-bottom: var(--s2); }",
  ".panel[data-min] .body { display: none; }",
  ".quick-fill { display: none; }",
  ".panel[data-min] .quick-fill, .stack[data-yield] .panel .quick-fill { display: inline-flex; }",
  ".panel[data-min] .card-head { margin-bottom: 0; }",
  ".drag { display: flex; align-items: center; gap: var(--s2); min-width: 0; flex: 1; cursor: grab; user-select: none; }",
  ".drag:active { cursor: grabbing; }",
  ".head-actions { display: flex; align-items: center; gap: var(--s1); }",
  ".status { margin: 0 0 var(--s2); }",
  ".status p { margin: 0; }",
  ".status-main { font-size: 12px; font-weight: 600; color: var(--text); }",
  ".status-sub { font-size: 12px; color: var(--muted); display: flex; align-items: center; gap: var(--s2); flex-wrap: wrap; }",
  ".row { display: flex; gap: var(--s2); align-items: center; margin: var(--s2) 0; flex-wrap: wrap; }",
  ".row > .primary { flex: 1; }",
  ".muted { color: var(--muted); font-size: 12px; }",
  ".ico { width: 16px; height: 16px; flex: none; fill: none; stroke: currentColor; stroke-width: 1.8; stroke-linecap: round; stroke-linejoin: round; }",
  ".badge { display: inline-flex; align-items: center; gap: 4px; padding: 2.5px 8px; border-radius: 9999px; font-size: 11px; font-weight: 600; letter-spacing: -0.01em; white-space: nowrap; }",
  ".badge-ok { background: var(--ok-bg); color: var(--accent-text); border: 1px solid var(--ok-border); }",
  ".badge-rev { background: var(--rev-bg); color: var(--rev-text); border: 1px solid var(--rev-border); }",
  ".badge-ai { background: var(--ai-bg); color: var(--ai-text); border: 1px solid var(--ai-border); }",
  ".badge-muted { background: var(--surface-active); color: var(--muted); border: 1px solid var(--border); }",
  ".badge-danger { background: var(--danger-bg); color: var(--danger-text); border: 1px solid var(--danger-border); }",
  ":where(button) { font: inherit; font-size: 12px; font-weight: 500; padding: 6px 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-control);",
  "  background: var(--surface); color: var(--text); cursor: pointer; display: inline-flex; align-items: center; justify-content: center; gap: 6px;",
  "  max-width: 100%; overflow-wrap: anywhere; transition: all 0.15s cubic-bezier(0.4, 0, 0.2, 1); }",
  ":where(button:hover:not(:disabled)) { background: var(--surface-hover); border-color: var(--border-control-hover); }",
  ":where(button:active:not(:disabled)) { background: var(--surface-active); transform: translateY(1px); }",
  "button:focus-visible, summary:focus-visible, a.stitle:focus-visible, .ssave input[type=\"checkbox\"]:focus-visible { outline: 2px solid var(--accent-text); outline-offset: 2px; }",
  "button:disabled { opacity: 0.5; cursor: default; }",
  "button.primary { background: var(--accent); color: var(--on-accent); border-color: var(--accent); font-weight: 600; }",
  "button.primary:hover:not(:disabled) { background: var(--accent-hover); border-color: var(--accent-hover); }",
  "button.primary:active:not(:disabled) { background: var(--accent-active); border-color: var(--accent-active); }",
  "button.accent { background: var(--ai); color: var(--on-accent); border-color: var(--ai); }",
  "button.accent:hover:not(:disabled) { background: var(--ai-hover); border-color: var(--ai-hover); }",
  "button.accent:active:not(:disabled) { background: var(--ai-active); border-color: var(--ai-active); }",
  "button.danger { background: var(--danger-bg); color: var(--danger-text); border-color: var(--danger-border); }",
  "button.danger:hover:not(:disabled) { background: var(--danger-fill); color: var(--on-accent); border-color: var(--danger-fill); }",
  "button.danger:active:not(:disabled) { background: var(--danger-active); color: var(--on-accent); border-color: var(--danger-active); }",
  "button.sm { padding: 3px 8px; font-size: 11px; border-radius: var(--radius-sm); }",
  ".icon-btn { width: 28px; height: 28px; padding: 0; background: var(--bg); color: var(--muted); }",
  ".icon-btn:hover:not(:disabled) { color: var(--text); background: var(--surface-hover); }",
  ".link-btn { min-width: 24px; min-height: 24px; padding: 2px 4px; border: none; background: none; color: var(--accent-text); font-size: 11px; justify-content: flex-start; text-align: left; }",
  ".link-btn:hover:not(:disabled) { background: none; text-decoration: underline; }",
  ".kbd { font-size: 10px; padding: 1px 5px; border-radius: var(--radius-xs); background: var(--kbd-bg); border: 1px solid var(--kbd-border);",
  "  font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-weight: 600; }",
  "details.card > summary { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); min-height: var(--target-min); cursor: pointer; list-style: none; }",
  "details.card > summary::-webkit-details-marker { display: none; }",
  "details.card > summary > .card-title { flex: 1; }",
  "details.card > summary::after { content: \"\"; width: 6px; height: 6px; flex: none; border-right: 1.5px solid var(--muted); border-bottom: 1.5px solid var(--muted); transform: rotate(-45deg); transition: transform 0.15s ease; }",
  "details.card[open] > summary::after { transform: rotate(45deg); }",
  "details.card > ul { margin: var(--s2) 0 0; padding: var(--s1); list-style: none; max-height: 240px; overflow-y: auto; }",
  "details.card li { padding: 3px 0; font-size: 12px; color: var(--text); overflow-wrap: anywhere; }",
  "details.card li.more { color: var(--muted); }",
  ".notice { display: flex; flex-direction: column; gap: var(--s2); }",
  ".notice p { margin: 0; font-size: 12px; overflow-wrap: anywhere; }",
  ".tip { position: fixed; max-width: min(320px, calc(100vw - 16px)); background: var(--surface-card); border: 1px solid var(--border); border-radius: var(--radius);",
  "  padding: var(--s2) var(--s3); box-shadow: var(--shadow-lg); display: flex; flex-direction: column; gap: var(--s1); align-items: flex-start; }",
  ".tip p { margin: 0; font-size: 12px; overflow-wrap: anywhere; }",
  "@media (prefers-reduced-motion: reduce) { button, details.card > summary::after, .stack { transition: none; } }",
  // Rules for the rows the panel's lists hold (questions, drafts, review, scraped jobs) and the overlay.
  ".extra { display: flex; flex-direction: column; gap: var(--s2); margin-top: var(--s2); }",
  ".extra > :empty { display: none; }",
  ".u li { margin: 0 0 var(--s2); padding: var(--s2); border: 1px solid var(--border); border-radius: var(--radius-sm); background: var(--surface); }",
  ".u li.more { border: 0; background: none; padding: 2px 0; color: var(--muted); }",
  ".u li.bad { color: var(--danger-text); }",
  ".q { font-weight: 600; line-height: 1.35; overflow-wrap: anywhere; }",
  ".chip { display: inline-block; margin-top: var(--s1); font-size: 11px; font-weight: 600; padding: 1px 8px; border-radius: 9999px; background: var(--surface-active); color: var(--muted); }",
  ".chip.on { background: var(--ai-bg); color: var(--ai-text); }",
  ".chip.warn { background: var(--rev-bg); color: var(--rev-text); }",
  ".snip { margin-top: var(--s1); font-size: 12px; color: var(--muted); display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }",
  ".why, .m { margin-top: var(--s1); font-size: 12px; color: var(--muted); overflow-wrap: anywhere; }",
  ".snip, .why, .m, .dr, .sjob, .ssave { user-select: text; }",
  ".h { display: flex; flex-wrap: wrap; gap: var(--s1); margin-top: var(--s2); }",
  ".dr { margin-top: var(--s2); display: flex; flex-direction: column; gap: var(--s2); }",
  ".dr textarea { font: inherit; width: 100%; min-height: 96px; background: var(--bg); color: var(--text); border: 1px solid var(--border-control); border-radius: var(--radius-sm); padding: var(--s2); resize: vertical; }",
  ".dr textarea:focus-visible { outline: 2px solid var(--ai-text); outline-offset: 1px; }",
  ".sjob { display: flex; gap: var(--s2); align-items: flex-start; justify-content: space-between; }",
  ".sjob-main { min-width: 0; flex: 1; }",
  ".stitle { display: block; font-weight: 600; color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-decoration: none; }",
  "a.stitle { min-width: var(--target-min); min-height: var(--target-min); line-height: var(--target-min); }",
  "a.stitle:hover { text-decoration: underline; }",
  "a.stitle:focus-visible { border-radius: var(--radius-xs); outline: 2px solid var(--accent-text); outline-offset: 1px; }",
  ".ssub { font-size: 11px; color: var(--muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }",
  ".ssave { margin-top: var(--s2); display: flex; flex-direction: column; gap: var(--s2); }",
  ".ssave label { display: flex; gap: var(--s1); align-items: center; min-height: var(--target-min); font-size: 12px; }",
  ".ssave input[type=\"checkbox\"]:focus-visible { outline: 2px solid var(--accent-text); outline-offset: 2px; }",
  ".overlay > .tip { pointer-events: auto; }",
  ".sr-only { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); clip-path: inset(50%); white-space: nowrap; border: 0; }",
  "dialog.rv-back { position: fixed; inset: 0; width: 100%; height: 100%; max-width: none; max-height: none; margin: 0; padding: 0; border: 0; background: transparent; color: var(--text); font: inherit; }",
  "dialog.rv-back:not([open]) { display: none; }",
  "dialog.rv-back[open] { display: flex; align-items: center; justify-content: center; }",
  "dialog.rv-back::backdrop { background: var(--scrim); }",
  ".rv-box { display: flex; flex-direction: column; gap: var(--s2); width: min(920px, calc(100% - 48px)); height: min(90vh, calc(100% - 48px)); overflow: hidden; }",
  ".rv-bar { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); }",
  ".rv-pdf { flex: 1; width: 100%; border: 0; background: var(--pdf-bg); }"
].join("\n");

/** Text from the page or a model, bounded and stripped of control characters. */
export function clip(text: unknown, max = MAX_TEXT): string {
  const s = typeof text === "string" ? text : "";
  // eslint-disable-next-line no-control-regex
  const clean = s.replace(/[\u0000-\u001f\u007f]+/g, " ").trim();
  return clean.length > max ? clean.slice(0, Math.max(0, max - 1)) + "\u2026" : clean;
}

function make<K extends keyof HTMLElementTagNameMap>(doc: Document, tag: K, cls?: string, text?: string): HTMLElementTagNameMap[K] {
  const e = doc.createElement(tag);
  if (cls) e.setAttribute("class", cls);
  if (text !== undefined) e.textContent = clip(text);
  return e;
}

export function setHidden(e: HTMLElement, hidden: boolean): void {
  if (hidden) e.setAttribute("hidden", "");
  else e.removeAttribute("hidden");
}

/**
 * A click handler that runs only for a click a person made: a page script can reach the panel's buttons through the DOM events it
 * can dispatch, but never with `isTrusted` set. The check is injectable as the tracker's is (the DOM test page can only script events).
 */
export function trustedClick(onClick: () => void, isTrusted: (ev: Event) => boolean = ev => ev.isTrusted === true): (ev: Event) => void {
  return ev => { if (isTrusted(ev)) onClick(); };
}

function button(doc: Document, cls: string, label: string, onClick?: () => void, trusted?: (ev: Event) => boolean): HTMLButtonElement {
  const b = make(doc, "button", cls, label);
  b.setAttribute("type", "button");
  if (onClick) b.addEventListener("click", trusted ? trustedClick(onClick, trusted) : () => onClick());
  return b;
}

function icon(doc: Document, path: string): Element {
  const svg = doc.createElementNS(SVG_NS, "svg");
  svg.setAttribute("class", "ico");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  const p = doc.createElementNS(SVG_NS, "path");
  p.setAttribute("d", path);
  svg.append(p);
  return svg;
}

function iconButton(doc: Document, label: string, path: string, onClick?: () => void): HTMLButtonElement {
  const b = button(doc, "icon-btn", "", onClick);
  b.setAttribute("aria-label", label);
  b.setAttribute("title", label);
  b.append(icon(doc, path));
  return b;
}

export type BadgeTone = "ok" | "rev" | "ai" | "muted" | "danger";
const TONES: readonly BadgeTone[] = ["ok", "rev", "ai", "muted", "danger"];

/** The class a badge of `tone` carries (a .badge-<tone> rule in PAGE_CSS); an unknown tone is muted. */
export function badgeClass(tone: BadgeTone): string {
  return "badge badge-" + (TONES.includes(tone) ? tone : "muted");
}

export function badge(doc: Document, text: string, tone: BadgeTone = "muted"): HTMLElement {
  return make(doc, "span", badgeClass(tone), text);
}

// ---- keeping clear of the page's controls ----
// The dock sits in a corner, which is where application forms put Next, Save and Continue, Submit and Review. The kit reads the
// rectangles of the page's controls and of its fixed or sticky bars, and this pure function (no DOM, so it can be tested with
// numbers) says where the dock should be: a corner of the viewport, lifted past a bar, or, when nothing is clear or the person put
// the dock somewhere themselves, that the panel should fold to its pill for the time being.

export interface Box { left: number; top: number; right: number; bottom: number }
/** A control on the page: its rectangle in viewport coordinates and how bad it is to cover it. */
export interface AvoidControl { box: Box; weight: number }
export type Corner = "br" | "bl" | "tr" | "tl";
export type Side = "left" | "right";
/** Where the stack goes: right/bottom insets, the one coordinate system every position uses (so one transition animates them all). */
export interface Placement { corner: Corner; side: Side; right: number; bottom: number }
export interface AvoidInput {
  viewport: { width: number; height: number };
  /** What the dock covers: the union of its notices and cards (the pill when folded), not the 380 px stack around it. */
  size: { width: number; height: number };
  /** The stack's own width, which a left corner is measured from. */
  stackWidth: number;
  controls: readonly AvoidControl[];
  /** Rectangles of fixed or sticky elements; the wide ones that sit on the top or bottom edge are bars the dock stays clear of. */
  bars: readonly Box[];
  /** The corner the dock is in (null before the first decision). */
  current: Corner | null;
  /** Set when the person dragged the dock: that spot is theirs, so the answer is only to keep it or to fold the panel. */
  dragged: { right: number; bottom: number; side: Side } | null;
}
export type AvoidDecision =
  | { action: "place"; placement: Placement }
  | { action: "yield" }
  /** Dragged, and the spot covers no primary action. */
  | { action: "clear" }
  /** The input could not be used (no viewport, no size): nothing is decided, nothing changes. */
  | { action: "keep" };

export const DOCK_MARGIN = 16;
/** The most controls one decision weighs: the heaviest ones, so a primary action is never dropped for coming late in the page. */
export const MAX_AVOID_CONTROLS = 300;
const MAX_AVOID_INPUT = 10000;
const MAX_WEIGHT = 1000;
/** A control is weighed by the share of it the dock covers; this is the weight of a primary action (Next, Submit...). */
export const PRIMARY_WEIGHT = 50;
export const CONTROL_WEIGHT = 3;
/** Overlap of a primary action beyond this many pixels, in width and in height, counts as covering it (rounding, not a cover). */
const OVERLAP_SLOP_PX = 1;
/** An element covering more of the viewport than this is a page backdrop or container, not a control, whatever its label. */
const MAX_CONTROL_SHARE = 0.4;
const CORNERS: readonly Corner[] = ["br", "bl", "tr", "tl"];
const CORNER_LABEL: Record<Corner, string> = {
  br: "bottom right",
  bl: "bottom left",
  tr: "top right",
  tl: "top left",
};
const BAR_MAX_SHARE = 0.4;

function validBox(b: Box | undefined | null): b is Box {
  return !!b && Number.isFinite(b.left) && Number.isFinite(b.top) && Number.isFinite(b.right) && Number.isFinite(b.bottom) && b.right > b.left && b.bottom > b.top;
}
function overlapDims(a: Box, b: Box): { w: number; h: number } {
  return { w: Math.min(a.right, b.right) - Math.max(a.left, b.left), h: Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) };
}
const positive = (n: unknown): n is number => typeof n === "number" && Number.isFinite(n) && n > 0;

/** The controls a decision weighs: valid rectangles, finite weights, the heaviest first, at most MAX_AVOID_CONTROLS. */
export function boundControls(controls: readonly AvoidControl[]): AvoidControl[] {
  const ok: AvoidControl[] = [];
  const n = Math.min(controls.length, MAX_AVOID_INPUT);
  for (let i = 0; i < n; i++) {
    const c = controls[i];
    if (c && validBox(c.box) && Number.isFinite(c.weight) && c.weight > 0) ok.push({ box: c.box, weight: Math.min(MAX_WEIGHT, c.weight) });
  }
  return ok.sort((a, b) => b.weight - a.weight).slice(0, MAX_AVOID_CONTROLS);
}

/**
 * What a rectangle covers of the controls: `primary` is how much of the primary actions it covers (the sum of the shares, any
 * overlap past the rounding slop counts, so a corner of Next is covered), `score` the weighted share of every control. A move is
 * decided by `primary` alone; `score` only chooses among corners that tie on it.
 */
export function overlapOf(rect: Box, controls: readonly AvoidControl[]): { score: number; primary: number } {
  let score = 0;
  let primary = 0;
  for (const c of controls) {
    const { w, h } = overlapDims(rect, c.box);
    if (w <= 0 || h <= 0) continue;
    const share = (w * h) / Math.max(1, (c.box.right - c.box.left) * (c.box.bottom - c.box.top));
    score += c.weight * share;
    if (c.weight >= PRIMARY_WEIGHT && w > OVERLAP_SLOP_PX && h > OVERLAP_SLOP_PX) primary += share;
  }
  return { score, primary };
}

function barLifts(vw: number, vh: number, bars: readonly Box[]): { bottom: number; top: number } {
  let bottom = 0;
  let top = 0;
  const n = Math.min(bars.length, MAX_AVOID_CONTROLS);
  for (let i = 0; i < n; i++) {
    const b = bars[i];
    if (!validBox(b) || b.right - b.left < vw * 0.5) continue;
    if (b.bottom >= vh - 2 && b.top >= vh * 0.5 && vh - b.top <= vh * BAR_MAX_SHARE) bottom = Math.max(bottom, vh - b.top);
    else if (b.top <= 2 && b.bottom <= vh * 0.5 && b.bottom <= vh * BAR_MAX_SHARE) top = Math.max(top, b.bottom);
  }
  return { bottom, top };
}

function clampInset(n: number, room: number): number { return Math.min(Math.max(0, room), Math.max(0, n)); }

export interface ViewportSize { width: number; height: number }

/**
 * Clamp a dock right/bottom inset pair to a viewport and dock dimensions.
 * Non-finite coordinates fall back to `fallback`; when `viewport` is null or non-finite,
 * coordinates are only sanitised into [0, MAX_COORD].
 */
export function clampDockPos(
  pos: Partial<Pos> | null | undefined,
  viewport: ViewportSize | null | undefined,
  dims: ViewportSize | null | undefined,
  fallback: Pos = { right: DOCK_MARGIN, bottom: DOCK_MARGIN },
): Pos {
  const dw = positive(dims?.width) ? dims.width : 0;
  const dh = positive(dims?.height) ? dims.height : 0;
  const rawRight = coord(pos?.right, fallback.right);
  const rawBottom = coord(pos?.bottom, fallback.bottom);
  if (!viewport || !Number.isFinite(viewport.width) || !Number.isFinite(viewport.height)) {
    return { right: rawRight, bottom: rawBottom };
  }
  return {
    right: Math.round(clampInset(rawRight, viewport.width - dw)),
    bottom: Math.round(clampInset(rawBottom, viewport.height - dh)),
  };
}

/**
 * Reconcile a dragged dock position against the current viewport and dock dimensions,
 * clamping it on-screen and computing which side ("left" | "right") the dock sits on.
 */
export function reconcileDraggedPos(
  pos: Pos,
  viewport: ViewportSize | null | undefined,
  dims: ViewportSize | null | undefined,
): { pos: Pos; side: Side; changed: boolean } {
  const next = clampDockPos(pos, viewport, dims);
  const vw = viewport?.width ?? 0;
  const dw = positive(dims?.width) ? dims.width : 0;
  const side: Side = positive(vw) && next.right + dw / 2 > vw / 2 ? "left" : "right";
  const changed = next.right !== pos.right || next.bottom !== pos.bottom;
  return { pos: next, side, changed };
}

/** The rectangle the dock's content covers for a stack with these insets. */
function contentBox(vw: number, vh: number, right: number, bottom: number, side: Side, size: { width: number; height: number }, stackWidth: number): Box {
  const left = side === "right" ? vw - right - size.width : vw - right - stackWidth;
  const top = vh - bottom - size.height;
  return { left, top, right: left + size.width, bottom: top + size.height };
}

/** Where the dock should be, given what is on the page. Never throws; an input it cannot use answers "keep". */
export function decideDock(input: AvoidInput): AvoidDecision {
  const vw = input.viewport?.width;
  const vh = input.viewport?.height;
  const size = input.size;
  if (!positive(vw) || !positive(vh) || !size || !positive(size.width) || !positive(size.height)) return { action: "keep" };
  const stackWidth = positive(input.stackWidth) ? input.stackWidth : size.width;
  const maxArea = vw * vh * MAX_CONTROL_SHARE;
  const controls = boundControls(Array.isArray(input.controls) ? input.controls : []).filter(c => (c.box.right - c.box.left) * (c.box.bottom - c.box.top) <= maxArea);

  if (input.dragged) {
    const d = input.dragged;
    if (!Number.isFinite(d.right) || !Number.isFinite(d.bottom)) return { action: "keep" };
    const clamped = clampDockPos(d, { width: vw, height: vh }, { width: stackWidth, height: size.height });
    const covered = overlapOf(contentBox(vw, vh, clamped.right, clamped.bottom, d.side === "left" ? "left" : "right", size, stackWidth), controls);
    return covered.primary > 0 ? { action: "yield" } : { action: "clear" };
  }

  const lifts = barLifts(vw, vh, Array.isArray(input.bars) ? input.bars : []);
  const roomX = vw - stackWidth;
  const roomY = vh - size.height;
  const options = CORNERS.map(corner => {
    const side: Side = corner === "br" || corner === "tr" ? "right" : "left";
    const bottom = corner === "br" || corner === "bl" ? DOCK_MARGIN + lifts.bottom : roomY - DOCK_MARGIN - lifts.top;
    const right = side === "right" ? DOCK_MARGIN : roomX - DOCK_MARGIN;
    const placement: Placement = { corner, side, right: clampInset(right, roomX), bottom: clampInset(bottom, roomY) };
    return { placement, ...overlapOf(contentBox(vw, vh, placement.right, placement.bottom, side, size, stackWidth), controls) };
  });
  // The dock stays where it is (the default corner at first) unless it covers a primary action: buttons and fields alone never
  // move it, so it cannot hop about while the person scrolls past them.
  const here = options.find(o => o.placement.corner === input.current) ?? options[0]!;
  if (here.primary <= 0) return { action: "place", placement: here.placement };
  // It does: the corner that covers the least of the primary actions, then the least of everything else; the fold is for when none is clear.
  let best = options[0]!;
  for (const o of options) if (o.primary < best.primary - 1e-9 || (Math.abs(o.primary - best.primary) <= 1e-9 && o.score < best.score - 1e-9)) best = o;
  return best.primary > 0 ? { action: "yield" } : { action: "place", placement: best.placement };
}

/** Whether a control's label reads as the one that moves the application on. */
export function isPrimaryLabel(label: string, type = "", automationId = ""): boolean {
  if (type.toLowerCase() === "submit") return true;
  if (/bottom-navigation|pagefooter/i.test(automationId.slice(0, 120))) return true;
  const t = label.replace(/\s+/g, " ").trim().slice(0, 60);
  return /^(next|continue|save( and| &| \/)? ?(continue|next|submit)?|submit|review|apply|finish|done|send|proceed|complete)\b/i.test(t);
}

// ---- mount ----

export interface Pos { right: number; bottom: number }
export interface MountOptions {
  /** The remembered dock position, or null for the default corner. */
  getPos?: () => Pos | null;
  /** Called once when a drag ends. */
  setPos?: (p: Pos) => void;
}
export interface Ui {
  host: HTMLElement;
  root: ShadowRoot;
  /** The panel goes here. */
  dock: HTMLElement;
  /** The applied offer, the resume offer and notes stack here, above the dock; they work with no panel. */
  notices: HTMLElement;
  /** The tooltip and the resume preview. */
  overlay: HTMLElement;
  /** Visually hidden polite live region inside the closed shadow root for screen reader announcements. */
  live: HTMLElement;
  /** Update (or clear with "") the polite live region inside the closed shadow root. */
  announce(text: string): void;
  /** Make the element a drag handle for the dock, and optionally wire a corner-move button for single-pointer and keyboard movement. */
  drag(handle: HTMLElement, moveBtn?: HTMLElement): void;
  /** Put the overlay tooltip at viewport coordinates (a rule in the shadow root, not an inline style). */
  placeTip(x: number, y: number): void;
  /** Register open shadow roots discovered by form scanning so their primary controls are observed asynchronously. */
  observeRoots?(roots: readonly ParentNode[]): void;
  destroy(): void;
}

const mounted = new WeakMap<Document, Ui>();

function coord(n: unknown, fallback: number): number {
  return typeof n === "number" && Number.isFinite(n) ? Math.min(MAX_COORD, Math.max(0, Math.round(n))) : fallback;
}

interface PointerDragHooks {
  onStart(down: PointerEvent): void;
  onMove(e: PointerEvent): void;
  onEnd(): void;
}

/**
 * Encapsulate a pointer drag lifecycle on `handle`: captures the pointer when supported,
 * tracks movement on `doc`, and guarantees cleanup on pointerup, pointercancel,
 * lostpointercapture, window blur, or the returned teardown callback.
 */
function bindPointerDrag(doc: Document, handle: HTMLElement, hooks: PointerDragHooks): () => void {
  let activeCleanup: (() => void) | null = null;

  const onDown = (down: PointerEvent): void => {
    if (down.button !== 0) return;
    activeCleanup?.();
    const win = doc.defaultView;
    const pointerId = typeof down.pointerId === "number" ? down.pointerId : null;
    if (pointerId !== null && typeof handle.setPointerCapture === "function") {
      try { handle.setPointerCapture(pointerId); } catch { /* synthetic or unsupported pointerId */ }
    }
    hooks.onStart(down);

    let finished = false;
    const finish = (): void => {
      if (finished) return;
      finished = true;
      activeCleanup = null;
      doc.removeEventListener("pointermove", onMove);
      doc.removeEventListener("pointerup", finish);
      doc.removeEventListener("pointercancel", finish);
      handle.removeEventListener("lostpointercapture", finish);
      win?.removeEventListener("blur", finish);
      if (pointerId !== null && typeof handle.releasePointerCapture === "function") {
        try {
          if (typeof handle.hasPointerCapture !== "function" || handle.hasPointerCapture(pointerId)) {
            handle.releasePointerCapture(pointerId);
          }
        } catch { /* already released */ }
      }
      hooks.onEnd();
    };
    const onMove = (e: PointerEvent): void => {
      if (finished) return;
      if (pointerId !== null && typeof e.pointerId === "number" && e.pointerId !== pointerId) return;
      hooks.onMove(e);
    };
    activeCleanup = finish;
    doc.addEventListener("pointermove", onMove);
    doc.addEventListener("pointerup", finish);
    doc.addEventListener("pointercancel", finish);
    handle.addEventListener("lostpointercapture", finish);
    win?.addEventListener("blur", finish);
  };

  handle.addEventListener("pointerdown", onDown);
  return () => {
    activeCleanup?.();
    handle.removeEventListener("pointerdown", onDown);
  };
}

/** Workday's own markers of its bottom navigation, and submit buttons: their own selector, so they are found whatever the page holds before them. */
export const PRIMARY_SELECTOR = [
  'button[type="submit"]', 'input[type="submit"]',
  'button[data-automation-id*="bottom-navigation" i]', '[data-automation-id*="bottom-navigation" i] button',
  '[data-automation-id*="pagefooter" i] button'
].join(", ");
/** Every button-like control that could carry primary wording (Next, Continue, Submit...): read for its wording before its rectangle. */
// Image submit inputs (<input type="image" aria-label="Submit">) are read by wording here too: the secondary BUTTON_SELECTOR
// pass can be skipped, so a primary action must never be findable only through it.
export const WORDED_SELECTOR = 'button, input[type="button" i], input[type="image" i], [role="button"]';
export const BUTTON_SELECTOR = 'button, input[type="button" i], input[type="reset" i], input[type="image" i], [role="button"], a[href]';
export const FIELD_SELECTOR = 'input:not([type="hidden"]), select, textarea';
/** On-screen elements weighed per pass (the bound); the most elements one pass walks (a wording read each); and the rectangle reads one check makes in all, on screen or not. */
const MAX_EXAMINED = 1500;
const MAX_LOOKED_AT = 6000;
export const MAX_PRIMARY_RECT_READS = 400;
export const MAX_RECT_READS = 2000;
/** Sent up from the panel when a person folds or expands it, so the kit lets go of a fold it made itself. */
export const PERSON_EVENT = "vani-person";
const MIN_MOVE_MS = 400;
const SAFETY_MS = 1500;
const MUTATION_DEBOUNCE_MS = 150;
/** A scroll (a stream of events) is looked at at most once per this long, with a trailing look when it stops. */
export const SCROLL_CHECK_MS = 250;

function labelOf(el: Element): string {
  const aria = el.getAttribute("aria-label");
  if (aria) return aria.slice(0, 80);
  const value = (el as HTMLInputElement).value;
  if (el.tagName === "INPUT" && typeof value === "string" && value) return value.slice(0, 80);
  return (el.textContent ?? "").slice(0, 80);
}

/** A link is never a primary action by its wording ("Continue reading", "Apply filters"): only buttons, role=button, submit/button inputs and Workday's footer ids. */
const isLink = (el: Element): boolean => el.tagName === "A" && el.getAttribute("role") !== "button";
const primaryOf = (el: Element): boolean => !isLink(el) && isPrimaryLabel(labelOf(el), el.getAttribute("type") ?? "", el.getAttribute("data-automation-id") ?? "");

export interface ScanControlsOptions {
  /** Current dock rectangle; when supplied and no primary action overlaps it, secondary tie-breaker passes are skipped. */
  currentBox?: Box | null;
  /** Skip secondary tie-breaker passes unconditionally (e.g. a dragged dock, where decideDock only checks primary overlap). */
  primaryOnly?: boolean;
}

/**
 * The controls in view, weighed. Primary actions first, in two passes of their own so one that comes late in a long page is
 * still found: the selector of submit buttons and Workday's footer ids, then every button whose wording reads as Next, Continue,
 * Submit... (looked at by wording before its rectangle is read). Then buttons and links styled as buttons, then fields, as
 * tie-breakers only. When `opts.currentBox` is given and no primary action overlaps it (or `opts.primaryOnly` is true), the
 * secondary passes are skipped because `decideDock` only moves on primary overlap.
 */
export function scanControls(doc: Document, view: { innerWidth: number; innerHeight: number }, host: Element, opts?: ScanControlsOptions): AvoidControl[] {
  const vw = doc.documentElement?.clientWidth || view.innerWidth;
  const vh = doc.documentElement?.clientHeight || view.innerHeight;
  const out: AvoidControl[] = [];
  const seen = new Set<Element>();
  let active: Element | null = doc.activeElement ?? null;
  let activeDepth = 0;
  while (active && active !== host && !host.contains(active) && activeDepth < 16) {
    const inner = (active as Element & { shadowRoot?: ShadowRoot | null }).shadowRoot?.activeElement;
    if (!inner || inner === active) break;
    active = inner;
    activeDepth++;
  }
  if (
    active
    && active !== doc.body
    && active !== doc.documentElement
    && active !== host
    && !host.contains(active)
    && typeof active.getBoundingClientRect === "function"
  ) {
    const r = active.getBoundingClientRect();
    const maxArea = vw * vh * MAX_CONTROL_SHARE;
    const area = (r.right - r.left) * (r.bottom - r.top);
    const onScreen = r.width >= 4 && r.height >= 4 && r.right > 0 && r.bottom > 0 && r.left < vw && r.top < vh;
    const check = (active as Element & { checkVisibility?: () => boolean }).checkVisibility;
    const visible = typeof check !== "function" || check.call(active);
    if (onScreen && visible && (maxArea <= 0 || area <= maxArea)) {
      seen.add(active);
      out.push({ box: { left: r.left, top: r.top, right: r.right, bottom: r.bottom }, weight: PRIMARY_WEIGHT });
    }
  }
  let secondaryReads = 0;
  const pass = (list: ArrayLike<Element>, base: number, wordedOnly: boolean, readCap: number, shared: boolean): void => {
    let onScreen = 0;
    let passReads = 0;
    const n = Math.min(list.length, MAX_LOOKED_AT);
    for (let i = 0; i < n && onScreen < MAX_EXAMINED && (shared ? secondaryReads : passReads) < readCap && out.length < MAX_AVOID_CONTROLS; i++) {
      const el = list[i]!;
      if (seen.has(el) || el === host || host.contains(el)) continue;
      const primary = primaryOf(el);
      if (wordedOnly && !primary) continue;
      const r = el.getBoundingClientRect();
      if (shared) secondaryReads++; else passReads++;
      seen.add(el);
      if (!(r.width >= 4 && r.height >= 4) || r.right <= 0 || r.bottom <= 0 || r.left >= vw || r.top >= vh) continue;
      onScreen++;
      if (isLink(el) && !/\b(btn|button)\b/i.test(el.getAttribute("class") ?? "")) continue;
      const check = (el as Element & { checkVisibility?: () => boolean }).checkVisibility;
      if (typeof check === "function" && !check.call(el)) continue;
      out.push({ box: { left: r.left, top: r.top, right: r.right, bottom: r.bottom }, weight: primary ? PRIMARY_WEIGHT : base });
    }
  };
  pass(Array.from(doc.querySelectorAll(PRIMARY_SELECTOR)), CONTROL_WEIGHT, false, MAX_PRIMARY_RECT_READS, false);
  pass(Array.from(doc.querySelectorAll(WORDED_SELECTOR)), CONTROL_WEIGHT, true, MAX_PRIMARY_RECT_READS, false);
  if (opts?.primaryOnly) return out;
  if (opts?.currentBox) {
    const maxArea = vw * vh * MAX_CONTROL_SHARE;
    const primaries = boundControls(out).filter(c => (c.box.right - c.box.left) * (c.box.bottom - c.box.top) <= maxArea);
    if (overlapOf(opts.currentBox, primaries).primary <= 0) return out;
  }
  pass(Array.from(doc.querySelectorAll(BUTTON_SELECTOR)), CONTROL_WEIGHT, false, MAX_RECT_READS, true);
  pass(Array.from(doc.querySelectorAll(FIELD_SELECTOR)), CONTROL_WEIGHT, false, MAX_RECT_READS, true);
  return out;
}

/** Fixed or sticky elements lying along the top or bottom edge, with their elements for ResizeObserver tracking. */
function scanBarElements(doc: Document, view: Window, host: Element): Array<{ el: Element; box: Box }> {
  const vw = doc.documentElement?.clientWidth || view.innerWidth;
  const vh = doc.documentElement?.clientHeight || view.innerHeight;
  const bars: Array<{ el: Element; box: Box }> = [];
  const seen = new Set<Element>();
  const visited = new Set<Element>();
  for (const y of [3, vh - 4]) {
    for (const x of [vw * 0.25, vw * 0.5, vw * 0.75]) {
      for (const hit of doc.elementsFromPoint(x, y).slice(0, 6)) {
        if (hit === host || host.contains(hit)) continue;
        let el: Element | null = hit;
        for (let depth = 0; el && el !== doc.documentElement && el !== doc.body && depth < 12; depth++, el = el.parentElement) {
          if (seen.has(el)) break;
          if (visited.has(el)) continue;
          visited.add(el);
          const pos = view.getComputedStyle(el).position;
          if (pos !== "fixed" && pos !== "sticky") continue;
          seen.add(el);
          const r = el.getBoundingClientRect();
          bars.push({ el, box: { left: r.left, top: r.top, right: r.right, bottom: r.bottom } });
          break;
        }
      }
    }
  }
  return bars;
}

/** Fixed or sticky elements lying along the top or bottom edge, found by what is at a few points there (bounded; no page-wide style scan). */
export function scanBars(doc: Document, view: Window, host: Element): Box[] {
  return scanBarElements(doc, view, host).map(b => b.box);
}

export function mountUi(doc: Document, opts: MountOptions = {}): Ui {
  const prior = mounted.get(doc);
  if (prior && prior.host.isConnected) return prior;
  prior?.destroy(); // a host the page removed: its observers and timers go with it

  const host = doc.createElement("div");
  host.setAttribute(HOST_ATTR, "");
  const root = host.attachShadow({ mode: "closed" });
  // Typing in Vani's own controls is not the page's business: input and change stop at the shadow boundary.
  const stopBubble = (ev: Event): void => { ev.stopPropagation(); };
  if (typeof root.addEventListener === "function") {
    root.addEventListener("input", stopBubble);
    root.addEventListener("change", stopBubble);
  }
  const css = doc.createElement("style");
  css.textContent = PAGE_CSS;
  const rules = doc.createElement("style");
  const stack = make(doc, "div", "stack");
  const notices = make(doc, "div", "notices");
  const dock = make(doc, "div", "dock");
  const overlay = make(doc, "div", "overlay");
  const liveRegion = make(doc, "div", "sr-only");
  liveRegion.setAttribute("role", "status");
  liveRegion.setAttribute("aria-live", "polite");
  liveRegion.setAttribute("aria-atomic", "true");
  stack.append(notices, dock);
  root.append(css, rules, stack, overlay, liveRegion);

  /** The insets the stack is at now: the remembered or dragged spot, or the corner the kit chose. */
  let pos: Pos = { right: 16, bottom: 16 };
  let tip: { x: number; y: number } | undefined;
  let lastRules = "";
  const writeRules = (): void => {
    const tipRule = tip ? " .tip { left: " + tip.x + "px; top: " + tip.y + "px; }" : "";
    const next = ".stack { right: " + pos.right + "px; bottom: " + pos.bottom + "px; }" + tipRule;
    if (next === lastRules) return;
    lastRules = next;
    rules.textContent = next;
  };
  const view = doc.defaultView;
  const saved = opts.getPos?.();
  if (saved) {
    const initVw = doc.documentElement?.clientWidth || view?.innerWidth || 0;
    const initVh = doc.documentElement?.clientHeight || view?.innerHeight || 0;
    const initVp = positive(initVw) && positive(initVh) ? { width: initVw, height: initVh } : null;
    pos = clampDockPos(saved, initVp, initVp ? { width: Math.min(initVw, 48), height: Math.min(initVh, 48) } : null);
  }
  /** A position the person chose (dragged, or remembered from a drag): the kit never moves it, it only folds the panel. */
  let dragged = !!saved;
  let dragging = false;
  let corner: Corner | null = null;
  let yielded = false;
  /** The person expanded a folded panel on purpose: it stays open until it covers nothing important again. */
  let held = false;
  let full: { width: number; height: number } | null = null;
  let lastChange = 0;
  let destroyed = false;
  let dirty = true;
  writeRules();

  const setSide = (side: Side): void => {
    if (side === "left") stack.setAttribute("data-side", "left");
    else stack.removeAttribute("data-side");
  };
  const panelEl = (): HTMLElement | null => dock.querySelector<HTMLElement>(".panel");
  const panelMin = (): boolean => !!panelEl()?.hasAttribute("data-min");
  const setYield = (on: boolean): void => {
    if (yielded === on) return;
    yielded = on;
    dirty = true;
    if (on) stack.setAttribute("data-yield", "");
    else stack.removeAttribute("data-yield");
    // The header button says what a click does: while folded by the kit, it expands.
    const b = dock.querySelector<HTMLElement>(".panel button[aria-expanded]");
    if (b) {
      const word = on || panelMin() ? "Expand" : "Minimise";
      b.setAttribute("aria-label", word);
      b.setAttribute("title", word);
      b.setAttribute("aria-expanded", on || panelMin() ? "false" : "true");
    }
  };
  stack.addEventListener(PERSON_EVENT, () => { if (yielded) { setYield(false); held = true; } });

  const live = !!view && typeof view.requestAnimationFrame === "function" && typeof MutationObserver === "function" && typeof ResizeObserver === "function";
  const hasIO = live && typeof IntersectionObserver === "function";
  const stops: Array<() => void> = [];

  /** The union of what the dock shows: its notices and cards, clamped to the visible stack box. */
  const footprint = (): { width: number; height: number } | null => {
    let l = Infinity, t = Infinity, r = -Infinity, b = -Infinity;
    for (const el of [...Array.from(notices.children), ...Array.from(dock.children)]) {
      const q = el.getBoundingClientRect();
      if (!(q.width > 0 && q.height > 0)) continue;
      l = Math.min(l, q.left); t = Math.min(t, q.top); r = Math.max(r, q.right); b = Math.max(b, q.bottom);
    }
    if (!(r > l && b > t)) return null;
    const sr = stack.getBoundingClientRect();
    if (sr.width > 0 && sr.height > 0) {
      l = Math.max(l, sr.left);
      t = Math.max(t, sr.top);
      r = Math.min(r, sr.right);
      b = Math.min(b, sr.bottom);
    }
    return r > l && b > t ? { width: r - l, height: b - t } : null;
  };

  /** Fold only for a keyboard user who is not in the middle of typing: a text box in the panel keeps its focus, a button does not need to. */
  const typing = (): boolean => {
    const a = root.activeElement as (Element & { isContentEditable?: boolean }) | null;
    return !!a && (a.tagName === "TEXTAREA" || a.tagName === "INPUT" || a.tagName === "SELECT" || a.isContentEditable === true);
  };
  /** A fold hides the panel's body: a button that had focus in it hands it to the header button, so focus never falls to the page's body. */
  const keepFocus = (): void => {
    const a = root.activeElement;
    const b = dock.querySelector<HTMLElement>(".panel button[aria-expanded]");
    if (a && b && a !== b && dock.contains(a) && !a.closest(".card-head")) b.focus({ preventScroll: true });
  };
  const applyPlacement = (p: Placement): void => {
    corner = p.corner;
    pos = { right: p.right, bottom: p.bottom };
    setSide(p.side);
    writeRules();
  };

  const barBoxes = new Map<Element, Box>();
  let barsScanned = false;
  let barsDirty = true;
  let lastBarsVp = "";
  let resizedRef: ResizeObserver | null = null;
  const observedControls = new Set<Element>();
  const visibleControls = new Map<Element, AvoidControl>();
  const shadowRoots = new Set<ShadowRoot>();
  let focusedEl: Element | null = null;
  let controlIO: IntersectionObserver | null = null;
  let pageObserversPaused = false;
  let pageObserving = false;
  let syncPageObservers: () => void = () => {};
  const shouldPausePageObservers = (): boolean => dragged && panelMin() && notices.children.length === 0;

  const isPrimaryCandidate = (el: Element): boolean => {
    if (el === host || host.contains(el)) return false;
    if (typeof el.matches !== "function") return false;
    if (el.matches(PRIMARY_SELECTOR)) return true;
    return el.matches(WORDED_SELECTOR) && primaryOf(el);
  };

  const observeControl = (el: Element): void => {
    if (!controlIO || pageObserversPaused || destroyed) return;
    if (el === host || host.contains(el) || observedControls.has(el)) return;
    if (observedControls.size >= MAX_PRIMARY_RECT_READS) return;
    observedControls.add(el);
    controlIO.observe(el);
  };

  const registerSubtree = (rootNode: ParentNode | Element): void => {
    if (!controlIO || pageObserversPaused || destroyed) return;
    if ((rootNode as Node).nodeType === 1 && isPrimaryCandidate(rootNode as Element)) {
      observeControl(rootNode as Element);
    }
    if (typeof (rootNode as ParentNode).querySelectorAll !== "function") return;
    const primaries = (rootNode as ParentNode).querySelectorAll(PRIMARY_SELECTOR);
    const np = Math.min(primaries.length, MAX_LOOKED_AT);
    for (let i = 0; i < np && observedControls.size < MAX_PRIMARY_RECT_READS; i++) {
      observeControl(primaries[i]!);
    }
    const worded = (rootNode as ParentNode).querySelectorAll(WORDED_SELECTOR);
    const nw = Math.min(worded.length, MAX_LOOKED_AT);
    for (let i = 0; i < nw && observedControls.size < MAX_PRIMARY_RECT_READS; i++) {
      const el = worded[i]!;
      if (primaryOf(el)) observeControl(el);
    }
  };

  const pruneDisconnectedControls = (): boolean => {
    let changed = false;
    for (const el of [...observedControls]) {
      if (el.isConnected) continue;
      if (controlIO && typeof controlIO.unobserve === "function") controlIO.unobserve(el);
      observedControls.delete(el);
      if (visibleControls.delete(el)) changed = true;
    }
    if (focusedEl && !focusedEl.isConnected) {
      if (controlIO && typeof controlIO.unobserve === "function") controlIO.unobserve(focusedEl);
      if (visibleControls.delete(focusedEl)) changed = true;
      focusedEl = null;
    }
    for (const sr of [...shadowRoots]) {
      if (sr.isConnected === false || sr.host?.isConnected === false) shadowRoots.delete(sr);
    }
    return changed;
  };

  const refreshObservedControls = (): void => {
    if (!controlIO || pageObserversPaused || destroyed) return;
    for (const el of [...observedControls]) {
      if (!el.isConnected) {
        if (typeof controlIO.unobserve === "function") controlIO.unobserve(el);
        observedControls.delete(el);
        visibleControls.delete(el);
      } else if (typeof controlIO.unobserve === "function") {
        controlIO.unobserve(el);
        controlIO.observe(el);
      }
    }
    if (focusedEl && focusedEl.isConnected && !observedControls.has(focusedEl)) {
      if (typeof controlIO.unobserve === "function") controlIO.unobserve(focusedEl);
      controlIO.observe(focusedEl);
    }
  };

  const readVisibleControls = (vw: number, vh: number): AvoidControl[] => {
    const out: AvoidControl[] = [];
    const maxArea = vw * vh * MAX_CONTROL_SHARE;
    for (const [el, ctrl] of visibleControls) {
      if (!el.isConnected || el === host || host.contains(el)) {
        visibleControls.delete(el);
        continue;
      }
      const b = ctrl.box;
      const area = (b.right - b.left) * (b.bottom - b.top);
      if (maxArea > 0 && area > maxArea) continue;
      out.push(ctrl);
      if (out.length >= MAX_AVOID_CONTROLS) break;
    }
    return out;
  };

  const readBars = (vw: number, vh: number): Box[] => {
    const vpKey = `${vw}x${vh}`;
    if (barsScanned && !barsDirty && lastBarsVp === vpKey) {
      return Array.from(barBoxes.values());
    }
    const found = scanBarElements(doc, view!, host);
    const nextEls = new Set<Element>(found.map(f => f.el));
    for (const el of [...barBoxes.keys()]) {
      if (!nextEls.has(el)) {
        if (resizedRef && typeof resizedRef.unobserve === "function") resizedRef.unobserve(el);
        barBoxes.delete(el);
      }
    }
    for (const { el, box } of found) {
      if (!barBoxes.has(el) && resizedRef && !pageObserversPaused) {
        resizedRef.observe(el);
      }
      barBoxes.set(el, box);
    }
    barsScanned = true;
    barsDirty = false;
    lastBarsVp = vpKey;
    return Array.from(barBoxes.values());
  };

  const check = (): void => {
    if (destroyed) return;
    if (!host.isConnected) { ui.destroy(); return; } // a host the page removed: its observers and timer go with it
    if (dragging || !view || doc.hidden) return;
    dirty = false;
    // --- Read phase: perform all layout measurements before any DOM writes ---
    const vw = doc.documentElement.clientWidth || view.innerWidth;
    const vh = doc.documentElement.clientHeight || view.innerHeight;
    const size = footprint();
    if (!size) return;
    const folded = panelMin();
    if (!yielded && !folded) full = size;
    const stackWidth = stack.getBoundingClientRect().width;
    // Read phase: the clamped dragged spot is computed here; its rules and side are written in the write phase below.
    const effStackWidth = positive(stackWidth) ? stackWidth : size.width;
    let draggedSide: Side | null = null;
    let draggedMoved = false;
    if (dragged) {
      const rec = reconcileDraggedPos(pos, { width: vw, height: vh }, { width: effStackWidth, height: size.height });
      draggedSide = rec.side;
      if (rec.changed) {
        pos = rec.pos;
        draggedMoved = true;
      }
    }
    syncPageObservers();
    if (shouldPausePageObservers()) {
      if (draggedMoved) writeRules();
      if (draggedSide) setSide(draggedSide);
      return;
    }
    const effectiveSize = yielded && full ? full : size;
    const now = Date.now();
    const bars = readBars(vw, vh);
    let controls: AvoidControl[];
    if (hasIO) {
      controls = readVisibleControls(vw, vh);
    } else {
      let scanOpts: ScanControlsOptions;
      if (dragged) {
        scanOpts = { primaryOnly: true };
      } else if (positive(vw) && positive(vh)) {
        const effStackW = positive(stackWidth) ? stackWidth : effectiveSize.width;
        const lifts = barLifts(vw, vh, bars);
        const roomX = vw - effStackW;
        const roomY = vh - effectiveSize.height;
        const curCorner: Corner = corner ?? CORNERS[0]!;
        const curSide: Side = curCorner === "br" || curCorner === "tr" ? "right" : "left";
        const curBottom = curCorner === "br" || curCorner === "bl" ? DOCK_MARGIN + lifts.bottom : roomY - DOCK_MARGIN - lifts.top;
        const curRight = curSide === "right" ? DOCK_MARGIN : roomX - DOCK_MARGIN;
        scanOpts = { currentBox: contentBox(vw, vh, clampInset(curRight, roomX), clampInset(curBottom, roomY), curSide, effectiveSize, effStackW) };
      } else {
        scanOpts = {};
      }
      controls = scanControls(doc, view, host, scanOpts);
    }
    const input: AvoidInput = {
      viewport: { width: vw, height: vh },
      size: effectiveSize,
      stackWidth,
      controls,
      bars,
      current: corner,
      dragged: draggedSide ? { right: pos.right, bottom: pos.bottom, side: draggedSide } : null,
    };
    const decision = decideDock(input);
    const pillDecision = decision.action === "yield" && yielded && !dragged ? decideDock({ ...input, size }) : null;
    const isTypingNow = decision.action === "yield" && !held && !folded && !yielded ? typing() : false;

    // --- Write phase: apply DOM attribute and style updates after all reads complete ---
    if (draggedMoved) writeRules();
    if (draggedSide) setSide(draggedSide);
    const wait = lastChange + MIN_MOVE_MS - now;
    const change = (): boolean => {
      if (wait > 0) { later(wait); return false; }
      lastChange = now;
      return true;
    };
    if (decision.action === "keep") return;
    if (decision.action === "clear") {
      held = false;
      if (yielded && change()) setYield(false);
      return;
    }
    if (decision.action === "yield") {
      // The pill is as small as the panel gets, but where it sits still matters: a pill over Next moves to a corner it clears
      // (a dragged one stays: its spot is the person's, and the pill is the smallest footprint there is).
      if (pillDecision && pillDecision.action === "place" && (pillDecision.placement.corner !== corner || pillDecision.placement.right !== pos.right || pillDecision.placement.bottom !== pos.bottom) && change()) {
        applyPlacement(pillDecision.placement);
      }
      if (held || folded || yielded) return;
      // A panel being typed in keeps its focus, so it is asked again later; a button's focus moves to the header button.
      if (isTypingNow) { dirty = true; later(SAFETY_MS); return; }
      if (change()) { keepFocus(); setYield(true); }
      return;
    }
    held = false;
    const p = decision.placement;
    if (yielded && change()) setYield(false);
    if (p.right !== pos.right || p.bottom !== pos.bottom || p.corner !== corner) {
      if (!change()) return;
      applyPlacement(p);
    }
  };

  let frame = 0;
  let trailing: number | undefined;
  let lastRun = 0;
  const schedule = (): void => {
    if (destroyed || frame || !view || doc.hidden) return;
    frame = view.requestAnimationFrame(() => { frame = 0; lastRun = Date.now(); check(); });
  };
  /** A scroll or resize fires continuously: look at most once per SCROLL_CHECK_MS, and once more when it stops. */
  const throttled = (): void => {
    dirty = true;
    if (destroyed || doc.hidden) return;
    const wait = lastRun + SCROLL_CHECK_MS - Date.now();
    if (wait <= 0) schedule(); else later(wait);
  };
  const later = (ms: number): void => {
    if (trailing !== undefined || !view || doc.hidden) return;
    trailing = view.setTimeout(() => { trailing = undefined; schedule(); }, ms);
  };

  if (live && view) {
    const opt = { capture: true, passive: true } as const;
    const onShift = (): void => {
      if (pageObserversPaused) return;
      if (hasIO) refreshObservedControls();
      throttled();
    };
    const onResize = (): void => {
      barsDirty = true;
      if (hasIO && !pageObserversPaused) refreshObservedControls();
      throttled();
    };
    view.addEventListener("scroll", onShift, opt);
    view.addEventListener("resize", onResize, opt);
    const onVisibility = (): void => {
      if (!doc.hidden) {
        dirty = true;
        if (hasIO && !pageObserversPaused) refreshObservedControls();
        schedule();
      }
    };
    doc.addEventListener("visibilitychange", onVisibility);
    // The safety interval only looks again when something marked the layout dirty, so the shifts no MutationObserver
    // sees still have to: an image or frame loading (load does not bubble, so capture it at the document), and a CSS
    // transition or animation ending. Each is throttled like a scroll.
    const SHIFTS = ["load", "transitionend", "animationend"] as const;
    for (const t of SHIFTS) doc.addEventListener(t, onShift, opt);
    const onFocusIn = (ev: Event): void => {
      const t = ev?.target as Element | null;
      if (t === host || (t && typeof host.contains === "function" && host.contains(t as Node))) return;
      if (hasIO && controlIO && !pageObserversPaused && t && t.nodeType === 1 && t !== doc.body && t !== doc.documentElement) {
        if (focusedEl && focusedEl !== t && !observedControls.has(focusedEl)) {
          if (typeof controlIO.unobserve === "function") controlIO.unobserve(focusedEl);
          visibleControls.delete(focusedEl);
        }
        focusedEl = t;
        if (typeof controlIO.unobserve === "function") controlIO.unobserve(focusedEl);
        controlIO.observe(focusedEl);
      }
      throttled();
    };
    const onFocusOut = (ev: Event): void => {
      const t = ev?.target;
      if (t === host || (t && typeof host.contains === "function" && host.contains(t as Node))) return;
      if (hasIO && controlIO && focusedEl) {
        if (!observedControls.has(focusedEl)) {
          if (typeof controlIO.unobserve === "function") controlIO.unobserve(focusedEl);
          visibleControls.delete(focusedEl);
        }
        focusedEl = null;
      }
      throttled();
    };
    doc.addEventListener("focusin", onFocusIn, opt);
    doc.addEventListener("focusout", onFocusOut, opt);
    stops.push(() => {
      view.removeEventListener("scroll", onShift, opt);
      view.removeEventListener("resize", onResize, opt);
      doc.removeEventListener("visibilitychange", onVisibility);
      for (const t of SHIFTS) doc.removeEventListener(t, onShift, opt);
      doc.removeEventListener("focusin", onFocusIn, opt);
      doc.removeEventListener("focusout", onFocusOut, opt);
    });
    if (hasIO) {
      controlIO = new IntersectionObserver(entries => {
        if (destroyed || pageObserversPaused) return;
        let changed = false;
        for (const entry of entries) {
          const el = entry.target;
          if (!el.isConnected || el === host || host.contains(el)) {
            if (controlIO && typeof controlIO.unobserve === "function") controlIO.unobserve(el);
            observedControls.delete(el);
            if (visibleControls.delete(el)) changed = true;
            continue;
          }
          const r = entry.boundingClientRect;
          const visible = entry.isIntersecting && r.width >= 4 && r.height >= 4;
          if (visible) {
            const weight = (el === focusedEl || primaryOf(el)) ? PRIMARY_WEIGHT : CONTROL_WEIGHT;
            visibleControls.set(el, {
              box: { left: r.left, top: r.top, right: r.right, bottom: r.bottom },
              weight,
            });
            changed = true;
          } else if (visibleControls.delete(el)) {
            changed = true;
          }
        }
        if (changed) {
          dirty = true;
          schedule();
        }
      });
    }
    let debounce: number | undefined;
    const pageChanged = new MutationObserver(records => {
      if (destroyed || pageObserversPaused) return;
      let relevant = false;
      for (const rec of records) {
        if (rec.type !== "childList") continue;
        const t = rec.target;
        if (t === host || (typeof host.contains === "function" && host.contains(t))) continue;
        const isTopLevel = t === doc.body || t === doc.documentElement;
        for (const n of rec.addedNodes) {
          if (n.nodeType !== 1 || n === host) continue;
          relevant = true;
          if (isTopLevel) barsDirty = true;
          if (hasIO) registerSubtree(n as Element);
        }
        for (const n of rec.removedNodes) {
          if (n.nodeType !== 1 || n === host) continue;
          relevant = true;
        }
      }
      if (!relevant) return;
      for (const el of [...barBoxes.keys()]) {
        if (!el.isConnected) {
          if (resizedRef && typeof resizedRef.unobserve === "function") resizedRef.unobserve(el);
          barBoxes.delete(el);
          barsDirty = true;
        }
      }
      if (hasIO) pruneDisconnectedControls();
      dirty = true;
      if (doc.hidden || debounce !== undefined) return;
      debounce = view.setTimeout(() => { debounce = undefined; throttled(); }, MUTATION_DEBOUNCE_MS);
    });
    const watch = (): void => {
      if (doc.body && !pageObserving) {
        pageChanged.observe(doc.body, { childList: true, subtree: true });
        pageObserving = true;
      }
    };
    const markAndSchedule = (): void => { dirty = true; schedule(); };
    const resized = new ResizeObserver(entries => {
      if (destroyed) return;
      let changed = !entries || entries.length === 0;
      if (entries) {
        for (const entry of entries) {
          const t = entry.target;
          if (t === stack) {
            changed = true;
          } else if (barBoxes.has(t)) {
            if (!t.isConnected) {
              if (typeof resized.unobserve === "function") resized.unobserve(t);
              barBoxes.delete(t);
              barsDirty = true;
            } else if (typeof t.getBoundingClientRect === "function") {
              const r = t.getBoundingClientRect();
              barBoxes.set(t, { left: r.left, top: r.top, right: r.right, bottom: r.bottom });
            }
            changed = true;
          }
        }
      }
      if (changed) markAndSchedule();
    });
    resizedRef = resized;
    resized.observe(stack);
    syncPageObservers = (): void => {
      if (destroyed) return;
      const wantPause = shouldPausePageObservers();
      if (wantPause === pageObserversPaused) return;
      pageObserversPaused = wantPause;
      if (wantPause) {
        if (pageObserving) {
          pageChanged.disconnect();
          pageObserving = false;
        }
        if (debounce !== undefined) {
          view.clearTimeout(debounce);
          debounce = undefined;
        }
        if (controlIO) {
          controlIO.disconnect();
          observedControls.clear();
          visibleControls.clear();
          focusedEl = null;
        }
        if (typeof resized.unobserve === "function") {
          for (const el of barBoxes.keys()) resized.unobserve(el);
        }
      } else {
        watch();
        if (controlIO) {
          registerSubtree(doc);
          for (const sr of shadowRoots) {
            if (sr.isConnected !== false && sr.host?.isConnected !== false) registerSubtree(sr);
          }
        }
        barsDirty = true;
        dirty = true;
        schedule();
      }
    };
    if (!shouldPausePageObservers()) {
      watch();
      if (controlIO) registerSubtree(doc);
    } else {
      pageObserversPaused = true;
    }
    stops.push(() => {
      if (pageObserving) {
        pageChanged.disconnect();
        pageObserving = false;
      }
      if (debounce !== undefined) view.clearTimeout(debounce);
      if (controlIO) {
        controlIO.disconnect();
        observedControls.clear();
        visibleControls.clear();
        focusedEl = null;
      }
    });
    // The dock's own size: notices and cards come and go, and the panel folds.
    const ownChanged = new MutationObserver(() => {
      syncPageObservers();
      markAndSchedule();
    });
    ownChanged.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-min", "hidden", "data-yield"] });
    stops.push(() => { ownChanged.disconnect(); resized.disconnect(); barBoxes.clear(); shadowRoots.clear(); });
    const safety = view.setInterval(() => { if (!host.isConnected) ui.destroy(); else if (dirty && !doc.hidden && footprint()) schedule(); }, SAFETY_MS);
    stops.push(() => view.clearInterval(safety));
    stops.push(() => { if (frame) view.cancelAnimationFrame(frame); if (trailing !== undefined) view.clearTimeout(trailing); });
    schedule();
  }

  const metrics = (): { win: Window | null; vw: number; vh: number; stackWidth: number; size: { width: number; height: number } } => {
    const win = doc.defaultView;
    const vw = doc.documentElement?.clientWidth || win?.innerWidth || 0;
    const vh = doc.documentElement?.clientHeight || win?.innerHeight || 0;
    const sr = stack.getBoundingClientRect();
    const stackWidth = sr.width;
    const size = footprint() ?? { width: sr.width, height: sr.height };
    return { win, vw, vh, stackWidth, size };
  };
  const currentCorner = (vw: number, vh: number, stackWidth: number, height: number): Corner => {
    if (corner) return corner;
    if (vw > 0 && vh > 0) {
      const left = pos.right + stackWidth / 2 > vw / 2;
      const top = pos.bottom + height / 2 > vh / 2;
      return top ? (left ? "tl" : "tr") : (left ? "bl" : "br");
    }
    return CORNERS[0]!;
  };
  const moveToCorner = (target: Corner): void => {
    const { win, vw, vh, stackWidth, size } = metrics();
    const bars = win && typeof doc.elementsFromPoint === "function" && typeof win.getComputedStyle === "function" ? scanBars(doc, win, host) : [];
    const lifts = barLifts(vw, vh, bars);
    const roomX = vw - stackWidth;
    const roomY = vh - size.height;
    const side: Side = target === "br" || target === "tr" ? "right" : "left";
    const right = side === "right" ? DOCK_MARGIN : roomX - DOCK_MARGIN;
    const bottom = target === "br" || target === "bl" ? DOCK_MARGIN + lifts.bottom : roomY - DOCK_MARGIN - lifts.top;
    const clamped = clampDockPos(
      { right, bottom },
      { width: vw, height: vh },
      { width: stackWidth, height: size.height },
      { right: 0, bottom: 0 },
    );
    applyPlacement({
      corner: target,
      side,
      right: clamped.right,
      bottom: clamped.bottom
    });
    dragged = true;
    syncPageObservers();
    opts.setPos?.({ ...pos });
    ui.announce("Panel moved to " + CORNER_LABEL[target]);
    if (view && live) schedule();
  };

  const ui: Ui = {
    host, root, dock, notices, overlay, live: liveRegion,
    announce(text) { liveRegion.textContent = clip(text); },
    drag(handle, moveBtn) {
      let start = { x: 0, y: 0, right: pos.right, bottom: pos.bottom };
      let moved = false;
      const dragDims = (): { vp: ViewportSize | null; dims: ViewportSize } => {
        const { vw, vh, stackWidth, size } = metrics();
        const vp = positive(vw) && positive(vh) ? { width: vw, height: vh } : null;
        const w = positive(stackWidth) ? stackWidth : (positive(size.width) ? size.width : 48);
        const h = positive(size.height) ? size.height : 48;
        return { vp, dims: { width: w, height: h } };
      };
      const stopDrag = bindPointerDrag(doc, handle, {
        onStart(down) {
          start = { x: down.clientX, y: down.clientY, right: pos.right, bottom: pos.bottom };
          moved = false;
          dragging = true;
          stack.setAttribute("data-drag", "");
        },
        onMove(e) {
          moved = true;
          const { vp, dims } = dragDims();
          pos = clampDockPos(
            {
              right: start.right - (e.clientX - start.x),
              bottom: start.bottom - (e.clientY - start.y),
            },
            vp,
            dims,
            { right: start.right, bottom: start.bottom },
          );
          writeRules();
        },
        onEnd() {
          dragging = false;
          stack.removeAttribute("data-drag");
          // A click on the handle is not a drag: only a move makes the spot the person's own.
          if (!moved) return;
          corner = null;
          dragged = true;
          syncPageObservers();
          const { vp, dims } = dragDims();
          const rec = reconcileDraggedPos(pos, vp, dims);
          if (rec.changed) {
            pos = rec.pos;
            writeRules();
          }
          setSide(rec.side);
          opts.setPos?.({ ...pos });
          if (view && live) schedule();
        },
      });
      stops.push(stopDrag);
      if (moveBtn) {
        moveBtn.addEventListener("click", () => {
          const { vw, vh, stackWidth, size } = metrics();
          const cur = currentCorner(vw, vh, stackWidth, size.height);
          moveToCorner(CORNERS[(CORNERS.indexOf(cur) + 1) % CORNERS.length]!);
        });
        moveBtn.addEventListener("keydown", (ev: Event) => {
          const key = (ev as KeyboardEvent).key;
          if (key !== "ArrowLeft" && key !== "ArrowRight" && key !== "ArrowUp" && key !== "ArrowDown") return;
          (ev as { preventDefault?: () => void }).preventDefault?.();
          const { vw, vh, stackWidth, size } = metrics();
          const cur = currentCorner(vw, vh, stackWidth, size.height);
          const v = key === "ArrowUp" ? "t" : key === "ArrowDown" ? "b" : cur.charAt(0);
          const h = key === "ArrowLeft" ? "l" : key === "ArrowRight" ? "r" : cur.charAt(1);
          const target = (v + h) as Corner;
          // An arrow toward the edge the dock already sits on is a no-op: it must not pin an auto-placed dock.
          if (target === cur) return;
          moveToCorner(target);
        });
      }
    },
    placeTip(x, y) { tip = { x: coord(x, 0), y: coord(y, 0) }; writeRules(); },
    observeRoots(roots) {
      if (!hasIO || destroyed) return;
      for (const r of roots) {
        if ((r as Node).nodeType !== 11) continue;
        const sr = r as ShadowRoot;
        if (sr === root || sr.host === host) continue;
        shadowRoots.add(sr);
        if (!pageObserversPaused) registerSubtree(sr);
      }
    },
    destroy() {
      destroyed = true;
      for (const stop of stops.splice(0)) stop();
      host.remove();
      if (mounted.get(doc) === ui) mounted.delete(doc);
    }
  };
  (doc.documentElement ?? doc.body).append(host);
  mounted.set(doc, ui);
  return ui;
}

export interface TipRect { left: number; right?: number; top: number; bottom: number }
export interface TipSize { width: number; height: number }
export interface TipViewport { width: number; height: number }

export const TIP_MARGIN = 10;
export const TIP_GAP = 6;
export const TIP_DEFAULT_WIDTH = 260;
export const TIP_DEFAULT_HEIGHT = 64;

/**
 * Place a fixed-position tooltip above `rect` (or below when space above is too small),
 * falling back to right or left placement when `rect.right` is provided and vertical space
 * cannot fit without overlap. Signals `overlaps: true` when all four sides overlap `rect`.
 */
export function computeTipPosition(
  rect: TipRect,
  tip: TipSize,
  viewport: TipViewport,
): { left: number; top: number; overlaps?: boolean } {
  const tipWidth = Number.isFinite(tip.width) && tip.width > 0 ? tip.width : TIP_DEFAULT_WIDTH;
  const tipHeight = Number.isFinite(tip.height) && tip.height > 0 ? tip.height : TIP_DEFAULT_HEIGHT;
  const vw = Number.isFinite(viewport.width) && viewport.width > 0 ? viewport.width : 0;
  const vh = Number.isFinite(viewport.height) && viewport.height > 0 ? viewport.height : 0;
  const rectLeft = Number.isFinite(rect.left) ? rect.left : 0;
  const rectTop = Number.isFinite(rect.top) ? rect.top : 0;
  const rectBottom = Number.isFinite(rect.bottom) ? rect.bottom : rectTop;
  const hasRight = Number.isFinite(rect.right);
  const rectRight = hasRight ? (rect.right as number) : rectLeft;

  let left = rectLeft;
  if (vw > 0 && left + tipWidth > vw - TIP_MARGIN) left = vw - tipWidth - TIP_MARGIN;
  if (left < TIP_MARGIN) left = TIP_MARGIN;

  const aboveTop = rectTop - tipHeight - TIP_GAP;
  if (aboveTop >= TIP_MARGIN && (vh === 0 || aboveTop + tipHeight <= vh - TIP_MARGIN)) {
    return { left, top: aboveTop };
  }

  const belowTop = rectBottom + TIP_GAP;
  if (belowTop >= TIP_MARGIN && (vh === 0 || belowTop + tipHeight <= vh - TIP_MARGIN)) {
    return { left, top: belowTop };
  }

  if (hasRight) {
    let sideTop = rectTop;
    if (vh > 0 && sideTop + tipHeight > vh - TIP_MARGIN) sideTop = vh - tipHeight - TIP_MARGIN;
    if (sideTop < TIP_MARGIN) sideTop = TIP_MARGIN;

    const rightLeft = rectRight + TIP_GAP;
    if (rightLeft >= TIP_MARGIN && (vw === 0 || rightLeft + tipWidth <= vw - TIP_MARGIN)) {
      return { left: rightLeft, top: sideTop };
    }

    const leftLeft = rectLeft - tipWidth - TIP_GAP;
    if (leftLeft >= TIP_MARGIN && (vw === 0 || leftLeft + tipWidth <= vw - TIP_MARGIN)) {
      return { left: leftLeft, top: sideTop };
    }
  }

  let top = aboveTop;
  if (top < TIP_MARGIN) top = belowTop;
  if (vh > 0 && top + tipHeight > vh - TIP_MARGIN) top = vh - tipHeight - TIP_MARGIN;
  if (top < TIP_MARGIN) top = TIP_MARGIN;

  return hasRight ? { left, top, overlaps: true } : { left, top };
}

// ---- panel ----

/** A Mac (or iPad) by the browser's own platform report: its keyboard says Option, not Alt. */
export function isMacPlatform(nav: { platform?: string; userAgent?: string; userAgentData?: { platform?: string } } | null | undefined = globalThis.navigator): boolean {
  const p = nav?.userAgentData?.platform || nav?.platform || nav?.userAgent || "";
  return /mac|iphone|ipad/i.test(p);
}

/** The Fill shortcut (manifest "fill-form", Alt+Shift+F, which is Option+Shift+F on a Mac) as the keyboard in front of the person names it. */
export function fillShortcutLabel(mac = isMacPlatform()): string {
  return mac ? "\u2325\u21e7F" : "Alt+Shift+F"; // Option, Shift, F (this module stays ASCII: pageui.test.ts)
}

export interface BoardOptions { onScrape: () => void; onStop: () => void }
export interface PanelOptions {
  name: string;
  portal?: { text: string; tone?: BadgeTone };
  /** Shortcut chip on Fill, such as Option+Shift+F (its symbols) on a Mac or "Alt+Shift+F" elsewhere (fillShortcutLabel). */
  shortcut?: string;
  onFill: () => void;
  onSave: () => void;
  onClear: () => void;
  onSuggest: () => void;
  onReview: () => void;
  onUndo: () => void;
  onMinimize?: (minimized: boolean) => void;
  onClose: () => void;
  board?: BoardOptions;
  /** Whether a click on Fill or Undo is a person's. Defaults to the browser's `isTrusted`; only the DOM test page, which can script events alone, passes another. */
  isTrusted?: (ev: Event) => boolean;
}
export interface BoardHandle {
  el: HTMLElement;
  scrape: HTMLButtonElement;
  stop: HTMLButtonElement;
  setText(text: string): void;
  setRunning(running: boolean): void;
}
export interface PanelHandle {
  el: HTMLElement;
  /** Drag this to move the dock (give it to Ui.drag). */
  dragHandle: HTMLElement;
  /** Move the dock between viewport corners with a click or arrow keys (give it to Ui.drag). */
  move: HTMLButtonElement;
  fill: HTMLButtonElement;
  /** Fill on the folded pill (shown only while the panel is minimised or folded out of the way). */
  quickFill: HTMLButtonElement;
  save: HTMLButtonElement;
  clear: HTMLButtonElement;
  suggest: HTMLButtonElement;
  review: HTMLButtonElement;
  undo: HTMLButtonElement;
  minimize: HTMLButtonElement;
  close: HTMLButtonElement;
  board: BoardHandle | null;
  /** Two lines, in the role=status region; the title never carries status. */
  setStatus(main: string, sub?: string): void;
  setUndo(visible: boolean): void;
  setMinimized(min: boolean): void;
  setBusy(busy: boolean): void;
  setPortal(portal: { text: string; tone?: BadgeTone } | null): void;
}

const MOVE_PATH = "M12 3v18M3 12h18M9 6l3-3 3 3M9 18l3 3 3-3M6 9l-3 3 3 3M18 9l3 3-3 3";
const MIN_PATH = "M5 12h14";
const CLOSE_PATH = "M6 6l12 12M18 6L6 18";

export function boardCard(doc: Document, o: BoardOptions): BoardHandle {
  const el = make(doc, "div", "card");
  const head = make(doc, "div", "card-head");
  head.append(make(doc, "h3", "card-title", "Job board"));
  const note = make(doc, "p", "card-note", "");
  const scrape = button(doc, "sm", "Scrape", o.onScrape);
  const stop = button(doc, "sm danger", "Stop", o.onStop);
  setHidden(stop, true);
  const actions = make(doc, "div", "card-actions");
  actions.append(scrape, stop);
  el.append(head, actions, note);
  return {
    el, scrape, stop,
    setText(text) { note.textContent = clip(text); },
    setRunning(running) { setHidden(scrape, running); setHidden(stop, !running); }
  };
}

export function panel(doc: Document, o: PanelOptions): PanelHandle {
  const el = make(doc, "div", "card panel");
  el.setAttribute("role", "region");
  el.setAttribute("aria-label", clip(o.name).replace(/[<>]/g, "").trim() || "Vani");
  const dragHandle = make(doc, "div", "drag");
  const name = make(doc, "h2", "card-title", o.name);
  const portalSlot = make(doc, "span", "");
  dragHandle.append(name, portalSlot);

  const move = iconButton(doc, "Move panel", MOVE_PATH);
  const min = iconButton(doc, "Minimise", MIN_PATH);
  const close = iconButton(doc, "Close", CLOSE_PATH, o.onClose);
  const headActions = make(doc, "div", "head-actions");
  // Fill on the folded pill, so a minimised panel fills without being expanded first. Shown only while folded (CSS); the same
  // person-only click as the body's Fill.
  const quickFill = button(doc, "sm primary quick-fill", "Fill", o.onFill, o.isTrusted ?? ((ev: Event) => ev.isTrusted === true));
  quickFill.setAttribute("aria-label", o.shortcut ? `Fill (${clip(o.shortcut, 24)})` : "Fill");
  quickFill.setAttribute("title", o.shortcut ? `Fill this form (${clip(o.shortcut, 24)})` : "Fill this form");
  headActions.append(quickFill, move, min, close);
  const head = make(doc, "div", "card-head");
  head.append(dragHandle, headActions);

  const body = make(doc, "div", "body");
  const status = make(doc, "div", "status");
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  const main = make(doc, "p", "status-main", "");
  const sub = make(doc, "p", "status-sub", "");
  const subText = make(doc, "span", "", "");
  // Fill and Undo write to the page's fields: only a person's click runs them (a page can script a click, never a trusted one).
  const trusted = o.isTrusted ?? ((ev: Event) => ev.isTrusted === true);
  const undo = button(doc, "link-btn", "Undo", o.onUndo, trusted);
  setHidden(undo, true);
  sub.append(subText, undo);
  status.append(main, sub);

  const shortcut = clip(o.shortcut ?? "", 24);
  const fill = button(doc, "primary", "Fill", o.onFill, trusted);
  fill.setAttribute("title", shortcut ? "Fill this form (" + shortcut + ")" : "Fill this form");
  if (shortcut) {
    const kbd = make(doc, "span", "kbd", shortcut);
    kbd.setAttribute("aria-hidden", "true");
    fill.append(kbd);
    fill.setAttribute("aria-keyshortcuts", "Alt+Shift+F");
  }
  const save = button(doc, "", "Save", o.onSave);
  const clear = button(doc, "", "Clear", o.onClear);
  const row1 = make(doc, "div", "row");
  row1.append(fill, save, clear);
  const suggest = button(doc, "sm accent", "Suggest", o.onSuggest);
  const review = button(doc, "sm", "Review", o.onReview);
  const row2 = make(doc, "div", "row");
  row2.append(suggest, review);
  body.append(status, row1, row2);

  const board = o.board ? boardCard(doc, o.board) : null;
  if (board) body.append(board.el);
  el.append(head, body);

  const actionButtons = [fill, quickFill, save, clear, suggest, review];
  let minimized = false;
  const setMinimized = (m: boolean): void => {
    minimized = m;
    if (m) el.setAttribute("data-min", "");
    else el.removeAttribute("data-min");
    min.setAttribute("aria-label", m ? "Expand" : "Minimise");
    min.setAttribute("title", m ? "Expand" : "Minimise");
    min.setAttribute("aria-expanded", m ? "false" : "true");
  };
  setMinimized(false);
  // A fold the kit made to keep clear of a control is not the person's choice: a click on its button expands it and leaves
  // the remembered minimised state alone. Anything else the person does to it is theirs.
  const person = (): boolean => {
    const stack = el.closest?.(".stack");
    if (!stack?.hasAttribute("data-yield")) return false;
    el.dispatchEvent(new Event(PERSON_EVENT, { bubbles: true }));
    return true;
  };
  min.addEventListener("click", () => {
    if (person()) return;
    setMinimized(!minimized);
    o.onMinimize?.(minimized);
  });
  // Escape inside the panel puts it away, as a person's keypress only (a page script's dispatched event is not one).
  el.addEventListener("keydown", (ev: Event) => {
    if (!trusted(ev) || (ev as KeyboardEvent).key !== "Escape" || minimized) return;
    ev.stopPropagation(); // handled here: a page's own Escape handler (closing its dialog) does not also get it
    person();
    setMinimized(true);
    o.onMinimize?.(true);
    min.focus({ preventScroll: true }); // the body is hidden now: focus goes to the expand button, not to the page's body
  });

  const handle: PanelHandle = {
    el, dragHandle, move, fill, quickFill, save, clear, suggest, review, undo, minimize: min, close, board,
    setStatus(m, s) {
      main.textContent = clip(m);
      subText.textContent = clip(s ?? "");
    },
    setUndo(visible) { setHidden(undo, !visible); },
    setMinimized,
    setBusy(busy) {
      for (const b of actionButtons) {
        if (busy) b.setAttribute("disabled", "");
        else b.removeAttribute("disabled");
      }
    },
    setPortal(p) {
      portalSlot.textContent = "";
      if (p) portalSlot.append(badge(doc, p.text, p.tone ?? "muted"));
    }
  };
  handle.setPortal(o.portal ?? null);
  return handle;
}

// ---- notice, tooltip ----

export interface NoticeAction { label: string; onClick: () => void }

export function notice(doc: Document, text: string, primary?: NoticeAction, secondary?: NoticeAction): HTMLElement {
  const el = make(doc, "div", "card notice");
  el.append(make(doc, "p", "", text));
  if (primary || secondary) {
    const actions = make(doc, "div", "card-actions");
    if (primary) actions.append(button(doc, "primary sm", primary.label, primary.onClick));
    if (secondary) actions.append(button(doc, "sm", secondary.label, secondary.onClick));
    el.append(actions);
  }
  return el;
}

/** `trusted`: runs for a person's click only (trustedClick), never one a page script dispatched; for a button that binds, attaches or spends. */
export interface NoticeButton { label: string; onClick: () => void; primary?: boolean; disabled?: boolean; trusted?: boolean }

/** A notice card with any number of buttons (notice() holds two): the resume offer asks with up to four. */
export function noticeCard(doc: Document, text: string, buttons: readonly NoticeButton[] = []): HTMLElement {
  const card = notice(doc, text);
  if (buttons.length) {
    const row = make(doc, "div", "card-actions");
    for (const b of buttons) {
      const el = button(doc, b.primary ? "primary sm" : "sm", b.label, b.onClick, b.trusted ? ev => ev.isTrusted === true : undefined);
      if (b.disabled) el.setAttribute("disabled", "");
      row.append(el);
    }
    card.append(row);
  }
  return card;
}

/** The cards stacked in the notices layer. Each key keeps one card: putting a key again replaces it, and null clears it. */
export interface NoticeStack {
  put(key: string, card: HTMLElement | null): void;
  has(key: string): boolean;
}

function activeInRoot(node: Node): Element | null {
  const root = typeof node.getRootNode === "function" ? node.getRootNode() : null;
  if (root && "activeElement" in root) {
    const active = (root as Document | ShadowRoot).activeElement;
    if (active) return active;
  }
  return node.ownerDocument?.activeElement ?? null;
}

function buttonLabel(el: Element): string {
  return (el.getAttribute?.("aria-label") ?? el.textContent ?? "").trim();
}

/** `layer` is asked for each time a card is put, so a host the page removed and the kit mounted again is the one used. */
export function createNoticeStack(layer: () => HTMLElement): NoticeStack {
  const slots = new Map<string, HTMLElement>();
  return {
    put(key, card) {
      const prev = slots.get(key);
      let hadFocus = false;
      let focusedLabel = "";
      if (prev) {
        const active = activeInRoot(prev);
        if (active && typeof prev.contains === "function" && prev.contains(active)) {
          hadFocus = true;
          focusedLabel = buttonLabel(active);
        }
        prev.remove();
      }
      slots.delete(key);
      if (!card) return;
      layer().append(card);
      slots.set(key, card);
      if (hadFocus && typeof card.querySelectorAll === "function") {
        const enabled = Array.from(card.querySelectorAll<HTMLButtonElement>("button")).filter(
          b => !b.disabled && !b.hasAttribute?.("disabled") && !b.hasAttribute?.("hidden")
        );
        const target = (focusedLabel ? enabled.find(b => buttonLabel(b) === focusedLabel) : undefined) ?? enabled[0];
        if (target && typeof target.focus === "function") {
          target.focus({ preventScroll: true });
        }
      }
    },
    has: key => slots.has(key)
  };
}

export function tooltip(doc: Document, badgeText: string, text: string, tone: BadgeTone = "ok"): HTMLElement {
  const el = make(doc, "div", "tip");
  el.setAttribute("role", "tooltip");
  el.append(badge(doc, badgeText, tone), make(doc, "p", "", text));
  return el;
}
