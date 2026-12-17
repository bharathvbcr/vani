// Read-only DOM observer bundled by extension/test/eval-runner.ts and evaluated
// per-frame over CDP (top frame and cross-origin iframes) to collect observed DOM
// field states and production auditForm() results without modifying production content.ts.
// Never shipped.
import { type ReviewSource, buildAutofillRequest, parseProvider } from "../src/autofilljob";
import { readRefValue, scanForm } from "../src/extract";
import { auditForm } from "../src/formaudit";
import { matchField } from "../src/match";
import { GROUP, entriesOf, sectionGroupOf, sectionIdOf } from "../src/wdsections";
import type { Bank, FieldInfo } from "../src/types";

export interface ObservedField {
  index: number;
  step?: number;
  step_name?: string;
  section?: string;
  entry?: number;
  wire_id?: string;
  label: string;
  name: string;
  kind: FieldInfo["kind"];
  required: boolean;
  options: string[];
  value: string[];
  filled: boolean;
  fill_state: "confident" | "review" | "none" | "typed";
  via?: string;
  key?: string;
  reason?: string;
}

export interface FrameProbeResult {
  href: string;
  submit_attempted: boolean;
  audit: {
    total_fields: number;
    missed_count: number;
    file_missing: boolean;
    is_ready_to_submit: boolean;
  };
  fields: ObservedField[];
  repeater_panels?: Record<string, number>;
}

const g = globalThis as Record<string, unknown>;
if (!g.__vaniEvalSubmitHooked) {
  g.__vaniEvalSubmitHooked = true;
  g.__vaniEvalSubmitAttempted = false;
  document.addEventListener("submit", e => {
    g.__vaniEvalSubmitAttempted = true;
    e.preventDefault();
  }, true);
}

function readFileAttachment(el: Element | undefined): string[] {
  if (!el || el.localName !== "input") return [];
  const input = el as HTMLInputElement;
  if (input.type !== "file") return [];
  if (input.files && input.files.length > 0 && input.files[0]?.name) {
    return [input.files[0].name];
  }
  const direct = input.getAttribute("data-eval-uploaded-file")?.trim();
  if (direct) return [direct];
  const wdGroup = input.closest('[data-automation-id="attachments-FileUpload"]')?.closest('[role="group"]')
    ?? input.closest('[data-automation-id="attachments-FileUpload"]');
  if (wdGroup) {
    const item = wdGroup.querySelector('[data-automation-id="file-upload-item"] span, [data-automation-id="file-upload-item"]');
    const name = item?.textContent?.trim();
    if (name) return [name];
  }
  const dropParent = input.parentElement;
  const scopedName = dropParent?.getAttribute("data-eval-uploaded-file")?.trim();
  if (scopedName) return [scopedName];
  return [];
}

function probeFrame(): FrameProbeResult {
  const s = scanForm(document);
  const audit = auditForm(s.refs);
  const fields: ObservedField[] = s.refs.map((ref, idx) => {
    let value: string[] = [];
    try {
      value = ref.info.kind === "file" ? readFileAttachment(ref.els[0]) : readRefValue(ref);
    } catch {
      value = [...ref.info.value];
    }
    const el = ref.els[0];
    const fillAttr = el?.getAttribute("data-vani-fill") ?? "";
    const answerOf = el?.getAttribute("data-vani-answer-of") ?? "";
    const aiAttr = el?.getAttribute("data-vani-ai") ?? "";
    const nonEmpty = value.some(v => v.trim() !== "");
    const fillState: ObservedField["fill_state"] =
      (aiAttr !== "" || answerOf !== "" || fillAttr === "review")
        ? "review"
        : fillAttr === "confident"
          ? "confident"
          : nonEmpty
            ? "typed"
            : "none";
    const section = ref.entry?.section ? ref.entry.section.replace(/-section$/, "") : undefined;
    const entry = ref.entry && ref.entry.n > 0 ? ref.entry.n : undefined;
    return {
      index: idx,
      ...(section ? { section } : {}),
      ...(entry !== undefined ? { entry } : {}),
      label: ref.info.label,
      name: ref.info.name,
      kind: ref.info.kind,
      required: ref.info.required,
      options: [...ref.info.options],
      value: [...value],
      filled: nonEmpty,
      fill_state: fillState,
    };
  });
  const repeaterPanels: Record<string, number> = {};
  for (const group of Array.from(document.querySelectorAll<HTMLElement>(GROUP))) {
    const id = sectionIdOf(group);
    if (!id || sectionGroupOf(group) !== group) continue;
    const slug = id.replace(/-section$/, "");
    if (!(slug in repeaterPanels)) {
      repeaterPanels[slug] = entriesOf(group).length;
    }
  }
  return {
    href: location.href,
    submit_attempted: g.__vaniEvalSubmitAttempted === true,
    audit: {
      total_fields: audit.totalFields,
      missed_count: audit.missedCount,
      file_missing: audit.fileMissing,
      is_ready_to_submit: audit.isReadyToSubmit,
    },
    fields,
    ...(Object.keys(repeaterPanels).length > 0 ? { repeater_panels: repeaterPanels } : {}),
  };
}

g.__vaniEvalProbe = probeFrame;
g.__vaniEvalBuildRequest = (bank: Bank) => {
  const s = scanForm(document);
  const sources: ReviewSource[] = s.refs.map(ref => {
    let value: string[] = [];
    try {
      value = readRefValue(ref);
    } catch {
      value = [...ref.info.value];
    }
    const el = ref.els[0];
    const fillAttr = el?.getAttribute("data-vani-fill") ?? "";
    const fillKey = el?.getAttribute("data-vani-key") ?? "";
    const match = matchField(ref.info, bank, location.hostname, Date.now(), location.href);
    const filledBy: ReviewSource["filledBy"] = fillAttr === "confident" || fillAttr === "review"
      ? { key: fillKey || match?.answer.key || "", review: fillAttr === "review" }
      : undefined;
    return {
      info: ref.info,
      value,
      filledBy,
      match,
    };
  });
  const made = buildAutofillRequest(sources, {
    provider: parseProvider(undefined),
    job: { title: document.title, company: "", description: "", location: "" },
    href: location.href,
    bank,
    pageKey: location.href,
    contacts: {},
  });
  if (!made.ok) return { ok: false, error: made.error };
  return { ok: true, request: made.built.request };
};
