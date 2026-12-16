import { afterAll, describe, expect, test } from "bun:test";
import { postLoopbackJson } from "./loopback-post";

// The worker hooks in live-bg.ts post to the eval bridge on 127.0.0.1. A bridge that accepts the
// connection and then stalls must not hold the hook (and the Fill waiting on it) past the deadline.
const stalls: Array<() => void> = [];
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  // Longer than every deadline below, so only postLoopbackJson's own deadline can end a stalled exchange.
  idleTimeout: 60,
  fetch(req) {
    const path = new URL(req.url).pathname;
    if (path === "/ok") return Response.json({ available: true, pairs: [] });
    if (path === "/teapot") return new Response("no", { status: 418 });
    if (path === "/bad") return Response.json({ error: "no recorded rework reply", code: "bad_request" }, { status: 404 });
    if (path === "/plain-500") return new Response("internal server error\n", { status: 500, headers: { "content-type": "text/plain" } });
    if (path === "/no-reply") return new Promise<Response>(resolve => { stalls.push(() => resolve(new Response("late"))); });
    // Headers and the start of the body, then nothing.
    const stream = new ReadableStream({
      start(c) { c.enqueue(new TextEncoder().encode('{"available":')); stalls.push(() => { try { c.close(); } catch { /* already closed */ } }); },
    });
    return new Response(stream, { headers: { "content-type": "application/json" } });
  },
});
const base = `http://127.0.0.1:${server.port}`;
afterAll(() => { for (const s of stalls) s(); server.stop(true); });

describe("postLoopbackJson", () => {
  test("returns the parsed reply", async () => {
    expect(await postLoopbackJson(`${base}/ok`, { texts: [] }, 2000)).toEqual({ ok: true, status: 200, json: { available: true, pairs: [] } });
  });
  test("returns a non-2xx status without its body", async () => {
    expect(await postLoopbackJson(`${base}/teapot`, {}, 2000)).toEqual({ ok: false, status: 418, json: null });
  });
  test("parses a JSON error body when asked to", async () => {
    expect(await postLoopbackJson(`${base}/bad`, {}, 2000, { parseErrorBody: true })).toEqual({ ok: false, status: 404, json: { error: "no recorded rework reply", code: "bad_request" } });
  });
  test("preserves HTTP status and raw text when a non-2xx reply is not JSON", async () => {
    expect(await postLoopbackJson(`${base}/plain-500`, {}, 2000, { parseErrorBody: true })).toEqual({
      ok: false,
      status: 500,
      json: null,
      rawText: "internal server error\n",
    });
  });
  test("rejects when the server sends no reply by the deadline", async () => {
    const t0 = Date.now();
    await expect(postLoopbackJson(`${base}/no-reply`, {}, 200)).rejects.toThrow(/no reply|abort|timed out/i);
    expect(Date.now() - t0).toBeLessThan(1500);
  }, 3000);
  test("rejects when the body stalls after the headers", async () => {
    const t0 = Date.now();
    await expect(postLoopbackJson(`${base}/stall-body`, {}, 200)).rejects.toThrow(/no reply|abort|timed out/i);
    expect(Date.now() - t0).toBeLessThan(1500);
  }, 3000);
});
