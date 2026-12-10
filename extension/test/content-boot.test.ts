import { describe, expect, test } from "bun:test";
import { coveredByParent, shouldActivate, startBoot } from "../src/content-boot";

class FakeEventTarget {
  listeners = new Map<string, Set<(ev: Event) => void>>();
  addEventListener(type: string, fn: (ev: Event) => void): void {
    let set = this.listeners.get(type);
    if (!set) { set = new Set(); this.listeners.set(type, set); }
    set.add(fn);
  }
  removeEventListener(type: string, fn: (ev: Event) => void): void {
    this.listeners.get(type)?.delete(fn);
  }
  emit(type: string, ev: Partial<Event> = {}): void {
    for (const fn of [...(this.listeners.get(type) ?? [])]) fn(ev as Event);
  }
  listenerCount(): number {
    let n = 0;
    for (const set of this.listeners.values()) n += set.size;
    return n;
  }
}

interface FakeDocSpec {
  appForm?: boolean;
  controls?: number;
  jobMarker?: boolean;
  ldJson?: string[];
  childDocs?: Document[];
  shadowRoots?: ParentNode[];
}

function makeDoc(spec: FakeDocSpec = {}): Document & FakeEventTarget {
  const et = new FakeEventTarget();
  const state = { ...spec };
  const querySelector = (sel: string): Element | null => {
    if (sel.includes("application_form") || sel.includes("input[type='file']")) {
      return state.appForm ? ({} as Element) : null;
    }
    if (sel.includes("jobPostingHeader")) {
      return state.jobMarker ? ({} as Element) : null;
    }
    return null;
  };
  const querySelectorAll = (sel: string): unknown[] => {
    if (sel.includes("textarea")) return Array.from({ length: state.controls ?? 0 }, () => ({}));
    if (sel === "script[type='application/ld+json']") {
      return (state.ldJson ?? []).map(textContent => ({ textContent }));
    }
    if (sel === "iframe,frame") {
      return (state.childDocs ?? []).map(contentDocument => ({ contentDocument }));
    }
    if (sel === "*") {
      return (state.shadowRoots ?? []).map(shadowRoot => ({ shadowRoot }));
    }
    return [];
  };
  return Object.assign(et, {
    documentElement: null,
    querySelector,
    querySelectorAll,
    _state: state,
  }) as unknown as Document & FakeEventTarget & { _state: FakeDocSpec };
}

function makeWin(opts: { href?: string; sameOriginParent?: boolean; crossOriginParent?: boolean; apply?: boolean; boot?: boolean } = {}): Window & FakeEventTarget {
  const et = new FakeEventTarget();
  const nav = new FakeEventTarget();
  const win = Object.assign(et, {
    location: { href: opts.href ?? "https://boards.greenhouse.io/acme/jobs" },
    navigation: nav,
    __vaniApply: opts.apply,
    __vaniBoot: opts.boot,
  }) as unknown as Window & FakeEventTarget & { parent: unknown };
  if (opts.sameOriginParent) {
    win.parent = { document: {} };
  } else if (opts.crossOriginParent) {
    win.parent = {
      get document(): never {
        throw new Error("Blocked a frame with origin from accessing a cross-origin frame.");
      },
    };
  } else {
    win.parent = win;
  }
  return win;
}

describe("content-boot coveredByParent", () => {
  test("returns false for top-level window", () => {
    expect(coveredByParent(makeWin())).toBe(false);
  });

  test("returns true for same-origin child frame", () => {
    expect(coveredByParent(makeWin({ sameOriginParent: true }))).toBe(true);
  });

  test("returns false for cross-origin child frame", () => {
    expect(coveredByParent(makeWin({ crossOriginParent: true }))).toBe(false);
  });
});

describe("content-boot shouldActivate", () => {
  test("returns false for ATS pages with no form inputs (even with job posting markers or apply URL)", () => {
    expect(shouldActivate(makeDoc({ controls: 0 }), "https://boards.greenhouse.io/acme")).toBe(false);
    expect(shouldActivate(makeDoc({ controls: 0, jobMarker: true }), "https://acme.myworkdayjobs.com/en-US/Careers/job/123")).toBe(false);
    expect(shouldActivate(makeDoc({ controls: 0, ldJson: ['{"@type":"JobPosting"}'] }), "https://jobs.ashbyhq.com/acme/123/application")).toBe(false);
  });

  test("returns false for a listing page with 1-2 non-application inputs and no job/apply markers", () => {
    expect(shouldActivate(makeDoc({ controls: 1 }), "https://acme.myworkdayjobs.com/en-US/Careers")).toBe(false);
    expect(shouldActivate(makeDoc({ controls: 2 }), "https://boards.greenhouse.io/acme")).toBe(false);
  });

  test("returns true for pages with >= 3 form controls or an explicit application form marker", () => {
    expect(shouldActivate(makeDoc({ controls: 3 }), "https://boards.greenhouse.io/acme/jobs/1")).toBe(true);
    expect(shouldActivate(makeDoc({ appForm: true }), "https://jobs.ashbyhq.com/acme/1")).toBe(true);
  });

  test("returns true when a job-posting marker or apply path accompanies a form control", () => {
    expect(shouldActivate(makeDoc({ controls: 1, jobMarker: true }), "https://acme.myworkdayjobs.com/en-US/Careers/job/1")).toBe(true);
    expect(shouldActivate(makeDoc({ controls: 1, ldJson: ['{"@type":"JobPosting"}'] }), "https://boards.greenhouse.io/acme/jobs/1")).toBe(true);
    expect(shouldActivate(makeDoc({ controls: 1 }), "https://jobs.lever.co/acme/1/apply")).toBe(true);
  });

  test("walks into same-origin child iframes and open shadow roots", () => {
    const child = makeDoc({ controls: 4 });
    expect(shouldActivate(makeDoc({ childDocs: [child] }), "https://acme.icims.com/jobs/1")).toBe(true);
    const shadow = makeDoc({ appForm: true });
    expect(shouldActivate(makeDoc({ shadowRoots: [shadow] }), "https://acme.myworkdayjobs.com/en-US/Careers/job/1")).toBe(true);
  });
});

describe("content-boot startBoot", () => {
  test("exits immediately in same-origin child frames without requesting upgrade or attaching listeners", () => {
    let upgrades = 0;
    const win = makeWin({ sameOriginParent: true });
    const doc = makeDoc({ controls: 10, appForm: true });
    const handle = startBoot({ win, doc, requestUpgrade: async () => { upgrades++; return { ok: true }; } });
    expect(handle).toBeNull();
    expect(upgrades).toBe(0);
    expect(win.__vaniBoot).toBeUndefined();
    expect(win.listenerCount()).toBe(0);
    expect(doc.listenerCount()).toBe(0);
  });

  test("stays idle on non-form ATS pages and upgrades once on SPA transition to a form", async () => {
    let upgrades = 0;
    const win = makeWin({ href: "https://acme.myworkdayjobs.com/en-US/Careers" });
    const doc = makeDoc({ controls: 0 }) as Document & FakeEventTarget & { _state: FakeDocSpec };
    const handle = startBoot({
      win,
      doc,
      debounceMs: 5,
      requestUpgrade: async () => {
        upgrades++;
        win.__vaniApply = true;
        return { ok: true };
      },
    });
    expect(handle).not.toBeNull();
    expect(win.__vaniBoot).toBe(true);
    expect(upgrades).toBe(0);

    // SPA navigates to apply step and renders form fields.
    (win.location as { href: string }).href = "https://acme.myworkdayjobs.com/en-US/Careers/job/1/apply";
    doc._state.controls = 4;
    win.emit("popstate");
    await Promise.resolve();
    await Promise.resolve();

    expect(upgrades).toBe(1);
    // Observers and listeners are cleaned up after upgrade.
    expect(win.listenerCount()).toBe(0);
    expect(doc.listenerCount()).toBe(0);
  });

  test("deduplicates concurrent upgrade triggers while an upgrade request is in flight", async () => {
    let upgrades = 0;
    let resolveUpgrade!: (v: { ok: boolean }) => void;
    const win = makeWin({ href: "https://boards.greenhouse.io/acme/jobs/1" });
    const doc = makeDoc({ controls: 5 });
    const handle = startBoot({
      win,
      doc,
      requestUpgrade: () => {
        upgrades++;
        return new Promise(r => { resolveUpgrade = r; });
      },
    });
    expect(handle).not.toBeNull();
    // Trigger multiple events while the first upgrade request is still in flight.
    doc.emit("focusin");
    doc.emit("input");
    handle!.check();
    expect(upgrades).toBe(1);

    win.__vaniApply = true;
    resolveUpgrade({ ok: true });
    await Promise.resolve();
    await Promise.resolve();
    expect(upgrades).toBe(1);
    expect(doc.listenerCount()).toBe(0);
  });

  test("caps retries when executeScript is denied on a cross-origin frame and resets on route change", async () => {
    let upgrades = 0;
    const win = makeWin({ href: "https://boards.greenhouse.io/embed/job_app?for=acme", crossOriginParent: true });
    const doc = makeDoc({ controls: 4 });
    const handle = startBoot({
      win,
      doc,
      requestUpgrade: async () => {
        upgrades++;
        return { ok: false };
      },
    });
    expect(handle).not.toBeNull();
    for (let i = 0; i < 6; i++) {
      await Promise.resolve();
      await Promise.resolve();
      handle!.check();
    }
    expect(upgrades).toBe(3);

    // Navigating to a new route resets the retry budget.
    (win.location as { href: string }).href = "https://boards.greenhouse.io/embed/job_app?for=acme&step=2";
    handle!.check();
    await Promise.resolve();
    await Promise.resolve();
    expect(upgrades).toBe(4);
    handle!.dispose();
  });
});
