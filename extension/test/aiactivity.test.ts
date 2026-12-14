import { describe, expect, test } from "bun:test";
import {
  AI_ACTIVITY_KEY,
  MAX_AI_ACTIVITY_ENTRIES,
  clearAiActivity,
  readAiActivity,
  recordAiActivity,
  sanitizeAiActivityEntry,
  sanitizeProviderName,
} from "../src/aiactivity";
import type { LocalArea } from "../src/store";

class MemoryLocal implements LocalArea {
  data: Record<string, unknown> = {};
  async get(key: string): Promise<Record<string, unknown>> {
    return key in this.data ? { [key]: structuredClone(this.data[key]) } : {};
  }
  async set(items: Record<string, unknown>): Promise<void> {
    for (const [k, v] of Object.entries(items)) this.data[k] = structuredClone(v);
  }
  async remove(key: string): Promise<void> {
    delete this.data[key];
  }
}

describe("outbound AI activity telemetry", () => {
  test("sanitizes provider names and strips any sensitive extra fields", () => {
    expect(sanitizeProviderName("claude-code")).toBe("claude-code");
    expect(sanitizeProviderName("  manvi  ")).toBe("manvi");
    expect(sanitizeProviderName("")).toBe("default");
    expect(sanitizeProviderName("prompt with\nnewline or {json}")).toBe("custom");

    const clean = sanitizeAiActivityEntry({
      at: "2026-12-14T00:00:00Z",
      provider: "antigravity",
      action: "review",
      source: "extension",
      prompt: "SECRET PROMPT TEXT",
      answers: { ssn: "123-45-6789" },
    });
    expect(clean).toEqual({
      at: "2026-12-14T00:00:00Z",
      provider: "antigravity",
      action: "review",
      source: "extension",
    });
    expect(JSON.stringify(clean)).not.toContain("SECRET PROMPT");
    expect(JSON.stringify(clean)).not.toContain("123-45-6789");
  });

  test("records newest-first ring buffer capped at MAX_AI_ACTIVITY_ENTRIES and clears cleanly", async () => {
    const local = new MemoryLocal();
    for (let i = 0; i < MAX_AI_ACTIVITY_ENTRIES + 10; i++) {
      await recordAiActivity(
        { action: "review", provider: `provider-${i}`, at: `2026-12-14T00:00:${String(i).padStart(2, "0")}Z` },
        local,
      );
    }
    const entries = await readAiActivity(local);
    expect(entries.length).toBe(MAX_AI_ACTIVITY_ENTRIES);
    expect(entries[0]?.provider).toBe(`provider-${MAX_AI_ACTIVITY_ENTRIES + 9}`);

    await clearAiActivity(local);
    expect(local.data[AI_ACTIVITY_KEY]).toBeUndefined();
    expect(await readAiActivity(local)).toEqual([]);
  });
});
