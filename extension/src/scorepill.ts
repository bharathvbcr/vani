// Score pill badge formatting shared between content.js and joblist.ts without pulling joblist.ts into content.js.

import type { RelevanceResult } from "./relevance";
import { scoreWord } from "./jobrow";

export function scoreTone(score: number): "ok" | "rev" | "muted" {
  if (!Number.isFinite(score) || score < 60) return "muted";
  if (score < 80) return "rev";
  return "ok";
}

/** "82% estimate" or "82% relevance". The word is which number it is. */
export function scorePillText(rel: Pick<RelevanceResult, "score" | "source">): string {
  const n = Number.isFinite(rel.score) ? Math.max(0, Math.min(100, Math.round(rel.score))) : 0;
  return `${n}% ${scoreWord(rel).toLowerCase()}`;
}
