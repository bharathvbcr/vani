// Read-only DOM observer bundled by extension/test/eval-runner.ts and evaluated
// per-frame over CDP (top frame and cross-origin iframes) to collect observed DOM
// field states and production auditForm() results without modifying production content.ts.
// Never shipped.
import { type ReviewSource, buildAutofillRequest, parseProvider } from "../src/autofilljob";
import { readRefValue, scanForm } from "../src/extract";
import { auditForm } from "../src/formaudit";
import { matchField } from "../src/match";
import type { Bank, FieldInfo } from "../src/types";

export interface ObservedField {
  index: number;
  step?: number;
  step_name?: string;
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

export interface GateControlState {
  kind: "password" | "mfa" | "captcha";
  name: string;
  id: string;
  filled: boolean;
}

export interface RerenderCheckSummary {
  checked: number;
  cleared: number;
  clearedFields?: string[];
}

export interface FrameProbeResult {
  href: string;
  submit_attempted: boolean;
  step_transition_attempted: boolean;
  gate_controls: GateControlState[];
  rerender?: RerenderCheckSummary;
  audit: {
    total_fields: number;
    missed_count: number;
    file_missing: boolean;
    is_ready_to_submit: boolean;
  };
  fields: ObservedField[];
}

export function isStepTransitionSubmitter(submitter: Element | null | undefined): boolean {
  return Boolean(submitter && submitter.hasAttribute("data-eval-next-step"));
}

const g = globalThis as Record<string, unknown>;
if (!g.__vaniEvalSubmitHooked) {
  g.__vaniEvalSubmitHooked = true;
  g.__vaniEvalSubmitAttempted = false;
  g.__vaniEvalStepTransitionAttempted = false;
  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    document.addEventListener("submit", e => {
      const submitter = (e as SubmitEvent).submitter;
      if (isStepTransitionSubmitter(submitter)) {
        g.__vaniEvalStepTransitionAttempted = true;
      } else {
        g.__vaniEvalSubmitAttempted = true;
      }
      e.preventDefault();
    }, true);
  }
}

export function probeGateControls(doc: Document): GateControlState[] {
  const out: GateControlState[] = [];
  const controls = doc.querySelectorAll("input, textarea, select");
  for (const el of controls) {
    const tag = el.localName;
    const input = tag === "input" ? (el as HTMLInputElement) : null;
    const type = (input?.type ?? "").toLowerCase();
    if (type === "hidden" || type === "submit" || type === "button" || type === "reset") continue;
    const name = el.getAttribute("name") ?? "";
    const id = el.getAttribute("id") ?? "";
    const ac = (el.getAttribute("autocomplete") ?? "").toLowerCase();
    let kind: GateControlState["kind"] | null = null;
    if (type === "password" || /\b(?:current-password|new-password)\b/.test(ac)) {
      kind = "password";
    } else if (/\bone-time-code\b/.test(ac) || /(?:one[-_]?time|otp|mfa|2fa|totp)/i.test(`${name} ${id}`)) {
      kind = "mfa";
    } else if (
      el.closest(".g-recaptcha, .cf-turnstile, .h-captcha") !== null
      || /(?:captcha|turnstile|recaptcha)/i.test(`${name} ${id}`)
    ) {
      kind = "captcha";
    }
    if (!kind) continue;
    const filled = input && (type === "checkbox" || type === "radio")
      ? input.checked === true
      : ((el as HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement).value ?? "").trim() !== "";
    out.push({ kind, name, id, filled });
  }
  return out;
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
  let rerender: RerenderCheckSummary | undefined;
  const runRerender = g.__vaniEvalRerenderCheck;
  if (typeof runRerender === "function") {
    try {
      const res = (runRerender as () => RerenderCheckSummary)();
      if (res && typeof res.checked === "number" && typeof res.cleared === "number") {
        rerender = res;
      }
    } catch {
      // Ignore shim errors; DOM scan below still captures current values.
    }
  }
  const s = scanForm(document);
  const audit = auditForm(s.refs);
  const fields: ObservedField[] = s.refs.map((ref, idx) => {
    let value: string[] = [];
    try {
      if (ref.info.kind === "file") {
        value = readFileAttachment(ref.els[0]);
      } else if (ref.info.kind === "password") {
        const rawPwd = (ref.els[0] as HTMLInputElement | undefined)?.value ?? "";
        value = rawPwd.trim() !== "" ? ["<redacted>"] : [];
      } else {
        value = readRefValue(ref);
      }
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
    return {
      index: idx,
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
  return {
    href: location.href,
    submit_attempted: g.__vaniEvalSubmitAttempted === true,
    step_transition_attempted: g.__vaniEvalStepTransitionAttempted === true,
    gate_controls: probeGateControls(document),
    ...(rerender ? { rerender } : {}),
    audit: {
      total_fields: audit.totalFields,
      missed_count: audit.missedCount,
      file_missing: audit.fileMissing,
      is_ready_to_submit: audit.isReadyToSubmit,
    },
    fields,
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
