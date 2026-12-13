// On-demand drafting, Suggest, and AI Review capability pack (built as drafting.js).
// Loaded via chrome.scripting.executeScript only when the user triggers Draft, Suggest, Review,
// or insertTailored from the in-page panel or popup.
// Idempotent: guarded by window.__vaniDrafting so repeated injections reuse the loaded pack.

import type { FieldInfo } from "../types";
import { AI_ATTR, ANSWER_OF_ATTR, type FieldRef, filledBy, forgetFill, readRefValue, scanForm, writeStatus } from "../extract";
import { beginFill, fillRef, insertDraft, peekLazyOptions } from "../fill";
import { rowOf } from "../fillreport";
import type { FillReportRow } from "../fillreportwire";
import {
  type DraftOffer, askableChoice, currentText, draftEnabled, draftOffer, newTally, pickOrdinal, postingTooShort, splitUnknown,
  suggestMessage, tallyChoice, tallyInsert,
} from "../suggest";
import {
  DRAFT_FIELD_ABSENT, DRAFT_FIELD_AMBIGUOUS, DRAFT_FIELD_BUSY, DRAFT_HELP, MAX_ATTEMPT, MAX_COMPANY_CHARS, MAX_DESCRIPTION_CHARS, MAX_TITLE_CHARS,
  type DraftReply, type JobInfo, buildDraftRequest, draftHelp, maxWordsFor, parseDraftReply,
} from "../draft";
import { bankIdentifyingWords, isPersonalQuestion, scrubJobInfo } from "../privacy";
import { postingKey as applicationKey } from "../applied";
import {
  DRAFT_JOB_TIMEOUT_MS, OLDER_VANI, SUGGEST_TIMEOUT_MS, type SuggestField, type SuggestRequest,
  buildSuggestRequest, runJob, runSuggest,
} from "../suggestjob";
import type { DraftResponse } from "../messages";
import { FILL_BUSY, fillClaimHeld } from "../frames";
import { matchField } from "../match";
import {
  AUTOFILL_TIMEOUT_MS, type BuiltRequest, type Proposal, type ReviewReply, type ReviewSource, buildAutofillRequest, canApply,
  parseAutofillReply, providerName, retell, reviewMatch, reviewTitle, summaryLine, trimmedNote, inApplyAll,
  changeText, proposedValue, settleApply,
} from "../autofilljob";
import type { DraftingCapability, VaniCoreBridge } from "../capabilities";

const MAX_APPLY_FAIL_REPORTS = 10;

function installDraftingPack(win: Window): void {
  if (win.__vaniDrafting) return;
  win.__vaniDrafting = true;

  const core = (): VaniCoreBridge | undefined => win.__vaniCore;

  async function askDraft(question: string, job: JobInfo, attempt = 0, maxWords?: number): Promise<DraftReply> {
    const c = core();
    if (!c) return { ok: false, code: "unavailable", error: "Vani core is not ready on this page." };
    const loadedContacts = await c.loadContainmentContacts();
    if (!loadedContacts.ok) {
      return { ok: false, code: "unavailable", error: `Draft cancelled: could not read your Jarvis contacts (${loadedContacts.note}).` };
    }
    const contacts = loadedContacts.contacts;
    const idents = bankIdentifyingWords(c.getLastBank(), contacts);
    if (isPersonalQuestion(question, idents)) return { ok: false, code: "not_drafted", error: DRAFT_HELP.not_drafted };
    const scrubbedJob = scrubJobInfo(job, idents, MAX_COMPANY_CHARS, MAX_TITLE_CHARS, MAX_DESCRIPTION_CHARS);
    let r: DraftResponse;
    try {
      r = await c.send<DraftResponse>({ type: "draft", question, job: scrubbedJob, attempt, ...(maxWords !== undefined ? { maxWords } : {}) });
    } catch (e) {
      r = { ok: false, code: "unreachable", error: e instanceof Error ? e.message : String(e) };
    }
    if (!r || typeof r !== "object" || !("ok" in r)) r = { ok: false, code: "bad_reply", error: "No reply from the extension." };
    if (!r.ok && r.code === "unsupported") r = await draftJob(question, scrubbedJob, attempt, maxWords, contacts);
    return r;
  }

  async function draftJob(
    question: string,
    job: JobInfo,
    attempt = 0,
    maxWords?: number,
    preloadedContacts?: Readonly<Record<string, string>>,
  ): Promise<DraftReply> {
    const c = core();
    if (!c) return { ok: false, code: "unavailable", error: "Vani core is not ready on this page." };
    let contacts = preloadedContacts;
    if (contacts === undefined) {
      const loadedContacts = await c.loadContainmentContacts();
      if (!loadedContacts.ok) {
        return { ok: false, code: "unavailable", error: `Draft cancelled: could not read your Jarvis contacts (${loadedContacts.note}).` };
      }
      contacts = loadedContacts.contacts;
    }
    let request: object;
    try {
      request = buildDraftRequest(question, job, maxWords, attempt, c.getLastBank(), contacts).request;
    } catch (e) {
      return { ok: false, code: "bad_request", error: e instanceof Error ? e.message : String(e) };
    }
    const r = await runJob({
      start: () => c.send({ type: "jobStart", kind: "draft", request }),
      poll: id => c.send({ type: "jobPoll", job: id }),
    }, DRAFT_JOB_TIMEOUT_MS);
    if (!r.ok) return { ok: false, code: "unreachable", error: r.error };
    const reply = parseDraftReply(r.reply);
    return !reply.ok && reply.code === "ungrounded" ? { ...reply, error: draftHelp(reply) } : reply;
  }

  async function startDraft(ref: FieldRef, job: JobInfo, li: HTMLElement, offer: DraftOffer): Promise<void> {
    const c = core();
    if (!c) return;
    if (c.getHelpBusy()) return;
    if (c.getReviewing() || c.getReviewOpen()) { c.toast("Close Review's list first, then Draft."); return; }
    if (offer !== "draft" && offer !== "regenerate" && offer !== "replace") return;
    const own = currentText(ref);
    if (offer === "draft" && own && ref.info.label.toLowerCase().includes(own.toLowerCase())) {
      c.toast("Draft is only offered for an empty field with a readable question.");
      return;
    }
    const epoch = c.getDraftEpoch();
    c.setHelpBusy(true);
    c.expandPanel();
    c.syncBadge();
    let closed = false;
    const dead = (): boolean => closed || epoch !== c.getDraftEpoch();
    const box = document.createElement("div");
    box.className = "dr";
    box.setAttribute("role", "region");
    box.setAttribute("aria-label", offer === "regenerate" ? "Regenerate this answer" : "Draft an answer");
    const meta = document.createElement("div");
    meta.className = "m";
    const ta = document.createElement("textarea");
    ta.hidden = true;
    ta.setAttribute("aria-label", "Draft answer. Edit it, then insert it into the field.");
    const row = document.createElement("div");
    row.className = "h";
    const insert = c.btn("f", offer === "regenerate" ? "Replace field" : "Insert for review");
    const regen = c.btn("regen", "Regenerate");
    regen.title = "Ask for another answer. Sends the question and the posting only, not the text in the field.";
    const copy = c.btn("s", "Copy");
    const retry = c.btn("d", "Retry");
    const discard = c.btn("s", "Discard");
    insert.hidden = regen.hidden = copy.hidden = retry.hidden = true;
    row.append(insert, regen, copy, retry, discard);
    box.append(meta, ta, row);
    li.append(box);

    let overwrite = offer === "regenerate";
    const close = (): void => {
      if (epoch !== c.getDraftEpoch()) return;
      closed = true;
      box.remove();
      c.setHelpBusy(false);
      void c.scheduleScan();
    };
    const showActions = (mode: "busy" | "text" | "failed"): void => {
      insert.hidden = regen.hidden = copy.hidden = mode !== "text";
      retry.hidden = mode !== "failed";
    };
    const setBusy = (on: boolean): void => {
      box.setAttribute("aria-busy", on ? "true" : "false");
      for (const b of [insert, regen, copy, retry]) b.disabled = on;
      ta.disabled = on;
    };
    const writing = (again: boolean): string => again
      ? "Writing another answer... The field keeps its current text until you insert this one."
      : offer === "regenerate"
        ? "Writing another answer... The field keeps the current draft until you replace it."
        : "Drafting from the job description... this can take a minute or two.";

    copy.addEventListener("click", () => {
      const text = ta.value.trim();
      if (!text) { c.toast("Nothing to copy yet."); return; }
      void navigator.clipboard.writeText(text).then(() => {
        copy.textContent = "Copied";
        setTimeout(() => { copy.textContent = "Copy"; }, 2000);
      }, () => {
        copy.textContent = "Copy failed";
        setTimeout(() => { copy.textContent = "Copy"; }, 2000);
      });
    });
    insert.addEventListener("click", () => {
      const text = ta.value.trim();
      if (!text) { c.toast("The draft is empty. Regenerate, or discard it."); return; }
      const o = insertDraft(ref, text, { overwrite });
      if (!o.filled && o.reason === "has_value" && !overwrite) {
        overwrite = true;
        insert.textContent = "Replace the field's text";
        c.toast(`"${c.preview(c.labelOf(ref))}" already has text. Click again to replace it.`);
        return;
      }
      c.toast(o.filled ? `Draft inserted into "${c.preview(c.labelOf(ref))}" (yellow). Read it before you submit.` : `Couldn't insert: ${c.whyNot(o)}`);
      if (o.filled) close();
    });
    discard.addEventListener("click", close);

    let attempt = offer === "regenerate" ? 1 : 0;
    const write = async (again: boolean): Promise<void> => {
      if (dead()) return;
      if (again) {
        if (attempt >= MAX_ATTEMPT) {
          c.toast("No further distinct wording is available for this question.");
          showActions("text");
          return;
        }
        attempt++;
      }
      const previous = ta.value;
      meta.textContent = writing(again);
      showActions("busy");
      setBusy(true);
      const r = await askDraft(ref.info.label, job, attempt, maxWordsFor(ref.info.maxChars));
      if (dead()) return;
      setBusy(false);
      if (!r.ok) {
        const kept = previous.trim() !== "";
        if (kept) ta.value = previous;
        ta.hidden = !kept;
        meta.textContent = kept
          ? `${r.error} The previous draft is still in the box, and the field is unchanged.`
          : `${r.error} The field is unchanged.`;
        showActions(kept ? "text" : "failed");
        (kept ? regen : retry).focus();
        return;
      }
      ta.hidden = false;
      ta.value = r.draft;
      meta.textContent = `Draft by ${r.model || "the model"}` + (r.evidenceItems ? `, using ${r.evidenceItems} knowledge-base items` : "") +
        ". Edit it here, then insert. It stays yellow and is saved for review, never as a confident answer." +
        (again ? " Regenerating replaced the text in this box only." : "");
      showActions("text");
      ta.focus();
    };
    regen.addEventListener("click", () => { void write(true); });
    retry.addEventListener("click", () => { void write(false); });
    await write(false);
  }

  async function suggestAll(): Promise<void> {
    const c = core();
    if (!c) return;
    if (c.getSuggesting()) { c.toast("Suggest is already running on this page."); return; }
    if (c.getHelpBusy()) { c.toast("Finish or close the open draft in the list first, then Suggest."); return; }
    if (c.getReviewing() || c.getReviewOpen()) { c.toast("Close Review's list first, then Suggest."); return; }
    c.setSuggesting(true);
    c.setHelpBusy(true);
    const b = c.getPanel()?.suggest ?? null;
    if (b) b.disabled = true;
    let ran = false;
    try {
      const loadedContacts = await c.loadContainmentContacts();
      if (!loadedContacts.ok) {
        c.toast(`Suggest cancelled: could not read your Jarvis contacts (${loadedContacts.note}).`);
        return;
      }
      const contacts = loadedContacts.contacts;
      const job = c.jobInfo();
      const lastBank = c.getLastBank();
      const lastUnknown = c.getLastUnknown();
      const idents = bankIdentifyingWords(lastBank, contacts);
      const split = splitUnknown(lastUnknown, idents);
      const refs = split.eligible;
      const asks = split.choiceAsk;
      const tooShort = refs.length + asks.length > 0 ? postingTooShort(job.description.trim().length) : null;
      if (tooShort) { c.toast(tooShort); return; }
      const fields: SuggestField[] = [
        ...refs.map((r, i): SuggestField => ({
          id: `f${i}`, label: c.labelOf(r), kind: r.info.kind === "text" ? "text" : "textarea",
          ...(r.info.maxChars !== undefined ? { maxChars: r.info.maxChars } : {}),
        })),
        ...asks.map((r, i): SuggestField => ({ id: `c${i}`, label: c.labelOf(r), kind: "choice", options: askableChoice(r, idents) ?? [] })),
      ];
      let request: SuggestRequest;
      try {
        request = buildSuggestRequest(fields, job, lastBank, contacts);
      } catch (e) {
        const why = e instanceof Error ? e.message : String(e);
        console.warn("Vani Suggest:", why, { unknown: lastUnknown.length, eligible: refs.length, posting: job.description.length });
        c.toast(`Suggest: ${why} (${lastUnknown.length} new questions: ${split.choice} choice, ${split.prefilled} already have text, ${split.byHand} self-identification or by hand, ${split.other} other).`);
        return;
      }
      const byId = new Map<string, FieldRef>([...refs.map((r, i): [string, FieldRef] => [`f${i}`, r]), ...asks.map((r, i): [string, FieldRef] => [`c${i}`, r])]);
      ran = true;
      const count = request.fields.length;
      c.toast(`Asking Vani about ${count} questions...`);
      const run = await runSuggest(request, req => ({
        start: () => c.send({ type: "jobStart", kind: "suggest", request: req }),
        poll: id => c.send({ type: "jobPoll", job: id }),
        onTick: ms => c.toast(`Vani is reading ${count} questions and drafting the answers... ${Math.round(ms / 1000)} s`),
      }), SUGGEST_TIMEOUT_MS);
      const parsed = run.result;
      if (!parsed.ok) {
        c.toast(parsed.code === "older" || !run.older ? parsed.error : `${parsed.error} ${OLDER_VANI}`);
        return;
      }
      const tally = newTally();
      const suggestNotes = c.getSuggestNotes();
      for (const s of parsed.fields) {
        const ref = byId.get(s.id);
        if (!ref) continue;
        suggestNotes.set(c.labelOf(ref), s);
        if (s.status === "drafted" && s.answerKind === "choice" && s.choice !== undefined) {
          const o = await c.fillChoice(ref, s.choice);
          tallyChoice(tally, o, c.whyNot(o));
        } else if (s.status === "drafted") {
          const o = insertDraft(ref, s.draft, { overwrite: false });
          tallyInsert(tally, o, c.whyNot(o));
        } else if (s.status === "failed") {
          tally.failed++;
        } else {
          tally.left++;
        }
      }
      const sent = new Set(run.sent.fields.map(f => f.id));
      const unsent = asks.filter((_, i) => !sent.has(`c${i}`)).length;
      c.toast(suggestMessage(tally, { ...split, choice: split.choice + unsent }) + (run.older ? ` ${OLDER_VANI}` : ""));
    } finally {
      c.setSuggesting(false);
      c.setHelpBusy(false);
      if (b) b.disabled = false;
      if (ran) void c.scheduleScan();
    }
  }

  function closeReview(): void {
    const c = core();
    if (!c) return;
    c.setReviewOpen(false);
    c.setListForced(null);
    void c.scheduleScan();
  }

  async function applyProposal(p: Proposal, ref: FieldRef, provider: string, status: HTMLElement): Promise<boolean> {
    const c = core();
    if (!c) return false;
    if (ref.els.some(e => !e.isConnected)) { status.textContent = "The field is gone from the page."; return false; }
    let value: string[];
    try { value = readRefValue(ref); } catch { status.textContent = "The field could not be read, so it was left alone."; return false; }
    const check = canApply(ref.info, value, writeStatus(ref.els[0], value));
    if (!check.ok) { status.textContent = check.why; return false; }
    const o = await fillRef(ref, reviewMatch(c.labelOf(ref), ref.info.kind, proposedValue(p), provider, p.reason), { overwrite: check.overwrite, typeahead: await c.readTypeahead(), typeCity: await c.readTypeCity() });
    if (!o.filled) { status.textContent = `Not applied: ${c.whyNot(o)}.`; return false; }
    forgetFill(ref);
    let after: string[] | null = null;
    try { after = readRefValue(ref); } catch { /* unreadable now */ }
    const { save, shows } = settleApply(p, after, o.check === true);
    const of = save === "answer" && p.from.length === 1 ? p.from[0]! : "";
    for (const e of ref.els) {
      if (of) e.setAttribute(ANSWER_OF_ATTR, of); else e.removeAttribute(ANSWER_OF_ATTR);
      if (save === "review") e.setAttribute(AI_ATTR, JSON.stringify(after ?? proposedValue(p))); else e.removeAttribute(AI_ATTR);
    }
    if (after !== null) {
      const field: FieldInfo = { ...ref.info, value: after, drafted: false };
      if (of) field.answerOf = of; else delete field.answerOf;
      if (save === "review") { field.aiApplied = true; field.aiValue = after; } else { delete field.aiApplied; delete field.aiValue; }
      delete field.filledBy;
      delete field.draftText;
      c.getTracker().commit(field);
      c.getReviewCommitted().add(ref);
    }
    status.textContent = !shows
      ? "Applied, but the field shows something else: check it. Saved for review only."
      : save === "answer"
        ? "Applied. Saved as your answer to this question when you submit or save."
        : "Applied, yellow. Saved for review when you submit or save.";
    return true;
  }

  function showReview(r: ReviewReply, built: BuiltRequest, refs: readonly FieldRef[], note: string): void {
    const c = core();
    if (!c) return;
    c.ensurePanel(true);
    const listEl = c.getListEl();
    if (!listEl) return;
    c.setReviewOpen(true);
    c.setListForced(true);
    const listWrap = c.getListWrap();
    if (listWrap) listWrap.open = true;
    listEl.textContent = "";
    c.expandPanel();
    const refOf = (id: string): FieldRef | undefined => { const i = built.index.get(id); return i === undefined ? undefined : refs[i]; };
    const head = document.createElement("li");
    const q = document.createElement("div");
    q.className = "q";
    q.textContent = summaryLine(r, built.request.fields);
    head.append(q);
    if (note) { const m = document.createElement("div"); m.className = "why"; m.textContent = note; head.append(m); }
    const bar = document.createElement("div");
    bar.className = "h";
    const sets = r.proposals.filter(p => p.action === "set");
    const all = c.btn("f", "Apply all changes");
    all.hidden = !sets.some(inApplyAll);
    const close = c.btn("s", "Close");
    close.addEventListener("click", closeReview);
    bar.append(all, close);
    head.append(bar);
    listEl.append(head);
    const appliers: Array<() => Promise<boolean | null>> = [];
    let applyFailsReported = 0;
    let applying = false;
    for (const p of r.proposals) {
      const ref = refOf(p.id);
      const sent = built.fields.get(p.id);
      if (!ref || !sent) continue;
      const li = document.createElement("li");
      const label = document.createElement("div");
      label.className = "q";
      label.textContent = sent.label;
      li.append(label);
      const why = document.createElement("div");
      why.className = "why";
      why.textContent = p.reason;
      const status = document.createElement("div");
      status.className = "m";
      const row = document.createElement("div");
      row.className = "h";
      if (p.action === "set") {
        const change = document.createElement("div");
        change.className = "snip";
        let live: string[] | null = null;
        try { if (ref.els.every(e => e.isConnected)) live = readRefValue(ref); } catch { live = null; }
        change.textContent = changeText(p, sent, live);
        const basis = document.createElement("span");
        basis.className = "chip";
        basis.textContent = p.basis === "bank" ? "from your answers" : "built from your answers";
        const conf = document.createElement("span");
        conf.className = p.confidence === "high" ? "chip on" : "chip warn";
        conf.textContent = p.confidence === "high" ? "sure" : "check";
        const apply = c.btn("f", "Apply");
        const run = async (): Promise<boolean | null> => {
          if (apply.disabled) return null;
          const ok = await applyProposal(p, ref, r.provider, status);
          if (ok) apply.disabled = true;
          else if (applyFailsReported++ < MAX_APPLY_FAIL_REPORTS) c.sendReport(() => c.rowsReport("apply", [rowOf(ref, "apply_failed", {}, c.personalNow())]));
          return ok;
        };
        apply.addEventListener("click", () => {
          if (applying) { c.toast("Review is still applying changes. Wait for it to finish."); return; }
          if (fillClaimHeld()) { c.toast(FILL_BUSY); return; }
          applying = true;
          beginFill();
          void run().finally(() => { applying = false; c.syncUndo(); });
        });
        if (inApplyAll(p)) appliers.push(run);
        else status.textContent = "Text the AI wrote: read it, then Apply it here. Apply all leaves it out.";
        row.append(apply);
        li.append(change, why, basis, document.createTextNode(" "), conf);
      } else {
        const show = c.btn("s", "Show field");
        show.addEventListener("click", () => { if (ref.els[0]?.isConnected) c.jumpToField(ref); else status.textContent = "The field is gone from the page."; });
        row.append(show);
        li.append(why);
      }
      li.append(row, status);
      listEl.append(li);
    }
    const unused = [...r.rejected, ...r.dropped];
    if (unused.length) {
      const li = document.createElement("li");
      li.className = "more";
      li.textContent = `Not used: ${unused.slice(0, 5).map(u => u.why).join("; ")}${unused.length > 5 ? `; and ${unused.length - 5} more` : ""}.`;
      listEl.append(li);
    }
    c.sendReport(() => {
      const personal = c.personalNow();
      const rows: FillReportRow[] = [];
      for (const p of r.proposals) if (p.action === "flag") { const f = refOf(p.id); if (f) rows.push(rowOf(f, "review_flag", {}, personal)); }
      for (const u of unused) { const f = refOf(u.id); if (f) rows.push(rowOf(f, "review_unused", {}, personal)); }
      return c.rowsReport("review", rows);
    });
    all.addEventListener("click", () => {
      if (applying) { c.toast("Review is still applying changes. Wait for it to finish."); return; }
      if (fillClaimHeld()) { c.toast(FILL_BUSY); return; }
      applying = true;
      all.disabled = true;
      beginFill();
      void (async () => {
        let done = 0, left = 0;
        try {
          for (const run of appliers) {
            const ok = await run();
            if (ok === true) done++; else if (ok === false) left++;
          }
        } finally {
          applying = false;
          c.syncUndo();
        }
        c.toast(`Applied ${done} change${done === 1 ? "" : "s"}` + (left ? `, ${left} left as they are (see the list)` : "") + ". Check, then submit yourself.");
      })();
    });
  }

  async function reviewAll(): Promise<void> {
    const c = core();
    if (!c) return;
    if (c.getReviewing()) { c.toast("Review is already running on this page."); return; }
    if (c.getSuggesting() || c.getHelpBusy()) { c.toast("Finish Suggest or the open draft first, then Review."); return; }
    const provider = await c.readProvider();
    const name = providerName(provider);
    const button = c.getPanel()?.review ?? null;
    if (button) button.title = reviewTitle(provider);
    const b = await c.bank();
    if (!b) { c.toast("Review needs your saved answers, and they could not be read."); return; }
    if (c.disabledHere(b)) { c.toast("Vani is turned off on this site."); return; }
    const refs = scanForm(document).refs;
    const page = applicationKey(location.href);
    c.setReviewing(true);
    if (button) button.disabled = true;
    try {
      const loadedContacts = await c.loadContainmentContacts();
      if (!loadedContacts.ok) {
        c.toast(`Review cancelled: could not read your Jarvis contacts (${loadedContacts.note}).`);
        return;
      }
      const peeked = await peekLazyOptions(refs);
      const lastFillReasons = c.getLastFillReasons();
      const sources: ReviewSource[] = refs.map(ref => {
        let value: string[] = [];
        try { value = readRefValue(ref); } catch { value = [...ref.info.value]; }
        const opts = peeked.get(ref);
        const info: FieldInfo = opts ? { ...ref.info, options: opts } : ref.info;
        return {
          info, value, filledBy: filledBy(ref.els[0], value),
          match: matchField(info, b, location.hostname, Date.now(), page), reason: lastFillReasons.get(ref.info.label),
        };
      });
      const made = buildAutofillRequest(sources, { provider, job: c.jobInfo(), href: location.href, bank: b, pageKey: page, contacts: loadedContacts.contacts });
      if (!made.ok) { c.toast(`Review: ${made.error}.`); return; }
      const built = made.built;
      const count = built.request.fields.length;
      const note = trimmedNote(built.trimmed);
      c.toast(`Asking ${name} to review ${count} fields...` + (note ? ` (${note})` : ""));
      const r = await runJob({
        start: () => c.send({ type: "jobStart", kind: "autofill", request: built.request }),
        poll: id => c.send({ type: "jobPoll", job: id }),
        onTick: ms => c.toast(`${name} is reviewing ${count} fields... ${Math.round(ms / 1000)} s`),
      }, AUTOFILL_TIMEOUT_MS);
      if (!r.ok) { c.toast(retell(r, provider).error); return; }
      const parsed = parseAutofillReply(r.reply, built, provider);
      if (!parsed.ok) { c.toast(parsed.error); return; }
      showReview(parsed, built, refs, note);
    } finally {
      c.setReviewing(false);
      if (button) button.disabled = false;
    }
  }

  function beginDraft(label: string, ordinal?: number): { ok: true } | { ok: false; error: string } {
    const c = core();
    if (!c) return { ok: false, error: "Vani core is not ready on this page." };
    if (c.getSuggesting() || c.getHelpBusy() || c.getReviewing() || c.getReviewOpen()) return { ok: false, error: DRAFT_FIELD_BUSY };
    const lastRefs = c.getLastRefs();
    const picked = pickOrdinal(lastRefs.length, label, ordinal, i => c.labelOf(lastRefs[i]!));
    if (picked === "ambiguous") return { ok: false, error: DRAFT_FIELD_AMBIGUOUS };
    if (picked === "absent") return { ok: false, error: DRAFT_FIELD_ABSENT };
    const ref = lastRefs[picked];
    if (!ref) return { ok: false, error: DRAFT_FIELD_ABSENT };
    const job = c.jobInfo();
    const o = draftOffer(ref.info, ref.manual, job.description.trim().length, bankIdentifyingWords(c.getLastBank()));
    if (!draftEnabled(o.offer)) return { ok: false, error: o.note };
    c.ensurePanel(true);
    const listEl = c.getListEl();
    if (!listEl) return { ok: false, error: "This frame has no panel to show the draft in." };
    c.setListForced(true);
    const listWrap = c.getListWrap();
    if (listWrap) listWrap.open = true;
    let li = c.rowFor(c.labelOf(ref), picked);
    if (!li) {
      li = document.createElement("li");
      li.dataset.q = c.labelOf(ref);
      li.dataset.i = String(picked);
      const q = document.createElement("div");
      q.className = "q";
      q.textContent = c.labelOf(ref);
      li.append(q);
      listEl.prepend(li);
    }
    c.syncList();
    li.scrollIntoView({ block: "nearest" });
    void startDraft(ref, job, li, o.offer);
    return { ok: true };
  }

  function insertTailored(label: string, text: string, ordinal?: number, overwrite?: boolean): { ok: boolean; error?: string; reason?: string } {
    const c = core();
    if (!c) return { ok: false, error: "Vani core is not ready on this page." };
    const lastRefs = c.getLastRefs();
    const picked = pickOrdinal(lastRefs.length, label, ordinal, i => c.labelOf(lastRefs[i]!));
    if (picked === "ambiguous") return { ok: false, error: DRAFT_FIELD_AMBIGUOUS };
    if (picked === "absent") return { ok: false, error: DRAFT_FIELD_ABSENT };
    const ref = lastRefs[picked];
    if (!ref) return { ok: false, error: DRAFT_FIELD_ABSENT };
    const res = insertDraft(ref, text, { overwrite: overwrite === true });
    if (!res.filled && res.reason === "has_value") return { ok: false, reason: "has_value" };
    if (!res.filled) return { ok: false, error: c.whyNot(res) };
    void c.scheduleScan();
    return { ok: true };
  }

  const cap: DraftingCapability = {
    startDraft,
    suggestAll,
    reviewAll,
    beginDraft,
    insertTailored,
    closeReview,
  };

  win.__vaniCapabilities = { ...win.__vaniCapabilities, drafting: cap };
}

if (typeof window !== "undefined") {
  installDraftingPack(window);
}
