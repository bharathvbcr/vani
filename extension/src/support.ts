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
