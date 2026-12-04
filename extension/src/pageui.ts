// One in-page UI kit for everything the content script puts on a job page: a single closed shadow root
// styled with the toolbar popup's design tokens, with three layers (dock, notices, overlay).
// Pure: the DOM is reached only through the Document passed in, and page-derived text only ever goes in
// through textContent. No inline style attributes (hidden uses the [hidden] attribute, positions are rules in a
// <style> inside the shadow root), no web-accessible resources, and no non-ASCII characters in this file.

const SVG_NS = "http://www.w3.org/2000/svg";
const HOST_ATTR = "data-vani-ui";

/** Longest text any builder writes into one node. Page text is untrusted and unbounded; this bounds it. */
export const MAX_TEXT = 400;
/** Most rows a section shows when the caller gives no limit, and the ceiling on any limit. */
export const DEFAULT_SECTION_MAX = 10;
export const SECTION_MAX_CEILING = 50;
const MAX_COORD = 20000;

export const PAGE_CSS = [
  ":host { all: initial; color-scheme: light dark;",
  "    --ok: #10b981; --ok-dark: #059669; --ok-bg: rgba(16, 185, 129, 0.12); --ok-border: rgba(16, 185, 129, 0.28);",
  "    --rev: #f59e0b; --rev-dark: #d97706; --rev-bg: rgba(245, 158, 11, 0.12); --rev-border: rgba(245, 158, 11, 0.28);",
  "    --ai: #8b5cf6; --ai-bg: rgba(139, 92, 246, 0.12); --ai-border: rgba(139, 92, 246, 0.28);",
  "    --danger: #ef4444; --danger-bg: rgba(239, 68, 68, 0.12); --danger-border: rgba(239, 68, 68, 0.28);",
  "    --bg: #ffffff; --surface: #f8fafc; --surface-card: #ffffff; --surface-hover: #f1f5f9; --surface-active: #e2e8f0;",
  "    --border: #e2e8f0; --border-hover: #cbd5e1; --text: #0f172a; --muted: #64748b;",
  "    --shadow-sm: 0 1px 3px rgba(0, 0, 0, 0.05); --shadow: 0 4px 16px rgba(0, 0, 0, 0.08); --shadow-lg: 0 8px 24px rgba(0, 0, 0, 0.12);",
  "    --radius-sm: 6px; --radius: 10px; --radius-lg: 14px;",
  "    --accent: #047857; --accent-hover: #065f46; --accent-text: #047857; --rev-text: #b45309; --danger-text: #b91c1c;",
  "    --s1: 4px; --s2: 8px; --s3: 12px; --s4: 16px;",
  "}",
  "@media (prefers-color-scheme: dark) {",
  "  :host {",
  "    --accent-hover: #059669; --accent-text: #34d399; --rev-text: #fbbf24; --danger-text: #f87171;",
  "    --bg: #090d16; --surface: #0f172a; --surface-card: #141e33; --surface-hover: #1c2944; --surface-active: #243555;",
  "    --border: #212e47; --border-hover: #314468; --text: #f8fafc; --muted: #94a3b8;",
  "    --shadow-sm: 0 1px 3px rgba(0, 0, 0, 0.35); --shadow: 0 4px 20px rgba(0, 0, 0, 0.45); --shadow-lg: 0 8px 30px rgba(0, 0, 0, 0.6);",
  "  }",
  "}",
  "* { box-sizing: border-box; }",
  "[hidden] { display: none !important; }",
  ".stack { position: fixed; right: 16px; bottom: 16px; z-index: 2147483647; display: flex; flex-direction: column;",
  "  align-items: flex-end; gap: var(--s2); width: min(380px, calc(100vw - 24px)); max-height: calc(100vh - 24px);",
  "  font: 13px/1.5 -apple-system, BlinkMacSystemFont, \"Segoe UI\", Roboto, system-ui, sans-serif; letter-spacing: -0.005em;",
  "  color: var(--text); pointer-events: none; }",
  ".stack > * { pointer-events: auto; width: 100%; }",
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
  ".badge-ai { background: var(--ai-bg); color: var(--ai); border: 1px solid var(--ai-border); }",
  ".badge-muted { background: var(--surface-active); color: var(--muted); border: 1px solid var(--border); }",
  ".badge-danger { background: var(--danger-bg); color: var(--danger-text); border: 1px solid var(--danger-border); }",
  "button { font: inherit; font-size: 12px; font-weight: 500; padding: 6px 12px; border-radius: var(--radius-sm); border: 1px solid var(--border);",
  "  background: var(--surface); color: var(--text); cursor: pointer; display: inline-flex; align-items: center; justify-content: center; gap: 6px;",
  "  transition: all 0.15s cubic-bezier(0.4, 0, 0.2, 1); }",
  "button:hover:not(:disabled) { background: var(--surface-hover); border-color: var(--border-hover); }",
  "button:active:not(:disabled) { background: var(--surface-active); transform: translateY(1px); }",
  "button:focus-visible, summary:focus-visible { outline: 2px solid var(--accent-text); outline-offset: 2px; }",
  "button:disabled { opacity: 0.5; cursor: default; }",
  "button.primary { background: var(--accent); color: #fff; border-color: var(--accent); font-weight: 600; }",
  "button.primary:hover:not(:disabled) { background: var(--accent-hover); border-color: var(--accent-hover); }",
  "button.accent { background: var(--ai); color: #fff; border-color: var(--ai); }",
  "button.danger { background: var(--danger-bg); color: var(--danger-text); border-color: var(--danger-border); }",
  "button.danger:hover:not(:disabled) { background: var(--danger); color: #fff; }",
  "button.sm { padding: 3px 8px; font-size: 11px; border-radius: 5px; }",
  ".icon-btn { width: 28px; height: 28px; padding: 0; background: var(--bg); color: var(--muted); }",
  ".icon-btn:hover:not(:disabled) { color: var(--text); background: var(--surface-hover); }",
  ".link-btn { padding: 0; border: none; background: none; color: var(--accent-text); font-size: 11px; }",
  ".link-btn:hover:not(:disabled) { background: none; text-decoration: underline; }",
  ".kbd { font-size: 10px; padding: 1px 5px; border-radius: 4px; background: rgba(255, 255, 255, 0.24); border: 1px solid rgba(255, 255, 255, 0.35);",
  "  font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-weight: 600; }",
  "details.card > summary { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); cursor: pointer; list-style: none; }",
  "details.card > summary::-webkit-details-marker { display: none; }",
  "details.card > ul { margin: var(--s2) 0 0; padding: 0; list-style: none; max-height: 240px; overflow-y: auto; }",
  "details.card li { padding: 3px 0; font-size: 12px; color: var(--text); overflow-wrap: anywhere; }",
  "details.card li.more { color: var(--muted); }",
  ".notice { display: flex; flex-direction: column; gap: var(--s2); }",
  ".notice p { margin: 0; font-size: 12px; overflow-wrap: anywhere; }",
  ".tip { position: fixed; max-width: min(320px, calc(100vw - 16px)); background: var(--surface-card); border: 1px solid var(--border); border-radius: var(--radius);",
  "  padding: var(--s2) var(--s3); box-shadow: var(--shadow-lg); display: flex; flex-direction: column; gap: var(--s1); align-items: flex-start; }",
  ".tip p { margin: 0; font-size: 12px; overflow-wrap: anywhere; }",
  "@media (prefers-reduced-motion: reduce) { button { transition: none; } }",
  // Rules for the rows the panel's lists hold (questions, drafts, review, scraped jobs) and the overlay.
  ".extra { display: flex; flex-direction: column; gap: var(--s2); margin-top: var(--s2); }",
  ".extra > :empty { display: none; }",
  ".u li { margin: 0 0 var(--s2); padding: var(--s2); border: 1px solid var(--border); border-radius: var(--radius-sm); background: var(--surface); }",
  ".u li.more { border: 0; background: none; padding: 2px 0; color: var(--muted); }",
  ".u li.bad { color: var(--danger-text); }",
  ".q { font-weight: 600; line-height: 1.35; overflow-wrap: anywhere; }",
  ".chip { display: inline-block; margin-top: var(--s1); font-size: 11px; font-weight: 600; padding: 1px 8px; border-radius: 9999px; background: var(--surface-active); color: var(--muted); }",
  ".chip.on { background: var(--ai-bg); color: var(--ai); }",
  ".chip.warn { background: var(--rev-bg); color: var(--rev-text); }",
  ".snip { margin-top: var(--s1); font-size: 12px; color: var(--muted); display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }",
  ".why, .m { margin-top: var(--s1); font-size: 12px; color: var(--muted); overflow-wrap: anywhere; }",
  ".snip, .why, .m, .dr, .sjob, .ssave { user-select: text; }",
  ".h { display: flex; flex-wrap: wrap; gap: var(--s1); margin-top: var(--s2); }",
  ".dr { margin-top: var(--s2); display: flex; flex-direction: column; gap: var(--s2); }",
  ".dr textarea { font: inherit; width: 100%; min-height: 96px; background: var(--bg); color: var(--text); border: 1px solid var(--border); border-radius: var(--radius-sm); padding: var(--s2); resize: vertical; }",
  ".dr textarea:focus-visible { outline: 2px solid var(--ai); outline-offset: 1px; }",
  ".sjob { display: flex; gap: var(--s2); align-items: flex-start; justify-content: space-between; }",
  ".sjob-main { min-width: 0; flex: 1; }",
  ".stitle { display: block; font-weight: 600; color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-decoration: none; }",
  "a.stitle:hover { text-decoration: underline; }",
  ".ssub { font-size: 11px; color: var(--muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }",
  ".ssave { margin-top: var(--s2); display: flex; flex-direction: column; gap: var(--s2); }",
  ".ssave label { display: flex; gap: var(--s1); align-items: center; font-size: 12px; }",
  ".overlay > .tip { pointer-events: none; }",
  ".rv-back { position: fixed; inset: 0; background: rgba(0, 0, 0, 0.5); display: flex; align-items: center; justify-content: center; }",
  ".rv-box { display: flex; flex-direction: column; gap: var(--s2); width: min(920px, calc(100% - 48px)); height: min(90vh, calc(100% - 48px)); overflow: hidden; }",
  ".rv-bar { display: flex; align-items: center; gap: var(--s2); }",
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
  /** Make the element a drag handle for the dock. */
  drag(handle: HTMLElement): void;
  /** Put the overlay tooltip at viewport coordinates (a rule in the shadow root, not an inline style). */
  placeTip(x: number, y: number): void;
  destroy(): void;
}

const mounted = new WeakMap<Document, Ui>();

function coord(n: unknown, fallback: number): number {
  return typeof n === "number" && Number.isFinite(n) ? Math.min(MAX_COORD, Math.max(0, Math.round(n))) : fallback;
}

export function mountUi(doc: Document, opts: MountOptions = {}): Ui {
  const prior = mounted.get(doc);
  if (prior && prior.host.isConnected) return prior;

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
  stack.append(notices, dock);
  root.append(css, rules, stack, overlay);

  let pos: Pos = { right: 16, bottom: 16 };
  const writeRules = (tip?: { x: number; y: number }): void => {
    const tipRule = tip ? " .tip { left: " + tip.x + "px; top: " + tip.y + "px; }" : "";
    rules.textContent = ".stack { right: " + pos.right + "px; bottom: " + pos.bottom + "px; }" + tipRule;
  };
  const saved = opts.getPos?.();
  if (saved) pos = { right: coord(saved.right, 16), bottom: coord(saved.bottom, 16) };
  writeRules();

  const ui: Ui = {
    host, root, dock, notices, overlay,
    drag(handle) {
      handle.addEventListener("pointerdown", (down: PointerEvent) => {
        if (down.button !== 0) return;
        const view = doc.defaultView;
        const maxX = Math.max(0, (view?.innerWidth ?? MAX_COORD) - 48);
        const maxY = Math.max(0, (view?.innerHeight ?? MAX_COORD) - 48);
        const start = { x: down.clientX, y: down.clientY, right: pos.right, bottom: pos.bottom };
        const move = (e: PointerEvent): void => {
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
          opts.setPos?.({ ...pos });
        };
        doc.addEventListener("pointermove", move);
        doc.addEventListener("pointerup", up);
        doc.addEventListener("pointercancel", up);
      });
    },
    placeTip(x, y) { writeRules({ x: coord(x, 0), y: coord(y, 0) }); },
    destroy() {
      host.remove();
      if (mounted.get(doc) === ui) mounted.delete(doc);
    }
  };
  (doc.documentElement ?? doc.body).append(host);
  mounted.set(doc, ui);
  return ui;
}

// ---- panel ----

export interface BoardOptions { onScrape: () => void; onStop: () => void }
export interface PanelOptions {
  name: string;
  portal?: { text: string; tone?: BadgeTone };
  /** Shortcut chip on Fill, such as "Alt+F". */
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
  fill: HTMLButtonElement;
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
  const dragHandle = make(doc, "div", "drag");
  const name = make(doc, "h2", "card-title", o.name);
  const portalSlot = make(doc, "span", "");
  dragHandle.append(name, portalSlot);

  const min = iconButton(doc, "Minimise", MIN_PATH);
  const close = iconButton(doc, "Close", CLOSE_PATH, o.onClose);
  const headActions = make(doc, "div", "head-actions");
  headActions.append(min, close);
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
  if (shortcut) {
    fill.append(make(doc, "span", "kbd", shortcut));
    fill.setAttribute("aria-label", "Fill (" + shortcut + ")");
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

  const actionButtons = [fill, save, clear, suggest, review];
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
  min.addEventListener("click", () => {
    setMinimized(!minimized);
    o.onMinimize?.(minimized);
  });

  const handle: PanelHandle = {
    el, dragHandle, fill, save, clear, suggest, review, undo, minimize: min, close, board,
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
  el.setAttribute("role", "status");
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

/** `layer` is asked for each time a card is put, so a host the page removed and the kit mounted again is the one used. */
export function createNoticeStack(layer: () => HTMLElement): NoticeStack {
  const slots = new Map<string, HTMLElement>();
  return {
    put(key, card) {
      slots.get(key)?.remove();
      slots.delete(key);
      if (!card) return;
      layer().append(card);
      slots.set(key, card);
    },
    has: key => slots.has(key)
  };
}

export function tooltip(doc: Document, badgeText: string, text: string): HTMLElement {
  const el = make(doc, "div", "tip");
  el.setAttribute("role", "tooltip");
  el.append(badge(doc, badgeText, "ok"), make(doc, "p", "", text));
  return el;
}
