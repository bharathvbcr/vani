// Lazily injected AI feature bundle (loaded on demand via loadFeature("ai")).
// Wraps autofilljob.ts, suggestjob.ts, and draft.ts for Review, Suggest, Draft,
// and agent-polled jobs, registering onto the isolated-world ContentBridge.
import type { FieldInfo } from "./types";
import type { FieldRef } from "./extract";
import type { DraftOffer } from "./suggest";
import type { DraftResponse } from "./messages";
import type { FillReportRow } from "./fillreportwire";
import type { ContentBridge } from "./content-bridge";
import {
  DRAFT_FIELD_ABSENT, DRAFT_FIELD_AMBIGUOUS, DRAFT_FIELD_BUSY, MAX_ATTEMPT,
  type DraftReply, type JobInfo, buildDraftRequest, draftHelp, maxWordsFor, parseDraftReply,
} from "./draft";
import {
  DRAFT_JOB_TIMEOUT_MS, OLDER_VANI, SUGGEST_TIMEOUT_MS, type SuggestField, type SuggestRequest,
  buildSuggestRequest, runJob, runSuggest,
} from "./suggestjob";
import {
  AUTOFILL_TIMEOUT_MS, type BuiltRequest, PROVIDER_KEY, type Proposal, type Provider,
  type ReviewReply, type ReviewSource, buildAutofillRequest, canApply, parseAutofillReply,
  parseProvider, providerName, reasonsByLabel, retell, reviewMatch, reviewTitle,
  summaryLine, trimmedNote, inApplyAll, changeText, proposedValue, settleApply,
} from "./autofilljob";

const MAX_APPLY_FAIL_REPORTS = 10;

function initAi(bridge: ContentBridge): void {
  if (bridge.ai) return;

  /** One draft. The request is the question and the posting; the field's text never leaves the page. */
  async function askDraft(question: string, job: JobInfo, attempt = 0, maxWords?: number): Promise<DraftReply> {
    let r: DraftResponse;
    try {
      r = await bridge.send<DraftResponse>({ type: "draft", question, job, attempt, ...(maxWords !== undefined ? { maxWords } : {}) });
    } catch (e) {
      r = { ok: false, code: "unreachable", error: e instanceof Error ? e.message : String(e) };
    }
    if (!r || typeof r !== "object" || !("ok" in r)) r = { ok: false, code: "bad_reply", error: "No reply from the extension." };
    // Safari's extension cannot start vani: the same draft runs as a job in the agent.
    if (!r.ok && r.code === "unsupported") r = await draftJob(question, job, attempt, maxWords);
    return r;
  }

  async function startDraft(ref: FieldRef, job: JobInfo, li: HTMLElement, offer: DraftOffer): Promise<void> {
    if (bridge.isHelpBusy()) return;
    // Review's reply replaces the list: a draft opened under it would lose its editor and leave the panel busy.
    if (bridge.isReviewing() || bridge.isReviewOpen()) { bridge.toast("Close Review's list first, then Draft."); return; }
    if (offer !== "draft" && offer !== "regenerate" && offer !== "replace") return;
    // A placeholder that repeats the question is not an answer, and it is not something to draft over.
    const own = bridge.currentText(ref);
    if (offer === "draft" && own && ref.info.label.toLowerCase().includes(own.toLowerCase())) {
      bridge.toast("Draft is only offered for an empty field with a readable question.");
      return;
    }
    const epoch = bridge.getDraftEpoch();
    bridge.setHelpBusy(true);
    // The editor lives in the full view. Minimizing only hides it; opening a draft shows it again.
    bridge.expandPanel();
    bridge.syncBadge();
    let closed = false;
    const dead = (): boolean => closed || epoch !== bridge.getDraftEpoch();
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
    const insert = bridge.btn("f", offer === "regenerate" ? "Replace field" : "Insert for review");
    const regen = bridge.btn("regen", "Regenerate");
    regen.title = "Ask for another answer. Sends the question and the posting only, not the text in the field.";
    const copy = bridge.btn("s", "Copy");
    const retry = bridge.btn("d", "Retry");
    const discard = bridge.btn("s", "Discard");
    insert.hidden = regen.hidden = copy.hidden = retry.hidden = true;
    row.append(insert, regen, copy, retry, discard);
    box.append(meta, ta, row);
    li.append(box);

    let overwrite = offer === "regenerate";
    const close = (): void => {
      if (epoch !== bridge.getDraftEpoch()) return;
      closed = true;
      box.remove();
      bridge.setHelpBusy(false);
      void bridge.scheduleScan();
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
      if (!text) { bridge.toast("Nothing to copy yet."); return; }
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
      if (!text) { bridge.toast("The draft is empty. Regenerate, or discard it."); return; }
      const o = bridge.insertDraft(ref, text, { overwrite });
      if (!o.filled && o.reason === "has_value" && !overwrite) {
        overwrite = true;
        insert.textContent = "Replace the field's text";
        bridge.toast(`"${bridge.preview(bridge.labelOf(ref))}" already has text. Click again to replace it.`);
        return;
      }
      bridge.toast(o.filled ? `Draft inserted into "${bridge.preview(bridge.labelOf(ref))}" (yellow). Read it before you submit.` : `Couldn't insert: ${bridge.whyNot(o)}`);
      if (o.filled) close();
    });
    discard.addEventListener("click", close);

    let attempt = offer === "regenerate" ? 1 : 0;
    const write = async (again: boolean): Promise<void> => {
      if (dead()) return;
      if (again) {
        if (attempt >= MAX_ATTEMPT) {
          bridge.toast("No further distinct wording is available for this question.");
          showActions("text");
          return;
        }
        attempt++;
      }
      const previous = ta.value;
      meta.textContent = writing(again);
      showActions("busy");
      setBusy(true);
      // A field with a limit gets a draft sized to it (draft.maxWordsFor); one without keeps the default length.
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

  /** One draft through the agent (Safari's path). Never throws. */
  async function draftJob(question: string, job: JobInfo, attempt = 0, maxWords?: number): Promise<DraftReply> {
    let request: object;
    try {
      request = buildDraftRequest(question, job, maxWords, attempt).request;
    } catch (e) {
      return { ok: false, code: "bad_request", error: e instanceof Error ? e.message : String(e) };
    }
    const r = await runJob({
      start: () => bridge.send({ type: "jobStart", kind: "draft", request }),
      poll: id => bridge.send({ type: "jobPoll", job: id }),
    }, DRAFT_JOB_TIMEOUT_MS);
    if (!r.ok) return { ok: false, code: "unreachable", error: r.error };
    const reply = parseDraftReply(r.reply);
    // Word what was unbacked the way the direct path does, not with the host's message.
    return !reply.ok && reply.code === "ungrounded" ? { ...reply, error: draftHelp(reply) } : reply;
  }

  /** Open the draft editor for one question already detected in this frame. The reply does not wait for the model. */
  function beginDraft(label: string, ordinal?: number): { ok: true } | { ok: false; error: string } {
    if (bridge.isSuggesting() || bridge.isHelpBusy() || bridge.isReviewing() || bridge.isReviewOpen()) {
      return { ok: false, error: DRAFT_FIELD_BUSY };
    }
    const lastRefs = bridge.getLastRefs();
    const picked = bridge.pickOrdinal(lastRefs.length, label, ordinal, i => bridge.labelOf(lastRefs[i]!));
    if (picked === "ambiguous") return { ok: false, error: DRAFT_FIELD_AMBIGUOUS };
    if (picked === "absent") return { ok: false, error: DRAFT_FIELD_ABSENT };
    const ref = lastRefs[picked];
    if (!ref) return { ok: false, error: DRAFT_FIELD_ABSENT };
    const job = bridge.jobInfo();
    const o = bridge.draftOffer(ref.info, ref.manual, job.description.trim().length);
    if (!bridge.draftEnabled(o.offer)) return { ok: false, error: o.note };
    bridge.ensurePanel(true); // the popup asked for this draft: it reopens a panel the owner closed
    const listEl = bridge.getListEl();
    if (!listEl) return { ok: false, error: "This frame has no panel to show the draft in." };
    bridge.setListForced(true);
    const listWrap = bridge.getListWrap();
    if (listWrap) listWrap.open = true;
    let li = bridge.rowFor(bridge.labelOf(ref), picked);
    if (!li) {
      li = document.createElement("li");
      li.dataset.q = bridge.labelOf(ref);
      li.dataset.i = String(picked);
      const q = document.createElement("div");
      q.className = "q";
      q.textContent = bridge.labelOf(ref);
      li.append(q);
      listEl.prepend(li);
    }
    bridge.syncList();
    li.scrollIntoView({ block: "nearest" });
    void startDraft(ref, job, li, o.offer);
    return { ok: true };
  }

  // --- suggest ----------------------------------------------------------------------

  async function suggestAll(): Promise<void> {
    if (bridge.isSuggesting()) { bridge.toast("Suggest is already running on this page."); return; }
    if (bridge.isHelpBusy()) { bridge.toast("Finish or close the open draft in the list first, then Suggest."); return; }
    if (bridge.isReviewing() || bridge.isReviewOpen()) { bridge.toast("Close Review's list first, then Suggest."); return; }
    const job = bridge.jobInfo();
    const lastUnknown = bridge.getLastUnknown();
    const split = bridge.splitUnknown(lastUnknown);
    const refs = split.eligible;
    const asks = split.choiceAsk;
    const tooShort = refs.length + asks.length > 0 ? bridge.postingTooShort(job.description.trim().length) : null;
    if (tooShort) { bridge.toast(tooShort); return; }
    const fields: SuggestField[] = [
      ...refs.map((r, i): SuggestField => ({
        id: `f${i}`, label: bridge.labelOf(r), kind: r.info.kind === "text" ? "text" : "textarea",
        ...(r.info.maxChars !== undefined ? { maxChars: r.info.maxChars } : {}),
      })),
      ...asks.map((r, i): SuggestField => ({ id: `c${i}`, label: bridge.labelOf(r), kind: "choice", options: bridge.askableChoice(r) ?? [] })),
    ];
    let request: SuggestRequest;
    try {
      request = buildSuggestRequest(fields, job);
    } catch (e) {
      const why = e instanceof Error ? e.message : String(e);
      console.warn("Vani Suggest:", why, { unknown: lastUnknown.length, eligible: refs.length, posting: job.description.length });
      bridge.toast(`Suggest: ${why} (${lastUnknown.length} new questions: ${split.choice} choice, ${split.prefilled} already have text, ${split.byHand} self-identification or by hand, ${split.other} other).`);
      return;
    }
    const byId = new Map<string, FieldRef>([...refs.map((r, i): [string, FieldRef] => [`f${i}`, r]), ...asks.map((r, i): [string, FieldRef] => [`c${i}`, r])]);
    bridge.setSuggesting(true);
    bridge.setHelpBusy(true);
    const b = bridge.getPanel()?.suggest ?? null;
    if (b) b.disabled = true;
    const count = request.fields.length;
    bridge.toast(`Asking Vani about ${count} questions...`);
    try {
      const run = await runSuggest(request, req => ({
        start: () => bridge.send({ type: "jobStart", kind: "suggest", request: req }),
        poll: id => bridge.send({ type: "jobPoll", job: id }),
        onTick: ms => bridge.toast(`Vani is reading ${count} questions and drafting the answers... ${Math.round(ms / 1000)} s`),
      }), SUGGEST_TIMEOUT_MS);
      const parsed = run.result;
      if (!parsed.ok) {
        bridge.toast(parsed.code === "older" || !run.older ? parsed.error : `${parsed.error} ${OLDER_VANI}`);
        return;
      }
      const tally = bridge.newTally();
      for (const s of parsed.fields) {
        const ref = byId.get(s.id);
        if (!ref) continue;
        bridge.setSuggestNote(bridge.labelOf(ref), s);
        if (s.status === "drafted" && s.answerKind === "choice" && s.choice !== undefined) {
          const o = await bridge.fillChoice(ref, s.choice);
          bridge.tallyChoice(tally, o, bridge.whyNot(o));
        } else if (s.status === "drafted") {
          const o = bridge.insertDraft(ref, s.draft, { overwrite: false });
          bridge.tallyInsert(tally, o, bridge.whyNot(o));
        } else if (s.status === "failed") {
          tally.failed++;
        } else {
          tally.left++;
        }
      }
      const sent = new Set(run.sent.fields.map(f => f.id));
      const unsent = asks.filter((_, i) => !sent.has(`c${i}`)).length;
      bridge.toast(bridge.suggestMessage(tally, { ...split, choice: split.choice + unsent }) + (run.older ? ` ${OLDER_VANI}` : ""));
    } finally {
      bridge.setSuggesting(false);
      bridge.setHelpBusy(false);
      if (b) b.disabled = false;
      void bridge.scheduleScan();
    }
  }

  // --- Review -------------------------------------------------------------------------------------

  async function readProvider(): Promise<Provider> {
    try {
      const store = chrome.storage?.local;
      if (!store) return "";
      return parseProvider((await store.get(PROVIDER_KEY))[PROVIDER_KEY]);
    } catch { return ""; }
  }

  async function reviewAll(): Promise<void> {
    if (bridge.isReviewing()) { bridge.toast("Review is already running on this page."); return; }
    if (bridge.isSuggesting() || bridge.isHelpBusy()) { bridge.toast("Finish Suggest or the open draft first, then Review."); return; }
    const provider = await readProvider();
    const name = providerName(provider);
    const button = bridge.getPanel()?.review ?? null;
    if (button) button.title = reviewTitle(provider);
    const b = await bridge.bank();
    if (!b) { bridge.toast("Review needs your saved answers, and they could not be read."); return; }
    if (bridge.disabledHere(b)) { bridge.toast("Vani is turned off on this site."); return; }
    const refs = bridge.scanFormRefs(document);
    const page = bridge.applicationKey(location.href);
    const lastFillReasons = reasonsByLabel(bridge.getLastFillOutcomes());
    bridge.setReviewing(true);
    if (button) button.disabled = true;
    try {
      const peeked = await bridge.peekLazyOptions(refs);
      const sources: ReviewSource[] = refs.map(ref => {
        let value: string[] = [];
        try { value = bridge.readRefValue(ref); } catch { value = [...ref.info.value]; }
        const opts = peeked.get(ref);
        const info: FieldInfo = opts ? { ...ref.info, options: opts } : ref.info;
        return {
          info, value, filledBy: bridge.filledBy(ref.els[0], value),
          match: bridge.matchField(info, b, location.hostname, Date.now(), page), reason: lastFillReasons.get(ref.info.label),
        };
      });
      const made = buildAutofillRequest(sources, { provider, job: bridge.jobInfo(), href: location.href, bank: b, pageKey: page });
      if (!made.ok) { bridge.toast(`Review: ${made.error}.`); return; }
      const built = made.built;
      const count = built.request.fields.length;
      const note = trimmedNote(built.trimmed);
      bridge.toast(`Asking ${name} to review ${count} fields...` + (note ? ` (${note})` : ""));
      const r = await runJob({
        start: () => bridge.send({ type: "jobStart", kind: "autofill", request: built.request }),
        poll: id => bridge.send({ type: "jobPoll", job: id }),
        onTick: ms => bridge.toast(`${name} is reviewing ${count} fields... ${Math.round(ms / 1000)} s`),
      }, AUTOFILL_TIMEOUT_MS);
      if (!r.ok) { bridge.toast(retell(r, provider).error); return; }
      const parsed = parseAutofillReply(r.reply, built, provider);
      if (!parsed.ok) { bridge.toast(parsed.error); return; }
      showReview(parsed, built, refs, note);
    } finally {
      bridge.setReviewing(false);
      if (button) button.disabled = false;
    }
  }

  function closeReview(): void {
    bridge.setReviewOpen(false);
    bridge.setListForced(null);
    void bridge.scheduleScan();
  }

  function showReview(r: ReviewReply, built: BuiltRequest, refs: readonly FieldRef[], note: string): void {
    bridge.ensurePanel(true); // the reply to a Review the owner asked for is shown even if the panel was closed meanwhile
    const listEl = bridge.getListEl();
    if (!listEl) return;
    bridge.setReviewOpen(true);
    bridge.setListForced(true);
    const listWrap = bridge.getListWrap();
    if (listWrap) listWrap.open = true;
    listEl.textContent = "";
    bridge.expandPanel();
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
    const all = bridge.btn("f", "Apply all changes");
    all.hidden = !sets.some(inApplyAll);
    const close = bridge.btn("s", "Close");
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
        try { if (ref.els.every(e => e.isConnected)) live = bridge.readRefValue(ref); } catch { live = null; }
        change.textContent = changeText(p, sent, live);
        const basis = document.createElement("span");
        basis.className = "chip";
        basis.textContent = p.basis === "bank" ? "from your answers" : "built from your answers";
        const conf = document.createElement("span");
        conf.className = p.confidence === "high" ? "chip on" : "chip warn";
        conf.textContent = p.confidence === "high" ? "sure" : "check";
        const apply = bridge.btn("f", "Apply");
        const run = async (): Promise<boolean | null> => {
          if (apply.disabled) return null;
          const ok = await applyProposal(p, ref, r.provider, status);
          if (ok) apply.disabled = true;
          else if (applyFailsReported++ < MAX_APPLY_FAIL_REPORTS) bridge.sendReport(() => bridge.rowsReport("apply", [bridge.rowOf(ref, "apply_failed", {}, bridge.personalNow())]));
          return ok;
        };
        apply.addEventListener("click", () => {
          if (applying) { bridge.toast("Review is still applying changes. Wait for it to finish."); return; }
          if (bridge.fillClaimHeld()) { bridge.toast(bridge.fillBusyText); return; }
          applying = true;
          bridge.beginFill();
          void run().finally(() => { applying = false; bridge.syncUndo(); });
        });
        if (inApplyAll(p)) appliers.push(run);
        else status.textContent = "Text the AI wrote: read it, then Apply it here. Apply all leaves it out.";
        row.append(apply);
        li.append(change, why, basis, document.createTextNode(" "), conf);
      } else {
        const show = bridge.btn("s", "Show field");
        show.addEventListener("click", () => { if (ref.els[0]?.isConnected) bridge.jumpToField(ref); else status.textContent = "The field is gone from the page."; });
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
    bridge.sendReport(() => {
      const personal = bridge.personalNow();
      const rows: FillReportRow[] = [];
      for (const p of r.proposals) if (p.action === "flag") { const f = refOf(p.id); if (f) rows.push(bridge.rowOf(f, "review_flag", {}, personal)); }
      for (const u of unused) { const f = refOf(u.id); if (f) rows.push(bridge.rowOf(f, "review_unused", {}, personal)); }
      return bridge.rowsReport("review", rows);
    });
    all.addEventListener("click", () => {
      if (applying) { bridge.toast("Review is still applying changes. Wait for it to finish."); return; }
      if (bridge.fillClaimHeld()) { bridge.toast(bridge.fillBusyText); return; }
      applying = true;
      all.disabled = true;
      bridge.beginFill(); // one undo for the whole batch
      void (async () => {
        let done = 0, left = 0;
        try {
          for (const run of appliers) {
            const ok = await run();
            if (ok === true) done++; else if (ok === false) left++;
          }
        } finally {
          applying = false;
          bridge.syncUndo();
        }
        bridge.toast(`Applied ${done} change${done === 1 ? "" : "s"}` + (left ? `, ${left} left as they are (see the list)` : "") + ". Check, then submit yourself.");
      })();
    });
  }

  async function applyProposal(p: Proposal, ref: FieldRef, provider: string, status: HTMLElement): Promise<boolean> {
    if (ref.els.some(e => !e.isConnected)) { status.textContent = "The field is gone from the page."; return false; }
    let value: string[];
    try { value = bridge.readRefValue(ref); } catch { status.textContent = "The field could not be read, so it was left alone."; return false; }
    const check = canApply(ref.info, value, bridge.writeStatus(ref.els[0], value));
    if (!check.ok) { status.textContent = check.why; return false; }
    const o = await bridge.fillRef(ref, reviewMatch(bridge.labelOf(ref), ref.info.kind, proposedValue(p), provider, p.reason), { overwrite: check.overwrite, typeahead: await bridge.readTypeahead(), typeCity: await bridge.readTypeCity() });
    if (!o.filled) { status.textContent = `Not applied: ${bridge.whyNot(o)}.`; return false; }
    bridge.forgetFill(ref);
    let after: string[] | null = null;
    try { after = bridge.readRefValue(ref); } catch { /* unreadable now: saved for review, and a later Save reads it again */ }
    const { save, shows } = settleApply(p, after, o.check === true);
    const of = save === "answer" && p.from.length === 1 ? p.from[0]! : "";
    for (const e of ref.els) {
      if (of) e.setAttribute(bridge.answerOfAttr, of); else e.removeAttribute(bridge.answerOfAttr);
      if (save === "review") e.setAttribute(bridge.aiAttr, JSON.stringify(after ?? proposedValue(p))); else e.removeAttribute(bridge.aiAttr);
    }
    if (after !== null) {
      const field: FieldInfo = { ...ref.info, value: after, drafted: false };
      if (of) field.answerOf = of; else delete field.answerOf;
      if (save === "review") { field.aiApplied = true; field.aiValue = after; } else { delete field.aiApplied; delete field.aiValue; }
      delete field.filledBy;
      delete field.draftText;
      bridge.commitReviewField(ref, field);
    }
    status.textContent = !shows
      ? "Applied, but the field shows something else: check it. Saved for review only."
      : save === "answer"
        ? "Applied. Saved as your answer to this question when you submit or save."
        : "Applied, yellow. Saved for review when you submit or save.";
    return true;
  }

  bridge.ai = {
    startDraft,
    beginDraft,
    suggestAll,
    reviewAll,
    runJob,
  };
}

if (typeof window !== "undefined" && window.__vaniBridge) {
  initAi(window.__vaniBridge);
}
