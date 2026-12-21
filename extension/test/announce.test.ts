import { afterEach, describe, expect, test } from "bun:test";
import { LIVE_ANNOUNCER_ID, announce, type LiveAnnouncerTarget } from "../src/announce";

const origRaf = globalThis.requestAnimationFrame;
const origCancelRaf = globalThis.cancelAnimationFrame;
const origDoc = globalThis.document;

afterEach(() => {
  globalThis.requestAnimationFrame = origRaf;
  globalThis.cancelAnimationFrame = origCancelRaf;
  globalThis.document = origDoc;
});

function installMockRaf() {
  let nextId = 1;
  const queued = new Map<number, FrameRequestCallback>();
  const cancelled: number[] = [];

  globalThis.requestAnimationFrame = (cb: FrameRequestCallback): number => {
    const id = nextId++;
    queued.set(id, cb);
    return id;
  };
  globalThis.cancelAnimationFrame = (id: number): void => {
    cancelled.push(id);
    queued.delete(id);
  };

  return {
    queued,
    cancelled,
    flush() {
      const entries = [...queued.entries()];
      queued.clear();
      for (const [, cb] of entries) cb(0);
    },
  };
}

describe("announce", () => {
  test("writes trimmed polite messages to an explicit target element or document #live-announcer", () => {
    const el: LiveAnnouncerTarget = { textContent: "" };
    announce("  Resume attached for this job posting.  ", el);
    expect(el.textContent).toBe("Resume attached for this job posting.");

    const docEl: LiveAnnouncerTarget = { textContent: "" };
    const doc = {
      getElementById(id: string) {
        return id === LIVE_ANNOUNCER_ID ? docEl : null;
      },
    };
    announce("Export warning", doc);
    expect(docEl.textContent).toBe("Export warning");
  });

  test("resolves global document #live-announcer when no target is passed", () => {
    const el: LiveAnnouncerTarget = { textContent: "" };
    globalThis.document = {
      getElementById(id: string) {
        return id === LIVE_ANNOUNCER_ID ? el : null;
      },
    } as unknown as Document;

    announce("Not connected to Vani Apply Mac app.");
    expect(el.textContent).toBe("Not connected to Vani Apply Mac app.");
  });

  test("clears and re-inserts repeated identical messages on the next animation frame", () => {
    const raf = installMockRaf();
    const el: LiveAnnouncerTarget = { textContent: "" };

    announce("Resume.pdf is over 512 KB; not attached.", el);
    expect(el.textContent).toBe("Resume.pdf is over 512 KB; not attached.");
    expect(raf.queued.size).toBe(0);

    // Dropping the same oversized file twice in a row must clear immediately and re-insert on rAF.
    announce("Resume.pdf is over 512 KB; not attached.", el);
    expect(el.textContent).toBe("");
    expect(raf.queued.size).toBe(1);

    raf.flush();
    expect(el.textContent).toBe("Resume.pdf is over 512 KB; not attached.");
  });

  test("cancels a pending animation frame when a newer message arrives before flush", () => {
    const raf = installMockRaf();
    const el: LiveAnnouncerTarget = { textContent: "" };

    announce("First error", el);
    announce("First error", el);
    expect(el.textContent).toBe("");
    expect(raf.queued.size).toBe(1);

    announce("Second error", el);
    expect(raf.cancelled.length).toBe(1);
    expect(raf.queued.size).toBe(0);
    expect(el.textContent).toBe("Second error");

    raf.flush();
    expect(el.textContent).toBe("Second error");
  });

  test("degrades cleanly when requestAnimationFrame is unavailable in unit-test environments", () => {
    globalThis.requestAnimationFrame = undefined as unknown as typeof requestAnimationFrame;
    globalThis.cancelAnimationFrame = undefined as unknown as typeof cancelAnimationFrame;

    const writes: Array<string | null> = [];
    let current: string | null = "";
    const el: LiveAnnouncerTarget = {
      get textContent() { return current; },
      set textContent(v: string | null) {
        current = v;
        writes.push(v);
      },
    };

    announce("Repeated message", el);
    announce("Repeated message", el);

    expect(writes).toEqual(["Repeated message", "", "Repeated message"]);
    expect(el.textContent).toBe("Repeated message");
  });

  test("ignores empty/whitespace messages and safely no-ops when document or element is absent", () => {
    const el: LiveAnnouncerTarget = { textContent: "Existing" };
    announce("   ", el);
    expect(el.textContent).toBe("Existing");

    globalThis.document = undefined as unknown as Document;
    expect(() => announce("No DOM here")).not.toThrow();
    expect(() => announce("Missing node", { getElementById: () => null })).not.toThrow();
  });
});
