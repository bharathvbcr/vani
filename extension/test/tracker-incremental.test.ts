import { describe, expect, test } from "bun:test";
import { join } from "node:path";

describe("tracker incremental mutation-delta indexing", () => {
  test("capture-phase input events resolve lazily on local scope with zero full-document scanForm calls, and added subtrees index asynchronously", async () => {
    const script = `
      import { mock } from "bun:test";
      import { emptyBank } from "./src/types";

      const scanRoots = [];
      const mkInfo = (label, value) => ({
        kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [value],
      });
      const body = { nodeType: 1, tagName: "BODY" };
      const docEl = { nodeType: 1, tagName: "HTML" };
      const fieldWrapper = { nodeType: 1, tagName: "DIV", parentElement: body, isConnected: true, closest: () => null };
      const inputEl = {
        nodeType: 1, tagName: "INPUT", parentElement: fieldWrapper, isConnected: true,
        closest: (sel) => (sel.includes("input") ? inputEl : null),
        getAttribute: () => null,
      };
      const addedWrapper = { nodeType: 1, tagName: "DIV", parentElement: body, isConnected: true, closest: () => null };
      const addedInput = {
        nodeType: 1, tagName: "INPUT", parentElement: addedWrapper, isConnected: true,
        closest: (sel) => (sel.includes("input") ? addedInput : null),
        getAttribute: () => null,
      };

      const real = await import("./src/extract");
      mock.module("./src/extract", () => ({
        ...real,
        readRefValue: (r) => r.info.value,
        scanForm: (root) => {
          scanRoots.push(root);
          if (root === fieldWrapper || root === inputEl) {
            return { roots: [], refs: [{ info: mkInfo("First Name", "Ada"), els: [inputEl], widget: "native", manual: "" }] };
          }
          if (root === addedWrapper || root === addedInput) {
            return { roots: [], refs: [{ info: mkInfo("City", "London"), els: [addedInput], widget: "native", manual: "" }] };
          }
          return { roots: [], refs: [
            { info: mkInfo("First Name", "Ada"), els: [inputEl], widget: "native", manual: "" },
            { info: mkInfo("City", "London"), els: [addedInput], widget: "native", manual: "" },
          ] };
        },
      }));

      let moCb = null;
      globalThis.MutationObserver = class {
        constructor(cb) { moCb = cb; }
        observe() {}
        disconnect() {}
      };

      const { createTracker } = await import("./src/tracker");
      const listeners = new Map();
      const target = () => ({
        addEventListener(t, fn) { listeners.set(t, [...(listeners.get(t) ?? []), fn]); },
        removeEventListener() {},
        fire(t, el) {
          const ev = Object.assign(new Event(t), { composedPath: () => [el] });
          for (const fn of listeners.get(t) ?? []) fn(ev);
        },
      });
      const win = Object.assign(target(), { location: { href: "https://jobs.example/apply" } });
      const doc = Object.assign(target(), { nodeType: 9, defaultView: win, body, documentElement: docEl, visibilityState: "visible" });

      const timers = [];
      const clock = {
        now: () => 1000,
        setTimer: (fn, ms) => { const h = { fn, ms, cleared: false }; timers.push(h); return h; },
        clearTimer: (h) => { if (h) h.cleared = true; },
      };

      const tracker = createTracker({
        doc, host: "jobs.example", getBank: async () => emptyBank(), isTrusted: () => true,
        send: async () => ({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: [0] }),
        clock,
      });

      // 1. Capture-phase input event on inputEl resolves lazily on fieldWrapper, NEVER doc.
      doc.fire("input", inputEl);
      const docScansOnInput = scanRoots.filter(r => r === doc).length;
      const localScansOnInput = scanRoots.filter(r => r === fieldWrapper).length;

      // 2. Second input on same control hits cache: zero additional scanForm calls.
      const beforeSecondInput = scanRoots.length;
      doc.fire("input", inputEl);
      const scansOnSecondInput = scanRoots.length - beforeSecondInput;

      // 3. MutationObserver enqueues added subtree asynchronously; draining indexes only addedWrapper, not doc.
      moCb([{ addedNodes: [addedWrapper], removedNodes: [] }]);
      const beforeDrain = scanRoots.length;
      for (const t of [...timers]) { if (!t.cleared && t.ms === 0) t.fn(); }
      const addedSubtreeScans = scanRoots.slice(beforeDrain).filter(r => r === addedWrapper).length;
      const docScansAfterMutation = scanRoots.filter(r => r === doc).length;

      tracker.dispose();
      console.log(JSON.stringify({ docScansOnInput, localScansOnInput, scansOnSecondInput, addedSubtreeScans, docScansAfterMutation }));
    `;
    const p = Bun.spawn([process.execPath, "-e", script], {
      cwd: join(import.meta.dir, ".."),
      stdout: "pipe",
      stderr: "pipe",
    });
    const [out, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
    expect(await p.exited, err).toBe(0);
    const got = JSON.parse(out.trim().split("\n").pop() ?? "{}") as Record<string, number>;
    expect(got).toEqual({
      docScansOnInput: 0,
      localScansOnInput: 1,
      scansOnSecondInput: 0,
      addedSubtreeScans: 1,
      docScansAfterMutation: 0,
    });
  });
});
