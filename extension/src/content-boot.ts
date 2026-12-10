// Lightweight bootstrap content script injected on matched ATS frames (all_frames: true).
// Exits immediately in same-origin child frames (the parent frame owns them) and stays idle on
// non-form ATS pages. Once form controls, application form markers, or SPA form transitions appear,
// asks the background worker to inject full content.js into this frame once.

const APP_FORM_SELECTOR = [
  "form#application_form",
  "form#application-form",
  ".application--form",
  ".ashby-application-form-root",
  "[class*='ashby-application-form']",
  "[data-automation-id='applyFlowPage']",
  "[data-automation-id='file-upload-input-ref']",
  "[data-automation-id='formField']",
  "form[action*='apply' i]",
  "form[id*='application' i]",
  "form[class*='application' i]",
  "input[type='file']",
].join(",");

const CONTROL_SELECTOR = [
  "input:not([type='hidden']):not([type='submit']):not([type='button']):not([type='reset']):not([type='image']):not([type='search'])",
  "textarea",
  "select",
  "[contenteditable='true']",
  "[contenteditable='']",
  "[role='combobox']",
  "[role='radiogroup']",
  "[role='listbox']",
  "[role='checkbox']",
  "[role='switch']",
  "[role='textbox']",
].join(",");

const JOB_MARKER_SELECTOR = "[data-automation-id='jobPostingHeader'],[data-automation-id='jobTitleHeading']";
const APPLY_PATH_RE = /\/(apply|application)(\/|$|[?#])/i;
const MIN_CONTROLS = 3;
const MAX_ROOTS = 32;
const MAX_SHADOW_SCAN = 200;
const DEBOUNCE_MS = 120;
const MAX_UPGRADE_ATTEMPTS = 3;

export function coveredByParent(win: Window = window): boolean {
  if (win.parent === win) return false;
  try {
    return !!win.parent.document;
  } catch {
    return false;
  }
}

function hasJobPostingLd(root: ParentNode): boolean {
  const scripts = root.querySelectorAll("script[type='application/ld+json']");
  for (let i = 0; i < scripts.length && i < 10; i++) {
    const text = scripts[i]?.textContent;
    if (text && text.includes("JobPosting")) return true;
  }
  return false;
}

function collectRoots(doc: Document): ParentNode[] {
  const roots: ParentNode[] = [doc];
  const seen = new Set<ParentNode>([doc]);
  for (let i = 0; i < roots.length && roots.length < MAX_ROOTS; i++) {
    const root = roots[i]!;
    const frames = root.querySelectorAll("iframe,frame");
    for (let j = 0; j < frames.length && roots.length < MAX_ROOTS; j++) {
      try {
        const childDoc = (frames[j] as HTMLIFrameElement).contentDocument;
        if (childDoc && !seen.has(childDoc)) {
          seen.add(childDoc);
          roots.push(childDoc);
        }
      } catch {
        // Cross-origin frame: runs its own content-boot.js if matched.
      }
    }
    const all = root.querySelectorAll("*");
    const limit = Math.min(all.length, MAX_SHADOW_SCAN);
    for (let j = 0; j < limit && roots.length < MAX_ROOTS; j++) {
      const sr = (all[j] as Element).shadowRoot;
      if (sr && !seen.has(sr)) {
        seen.add(sr);
        roots.push(sr);
      }
    }
  }
  return roots;
}

/**
 * True when the frame (or its accessible same-origin child iframes / open shadow roots) holds an
 * application form or form controls that warrant loading full content.js.
 * Pages with zero form controls and no explicit application form container return false.
 */
export function shouldActivate(doc: Document, href: string): boolean {
  const roots = collectRoots(doc);
  let controls = 0;
  let jobMarker = false;

  for (const root of roots) {
    if (root.querySelector(APP_FORM_SELECTOR) !== null) return true;
    const found = root.querySelectorAll(CONTROL_SELECTOR);
    controls += found.length;
    if (controls >= MIN_CONTROLS) return true;
    if (!jobMarker && (root.querySelector(JOB_MARKER_SELECTOR) !== null || hasJobPostingLd(root))) {
      jobMarker = true;
    }
  }

  if (controls === 0) return false;
  return jobMarker || APPLY_PATH_RE.test(href);
}

export interface BootDeps {
  win?: Window;
  doc?: Document;
  requestUpgrade?: () => Promise<{ ok?: boolean } | undefined>;
  debounceMs?: number;
}

export interface BootHandle {
  check(): void;
  dispose(): void;
}

export function startBoot(deps: BootDeps = {}): BootHandle | null {
  const win = deps.win ?? window;
  const doc = deps.doc ?? document;
  if (win.__vaniApply === true || win.__vaniBoot === true) return null;
  if (coveredByParent(win)) return null;
  win.__vaniBoot = true;

  const sendUpgrade = deps.requestUpgrade ?? (() => chrome.runtime.sendMessage<{ ok?: boolean } | undefined>({ type: "upgradeFrame" }));
  const debounceMs = deps.debounceMs ?? DEBOUNCE_MS;

  let disposed = false;
  let upgrading = false;
  let attempts = 0;
  let lastHref = win.location?.href ?? "";
  let timer: ReturnType<typeof setTimeout> | undefined;
  let mo: MutationObserver | undefined;
  const cleanups: Array<() => void> = [];

  const dispose = (): void => {
    if (disposed) return;
    disposed = true;
    clearTimeout(timer);
    mo?.disconnect();
    mo = undefined;
    for (const fn of cleanups) fn();
    cleanups.length = 0;
  };

  const trigger = (): void => {
    if (disposed || upgrading) return;
    if (win.__vaniApply === true) {
      dispose();
      return;
    }
    if (attempts >= MAX_UPGRADE_ATTEMPTS) return;
    upgrading = true;
    attempts++;
    let req: Promise<{ ok?: boolean } | undefined>;
    try {
      req = Promise.resolve(sendUpgrade());
    } catch {
      upgrading = false;
      return;
    }
    void req.then(
      res => {
        upgrading = false;
        if (win.__vaniApply === true || res?.ok === true) {
          dispose();
        }
      },
      () => {
        upgrading = false;
      },
    );
  };

  const check = (): void => {
    if (disposed || upgrading) return;
    if (win.__vaniApply === true) {
      dispose();
      return;
    }
    const href = win.location?.href ?? "";
    if (href !== lastHref) {
      lastHref = href;
      // A new SPA route gets a fresh retry budget.
      attempts = 0;
    }
    if (shouldActivate(doc, href)) trigger();
  };

  const schedule = (): void => {
    if (disposed || upgrading) return;
    if (timer !== undefined) return;
    timer = setTimeout(() => {
      timer = undefined;
      check();
    }, debounceMs);
  };

  const onRoute = (): void => {
    const href = win.location?.href ?? "";
    if (href !== lastHref) {
      lastHref = href;
      attempts = 0;
    }
    check();
    schedule();
  };

  const onInteract = (): void => {
    check();
  };

  const onLoad = (ev: Event): void => {
    const t = ev.target as Element | null;
    if (t && (t.localName === "iframe" || t.localName === "frame")) schedule();
  };

  if (typeof MutationObserver !== "undefined" && doc.documentElement) {
    mo = new MutationObserver(() => {
      const href = win.location?.href ?? "";
      if (href !== lastHref) {
        onRoute();
        return;
      }
      schedule();
    });
    mo.observe(doc.documentElement, { childList: true, subtree: true });
  }

  const listen = (target: EventTarget | undefined | null, type: string, fn: (ev: Event) => void, capture = false): void => {
    if (!target || typeof target.addEventListener !== "function") return;
    target.addEventListener(type, fn, capture);
    cleanups.push(() => target.removeEventListener(type, fn, capture));
  };

  listen(win, "popstate", onRoute);
  listen(win, "hashchange", onRoute);
  const nav = (win as unknown as { navigation?: EventTarget }).navigation;
  listen(nav, "navigate", onRoute);
  listen(doc, "focusin", onInteract, true);
  listen(doc, "input", onInteract, true);
  listen(doc, "change", onInteract, true);
  listen(doc, "load", onLoad, true);

  check();
  return { check, dispose };
}

if (typeof window !== "undefined" && typeof document !== "undefined" && typeof chrome !== "undefined" && typeof chrome.runtime?.sendMessage === "function") {
  startBoot();
}
