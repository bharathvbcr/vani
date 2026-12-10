import { describe, expect, test } from "bun:test";
import { BANK_CONTROL_IDS, PopupState } from "../src/popupstate";

describe("PopupState", () => {
  test("keeps answersFilter and jobsFilter completely isolated", () => {
    const state = new PopupState();
    state.setJobsFilter({ query: "staff", minScore: 70, remoteOnly: true });
    state.setAnswersFilter("contact");

    expect(state.answersFilter).toBe("contact");
    expect(state.readJobsFilter()).toEqual({ query: "staff", minScore: 70, remoteOnly: true });

    state.setAnswersFilter("review");
    expect(state.readJobsFilter()).toEqual({ query: "staff", minScore: 70, remoteOnly: true });

    state.resetJobsFilter();
    expect(state.readJobsFilter()).toEqual({ query: "", minScore: 0, remoteOnly: false });
    expect(state.answersFilter).toBe("review");
  });

  test("beginScan aborts previous AbortController and abortScan cancels the active scan", () => {
    const state = new PopupState();
    const first = state.beginScan();
    expect(first.seq).toBe(1);
    expect(first.signal.aborted).toBe(false);

    const second = state.beginScan();
    expect(second.seq).toBe(2);
    expect(first.signal.aborted).toBe(true);
    expect(second.signal.aborted).toBe(false);

    state.abortScan();
    expect(second.signal.aborted).toBe(true);
    expect(state.currentScanSignal).toBeUndefined();
  });

  test("derives disabled states declaratively from bankReady, formFound, submitReady, and busyButtons", () => {
    const state = new PopupState();
    // Before bank loads, every bank control is disabled.
    for (const id of BANK_CONTROL_IDS) {
      expect(state.isControlDisabled(id)).toBe(true);
    }
    expect(state.isControlDisabled("submit-page", { submitArmed: true })).toBe(true);

    // Once bank is ready without a form, #fill stays disabled while other bank controls unlock.
    state.setBankReady();
    expect(state.isControlDisabled("fill")).toBe(true);
    expect(state.isControlDisabled("save")).toBe(false);
    expect(state.isControlDisabled("import-btn")).toBe(false);

    // Finding a form unlocks #fill; marking busy locks it again; clearing busy while formFound=false keeps it locked.
    state.setFormFound(true);
    expect(state.isControlDisabled("fill")).toBe(false);
    state.markBusy("fill");
    expect(state.isControlDisabled("fill")).toBe(true);
    state.setFormFound(false);
    state.clearBusy("fill");
    expect(state.isControlDisabled("fill")).toBe(true);

    // #submit-page requires both submitReady and submitArmed, and stays disabled while busy.
    state.setSubmitReady(true);
    expect(state.isControlDisabled("submit-page", { submitArmed: false })).toBe(true);
    expect(state.isControlDisabled("submit-page", { submitArmed: true })).toBe(false);
    state.markBusy("submit-page");
    expect(state.isControlDisabled("submit-page", { submitArmed: true })).toBe(true);
    state.clearBusy("submit-page");
    expect(state.isControlDisabled("submit-page", { submitArmed: true })).toBe(false);
  });
});
