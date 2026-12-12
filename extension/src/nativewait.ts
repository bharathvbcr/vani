// The native waits a Fill makes (resume, cover letter, contacts get and choose) are bounded by the time the Fill has left, in
// two places that share this file: the page asks for no more than that (askWithin) and the background never waits on the Mac
// app past it (budgeted), so a Mac app that has stopped answering costs the Fill its own deadline and not each call's limit.
// A call cut this way answers DEADLINE_REPLY, which resume.ts, cover.ts and contacts.ts read as the did-not-run reasons they
// already have. No DOM here, so `bun test` covers it.

/** The most a message may ask the background to wait: a Fill's hard deadline is 15 s, so a longer budget is not one. */
export const MAX_BUDGET_MS = 60_000;

/** A budget a message may carry: a finite number of ms, above zero and at most MAX_BUDGET_MS. Anything else is refused, so a budget only ever shortens a wait. */
export const validBudget = (x: unknown): x is number => typeof x === "number" && Number.isFinite(x) && x > 0 && x <= MAX_BUDGET_MS;

/** The reply of a native call that was not made, or not waited for, because the Fill's time was spent. Never the reply of a host with no Jarvis. */
export const DEADLINE_REPLY = { error: "the Fill ran out of time before the Vani Apply Mac app answered", code: "deadline" } as const;

/** The budget field of a message: nothing when there is none (a call outside a Fill), so such a message is the one it always was. */
export const budgetField = (budgetMs: number | undefined): { budgetMs?: number } => (budgetMs === undefined ? {} : { budgetMs });

/** One timer; the wait ends with `over` when it fires. */
function afterMs<T>(ms: number, over: T): { timer: Promise<T>; stop(): void } {
  let handle: ReturnType<typeof setTimeout> | undefined;
  const timer = new Promise<T>(resolve => { handle = setTimeout(() => resolve(over), ms); });
  return { timer, stop: () => clearTimeout(handle) };
}

/**
 * One native ask made on behalf of a Fill whose hard deadline is `until` (epoch ms). Nothing is sent once it has passed;
 * otherwise `ask` is given the time left (to pass on as the message's budget) and its answer is waited for no longer than that,
 * so a background that never answers cannot hold the Fill. A rejection of `ask` is the caller's, as it is without a deadline.
 * With no `until` this is `ask()`.
 */
export async function askWithin(until: number | undefined, ask: (budgetMs?: number) => Promise<unknown>, now: () => number = Date.now): Promise<unknown> {
  if (until === undefined) return ask();
  const left = until - now();
  if (!(left > 0)) return DEADLINE_REPLY;
  const wait = afterMs(left, DEADLINE_REPLY);
  const asked = ask(Math.min(left, MAX_BUDGET_MS));
  asked.catch(() => undefined); // an answer that comes after the cut is dropped, and so is its failure
  try { return await Promise.race([asked, wait.timer]); } finally { wait.stop(); }
}

/** The transport's call: `ms` is its own limit. */
export type NativeCall = (msg: object, ms: number) => Promise<unknown>;

/**
 * `native` for one message that carries a budget (ms from now; absent means no budget and `native` itself). Each call made
 * through it starts only while time is left, waits min(its own limit, what is left) and is cut when that is spent, whatever
 * the transport does with its limit (the port clamps short ops to its own and retries a dropped one).
 *
 * When the budget is the shorter limit, the transport's own timer and the cut fall due at the same moment, and the transport's
 * can fire first: the port's retry of a failed connect re-reads the millisecond clock and arms its timer up to 1 ms short of the
 * cut's. What settles once the budget is spent is therefore the cut, not the transport's "timed out" (which native() reports as
 * an unreachable app): only an answer inside the budget is the answer.
 */
export function budgeted(native: NativeCall, budgetMs: number | undefined, now: () => number = Date.now): NativeCall {
  if (budgetMs === undefined) return native;
  const end = now() + budgetMs;
  return async (msg, ms) => {
    const left = end - now();
    if (!(left > 0)) return DEADLINE_REPLY;
    const wait = afterMs(left, DEADLINE_REPLY);
    const call = native(msg, Math.min(ms, left));
    call.catch(() => undefined);
    try {
      const r = await Promise.race([call, wait.timer]);
      return end - now() > 0 ? r : DEADLINE_REPLY;
    } finally { wait.stop(); }
  };
}
