// Shared zero-dependency UI state primitives for single-flight async actions and revision-tracked drafts.
// Pure ASCII for Safari extension bundle compatibility.

export interface GateControl {
  disabled?: boolean;
  setAttribute?: (name: string, value: string) => void;
  removeAttribute?: (name: string) => void;
  dataset?: Record<string, string | undefined>;
}

export interface AsyncActionGateOptions {
  /** Controls disabled while an action is running (buttons, inputs, dropzones). */
  controls?: () => Iterable<GateControl | null | undefined>;
  /** Optional predicate deciding whether a control may be re-enabled when the action finishes. */
  canEnable?: (control: GateControl) => boolean;
  /** Optional callback notified whenever busy state transitions. */
  onBusyChange?: (busy: boolean) => void;
}

export interface AsyncActionGate {
  busy(): boolean;
  /** Run fn if idle; concurrent calls while busy are ignored and return { ran: false }. */
  run<T>(fn: () => Promise<T> | T): Promise<{ ran: true; value: T } | { ran: false }>;
}

function setControlBusy(control: GateControl, busy: boolean, canEnable?: (c: GateControl) => boolean): void {
  if ("disabled" in control) {
    control.disabled = busy ? true : (canEnable ? !canEnable(control) : false);
  }
  if (busy) {
    control.setAttribute?.("aria-busy", "true");
    control.setAttribute?.("aria-disabled", "true");
    if (control.dataset) control.dataset.busy = "true";
  } else {
    control.removeAttribute?.("aria-busy");
    if (!("disabled" in control) || !control.disabled) {
      control.removeAttribute?.("aria-disabled");
    }
    if (control.dataset) delete control.dataset.busy;
  }
}

export function createAsyncActionGate(opts: AsyncActionGateOptions = {}): AsyncActionGate {
  let active = false;

  function syncControls(busy: boolean): void {
    if (opts.controls) {
      for (const control of opts.controls()) {
        if (control) setControlBusy(control, busy, opts.canEnable);
      }
    }
    opts.onBusyChange?.(busy);
  }

  return {
    busy(): boolean {
      return active;
    },
    async run<T>(fn: () => Promise<T> | T): Promise<{ ran: true; value: T } | { ran: false }> {
      if (active) return { ran: false };
      active = true;
      syncControls(true);
      try {
        const value = await fn();
        return { ran: true, value };
      } finally {
        active = false;
        syncControls(false);
      }
    },
  };
}

export interface DirtyRevisionTracker {
  /** Record a user edit and return the new revision number. */
  markDirty(): number;
  /** True when edits have occurred since the last committed revision. */
  isDirty(): boolean;
  /** Current revision number; capture before starting an async save. */
  snapshot(): number;
  /**
   * Mark a previously snapshotted revision as saved.
   * Returns true if no newer edits occurred during the save (tracker is now clean).
   */
  markSaved(snapshotRev: number): boolean;
  /** Align saved revision to current revision without incrementing. */
  reset(): void;
}

export function createDirtyRevisionTracker(): DirtyRevisionTracker {
  let rev = 0;
  let savedRev = 0;

  return {
    markDirty(): number {
      rev += 1;
      return rev;
    },
    isDirty(): boolean {
      return rev !== savedRev;
    },
    snapshot(): number {
      return rev;
    },
    markSaved(snapshotRev: number): boolean {
      if (Number.isInteger(snapshotRev) && snapshotRev > savedRev && snapshotRev <= rev) {
        savedRev = snapshotRev;
      }
      return rev === savedRev;
    },
    reset(): void {
      savedRev = rev;
    },
  };
}
