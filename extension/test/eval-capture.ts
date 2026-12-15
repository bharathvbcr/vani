// The eval harness's capture step, kept out of eval-page.ts (which runs only inside the browser bundle) so a unit test can reach it.
import type { ReviewSource } from "../src/autofilljob";
import type { FieldInfo } from "../src/types";

/**
 * The fields a step's capture saves before the next step: each filled field as the page holds it. A value still exactly what
 * Fill wrote carries filledBy, as the extension's own capture does (tracker.ts), so mergeCapture treats it as Vani's fill coming
 * back (no use, wording or signature learned), not as the person answering.
 */
export function capturedFields(sources: readonly ReviewSource[]): FieldInfo[] {
  return sources
    .filter(src => src.value.some(v => v.trim() !== ""))
    .map(src => ({ ...src.info, value: [...src.value], ...(src.filledBy ? { filledBy: { ...src.filledBy } } : {}) }));
}
