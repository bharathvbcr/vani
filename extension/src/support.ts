// Support links and minimal diagnostic formatter for the extension popup.
// Never touches bank storage, contact details, or native messaging.

export const SUPPORT_URLS = {
  bugReport: "https://github.com/bharathvbcr/vani/issues/new?template=bug_report.yml",
  supportGuide: "https://github.com/bharathvbcr/vani/blob/main/SUPPORT.md",
  securityPolicy: "https://github.com/bharathvbcr/vani/blob/main/SECURITY.md",
} as const;

export interface ExtensionDiagnosticsInput {
  version: string;
  userAgent: string;
  host: string;
}

/**
 * Formats a minimal, privacy-safe diagnostics snippet containing ONLY
 * extension version, browser user agent, and active host.
 */
export function formatExtensionDiagnostics(input: ExtensionDiagnosticsInput): string {
  const version = (input.version || "").trim() || "unknown";
  const userAgent = (input.userAgent || "").trim() || "unknown";
  const host = (input.host || "").trim() || "(none)";
  return [
    `Vani Apply Extension: ${version}`,
    `Browser: ${userAgent}`,
    `Active Host: ${host}`,
  ].join("\n");
}

/** Deterministic safe filename for a local diagnostic bundle download. */
export function formatBundleFilename(portal: string, isoTimestamp: string): string {
  const p = (portal || "page").toLowerCase().replace(/[^a-z0-9_-]+/g, "-").replace(/^-|-$/g, "") || "page";
  const ts = (isoTimestamp || new Date().toISOString()).replace(/[:.]/g, "-").slice(0, 19);
  return `vani-diag-${p}-${ts}.vani-bundle.json`;
}

/** Concise user-facing summary after privacy verification passes or blocks export. */
export function formatBundlePrivacySummary(attestation: { passed: boolean; checksRun: readonly string[]; violations: readonly { kind: string; detail: string }[] }): string {
  if (attestation.passed) {
    return `Privacy check passed (${attestation.checksRun.length} checks, 0 PII leaks). Local bundle downloaded.`;
  }
  const kinds = [...new Set(attestation.violations.map(v => v.kind))].join(", ") || "unknown";
  return `Export blocked: privacy verifier detected potential PII (${kinds}). No file was written.`;
}
