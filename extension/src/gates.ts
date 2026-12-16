// Dedicated page-level challenge gate detector and human handoff coordinator.
// Detects active CAPTCHA widgets (reCAPTCHA, hCaptcha, Cloudflare Turnstile, Arkose/FunCaptcha)
// and MFA/OTP verification screens across the active document, open shadow roots, and iframe sources.
// Read-only and local: never solves, clicks, stores, fills, or transmits challenge state or passcodes.
import { isHiddenLive } from "./visibility";
import { visibleText } from "./iframes";

export type ChallengeKind = "captcha" | "mfa";
export type ChallengeProvider = "recaptcha" | "hcaptcha" | "turnstile" | "arkose" | "otp" | "mfa_modal";

export interface ChallengeGate {
  kind: ChallengeKind;
  provider: ChallengeProvider;
  label: string;
  description: string;
}

const MAX_ROOTS = 64;
const MAX_NODES = 8000;
const MAX_ANCESTOR_DEPTH = 32;
const DEFAULT_DEBOUNCE_MS = 250;

const RECAPTCHA_RE = /(?:google\.com|recaptcha\.net)\/recaptcha\/|\/recaptcha\/(?:api2|enterprise)\//i;
const HCAPTCHA_RE = /(?:^|\/\/|\.)hcaptcha\.com(?:\/|$)/i;
const TURNSTILE_RE = /(?:^|\/\/|\.)challenges\.cloudflare\.com(?:\/|$)/i;
const ARKOSE_RE = /(?:arkoselabs|funcaptcha)/i;
const INVISIBLE_PARAM_RE = /(?:[?&])size=invisible(?:&|$)/i;
const BFRAME_RE = /\/(?:bframe|challenge)(?:[/?#]|$)/i;

const OTP_ATTR_RE = /\b(?:otp|2fa|mfa|totp|passcode|one[-_\s]?time[-_\s]?(?:pass)?code|verification[-_\s]?code|security[-_\s]?code|auth(?:enticator)?[-_\s]?code)\b/i;
const NON_OTP_ATTR_RE = /\b(?:zip|postal|country|area|promo|coupon|referral|discount|access|source|job|req)\b/i;
const MFA_TEXT_RE = /\b(?:two[-_\s]?factor|2fa|multi[-_\s]?factor|multifactor|verification\s+code|one[-_\s]?time\s+(?:pass)?code|authenticator\s+app|enter\s+(?:the\s+)?(?:6[-_\s]?digit\s+|verification\s+|security\s+)?code|verify\s+your\s+identity|security\s+code)\b/i;

function attr(el: Element, name: string): string {
  try {
    return typeof el.getAttribute === "function" ? (el.getAttribute(name) ?? "") : "";
  } catch {
    return "";
  }
}

function tagOf(el: Element): string {
  return typeof el.tagName === "string" ? el.tagName.toUpperCase() : "";
}

function classOf(el: Element): string {
  const c = attr(el, "class");
  if (c) return c;
  return typeof (el as HTMLElement).className === "string" ? (el as HTMLElement).className : "";
}

function isZeroDimension(el: Element, hasRealLayout: boolean): boolean {
  const wAttr = attr(el, "width").trim();
  const hAttr = attr(el, "height").trim();
  if (wAttr === "0" || hAttr === "0" || wAttr === "0px" || hAttr === "0px") return true;
  if (!hasRealLayout || typeof el.getBoundingClientRect !== "function") return false;
  try {
    const r = el.getBoundingClientRect();
    return r.width <= 1 && r.height <= 1;
  } catch {
    return false;
  }
}

function isHiddenTree(el: Element, view: Window | null, styleCache: WeakMap<Element, CSSStyleDeclaration | null>): boolean {
  let cur: Element | null | undefined = el;
  let depth = 0;
  while (cur && depth < MAX_ANCESTOR_DEPTH) {
    if (isHiddenLive(cur, view, styleCache)) return true;
    const parent: Element | null = cur.parentElement;
    if (parent) {
      cur = parent;
    } else {
      const root: Node | null = typeof cur.getRootNode === "function" ? cur.getRootNode() : null;
      cur = root && typeof root === "object" && "host" in root ? ((root as ShadowRoot).host ?? null) : null;
    }
    depth++;
  }
  return false;
}

function insidePassiveBadge(el: Element): boolean {
  let cur: Element | null | undefined = el;
  let depth = 0;
  while (cur && depth < MAX_ANCESTOR_DEPTH) {
    const cls = classOf(cur).toLowerCase();
    if (cls.includes("grecaptcha-badge")) return true;
    if (attr(cur, "data-size").toLowerCase() === "invisible") return true;
    cur = cur.parentElement;
    depth++;
  }
  return false;
}

function captchaGate(provider: "recaptcha" | "hcaptcha" | "turnstile" | "arkose"): ChallengeGate {
  const names: Record<typeof provider, string> = {
    recaptcha: "reCAPTCHA",
    hcaptcha: "hCaptcha",
    turnstile: "Cloudflare Turnstile",
    arkose: "Arkose CAPTCHA",
  };
  const name = names[provider];
  return {
    kind: "captcha",
    provider,
    label: `CAPTCHA (${name})`,
    description: `Complete the ${name} challenge on this page before continuing.`,
  };
}

function mfaGate(provider: "otp" | "mfa_modal"): ChallengeGate {
  return {
    kind: "mfa",
    provider,
    label: "MFA verification",
    description: "Complete the multi-factor verification prompt on this page before continuing.",
  };
}

function checkIframe(el: Element, view: Window | null, styleCache: WeakMap<Element, CSSStyleDeclaration | null>, hasRealLayout: boolean): ChallengeGate | null {
  const src = attr(el, "src") || (el as HTMLIFrameElement).src || "";
  const title = attr(el, "title");
  const name = attr(el, "name");
  const hay = `${src} ${title} ${name}`;
  if (!hay.trim()) return null;

  if (isHiddenTree(el, view, styleCache) || isZeroDimension(el, hasRealLayout)) return null;

  if (RECAPTCHA_RE.test(src) || /\brecaptcha\b/i.test(title)) {
    const isChallengeFrame = BFRAME_RE.test(src) || /challenge/i.test(title);
    if (!isChallengeFrame && (INVISIBLE_PARAM_RE.test(src) || insidePassiveBadge(el))) return null;
    return captchaGate("recaptcha");
  }
  if (HCAPTCHA_RE.test(src) || /\bhcaptcha\b/i.test(title)) {
    const isChallengeFrame = BFRAME_RE.test(src) || /challenge/i.test(title);
    if (!isChallengeFrame && INVISIBLE_PARAM_RE.test(src)) return null;
    return captchaGate("hcaptcha");
  }
  if (TURNSTILE_RE.test(src) || /\bturnstile\b/i.test(title)) {
    return captchaGate("turnstile");
  }
  if (ARKOSE_RE.test(hay)) {
    return captchaGate("arkose");
  }
  return null;
}

function checkCaptchaContainer(el: Element, view: Window | null, styleCache: WeakMap<Element, CSSStyleDeclaration | null>, hasRealLayout: boolean): ChallengeGate | null {
  const tag = tagOf(el);
  if (tag === "SCRIPT" || tag === "STYLE" || tag === "NOSCRIPT" || tag === "LINK" || tag === "META" || tag === "TEXTAREA") return null;

  const cls = classOf(el).toLowerCase();
  const id = (attr(el, "id") || "").toLowerCase();
  if (!cls && !id) return null;
  if (insidePassiveBadge(el)) return null;

  let provider: "recaptcha" | "hcaptcha" | "turnstile" | "arkose" | null = null;
  if (/\bg-recaptcha\b/.test(cls)) provider = "recaptcha";
  else if (/\bh-captcha\b/.test(cls)) provider = "hcaptcha";
  else if (/\bcf-turnstile\b/.test(cls)) provider = "turnstile";
  else if (ARKOSE_RE.test(cls) || ARKOSE_RE.test(id)) provider = "arkose";

  if (!provider) return null;
  if (isHiddenTree(el, view, styleCache) || isZeroDimension(el, hasRealLayout)) return null;
  return captchaGate(provider);
}

function isOtpInputType(el: Element): boolean {
  const t = (attr(el, "type") || (el as HTMLInputElement).type || "text").toLowerCase();
  return t === "text" || t === "tel" || t === "number" || t === "password" || t === "";
}

function isSingleCharInput(el: Element): boolean {
  if (!isOtpInputType(el)) return false;
  const maxLen = attr(el, "maxlength");
  if (maxLen === "1") return true;
  const aria = attr(el, "aria-label");
  return /\b(?:digit|code|pin|otp)\s*\d\b/i.test(aria);
}

function checkOtpInput(el: Element, view: Window | null, styleCache: WeakMap<Element, CSSStyleDeclaration | null>): ChallengeGate | null {
  if (!isOtpInputType(el)) return null;
  if (isHiddenTree(el, view, styleCache)) return null;

  const ac = attr(el, "autocomplete").toLowerCase();
  if (ac.split(/\s+/).includes("one-time-code")) {
    return mfaGate("otp");
  }

  const meta = `${attr(el, "name")} ${attr(el, "id")} ${attr(el, "aria-label")} ${attr(el, "placeholder")} ${attr(el, "data-automation-id")}`;
  if (meta.trim() && OTP_ATTR_RE.test(meta) && !NON_OTP_ATTR_RE.test(meta)) {
    return mfaGate("otp");
  }
  return null;
}

function isModalContainer(el: Element): boolean {
  const tag = tagOf(el);
  if (tag === "DIALOG") return attr(el, "open") !== "" || el.hasAttribute?.("open") === true;
  const role = attr(el, "role").toLowerCase();
  if (role === "dialog" || role === "alertdialog") return true;
  return attr(el, "aria-modal").toLowerCase() === "true";
}

function isHeadingEl(el: Element): boolean {
  const tag = tagOf(el);
  if (tag === "H1" || tag === "H2" || tag === "H3") return true;
  return attr(el, "role").toLowerCase() === "heading";
}

function collectRoots(doc: Document, extraRoots: readonly ParentNode[]): ParentNode[] {
  const roots: ParentNode[] = [];
  const seen = new Set<ParentNode>();
  const add = (r: ParentNode | null | undefined): void => {
    if (!r || seen.has(r) || roots.length >= MAX_ROOTS) return;
    if (typeof (r as ParentNode).querySelectorAll !== "function") return;
    seen.add(r);
    roots.push(r);
  };
  add(doc);
  for (const r of extraRoots) add(r);

  // Discover open shadow roots and accessible same-origin iframes in a bounded walk.
  let scannedNodes = 0;
  for (let i = 0; i < roots.length && roots.length < MAX_ROOTS; i++) {
    const root = roots[i]!;
    let all: ArrayLike<Element>;
    try {
      all = root.querySelectorAll("*");
    } catch {
      continue;
    }
    for (let j = 0; j < all.length && scannedNodes < MAX_NODES && roots.length < MAX_ROOTS; j++) {
      scannedNodes++;
      const el = all[j]!;
      const sr = (el as HTMLElement).shadowRoot;
      if (sr && sr.mode === "open") add(sr);
      if (tagOf(el) === "IFRAME") {
        try {
          const childDoc = (el as HTMLIFrameElement).contentDocument;
          if (childDoc) add(childDoc);
        } catch {
          // Cross-origin iframe: src/title/name are inspected on the iframe element itself.
        }
      }
    }
  }
  return roots;
}

/**
 * Scan the active document, open shadow roots, and iframe sources for an active CAPTCHA widget
 * or MFA/OTP verification challenge. Returns null when no active gate is visible.
 */
export function detectChallengeGate(
  doc: Document | null | undefined,
  extraRoots: readonly ParentNode[] = [],
): ChallengeGate | null {
  if (!doc || typeof doc.querySelectorAll !== "function") return null;
  const view = doc.defaultView ?? null;
  const styleCache = new WeakMap<Element, CSSStyleDeclaration | null>();
  let hasRealLayout = false;
  try {
    const bodyRect = doc.body?.getBoundingClientRect?.();
    hasRealLayout = !!bodyRect && (bodyRect.width > 0 || bodyRect.height > 0);
  } catch {
    hasRealLayout = false;
  }

  const roots = collectRoots(doc, extraRoots);
  let mfaFallback: ChallengeGate | null = null;

  for (const root of roots) {
    // 1. Check CAPTCHA iframes (highest priority: works for cross-origin widgets).
    let iframes: ArrayLike<Element> = [];
    try { iframes = root.querySelectorAll("iframe"); } catch { iframes = []; }
    for (let i = 0; i < iframes.length; i++) {
      const gate = checkIframe(iframes[i]!, view, styleCache, hasRealLayout);
      if (gate) return gate;
    }

    // 2. Check visible CAPTCHA widget containers (reCAPTCHA, hCaptcha, Turnstile, Arkose).
    let containers: ArrayLike<Element> = [];
    try {
      containers = root.querySelectorAll(".g-recaptcha, .h-captcha, .cf-turnstile, [id*='arkose' i], [id*='funcaptcha' i], [class*='arkose' i], [class*='funcaptcha' i]");
    } catch { containers = []; }
    for (let i = 0; i < containers.length; i++) {
      const gate = checkCaptchaContainer(containers[i]!, view, styleCache, hasRealLayout);
      if (gate) return gate;
    }

    // 3. Check OTP / one-time-code inputs and single-digit OTP input groups.
    if (!mfaFallback) {
      let inputs: ArrayLike<Element> = [];
      try { inputs = root.querySelectorAll("input"); } catch { inputs = []; }
      const digitParents = new Map<Element, number>();
      let hasVisibleCodeInput = false;
      for (let i = 0; i < inputs.length; i++) {
        const inp = inputs[i]!;
        const direct = checkOtpInput(inp, view, styleCache);
        if (direct) {
          mfaFallback = direct;
          break;
        }
        if (isOtpInputType(inp) && !isHiddenTree(inp, view, styleCache)) {
          hasVisibleCodeInput = true;
          if (isSingleCharInput(inp)) {
            const group = inp.parentElement?.parentElement ?? inp.parentElement;
            if (group) {
              const count = (digitParents.get(group) ?? 0) + 1;
              digitParents.set(group, count);
              if (count >= 4) {
                mfaFallback = mfaGate("otp");
                break;
              }
            }
          }
        }
      }

      // 4. Check visible MFA modals/dialogs and MFA headings paired with visible inputs.
      if (!mfaFallback) {
        let modals: ArrayLike<Element> = [];
        try {
          modals = root.querySelectorAll("[role='dialog'], [role='alertdialog'], dialog[open], [aria-modal='true']");
        } catch { modals = []; }
        for (let i = 0; i < modals.length; i++) {
          const modal = modals[i]!;
          if (!isModalContainer(modal) || isHiddenTree(modal, view, styleCache)) continue;
          const text = visibleText(modal as HTMLElement).slice(0, 1000);
          if (MFA_TEXT_RE.test(text)) {
            mfaFallback = mfaGate("mfa_modal");
            break;
          }
        }
      }

      if (!mfaFallback && hasVisibleCodeInput) {
        let headings: ArrayLike<Element> = [];
        try { headings = root.querySelectorAll("h1, h2, h3, [role='heading']"); } catch { headings = []; }
        for (let i = 0; i < headings.length; i++) {
          const h = headings[i]!;
          if (!isHeadingEl(h) || isHiddenTree(h, view, styleCache)) continue;
          const text = visibleText(h as HTMLElement).slice(0, 300);
          if (MFA_TEXT_RE.test(text)) {
            mfaFallback = mfaGate("mfa_modal");
            break;
          }
        }
      }
    }
  }

  return mfaFallback;
}

/** Human-handoff banner message naming the detected gate type. */
export function challengeHandoffText(gate: ChallengeGate): string {
  if (gate.kind === "captcha") {
    return `${gate.label} detected. Automation is paused - complete the CAPTCHA manually, then click Resume.`;
  }
  return "MFA verification detected. Automation is paused - enter your verification code manually, then click Resume.";
}

export interface ChallengeHandoffDeps {
  detect: (roots?: readonly ParentNode[]) => ChallengeGate | null;
  observe: (roots: readonly Node[], onChange: () => void) => () => void;
  showNotice: (gate: ChallengeGate, onResume: () => void) => void;
  hideNotice: () => void;
  onCleared?: () => void;
  onStillActive?: (gate: ChallengeGate) => void;
  debounceMs?: number;
}

export interface ChallengeHandoff {
  active(): ChallengeGate | null;
  sync(gate: ChallengeGate | null, roots?: readonly ParentNode[]): ChallengeGate | null;
  resume(): boolean;
  clear(): void;
}

/**
 * Coordinates pause state, handoff notice rendering, and DOM mutation observation so automation
 * pauses when a CAPTCHA/MFA gate appears and resumes automatically once the gate leaves the DOM
 * or when the user clicks the trusted Resume control.
 */
export function createChallengeHandoff(deps: ChallengeHandoffDeps): ChallengeHandoff {
  let current: ChallengeGate | null = null;
  let lastRoots: readonly ParentNode[] = [];
  let stopObserver: (() => void) | null = null;
  let debounceTimer: ReturnType<typeof setTimeout> | undefined;
  const debounceMs = deps.debounceMs ?? DEFAULT_DEBOUNCE_MS;

  const stopWatching = (): void => {
    clearTimeout(debounceTimer);
    debounceTimer = undefined;
    if (stopObserver) {
      const stop = stopObserver;
      stopObserver = null;
      try { stop(); } catch { /* ignore observer disconnect errors */ }
    }
  };

  const clear = (): void => {
    const hadGate = current !== null;
    current = null;
    stopWatching();
    if (hadGate) {
      deps.hideNotice();
      deps.onCleared?.();
    }
  };

  const recheck = (): void => {
    const next = deps.detect(lastRoots);
    if (!next) {
      clear();
      return;
    }
    const changed = !current || current.kind !== next.kind || current.provider !== next.provider;
    current = next;
    if (changed) deps.showNotice(next, resume);
  };

  const startWatching = (roots: readonly ParentNode[]): void => {
    stopWatching();
    const watchNodes: readonly Node[] = roots.length ? roots : [];
    try {
      stopObserver = deps.observe(watchNodes, () => {
        if (!current) return;
        clearTimeout(debounceTimer);
        debounceTimer = setTimeout(() => {
          debounceTimer = undefined;
          recheck();
        }, debounceMs);
      });
    } catch {
      stopObserver = null;
    }
  };

  const resume = (): boolean => {
    const next = deps.detect(lastRoots);
    if (!next) {
      clear();
      return true;
    }
    current = next;
    deps.showNotice(next, resume);
    deps.onStillActive?.(next);
    return false;
  };

  const sync = (gate: ChallengeGate | null, roots: readonly ParentNode[] = []): ChallengeGate | null => {
    lastRoots = roots;
    if (!gate) {
      if (current !== null) clear();
      return null;
    }
    const changed = !current || current.kind !== gate.kind || current.provider !== gate.provider;
    current = gate;
    if (changed || !stopObserver) {
      deps.showNotice(gate, resume);
      startWatching(roots);
    }
    return current;
  };

  return {
    active: () => current,
    sync,
    resume,
    clear,
  };
}
