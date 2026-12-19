// Per-ATS repeating-section adapters for Workday, Greenhouse, Lever, Ashby, iCIMS, SuccessFactors, and SmartRecruiters.
import { type ClassifiedHost, classifyHost } from "./jobsites";

export const MAX_SECTION_NAME = 40;
export const GROUP = "[role=group][aria-labelledby]";
const HEADING_SEL = "legend,h2,h3,h4,h5,h6";

export interface SectionInfo {
  el: HTMLElement;
  id: string;
  name: string;
}

export interface SectionEntry {
  el: HTMLElement;
  n: number;
  id: string;
}

export interface SectionPanel {
  entry: Element;
  section: Element;
  ordinal: number;
  name: string;
  sectionId: string;
}

export interface SectionAdapter {
  readonly host: ClassifiedHost;
  readonly canDelete: boolean;
  findSections(root: ParentNode): SectionInfo[];
  entriesOf(sec: Element): SectionEntry[];
  addButton(sec: Element): HTMLButtonElement | null;
  deleteButton(entry: HTMLElement): HTMLButtonElement | null;
  panelOf(el: Element | null, cache?: Map<Element, SectionEntry[]>): SectionPanel | null;
}

export const cleanHeading = (s: string | null | undefined, max = MAX_SECTION_NAME): string =>
  (s ?? "").replace(/\s+/g, " ").trim().replace(/\s*\*+$/, "").trim().slice(0, max).trim();

const buttonText = (b: Element): string => (b.textContent ?? "").replace(/\s+/g, " ").trim().toLowerCase();

export function byId(scope: Element, id: string): HTMLElement | null {
  if (!id) return null;
  for (const e of Array.from(scope.querySelectorAll<HTMLElement>("[id]"))) if (e.getAttribute("id") === id) return e;
  return null;
}

export function labelledByText(el: Element, scope: Element): string {
  const raw = el.getAttribute("aria-labelledby");
  if (!raw) return "";
  let root: Element = scope;
  while (root.parentElement) root = root.parentElement;
  const parts: string[] = [];
  for (const id of raw.trim().split(/\s+/)) {
    const t = cleanHeading((byId(scope, id) ?? byId(root, id))?.textContent, 120);
    if (t) parts.push(t);
  }
  return cleanHeading(parts.join(" "));
}

function sectionHeading(sec: Element, entrySel: string): string {
  const lbl = labelledByText(sec, sec) || cleanHeading(sec.getAttribute("aria-label"));
  if (lbl) return lbl;
  for (const h of Array.from(sec.querySelectorAll(HEADING_SEL))) {
    let inEntry = false;
    for (let c: Element | null = h; c && c !== sec; c = c.parentElement) if (c.matches(entrySel)) { inEntry = true; break; }
    if (!inEntry) { const t = cleanHeading(h.textContent); if (t) return t; }
  }
  return "";
}

export const sectionIdOf = (g: Element): string => {
  const id = g.getAttribute("aria-labelledby") ?? "";
  return id.endsWith("-section") ? id : "";
};

export function sectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) if (n.matches(GROUP) && sectionIdOf(n)) return n;
  return null;
}

const wdName = (sec: Element): string => {
  const id = sectionIdOf(sec);
  return cleanHeading(byId(sec, id)?.textContent) || id.replace(/-section$/, "").replace(/-+/g, " ").slice(0, MAX_SECTION_NAME).trim();
};

const wdEntries = (sec: Element): SectionEntry[] => {
  const out: SectionEntry[] = [];
  for (const g of Array.from(sec.querySelectorAll<HTMLElement>(GROUP))) {
    const m = /-(\d+)-panel$/.exec(g.getAttribute("aria-labelledby") ?? "");
    if (m && sectionGroupOf(g) === sec) out.push({ el: g, n: Number(m[1]), id: g.getAttribute("aria-labelledby") ?? "" });
  }
  return out;
};

const wdAdd = (sec: Element): HTMLButtonElement | null => {
  for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>("button"))) {
    if (b.getAttribute("data-automation-id") === "add-button" && sectionGroupOf(b) === sec) return b;
  }
  return null;
};

const wdDel = (entry: HTMLElement): HTMLButtonElement | null => {
  const row = byId(entry, entry.getAttribute("aria-labelledby") ?? "")?.parentElement;
  if (!row) return null;
  for (const b of Array.from(row.querySelectorAll<HTMLButtonElement>("button"))) if (buttonText(b) === "delete") return b;
  return null;
};

export const workdayAdapter: SectionAdapter = {
  host: "workday",
  canDelete: true,
  findSections(root: ParentNode): SectionInfo[] {
    const out: SectionInfo[] = [];
    const seen = new Set<string>();
    for (const g of Array.from(root.querySelectorAll<HTMLElement>(GROUP))) {
      const id = sectionIdOf(g);
      if (!id || seen.has(id) || sectionGroupOf(g) !== g || !wdAdd(g)) continue;
      seen.add(id);
      out.push({ el: g, id, name: cleanHeading(byId(g, id)?.textContent) });
    }
    return out;
  },
  entriesOf: wdEntries,
  addButton: wdAdd,
  deleteButton: wdDel,
  panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
    for (let n: Element | null = el; n; n = n.parentElement) {
      if (!n.matches(GROUP) || !/-\d+-panel$/.test(n.getAttribute("aria-labelledby") ?? "")) continue;
      const section = sectionGroupOf(n.parentElement);
      if (!section) return null;
      let list = cache.get(section);
      if (!list) cache.set(section, list = wdEntries(section));
      const i = list.findIndex(e => e.el === n);
      return i < 0 ? null : { entry: n, section, ordinal: i + 1, name: wdName(section), sectionId: sectionIdOf(section) };
    }
    return null;
  },
};

const ID_ATTRS = ["id", "data-qa", "data-test", "data-ashby-repeatable-section", "data-icims-section", "data-sf-section", "aria-labelledby"] as const;
const ENTRY_ATTRS = ["id", "data-entry-id", "data-panel-id", "aria-labelledby"] as const;

function secIdOf(sec: Element, name: string, idx: number): string {
  for (const a of ID_ATTRS) { const v = (sec.getAttribute(a) ?? "").trim(); if (v) return v; }
  const slug = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
  return slug ? `${slug}-sec` : `section-${idx + 1}`;
}

function entryIdOf(entry: Element, secId: string, idx: number): { id: string; n: number } {
  for (const a of ENTRY_ATTRS) {
    const v = (entry.getAttribute(a) ?? "").trim();
    if (v) { const m = /(\d+)(?!.*\d)/.exec(v); return { id: v, n: m ? Number(m[1]) : idx + 1 }; }
  }
  return { id: `${secId}:entry:${idx + 1}`, n: idx + 1 };
}

function makeAdapter(host: ClassifiedHost, secSel: string, entrySel: string, addSel: string, delSel: string, canDelete = true): SectionAdapter {
  const nearest = (el: Element | null, sel: string): Element | null => {
    for (let n: Element | null = el; n; n = n.parentElement) if (n.matches(sel)) return n;
    return null;
  };
  const addButton = (sec: Element): HTMLButtonElement | null => {
    for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>(addSel))) if (nearest(b, secSel) === sec) return b;
    return null;
  };
  const deleteButton = (entry: HTMLElement): HTMLButtonElement | null => {
    if (!canDelete) return null;
    for (const b of Array.from(entry.querySelectorAll<HTMLButtonElement>(delSel))) if (nearest(b, entrySel) === entry) return b;
    return null;
  };
  const entriesOf = (sec: Element): SectionEntry[] => {
    const sid = secIdOf(sec, sectionHeading(sec, entrySel), 0);
    const out: SectionEntry[] = [];
    for (const e of Array.from(sec.querySelectorAll<HTMLElement>(entrySel))) {
      if (e !== sec && nearest(e.parentElement, secSel) === sec) out.push({ el: e, ...entryIdOf(e, sid, out.length) });
    }
    return out;
  };
  return {
    host,
    canDelete,
    findSections(root: ParentNode): SectionInfo[] {
      const out: SectionInfo[] = [];
      const seen = new Set<string>();
      const nodes = Array.from(root.querySelectorAll<HTMLElement>(secSel));
      for (let i = 0; i < nodes.length; i++) {
        const s = nodes[i]!;
        if (!addButton(s)) continue;
        const name = sectionHeading(s, entrySel);
        const id = secIdOf(s, name, i);
        if (!seen.has(id)) { seen.add(id); out.push({ el: s, id, name }); }
      }
      return out;
    },
    entriesOf,
    addButton,
    deleteButton,
    panelOf(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
      for (let n: Element | null = el; n; n = n.parentElement) {
        if (!n.matches(entrySel)) continue;
        const section = nearest(n.parentElement, secSel);
        if (!section) return null;
        let list = cache.get(section);
        if (!list) cache.set(section, list = entriesOf(section));
        const i = list.findIndex(e => e.el === n);
        if (i < 0) return null;
        const name = sectionHeading(section, entrySel);
        return { entry: n, section, ordinal: i + 1, name, sectionId: secIdOf(section, name, 0) };
      }
      return null;
    },
  };
}

export const greenhouseAdapter = makeAdapter(
  "greenhouse",
  ".education--container,.employment--container,[data-qa=education-section],[data-qa=employment-section]",
  ".education--form,.employment--form,[data-qa=education-entry],[data-qa=employment-entry]",
  "button.add-another-button,button[data-qa=add-another],button[data-qa=add-education],button[data-qa=add-employment]",
  "button.remove-education,button.remove-employment,button[data-qa=remove-education],button[data-qa=remove-employment],button[data-qa=remove-entry]",
);
export const leverAdapter = makeAdapter(
  "lever",
  ".lever-repeatable-section,[data-qa=repeatable-section],[data-qa=work-experience-section],[data-qa=education-section]",
  ".lever-repeatable-entry,[data-qa=repeatable-entry],[data-qa=work-experience-entry],[data-qa=education-entry]",
  "button.lever-add-entry,button[data-qa=add-entry],button[data-qa=add-another-entry]",
  "button.lever-remove-entry,button[data-qa=remove-entry],button[data-qa=delete-entry]",
);
export const ashbyAdapter = makeAdapter(
  "ashby",
  "[data-ashby-repeatable-section],.ashby-application-form-repeatable-section",
  "[data-ashby-repeatable-entry],.ashby-application-form-repeatable-entry",
  "button[data-ashby-add-entry],button.ashby-application-form-add-entry-button",
  "button[data-ashby-remove-entry],button.ashby-application-form-remove-entry-button",
);
export const icimsAdapter = makeAdapter(
  "icims",
  ".iCIMS_RepeatableSection,[data-icims-section]",
  ".iCIMS_RepeatableEntry,[data-icims-entry]",
  "button.iCIMS_AddMoreButton,button[data-icims-add]",
  "button.iCIMS_RemoveButton,button[data-icims-remove]",
);
export const successfactorsAdapter = makeAdapter(
  "successfactors",
  ".rcmBackgroundSection,[data-sf-section]",
  ".rcmBackgroundEntry,[data-sf-entry]",
  "button.rcmAddBackgroundButton,button[data-sf-add]",
  "button.rcmDeleteBackgroundButton,button[data-sf-delete]",
);
export const smartrecruitersAdapter = makeAdapter(
  "smartrecruiters",
  "[data-test=experience-section],[data-test=education-section],[data-test=repeatable-section],.sr-repeatable-section",
  "[data-test=experience-entry],[data-test=education-entry],[data-test=repeatable-entry],.sr-repeatable-entry",
  "button[data-test=add-experience],button[data-test=add-education],button[data-test=add-entry],button.sr-add-entry",
  "button[data-test=delete-experience],button[data-test=delete-education],button[data-test=delete-entry],button.sr-delete-entry",
);

export const SECTION_ADAPTERS: Readonly<Partial<Record<ClassifiedHost, SectionAdapter>>> = {
  workday: workdayAdapter,
  greenhouse: greenhouseAdapter,
  lever: leverAdapter,
  ashby: ashbyAdapter,
  icims: icimsAdapter,
  successfactors: successfactorsAdapter,
  smartrecruiters: smartrecruitersAdapter,
};

const ALL_ADAPTERS: readonly SectionAdapter[] = [
  workdayAdapter,
  greenhouseAdapter,
  leverAdapter,
  ashbyAdapter,
  icimsAdapter,
  successfactorsAdapter,
  smartrecruitersAdapter,
];

export function adapterForHost(host: string): SectionAdapter | null {
  const kind = classifyHost(host);
  return kind ? SECTION_ADAPTERS[kind] ?? null : null;
}

export function panelOfAny(el: Element | null, cache: Map<Element, SectionEntry[]> = new Map()): SectionPanel | null {
  if (!el) return null;
  for (const a of ALL_ADAPTERS) { const p = a.panelOf(el, cache); if (p) return p; }
  return null;
}
