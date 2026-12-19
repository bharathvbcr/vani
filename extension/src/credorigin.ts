// Pure origin validation and shared bounds for the isolated credential vault.
// Kept dependency-free so content scripts and message validators do not pull
// Web Crypto vault code into content.js.

export const MAX_CREDENTIAL_FIELD_CHARS = 512;

/**
 * Normalize and validate an exact credential origin (`scheme://host[:port]`).
 * Accepts only `http:` or `https:` origins with no wildcards, no embedded credentials,
 * and no path/query/hash suffixes. Returns null for any invalid or non-exact input.
 */
export function normalizeCredentialOrigin(raw: unknown): string | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  if (trimmed.length === 0 || trimmed.length > 256) return null;
  if (trimmed.includes("*") || /%2a/i.test(trimmed) || /\s/.test(trimmed)) return null;
  let u: URL;
  try {
    u = new URL(trimmed);
  } catch {
    return null;
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  if (u.username !== "" || u.password !== "") return null;
  if (!u.hostname || u.hostname.includes("*")) return null;
  if (u.origin === "" || u.origin === "null") return null;
  // Require an exact origin string (allow at most a single trailing slash).
  const stripped = trimmed.endsWith("/") ? trimmed.slice(0, -1) : trimmed;
  if (stripped.toLowerCase() !== u.origin.toLowerCase()) return null;
  return u.origin;
}
