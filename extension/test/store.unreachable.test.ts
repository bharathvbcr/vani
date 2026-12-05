// A bank kept by the Mac app is never answered from the browser: once this install has moved its answers to the
// Vani Apply Mac app, a Mac app that does not answer is an error for every read and write, and nothing is read from
// or written to chrome.storage.local in its place. An install that never reached the Mac app keeps its browser bank.
import { describe, expect, test } from "bun:test";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { type LocalArea, type Transport, createStore } from "../src/store";

function answer(key: string, value: string, updatedAt = "2026-05-01T00:00:00Z"): Answer {
  return { key, labels: [key], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt, review: false };
}

function bankOf(...as: Answer[]): Bank {
  const b = emptyBank();
  for (const a of as) b.answers[a.key] = a;
  return b;
}

/** A Mac app that answers ping, get, put and patch; `mode` says how it fails when it does. */
class Host {
  rev = 0;
  bank: Bank = bankOf(answer("city", "Berlin"));
  mode: "up" | "down" | "hung" | "silent" = "up";
  calls: Array<Record<string, unknown>> = [];
  transport: Transport = async msg => {
    const m = msg as Record<string, unknown>;
    this.calls.push(m);
    if (this.mode === "down") throw new Error("Specified native messaging host not found.");
    if (this.mode === "hung") return new Promise(() => undefined);
    if (this.mode === "silent") return undefined;
    switch (m.op) {
      case "ping": return { ok: true, protocol: 1, rev: this.rev };
      case "get": return { rev: this.rev, bank: this.bank };
      case "put": {
        if (m.baseRev !== this.rev) return { conflict: true, rev: this.rev, bank: this.bank };
        this.rev++;
        this.bank = m.bank as Bank;
        return { rev: this.rev, droppedSecret: 0 };
      }
      case "patch": {
        const answers = { ...this.bank.answers };
        for (const k of (m.delete as string[]) ?? []) delete answers[k];
        for (const a of (m.upsert as Answer[]) ?? []) answers[a.key] = a;
        this.rev++;
        this.bank = { ...this.bank, answers };
        return { rev: this.rev, droppedSecret: 0 };
      }
      default: return { error: "unknown op" };
    }
  };
  count(op: string): number { return this.calls.filter(c => c.op === op).length; }
}

/** chrome.storage.local; `failSetOf` makes a set that carries that key reject (a full or broken storage area). */
class Local implements LocalArea {
  data: Record<string, unknown> = {};
  writes: Array<Record<string, unknown>> = [];
  failSetOf: string | null = null;
  async get(k: string) { return k in this.data ? { [k]: this.data[k] } : {}; }
  async set(i: Record<string, unknown>) {
    if (this.failSetOf !== null && this.failSetOf in i) throw new Error("quota exceeded");
    this.writes.push(i);
    Object.assign(this.data, i);
  }
  async remove(k: string) { delete this.data[k]; }
}

function boot() {
  const host = new Host();
  const local = new Local();
  const clock = { t: 1_000 };
  // A fresh store over the same host and storage is a restarted background worker.
  const start = () => createStore({ transport: host.transport, local, timeoutMs: 30, now: () => clock.t });
  return { host, local, clock, start };
}

/** Past the 30 s in which a ping that answered is trusted. */
const LATER = 31_000;
const unreachable = { name: "BankUnreachableError" };

/** Every key the browser bank lives under has no value written while the Mac app was away. */
function noBrowserBankWritten(local: Local, from: number): void {
  for (const w of local.writes.slice(from)) expect(Object.keys(w)).not.toContain("vaniBank");
}

describe("store: a migrated install whose Mac app does not answer", () => {
  test("reads reject with BankUnreachableError and never serve the browser copy", async () => {
    const { host, local, clock, start } = boot();
    const store = start();
    expect((await store.loadBank()).answers.city!.value).toEqual(["Berlin"]);
    // A copy left in the browser (written by an older build during an outage) must not stand in for the Mac app's bank.
    local.data.vaniBank = bankOf(answer("stray", "x"));
    local.data.vaniBankMerged = "";
    host.mode = "down";
    clock.t += LATER;
    await expect(store.loadSnapshot()).rejects.toMatchObject(unreachable);
    await expect(store.loadSnapshot({ fresh: true })).rejects.toMatchObject(unreachable);
    await expect(store.loadBank()).rejects.toMatchObject(unreachable);
    await expect(store.storageMode()).rejects.toMatchObject(unreachable);
  });

  test("writes reject and nothing is written to the browser bank", async () => {
    const { host, local, clock, start } = boot();
    const store = start();
    await store.loadBank();
    const before = local.writes.length;
    host.mode = "down";
    clock.t += LATER;
    await expect(store.updateBank(b => ({ ...b, answers: { ...b.answers, late: answer("late", "y") } }))).rejects.toMatchObject(unreachable);
    await expect(store.replaceBank(bankOf(answer("imported", "z")))).rejects.toMatchObject(unreachable);
    await expect(store.patchAnswers([answer("new", "n")], ["city"])).rejects.toMatchObject(unreachable);
    await expect(store.patchAnswers([answer("new", "n")], [], 0)).rejects.toMatchObject(unreachable);
    expect(local.data.vaniBank).toBeUndefined();
    noBrowserBankWritten(local, before);
    expect(host.count("put") + host.count("patch")).toBe(0);
  });

  test("a hung Mac app (timeout) and one that closes without a reply are the same error", async () => {
    for (const mode of ["hung", "silent"] as const) {
      const { host, local, clock, start } = boot();
      const store = start();
      await store.loadBank();
      host.mode = mode;
      clock.t += LATER;
      await expect(store.loadBank()).rejects.toMatchObject(unreachable);
      await expect(store.updateBank(b => b)).rejects.toMatchObject(unreachable);
      expect(local.data.vaniBank).toBeUndefined();
    }
  });

  test("a Mac app that stops answering inside the 30 s window is the same error, not a different one", async () => {
    const { host, start } = boot();
    const store = start();
    await store.loadBank({ fresh: true });
    host.mode = "down";
    await expect(store.loadBank({ fresh: true })).rejects.toMatchObject(unreachable);
    await expect(store.loadBank()).rejects.toMatchObject(unreachable);
  });

  test("concurrent and repeated reads and writes during the outage all reject; none reaches the browser bank", async () => {
    const { host, local, clock, start } = boot();
    const store = start();
    await store.loadBank();
    const before = local.writes.length;
    host.mode = "down";
    clock.t += LATER;
    const ops: Array<Promise<unknown>> = [
      ...Array.from({ length: 10 }, () => store.loadBank()),
      ...Array.from({ length: 5 }, (_, i) => store.updateBank(b => ({ ...b, answers: { ...b.answers, [`w${i}`]: answer(`w${i}`, "v") } }))),
      ...Array.from({ length: 5 }, (_, i) => store.patchAnswers([answer(`p${i}`, "v")])),
    ];
    const settled = await Promise.allSettled(ops);
    expect(settled.every(s => s.status === "rejected" && (s.reason as Error).name === "BankUnreachableError")).toBe(true);
    noBrowserBankWritten(local, before);
    expect(local.data.vaniBank).toBeUndefined();
  });

  test("when the Mac app answers again its bank is served and a write lands there", async () => {
    const { host, local, clock, start } = boot();
    const store = start();
    await store.loadBank();
    host.mode = "down";
    clock.t += LATER;
    await expect(store.loadBank()).rejects.toMatchObject(unreachable);
    host.mode = "up";
    expect((await store.loadBank()).answers.city!.value).toEqual(["Berlin"]);
    await store.updateBank(b => ({ ...b, answers: { ...b.answers, late: answer("late", "y") } }));
    expect(host.bank.answers.late).toBeDefined();
    expect(local.data.vaniBank).toBeUndefined();
  });

  test("the fact survives a background restart", async () => {
    const { host, local, clock, start } = boot();
    await start().loadBank();
    host.mode = "down";
    clock.t += LATER;
    const restarted = start();
    await expect(restarted.loadBank()).rejects.toMatchObject(unreachable);
    await expect(restarted.updateBank(b => b)).rejects.toMatchObject(unreachable);
    expect(local.data.vaniBank).toBeUndefined();
  });

  test("an install that merged its browser bank before the marker existed counts as migrated", async () => {
    const { host, local, start } = boot();
    // What an older build left behind: the digest of the browser bank it merged, and no browser bank.
    local.data.vaniBankMerged = "a".repeat(64);
    host.mode = "down";
    await expect(start().loadBank()).rejects.toMatchObject(unreachable);
  });

  test("a ping that answered is recorded even after one failed write of the record, and this worker keeps it meanwhile", async () => {
    const { host, local, clock, start } = boot();
    local.failSetOf = "vaniBankHome";
    const store = start();
    await store.loadBank();
    host.mode = "down";
    clock.t += LATER;
    await expect(store.loadBank()).rejects.toMatchObject(unreachable); // known to this worker though not stored
    expect(local.data.vaniBank).toBeUndefined();
    local.failSetOf = null;
    host.mode = "up";
    await store.loadBank();
    host.mode = "down";
    clock.t += LATER;
    await expect(start().loadBank()).rejects.toMatchObject(unreachable); // stored now: a restart knows it too
  });

  test("a storage area that cannot be read during the outage is not taken as a browser-only install", async () => {
    const { host, local, clock, start } = boot();
    const store = start();
    await store.loadBank();
    host.mode = "down";
    clock.t += LATER;
    local.get = async () => { throw new Error("storage unavailable"); };
    await expect(store.loadBank()).rejects.toThrow();
    await expect(store.updateBank(b => b)).rejects.toThrow();
    expect(local.data.vaniBank).toBeUndefined();
  });
});

describe("store: an install that never reached the Mac app", () => {
  test("a ping that fails serves the browser bank, and it stays writable", async () => {
    const { host, local, start } = boot();
    host.mode = "down";
    local.data.vaniBank = bankOf(answer("own", "mine"));
    const store = start();
    expect(await store.storageMode()).toBe("browser");
    expect((await store.loadSnapshot()).rev).toBeNull();
    expect((await store.loadBank()).answers.own!.value).toEqual(["mine"]);
    await store.updateBank(b => ({ ...b, answers: { ...b.answers, more: answer("more", "x") } }));
    const patched = await store.patchAnswers([answer("patched", "p")], ["own"]);
    expect(patched.rev).toBe(0);
    expect(Object.keys((local.data.vaniBank as Bank).answers).sort()).toEqual(["more", "patched"]);
    await store.replaceBank(bankOf(answer("imported", "i")));
    expect(Object.keys((await store.loadBank()).answers)).toEqual(["imported"]);
    // A browser write clears the merge digest to "": that is not a record of a move to the Mac app.
    expect(local.data.vaniBankMerged).toBe("");
    expect(local.data.vaniBankHome).toBeUndefined();
  });

  test("an empty install with no Mac app reads an empty bank; a restart and a timeout change nothing", async () => {
    for (const mode of ["down", "hung", "silent"] as const) {
      const { host, start } = boot();
      host.mode = mode;
      expect((await start().loadBank()).answers).toEqual({});
      expect((await start().loadBank()).answers).toEqual({});
    }
  });

  test("concurrent writes with no Mac app lose no answers", async () => {
    const { host, local, start } = boot();
    host.mode = "down";
    const store = start();
    await Promise.all(Array.from({ length: 8 }, (_, i) => store.updateBank(b => ({ ...b, answers: { ...b.answers, [`w${i}`]: answer(`w${i}`, "v") } }))));
    expect(Object.keys((local.data.vaniBank as Bank).answers)).toHaveLength(8);
  });

  test("a browser install that later reaches the Mac app moves its answers there and is migrated from then on", async () => {
    const { host, local, clock, start } = boot();
    host.mode = "down";
    const store = start();
    await store.updateBank(b => ({ ...b, answers: { ...b.answers, mine: answer("mine", "m") } }));
    host.mode = "up";
    clock.t += LATER;
    expect(Object.keys((await store.loadBank()).answers).sort()).toEqual(["city", "mine"]);
    expect(local.data.vaniBank).toBeUndefined();
    host.mode = "down";
    clock.t += LATER;
    await expect(store.loadBank()).rejects.toMatchObject(unreachable);
    await expect(start().loadBank()).rejects.toMatchObject(unreachable);
  });
});
