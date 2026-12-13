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
/** Most rows a section shows when the caller gives no limit, and the ceiling on any limit. */
export const DEFAULT_SECTION_MAX = 10;
export const SECTION_MAX_CEILING = 50;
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
  ":where(button) { font: inherit; font-size: 12px; font-weight: 500; padding: 6px 12px; border-radius: var(--radius-sm); border: 1px solid var(--border);",
  "  background: var(--surface); color: var(--text); cursor: pointer; display: inline-flex; align-items: center; justify-content: center; gap: 6px;",
  "  max-width: 100%; overflow-wrap: anywhere; transition: all 0.15s cubic-bezier(0.4, 0, 0.2, 1); }",
  ":where(button:hover:not(:disabled)) { background: var(--surface-hover); border-color: var(--border-hover); }",
  ":where(button:active:not(:disabled)) { background: var(--surface-active); transform: translateY(1px); }",
  "button:focus-visible, summary:focus-visible, a.stitle:focus-visible, .ssave input[type=\"checkbox\"]:focus-visible { outline: 2px solid var(--accent-text); outline-offset: 2px; }",
  "button:disabled { opacity: 0.5; cursor: default; }",
  "button.primary { background: var(--accent); color: #fff; border-color: var(--accent); font-weight: 600; }",
  "button.primary:hover:not(:disabled) { background: var(--accent-hover); border-color: var(--accent-hover); }",
  "button.primary:active:not(:disabled) { background: var(--accent-active); border-color: var(--accent-active); }",
  "button.accent { background: var(--ai); color: #fff; border-color: var(--ai); }",
  "button.accent:hover:not(:disabled) { background: var(--ai-hover); border-color: var(--ai-hover); }",
  "button.accent:active:not(:disabled) { background: var(--ai-active); border-color: var(--ai-active); }",
  "button.danger { background: var(--danger-bg); color: var(--danger-text); border-color: var(--danger-border); }",
  "button.danger:hover:not(:disabled) { background: var(--danger-fill); color: #fff; border-color: var(--danger-fill); }",
  "button.danger:active:not(:disabled) { background: var(--danger-active); color: #fff; border-color: var(--danger-active); }",
  "button.sm { padding: 3px 8px; font-size: 11px; border-radius: var(--radius-sm); }",
  ".icon-btn { width: 28px; height: 28px; padding: 0; background: var(--bg); color: var(--muted); }",
  ".icon-btn:hover:not(:disabled) { color: var(--text); background: var(--surface-hover); }",
  ".link-btn { min-width: 24px; min-height: 24px; padding: 2px 4px; border: none; background: none; color: var(--accent-text); font-size: 11px; justify-content: flex-start; text-align: left; }",
  ".link-btn:hover:not(:disabled) { background: none; text-decoration: underline; }",
  ".kbd { font-size: 10px; padding: 1px 5px; border-radius: var(--radius-xs); background: var(--kbd-bg); border: 1px solid var(--kbd-border);",
  "  font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-weight: 600; }",
  "details.card > summary { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); cursor: pointer; list-style: none; }",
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
  ".dr textarea { font: inherit; width: 100%; min-height: 96px; background: var(--bg); color: var(--text); border: 1px solid var(--border); border-radius: var(--radius-sm); padding: var(--s2); resize: vertical; }",
  ".dr textarea:focus-visible { outline: 2px solid var(--ai-text); outline-offset: 1px; }",
  ".sjob { display: flex; gap: var(--s2); align-items: flex-start; justify-content: space-between; }",
  ".sjob-main { min-width: 0; flex: 1; }",
  ".stitle { display: block; font-weight: 600; color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-decoration: none; }",
  "a.stitle:hover { text-decoration: underline; }",
  "a.stitle:focus-visible { border-radius: var(--radius-xs); outline: 2px solid var(--accent-text); outline-offset: 1px; }",
  ".ssub { font-size: 11px; color: var(--muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }",
  ".ssave { margin-top: var(--s2); display: flex; flex-direction: column; gap: var(--s2); }",
  ".ssave label { display: flex; gap: var(--s1); align-items: center; font-size: 12px; }",
  ".ssave input[type=\"checkbox\"]:focus-visible { outline: 2px solid var(--accent-text); outline-offset: 2px; }",
  ".overlay > .tip { pointer-events: auto; }",
  ".sr-only { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); clip-path: inset(50%); white-space: nowrap; border: 0; }",
  "dialog.rv-back { position: fixed; inset: 0; width: 100%; height: 100%; max-width: none; max-height: none; margin: 0; padding: 0; border: 0; background: transparent; color: var(--text); font: inherit; }",
  "dialog.rv-back:not([open]) { display: none; }",
  "dialog.rv-back[open] { display: flex; align-items: center; justify-content: center; }",
  "dialog.rv-back::backdrop { background: rgba(0, 0, 0, 0.5); }",
  ".rv-box { display: flex; flex-direction: column; gap: var(--s2); width: min(920px, calc(100% - 48px)); height: min(90vh, calc(100% - 48px)); overflow: hidden; }",
  ".rv-bar { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); }",
  ".rv-pdf { flex: 1; width: 100%; border: 0; background: #fff; }"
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

export function badge(doc: Document, text: string, tone: BadgeTone = "muted"): HTMLElement {
  const t = TONES.includes(tone) ? tone : "muted";
  return make(doc, "span", "badge badge-" + t, text);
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
    const covered = overlapOf(contentBox(vw, vh, d.right, d.bottom, d.side === "left" ? "left" : "right", size, stackWidth), controls);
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
  destroy(): void;
}

const mounted = new WeakMap<Document, Ui>();

function coord(n: unknown, fallback: number): number {
  return typeof n === "number" && Number.isFinite(n) ? Math.min(MAX_COORD, Math.max(0, Math.round(n))) : fallback;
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
const MAX_PRIMARY_RECT_READS = 400;
const MAX_RECT_READS = 2000;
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

/** Fixed or sticky elements lying along the top or bottom edge, found by what is at a few points there (bounded; no page-wide style scan). */
export function scanBars(doc: Document, view: Window, host: Element): Box[] {
  const vw = doc.documentElement?.clientWidth || view.innerWidth;
  const vh = doc.documentElement?.clientHeight || view.innerHeight;
  const bars: Box[] = [];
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
          bars.push({ left: r.left, top: r.top, right: r.right, bottom: r.bottom });
          break;
        }
      }
    }
  }
  return bars;
}

export function mountUi(doc: Document, opts: MountOptions = {}): Ui {
  const prior = mounted.get(doc);
  if (prior && prior.host.isConnected) return prior;
  prior?.destroy(); // a host the page removed: its observers and timers go with it

  const host = doc.createElement("div");
  host.setAttribute(HOST_ATTR, "");
  const root = host.attachShadow({ mode: "closed" });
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
  const writeRules = (): void => {
    const tipRule = tip ? " .tip { left: " + tip.x + "px; top: " + tip.y + "px; }" : "";
    rules.textContent = ".stack { right: " + pos.right + "px; bottom: " + pos.bottom + "px; }" + tipRule;
  };
  const saved = opts.getPos?.();
  if (saved) pos = { right: coord(saved.right, 16), bottom: coord(saved.bottom, 16) };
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

  const view = doc.defaultView;
  const live = !!view && typeof view.requestAnimationFrame === "function" && typeof MutationObserver === "function" && typeof ResizeObserver === "function";
  const hasIO = live && typeof IntersectionObserver === "function";
  const stops: Array<() => void> = [];

  /** Cached fixed/sticky bars; refreshed only on mount, resize, or structural DOM changes. */
  let cachedBars: Box[] = [];
  let barsDirty = true;
  /** Observed primary controls' latest viewport rects (when IntersectionObserver is available). */
  const visiblePrimaries = new Map<Element, Box>();
  const observedControls = new Set<Element>();
  const shadowObservers = new Map<ShadowRoot, MutationObserver>();
  const MAX_OBSERVED_CONTROLS = MAX_PRIMARY_RECT_READS;
  const MAX_SHADOW_ROOTS = 64;
  let rectsStale = false;

  const boxFromRect = (r: { left: number; top: number; right: number; bottom: number; width: number; height: number }): Box | null => {
    if (!(r.width >= 4 && r.height >= 4)) return null;
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom };
  };

  const isVisibleControl = (el: Element, vw: number, vh: number, box: Box): boolean => {
    if (!el.isConnected || el === host || host.contains(el)) return false;
    if (box.right <= 0 || box.bottom <= 0 || box.left >= vw || box.top >= vh) return false;
    if (isLink(el) && !/\b(btn|button)\b/i.test(el.getAttribute("class") ?? "")) return false;
    const checkVis = (el as Element & { checkVisibility?: () => boolean }).checkVisibility;
    if (typeof checkVis === "function" && !checkVis.call(el)) return false;
    return true;
  };

  const scanSecondaryControls = (vw: number, vh: number, roots: readonly ParentNode[]): AvoidControl[] => {
    const out: AvoidControl[] = [];
    const seen = new Set<Element>();
    let reads = 0;
    const pass = (list: ArrayLike<Element>): void => {
      let onScreen = 0;
      const n = Math.min(list.length, MAX_LOOKED_AT);
      for (let i = 0; i < n && onScreen < MAX_EXAMINED && reads < MAX_RECT_READS && out.length < MAX_AVOID_CONTROLS; i++) {
        const el = list[i]!;
        if (seen.has(el) || el === host || host.contains(el)) continue;
        const r = el.getBoundingClientRect();
        reads++;
        seen.add(el);
        const box = boxFromRect(r);
        if (!box || !isVisibleControl(el, vw, vh, box)) continue;
        onScreen++;
        out.push({ box, weight: primaryOf(el) ? PRIMARY_WEIGHT : CONTROL_WEIGHT });
      }
    };
    for (const r of roots) {
      if (reads >= MAX_RECT_READS || out.length >= MAX_AVOID_CONTROLS) break;
      pass(Array.from(r.querySelectorAll(BUTTON_SELECTOR)));
      pass(Array.from(r.querySelectorAll(FIELD_SELECTOR)));
    }
    return out;
  };

  const observedControlsList = (vw: number, vh: number, scanOpts: ScanControlsOptions): AvoidControl[] => {
    const primaries: AvoidControl[] = [];
    for (const [el, cached] of [...visiblePrimaries]) {
      if (!el.isConnected) { visiblePrimaries.delete(el); continue; }
      let box: Box | null = cached;
      if (rectsStale) {
        box = boxFromRect(el.getBoundingClientRect());
        if (box) visiblePrimaries.set(el, box);
        else { visiblePrimaries.delete(el); continue; }
      }
      if (!isVisibleControl(el, vw, vh, box)) continue;
      primaries.push({ box, weight: PRIMARY_WEIGHT });
    }
    rectsStale = false;
    if (scanOpts.primaryOnly) return primaries;
    if (scanOpts.currentBox) {
      const maxArea = vw * vh * MAX_CONTROL_SHARE;
      const bounded = boundControls(primaries).filter(c => (c.box.right - c.box.left) * (c.box.bottom - c.box.top) <= maxArea);
      if (overlapOf(scanOpts.currentBox, bounded).primary <= 0) return primaries;
    }
    const roots: ParentNode[] = [doc];
    for (const sr of shadowObservers.keys()) if (sr.host?.isConnected) roots.push(sr);
    return [...primaries, ...scanSecondaryControls(vw, vh, roots)];
  };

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

  const check = (): void => {
    if (destroyed) return;
    if (!host.isConnected) { ui.destroy(); return; } // a host the page removed: its observers and timer go with it
    if (dragging || !view || doc.hidden) return;
    dirty = false;
    const vw = doc.documentElement.clientWidth || view.innerWidth;
    const vh = doc.documentElement.clientHeight || view.innerHeight;
    const size = footprint();
    if (!size) return;
    const folded = panelMin();
    if (!yielded && !folded) full = size;
    const stackWidth = stack.getBoundingClientRect().width;
    if (dragged) setSide(pos.right + stackWidth / 2 > vw / 2 ? "left" : "right");
    const effectiveSize = yielded && full ? full : size;
    const bars = hasIO ? (barsDirty ? (barsDirty = false, cachedBars = scanBars(doc, view, host)) : cachedBars) : scanBars(doc, view, host);
    let scanOpts: ScanControlsOptions;
    if (dragged) {
      scanOpts = { primaryOnly: true };
    } else if (positive(vw) && positive(vh)) {
      const effStackWidth = positive(stackWidth) ? stackWidth : effectiveSize.width;
      const lifts = barLifts(vw, vh, bars);
      const roomX = vw - effStackWidth;
      const roomY = vh - effectiveSize.height;
      const curCorner: Corner = corner ?? CORNERS[0]!;
      const curSide: Side = curCorner === "br" || curCorner === "tr" ? "right" : "left";
      const curBottom = curCorner === "br" || curCorner === "bl" ? DOCK_MARGIN + lifts.bottom : roomY - DOCK_MARGIN - lifts.top;
      const curRight = curSide === "right" ? DOCK_MARGIN : roomX - DOCK_MARGIN;
      scanOpts = { currentBox: contentBox(vw, vh, clampInset(curRight, roomX), clampInset(curBottom, roomY), curSide, effectiveSize, effStackWidth) };
    } else {
      scanOpts = {};
    }
    const input: AvoidInput = {
      viewport: { width: vw, height: vh },
      size: effectiveSize,
      stackWidth,
      controls: hasIO ? observedControlsList(vw, vh, scanOpts) : scanControls(doc, view, host, scanOpts),
      bars,
      current: corner,
      dragged: dragged ? { right: pos.right, bottom: pos.bottom, side: pos.right + stackWidth / 2 > vw / 2 ? "left" : "right" } : null
    };
    const decision = decideDock(input);
    const now = Date.now();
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
      if (yielded && !dragged) {
        const pill = decideDock({ ...input, size });
        if (pill.action === "place" && (pill.placement.corner !== corner || pill.placement.right !== pos.right || pill.placement.bottom !== pos.bottom) && change()) applyPlacement(pill.placement);
      }
      if (held || folded || yielded) return;
      // A panel being typed in keeps its focus, so it is asked again later; a button's focus moves to the header button.
      if (typing()) { dirty = true; later(SAFETY_MS); return; }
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
    if (hasIO) {
      // Observer-driven avoidance: zero scroll listeners and zero safety polling intervals.
      const onVpIntersect: IntersectionObserverCallback = (entries) => {
        if (destroyed) return;
        let changed = false;
        for (const entry of entries) {
          const el = entry.target;
          if (!el.isConnected || !entry.isIntersecting) {
            if (visiblePrimaries.delete(el)) changed = true;
            continue;
          }
          const box = boxFromRect(entry.boundingClientRect);
          if (box) {
            visiblePrimaries.set(el, box);
            changed = true;
          }
        }
        if (changed) { dirty = true; schedule(); }
      };
      const onBandIntersect: IntersectionObserverCallback = (entries) => {
        if (destroyed) return;
        let changed = false;
        for (const entry of entries) {
          const el = entry.target;
          if (!el.isConnected) {
            if (visiblePrimaries.delete(el)) changed = true;
            continue;
          }
          if (entry.isIntersecting) {
            const box = boxFromRect(entry.boundingClientRect);
            if (box) {
              visiblePrimaries.set(el, box);
              changed = true;
            }
          }
        }
        if (changed) { dirty = true; schedule(); }
      };
      const vpObserver = new IntersectionObserver(onVpIntersect, { root: null, threshold: [0, 0.25, 0.5, 0.75, 1] });
      const bottomBandObserver = new IntersectionObserver(onBandIntersect, { root: null, rootMargin: "-65% 0px 0px 0px", threshold: [0, 0.25, 0.5, 0.75, 1] });
      const topBandObserver = new IntersectionObserver(onBandIntersect, { root: null, rootMargin: "0px 0px -65% 0px", threshold: [0, 0.25, 0.5, 0.75, 1] });

      const observeControl = (el: Element): void => {
        if (observedControls.has(el) || observedControls.size >= MAX_OBSERVED_CONTROLS) return;
        if (el === host || host.contains(el)) return;
        if (!primaryOf(el)) return;
        observedControls.add(el);
        vpObserver.observe(el);
        bottomBandObserver.observe(el);
        topBandObserver.observe(el);
      };

      const unobserveControl = (el: Element): void => {
        if (!observedControls.delete(el)) return;
        visiblePrimaries.delete(el);
        vpObserver.unobserve(el);
        bottomBandObserver.unobserve(el);
        topBandObserver.unobserve(el);
      };

      const pruneDisconnected = (): void => {
        for (const el of [...observedControls]) {
          if (!el.isConnected) unobserveControl(el);
        }
        for (const [sr, mo] of [...shadowObservers]) {
          if (!sr.host?.isConnected) {
            mo.disconnect();
            shadowObservers.delete(sr);
          }
        }
      };

      let debounce: number | undefined;
      const scheduleStructural = (): void => {
        barsDirty = true;
        rectsStale = true;
        dirty = true;
        if (destroyed || doc.hidden || debounce !== undefined) return;
        debounce = view.setTimeout(() => { debounce = undefined; throttled(); }, MUTATION_DEBOUNCE_MS);
      };

      const handleMutations: MutationCallback = (records) => {
        if (destroyed) return;
        if (!host.isConnected) { ui.destroy(); return; }
        let removedAny = false;
        let touched = false;
        for (const rec of records) {
          for (const n of Array.from(rec.addedNodes)) {
            if (n.nodeType !== 1) continue;
            const el = n as Element;
            if (el === host || host.contains(el)) continue;
            touched = true;
            observeSubtree(el);
          }
          for (const n of Array.from(rec.removedNodes)) {
            if (n.nodeType !== 1) continue;
            if (n === host) { ui.destroy(); return; }
            removedAny = true;
            touched = true;
          }
        }
        if (removedAny) pruneDisconnected();
        if (touched) scheduleStructural();
      };

      const watchShadow = (sr: ShadowRoot): void => {
        if (shadowObservers.has(sr) || shadowObservers.size >= MAX_SHADOW_ROOTS) return;
        if (sr === root) return;
        const mo = new MutationObserver(handleMutations);
        mo.observe(sr, { childList: true, subtree: true });
        shadowObservers.set(sr, mo);
        observeSubtree(sr);
      };

      const observeSubtree = (node: ParentNode): void => {
        if (node === host) return;
        if ((node as Element).nodeType === 1) {
          const el = node as Element;
          if (host.contains(el)) return;
          if (el.matches?.(PRIMARY_SELECTOR) || el.matches?.(WORDED_SELECTOR)) observeControl(el);
          if (el.shadowRoot) watchShadow(el.shadowRoot);
        }
        if (typeof node.querySelectorAll !== "function") return;
        const primaries = node.querySelectorAll(PRIMARY_SELECTOR);
        const pCap = Math.min(primaries.length, MAX_LOOKED_AT);
        for (let i = 0; i < pCap && observedControls.size < MAX_OBSERVED_CONTROLS; i++) observeControl(primaries[i]!);
        const worded = node.querySelectorAll(WORDED_SELECTOR);
        const wCap = Math.min(worded.length, MAX_LOOKED_AT);
        for (let i = 0; i < wCap && observedControls.size < MAX_OBSERVED_CONTROLS; i++) observeControl(worded[i]!);
        // Discover open same-origin shadow roots within this subtree (bounded).
        if (shadowObservers.size < MAX_SHADOW_ROOTS) {
          const all = node.querySelectorAll("*");
          const aCap = Math.min(all.length, MAX_EXAMINED);
          for (let i = 0; i < aCap && shadowObservers.size < MAX_SHADOW_ROOTS; i++) {
            const sr = all[i]!.shadowRoot;
            if (sr) watchShadow(sr);
          }
        }
      };

      const onShift = (): void => { barsDirty = true; rectsStale = true; throttled(); };
      view.addEventListener("resize", onShift, opt);
      const onVisibility = (): void => { if (!doc.hidden) { barsDirty = true; rectsStale = true; dirty = true; schedule(); } };
      doc.addEventListener("visibilitychange", onVisibility);
      const SHIFTS = ["load", "transitionend", "animationend"] as const;
      for (const t of SHIFTS) doc.addEventListener(t, onShift, opt);

      const pageChanged = new MutationObserver(handleMutations);
      const watchTarget = doc.documentElement ?? doc.body;
      if (watchTarget) {
        pageChanged.observe(watchTarget, { childList: true, subtree: true });
        observeSubtree(watchTarget);
      }

      const markAndSchedule = (): void => { dirty = true; schedule(); };
      const ownChanged = new MutationObserver(markAndSchedule);
      ownChanged.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-min", "hidden", "data-yield"] });
      const resized = new ResizeObserver((entries) => {
        for (const e of entries) {
          if (e.target === doc.documentElement) { barsDirty = true; rectsStale = true; }
        }
        markAndSchedule();
      });
      resized.observe(stack);
      if (doc.documentElement) resized.observe(doc.documentElement);

      stops.push(() => {
        view.removeEventListener("resize", onShift, opt);
        doc.removeEventListener("visibilitychange", onVisibility);
        for (const t of SHIFTS) doc.removeEventListener(t, onShift, opt);
        pageChanged.disconnect();
        if (debounce !== undefined) view.clearTimeout(debounce);
        for (const mo of shadowObservers.values()) mo.disconnect();
        shadowObservers.clear();
        vpObserver.disconnect();
        bottomBandObserver.disconnect();
        topBandObserver.disconnect();
        observedControls.clear();
        visiblePrimaries.clear();
        ownChanged.disconnect();
        resized.disconnect();
        if (frame) view.cancelAnimationFrame(frame);
        if (trailing !== undefined) view.clearTimeout(trailing);
      });
      schedule();
    } else {
      // Graceful degradation for environments without IntersectionObserver (e.g. JSDOM / headless unit harnesses).
      view.addEventListener("scroll", throttled, opt);
      view.addEventListener("resize", throttled, opt);
      const onVisibility = (): void => { if (!doc.hidden) { dirty = true; schedule(); } };
      doc.addEventListener("visibilitychange", onVisibility);
      const SHIFTS = ["load", "transitionend", "animationend"] as const;
      for (const t of SHIFTS) doc.addEventListener(t, throttled, opt);
      stops.push(() => {
        view.removeEventListener("scroll", throttled, opt);
        view.removeEventListener("resize", throttled, opt);
        doc.removeEventListener("visibilitychange", onVisibility);
        for (const t of SHIFTS) doc.removeEventListener(t, throttled, opt);
      });
      let debounce: number | undefined;
      const pageChanged = new MutationObserver(() => {
        dirty = true;
        if (destroyed || doc.hidden || debounce !== undefined) return;
        debounce = view.setTimeout(() => { debounce = undefined; throttled(); }, MUTATION_DEBOUNCE_MS);
      });
      const watch = (): void => { if (doc.body) pageChanged.observe(doc.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["class", "style", "hidden", "disabled", "aria-hidden"] }); };
      watch();
      stops.push(() => { pageChanged.disconnect(); if (debounce !== undefined) view.clearTimeout(debounce); });
      const markAndSchedule = (): void => { dirty = true; schedule(); };
      const ownChanged = new MutationObserver(markAndSchedule);
      ownChanged.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-min", "hidden", "data-yield"] });
      const resized = new ResizeObserver(markAndSchedule);
      resized.observe(stack);
      stops.push(() => { ownChanged.disconnect(); resized.disconnect(); });
      const safety = view.setInterval(() => { if (!host.isConnected) ui.destroy(); else if (dirty && !doc.hidden && footprint()) schedule(); }, SAFETY_MS);
      stops.push(() => view.clearInterval(safety));
      stops.push(() => { if (frame) view.cancelAnimationFrame(frame); if (trailing !== undefined) view.clearTimeout(trailing); });
      schedule();
    }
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
    applyPlacement({
      corner: target,
      side,
      right: Math.round(clampInset(right, roomX)),
      bottom: Math.round(clampInset(bottom, roomY))
    });
    dragged = true;
    opts.setPos?.({ ...pos });
    if (view && live) schedule();
  };

  const ui: Ui = {
    host, root, dock, notices, overlay, live: liveRegion,
    announce(text) { liveRegion.textContent = clip(text); },
    drag(handle, moveBtn) {
      handle.addEventListener("pointerdown", (down: PointerEvent) => {
        if (down.button !== 0) return;
        const win = doc.defaultView;
        const maxX = Math.max(0, (win?.innerWidth ?? MAX_COORD) - 48);
        const maxY = Math.max(0, (win?.innerHeight ?? MAX_COORD) - 48);
        const start = { x: down.clientX, y: down.clientY, right: pos.right, bottom: pos.bottom };
        let moved = false;
        dragging = true;
        stack.setAttribute("data-drag", "");
        const move = (e: PointerEvent): void => {
          moved = true;
          pos = {
            right: Math.min(maxX, coord(start.right - (e.clientX - start.x), start.right)),
            bottom: Math.min(maxY, coord(start.bottom - (e.clientY - start.y), start.bottom))
          };
          writeRules();
        };
        const up = (): void => {
          doc.removeEventListener("pointermove", move);
          doc.removeEventListener("pointerup", up);
          doc.removeEventListener("pointercancel", up);
          dragging = false;
          stack.removeAttribute("data-drag");
          // A click on the handle is not a drag: only a move makes the spot the person's own.
          if (!moved) return;
          corner = null;
          dragged = true;
          const w = stack.getBoundingClientRect().width;
          const vw = doc.documentElement?.clientWidth || win?.innerWidth || 0;
          setSide(vw > 0 && pos.right + w / 2 > vw / 2 ? "left" : "right");
          opts.setPos?.({ ...pos });
          if (view && live) schedule();
        };
        doc.addEventListener("pointermove", move);
        doc.addEventListener("pointerup", up);
        doc.addEventListener("pointercancel", up);
      });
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

export interface TipRect { left: number; top: number; bottom: number }
export interface TipSize { width: number; height: number }
export interface TipViewport { width: number; height: number }

export const TIP_MARGIN = 10;
export const TIP_GAP = 6;
export const TIP_DEFAULT_WIDTH = 260;
export const TIP_DEFAULT_HEIGHT = 64;

/**
 * Place a fixed-position tooltip above `rect` (or below when space above is too small),
 * clamped inside `viewport` with a 10px margin using the tooltip's measured bounds.
 */
export function computeTipPosition(
  rect: TipRect,
  tip: TipSize,
  viewport: TipViewport,
): { left: number; top: number } {
  const tipWidth = Number.isFinite(tip.width) && tip.width > 0 ? tip.width : TIP_DEFAULT_WIDTH;
  const tipHeight = Number.isFinite(tip.height) && tip.height > 0 ? tip.height : TIP_DEFAULT_HEIGHT;
  const vw = Number.isFinite(viewport.width) && viewport.width > 0 ? viewport.width : 0;
  const vh = Number.isFinite(viewport.height) && viewport.height > 0 ? viewport.height : 0;
  const rectLeft = Number.isFinite(rect.left) ? rect.left : 0;
  const rectTop = Number.isFinite(rect.top) ? rect.top : 0;
  const rectBottom = Number.isFinite(rect.bottom) ? rect.bottom : rectTop;

  let left = rectLeft;
  if (vw > 0 && left + tipWidth > vw - TIP_MARGIN) left = vw - tipWidth - TIP_MARGIN;
  if (left < TIP_MARGIN) left = TIP_MARGIN;

  let top = rectTop - tipHeight - TIP_GAP;
  if (top < TIP_MARGIN) top = rectBottom + TIP_GAP;
  if (vh > 0 && top + tipHeight > vh - TIP_MARGIN) top = vh - tipHeight - TIP_MARGIN;
  if (top < TIP_MARGIN) top = TIP_MARGIN;

  return { left, top };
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

// ---- section, notice, tooltip ----

export interface SectionItem { text: string; onSelect?: () => void }

/**
 * A collapsible list of at most max rows. When the caller holds more than it shows (count may exceed items.length,
 * and items may exceed max), the last row says how many more, so a short list is never mistaken for the whole one.
 */
export function section(doc: Document, title: string, count: number, items: readonly (string | SectionItem)[], max: number = DEFAULT_SECTION_MAX): HTMLElement {
  const limit = Number.isFinite(max) ? Math.min(SECTION_MAX_CEILING, Math.max(1, Math.floor(max))) : DEFAULT_SECTION_MAX;
  const total = Math.max(items.length, Number.isFinite(count) ? Math.max(0, Math.floor(count)) : 0);
  const el = make(doc, "details", "card");
  const sum = make(doc, "summary", "");
  sum.append(make(doc, "span", "card-title", title), badge(doc, String(total), "rev"));
  const list = make(doc, "ul", "");
  const shown = items.slice(0, limit);
  for (const item of shown) {
    const li = make(doc, "li", "");
    if (typeof item === "string") li.textContent = clip(item);
    else if (item.onSelect) li.append(button(doc, "link-btn", item.text, item.onSelect));
    else li.textContent = clip(item.text);
    list.append(li);
  }
  const rest = total - shown.length;
  if (rest > 0) list.append(make(doc, "li", "more", "+" + rest + " more"));
  el.append(sum, list);
  return el;
}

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
