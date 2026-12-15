// Bounded JSON POST from the test worker (live-bg.ts) to the eval bridge on 127.0.0.1.
// Never shipped. The native-message stand-in that calls it has no deadline of its own, so the
// deadline here covers the whole exchange: connecting, the reply headers and the body read.

/** Matches the Go bridge's write timeout (internal/autofill/eval newBridgeHTTPServer): past it no reply is coming. */
export const LOOPBACK_POST_MS = 60_000;

export interface LoopbackReply {
  ok: boolean;
  status: number;
  /** The parsed body of a 2xx reply (or of any reply with parseErrorBody); null otherwise, the body discarded unread. */
  json: unknown;
}

export interface LoopbackPostOptions {
  /** Parse a non-2xx body as JSON too (the /autofill endpoint answers errors as {error, code}). */
  parseErrorBody?: boolean;
}

export async function postLoopbackJson(url: string, body: unknown, timeoutMs: number = LOOPBACK_POST_MS, opts: LoopbackPostOptions = {}): Promise<LoopbackReply> {
  const ac = new AbortController();
  const timer = setTimeout(() => ac.abort(new Error(`eval bridge: no reply from ${url} in ${timeoutMs} ms`)), timeoutMs);
  try {
    const res = await fetch(url, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(body),
      signal: ac.signal,
    });
    if (!res.ok && !opts.parseErrorBody) {
      await res.body?.cancel().catch(() => undefined);
      return { ok: false, status: res.status, json: null };
    }
    return { ok: res.ok, status: res.status, json: await res.json() };
  } catch (e) {
    if (ac.signal.aborted) throw ac.signal.reason instanceof Error ? ac.signal.reason : new Error(`eval bridge: no reply from ${url} in ${timeoutMs} ms`);
    throw e;
  } finally {
    clearTimeout(timer);
  }
}
