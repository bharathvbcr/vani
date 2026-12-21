// Shared design tokens for all Vani extension UI surfaces (toolbar popup, file picker, and in-page shadow DOM kit).
// Single source of truth for light and dark themes; ASCII-only and zero runtime dependencies.

import { REDUCED_MOTION_RULES, renderReducedMotionCss } from "./a11y-css";

export { REDUCED_MOTION_RULES, renderReducedMotionCss };

export const LIGHT_TOKENS: Readonly<Record<string, string>> = {
  "--ok": "#10b981",
  "--ok-dark": "#059669",
  "--ok-bg": "rgba(16, 185, 129, 0.12)",
  "--ok-border": "#047857",
  "--rev": "#b45309",
  "--rev-dark": "#d97706",
  "--rev-bg": "rgba(245, 158, 11, 0.12)",
  "--rev-border": "#b45309",
  "--rev-glow": "rgba(245, 158, 11, 0.6)",
  "--unk": "#475569",
  "--ai": "#6d28d9",
  "--ai-hover": "#5b21b6",
  "--ai-active": "#4c1d95",
  "--ai-text": "#6d28d9",
  "--ai-bg": "rgba(139, 92, 246, 0.12)",
  "--ai-border": "#6d28d9",
  "--danger": "#ef4444",
  "--danger-fill": "#b91c1c",
  "--danger-active": "#991b1b",
  "--danger-bg": "rgba(239, 68, 68, 0.12)",
  "--danger-border": "#b91c1c",
  "--bg": "#ffffff",
  "--surface": "#f8fafc",
  "--surface-card": "#ffffff",
  "--surface-hover": "#f1f5f9",
  "--surface-active": "#e2e8f0",
  "--border": "#e2e8f0",
  "--border-hover": "#cbd5e1",
  "--border-control": "#64748b",
  "--border-control-hover": "#475569",
  "--on-accent": "#ffffff",
  "--scrim": "rgba(0, 0, 0, 0.5)",
  "--pdf-bg": "#ffffff",
  "--text": "#0f172a",
  "--muted": "#475569",
  "--toast-bg": "#0f172a",
  "--toast-text": "#f8fafc",
  "--toast-border": "#334155",
  "--shadow-sm": "0 1px 3px rgba(0, 0, 0, 0.05)",
  "--shadow": "0 4px 16px rgba(0, 0, 0, 0.08)",
  "--shadow-lg": "0 8px 24px rgba(0, 0, 0, 0.12)",
  "--radius-xs": "4px",
  "--radius-sm": "6px",
  "--radius": "10px",
  "--radius-lg": "14px",
  "--accent": "#047857",
  "--accent-hover": "#065f46",
  "--accent-active": "#064e3b",
  "--accent-text": "#047857",
  "--rev-text": "#92400e",
  "--danger-text": "#b91c1c",
  "--kbd-bg": "rgba(0, 0, 0, 0.28)",
  "--kbd-border": "rgba(255, 255, 255, 0.35)",
  "--s1": "4px",
  "--s2": "8px",
  "--s3": "12px",
  "--s4": "16px",
  "--target-min": "24px",
};

export const DARK_TOKENS: Readonly<Record<string, string>> = {
  "--ok-border": "#34d399",
  "--rev": "#fbbf24",
  "--rev-border": "#fbbf24",
  "--unk": "#94a3b8",
  "--accent-hover": "#065f46",
  "--accent-active": "#064e3b",
  "--accent-text": "#34d399",
  "--rev-text": "#fbbf24",
  "--ai-hover": "#5b21b6",
  "--ai-active": "#4c1d95",
  "--ai-text": "#c4b5fd",
  "--ai-border": "#a78bfa",
  "--danger-active": "#991b1b",
  "--danger-text": "#f87171",
  "--danger-border": "#fca5a5",
  "--bg": "#090d16",
  "--surface": "#0f172a",
  "--surface-card": "#141e33",
  "--surface-hover": "#1c2944",
  "--surface-active": "#243555",
  "--border": "#212e47",
  "--border-hover": "#314468",
  "--border-control": "#6b7f9e",
  "--border-control-hover": "#8fa3c0",
  "--text": "#f8fafc",
  "--muted": "#94a3b8",
  "--toast-bg": "#f8fafc",
  "--toast-text": "#0f172a",
  "--toast-border": "#cbd5e1",
  "--shadow-sm": "0 1px 3px rgba(0, 0, 0, 0.35)",
  "--shadow": "0 4px 20px rgba(0, 0, 0, 0.45)",
  "--shadow-lg": "0 8px 30px rgba(0, 0, 0, 0.6)",
};

export const FORCED_COLORS_TOKENS: Readonly<Record<string, string>> = {
  "--bg": "Canvas",
  "--surface": "Canvas",
  "--surface-card": "Canvas",
  "--surface-hover": "Canvas",
  "--surface-active": "Canvas",
  "--text": "CanvasText",
  "--muted": "CanvasText",
  "--border": "CanvasText",
  "--border-hover": "Highlight",
  "--border-control": "ButtonBorder",
  "--border-control-hover": "Highlight",
  "--accent": "Highlight",
  "--accent-hover": "Highlight",
  "--accent-active": "Highlight",
  "--accent-text": "Highlight",
  "--on-accent": "HighlightText",
  "--ok": "Highlight",
  "--ok-border": "Highlight",
  "--rev": "Highlight",
  "--rev-dark": "Highlight",
  "--rev-border": "Highlight",
  "--rev-text": "CanvasText",
  "--unk": "CanvasText",
  "--ai": "Highlight",
  "--ai-hover": "Highlight",
  "--ai-active": "Highlight",
  "--ai-text": "Highlight",
  "--ai-border": "Highlight",
  "--danger": "Highlight",
  "--danger-fill": "Highlight",
  "--danger-active": "Highlight",
  "--danger-border": "Highlight",
  "--danger-text": "CanvasText",
  "--toast-bg": "Canvas",
  "--toast-text": "CanvasText",
  "--toast-border": "CanvasText",
  "--kbd-border": "ButtonBorder",
};

const FORCED_COLORS_RULES: readonly string[] = [
  "button, input, select, textarea, .dropzone, .btn-file-upload { border-color: ButtonBorder; }",
  "button:hover:not(:disabled), .dropzone:hover:not(.is-disabled), .btn-file-upload:hover { border-color: Highlight; }",
  "button.primary, button.accent, button.danger-solid, .hero-cta { background: Highlight; color: HighlightText; border-color: Highlight; forced-color-adjust: none; }",
  ".chip-btn.active { border-color: Highlight; }",
  "button:focus-visible, input:focus-visible, select:focus-visible, textarea:focus-visible, summary:focus-visible, a:focus-visible { outline: 2px solid Highlight; }",
  ".badge, .chip, .q-chip, .chip-btn, .host-pill, .context-pill, .kbd { border: 1px solid CanvasText; }",
  ".dot { border: 2px solid CanvasText; }",
  ".dot-ok { border-color: Highlight; }",
  ".bar, .meter-bar-track, .rel-score-bar-track { border: 1px solid CanvasText; }",
  ".bar-fill, .meter-bar-track > div, .rel-bar-fill { background: Highlight; forced-color-adjust: none; }",
  ".tab-btn.active { border-bottom-color: Highlight; }",
];

export const TOKEN_START = "/* @vani-tokens:start */";
export const TOKEN_END = "/* @vani-tokens:end */";

function formatDecls(entries: Readonly<Record<string, string>>, pad: string): string[] {
  return Object.entries(entries).map(([name, value]) => `${pad}${name}: ${value};`);
}

export function renderTokenCss(
  selector: ":root" | ":host",
  opts: { extraRootDecls?: string[]; indent?: string } = {},
): string {
  const indent = opts.indent ?? "";
  const extra = (opts.extraRootDecls ?? []).map(d => `${indent}  ${d}`);
  const lines = [
    `${indent}${selector} {`,
    ...extra,
    `${indent}  color-scheme: light dark;`,
    ...formatDecls(LIGHT_TOKENS, `${indent}  `),
    `${indent}}`,
    `${indent}@media (prefers-color-scheme: dark) {`,
    `${indent}  ${selector} {`,
    ...formatDecls(DARK_TOKENS, `${indent}    `),
    `${indent}  }`,
    `${indent}}`,
    `${indent}@media (forced-colors: active) {`,
    `${indent}  ${selector} {`,
    ...formatDecls(FORCED_COLORS_TOKENS, `${indent}    `),
    `${indent}  }`,
    ...FORCED_COLORS_RULES.map(rule => `${indent}  ${rule}`),
    `${indent}}`,
    renderReducedMotionCss(indent),
  ];
  return lines.join("\n");
}

export function injectHtmlTokens(html: string, label = "HTML"): string {
  const start = html.indexOf(TOKEN_START);
  const end = html.indexOf(TOKEN_END);
  if (start === -1 || end === -1 || end < start) {
    throw new Error(`${label} is missing @vani-tokens markers`);
  }
  const before = html.slice(0, start + TOKEN_START.length);
  const after = html.slice(end);
  return `${before}\n${renderTokenCss(":root", { indent: "  " })}\n  ${after}`;
}
