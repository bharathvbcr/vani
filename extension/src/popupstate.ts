// Centralized UI state store for the Vani popup and persistent workspace tab.
// Owns per-tab filter slices, bank/form readiness, busy controls, and the active
// scan AbortController so tabs never collide over global DOM selectors and stale
// async scans cancel cleanly.
import type { JobFilter } from "./joblist";

export type BankLoadState = "loading" | "ready" | "failed";

/** Controls that mutate the bank, fill forms, or trigger bank exports/imports. */
export const BANK_CONTROL_IDS = [
  "fill",
  "save",
  "basic-save",
  "add-btn",
  "modal-add-save",
  "modal-edit-save",
  "disabled",
  "selfid",
  "export",
  "import-btn",
] as const;

const BANK_CONTROL_SET: ReadonlySet<string> = new Set(BANK_CONTROL_IDS);

export interface ControlDisabledContext {
  submitArmed?: boolean;
}

export class PopupState {
  answersFilter = "all";
  jobsFilter: JobFilter = { query: "", minScore: 0, remoteOnly: false };
  bankReady = false;
  bankState: BankLoadState = "loading";
  formFound = false;
  submitReady = false;
  readonly busyButtons = new Set<string>();
  private readonly busyCounts = new Map<string, number>();

  private scanController: AbortController | null = null;
  private scanSeq = 0;

  setAnswersFilter(filter: string): void {
    this.answersFilter = filter || "all";
  }

  setJobsFilter(patch: Partial<JobFilter>): void {
    this.jobsFilter = {
      query: patch.query !== undefined ? patch.query : this.jobsFilter.query,
      minScore:
        patch.minScore !== undefined && Number.isFinite(patch.minScore)
          ? patch.minScore
          : this.jobsFilter.minScore,
      remoteOnly: patch.remoteOnly !== undefined ? patch.remoteOnly : this.jobsFilter.remoteOnly,
    };
  }

  resetJobsFilter(): void {
    this.jobsFilter = { query: "", minScore: 0, remoteOnly: false };
  }

  readJobsFilter(): JobFilter {
    return { ...this.jobsFilter };
  }

  setBankLoading(): void {
    if (!this.bankReady) {
      this.bankState = "loading";
    }
  }

  setBankReady(): void {
    this.bankReady = true;
    this.bankState = "ready";
  }

  setBankFailed(): void {
    if (!this.bankReady) {
      this.bankState = "failed";
    }
  }

  setFormFound(found: boolean): void {
    this.formFound = found;
  }

  setSubmitReady(ready: boolean): void {
    this.submitReady = ready;
  }

  markBusy(id: string): void {
    const next = (this.busyCounts.get(id) ?? 0) + 1;
    this.busyCounts.set(id, next);
    this.busyButtons.add(id);
  }

  clearBusy(id: string): void {
    const cur = this.busyCounts.get(id) ?? 0;
    if (cur <= 1) {
      this.busyCounts.delete(id);
      this.busyButtons.delete(id);
    } else {
      this.busyCounts.set(id, cur - 1);
    }
  }

  isBusy(id: string): boolean {
    return this.busyButtons.has(id);
  }

  /** Abort any prior scan and start a new one, returning its AbortSignal and sequence number. */
  beginScan(): { seq: number; signal: AbortSignal } {
    this.scanController?.abort();
    this.scanController = new AbortController();
    this.scanSeq += 1;
    return { seq: this.scanSeq, signal: this.scanController.signal };
  }

  /** Abort the active scan (for example on popup unload / pagehide). */
  abortScan(): void {
    this.scanController?.abort();
    this.scanController = null;
  }

  get currentScanSeq(): number {
    return this.scanSeq;
  }

  get currentScanSignal(): AbortSignal | undefined {
    return this.scanController?.signal;
  }

  /** Declarative disabled derivation for popup controls from current store flags. */
  isControlDisabled(id: string, ctx: ControlDisabledContext = {}): boolean {
    if (this.busyButtons.has(id)) return true;
    if (id === "fill") return !this.bankReady || !this.formFound;
    if (id === "submit-page") return !this.submitReady || !ctx.submitArmed;
    if (BANK_CONTROL_SET.has(id)) return !this.bankReady;
    return false;
  }
}
