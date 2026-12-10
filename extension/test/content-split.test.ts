// Tests for frame gating (content-boot.ts), on-demand feature injection (bootContent / loadFeature),
// and module split boundaries (content-core.ts does not eagerly import crawl or AI modules).
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { checkToBackground, SENDER_POLICY } from "../src/messages";

const root = join(import.meta.dir, "..");

describe("bootContent and loadFeature message validation", () => {
  test("checkToBackground accepts valid bootContent and loadFeature messages", () => {
    expect("msg" in checkToBackground({ type: "bootContent" })).toBe(true);
    expect("msg" in checkToBackground({ type: "loadFeature", feature: "crawl" })).toBe(true);
    expect("msg" in checkToBackground({ type: "loadFeature", feature: "ai" })).toBe(true);
  });

  test("checkToBackground rejects invalid loadFeature names and extra fields", () => {
    expect("error" in checkToBackground({ type: "loadFeature", feature: "evil" })).toBe(true);
    expect("error" in checkToBackground({ type: "loadFeature", feature: "" })).toBe(true);
    expect("error" in checkToBackground({ type: "loadFeature" })).toBe(true);
  });

  test("SENDER_POLICY restricts bootContent and loadFeature to page frames only", () => {
    expect(SENDER_POLICY.bootContent).toEqual(["topFrame", "subframe"]);
    expect(SENDER_POLICY.loadFeature).toEqual(["topFrame", "subframe"]);
  });
});

describe("manifest and split boundaries", () => {
  test("manifest uses content-boot.js for all_frames and declares matching host_permissions", () => {
    const manifest = JSON.parse(readFileSync(join(root, "static/manifest.json"), "utf8")) as {
      content_scripts: Array<{ matches: string[]; js: string[]; all_frames?: boolean }>;
      host_permissions?: string[];
    };
    expect(manifest.content_scripts[0]!.js).toEqual(["content-boot.js"]);
    expect(manifest.content_scripts[0]!.all_frames).toBe(true);
    expect(manifest.host_permissions).toEqual(manifest.content_scripts[0]!.matches);
    expect(manifest.host_permissions?.length).toBe(12);
  });

  test("content-core.ts does not eagerly runtime-import crawl or AI modules", () => {
    const src = readFileSync(join(root, "src/content-core.ts"), "utf8");
    const runtimeImports = [...src.matchAll(/^\s*import\s+(?!type\s)[^;]*?from\s+["']\.\/([^"']+)["']/gm)].map(m => m[1]!);
    for (const forbidden of ["crawler", "scraper", "linkedin", "crawlrun", "ingest", "autofilljob", "suggestjob", "draft"]) {
      expect(runtimeImports).not.toContain(forbidden);
    }
  });
});

describe("content-boot.ts frame gate", () => {
  async function runBoot(opts: {
    top?: boolean;
    sameOriginParent?: boolean;
    alreadyApplied?: boolean;
    alreadyBooted?: boolean;
  }): Promise<unknown[]> {
    const sent: unknown[] = [];
    const prevWindow = (globalThis as Record<string, unknown>).window;
    const prevChrome = (globalThis as Record<string, unknown>).chrome;

    const fakeWin: Record<string, unknown> = {};
    if (opts.alreadyApplied) fakeWin.__vaniApply = true;
    if (opts.alreadyBooted) fakeWin.__vaniBooted = true;
    if (opts.top) {
      fakeWin.top = fakeWin;
      fakeWin.parent = fakeWin;
    } else {
      fakeWin.top = {};
      if (opts.sameOriginParent) {
        fakeWin.parent = { document: {} };
      } else {
        fakeWin.parent = {
          get document(): never {
            throw new Error("Blocked a frame with origin from accessing a cross-origin frame.");
          },
        };
      }
    }

    (globalThis as Record<string, unknown>).window = fakeWin;
    (globalThis as Record<string, unknown>).chrome = {
      runtime: {
        sendMessage: (msg: unknown) => {
          sent.push(msg);
          return Promise.resolve({ ok: true });
        },
      },
    };
    try {
      await import(`../src/content-boot.ts?case=${Math.random()}`);
      await Promise.resolve();
    } finally {
      (globalThis as Record<string, unknown>).window = prevWindow;
      (globalThis as Record<string, unknown>).chrome = prevChrome;
    }
    return sent;
  }

  test("top frame requests bootContent once", async () => {
    expect(await runBoot({ top: true })).toEqual([{ type: "bootContent" }]);
  });

  test("same-origin child iframe skips bootContent", async () => {
    expect(await runBoot({ top: false, sameOriginParent: true })).toEqual([]);
  });

  test("cross-origin iframe requests bootContent", async () => {
    expect(await runBoot({ top: false, sameOriginParent: false })).toEqual([{ type: "bootContent" }]);
  });

  test("idempotent when __vaniApply or __vaniBooted is already set", async () => {
    expect(await runBoot({ top: true, alreadyApplied: true })).toEqual([]);
    expect(await runBoot({ top: true, alreadyBooted: true })).toEqual([]);
  });
});
