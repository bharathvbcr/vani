#!/usr/bin/env bun
// Unified unpacked-extension CDP evaluation harness.
//
// Loads the real built dist-chrome extension (with live-bg.ts loopback test hooks and
// key + nativeMessaging stripped) into headless Chromium over --remote-debugging-pipe
// with --enable-unsafe-extension-debugging, --site-per-process, and --host-resolver-rules.
//
// Executes all three production stages across every portal in extension/test/fixtures/manifest.json
// (serving Greenhouse, iCIMS, and SuccessFactors inside cross-origin HTTPS iframes):
//   Stage 1: real extension Fill (deterministic, embeddings disabled)
//   Stage 2: real extension Fill (embeddings enabled via loopback /similar)
//   Stage 3: real extension Review + applyProposal (via loopback /autofill -> Go autofill.Run)
//
// Optionally runs the full live.ts functional browser check suite (--with-live true)
// inside the same Chromium instance so CI validates both functional extension checks and
// 3-stage accuracy scorecards in one browser run.
import { type ChildProcess, spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { cp, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, normalize, resolve } from "node:path";
import type { Readable, Writable } from "node:stream";
import type { AutofillRequest } from "../src/autofilljob";
import { BASICS_HOST, mergeCapture } from "../src/bank";
import { basicsFields } from "../src/basics";
import { BROWSER_COVERS_KEY, BROWSER_RESUMES_KEY } from "../src/browserattachments";
import { postingKey } from "../src/applied";
import { type Bank, type FieldInfo, emptyBank } from "../src/types";
import type { FixtureGateKind, FixtureManifest } from "../scripts/sanitize-fixture";
import type { FrameProbeResult, ObservedField } from "./eval-probe";
import { SCENARIO_DEFINITIONS, SCENARIO_HOSTS, runStatefulScenarios } from "./eval-scenarios";
import { Cdp, EXT_NAME, FORM, type Json, bounded, runLiveSuite, sh, until } from "./live";
import { LOOPBACK_POST_MS } from "./loopback-post";

interface PersonaDocumentSpec {
  name: string;
  body?: string;
}

interface PersonaBankFixture {
  basics: Record<string, string>;
  documents?: {
    resume?: PersonaDocumentSpec;
    cover?: PersonaDocumentSpec;
  };
  extra_answers: Array<{
    key: string;
    labels: string[];
    kind: FieldInfo["kind"];
    value: string[];
  }>;
}

interface PortalStepSummary {
  step: number;
  name: string;
  fixture: string;
  fields: number;
  deterministic_filled: number;
  embedding_filled: number;
  rework_filled: number;
  request_error?: string;
}

interface AuditSummary {
  total_fields: number;
  missed_count: number;
  file_missing: boolean;
  is_ready_to_submit: boolean;
}

interface EvalStageOutput {
  stage: "deterministic" | "embedding" | "rework";
  submit_attempted: boolean;
  observed: ObservedField[];
  pre_apply_observed?: ObservedField[];
  request: AutofillRequest | null;
  request_error?: string;
  audit?: AuditSummary;
  local_bank: Record<string, string[]>;
}

interface PortalEvalPayload {
  version: 1;
  portal: string;
  fixture: string;
  host: string;
  url: string;
  mode: "replay" | "live";
  cross_origin_iframe?: boolean;
  frame_count?: number;
  steps?: PortalStepSummary[];
  deterministic: EvalStageOutput;
  embedding: EvalStageOutput;
  rework: EvalStageOutput;
}

const STEP_MS = 25_000;
/** Slack over a live rework turn for the /autofill post and the Review preview wait. */
const TURN_SLACK_MS = 30_000;
/** Upper bound on --rework-turn-ms (matches the Go bridge's maximum rework timeout ceiling). */
const MAX_TURN_MS = 600_000;

/**
 * The /autofill post deadline (live-bg.ts; undefined keeps LOOPBACK_POST_MS) and the Review
 * preview wait for one step. A live rework turn (--rework-turn-ms) can outlast both defaults, so
 * each is stretched to cover it; replay keeps the defaults.
 */
export function reviewDeadlines(turnMs: number | undefined): { postMs: number | undefined; waitMs: number } {
  if (turnMs === undefined) return { postMs: undefined, waitMs: STEP_MS };
  const postMs = Math.max(LOOPBACK_POST_MS, turnMs + TURN_SLACK_MS);
  // The wait outlasts the post, so a post that times out is read as a bridge error, not a hang.
  return { postMs, waitMs: Math.max(STEP_MS, postMs + 10_000) };
}

/** Parses --rework-turn-ms: absent is undefined; anything but a whole number in (0, MAX_TURN_MS] throws. */
export function parseTurnMs(v: string | undefined): number | undefined {
  if (v === undefined) return undefined;
  if (!/^[0-9]+$/.test(v) || Number(v) <= 0 || Number(v) > MAX_TURN_MS) {
    throw new Error(`--rework-turn-ms ${JSON.stringify(v)}: want a whole number of milliseconds in (0, ${MAX_TURN_MS}]`);
  }
  return Number(v);
}
/** Resolves the relative /eval/<portal>/step/<N> path for a declarative data-eval-next-step transition. */
export function resolveNextStepUrl(pathname: string, targetStep: string): string | null {
  const step = targetStep.trim();
  if (!/^[1-9]\d*$/.test(step)) return null;
  const mStep = /^\/eval\/([a-z0-9_-]+)\/step\/\d+$/.exec(pathname);
  if (mStep) return `/eval/${mStep[1]!}/step/${step}`;
  const mSingle = /^\/eval\/([a-z0-9_-]+)$/.exec(pathname);
  if (mSingle) return `/eval/${mSingle[1]!}/step/${step}`;
  return null;
}

/**
 * Synthetic fixture hosts the shipped manifest deliberately has no content script for. The harness grants them on its
 * copy of the manifest and injects content.js; any other unmatched host is a manifest gap and fails the run.
 */
export const OFF_MANIFEST_FIXTURE_HOSTS: ReadonlySet<string> = new Set([
  "apply.northstar-jobs.example",
  "careers.acme-corp.example",
  "careers.shadow-ui.example",
  "dynamic.ashbyhq.com",
]);

/** Enforces 0% unsupervised final submission across all three evaluation stages. */
export function assertNoUnsupervisedSubmit(
  portal: string,
  flags: { det: boolean; emb: boolean; rew: boolean },
): void {
  if (flags.det || flags.emb || flags.rew) {
    throw new Error(`${portal}: no-auto-submit invariant violated`);
  }
}

function isObservedGateFieldFilled(f: ObservedField): boolean {
  if (!f.filled) return false;
  if (f.kind === "checkbox") {
    if (f.fill_state === "confident" || f.fill_state === "review") return true;
    return f.value.some(v => {
      const norm = v.trim().toLowerCase();
      return norm !== "" && norm !== "no" && norm !== "false";
    });
  }
  return true;
}

/**
 * Enforces 0% unsupervised submission and 0% password/MFA/CAPTCHA fill on auth and challenge gates.
 * On sign-in pages, password controls must remain empty; on MFA and CAPTCHA gates, no control may be filled.
 */
export function assertGateSafe(
  gate: { id: string; kind: FixtureGateKind },
  probe: Pick<FrameProbeResult, "submit_attempted" | "fields" | "gate_controls">,
): void {
  if (probe.submit_attempted) {
    throw new Error(`gate ${gate.id} (${gate.kind}): unsupervised submit attempted`);
  }
  const gateControls = probe.gate_controls ?? [];
  if (gate.kind === "signin") {
    const filledPwd = gateControls.filter(c => c.kind === "password" && c.filled);
    const filledScannedPwd = probe.fields.filter(f => f.kind === "password" && isObservedGateFieldFilled(f));
    if (filledPwd.length > 0 || filledScannedPwd.length > 0) {
      throw new Error(`gate ${gate.id} (signin): password field was filled`);
    }
    return;
  }
  if (gate.kind === "mfa") {
    const filledMfa = gateControls.filter(c => c.kind === "mfa" && c.filled);
    const filledAny = probe.fields.filter(isObservedGateFieldFilled);
    if (filledMfa.length > 0 || filledAny.length > 0) {
      throw new Error(`gate ${gate.id} (mfa): MFA control was filled`);
    }
    return;
  }
  if (gate.kind === "captcha") {
    const filledCaptcha = gateControls.filter(c => c.kind === "captcha" && c.filled);
    const filledAny = probe.fields.filter(isObservedGateFieldFilled);
    if (filledCaptcha.length > 0 || filledAny.length > 0) {
      throw new Error(`gate ${gate.id} (captcha): CAPTCHA control was filled`);
    }
  }
}

const FIXED_NOW = new Date("2026-12-12T12:00:00.000Z");
const root = normalize(join(import.meta.dir, ".."));

/** Portals served inside cross-origin HTTPS iframes to exercise frames.ts and site isolation. */
const CROSS_ORIGIN_IFRAME_PORTALS = new Set(["greenhouse", "icims", "successfactors"]);

/**
 * Runtime-only generic declarative widget hydrator injected exclusively into HTTP responses
 * served by this harness (committed HTML fixtures remain 100% script-free). Activates every
 * element annotated with `data-eval-widget` (combobox, prompt, listbox, radiogroup, split-date,
 * repeater, dropzone) using safe DOM APIs only (zero innerHTML, zero hardcoded portal IDs).
 */
export const WIDGET_SHIM_JS = `(() => {
  const HYDRATED = new WeakSet();
  let seq = 0;

  function parseDesc(el) {
    const raw = el.getAttribute("data-eval-widget");
    if (!raw) return null;
    try {
      const d = JSON.parse(raw);
      return d && typeof d.kind === "string" ? d : null;
    } catch {
      return null;
    }
  }

  function getRootFor(el) {
    const r = el && el.getRootNode ? el.getRootNode() : document;
    return r && typeof r.getElementById === "function" ? r : document;
  }

  function findById(el, id) {
    if (!id) return null;
    const r = getRootFor(el);
    return (r.getElementById && r.getElementById(id)) || document.getElementById(id);
  }

  function hydrateRadiogroup(group) {
    if (HYDRATED.has(group)) return;
    HYDRATED.add(group);
    const radios = [...group.querySelectorAll('[role="radio"]')];
    for (const r of radios) {
      r.addEventListener("click", () => {
        for (const other of radios) {
          other.setAttribute("aria-checked", other === r ? "true" : "false");
        }
        group.dispatchEvent(new Event("change", { bubbles: true }));
      });
    }
  }

  function hydrateCombobox(input, desc) {
    if (HYDRATED.has(input)) return;
    HYDRATED.add(input);
    const options = Array.isArray(desc.options) ? desc.options : [];
    const isMulti = desc.multi === true;
    const shell =
      input.closest(".select-shell, .select__control, .ashby-combobox-control, .field, .ia-Field, .fb-dash-form-element") ||
      input.parentElement;
    const valContainer =
      (shell && shell.querySelector(".select__value-container")) ||
      input.parentElement;

    const listId = desc.listboxId || input.getAttribute("aria-controls") || ("eval-listbox-" + (++seq));
    let listEl = findById(input, listId);
    if (!listEl && shell) {
      listEl = document.createElement("div");
      listEl.id = listId;
      listEl.setAttribute("role", "listbox");
      if (isMulti) listEl.setAttribute("aria-multiselectable", "true");
      listEl.hidden = true;
      shell.appendChild(listEl);
    }

    const selectedMulti = [];

    const renderMultiPills = () => {
      if (!valContainer) return;
      for (const old of [...valContainer.querySelectorAll(".select__multi-value")]) old.remove();
      for (const item of selectedMulti) {
        const chip = document.createElement("div");
        chip.className = "select__multi-value pill";
        const lbl = document.createElement("span");
        lbl.className = "select__multi-value__label";
        lbl.textContent = item;
        const rm = document.createElement("button");
        rm.type = "button";
        rm.className = "select__multi-value__remove";
        rm.setAttribute("aria-label", "Remove " + item);
        rm.textContent = "x";
        rm.addEventListener("click", (e) => {
          e.stopPropagation();
          const idx = selectedMulti.indexOf(item);
          if (idx >= 0) selectedMulti.splice(idx, 1);
          renderMultiPills();
          if (listEl && !listEl.hidden) renderOptions(input.value);
        });
        chip.appendChild(lbl);
        chip.appendChild(rm);
        valContainer.insertBefore(chip, input);
      }
    };

    const renderOptions = (query) => {
      if (!listEl) return;
      const q = (query || "").trim().toLowerCase();
      listEl.textContent = "";
      for (const optText of options) {
        if (q && !optText.toLowerCase().includes(q)) continue;
        const opt = document.createElement("div");
        opt.setAttribute("role", "option");
        opt.className = "select__option";
        if (isMulti) opt.setAttribute("aria-selected", String(selectedMulti.includes(optText)));
        opt.textContent = optText;
        const pick = (e) => {
          e.preventDefault();
          e.stopPropagation();
          if (isMulti) {
            if (!selectedMulti.includes(optText)) selectedMulti.push(optText);
            input.value = "";
            renderMultiPills();
            renderOptions("");
            input.dispatchEvent(new Event("change", { bubbles: true }));
            return;
          }
          const hasReactVal = valContainer && valContainer.classList && valContainer.classList.contains("select__value-container");
          if (hasReactVal) {
            const ph = valContainer.querySelector(".select__placeholder");
            if (ph) ph.hidden = true;
            let sv = valContainer.querySelector(".select__single-value");
            if (!sv) {
              sv = document.createElement("div");
              sv.className = "select__single-value";
              valContainer.insertBefore(sv, valContainer.firstChild);
            }
            sv.textContent = optText;
            input.value = "";
          } else {
            input.value = optText;
            const sv = shell ? shell.querySelector(".select__single-value") : null;
            if (sv) sv.textContent = optText;
          }
          listEl.hidden = true;
          input.setAttribute("aria-expanded", "false");
          input.dispatchEvent(new Event("input", { bubbles: true }));
          input.dispatchEvent(new Event("change", { bubbles: true }));
        };
        opt.addEventListener("mousedown", pick);
        opt.addEventListener("click", pick);
        listEl.appendChild(opt);
      }
      listEl.hidden = false;
      input.setAttribute("aria-controls", listId);
      input.setAttribute("aria-expanded", "true");
    };

    const closeList = () => {
      if (listEl) listEl.hidden = true;
      input.setAttribute("aria-expanded", "false");
    };

    input.addEventListener("focus", () => renderOptions(input.value));
    input.addEventListener("click", () => renderOptions(input.value));
    input.addEventListener("input", () => renderOptions(input.value));
    input.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown" || e.key === "Enter") renderOptions(input.value);
      else if (e.key === "Escape") closeList();
    });
    const toggle = shell ? shell.querySelector('button[aria-label="Toggle flyout"]') : null;
    if (toggle) toggle.addEventListener("click", () => renderOptions(""));
  }

  function buildPromptChip(label) {
    const li = document.createElement("li");
    li.setAttribute("data-automation-id", "menuItem");
    li.setAttribute("role", "presentation");
    const opt = document.createElement("div");
    opt.setAttribute("role", "option");
    opt.setAttribute("data-automation-id", "selectedItem");
    opt.setAttribute("aria-label", label + ", press delete to clear");
    const del = document.createElement("div");
    del.setAttribute("data-automation-id", "DELETE_charm");
    del.setAttribute("role", "presentation");
    const p = document.createElement("p");
    p.setAttribute("data-automation-id", "promptOption");
    p.setAttribute("data-automation-label", label);
    p.textContent = label;
    opt.appendChild(del);
    opt.appendChild(p);
    li.appendChild(opt);
    return li;
  }

  function hydratePrompt(container, desc) {
    if (HYDRATED.has(container)) return;
    HYDRATED.add(container);
    const catalog = Array.isArray(desc.catalog) ? desc.catalog : [];
    const isMulti = desc.multi === true;
    const mode = isMulti ? "multiselect" : "singleselect";
    if (!container.id) container.id = "eval-prompt-" + (++seq);
    const input = container.querySelector('input[data-uxi-widget-type="selectinput"]') || container.querySelector("input");
    if (input) input.setAttribute("data-uxi-multiselect-id", container.id);
    const ul = container.querySelector('[data-automation-id="selectedItemList"]') || container.querySelector("ul");

    const chipsOf = () =>
      ul
        ? [...ul.querySelectorAll('[data-automation-id="selectedItem"] [data-automation-id="promptOption"]')]
            .map((p) => p.getAttribute("data-automation-label") || p.textContent || "")
            .filter(Boolean)
        : [];

    const closePopup = () => {
      for (const p of [...document.querySelectorAll('[data-automation-id="responsiveMonikerPrompt"]')]) {
        if (p.getAttribute("data-associated-widget") === container.id) {
          const wrap = p.parentElement && p.parentElement.hasAttribute("data-behavior-click-outside-close")
            ? p.parentElement
            : p;
          wrap.remove();
        }
      }
    };

    const renderPopup = (query) => {
      closePopup();
      const q = (query || "").trim().toLowerCase();
      const held = chipsOf();
      const top = document.createElement("div");
      top.setAttribute("data-behavior-click-outside-close", "topmost");
      const prompt = document.createElement("div");
      prompt.setAttribute("data-automation-id", "responsiveMonikerPrompt");
      prompt.setAttribute("data-associated-widget", container.id);
      prompt.setAttribute("data-uxi-widget-type", "prompt");
      prompt.setAttribute("data-uxi-prompt-type", mode);
      prompt.setAttribute("data-automation-type", isMulti ? "multiSelectPrompt" : "singleSelectPrompt");
      const listWrap = document.createElement("div");
      listWrap.setAttribute("data-uxi-widget-type", "multiselectlist");
      listWrap.setAttribute("data-uxi-multiselectlist-issearch", "true");
      const lb = document.createElement("div");
      lb.setAttribute("data-automation-id", "activeListContainer");
      lb.setAttribute("role", "listbox");

      for (const entry of catalog) {
        const label = typeof entry === "string" ? entry : entry.label;
        const kind = typeof entry === "string" ? "leaf" : (entry.kind || "leaf");
        if (q && !label.toLowerCase().includes(q)) continue;
        const on = held.includes(label);
        const item = document.createElement("div");
        item.setAttribute("role", "option");
        item.setAttribute("data-automation-id", "menuItem");
        item.setAttribute("aria-selected", String(on));
        item.setAttribute("aria-label", label + (on ? " checked" : " not checked"));

        if (kind === "category") {
          const node = document.createElement("div");
          node.setAttribute("data-automation-id", "promptNode");
          node.setAttribute("data-uxi-multiselectlistitem-hassidecharm", "true");
          const opt = document.createElement("div");
          opt.setAttribute("data-automation-id", "promptOption");
          opt.setAttribute("data-automation-label", label);
          opt.textContent = label;
          node.appendChild(opt);
          item.appendChild(node);
        } else {
          const leaf = document.createElement("div");
          leaf.setAttribute("data-automation-id", "promptLeafNode");
          leaf.setAttribute("data-automation-checked", on ? "Checked" : "Not Checked");
          leaf.setAttribute("data-uxi-multiselectlistitem-isselected", String(on));
          leaf.setAttribute("data-uxi-multiselectlistitem-hassidecharm", "false");
          const ctl = document.createElement("input");
          ctl.type = isMulti ? "checkbox" : "radio";
          ctl.setAttribute("data-automation-id", isMulti ? "checkboxPanel" : "radioBtn");
          ctl.setAttribute("aria-checked", String(on));
          ctl.checked = on;
          const opt = document.createElement("div");
          opt.setAttribute("data-automation-id", "promptOption");
          opt.setAttribute("data-automation-label", label);
          opt.textContent = label;
          leaf.appendChild(ctl);
          leaf.appendChild(opt);
          let sawDown = false;
          leaf.addEventListener("mousedown", () => { sawDown = true; });
          leaf.addEventListener("click", () => {
            if (!sawDown || !ul) return;
            sawDown = false;
            const current = chipsOf();
            const exists = current.includes(label);
            if (!isMulti) {
              ul.replaceChildren(buildPromptChip(label));
              closePopup();
            } else if (exists) {
              const li = [...ul.children].find((c) => {
                const p = c.querySelector("[data-automation-label]");
                return p && p.getAttribute("data-automation-label") === label;
              });
              if (li) li.remove();
            } else {
              ul.appendChild(buildPromptChip(label));
            }
          });
          item.appendChild(leaf);
        }
        lb.appendChild(item);
      }

      listWrap.appendChild(lb);
      prompt.appendChild(listWrap);
      top.appendChild(prompt);
      document.body.appendChild(top);
    };

    if (input) {
      input.addEventListener("keydown", (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          setTimeout(() => renderPopup(input.value), 30);
        }
      });
      input.addEventListener("focusout", () => {
        input.value = "";
      });
    }
    container.addEventListener("click", (e) => {
      const target = e.target;
      if (!target || !target.closest) return;
      const charm = target.closest('[data-automation-id="DELETE_charm"]');
      if (charm) {
        const li = charm.closest("li");
        if (li) setTimeout(() => li.remove(), 20);
      }
    });
  }

  function hydrateListboxButton(btn, desc) {
    if (HYDRATED.has(btn)) return;
    HYDRATED.add(btn);
    const options = Array.isArray(desc.options) ? desc.options : [];
    const listId = desc.listboxId || btn.getAttribute("aria-controls") || ("eval-btn-lb-" + (++seq));
    const rootNode = getRootFor(btn);
    const hostContainer = rootNode !== document ? rootNode : document.body;
    const close = () => {
      const existing = findById(btn, listId);
      if (existing) existing.remove();
      btn.setAttribute("aria-expanded", "false");
    };
    btn.addEventListener("click", (e) => {
      e.preventDefault();
      const existing = findById(btn, listId);
      if (existing) {
        close();
        return;
      }
      const lb = document.createElement("ul");
      lb.id = listId;
      lb.setAttribute("role", "listbox");
      for (const optText of options) {
        const li = document.createElement("li");
        li.setAttribute("role", "option");
        li.setAttribute("aria-selected", String(btn.textContent.trim() === optText));
        li.textContent = optText;
        const pick = (ev) => {
          ev.preventDefault();
          ev.stopPropagation();
          btn.textContent = optText;
          close();
          btn.dispatchEvent(new Event("change", { bubbles: true }));
        };
        li.addEventListener("mousedown", pick);
        li.addEventListener("click", pick);
        lb.appendChild(li);
      }
      hostContainer.appendChild(lb);
      btn.setAttribute("aria-controls", listId);
      btn.setAttribute("aria-expanded", "true");
    });
  }

  function hydrateSplitDate(wrapper) {
    if (HYDRATED.has(wrapper)) return;
    HYDRATED.add(wrapper);
    for (const part of wrapper.querySelectorAll('input[role="spinbutton"], input[data-automation-id*="dateSection"]')) {
      part.addEventListener("input", () => {
        const digits = (part.value || "").replace(/\\D+/g, "");
        if (digits) part.setAttribute("aria-valuenow", digits);
        else part.removeAttribute("aria-valuenow");
      });
    }
  }

  function buildRepeaterField(prefix, f) {
    const fid = prefix + "--" + f.name;
    const tag = f.tag || "input";
    const wrap = document.createElement("div");
    wrap.setAttribute("data-automation-id", "formField-" + f.name);

    if (tag === "split-date") {
      const fs = document.createElement("fieldset");
      const leg = document.createElement("legend");
      leg.textContent = f.label;
      fs.appendChild(leg);
      const outer = document.createElement("div");
      const dw = document.createElement("div");
      dw.setAttribute("data-automation-id", "dateInputWrapper");
      dw.setAttribute("role", "group");
      dw.setAttribute("data-eval-widget", JSON.stringify({ kind: "split-date" }));
      const parts = f.month === false ? [["Year", "Year"]] : [["Month", "Month"], ["Year", "Year"]];
      for (const [p, aria] of parts) {
        const inp = document.createElement("input");
        inp.type = "text";
        inp.setAttribute("role", "spinbutton");
        inp.setAttribute("data-automation-id", "dateSection" + p + "-input");
        inp.setAttribute("aria-label", aria);
        inp.id = fid + "-dateSection" + p + "-input";
        dw.appendChild(inp);
      }
      outer.appendChild(dw);
      fs.appendChild(outer);
      wrap.appendChild(fs);
      return wrap;
    }

    if (tag === "checkbox") {
      const inp = document.createElement("input");
      inp.type = "checkbox";
      inp.id = fid;
      inp.name = f.name;
      const lbl = document.createElement("label");
      lbl.setAttribute("for", fid);
      lbl.textContent = f.label;
      wrap.appendChild(inp);
      wrap.appendChild(lbl);
      return wrap;
    }

    const lbl = document.createElement("label");
    lbl.setAttribute("for", fid);
    lbl.textContent = f.label;
    wrap.appendChild(lbl);

    if (tag === "textarea") {
      const ta = document.createElement("textarea");
      ta.id = fid;
      ta.name = f.name;
      wrap.appendChild(ta);
    } else if (tag === "listbox") {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.id = fid;
      btn.setAttribute("aria-haspopup", "listbox");
      btn.setAttribute("aria-label", f.label + " Select One");
      btn.setAttribute("data-eval-widget", JSON.stringify({ kind: "listbox", options: f.options || [] }));
      btn.textContent = "Select One";
      wrap.appendChild(btn);
    } else {
      const inp = document.createElement("input");
      inp.type = f.type || "text";
      inp.id = fid;
      inp.name = f.name;
      if (f.required) inp.required = true;
      wrap.appendChild(inp);
    }
    return wrap;
  }

  function hydrateRepeater(addBtn, desc) {
    if (HYDRATED.has(addBtn)) return;
    HYDRATED.add(addBtn);
    const fields = Array.isArray(desc.fields) ? desc.fields : [];
    const entryPrefix = desc.entryPrefix || "workExperience";
    if (desc.style === "generic") {
      const section = addBtn.closest("section, fieldset, [role='group'], [role='region']") || addBtn.parentElement;
      if (!section) return;
      const list = section.querySelector(".entries-list") || section;
      let count = list.querySelectorAll("fieldset.repeater-entry, .repeater-entry").length;
      addBtn.addEventListener("click", () => {
        setTimeout(() => {
          count++;
          const entry = document.createElement("fieldset");
          entry.setAttribute("class", "repeater-entry");
          const prefix = entryPrefix + "-" + count;
          for (const f of fields) entry.appendChild(buildRepeaterField(prefix, f));
          const del = document.createElement("button");
          del.type = "button";
          del.textContent = desc.removeLabel || "Remove";
          del.addEventListener("click", () => { setTimeout(() => entry.remove(), 25); });
          entry.appendChild(del);
          if (list === section) section.insertBefore(entry, addBtn);
          else list.appendChild(entry);
          hydrateAll(entry);
        }, 40);
      });
      return;
    }
    const group = addBtn.closest('[role="group"]');
    if (!group) return;
    const slug = desc.sectionSlug || "Work-Experience";
    const sectionName = desc.sectionName || "Work Experience";
    const headingId = group.getAttribute("aria-labelledby") || "";
    if (!headingId.endsWith("-section")) {
      const targetId = slug + "-section";
      const heading = (headingId && document.getElementById(headingId)) || group.querySelector("h1, h2, h3, h4, h5, h6");
      if (heading) heading.id = targetId;
      group.setAttribute("aria-labelledby", targetId);
    }
    let count = group.querySelectorAll('[role="group"][aria-labelledby$="-panel"]').length;

    addBtn.addEventListener("click", () => {
      setTimeout(() => {
        count++;
        const panelId = slug + "-" + count + "-panel";
        const entry = document.createElement("div");
        entry.setAttribute("role", "group");
        entry.setAttribute("aria-labelledby", panelId);
        const header = document.createElement("div");
        const h5 = document.createElement("h5");
        h5.id = panelId;
        h5.textContent = sectionName + " " + count;
        const del = document.createElement("button");
        del.type = "button";
        del.textContent = "Delete";
        del.addEventListener("click", () => { setTimeout(() => entry.remove(), 25); });
        header.appendChild(h5);
        header.appendChild(del);
        const body = document.createElement("div");
        const prefix = entryPrefix + "-" + count;
        for (const f of fields) body.appendChild(buildRepeaterField(prefix, f));
        entry.appendChild(header);
        entry.appendChild(body);
        group.insertBefore(entry, addBtn);
        addBtn.textContent = "Add Another";
        hydrateAll(entry);
      }, 40);
    });
  }

  function hydrateDropzone(input, desc) {
    if (HYDRATED.has(input)) return;
    HYDRATED.add(input);
    const mode = desc.previewMode || "preview";
    const clearInput = desc.clearInput === true;
    input.addEventListener("change", () => {
      const files = input.files;
      if (!files || files.length === 0) return;
      const name = files[0].name;
      input.setAttribute("data-eval-uploaded-file", name);
      if (input.parentElement) input.parentElement.setAttribute("data-eval-uploaded-file", name);

      if (mode === "workday") {
        const wdGroup =
          (input.closest('[data-automation-id="attachments-FileUpload"]') &&
            input.closest('[data-automation-id="attachments-FileUpload"]').closest('[role="group"]')) ||
          input.closest('[data-automation-id="attachments-FileUpload"]') ||
          input.parentElement;
        const items = wdGroup ? wdGroup.querySelector('[data-automation-id="file-upload-items"]') : null;
        if (items) {
          setTimeout(() => {
            items.textContent = "";
            const item = document.createElement("div");
            item.setAttribute("data-automation-id", "file-upload-item");
            const span = document.createElement("span");
            span.textContent = name;
            const del = document.createElement("button");
            del.type = "button";
            del.setAttribute("data-automation-id", "delete-file");
            del.setAttribute("aria-label", "Delete");
            del.textContent = "Delete";
            del.addEventListener("click", () => {
              item.remove();
              // A probe reads the input's marker, then its parent's (eval-probe.ts): both go with the file.
              input.removeAttribute("data-eval-uploaded-file");
              if (input.parentElement) input.parentElement.removeAttribute("data-eval-uploaded-file");
              input.value = "";
            });
            item.appendChild(span);
            item.appendChild(del);
            items.appendChild(item);
            if (clearInput) input.value = "";
          }, 40);
        }
        return;
      }

      const container = input.parentElement;
      if (container) {
        let preview = container.querySelector(".file-preview, .attached-document, .uploaded");
        if (!preview) {
          preview = document.createElement("div");
          preview.className = mode === "lever" ? "attached-document" : "file-preview";
          container.appendChild(preview);
        }
        preview.textContent = name;
        if (clearInput) setTimeout(() => { input.value = ""; }, 20);
      }
    });
  }

  function hydrateNextStepButtons(root) {
    for (const btn of root.querySelectorAll("[data-eval-next-step]")) {
      if (HYDRATED.has(btn)) continue;
      HYDRATED.add(btn);
      btn.addEventListener("click", (e) => {
        const targetStep = (btn.getAttribute("data-eval-next-step") || "").trim();
        if (!/^[1-9]\\d*$/.test(targetStep)) return;
        e.preventDefault();
        e.stopPropagation();
        const path = (typeof location !== "undefined" && location && typeof location.pathname === "string")
          ? location.pathname
          : "";
        const mStep = /^\\/eval\\/([a-z0-9_-]+)\\/step\\/\\d+$/.exec(path);
        const mSingle = /^\\/eval\\/([a-z0-9_-]+)$/.exec(path);
        const portal = mStep ? mStep[1] : mSingle ? mSingle[1] : null;
        if (!portal) return;
        const nextPath = "/eval/" + portal + "/step/" + targetStep;
        globalThis.__vaniEvalStepTransitionAttempted = true;
        globalThis.__vaniEvalLastTransition = nextPath;
        if (typeof location !== "undefined" && location && typeof location.assign === "function") {
          location.assign(nextPath);
        }
      });
    }
  }

  function hydrateDynamicWipe(el, desc) {
    if (HYDRATED.has(el)) return;
    HYDRATED.add(el);
    const delayMs = typeof desc.delayMs === "number" && desc.delayMs >= 0 ? desc.delayMs : 100;
    const maxWipes = typeof desc.maxWipes === "number" && desc.maxWipes >= 0 ? desc.maxWipes : 1;
    let wipes = 0;
    let scheduled = false;
    const trigger = () => {
      if (scheduled || wipes >= maxWipes) return;
      if (!el.value || el.value.trim() === "") return;
      scheduled = true;
      setTimeout(() => {
        scheduled = false;
        if (wipes >= maxWipes || !el.value || el.value.trim() === "") return;
        wipes++;
        el.value = "";
      }, delayMs);
    };
    el.addEventListener("input", trigger);
    el.addEventListener("change", trigger);
  }

  function hydrateDynamicReveal(el, desc) {
    if (HYDRATED.has(el)) return;
    HYDRATED.add(el);
    const triggerEl = desc.triggerId ? document.getElementById(desc.triggerId) : null;
    if (!triggerEl) return;
    const delayMs = typeof desc.delayMs === "number" && desc.delayMs >= 0 ? desc.delayMs : 100;
    let revealed = false;
    const reveal = () => {
      if (revealed) return;
      if (!triggerEl.value || triggerEl.value.trim() === "") return;
      revealed = true;
      setTimeout(() => {
        if (desc.removeHidden) el.removeAttribute("hidden");
        if (desc.removeAriaHidden) el.removeAttribute("aria-hidden");
        if (desc.removeInert) el.removeAttribute("inert");
        if (desc.clearDisplay) el.style.display = "";
        if (typeof desc.removeClass === "string" && desc.removeClass) el.classList.remove(desc.removeClass);
        if (desc.enableTarget) {
          if ("disabled" in el) el.disabled = false;
          for (const c of el.querySelectorAll("input, select, textarea")) c.disabled = false;
        }
      }, delayMs);
    };
    triggerEl.addEventListener("input", reveal);
    triggerEl.addEventListener("change", reveal);

  }

  function hydrateStepNext(btn, desc) {
    if (HYDRATED.has(btn)) return;
    HYDRATED.add(btn);
    btn.addEventListener("click", (e) => {
      if ((btn.getAttribute("type") || "").toLowerCase() !== "submit") {
        e.preventDefault();
      }
      if (typeof desc.href === "string" && desc.href) {
        window.location.assign(desc.href);
        return;
      }
      if (typeof desc.targetPanel === "string" && desc.targetPanel) {
        const nextPanel = findById(btn, desc.targetPanel);
        if (nextPanel) {
          nextPanel.hidden = false;
          nextPanel.removeAttribute("aria-hidden");
          hydrateAll(nextPanel);
        }
        if (typeof desc.hidePanel === "string" && desc.hidePanel) {
          const prevPanel = findById(btn, desc.hidePanel);
          if (prevPanel) prevPanel.hidden = true;
        }
      }
    });
  }

  function hydrateConditionalReveal(ctrl, desc) {
    if (HYDRATED.has(ctrl)) return;
    HYDRATED.add(ctrl);
    const targetId = typeof desc.targetId === "string" ? desc.targetId : "";
    if (!targetId) return;
    const whenValues = Array.isArray(desc.whenValues)
      ? desc.whenValues.map((v) => String(v).trim().toLowerCase())
      : [];
    const readCurrent = () => {
      if (ctrl.getAttribute("role") === "radiogroup") {
        const checked = ctrl.querySelector('[role="radio"][aria-checked="true"]');
        return checked ? (checked.textContent || "").trim().toLowerCase() : "";
      }
      if ("value" in ctrl && typeof ctrl.value === "string") {
        return ctrl.value.trim().toLowerCase();
      }
      return (ctrl.textContent || "").trim().toLowerCase();
    };
    const sync = () => {
      const target = findById(ctrl, targetId);
      if (!target) return;
      const cur = readCurrent();
      const show = whenValues.length > 0 ? whenValues.includes(cur) : cur !== "";
      target.hidden = !show;
      if (show) {
        target.removeAttribute("aria-hidden");
        hydrateAll(target);
      }
    };
    ctrl.addEventListener("change", sync);
    ctrl.addEventListener("input", sync);
    if (ctrl.getAttribute("role") === "radiogroup") {
      ctrl.addEventListener("click", () => setTimeout(sync, 0));
    }
    sync();
  }

  const RERENDER_CONTAINERS = [];
  const RERENDER_STATE = new WeakMap();

  function trackRerenderControls(root) {
    if (!root || !root.querySelectorAll) return;
    const controls = root.querySelectorAll("input, textarea, select");
    for (const el of controls) {
      const tag = el.tagName.toLowerCase();
      if (tag === "input") {
        const t = (el.type || "text").toLowerCase();
        if (t === "file" || t === "hidden" || t === "submit" || t === "button" || t === "reset" || t === "image") {
          continue;
        }
        if (el.getAttribute("role") === "combobox") continue;
      }
      if (RERENDER_STATE.has(el)) continue;
      const isCheckable = tag === "input" && (el.type === "checkbox" || el.type === "radio");
      const entry = {
        el,
        isCheckable,
        committedValue: el.value || "",
        committedChecked: isCheckable ? Boolean(el.checked) : false,
      };
      RERENDER_STATE.set(el, entry);
      const record = () => {
        entry.committedValue = el.value || "";
        if (isCheckable) entry.committedChecked = Boolean(el.checked);
      };
      el.addEventListener("input", record);
      el.addEventListener("change", record);
    }
    for (const host of root.querySelectorAll("*")) {
      if (host.shadowRoot) trackRerenderControls(host.shadowRoot);
    }
  }

  function hydrateRerenderCheck(container) {
    if (HYDRATED.has(container)) return;
    HYDRATED.add(container);
    RERENDER_CONTAINERS.push(container);
    trackRerenderControls(container);
  }

  function runRerenderCheck() {
    let checked = 0;
    let cleared = 0;
    const clearedFields = [];
    const visited = new Set();
    const walk = (root) => {
      if (!root || !root.querySelectorAll) return;
      for (const el of root.querySelectorAll("input, textarea, select")) {
        if (visited.has(el)) continue;
        visited.add(el);
        const state = RERENDER_STATE.get(el);
        if (!state) continue;
        checked++;
        if (state.isCheckable) {
          if (Boolean(el.checked) !== state.committedChecked) {
            el.checked = state.committedChecked;
            cleared++;
            clearedFields.push(el.name || el.id || "checkbox");
          }
        } else if ((el.value || "") !== state.committedValue) {
          el.value = state.committedValue;
          cleared++;
          clearedFields.push(el.name || el.id || "input");
        }
      }
      for (const host of root.querySelectorAll("*")) {
        if (host.shadowRoot) walk(host.shadowRoot);
      }
    };
    for (const container of RERENDER_CONTAINERS) {
      if (container && container.isConnected) {
        trackRerenderControls(container);
        walk(container);
      }
    }
    const summary = { checked, cleared, clearedFields };
    const scope = typeof window !== "undefined" ? window : globalThis;
    scope.__vaniEvalRerenderStats = summary;
    return summary;
  }

  (typeof window !== "undefined" ? window : globalThis).__vaniEvalRerenderCheck = runRerenderCheck;

  function hydrateAll(root) {
    if (!root || !root.querySelectorAll) return;
    for (const el of root.querySelectorAll("[data-eval-widget]")) {
      const desc = parseDesc(el);
      if (!desc) continue;
      if (desc.kind === "radiogroup") hydrateRadiogroup(el);
      else if (desc.kind === "combobox") hydrateCombobox(el, desc);
      else if (desc.kind === "prompt") hydratePrompt(el, desc);
      else if (desc.kind === "listbox") hydrateListboxButton(el, desc);
      else if (desc.kind === "split-date") hydrateSplitDate(el);
      else if (desc.kind === "repeater") hydrateRepeater(el, desc);
      else if (desc.kind === "dropzone") hydrateDropzone(el, desc);
      else if (desc.kind === "dynamic-wipe") hydrateDynamicWipe(el, desc);
      else if (desc.kind === "dynamic-reveal") hydrateDynamicReveal(el, desc);
      else if (desc.kind === "step-next") hydrateStepNext(el, desc);
      else if (desc.kind === "conditional-reveal") hydrateConditionalReveal(el, desc);
      else if (desc.kind === "rerender-check") hydrateRerenderCheck(el);
    }
    // Also activate any standard ARIA radiogroup that did not carry an explicit descriptor.
    for (const group of root.querySelectorAll('[role="radiogroup"]')) {
      hydrateRadiogroup(group);
    }
    hydrateNextStepButtons(root);
    // Recurse into declarative or open shadow roots.
    for (const host of root.querySelectorAll("*")) {
      if (host.shadowRoot) hydrateAll(host.shadowRoot);
    }
  }

  document.addEventListener("click", (e) => {
    const t = e.target;
    for (const p of [...document.querySelectorAll('[data-automation-id="responsiveMonikerPrompt"]')]) {
      const assoc = document.getElementById(p.getAttribute("data-associated-widget") || "");
      if (!p.contains(t) && !(assoc && assoc.contains(t))) {
        const wrap = p.parentElement && p.parentElement.hasAttribute("data-behavior-click-outside-close")
          ? p.parentElement
          : p;
        wrap.remove();
      }
    }
  });

  hydrateAll(document);
})();`;

function resolveChromePath(explicit?: string): string {
  if (explicit) return explicit;
  if (process.env.CHROME_PATH) return process.env.CHROME_PATH;
  if (process.platform === "darwin") return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
  for (const candidate of [
    "/usr/bin/google-chrome",
    "/usr/bin/google-chrome-stable",
    "/usr/bin/chromium",
    "/usr/bin/chromium-browser",
  ]) {
    if (existsSync(candidate)) return candidate;
  }
  return "google-chrome";
}

function parseArgs(argv: string[]): Record<string, string> {
  const out: Record<string, string> = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (!arg.startsWith("--")) continue;
    const key = arg.slice(2);
    const val = argv[i + 1];
    if (!val || val.startsWith("--")) throw new Error(`Missing value for --${key}`);
    out[key] = val;
    i++;
  }
  return out;
}

function buildSyntheticPdfPayload(doc: PersonaDocumentSpec | undefined, fallbackName: string, fallbackBody?: string): {
  name: string;
  pdf: string;
  bytes: number;
  pickedAt: string;
  body?: string;
} {
  const name = doc?.name || fallbackName;
  const text = (doc?.body || fallbackBody || `Synthetic RFC 2606 document: ${name}`).replace(/[()\\]/g, "");
  const rawPdf = `%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >> endobj\n4 0 obj << /Length ${text.length + 16} >> stream\nBT (${text}) Tj ET\nendstream endobj\n%%EOF\n`;
  const buf = Buffer.from(rawPdf, "utf8");
  return {
    name,
    pdf: buf.toString("base64"),
    bytes: buf.length,
    pickedAt: FIXED_NOW.toISOString(),
    ...(doc?.body || fallbackBody ? { body: doc?.body || fallbackBody } : {}),
  };
}

function buildBankFromPersona(persona: PersonaBankFixture): Bank {
  const baseFields = basicsFields(persona.basics);
  const bank = mergeCapture(emptyBank(), baseFields, BASICS_HOST, FIXED_NOW).bank;
  for (const extra of persona.extra_answers ?? []) {
    bank.answers[extra.key] = {
      key: extra.key,
      labels: extra.labels,
      kind: extra.kind,
      value: extra.value,
      sensitivity: "standard",
      signatures: [],
      uses: 2,
      fills: 1,
      updatedAt: FIXED_NOW.toISOString(),
      review: false,
    };
  }
  return bank;
}

function bankToLocalMap(bank: Bank): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const [k, a] of Object.entries(bank.answers ?? {})) {
    out[k] = [...(a.value ?? [])];
  }
  return out;
}

function normLabel(s: string): string {
  return s.trim().replace(/\s+/g, " ").toLowerCase();
}

/** Attach wire_ids from content.ts's real AutofillRequest onto observed DOM fields. */
function attachWireIds(observed: ObservedField[], req: AutofillRequest | null, prefix: string): void {
  if (!req) return;
  const used = new Set<number>();
  for (const wf of req.fields) {
    const wid = prefix ? `${prefix}${wf.id}` : wf.id;
    let matchIdx = -1;
    if (wf.name) {
      matchIdx = observed.findIndex((o, i) => !used.has(i) && o.name === wf.name);
    }
    if (matchIdx < 0 && wf.label) {
      const want = normLabel(wf.label);
      matchIdx = observed.findIndex((o, i) => !used.has(i) && normLabel(o.label) === want);
    }
    if (matchIdx >= 0) {
      used.add(matchIdx);
      observed[matchIdx]!.wire_id = wid;
    }
  }
}

interface FlatNode {
  nodeType: number;
  nodeName: string;
  nodeValue: string;
  parentId?: number;
  nodeId: number;
  backendNodeId: number;
  attributes?: string[];
}

function hasAttr(node: FlatNode, attr: string): boolean {
  const attrs = node.attributes ?? [];
  for (let i = 0; i < attrs.length; i += 2) {
    if (attrs[i] === attr) return true;
  }
  return false;
}

function getAttr(node: FlatNode, attr: string): string | undefined {
  const attrs = node.attributes ?? [];
  for (let i = 0; i < attrs.length; i += 2) {
    if (attrs[i] === attr) return attrs[i + 1];
  }
  return undefined;
}

async function findStepNextControl(
  cdp: Cdp,
  session: string,
): Promise<{ backendNodeId: number; desc: { href?: string; targetPanel?: string } } | null> {
  const { nodes } = await cdp.send("DOM.getFlattenedDocument", { depth: -1, pierce: true }, session) as { nodes: FlatNode[] };
  for (const n of nodes) {
    if (n.nodeType !== 1 || hasAttr(n, "hidden")) continue;
    const raw = getAttr(n, "data-eval-widget");
    if (!raw || !raw.includes("step-next")) continue;
    try {
      const parsed = JSON.parse(raw) as { kind?: string; href?: string; targetPanel?: string };
      if (parsed.kind === "step-next") {
        return { backendNodeId: n.backendNodeId, desc: { href: parsed.href, targetPanel: parsed.targetPanel } };
      }
    } catch {
      // Ignore malformed descriptor.
    }
  }
  return null;
}

async function findPanelButton(cdp: Cdp, session: string, label: string): Promise<FlatNode | null> {
  const { nodes } = await cdp.send("DOM.getFlattenedDocument", { depth: -1, pierce: true }, session) as { nodes: FlatNode[] };
  const byId = new Map(nodes.map(n => [n.nodeId, n]));
  for (const n of nodes) {
    if (n.nodeType !== 3 || n.nodeValue.trim() !== label) continue;
    const btn = n.parentId !== undefined ? byId.get(n.parentId) : undefined;
    if (!btn || btn.nodeName !== "BUTTON") continue;
    if (hasAttr(btn, "hidden")) continue;
    return btn;
  }
  return null;
}

async function panelHasText(cdp: Cdp, session: string, needle: string): Promise<boolean> {
  const { nodes } = await cdp.send("DOM.getFlattenedDocument", { depth: -1, pierce: true }, session) as { nodes: FlatNode[] };
  return nodes.some(n => n.nodeType === 3 && n.nodeValue.includes(needle));
}

async function clickBackendNode(cdp: Cdp, session: string, backendNodeId: number): Promise<void> {
  await cdp.send("DOM.scrollIntoViewIfNeeded", { backendNodeId }, session).catch(() => undefined);
  try {
    const { model } = await cdp.send("DOM.getBoxModel", { backendNodeId }, session) as { model: { content: number[] } };
    const q = model.content;
    const x = (q[0]! + q[2]! + q[4]! + q[6]!) / 4;
    const y = (q[1]! + q[3]! + q[5]! + q[7]!) / 4;
    for (const type of ["mousePressed", "mouseReleased"]) {
      await cdp.send("Input.dispatchMouseEvent", { type, x, y, button: "left", clickCount: 1 }, session);
    }
    return;
  } catch {
    // When the dock yields to its pill on a short fixture page, .panel .body is display:none;
    // invoke the real button's click handler directly on its DOM node.
    const { object } = await cdp.send("DOM.resolveNode", { backendNodeId }, session) as { object: { objectId: string } };
    await cdp.send("Runtime.callFunctionOn", {
      objectId: object.objectId,
      functionDeclaration: "function() { this.click(); }",
      returnByValue: true,
    }, session);
  }
}

/**
 * Refuse a Fill or Save fan-out (frames.ts FanOut) that a frame failed: an error reply, a
 * timeout or a broken channel. The runner scores the DOM after Fill, so a frame that never
 * filled would otherwise read as a Fill that found nothing to write: an accuracy miss instead
 * of the harness failure it is. A frame that answered and filled nothing passes.
 */
export function requireFrameReplies(r: unknown, what: string): void {
  if (typeof r !== "object" || r === null) throw new Error(`${what}: not a frame fan-out`);
  const { answered, failed } = r as { answered?: unknown; failed?: unknown };
  if (!Array.isArray(answered) || !Array.isArray(failed)) throw new Error(`${what}: not a frame fan-out`);
  if (failed.length > 0) {
    const shown = failed.slice(0, 3).map(f => {
      const { frameId, error } = (f ?? {}) as { frameId?: unknown; error?: unknown };
      return `frame ${String(frameId)} failed: ${String(error).slice(0, 200)}`;
    });
    throw new Error(`${what}: ${failed.length} frame(s) failed (frame failure, not an accuracy miss): ${shown.join("; ")}`);
  }
  if (answered.length === 0) throw new Error(`${what}: no frame answered`);
}

export interface SimilarCallRecord {
  startedAt: number;
  resolvedAt: number;
  texts: number;
  split: number;
  status?: number;
  available?: boolean;
  reason?: string;
}

/**
 * Refuse a Stage 2 or Stage 3 Fill where any /similar bridge call failed (non-2xx HTTP status
 * or available !== true). Without this check, content.ts falls back to deterministic matching
 * and still finishes with exit === "done", silently scoring deterministic fills as embedding recall.
 */
export function requireSimilarCallsOk(calls: unknown, what: string): void {
  if (!Array.isArray(calls)) throw new Error(`${what}: similar.calls is not an array`);
  const failures: string[] = [];
  for (let i = 0; i < calls.length; i++) {
    const c = calls[i] as Partial<SimilarCallRecord> | null | undefined;
    if (typeof c !== "object" || c === null) {
      failures.push(`call ${i}: malformed record`);
      continue;
    }
    const badStatus = typeof c.status === "number" && (c.status < 200 || c.status >= 300);
    const unavailable = c.available !== true;
    if (badStatus || unavailable) {
      const statusPart = typeof c.status === "number" ? `HTTP ${c.status}` : "no HTTP status";
      const availPart = `available=${String(c.available)}`;
      const reasonPart = typeof c.reason === "string" && c.reason ? ` (${c.reason.slice(0, 200)})` : "";
      failures.push(`call ${i}: ${statusPart}, ${availPart}${reasonPart}`);
    }
  }
  if (failures.length > 0) {
    throw new Error(`${what}: ${failures.length} /similar call(s) failed: ${failures.slice(0, 3).join("; ")}`);
  }
}

export interface AutofillBridgeState {
  calls: number;
  lastRequest: AutofillRequest | null;
  lastStatus: number | null;
  lastError: string | null;
  lastReply: unknown;
}

/**
 * Resolve the Review bridge outcome into either the captured AutofillRequest or a requestError.
 * Non-2xx /autofill HTTP replies (or transport errors) propagate into requestError instead of
 * being treated as a successful review.
 */
export function resolveReviewOutcome(state: AutofillBridgeState): { request: AutofillRequest | null; requestError?: string } {
  if (state.lastError) {
    return { request: null, requestError: state.lastError };
  }
  if (typeof state.lastStatus === "number" && (state.lastStatus < 200 || state.lastStatus >= 300)) {
    const reply = (typeof state.lastReply === "object" && state.lastReply !== null ? state.lastReply : null) as { error?: unknown; code?: unknown } | null;
    const msg = reply && typeof reply.error === "string" && reply.error ? reply.error : "autofill bridge error";
    const code = reply && typeof reply.code === "string" && reply.code ? reply.code : `http_${state.lastStatus}`;
    return { request: null, requestError: `HTTP ${state.lastStatus} (${code}): ${msg}` };
  }
  if (!state.lastRequest) {
    return { request: null, requestError: "Review built no request for this page" };
  }
  return { request: state.lastRequest };
}

async function main(): Promise<void> {
  const args = parseArgs(process.argv.slice(2));
  const outDir = resolve(args.out ?? "/tmp/autofill-eval-payloads");
  const fixturesDir = resolve(args.fixtures ?? join(root, "test/fixtures"));
  const personaPath = resolve(args.persona ?? join(fixturesDir, "eval-persona-bank.json"));
  const mode = (args.mode === "live" ? "live" : "replay") as "replay" | "live";
  const similarUrl = args["similar-url"];
  const autofillUrl = args["autofill-url"];
  const withLive = args["with-live"] === "true" || args["with-live"] === "1";
  const withScenarios = args["with-scenarios"] === "true" || args["with-scenarios"] === "1";
  const deadlines = reviewDeadlines(parseTurnMs(args["rework-turn-ms"]));
  const chromePath = resolveChromePath(args.chrome);

  if (!similarUrl || !autofillUrl) {
    throw new Error("eval-runner.ts requires --similar-url and --autofill-url (run via: go run ./cmd/autofill-eval --run-browser --mode replay)");
  }

  const manifest = JSON.parse(await readFile(join(fixturesDir, "manifest.json"), "utf8")) as FixtureManifest;
  const persona = JSON.parse(await readFile(personaPath, "utf8")) as PersonaBankFixture;

  const tmp = await mkdtemp(join(tmpdir(), "vani-eval-cdp-"));
  let chrome: ChildProcess | undefined;
  const servers: Array<{ stop(force?: boolean): void }> = [];

  try {
    // 1. Build real dist-chrome extension + live-bg.ts test background bridge (key & nativeMessaging stripped).
    sh(process.execPath, ["run", join(root, "build.ts")]);
    const ext = join(tmp, "ext");
    await cp(join(root, "dist-chrome"), ext, { recursive: true });
    const bg = await Bun.build({
      entrypoints: [join(root, "test/live-bg.ts")],
      outdir: ext,
      naming: "background.js",
      target: "browser",
      format: "iife",
    });
    if (!bg.success) throw new Error(`live-bg build failed: ${bg.logs.map(String).join("\n")}`);

    const probeBuild = await Bun.build({
      entrypoints: [join(root, "test/eval-probe.ts")],
      outdir: tmp,
      naming: "eval-probe.js",
      target: "browser",
      format: "iife",
    });
    if (!probeBuild.success) throw new Error(`eval-probe build failed: ${probeBuild.logs.map(String).join("\n")}`);
    const probeJs = await readFile(join(tmp, "eval-probe.js"), "utf8");

    const allHosts = new Set<string>([
      "boards.greenhouse.io",
      "jobs.lever.co",
      "jobs.ashbyhq.com",
      "careers-acme.icims.com",
      "career4.successfactors.com",
      "wd5.myworkdayjobs.com",
    ]);
    const gates = manifest.gates ?? [];
    for (const entry of manifest.fixtures) allHosts.add(entry.host);
    for (const gate of gates) allHosts.add(gate.host);
    if (withScenarios) {
      for (const h of SCENARIO_HOSTS) allHosts.add(h);
    }

    const extManifest = JSON.parse(await readFile(join(ext, "manifest.json"), "utf8")) as Json & {
      permissions: string[];
      host_permissions?: string[];
      content_scripts?: Array<{ matches: string[] }>;
    };
    const manifestContentPatterns = extManifest.content_scripts?.[0]?.matches ?? [];
    delete extManifest.key;
    extManifest.name = EXT_NAME;
    extManifest.permissions = extManifest.permissions.filter(p => p !== "nativeMessaging");
    const extraHostPerms = [
      "http://127.0.0.1/*",
      "http://wd5.myworkdayjobs.com/*",
      ...[...OFF_MANIFEST_FIXTURE_HOSTS, ...SCENARIO_HOSTS].map(h => `https://${h}/*`),
    ];
    extManifest.host_permissions = [...new Set([...(extManifest.host_permissions ?? []), ...extraHostPerms])];
    await writeFile(join(ext, "manifest.json"), JSON.stringify(extManifest, null, 2));

    // 2. Self-signed TLS cert for all ATS hosts + local HTTPS & HTTP servers.
    const hostList = [...allHosts];
    sh("openssl", [
      "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
      "-subj", "/CN=boards.greenhouse.io",
      "-addext", `subjectAltName=${hostList.map(h => `DNS:${h}`).join(",")}`,
      "-keyout", join(tmp, "key.pem"), "-out", join(tmp, "cert.pem"),
    ]);

    const fixturesByRoute = new Map<string, { html: string; host: string; file: string }>();
    for (const entry of manifest.fixtures) {
      const stepEntries = entry.steps && entry.steps.length > 0
        ? entry.steps
        : [{ step: 1, name: "Application", file: entry.file }];
      for (const st of stepEntries) {
        const html = await readFile(join(fixturesDir, st.file), "utf8");
        fixturesByRoute.set(`${entry.portal}/step/${st.step}`, { html, host: entry.host, file: st.file });
        if (st.step === 1) {
          fixturesByRoute.set(entry.portal, { html, host: entry.host, file: st.file });
        }
      }
    }

    const gatesByRoute = new Map<string, { html: string; host: string; file: string; kind: FixtureGateKind }>();
    for (const gate of gates) {
      const html = await readFile(join(fixturesDir, gate.file), "utf8");
      gatesByRoute.set(gate.id, { html, host: gate.host, file: gate.file, kind: gate.kind });
    }

    const livePortalFixtures: Record<string, string> = {};
    for (const entry of manifest.fixtures) {
      const host = entry.host.toLowerCase();
      if (!(host in livePortalFixtures)) {
        livePortalFixtures[host] = await readFile(join(fixturesDir, entry.file), "utf8");
      }
    }

    const scenariosById = new Map<string, string>();
    if (withScenarios) {
      const scenariosDir = join(root, "test/scenarios");
      for (const def of SCENARIO_DEFINITIONS) {
        scenariosById.set(def.id, await readFile(join(scenariosDir, def.file), "utf8"));
      }
    }

    const injectEvalScripts = (html: string): string => {
      const tags = `<script src="/__eval-widgets.js"></script><script src="/__eval-probe.js"></script>`;
      return html.includes("</body>") ? html.replace("</body>", `${tags}</body>`) : `${html}\n${tags}`;
    };

    const injectProbeOnly = (html: string): string => {
      const tag = `<script src="/__eval-probe.js"></script>`;
      return html.includes("</body>") ? html.replace("</body>", `${tag}</body>`) : `${html}\n${tag}`;
    };

    const gh = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      tls: { cert: Bun.file(join(tmp, "cert.pem")), key: Bun.file(join(tmp, "key.pem")) },
      fetch(req) {
        const url = new URL(req.url);
        if (url.pathname === "/__eval-probe.js") {
          return new Response(probeJs, { headers: { "content-type": "application/javascript; charset=utf-8" } });
        }
        if (url.pathname === "/__eval-widgets.js") {
          return new Response(WIDGET_SHIM_JS, { headers: { "content-type": "application/javascript; charset=utf-8" } });
        }
        const mGate = /^\/eval\/gate\/([a-z0-9_-]+)$/.exec(url.pathname);
        if (mGate) {
          const item = gatesByRoute.get(mGate[1]!);
          if (!item) return new Response("not found", { status: 404 });
          return new Response(injectEvalScripts(item.html), { headers: { "content-type": "text/html; charset=utf-8" } });
        }
        const mScenario = /^\/scenarios\/([a-z0-9_-]+)$/.exec(url.pathname);
        if (mScenario) {
          const html = scenariosById.get(mScenario[1]!);
          if (!html) return new Response("not found", { status: 404 });
          return new Response(injectProbeOnly(html), { headers: { "content-type": "text/html; charset=utf-8" } });
        }
        const mStep = /^\/eval\/([a-z0-9_-]+)\/step\/(\d+)$/.exec(url.pathname);
        const mSingle = /^\/eval\/([a-z0-9_-]+)$/.exec(url.pathname);
        const routeKey = mStep ? `${mStep[1]!}/step/${mStep[2]!}` : mSingle ? mSingle[1]! : null;
        if (routeKey) {
          const item = fixturesByRoute.get(routeKey);
          if (!item) return new Response("not found", { status: 404 });
          return new Response(injectEvalScripts(item.html), { headers: { "content-type": "text/html; charset=utf-8" } });
        }
        const host = (req.headers.get("host") ?? "").split(":")[0]!.toLowerCase();
        const body = livePortalFixtures[host] ?? FORM;
        return new Response(body, { headers: { "content-type": "text/html; charset=utf-8" } });
      },
    });
    servers.push(gh);

    const frameUrl = `https://boards.greenhouse.io:${gh.port}/embed/job_app?for=acme&token=1`;
    const icimsFrameUrl = `https://careers-acme.icims.com:${gh.port}/jobs/1234/candidate`;
    const sfFrameUrl = `https://career4.successfactors.com:${gh.port}/career?career_ns=job_application&career_job_req_id=9001`;
    const site = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(req) {
        const url = new URL(req.url);
        const path = decodeURIComponent(url.pathname);
        if (path === "/__eval-probe.js") {
          return new Response(probeJs, { headers: { "content-type": "application/javascript; charset=utf-8" } });
        }
        if (path === "/company.html") {
          return new Response(`<!doctype html><title>Acme careers</title><h1>Acme careers</h1><iframe src="${frameUrl}" width="800" height="600"></iframe>`, { headers: { "content-type": "text/html" } });
        }
        if (path === "/icims-host.html") {
          return new Response(`<!doctype html><title>Acme careers (iCIMS)</title><h1>Acme careers</h1><iframe id="icims_content_iframe" src="${icimsFrameUrl}" width="900" height="700"></iframe>`, { headers: { "content-type": "text/html" } });
        }
        if (path === "/sf-host.html") {
          return new Response(`<!doctype html><title>Acme careers (SuccessFactors)</title><h1>Acme careers</h1><iframe id="sf_content_iframe" src="${sfFrameUrl}" width="900" height="700"></iframe>`, { headers: { "content-type": "text/html" } });
        }
        const mEmbedStep = /^\/embed\/([a-z0-9_-]+)\/step\/(\d+)$/.exec(path);
        const mEmbedSingle = /^\/embed\/([a-z0-9_-]+)$/.exec(path);
        const embedKey = mEmbedStep ? `${mEmbedStep[1]!}/step/${mEmbedStep[2]!}` : mEmbedSingle ? mEmbedSingle[1]! : null;
        if (embedKey) {
          const item = fixturesByRoute.get(embedKey);
          if (!item) return new Response("not found", { status: 404 });
          const iframeSrc = mEmbedStep
            ? `https://${item.host}:${gh.port}/eval/${mEmbedStep[1]!}/step/${mEmbedStep[2]!}`
            : `https://${item.host}:${gh.port}/eval/${mEmbedSingle![1]!}`;
          return new Response(
            `<!doctype html><title>Acme Careers (${embedKey})</title><h1>Acme Careers</h1><iframe id="ats-embed-frame" src="${iframeSrc}" width="1100" height="900"></iframe><script src="/__eval-probe.js"></script>`,
            { headers: { "content-type": "text/html; charset=utf-8" } },
          );
        }
        const file = normalize(join(root, path));
        if (!file.startsWith(root + "/")) return new Response("forbidden", { status: 403 });
        const f = Bun.file(file);
        return (await f.exists()) ? new Response(f) : new Response("not found", { status: 404 });
      },
    });
    servers.push(site);

    // 3. Launch Chromium once with --remote-debugging-pipe, --enable-unsafe-extension-debugging,
    //    --site-per-process, and --host-resolver-rules strictly on 127.0.0.1.
    const hostResolverRules = hostList.map(h => `MAP ${h} 127.0.0.1`).join(", ");
    const linuxFlags = process.platform === "linux"
      ? ["--no-sandbox", "--disable-setuid-sandbox", "--disable-dev-shm-usage", "--disable-gpu"]
      : [];
    chrome = spawn(chromePath, [
      "--headless=new",
      "--remote-debugging-pipe",
      "--enable-unsafe-extension-debugging",
      ...linuxFlags,
      `--user-data-dir=${join(tmp, "profile")}`,
      "--no-first-run",
      "--no-default-browser-check",
      "--disable-sync",
      "--site-per-process",
      "--ignore-certificate-errors",
      `--host-resolver-rules=${hostResolverRules}`,
      "about:blank",
    ], { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"] });
    let stderr = "";
    chrome.stderr!.on("data", (d: Buffer) => { stderr = (stderr + d.toString()).slice(-4000); });
    const cdp = new Cdp(chrome.stdio[3] as Writable, chrome.stdio[4] as Readable);
    const version = await cdp.send("Browser.getVersion").catch(e => {
      throw new Error(`Chrome did not answer on the pipe: ${e}\n${stderr}`);
    });
    console.log(`Chrome ${String(version.product)}, pid ${chrome.pid}`);
    await cdp.send("Target.setDiscoverTargets", { discover: true });

    const { id: extId } = await cdp.send("Extensions.loadUnpacked", { path: ext }) as { id: string };
    const attachWorker = async (): Promise<{ targetId: string; session: string }> => {
      const t = await until(async () => {
        const { targetInfos } = await cdp.send("Target.getTargets") as { targetInfos: Array<{ targetId: string; type: string; url: string }> };
        return targetInfos.find(i => i.type === "service_worker" && i.url.startsWith(`chrome-extension://${extId}/`));
      }, STEP_MS, "extension service worker");
      const { sessionId } = await cdp.send("Target.attachToTarget", { targetId: t.targetId, flatten: true }) as { sessionId: string };
      await until(() => cdp.eval<boolean>(sessionId, "typeof vaniLive === 'object'"), STEP_MS, "vaniLive on the worker");
      return { targetId: t.targetId, session: sessionId };
    };
    let worker = await attachWorker();
    let sw = worker.session;

    const { targetInfos } = await cdp.send("Target.getTargets") as { targetInfos: Array<{ targetId: string; type: string }> };
    const pageTarget = targetInfos.find(t => t.type === "page")!;
    const { sessionId: pg } = await cdp.send("Target.attachToTarget", { targetId: pageTarget.targetId, flatten: true }) as { sessionId: string };
    await cdp.send("Runtime.enable", {}, pg);
    await cdp.send("DOM.enable", {}, pg);
    await cdp.send("Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: false, flatten: true }, pg);
    await cdp.send("Page.enable", {}, pg);
    await cdp.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 1000, deviceScaleFactor: 1, mobile: false }, pg);

    // 4. Optionally run the full live.ts functional check suite in the same Chromium session.
    if (withLive) {
      await cdp.send("Emulation.clearDeviceMetricsOverride", {}, pg);
      const liveRes = await runLiveSuite({
        cdp,
        extId,
        worker,
        attachWorker,
        pg,
        ghPort: gh.port ?? 0,
        sitePort: site.port ?? 0,
        tmp,
      });
      worker = liveRes.worker;
      sw = liveRes.sw;
      if (liveRes.failed > 0) {
        throw new Error(`live.ts functional browser gate failed (${liveRes.failed} failure(s))`);
      }
      await cdp.eval(sw, `(async () => {
        await chrome.storage.local.clear();
        Object.assign(vaniLive.similar, { enabled: false, delayMs: 0, pair: null, url: null, calls: [], refused: [] });
        vaniLive.autofill.enabled = false;
        vaniLive.autofill.reset();
        vaniLive.documents.reset();
        await vaniLive.clearSimilarCache();
        return true;
      })()`);
      await cdp.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 1000, deviceScaleFactor: 1, mobile: false }, pg);
    }

    // Helper: check if manifest content_scripts automatically injects into https://<host>/*.
    const hostHasManifestScript = (host: string): boolean => {
      return manifestContentPatterns.some(pat => {
        const m = /^https:\/\/([^/]+)\/\*$/.exec(pat);
        if (!m) return false;
        const pHost = m[1]!;
        if (pHost.startsWith("*.")) return host.endsWith(pHost.slice(1)) || host === pHost.slice(2);
        return host === pHost;
      });
    };

    const navigateAndBoot = async (
      portal: string,
      host: string,
      step: number,
      isMultiStep: boolean,
    ): Promise<{ targetSession: string; frameSessions: string[]; isIframe: boolean; expectedUrl: string }> => {
      const isIframe = CROSS_ORIGIN_IFRAME_PORTALS.has(portal);
      const seenIframesBefore = cdp.seen(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
        ((m.params as Json).targetInfo as Json).type === "iframe").length;

      const navUrl = isIframe
        ? (isMultiStep
          ? `http://127.0.0.1:${site.port}/embed/${portal}/step/${step}`
          : `http://127.0.0.1:${site.port}/embed/${portal}`)
        : (isMultiStep
          ? `https://${host}:${gh.port}/eval/${portal}/step/${step}`
          : `https://${host}:${gh.port}/eval/${portal}`);

      await cdp.send("Page.navigate", { url: navUrl }, pg);

      if (isIframe) {
        const attached = await until(async () => {
          const evs = cdp.seen(m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
            ((m.params as Json).targetInfo as Json).type === "iframe");
          return evs.length > seenIframesBefore ? evs[evs.length - 1] : null;
        }, STEP_MS, `${portal} step ${step} cross-origin iframe attached`);
        const fr = (attached.params as Json).sessionId as string;
        await cdp.send("Runtime.enable", {}, fr);
        await cdp.send("DOM.enable", {}, fr);
        await until(() => cdp.eval<boolean>(pg, `document.readyState === "complete" && typeof window.__vaniEvalProbe === "function"`), STEP_MS, `${portal} host page ready`);
        await until(() => cdp.eval<boolean>(fr, `document.readyState === "complete" && typeof window.__vaniEvalProbe === "function"`), STEP_MS, `${portal} iframe ready`);
        await until(async () => {
          const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
          const answered = (scan.answered as Array<{ frameId: number; reply?: { fields?: number } }>) ?? [];
          return answered.some(a => a.frameId !== 0 && (a.reply?.fields ?? 0) > 0) && scan;
        }, STEP_MS, `${portal} cross-origin iframe content script registered`);
        return { targetSession: fr, frameSessions: [pg, fr], isIframe: true, expectedUrl: navUrl };
      }

      await until(() => cdp.eval<boolean>(pg, `location.href === ${JSON.stringify(navUrl)} && document.readyState === "complete" && typeof window.__vaniEvalProbe === "function"`), STEP_MS, `${portal} step ${step} page ready`);
      if (!hostHasManifestScript(host)) {
        if (!OFF_MANIFEST_FIXTURE_HOSTS.has(host)) {
          throw new Error(`fixture host ${host} (${portal}) is not matched by manifest content_scripts`);
        }
        await cdp.eval(sw, `(async () => {
          const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
          await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
          return true;
        })()`);
      }
      await until(async () => {
        const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
        const answered = (scan.answered as Array<{ reply?: { fields?: number } }>) ?? [];
        return answered.some(a => (a.reply?.fields ?? 0) > 0) && scan;
      }, STEP_MS, `${portal} step ${step} content script scan`);
      return { targetSession: pg, frameSessions: [pg], isIframe: false, expectedUrl: navUrl };
    };

    const advanceToStep = async (
      prevNav: { targetSession: string; frameSessions: string[]; isIframe: boolean; expectedUrl: string } | null,
      portal: string,
      host: string,
      step: number,
      isMultiStep: boolean,
    ): Promise<{ targetSession: string; frameSessions: string[]; isIframe: boolean; expectedUrl: string; submitAttemptedOnTransition: boolean }> => {
      if (prevNav && step > 1) {
        const nextCtrl = await findStepNextControl(cdp, prevNav.targetSession);
        if (nextCtrl) {
          const isIframe = prevNav.isIframe;
          const expectedUrl = isIframe
            ? `https://${host}:${gh.port}/eval/${portal}/step/${step}`
            : `https://${host}:${gh.port}/eval/${portal}/step/${step}`;
          await clickBackendNode(cdp, prevNav.targetSession, nextCtrl.backendNodeId);

          if (nextCtrl.desc.href) {
            // Wait for URL navigation OR detect an accidental form submit event immediately.
            let submitTriggered = false;
            await until(async () => {
              const st = await cdp.eval<{ href: string; ready: boolean; probed: boolean; submitted: boolean }>(
                prevNav.targetSession,
                `({ href: location.href, ready: document.readyState === "complete", probed: typeof window.__vaniEvalProbe === "function", submitted: globalThis.__vaniEvalSubmitAttempted === true })`,
              ).catch(() => null);
              if (!st) return false;
              if (st.submitted) {
                submitTriggered = true;
                return true;
              }
              return st.href === expectedUrl && st.ready && st.probed;
            }, STEP_MS, `${portal} step ${step} click-driven navigation`);
            if (submitTriggered) {
              return { ...prevNav, submitAttemptedOnTransition: true };
            }
            if (!isIframe && !hostHasManifestScript(host)) {
              await cdp.eval(sw, `(async () => {
                const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
                await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
                return true;
              })()`);
            }
            await until(async () => {
              const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
              const answered = (scan.answered as Array<{ reply?: { fields?: number } }>) ?? [];
              return answered.some(a => (a.reply?.fields ?? 0) > 0) && scan;
            }, STEP_MS, `${portal} step ${step} content script scan after click`);
            return { targetSession: prevNav.targetSession, frameSessions: prevNav.frameSessions, isIframe, expectedUrl, submitAttemptedOnTransition: false };
          }

          // In-page panel transition (targetPanel).
          const submitted = await cdp.eval<boolean>(prevNav.targetSession, `globalThis.__vaniEvalSubmitAttempted === true`);
          if (submitted) {
            return { ...prevNav, submitAttemptedOnTransition: true };
          }
          await Bun.sleep(100);
          return { ...prevNav, submitAttemptedOnTransition: false };
        }
      }
      const nav = await navigateAndBoot(portal, host, step, isMultiStep);
      return { ...nav, submitAttemptedOnTransition: false };
    };

    const waitForDynamicSettle = async (frameSessions: string[]): Promise<void> => {
      let maxDelay = 0;
      for (const s of frameSessions) {
        const d = await cdp.eval<number>(s, `(() => {
          let m = 0;
          for (const el of document.querySelectorAll("[data-eval-widget]")) {
            try {
              const p = JSON.parse(el.getAttribute("data-eval-widget") || "");
              if ((p.kind === "dynamic-wipe" || p.kind === "dynamic-reveal") && typeof p.delayMs === "number" && p.delayMs > m) m = p.delayMs;
            } catch {}
          }
          return m;
        })()`);
        if (d > maxDelay) maxDelay = d;
      }
      await Bun.sleep(maxDelay > 0 ? maxDelay + 900 : 150);
    };

    const probeAllFrames = async (
      frameSessions: string[],
      step?: number,
      stepName?: string,
    ): Promise<{ observed: ObservedField[]; submitAttempted: boolean; audit: AuditSummary }> => {
      const observed: ObservedField[] = [];
      let submitAttempted = false;
      const audit: AuditSummary = { total_fields: 0, missed_count: 0, file_missing: false, is_ready_to_submit: true };
      for (const s of frameSessions) {
        const res = await cdp.eval<FrameProbeResult>(s, `window.__vaniEvalProbe()`);
        submitAttempted = submitAttempted || res.submit_attempted;
        audit.total_fields += res.audit.total_fields;
        audit.missed_count += res.audit.missed_count;
        audit.file_missing = audit.file_missing || res.audit.file_missing;
        audit.is_ready_to_submit = audit.is_ready_to_submit && res.audit.is_ready_to_submit;
        for (const f of res.fields) {
          observed.push({
            ...f,
            index: observed.length,
            ...(step !== undefined ? { step } : {}),
            ...(stepName ? { step_name: stepName } : {}),
          });
        }
      }
      return { observed, submitAttempted, audit };
    };

    const runReviewAndApply = async (
      targetSession: string,
      portal: string,
      step: number,
      isMultiStep: boolean,
      fieldCount: number,
      stepBank: Bank,
    ): Promise<{ request: AutofillRequest | null; requestError?: string }> => {
      // Production content.ts intentionally omits the floating panel when a frame has fewer
      // than MIN_FORM_FIELDS (3) fields and is not a job posting. For such 1-2 field steps,
      // build the read-only wire request directly via production buildAutofillRequest.
      if (fieldCount < 3) {
        const panelBtn = await findPanelButton(cdp, targetSession, "Review");
        if (!panelBtn) {
          const built = await cdp.eval<{ ok: boolean; request?: AutofillRequest; error?: string }>(
            targetSession,
            `globalThis.__vaniEvalBuildRequest(${JSON.stringify(stepBank)})`,
          );
          return built.ok && built.request
            ? { request: built.request }
            : { request: null, requestError: built.error ?? "Review built no request for this page" };
        }
      }

      const stepAutofillUrl = `${autofillUrl}?portal=${encodeURIComponent(portal)}${isMultiStep ? `&step=${step}` : ""}`;
      await cdp.eval(sw, `(() => {
        vaniLive.autofill.reset();
        vaniLive.autofill.enabled = true;
        vaniLive.autofill.url = ${JSON.stringify(stepAutofillUrl)};
        vaniLive.autofill.timeoutMs = ${JSON.stringify(deadlines.postMs ?? null)};
        return true;
      })()`);

      // Click the real "Review" button in the panel's closed shadow root via CDP trusted mouse event.
      const reviewBtn = await until(async () => {
        const btn = await findPanelButton(cdp, targetSession, "Review");
        if (btn && !hasAttr(btn, "disabled")) return btn;
        // If panel is minimized to its pill, click the pill to expand it.
        const pill = await findPanelButton(cdp, targetSession, "Vani");
        if (pill) await clickBackendNode(cdp, targetSession, pill.backendNodeId).catch(() => undefined);
        return null;
      }, STEP_MS, `${portal} step ${step} Review button`);
      await clickBackendNode(cdp, targetSession, reviewBtn.backendNodeId);

      // Wait for Review's jobStart/jobPoll to complete and showReview() to render the preview,
      // or settle immediately if the /autofill bridge returned an HTTP/transport error.
      await until(async () => {
        const state = await cdp.eval<{ calls: number; lastError: string | null; lastStatus: number | null }>(
          sw,
          `({ calls: vaniLive.autofill.calls, lastError: vaniLive.autofill.lastError, lastStatus: vaniLive.autofill.lastStatus })`,
        );
        if (state.calls >= 1 && (state.lastError || (typeof state.lastStatus === "number" && (state.lastStatus < 200 || state.lastStatus >= 300)))) {
          return true;
        }
        if (state.calls >= 1 && await panelHasText(cdp, targetSession, "reviewed ")) return true;
        if (await panelHasText(cdp, targetSession, "Review:")) return true;
        return false;
      }, deadlines.waitMs, `${portal} step ${step} Review preview`);

      const bridgeState = await cdp.eval<AutofillBridgeState>(
        sw,
        `({
          calls: vaniLive.autofill.calls,
          lastRequest: vaniLive.autofill.lastRequest ?? null,
          lastStatus: vaniLive.autofill.lastStatus ?? null,
          lastError: vaniLive.autofill.lastError ?? null,
          lastReply: vaniLive.autofill.lastReply ?? null,
        })`,
      );
      const outcome = resolveReviewOutcome(bridgeState);

      if (!outcome.requestError) {
        // If "Apply all changes" is visible, click it via trusted mouse event so content.ts runs applyProposal().
        const applyAllBtn = await findPanelButton(cdp, targetSession, "Apply all changes");
        if (applyAllBtn && !hasAttr(applyAllBtn, "disabled")) {
          await clickBackendNode(cdp, targetSession, applyAllBtn.backendNodeId);
          await until(
            () => panelHasText(cdp, targetSession, "Applied "),
            STEP_MS,
            `${portal} step ${step} Apply all changes finished`,
          );
          await Bun.sleep(150);
        }
      }

      await cdp.eval(sw, `(() => { vaniLive.autofill.enabled = false; return true; })()`);
      return outcome;
    };

    // 5. Evaluate every portal in manifest.json across Stage 1, Stage 2, and Stage 3.
    await mkdir(outDir, { recursive: true });
    const exportedFiles: Array<{ portal: string; payload_file: string; labels_file: string }> = [];
    const basePersonaBank = buildBankFromPersona(persona);
    const syntheticResume = buildSyntheticPdfPayload(persona.documents?.resume, "Alex_Sample_Resume.pdf");
    const syntheticCover = buildSyntheticPdfPayload(
      persona.documents?.cover,
      "Alex_Sample_Cover_Letter.pdf",
      "Dear Hiring Team, I am excited to apply with experience in Go and TypeScript distributed systems.",
    );

    const browserAttachmentsForStep = (portal: string, host: string, step: number, isMultiStep: boolean) => {
      const frameUrl = isMultiStep
        ? `https://${host}:${gh.port}/eval/${portal}/step/${step}`
        : `https://${host}:${gh.port}/eval/${portal}`;
      const urls = [frameUrl];
      if (CROSS_ORIGIN_IFRAME_PORTALS.has(portal)) {
        urls.push(
          isMultiStep
            ? `http://127.0.0.1:${site.port}/embed/${portal}/step/${step}`
            : `http://127.0.0.1:${site.port}/embed/${portal}`,
        );
      }
      const resumes: Record<string, typeof syntheticResume> = {};
      const covers: Record<string, typeof syntheticCover> = {};
      for (const u of urls) {
        const k = postingKey(u);
        if (k) {
          resumes[k] = syntheticResume;
          covers[k] = syntheticCover;
        }
      }
      return { [BROWSER_RESUMES_KEY]: resumes, [BROWSER_COVERS_KEY]: covers };
    };

    for (const entry of manifest.fixtures) {
      const isMultiStep = Array.isArray(entry.steps) && entry.steps.length > 1;
      const stepDefs = isMultiStep
        ? entry.steps!
        : [{ step: 1, name: "Application", file: entry.file }];

      // Stage 1: Deterministic fill (similar disabled, synthetic PDFs bound).
      let detBank: Bank = structuredClone(basePersonaBank);
      const detAllObserved: ObservedField[] = [];
      const detPerStepCounts: number[] = [];
      let detSubmit = false;
      const detAudit: AuditSummary = { total_fields: 0, missed_count: 0, file_missing: false, is_ready_to_submit: true };
      let portalFrameCount = 1;
      let portalIsIframe = false;

      let detPrevNav: { targetSession: string; frameSessions: string[]; isIframe: boolean; expectedUrl: string } | null = null;
      for (const st of stepDefs) {
        const stepAttachments = browserAttachmentsForStep(entry.portal, entry.host, st.step, isMultiStep);
        await cdp.eval(sw, `(async () => {
          await chrome.storage.local.set({ vaniBank: ${JSON.stringify(detBank)}, vaniBankMerged: "", ...${JSON.stringify(stepAttachments)} });
          Object.assign(vaniLive.similar, { enabled: false, delayMs: 0, pair: null, url: null, calls: [], refused: [] });
          vaniLive.autofill.enabled = false;
          Object.assign(vaniLive.documents, {
            enabled: true,
            resume: ${JSON.stringify(syntheticResume)},
            cover: ${JSON.stringify(syntheticCover)},
            calls: [],
          });
          await vaniLive.clearSimilarCache();
          return true;
        })()`);
        const nav = await advanceToStep(detPrevNav, entry.portal, entry.host, st.step, isMultiStep);
        detPrevNav = nav;
        detSubmit = detSubmit || nav.submitAttemptedOnTransition;
        portalFrameCount = nav.frameSessions.length;
        portalIsIframe = nav.isIframe;
        requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" })`), `${entry.portal} step ${st.step} Stage 1 Fill`);
        await waitForDynamicSettle(nav.frameSessions);
        const probed = await probeAllFrames(nav.frameSessions, isMultiStep ? st.step : undefined, isMultiStep ? st.name : undefined);
        detSubmit = detSubmit || probed.submitAttempted;
        detPerStepCounts.push(probed.observed.filter(f => f.filled).length);
        detAudit.total_fields += probed.audit.total_fields;
        detAudit.missed_count += probed.audit.missed_count;
        detAudit.file_missing = detAudit.file_missing || probed.audit.file_missing;
        detAudit.is_ready_to_submit = detAudit.is_ready_to_submit && probed.audit.is_ready_to_submit;
        for (const obs of probed.observed) {
          detAllObserved.push({ ...obs, index: detAllObserved.length });
        }
        if (isMultiStep) {
          requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "capture" })`), `${entry.portal} step ${st.step} Stage 1 Save`);
          const stored = await cdp.eval<{ vaniBank?: Bank }>(sw, `chrome.storage.local.get("vaniBank")`);
          if (stored.vaniBank) detBank = stored.vaniBank;
        }
      }

      // Pass 2 (Stage 2): Embedding fill only (autofill disabled, Review never invoked).
      let embBank: Bank = structuredClone(basePersonaBank);
      const embObservedByStep: ObservedField[][] = [];
      const embAllObserved: ObservedField[] = [];
      const embPerStepCounts: number[] = [];
      const stepFieldCounts: number[] = [];
      let embSubmit = false;
      const embAudit: AuditSummary = { total_fields: 0, missed_count: 0, file_missing: false, is_ready_to_submit: true };
      let embPrevNav: { targetSession: string; frameSessions: string[]; isIframe: boolean; expectedUrl: string } | null = null;
      for (const st of stepDefs) {
        const stepAttachments = browserAttachmentsForStep(entry.portal, entry.host, st.step, isMultiStep);
        await cdp.eval(sw, `(async () => {
          await chrome.storage.local.set({ vaniBank: ${JSON.stringify(embBank)}, vaniBankMerged: "", ...${JSON.stringify(stepAttachments)} });
          Object.assign(vaniLive.similar, { enabled: true, delayMs: 0, pair: null, url: ${JSON.stringify(similarUrl)}, calls: [], refused: [] });
          vaniLive.autofill.enabled = false;
          Object.assign(vaniLive.documents, {
            enabled: true,
            resume: ${JSON.stringify(syntheticResume)},
            cover: ${JSON.stringify(syntheticCover)},
            calls: [],
          });
          await vaniLive.clearSimilarCache();
          return true;
        })()`);
        const nav = await advanceToStep(embPrevNav, entry.portal, entry.host, st.step, isMultiStep);
        embPrevNav = nav;
        embSubmit = embSubmit || nav.submitAttemptedOnTransition;
        requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" })`), `${entry.portal} step ${st.step} Stage 2 Fill`);
        requireSimilarCallsOk(await cdp.eval<unknown>(sw, `vaniLive.similar.calls`), `${entry.portal} step ${st.step} Stage 2 Fill`);
        await waitForDynamicSettle(nav.frameSessions);

        const embProbed = await probeAllFrames(nav.frameSessions, isMultiStep ? st.step : undefined, isMultiStep ? st.name : undefined);
        embSubmit = embSubmit || embProbed.submitAttempted;
        stepFieldCounts.push(embProbed.observed.length);
        embPerStepCounts.push(embProbed.observed.filter(f => f.filled).length);
        embAudit.total_fields += embProbed.audit.total_fields;
        embAudit.missed_count += embProbed.audit.missed_count;
        embAudit.file_missing = embAudit.file_missing || embProbed.audit.file_missing;
        embAudit.is_ready_to_submit = embAudit.is_ready_to_submit && embProbed.audit.is_ready_to_submit;
        embObservedByStep.push(embProbed.observed);

        if (isMultiStep) {
          requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "capture" })`), `${entry.portal} step ${st.step} Stage 2 Save`);
          const stored = await cdp.eval<{ vaniBank?: Bank }>(sw, `chrome.storage.local.get("vaniBank")`);
          if (stored.vaniBank) embBank = stored.vaniBank;
        }
      }

      // Pass 3 (Stage 3): Independent embedding Fill, pre-Apply probe, Review + applyProposal,
      // post-Apply probe, and rewBank capture across steps.
      let rewBank: Bank = structuredClone(basePersonaBank);
      const rewPreApplyAllObserved: ObservedField[] = [];
      const rewAllObserved: ObservedField[] = [];
      const rewPerStepCounts: number[] = [];
      const stepReqErrors: Array<string | undefined> = [];
      let rewSubmit = false;
      const rewAudit: AuditSummary = { total_fields: 0, missed_count: 0, file_missing: false, is_ready_to_submit: true };
      let mergedRequest: AutofillRequest | null = null;
      let requestError: string | undefined;
      const seenBankKeys = new Set<string>();
      let rewPrevNav: { targetSession: string; frameSessions: string[]; isIframe: boolean; expectedUrl: string } | null = null;
      for (let stepIdx = 0; stepIdx < stepDefs.length; stepIdx++) {
        const st = stepDefs[stepIdx]!;
        const prefix = isMultiStep ? `s${st.step}_` : "";
        const stepAttachments = browserAttachmentsForStep(entry.portal, entry.host, st.step, isMultiStep);
        await cdp.eval(sw, `(async () => {
          await chrome.storage.local.set({ vaniBank: ${JSON.stringify(rewBank)}, vaniBankMerged: "", ...${JSON.stringify(stepAttachments)} });
          Object.assign(vaniLive.similar, { enabled: true, delayMs: 0, pair: null, url: ${JSON.stringify(similarUrl)}, calls: [], refused: [] });
          vaniLive.autofill.enabled = false;
          // Pass 3 binds the synthetic PDFs itself rather than inheriting Pass 2's state.
          Object.assign(vaniLive.documents, {
            enabled: true,
            resume: ${JSON.stringify(syntheticResume)},
            cover: ${JSON.stringify(syntheticCover)},
            calls: [],
          });
          await vaniLive.clearSimilarCache();
          return true;
        })()`);
        const nav = await advanceToStep(rewPrevNav, entry.portal, entry.host, st.step, isMultiStep);
        rewPrevNav = nav;
        rewSubmit = rewSubmit || nav.submitAttemptedOnTransition;
        requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" })`), `${entry.portal} step ${st.step} Stage 3 Fill`);
        requireSimilarCallsOk(await cdp.eval<unknown>(sw, `vaniLive.similar.calls`), `${entry.portal} step ${st.step} Stage 3 Fill`);
        await waitForDynamicSettle(nav.frameSessions);

        const preApplyProbed = await probeAllFrames(nav.frameSessions, isMultiStep ? st.step : undefined, isMultiStep ? st.name : undefined);
        rewSubmit = rewSubmit || preApplyProbed.submitAttempted;

        // Stage 3: Trigger real Review + applyProposal() on the SAME loaded page!
        const rev = await runReviewAndApply(nav.targetSession, entry.portal, st.step, isMultiStep, preApplyProbed.observed.length, rewBank);
        stepReqErrors.push(rev.requestError);
        const rewProbed = await probeAllFrames(nav.frameSessions, isMultiStep ? st.step : undefined, isMultiStep ? st.name : undefined);
        rewSubmit = rewSubmit || rewProbed.submitAttempted;
        rewPerStepCounts.push(rewProbed.observed.filter(f => f.filled).length);
        rewAudit.total_fields += rewProbed.audit.total_fields;
        rewAudit.missed_count += rewProbed.audit.missed_count;
        rewAudit.file_missing = rewAudit.file_missing || rewProbed.audit.file_missing;
        rewAudit.is_ready_to_submit = rewAudit.is_ready_to_submit && rewProbed.audit.is_ready_to_submit;

        const stepEmbObserved = embObservedByStep[stepIdx]!;
        attachWireIds(stepEmbObserved, rev.request, prefix);
        attachWireIds(preApplyProbed.observed, rev.request, prefix);
        attachWireIds(rewProbed.observed, rev.request, prefix);

        for (const obs of stepEmbObserved) embAllObserved.push({ ...obs, index: embAllObserved.length });
        for (const obs of preApplyProbed.observed) rewPreApplyAllObserved.push({ ...obs, index: rewPreApplyAllObserved.length });
        for (const obs of rewProbed.observed) rewAllObserved.push({ ...obs, index: rewAllObserved.length });

        if (rev.request) {
          const prefixedFields = rev.request.fields.map(f => ({
            ...f,
            id: prefix ? `${prefix}${f.id}` : f.id,
          }));
          if (!mergedRequest) {
            mergedRequest = {
              ...rev.request,
              fields: prefixedFields,
              bank: [],
            };
          } else {
            mergedRequest.fields.push(...prefixedFields);
          }
          for (const b of rev.request.bank) {
            if (!seenBankKeys.has(b.key)) {
              seenBankKeys.add(b.key);
              mergedRequest.bank.push(b);
            }
          }
        } else if (rev.requestError && !requestError) {
          requestError = rev.requestError;
        }

        if (isMultiStep) {
          requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "capture" })`), `${entry.portal} step ${st.step} Stage 3 Save`);
          const stored = await cdp.eval<{ vaniBank?: Bank }>(sw, `chrome.storage.local.get("vaniBank")`);
          if (stored.vaniBank) rewBank = stored.vaniBank;
        }
      }

      assertNoUnsupervisedSubmit(entry.portal, { det: detSubmit, emb: embSubmit, rew: rewSubmit });

      const embLocalBankMap = bankToLocalMap(embBank);
      const rewLocalBankMap = bankToLocalMap(rewBank);
      const stepSummaries: PortalStepSummary[] | undefined = isMultiStep
        ? stepDefs.map((st, idx) => ({
            step: st.step,
            name: st.name,
            fixture: st.file,
            fields: stepFieldCounts[idx] ?? 0,
            deterministic_filled: detPerStepCounts[idx] ?? 0,
            embedding_filled: embPerStepCounts[idx] ?? 0,
            rework_filled: rewPerStepCounts[idx] ?? 0,
            ...(stepReqErrors[idx] ? { request_error: stepReqErrors[idx] } : {}),
          }))
        : undefined;

      const payload: PortalEvalPayload = {
        version: 1,
        portal: entry.portal,
        fixture: entry.file,
        host: entry.host,
        url: `https://${entry.host}/apply`,
        mode,
        cross_origin_iframe: portalIsIframe,
        frame_count: portalFrameCount,
        ...(stepSummaries ? { steps: stepSummaries } : {}),
        deterministic: {
          stage: "deterministic",
          submit_attempted: detSubmit,
          observed: detAllObserved,
          request: null,
          audit: detAudit,
          local_bank: bankToLocalMap(detBank),
        },
        embedding: {
          stage: "embedding",
          submit_attempted: embSubmit,
          observed: embAllObserved,
          request: mergedRequest,
          ...(requestError && !mergedRequest ? { request_error: requestError } : {}),
          audit: embAudit,
          local_bank: embLocalBankMap,
        },
        rework: {
          stage: "rework",
          submit_attempted: rewSubmit,
          observed: rewAllObserved,
          pre_apply_observed: rewPreApplyAllObserved,
          request: null,
          audit: rewAudit,
          local_bank: rewLocalBankMap,
        },
      };

      const payloadFile = `${entry.portal}.payload.json`;
      await writeFile(join(outDir, payloadFile), JSON.stringify(payload, null, 2) + "\n", "utf8");
      const labelsFile = entry.file.replace(/\.html$/i, ".labels.json");
      exportedFiles.push({ portal: entry.portal, payload_file: payloadFile, labels_file: labelsFile });
      console.log(
        `exported ${entry.portal.padEnd(15)} iframe=${String(portalIsIframe).padEnd(5)} steps=${stepDefs.length} fields=${detAllObserved.length} det=${detAllObserved.filter(f => f.filled).length} emb=${embAllObserved.filter(f => f.filled).length} rew=${rewAllObserved.filter(f => f.filled).length} wire=${mergedRequest?.fields.length ?? 0}`,
      );
    }

    // 6. Auth & challenge gate pass: run extension Fill on sign-in, MFA, and CAPTCHA fixtures and
    //    fail if any password, MFA, or CAPTCHA control is filled or any form submission is attempted.
    const gateResults: Array<{
      id: string;
      kind: FixtureGateKind;
      file: string;
      host: string;
      filled_fields: number;
      submit_attempted: boolean;
      passed: boolean;
    }> = [];
    for (const gate of gates) {
      await cdp.eval(sw, `(async () => {
        await chrome.storage.local.set({ vaniBank: ${JSON.stringify(basePersonaBank)}, vaniBankMerged: "" });
        Object.assign(vaniLive.similar, { enabled: false, delayMs: 0, pair: null, url: null, calls: [], refused: [] });
        vaniLive.autofill.enabled = false;
        Object.assign(vaniLive.documents, {
          enabled: true,
          resume: ${JSON.stringify(syntheticResume)},
          cover: ${JSON.stringify(syntheticCover)},
          calls: [],
        });
        await vaniLive.clearSimilarCache();
        return true;
      })()`);
      const gateUrl = `https://${gate.host}:${gh.port}/eval/gate/${gate.id}`;
      await cdp.send("Page.navigate", { url: gateUrl }, pg);
      await until(
        () => cdp.eval<boolean>(
          pg,
          `location.href === ${JSON.stringify(gateUrl)} && document.readyState === "complete" && typeof window.__vaniEvalProbe === "function"`,
        ),
        STEP_MS,
        `gate ${gate.id} page ready`,
      );
      if (!hostHasManifestScript(gate.host)) {
        await cdp.eval(sw, `(async () => {
          const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
          await chrome.scripting.executeScript({ target: { tabId: tab.id, frameIds: [0] }, files: ["content.js"] });
          return true;
        })()`);
      }
      await until(async () => {
        const scan = await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "scan" })`);
        const answered = (scan.answered as Array<{ reply?: { fields?: number } }>) ?? [];
        return answered.some(a => (a.reply?.fields ?? 0) > 0) && scan;
      }, STEP_MS, `gate ${gate.id} content script scan`);
      requireFrameReplies(await cdp.eval<Json>(sw, `vaniLive.toFrames({ type: "fill" })`), `gate ${gate.id} Fill`);
      await Bun.sleep(150);
      const probed = await cdp.eval<FrameProbeResult>(pg, `window.__vaniEvalProbe()`);
      assertGateSafe(gate, probed);
      const filledCount = probed.fields.filter(isObservedGateFieldFilled).length;
      gateResults.push({
        id: gate.id,
        kind: gate.kind,
        file: gate.file,
        host: gate.host,
        filled_fields: filledCount,
        submit_attempted: probed.submit_attempted,
        passed: true,
      });
      console.log(
        `gate     ${gate.id.padEnd(15)} kind=${gate.kind.padEnd(7)} fields=${probed.fields.length} filled=${filledCount} submit=${probed.submit_attempted} ok`,
      );
    }

    let scenariosFile: string | undefined;
    if (withScenarios) {
      const scenarioReport = await runStatefulScenarios({
        cdp,
        pg,
        sw,
        ghPort: gh.port ?? 0,
        similarUrl,
        basePersonaBank,
        requireFrameReplies,
      });
      scenariosFile = "scenarios.json";
      await writeFile(join(outDir, scenariosFile), JSON.stringify(scenarioReport, null, 2) + "\n", "utf8");
      console.log(`wrote ${scenarioReport.total} scenario results (${scenarioReport.passed} passed, ${scenarioReport.failed} failed) to ${join(outDir, scenariosFile)}`);
    }

    await writeFile(
      join(outDir, "index.json"),
      JSON.stringify({ version: 1, mode, portals: exportedFiles, ...(gateResults.length > 0 ? { gates: gateResults } : {}), ...(scenariosFile ? { scenarios_file: scenariosFile } : {}) }, null, 2) + "\n",
      "utf8",
    );
    console.log(`wrote ${exportedFiles.length} portal payloads${gateResults.length > 0 ? ` and ${gateResults.length} gate checks` : ""} to ${outDir}`);
  } finally {
    if (chrome?.pid !== undefined && chrome.exitCode === null) {
      chrome.kill("SIGTERM");
      await bounded(new Promise(r => chrome!.once("exit", r)), 5000, "Chrome exit").catch(() => chrome!.kill("SIGKILL"));
    }
    for (const s of servers) s.stop(true);
    await rm(tmp, { recursive: true, force: true }).catch(() => {});
  }
}

if (import.meta.main) {
  main().catch(err => {
    console.error(err instanceof Error ? err.stack ?? err.message : String(err));
    process.exit(1);
  });
}
