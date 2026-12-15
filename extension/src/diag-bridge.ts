// Runtime bridge contract between content.js and the on-demand diag-capture.js bundle.
// Both bundles run in the extension's isolated world and share globalThis.
import type { FillTraceV2, RedactedDomSnapshot, FieldSelectorSet } from "./fillreportwire";
import type { BuildTraceV2Input } from "./fillreport";

export interface DiagCaptureResult {
  snapshot: RedactedDomSnapshot;
  selectors: FieldSelectorSet[];
  domFingerprint: string;
}

export interface DiagCaptureBridge {
  capturePage: (doc?: Document) => DiagCaptureResult;
  captureRun: (doc: Document, input: Omit<BuildTraceV2Input, "refs" | "selectors" | "domFingerprint">) => { trace: FillTraceV2 | null; snapshot: RedactedDomSnapshot };
}

export const DIAG_CAPTURE_GLOBAL = "__vaniDiagCapture";

export function getDiagCaptureBridge(): DiagCaptureBridge | null {
  const b = (globalThis as Record<string, unknown>)[DIAG_CAPTURE_GLOBAL];
  return b && typeof b === "object" ? (b as DiagCaptureBridge) : null;
}

export function setDiagCaptureBridge(bridge: DiagCaptureBridge): void {
  (globalThis as Record<string, unknown>)[DIAG_CAPTURE_GLOBAL] = bridge;
}
