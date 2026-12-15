// On-demand diagnostic capture entrypoint.
// Bundled into diag-capture.js and injected via chrome.scripting.executeScript
// only when a fill settles for diagnostic capture or the user clicks Export diagnostic bundle.
import { getDiagCaptureBridge, setDiagCaptureBridge } from "./diag-bridge";
import { capturePageDiagnostics } from "./diag-capture";
import { scanForm } from "./extract";
import { buildFillTraceV2 } from "./fillreport";

if (!getDiagCaptureBridge()) {
  setDiagCaptureBridge({
    capturePage: (doc?: Document) => capturePageDiagnostics(doc ?? document),
    captureRun: (doc, input) => {
      const cap = capturePageDiagnostics(doc);
      const refs = scanForm(doc, { includeDisabled: true }).refs;
      const trace = buildFillTraceV2({
        ...input,
        refs,
        selectors: cap.selectors,
        domFingerprint: cap.domFingerprint,
      });
      return { trace, snapshot: cap.snapshot };
    },
  });
}
