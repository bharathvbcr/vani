// Portal-agnostic repeating-section adapters (Workday, Greenhouse, Ashby, SmartRecruiters, iCIMS)
// plus a read-only structural container detector fallback for unknown portals.
//
// A leaf module (no imports): entries.ts imports fill.ts, which imports extract.ts, so the DOM lookup
// both need lives here. Every query uses simple selectors (tag, .class, [attr], [attr=v], [attr*=v])
// and parentElement/children/getAttribute/querySelectorAll so lightweight fake DOMs in tests run it too.

export interface SectionEntry {
  el: HTMLElement;
  /** Monotonic or positional number used for deletion ordering (highest deleted first). */
  n: number;
  /** Stable identifier within the section to re-find the entry after DOM re-renders. */
  id: string;
}

export interface SectionContainer {
  el: HTMLElement;
  /** Stable identifier on the page to re-find the section after DOM re-renders. */
  id: string;
  /** Human-readable section name (trimmed and bounded to MAX_SECTION_LABEL). */
  name: string;
}

export interface SectionPanel {
  /** The entry container element. */
  entry: Element;
  /** The section container element. */
  section: Element;
  /** Stable identifier of the section container. */
  sectionId: string;
  /** Human-readable section name (trimmed and bounded to MAX_SECTION_LABEL). */
  sectionName: string;
  /** 1-based position among its section's entries in document order. */
  ordinal: number;
}

export interface SectionAdapter {
  readonly id: string;
  /** True only for verified portal adapters permitted to click Add / Delete buttons. */
  readonly canMutate: boolean;
  /** Strict domain-boundary host match (never loose substring matching). */
  matchesHost(host: string): boolean;
  /** Repeating sections on the page in document order. */
  findSections(root: ParentNode): SectionContainer[];
  /** Stable identifier of a section container, or "" when `el` is not one. */
  sectionIdOf(section: Element): string;
  /** Human-readable name of a section container. */
  sectionName(section: Element): string;
  /** Nearest enclosing section container for `el`, or null. */
  sectionGroupOf(el: Element | null): Element | null;
  /** Entry containers inside `section` in document order. */
  entriesOf(section: Element): SectionEntry[];
  /** Add button owned by `section`, or null (always null for read-only adapters). */
  addButton(section: Element): HTMLElement | null;
  /** Delete/Remove button owned by `entry`, or null (always null for read-only adapters). */
  deleteButton(entry: HTMLElement): HTMLElement | null;
  /** Enclosing entry panel and 1-based ordinal for `el`, or null. */
  panelOf(el: Element | null, cache?: Map<Element, SectionEntry[]>): SectionPanel | null;
}

/** Longest section heading text carried in notes and label prefixes (matches extract.ts MAX_SECTION_NAME). */
export const MAX_SECTION_LABEL = 40;

const clean = (s: string | null | undefined, max = MAX_SECTION_LABEL): string =>
  (s ?? "").replace(/\s+/g, " ").trim().slice(0, max).trim();

const lowerText = (el: Element): string =>
  (el.textContent ?? "").replace(/\s+/g, " ").trim().toLowerCase();

const lowerAttr = (el: Element, attr: string): string =>
  (el.getAttribute(attr) ?? "").replace(/\s+/g, " ").trim().toLowerCase();

/** Strict domain-boundary check: exact domain or subdomain, never look-alike suffixes. */
export function matchesDomain(host: string, domains: readonly string[]): boolean {
  const h = host.trim().toLowerCase().replace(/\.$/, "");
  if (!h) return false;
  return domains.some(d => h === d || h.endsWith("." + d));
}

/** The element with this id inside `scope`, or null (looked up within scope, never whole page). */
export function byId(scope: Element, id: string): HTMLElement | null {
  if (!id) return null;
  for (const e of Array.from(scope.querySelectorAll<HTMLElement>("[id]"))) {
    if (e.getAttribute("id") === id) return e;
  }
  return null;
}

const HEADING_SEL = "h1, h2, h3, h4, h5, h6, legend";
const CONTROL_SEL = "input, select, textarea, [role=combobox], [role=listbox], [role=radiogroup], [contenteditable]";
const BUTTON_SEL = "button, [role=button], a, input[type=button]";

function isButtonLike(el: Element): boolean {
  const tag = el.localName;
  if (tag === "button") return true;
  if (tag === "input" && lowerAttr(el, "type") === "button") return true;
  if (el.getAttribute("role") === "button") return true;
  if (tag === "a" && (el.getAttribute("href") === "#" || el.getAttribute("href") === "" || el.getAttribute("id") || el.getAttribute("class"))) return true;
  return false;
}

function headingOutsideEntries(sec: Element, entries: readonly SectionEntry[]): string {
  const inAnyEntry = (el: Element): boolean => entries.some(e => e.el.contains(el));
  for (const h of Array.from(sec.querySelectorAll(HEADING_SEL))) {
    if (!inAnyEntry(h)) {
      const t = clean(h.textContent);
      if (t) return t;
    }
  }
  return "";
}

function humanizeSlug(raw: string): string {
  return clean(
    raw
      .replace(/^(iCIMS_Section_|section[-_]|gh[-_]|ashby[-_]|sr[-_])/i, "")
      .replace(/[-_](section|container|list|group|collection)$/i, "")
      .replace(/[-_]+/g, " "),
  );
}

function entryIdFor(secId: string, el: Element, ordinal: number): { id: string; n: number } {
  const explicit =
    el.getAttribute("data-entry-id") ||
    el.getAttribute("data-id") ||
    el.getAttribute("id") ||
    el.getAttribute("aria-labelledby") ||
    "";
  const idxAttr = el.getAttribute("data-entry-index") ?? el.getAttribute("data-index") ?? "";
  const m = /(\d+)(?!.*\d)/.exec(explicit || idxAttr);
  const n = m ? Number(m[1]) : ordinal;
  const id = explicit || (idxAttr ? `${secId}-idx-${idxAttr}` : `${secId}-entry-${ordinal}`);
  return { id, n };
}

function defaultPanelOf(
  adapter: SectionAdapter,
  el: Element | null,
  isEntry: (n: Element) => boolean,
  cache: Map<Element, SectionEntry[]>,
): SectionPanel | null {
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (!isEntry(n)) continue;
    const section = adapter.sectionGroupOf(n.parentElement);
    if (!section) continue;
    let list = cache.get(section);
    if (!list) {
      list = adapter.entriesOf(section);
      cache.set(section, list);
    }
    const i = list.findIndex(e => e.el === n);
    if (i >= 0) {
      return {
        entry: n,
        section,
        sectionId: adapter.sectionIdOf(section),
        sectionName: adapter.sectionName(section),
        ordinal: i + 1,
      };
    }
  }
  return null;
}

// --- 1. Workday adapter (existing wdsections.ts + entries.ts rules) --------------------------------

export const WD_GROUP = "[role=group][aria-labelledby]";
const WORKDAY_HOSTS = ["myworkdayjobs.com", "myworkdaysite.com", "workday.com"] as const;

export const wdSectionIdOf = (g: Element): string => {
  const id = g.getAttribute("aria-labelledby") ?? "";
  return id.endsWith("-section") ? id : "";
};

export function wdSectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (n.matches(WD_GROUP) && wdSectionIdOf(n)) return n;
  }
  return null;
}

export function wdEntriesOf(sec: Element): SectionEntry[] {
  const out: SectionEntry[] = [];
  for (const g of Array.from(sec.querySelectorAll<HTMLElement>(WD_GROUP))) {
    const m = /-(\d+)-panel$/.exec(g.getAttribute("aria-labelledby") ?? "");
    if (m && wdSectionGroupOf(g) === sec) {
      out.push({ el: g, n: Number(m[1]), id: g.getAttribute("aria-labelledby") ?? "" });
    }
  }
  return out;
}

function wdSectionName(sec: Element): string {
  const id = wdSectionIdOf(sec);
  return clean(byId(sec, id)?.textContent) || clean(id.replace(/-section$/, "").replace(/-+/g, " "));
}

function wdAddButton(sec: Element): HTMLElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLElement>("button"))) {
    if (b.getAttribute("data-automation-id") === "add-button" && wdSectionGroupOf(b) === sec) return b;
  }
  return null;
}

function wdDeleteButton(entry: HTMLElement): HTMLElement | null {
  const head = byId(entry, entry.getAttribute("aria-labelledby") ?? "");
  const row = head?.parentElement;
  if (!row) return null;
  for (const b of Array.from(row.querySelectorAll<HTMLElement>("button"))) {
    if (lowerText(b) === "delete") return b;
  }
  return null;
}

export const workdayAdapter: SectionAdapter = {
  id: "workday",
  canMutate: true,
  matchesHost: host => matchesDomain(host, WORKDAY_HOSTS),
  sectionIdOf: wdSectionIdOf,
  sectionName: wdSectionName,
  sectionGroupOf: wdSectionGroupOf,
  entriesOf: wdEntriesOf,
  addButton: wdAddButton,
  deleteButton: wdDeleteButton,
  findSections(root: ParentNode): SectionContainer[] {
    const out: SectionContainer[] = [];
    const seen = new Set<string>();
    for (const g of Array.from(root.querySelectorAll<HTMLElement>(WD_GROUP))) {
      const id = wdSectionIdOf(g);
      if (!id || seen.has(id) || wdSectionGroupOf(g) !== g || !wdAddButton(g)) continue;
      seen.add(id);
      out.push({ el: g, id, name: wdSectionName(g) });
    }
    return out;
  },
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    for (let n: Element | null = el; n; n = n.parentElement) {
      if (!n.matches(WD_GROUP) || !/-\d+-panel$/.test(n.getAttribute("aria-labelledby") ?? "")) continue;
      const section = wdSectionGroupOf(n.parentElement);
      if (!section) return null;
      let list = cache.get(section);
      if (!list) {
        list = wdEntriesOf(section);
        cache.set(section, list);
      }
      const i = list.findIndex(e => e.el === n);
      return i < 0
        ? null
        : {
            entry: n,
            section,
            sectionId: wdSectionIdOf(section),
            sectionName: wdSectionName(section),
            ordinal: i + 1,
          };
    }
    return null;
  },
};

// --- 2. Greenhouse adapter -----------------------------------------------------------------------

const GREENHOUSE_HOSTS = ["greenhouse.io"] as const;
const GH_SECTION_SEL = "[id],[data-section-type],[data-qa],[class]";
const GH_ADD_RE = /^(?:\+\s*)?add(?:\s+another)?(?:\s+(?:education|employment|experience|work|job|entry))?$/i;
const GH_DEL_RE = /^(?:remove|delete)(?:\s+(?:education|employment|experience|entry|this))?$/i;

const NON_SECTION_TAGS = new Set(["button", "a", "input", "select", "textarea", "label", "option"]);
const isSectionContainerTag = (el: Element): boolean => !NON_SECTION_TAGS.has(el.localName);

function ghSectionId(el: Element): string {
  if (!isSectionContainerTag(el)) return "";
  const id = el.getAttribute("id") ?? "";
  if (/^(education|employment|experience|work_history|work_experience)(_section|-section)?$/i.test(id) || /_section$/i.test(id)) {
    return id;
  }
  const st = el.getAttribute("data-section-type") ?? "";
  if (st) return "gh-" + st;
  const qa = el.getAttribute("data-qa") ?? "";
  if (/-section$/i.test(qa) || /^(education|employment|experience)-container$/i.test(qa)) return qa;
  const cls = el.getAttribute("class") ?? "";
  const cm = /\b((?:education|employment|experience)--(?:section|container))\b/i.exec(cls);
  if (cm) return cm[1]!;
  return "";
}

function ghIsEntry(el: Element): boolean {
  const cls = el.getAttribute("class") ?? "";
  if (/\b(education|employment|experience)\b/i.test(cls) && !/--(?:section|container)\b/i.test(cls)) return true;
  if (/\b(?:education|employment|experience)--entry\b/i.test(cls)) return true;
  const qa = el.getAttribute("data-qa") ?? "";
  if (/^(?:education|employment|experience)-entry$/i.test(qa) || qa === "repeatable-entry") return true;
  if (el.getAttribute("data-entry-index") !== null) return true;
  return false;
}

function ghSectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (ghSectionId(n)) return n;
  }
  return null;
}

function ghAddButton(sec: Element): HTMLElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLElement>(BUTTON_SEL))) {
    if (!isButtonLike(b) || ghSectionGroupOf(b) !== sec) continue;
    const qa = lowerAttr(b, "data-qa");
    const id = lowerAttr(b, "id");
    const cls = lowerAttr(b, "class");
    if (
      qa === "add-education" || qa === "add-employment" || qa.startsWith("add-") ||
      id === "add_education" || id === "add_employment" || id.startsWith("add_") ||
      cls.includes("add-another") || GH_ADD_RE.test(lowerText(b))
    ) {
      return b;
    }
  }
  return null;
}

function ghDeleteButton(entry: HTMLElement): HTMLElement | null {
  for (const b of Array.from(entry.querySelectorAll<HTMLElement>(BUTTON_SEL))) {
    if (!isButtonLike(b)) continue;
    const qa = lowerAttr(b, "data-qa");
    const cls = lowerAttr(b, "class");
    const aria = lowerAttr(b, "aria-label");
    if (
      qa.startsWith("remove-") || qa.startsWith("delete-") ||
      cls.includes("remove-entry") || cls.split(/\s+/).includes("remove") ||
      GH_DEL_RE.test(lowerText(b)) || GH_DEL_RE.test(aria)
    ) {
      return b;
    }
  }
  return null;
}

export const greenhouseAdapter: SectionAdapter = {
  id: "greenhouse",
  canMutate: true,
  matchesHost: host => matchesDomain(host, GREENHOUSE_HOSTS),
  sectionIdOf: ghSectionId,
  sectionGroupOf: ghSectionGroupOf,
  entriesOf(sec: Element): SectionEntry[] {
    const secId = ghSectionId(sec);
    const out: SectionEntry[] = [];
    for (const el of Array.from(sec.querySelectorAll<HTMLElement>("div, fieldset, li, section, article"))) {
      if (!ghIsEntry(el) || ghSectionGroupOf(el.parentElement) !== sec) continue;
      if (out.some(prev => prev.el.contains(el))) continue;
      const { id, n } = entryIdFor(secId, el, out.length + 1);
      out.push({ el, n, id });
    }
    return out;
  },
  sectionName(sec: Element): string {
    return headingOutsideEntries(sec, greenhouseAdapter.entriesOf(sec)) || humanizeSlug(ghSectionId(sec));
  },
  addButton: ghAddButton,
  deleteButton: ghDeleteButton,
  findSections(root: ParentNode): SectionContainer[] {
    const out: SectionContainer[] = [];
    const seen = new Set<string>();
    for (const el of Array.from(root.querySelectorAll<HTMLElement>(GH_SECTION_SEL))) {
      const id = ghSectionId(el);
      if (!id || seen.has(id) || ghSectionGroupOf(el) !== el || !ghAddButton(el)) continue;
      seen.add(id);
      out.push({ el, id, name: greenhouseAdapter.sectionName(el) });
    }
    return out;
  },
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    return defaultPanelOf(greenhouseAdapter, el, ghIsEntry, cache);
  },
};

// --- 3. Ashby adapter ----------------------------------------------------------------------------

const ASHBY_HOSTS = ["ashbyhq.com"] as const;
const ASHBY_ADD_RE = /^(?:\+\s*)?add(?:\s+another)?(?:\s+(?:entry|experience|education|work|employment|item))?$/i;
const ASHBY_DEL_RE = /^(?:remove|delete)(?:\s+(?:entry|item|this))?$/i;

function ashbySectionId(el: Element): string {
  if (!isSectionContainerTag(el)) return "";
  const attr = el.getAttribute("data-ashby-section") ?? "";
  if (attr) return "ashby-" + attr;
  const tid = el.getAttribute("data-testid") ?? "";
  if (/repeatable-section|section-container/i.test(tid)) return tid;
  const cls = el.getAttribute("class") ?? "";
  if (cls.includes("ashby-application-form-section")) {
    return el.getAttribute("id") || el.getAttribute("data-section-key") || lowerAttr(el, "aria-label") || "ashby-section";
  }
  return "";
}

function ashbyIsEntry(el: Element): boolean {
  if (el.getAttribute("data-ashby-entry") !== null) return true;
  const tid = el.getAttribute("data-testid") ?? "";
  if (/repeatable-entry|section-entry/i.test(tid)) return true;
  const cls = el.getAttribute("class") ?? "";
  if (cls.includes("ashby-application-form-entry")) return true;
  return false;
}

function ashbySectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (ashbySectionId(n)) return n;
  }
  return null;
}

function ashbyAddButton(sec: Element): HTMLElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLElement>("button, [role=button]"))) {
    if (!isButtonLike(b) || ashbySectionGroupOf(b) !== sec) continue;
    const tid = lowerAttr(b, "data-testid");
    const cls = lowerAttr(b, "class");
    if (tid.includes("add-entry") || tid.includes("add-button") || cls.includes("addentry") || ASHBY_ADD_RE.test(lowerText(b))) {
      return b;
    }
  }
  return null;
}

function ashbyDeleteButton(entry: HTMLElement): HTMLElement | null {
  for (const b of Array.from(entry.querySelectorAll<HTMLElement>("button, [role=button]"))) {
    if (!isButtonLike(b)) continue;
    const tid = lowerAttr(b, "data-testid");
    const aria = lowerAttr(b, "aria-label");
    if (tid.includes("remove") || tid.includes("delete") || ASHBY_DEL_RE.test(lowerText(b)) || ASHBY_DEL_RE.test(aria)) {
      return b;
    }
  }
  return null;
}

export const ashbyAdapter: SectionAdapter = {
  id: "ashby",
  canMutate: true,
  matchesHost: host => matchesDomain(host, ASHBY_HOSTS),
  sectionIdOf: ashbySectionId,
  sectionGroupOf: ashbySectionGroupOf,
  entriesOf(sec: Element): SectionEntry[] {
    const secId = ashbySectionId(sec);
    const out: SectionEntry[] = [];
    for (const el of Array.from(sec.querySelectorAll<HTMLElement>("div, fieldset, li, section, article"))) {
      if (!ashbyIsEntry(el) || ashbySectionGroupOf(el.parentElement) !== sec) continue;
      if (out.some(prev => prev.el.contains(el))) continue;
      const { id, n } = entryIdFor(secId, el, out.length + 1);
      out.push({ el, n, id });
    }
    return out;
  },
  sectionName(sec: Element): string {
    return headingOutsideEntries(sec, ashbyAdapter.entriesOf(sec)) || clean(sec.getAttribute("aria-label")) || humanizeSlug(ashbySectionId(sec));
  },
  addButton: ashbyAddButton,
  deleteButton: ashbyDeleteButton,
  findSections(root: ParentNode): SectionContainer[] {
    const out: SectionContainer[] = [];
    const seen = new Set<string>();
    for (const el of Array.from(root.querySelectorAll<HTMLElement>("[data-ashby-section],[data-testid],[class]"))) {
      const id = ashbySectionId(el);
      if (!id || seen.has(id) || ashbySectionGroupOf(el) !== el || !ashbyAddButton(el)) continue;
      seen.add(id);
      out.push({ el, id, name: ashbyAdapter.sectionName(el) });
    }
    return out;
  },
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    return defaultPanelOf(ashbyAdapter, el, ashbyIsEntry, cache);
  },
};

// --- 4. SmartRecruiters adapter ------------------------------------------------------------------

const SR_HOSTS = ["smartrecruiters.com"] as const;
const SR_ADD_RE = /^(?:\+\s*)?add(?:\s+another)?(?:\s+(?:experience|education|work|entry))?$/i;
const SR_DEL_RE = /^(?:delete|remove)(?:\s+(?:experience|education|entry|this))?$/i;

function srSectionId(el: Element): string {
  if (!isSectionContainerTag(el)) return "";
  const dt = el.getAttribute("data-test") ?? "";
  if (/-section$/i.test(dt)) return dt;
  const tag = el.localName;
  if (tag === "oc-experience-section" || tag === "oc-education-section") return tag;
  const cls = el.getAttribute("class") ?? "";
  const cm = /\b((?:experience|education)-section)\b/i.exec(cls);
  if (cm) return cm[1]!;
  return "";
}

function srIsEntry(el: Element): boolean {
  const dt = el.getAttribute("data-test") ?? "";
  if (/-entry$/i.test(dt)) return true;
  const tag = el.localName;
  if (tag === "oc-experience-entry" || tag === "oc-education-entry") return true;
  const cls = el.getAttribute("class") ?? "";
  if (/\b(?:experience|education)-entry\b/i.test(cls)) return true;
  return false;
}

function srSectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (srSectionId(n)) return n;
  }
  return null;
}

function srAddButton(sec: Element): HTMLElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLElement>("button, [role=button]"))) {
    if (!isButtonLike(b) || srSectionGroupOf(b) !== sec) continue;
    const dt = lowerAttr(b, "data-test");
    if (dt.startsWith("add-") || SR_ADD_RE.test(lowerText(b))) return b;
  }
  return null;
}

function srDeleteButton(entry: HTMLElement): HTMLElement | null {
  for (const b of Array.from(entry.querySelectorAll<HTMLElement>("button, [role=button]"))) {
    if (!isButtonLike(b)) continue;
    const dt = lowerAttr(b, "data-test");
    const aria = lowerAttr(b, "aria-label");
    if (dt.startsWith("delete-") || dt.startsWith("remove-") || SR_DEL_RE.test(lowerText(b)) || SR_DEL_RE.test(aria)) {
      return b;
    }
  }
  return null;
}

export const smartRecruitersAdapter: SectionAdapter = {
  id: "smartrecruiters",
  canMutate: true,
  matchesHost: host => matchesDomain(host, SR_HOSTS),
  sectionIdOf: srSectionId,
  sectionGroupOf: srSectionGroupOf,
  entriesOf(sec: Element): SectionEntry[] {
    const secId = srSectionId(sec);
    const out: SectionEntry[] = [];
    for (const el of Array.from(sec.querySelectorAll<HTMLElement>("div, fieldset, li, section, article, oc-experience-entry, oc-education-entry"))) {
      if (!srIsEntry(el) || srSectionGroupOf(el.parentElement) !== sec) continue;
      if (out.some(prev => prev.el.contains(el))) continue;
      const { id, n } = entryIdFor(secId, el, out.length + 1);
      out.push({ el, n, id });
    }
    return out;
  },
  sectionName(sec: Element): string {
    return headingOutsideEntries(sec, smartRecruitersAdapter.entriesOf(sec)) || humanizeSlug(srSectionId(sec));
  },
  addButton: srAddButton,
  deleteButton: srDeleteButton,
  findSections(root: ParentNode): SectionContainer[] {
    const out: SectionContainer[] = [];
    const seen = new Set<string>();
    for (const el of Array.from(root.querySelectorAll<HTMLElement>("[data-test],[class],oc-experience-section,oc-education-section"))) {
      const id = srSectionId(el);
      if (!id || seen.has(id) || srSectionGroupOf(el) !== el || !srAddButton(el)) continue;
      seen.add(id);
      out.push({ el, id, name: smartRecruitersAdapter.sectionName(el) });
    }
    return out;
  },
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    return defaultPanelOf(smartRecruitersAdapter, el, srIsEntry, cache);
  },
};

// --- 5. iCIMS adapter ----------------------------------------------------------------------------

const ICIMS_HOSTS = ["icims.com"] as const;
const ICIMS_ADD_RE = /^(?:\+\s*)?add(?:\s+(?:another|more|experience|education|work|entry))?$/i;
const ICIMS_DEL_RE = /^(?:remove|delete)(?:\s+(?:entry|row|this))?$/i;

function icimsSectionId(el: Element): string {
  if (!isSectionContainerTag(el)) return "";
  const attr = el.getAttribute("data-icims-section") ?? "";
  if (attr) return "icims-" + attr;
  const cls = el.getAttribute("class") ?? "";
  if (cls.includes("iCIMS_FieldCollection") && !cls.includes("iCIMS_FieldCollectionEntry")) {
    return el.getAttribute("id") || clean(el.getAttribute("data-section-name")) || "icims-collection";
  }
  const id = el.getAttribute("id") ?? "";
  if (id.startsWith("iCIMS_Section_")) return id;
  return "";
}

function icimsIsEntry(el: Element): boolean {
  if (el.getAttribute("data-icims-entry") !== null) return true;
  const cls = el.getAttribute("class") ?? "";
  if (cls.includes("iCIMS_FieldCollectionEntry") || cls.includes("iCIMS_CollectionRow")) return true;
  const id = el.getAttribute("id") ?? "";
  if (id.startsWith("iCIMS_Entry_")) return true;
  return false;
}

function icimsSectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (icimsSectionId(n)) return n;
  }
  return null;
}

function icimsAddButton(sec: Element): HTMLElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLElement>(BUTTON_SEL))) {
    if (!isButtonLike(b) || icimsSectionGroupOf(b) !== sec) continue;
    const cls = b.getAttribute("class") ?? "";
    const id = b.getAttribute("id") ?? "";
    if (
      b.getAttribute("data-icims-add") !== null ||
      cls.includes("iCIMS_AddButton") ||
      id.includes("AddButton") ||
      ICIMS_ADD_RE.test(lowerText(b))
    ) {
      return b;
    }
  }
  return null;
}

function icimsDeleteButton(entry: HTMLElement): HTMLElement | null {
  for (const b of Array.from(entry.querySelectorAll<HTMLElement>(BUTTON_SEL))) {
    if (!isButtonLike(b)) continue;
    const cls = b.getAttribute("class") ?? "";
    const id = b.getAttribute("id") ?? "";
    const aria = lowerAttr(b, "aria-label");
    if (
      b.getAttribute("data-icims-remove") !== null ||
      b.getAttribute("data-icims-delete") !== null ||
      cls.includes("iCIMS_RemoveButton") ||
      cls.includes("iCIMS_DeleteButton") ||
      id.includes("Remove") ||
      id.includes("Delete") ||
      ICIMS_DEL_RE.test(lowerText(b)) ||
      ICIMS_DEL_RE.test(aria)
    ) {
      return b;
    }
  }
  return null;
}

export const icimsAdapter: SectionAdapter = {
  id: "icims",
  canMutate: true,
  matchesHost: host => matchesDomain(host, ICIMS_HOSTS),
  sectionIdOf: icimsSectionId,
  sectionGroupOf: icimsSectionGroupOf,
  entriesOf(sec: Element): SectionEntry[] {
    const secId = icimsSectionId(sec);
    const out: SectionEntry[] = [];
    for (const el of Array.from(sec.querySelectorAll<HTMLElement>("div, fieldset, li, tr, section, article"))) {
      if (!icimsIsEntry(el) || icimsSectionGroupOf(el.parentElement) !== sec) continue;
      if (out.some(prev => prev.el.contains(el))) continue;
      const { id, n } = entryIdFor(secId, el, out.length + 1);
      out.push({ el, n, id });
    }
    return out;
  },
  sectionName(sec: Element): string {
    return headingOutsideEntries(sec, icimsAdapter.entriesOf(sec)) || humanizeSlug(icimsSectionId(sec));
  },
  addButton: icimsAddButton,
  deleteButton: icimsDeleteButton,
  findSections(root: ParentNode): SectionContainer[] {
    const out: SectionContainer[] = [];
    const seen = new Set<string>();
    for (const el of Array.from(root.querySelectorAll<HTMLElement>("[data-icims-section],[class],[id]"))) {
      const id = icimsSectionId(el);
      if (!id || seen.has(id) || icimsSectionGroupOf(el) !== el || !icimsAddButton(el)) continue;
      seen.add(id);
      out.push({ el, id, name: icimsAdapter.sectionName(el) });
    }
    return out;
  },
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    return defaultPanelOf(icimsAdapter, el, icimsIsEntry, cache);
  },
};

// --- 6. Read-only structural container detector (fallback for unknown portals) -------------------

const STRUCTURAL_ENTRY_TAGS = new Set(["div", "fieldset", "li", "article", "section", "tr", "dd"]);

function normalizeFieldHint(s: string): string {
  return s
    .toLowerCase()
    .replace(/\[\d+\]/g, "[]")
    .replace(/(?:^|[-_.])\d+(?=$|[-_.])/g, "")
    .replace(/[^a-z0-9]+/g, " ")
    .trim();
}

function controlKeysIn(container: Element): Set<string> {
  const keys = new Set<string>();
  const labels = Array.from(container.querySelectorAll("label"));
  const labelFor = new Map<string, string>();
  for (const lb of labels) {
    const f = lb.getAttribute("for");
    const txt = normalizeFieldHint(lb.textContent ?? "");
    if (f && txt.length >= 2) labelFor.set(f, txt);
  }
  for (const c of Array.from(container.querySelectorAll(CONTROL_SEL))) {
    const hints = [
      c.getAttribute("data-label"),
      c.getAttribute("aria-label"),
      c.getAttribute("placeholder"),
      c.getAttribute("id") ? labelFor.get(c.getAttribute("id")!) : undefined,
      c.getAttribute("name"),
    ];
    for (const raw of hints) {
      if (!raw) continue;
      const k = normalizeFieldHint(raw);
      if (k.length >= 2) {
        keys.add(k);
        break;
      }
    }
  }
  return keys;
}

function directChildren(el: Element): HTMLElement[] {
  const kids = (el as unknown as { children?: ArrayLike<HTMLElement> }).children;
  return kids ? Array.from(kids) : [];
}

/** Find the cluster of structurally repeated sibling entry containers containing `cand` inside `parent`. */
function siblingClusterFor(parent: Element, cand: HTMLElement): HTMLElement[] {
  const sameTag = directChildren(parent).filter(
    c => c.localName === cand.localName && STRUCTURAL_ENTRY_TAGS.has(c.localName) && c.querySelectorAll(CONTROL_SEL).length > 0,
  );
  if (sameTag.length < 2) return [];
  const keyMap = new Map<HTMLElement, Set<string>>();
  for (const s of sameTag) keyMap.set(s, controlKeysIn(s));
  const candKeys = keyMap.get(cand);
  if (!candKeys || candKeys.size === 0) return [];
  // Grow the cluster transitively over siblings that share at least one field key.
  const cluster = new Set<HTMLElement>([cand]);
  const pool = new Set<string>(candKeys);
  let grew = true;
  while (grew) {
    grew = false;
    for (const s of sameTag) {
      if (cluster.has(s)) continue;
      const sk = keyMap.get(s)!;
      for (const k of sk) {
        if (pool.has(k)) {
          cluster.add(s);
          for (const nk of sk) pool.add(nk);
          grew = true;
          break;
        }
      }
    }
  }
  if (cluster.size < 2) return [];
  return sameTag.filter(s => cluster.has(s));
}

function structuralSectionName(sec: Element, entries: readonly SectionEntry[]): string {
  return headingOutsideEntries(sec, entries) || clean(sec.getAttribute("aria-label")) || humanizeSlug(sec.getAttribute("id") ?? "");
}

function structuralSectionId(sec: Element, entries: readonly SectionEntry[]): string {
  return sec.getAttribute("id") || sec.getAttribute("data-section") || structuralSectionName(sec, entries) || "structural-section";
}

export const structuralAdapter: SectionAdapter = {
  id: "generic",
  canMutate: false,
  matchesHost: () => true,
  sectionIdOf(sec: Element): string {
    return sec.getAttribute("id") || sec.getAttribute("data-section") || clean(sec.getAttribute("aria-label")) || "";
  },
  sectionName(sec: Element): string {
    return structuralSectionName(sec, structuralAdapter.entriesOf(sec));
  },
  sectionGroupOf(el: Element | null): Element | null {
    const p = structuralAdapter.panelOf(el);
    return p ? p.section : null;
  },
  entriesOf(sec: Element): SectionEntry[] {
    const kids = directChildren(sec).filter(
      c => STRUCTURAL_ENTRY_TAGS.has(c.localName) && c.querySelectorAll(CONTROL_SEL).length > 0,
    );
    for (const kid of kids) {
      const cluster = siblingClusterFor(sec, kid);
      if (cluster.length >= 2) {
        const secId = structuralAdapter.sectionIdOf(sec) || "structural";
        return cluster.map((el, idx) => {
          const { id, n } = entryIdFor(secId, el, idx + 1);
          return { el, n, id };
        });
      }
    }
    return [];
  },
  addButton: () => null,
  deleteButton: () => null,
  findSections(): SectionContainer[] {
    return []; // read-only fallback never initiates Add/Delete section expansion
  },
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    for (let cand: Element | null = el?.parentElement ?? null; cand; cand = cand.parentElement) {
      if (!STRUCTURAL_ENTRY_TAGS.has(cand.localName)) continue;
      const parent = cand.parentElement;
      if (!parent) continue;
      let list = cache.get(parent);
      if (!list) {
        const cluster = siblingClusterFor(parent, cand as HTMLElement);
        if (cluster.length >= 2) {
          const secId = structuralAdapter.sectionIdOf(parent) || "structural";
          list = cluster.map((node, idx) => {
            const { id, n } = entryIdFor(secId, node, idx + 1);
            return { el: node, n, id };
          });
          cache.set(parent, list);
        }
      }
      if (!list) continue;
      const i = list.findIndex(e => e.el === cand);
      if (i >= 0) {
        return {
          entry: cand,
          section: parent,
          sectionId: structuralSectionId(parent, list),
          sectionName: structuralSectionName(parent, list),
          ordinal: i + 1,
        };
      }
    }
    return null;
  },
};

// --- Registry ------------------------------------------------------------------------------------

/** Verified portal adapters permitted to locate and click Add/Delete controls. */
export const VERIFIED_ADAPTERS: readonly SectionAdapter[] = [
  workdayAdapter,
  greenhouseAdapter,
  ashbyAdapter,
  smartRecruitersAdapter,
  icimsAdapter,
];

/** The active section adapter for `host`: a verified portal adapter if matched, else the read-only structural fallback. */
export function adapterForHost(host: string): SectionAdapter {
  for (const a of VERIFIED_ADAPTERS) {
    if (a.matchesHost(host)) return a;
  }
  return structuralAdapter;
}

/**
 * Resolve the repeating-section panel for `el` during form extraction. When `adapter` is omitted,
 * checks verified portal DOM markers first (Workday, Greenhouse, Ashby, SmartRecruiters, iCIMS),
 * then falls back to the read-only structural container detector for unknown portals.
 */
export function detectPanel(
  el: Element | null,
  cache: Map<Element, SectionEntry[]> = new Map(),
  adapter?: SectionAdapter,
): SectionPanel | null {
  if (!el) return null;
  if (adapter) return adapter.panelOf(el, cache);
  for (const a of VERIFIED_ADAPTERS) {
    const p = a.panelOf(el, cache);
    if (p) return p;
  }
  return structuralAdapter.panelOf(el, cache);
}
