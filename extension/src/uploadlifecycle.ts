// Page-lifecycle reset manager for ATS file uploads.
// Invoked on SPA route changes (content.ts onStep -> "route change") to clear all
// per-portal upload adapter caches and form-audit uploaded-field state so required
// file inputs on the next route are audited fresh.
import { resetFormAuditUploads } from "./formaudit";
import { resetUploadAdapters } from "./uploadadapters";

export interface UploadLifecycleManager {
  /** Reset all upload adapter caches and form audit upload state. */
  reset(): void;
  /** Handle a step/navigation event from tracker.ts (`onStep`). */
  onStep(reason: string): boolean;
}

/** Reset all page-scoped upload state (per-portal adapter caches + form audit uploaded fields). */
export function resetPageUploadState(): void {
  resetUploadAdapters();
  resetFormAuditUploads();
}

/** Create a lifecycle manager wired to tracker `onStep` route-change events. */
export function createUploadLifecycleManager(): UploadLifecycleManager {
  return {
    reset: resetPageUploadState,
    onStep(reason: string): boolean {
      if (reason !== "route change") return false;
      resetPageUploadState();
      return true;
    },
  };
}
