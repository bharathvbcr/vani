// Capacity meter math for the Settings tab's Saved answers and Storage size progress bars.
import { MAX_ANSWERS, MAX_BANK_BYTES } from "./bank";

/** Browser local storage quota (10 MB, decimal to match MAX_BANK_BYTES and KB display). */
export const BROWSER_QUOTA_BYTES = 10_000_000;

export type QuotaTone = "ok" | "warn" | "danger";

export interface QuotaMeter {
  value: number;
  max: number;
  /** True utilization percentage clamped to [0, 100]. */
  pct: number;
  /** Visible bar width percentage: 0 when empty, at least 2% when non-zero, capped at 100%. */
  widthPct: number;
  tone: QuotaTone;
  label: string;
  valueText: string;
}

export interface DualQuotaMeters {
  count: QuotaMeter;
  size: QuotaMeter;
}

/** Storage byte cap for the active persistence mode. */
export function storageCapBytes(mode: string): number {
  return mode === "mac-app" ? MAX_BANK_BYTES : BROWSER_QUOTA_BYTES;
}

/** Human-readable byte size in decimal KB or MB (matching MAX_BANK_BYTES = 50_000_000). */
export function formatStorageBytes(bytes: number): string {
  const safe = Math.max(0, bytes);
  if (safe >= 1_000_000) {
    const mb = safe / 1_000_000;
    const rounded = Number.isInteger(mb) || mb >= 10 ? Math.round(mb) : Math.round(mb * 10) / 10;
    return `${rounded} MB`;
  }
  return `${Math.round(safe / 1000)} KB`;
}

/** Compute utilization percentage, 2% min visible fill width, and semantic threshold tone. */
export function quotaMeter(value: number, max: number, label: string, valueText: string): QuotaMeter {
  const safeValue = Math.max(0, value);
  const safeMax = Math.max(1, max);
  const pct = Math.min(100, (safeValue / safeMax) * 100);
  const widthPct = safeValue > 0 ? Math.max(2, pct) : 0;
  const tone: QuotaTone = pct >= 90 ? "danger" : pct >= 75 ? "warn" : "ok";
  return {
    value: safeValue,
    max: safeMax,
    pct,
    widthPct,
    tone,
    label,
    valueText,
  };
}

/** Build both Settings capacity meters (answer count and mode-specific storage size). */
export function quotaMeters(count: number, bytes: number, mode: string): DualQuotaMeters {
  const safeCount = Math.max(0, Math.round(count));
  const safeBytes = Math.max(0, Math.round(bytes));
  const maxBytes = storageCapBytes(mode);
  const countLabel = `${safeCount.toLocaleString("en-US")} / ${MAX_ANSWERS.toLocaleString("en-US")}`;
  const sizeLabel = `${formatStorageBytes(safeBytes)} / ${formatStorageBytes(maxBytes)}`;
  return {
    count: quotaMeter(
      safeCount,
      MAX_ANSWERS,
      countLabel,
      `${safeCount.toLocaleString("en-US")} of ${MAX_ANSWERS.toLocaleString("en-US")} saved answers`,
    ),
    size: quotaMeter(
      safeBytes,
      maxBytes,
      sizeLabel,
      `${formatStorageBytes(safeBytes)} of ${formatStorageBytes(maxBytes)} storage used`,
    ),
  };
}
