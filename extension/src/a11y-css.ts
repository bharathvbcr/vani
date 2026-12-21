// Shared accessibility CSS rules for all Vani extension UI surfaces (toolbar popup, file picker, and in-page shadow DOM kit).
// Single source of truth for reduced-motion resets; ASCII-only and zero runtime dependencies.

export const REDUCED_MOTION_RULES: readonly string[] = [
  "*, *::before, *::after { animation: none !important; transition: none !important; scroll-behavior: auto !important; }",
  "button:active, button:active:not(:disabled) { transform: none !important; }",
];

export function renderReducedMotionCss(indent = ""): string {
  const lines = [
    `${indent}@media (prefers-reduced-motion: reduce) {`,
    ...REDUCED_MOTION_RULES.map(rule => `${indent}  ${rule}`),
    `${indent}}`,
  ];
  return lines.join("\n");
}
