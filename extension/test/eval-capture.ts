// The eval harness's capture step and declarative widget-descriptor helpers, kept out of
// eval-page.ts (which runs only inside the browser bundle) so unit tests and the sanitization
// CLI can share them without committing executable scripts into HTML fixtures.
import type { ReviewSource } from "../src/autofilljob";
import type { FieldInfo } from "../src/types";

export const WIDGET_DESCRIPTOR_ATTR = "data-eval-widget";

export type EvalWidgetKind =
  | "combobox"
  | "prompt"
  | "listbox"
  | "radiogroup"
  | "split-date"
  | "repeater"
  | "dropzone";

export interface EvalPromptOption {
  label: string;
  kind?: "leaf" | "category";
}

export interface EvalRepeaterField {
  name: string;
  label: string;
  tag?: "input" | "textarea" | "checkbox" | "split-date" | "listbox" | "prompt";
  type?: string;
  required?: boolean;
  month?: boolean;
  options?: string[];
  catalog?: EvalPromptOption[];
  multi?: boolean;
}

export interface EvalWidgetDescriptor {
  kind: EvalWidgetKind;
  /** Option labels for combobox or listbox widgets. */
  options?: string[];
  /** Catalog entries for Workday prompt widgets (leaf or category). */
  catalog?: EvalPromptOption[];
  /** Whether a combobox or prompt allows selecting multiple items. */
  multi?: boolean;
  /** Target listbox element ID if already present in the DOM. */
  listboxId?: string;
  /** Upload dropzone preview style ("workday" renders file-upload-item, "preview" renders .file-preview). */
  previewMode?: "workday" | "preview" | "lever";
  /** Whether the dropzone clears input.value after rendering confirmation (Workday/Ashby behavior). */
  clearInput?: boolean;
  /** Marks a resume-parser dropzone ("Autofill from resume") that must never be attached to. */
  isParser?: boolean;
  /** Workday repeater metadata. */
  sectionSlug?: string;
  sectionName?: string;
  entryPrefix?: string;
  fields?: EvalRepeaterField[];
}

export interface MultiStepCaptureInput {
  step: number;
  name: string;
  file: string;
}

const DEFAULT_COUNTRIES = [
  "United States",
  "Canada",
  "United Kingdom",
  "Germany",
  "India",
  "Australia",
];

function escapeAttrJson(raw: string): string {
  return raw
    .replaceAll("&", "&amp;")
    .replaceAll("'", "&#39;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

function unescapeAttrJson(raw: string): string {
  return raw
    .replaceAll("&lt;", "<")
    .replaceAll("&gt;", ">")
    .replaceAll("&#39;", "'")
    .replaceAll("&quot;", '"')
    .replaceAll("&amp;", "&");
}

/** Serialize a declarative widget descriptor for placement inside a single-quoted HTML attribute. */
export function formatWidgetDescriptor(desc: EvalWidgetDescriptor): string {
  return escapeAttrJson(JSON.stringify(desc));
}

/** Parse a `data-eval-widget` attribute value back into an EvalWidgetDescriptor, or null if malformed. */
export function parseWidgetDescriptor(raw: string | null | undefined): EvalWidgetDescriptor | null {
  if (!raw || !raw.trim()) return null;
  try {
    const parsed = JSON.parse(unescapeAttrJson(raw)) as Partial<EvalWidgetDescriptor>;
    if (!parsed || typeof parsed.kind !== "string") return null;
    return parsed as EvalWidgetDescriptor;
  } catch {
    return null;
  }
}

function readAttr(tag: string, name: string): string {
  const re = new RegExp(`\\b${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)'|([^\\s>]+))`, "i");
  const m = re.exec(tag);
  return (m?.[1] ?? m?.[2] ?? m?.[3] ?? "").trim();
}

function hasWidgetAttr(tag: string): boolean {
  return /\bdata-eval-widget\s*=/i.test(tag);
}

function injectAttr(tag: string, desc: EvalWidgetDescriptor): string {
  const attr = ` ${WIDGET_DESCRIPTOR_ATTR}='${formatWidgetDescriptor(desc)}'`;
  if (tag.endsWith("/>")) return `${tag.slice(0, -2)}${attr}/>`;
  return `${tag.slice(0, -1)}${attr}>`;
}

export interface AnnotateWidgetsResult {
  html: string;
  annotated: number;
}

/**
 * Detect interactive ATS widgets in sanitized HTML and attach declarative `data-eval-widget`
 * descriptors so `eval-runner.ts` can hydrate them generically without portal-specific selectors
 * or committed `<script>` tags. Existing `data-eval-widget` attributes are preserved verbatim.
 */
export function annotateEvalWidgets(html: string): AnnotateWidgetsResult {
  let annotated = 0;
  let out = html;

  // 1. ARIA radiogroups.
  out = out.replace(/<[a-z0-9-]+\b[^>]*\brole\s*=\s*(?:"radiogroup"|'radiogroup'|radiogroup)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    annotated++;
    return injectAttr(tag, { kind: "radiogroup" });
  });

  // 2. ARIA combobox inputs (React-Select, Ashby, LinkedIn, Indeed).
  out = out.replace(/<input\b[^>]*\brole\s*=\s*(?:"combobox"|'combobox'|combobox)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    const id = readAttr(tag, "id");
    const name = readAttr(tag, "name");
    const ariaControls = readAttr(tag, "aria-controls");
    const ariaLabel = readAttr(tag, "aria-label");
    const hint = `${id} ${name} ${ariaLabel}`.toLowerCase();
    const isMulti = hint.includes("skill") || hint.includes("multi");
    const options = hint.includes("country")
      ? [...DEFAULT_COUNTRIES]
      : isMulti
        ? ["Go", "TypeScript", "Rust", "SQL", "Python"]
        : ["Yes", "No"];
    const desc: EvalWidgetDescriptor = {
      kind: "combobox",
      ...(isMulti ? { multi: true } : {}),
      options,
      ...(ariaControls ? { listboxId: ariaControls } : {}),
    };
    annotated++;
    return injectAttr(tag, desc);
  });

  // 3. Workday prompt containers (`data-uxi-widget-type="multiselect"`).
  out = out.replace(/<div\b[^>]*\bdata-uxi-widget-type\s*=\s*(?:"multiselect"|'multiselect'|multiselect)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    const id = readAttr(tag, "id").toLowerCase();
    const wd = readAttr(tag, "data-wd").toLowerCase();
    const hint = `${id} ${wd}`;
    const isMulti = hint.includes("skill");
    const catalog: EvalPromptOption[] = isMulti
      ? [
          { label: "Go", kind: "leaf" },
          { label: "TypeScript", kind: "leaf" },
          { label: "Rust", kind: "leaf" },
          { label: "SQL", kind: "leaf" },
        ]
      : hint.includes("study") || hint.includes("major")
        ? [
            { label: "Computer Science", kind: "leaf" },
            { label: "Software Engineering", kind: "leaf" },
            { label: "Mathematics", kind: "leaf" },
          ]
        : [
            { label: "Company Website", kind: "leaf" },
            { label: "Job Board", kind: "leaf" },
            { label: "Social Media", kind: "category" },
          ];
    annotated++;
    return injectAttr(tag, { kind: "prompt", multi: isMulti, catalog });
  });

  // 4. Workday/custom listbox buttons (`button[aria-haspopup="listbox"]`).
  out = out.replace(/<button\b[^>]*\baria-haspopup\s*=\s*(?:"listbox"|'listbox'|listbox)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    const hint = `${readAttr(tag, "id")} ${readAttr(tag, "aria-label")} ${readAttr(tag, "data-automation-id")}`.toLowerCase();
    const options = hint.includes("country")
      ? [...DEFAULT_COUNTRIES]
      : hint.includes("degree") || hint.includes("credential") || hint.includes("education")
        ? ["High School", "Bachelor's Degree", "Master's Degree", "Doctorate"]
        : ["Yes", "No"];
    annotated++;
    return injectAttr(tag, { kind: "listbox", options });
  });

  // 5. Workday split-date wrappers (`data-automation-id="dateInputWrapper"`).
  out = out.replace(/<div\b[^>]*\bdata-automation-id\s*=\s*(?:"dateInputWrapper"|'dateInputWrapper'|dateInputWrapper)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    annotated++;
    return injectAttr(tag, { kind: "split-date" });
  });

  // 6. Workday repeater add buttons (`button[data-automation-id="add-button"]`).
  out = out.replace(/<button\b[^>]*\bdata-automation-id\s*=\s*(?:"add-button"|'add-button'|add-button)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    annotated++;
    return injectAttr(tag, {
      kind: "repeater",
      sectionSlug: "Work-Experience",
      sectionName: "Work Experience",
      entryPrefix: "workExperience",
      fields: [
        { name: "jobTitle", label: "Job Title*", tag: "input", type: "text", required: true },
        { name: "companyName", label: "Company*", tag: "input", type: "text", required: true },
        { name: "startDate", label: "From*", tag: "split-date", month: true, required: true },
      ],
    });
  });

  // 7. File upload inputs (`<input type="file">`).
  out = out.replace(/<input\b[^>]*\btype\s*=\s*(?:"file"|'file'|file)[^>]*>/gi, tag => {
    if (hasWidgetAttr(tag)) return tag;
    const id = readAttr(tag, "id").toLowerCase();
    const name = readAttr(tag, "name").toLowerCase();
    const autoId = readAttr(tag, "data-automation-id").toLowerCase();
    const cls = readAttr(tag, "class").toLowerCase();
    const hint = `${id} ${name} ${autoId} ${cls}`;
    const isParser = /\b(?:autofill|prefill|parse|parser|import)\b/.test(hint);
    const isWorkday = autoId === "file-upload-input-ref";
    const isLever = cls.includes("application-file-input");
    const desc: EvalWidgetDescriptor = {
      kind: "dropzone",
      previewMode: isWorkday ? "workday" : isLever ? "lever" : "preview",
      clearInput: isWorkday,
      ...(isParser ? { isParser: true } : {}),
    };
    annotated++;
    return injectAttr(tag, desc);
  });

  return { html: out, annotated };
}

/** Merge a newly captured step into an existing multi-step fixture list in ascending step order. */
export function upsertManifestSteps(
  existing: readonly MultiStepCaptureInput[] | undefined,
  next: MultiStepCaptureInput,
): MultiStepCaptureInput[] {
  const byStep = new Map<number, MultiStepCaptureInput>();
  for (const s of existing ?? []) byStep.set(s.step, { ...s });
  byStep.set(next.step, { ...next });
  return [...byStep.values()].sort((a, b) => a.step - b.step);
}

/**
 * The fields a step's capture saves before the next step: each filled field as the page holds it. A value still exactly what
 * Fill wrote carries filledBy, as the extension's own capture does (tracker.ts), so mergeCapture treats it as Vani's fill coming
 * back (no use, wording or signature learned), not as the person answering.
 */
export function capturedFields(sources: readonly ReviewSource[]): FieldInfo[] {
  return sources
    .filter(src => src.value.some(v => v.trim() !== ""))
    .map(src => ({ ...src.info, value: [...src.value], ...(src.filledBy ? { filledBy: { ...src.filledBy } } : {}) }));
}
