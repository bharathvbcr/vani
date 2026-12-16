// Pure unit tests for TabJobResolver (no DOM, no chrome.* globals, no background.ts harness).
import { describe, expect, test } from "bun:test";
import { createFindCache } from "../src/jobfind";
import { MAX_JOB_URL } from "../src/messages";
import { createSessionMapStore } from "../src/sessionstore";
import { type TabJobEntry, sanitizeTabJobEntry } from "../src/tabcontext";
import {
  MAX_JOB_ROW_PROBES,
  MAX_TAB_JOBS,
  type TabJobResult,
  createTabJobResolver,
  isFoundJobReply,
  normalizeResolvedJobUrl,
} from "../src/tabjobresolver";

const POSTING = "https://careers.acme.com/jobs/42";
const APPLY_STEP = "https://careers.acme.com/apply/review";
const CONFIRM_SUBDOMAIN = "https://confirm.acme.com/thanks";
const ATS_IFRAME = "https://boards.greenhouse.io/acme/jobs/42";
const TRACKED = (url = POSTING, extraJob: Record<string, unknown> = {}) => ({
  found: true,
  url,
  matches: 1,
  job: {
    key: "gh:acme:42",
    company: "Acme",
    title: "Staff Engineer",
    status: "digested",
    matchedOn: "url",
    row: null,
    ...extraJob,
  },
});

function setup(
  nativeFn: (url: string) => unknown,
  opts: { frames?: Record<number, string[]>; startAt?: number } = {},
) {
  let clock = opts.startAt ?? 10_000_000;
  const calls: string[] = [];
  const findCache = createFindCache({
    native: async url => {
      calls.push(url);
      return nativeFn(url);
    },
    now: () => clock,
  });
  const frames = opts.frames ?? {};
  const frameRegistry = {
    pages: async (tabId: number) => frames[tabId] ?? [],
  };
  const tabJobStore = createSessionMapStore<TabJobEntry<TabJobResult>>({
    maxEntries: MAX_TAB_JOBS,
    sanitize: raw => {
      const entry = sanitizeTabJobEntry<TabJobResult>(raw, clock);
      return entry && isFoundJobReply(entry.result) ? entry : null;
    },
    sortKey: e => e.expires,
  });
  const resolver = createTabJobResolver({
    findCache,
    frameRegistry,
    tabJobStore,
    now: () => clock,
  });
  return {
    resolver,
    findCache,
    tabJobStore,
    calls,
    advance: (ms: number) => { clock += ms; },
  };
}

describe("TabJobResolver", () => {
  test("primary URL lookup caches result in tabJobStore and exposes cachedJobUrl without native calls", async () => {
    const { resolver, calls } = setup(url => (url === POSTING ? TRACKED() : { found: false }));
    const res = await resolver.resolve({ tabId: 7, tabURL: POSTING }, POSTING);
    expect(isFoundJobReply(res)).toBe(true);
    expect(calls).toEqual([POSTING]);

    // cachedJobUrl reads tabJobStore only and spawns zero native lookups.
    expect(await resolver.cachedJobUrl(7, APPLY_STEP, APPLY_STEP)).toBe(POSTING);
    expect(calls).toEqual([POSTING]);

    // Unrelated origin does not match tabJobStore context.
    expect(await resolver.cachedJobUrl(7, "https://other.example/apply/review", "https://other.example/apply/review")).toBeUndefined();
    expect(calls).toEqual([POSTING]);
  });

  test("probes cross-origin frameRegistry.pages and enforces MAX_JOB_ROW_PROBES and ownOrigin exclusion", async () => {
    const TOP = "https://careers.acme.com/open-roles";
    const SAME_ORIGIN_STALE = "https://careers.acme.com/jobs/99";
    const frames: Record<number, string[]> = {
      7: [
        SAME_ORIGIN_STALE,
        "https://embed1.example/a",
        "https://embed2.example/b",
        ATS_IFRAME,
        "https://embed4.example/d",
        "https://embed5.example/e",
        "https://embed6.example/f",
      ],
    };
    const { resolver, calls } = setup(
      url => (url === ATS_IFRAME ? TRACKED(ATS_IFRAME) : { found: false }),
      { frames },
    );

    const hit = await resolver.resolve({ tabId: 7, tabURL: TOP }, TOP);
    expect(isFoundJobReply(hit)).toBe(true);
    // Same-origin stale frame was excluded; stopped as soon as ATS_IFRAME hit.
    expect(calls).toEqual([TOP, "https://embed1.example/a", "https://embed2.example/b", ATS_IFRAME]);

    // When nothing matches, total fallback probes are capped at MAX_JOB_ROW_PROBES (4).
    const missSetup = setup(() => ({ found: false }), { frames });
    const miss = await missSetup.resolver.resolve({ tabId: 7, tabURL: TOP }, TOP);
    expect(miss).toEqual({ found: false });
    expect(missSetup.calls.length).toBe(1 + MAX_JOB_ROW_PROBES);
    expect(missSetup.calls).not.toContain(SAME_ORIGIN_STALE);
  });

  test("tabJobStore fallback returns cached result on non-fresh lookup and re-validates entry.pageKey on fresh lookup", async () => {
    // eslint-disable-next-line prefer-const
    let mark: string | undefined;
    const { resolver, calls } = setup(url =>
      url === POSTING ? TRACKED(POSTING, mark ? { mark } : {}) : { found: false },
    );

    // Seed tabJobStore on the posting URL.
    await resolver.resolve({ tabId: 7, tabURL: POSTING }, POSTING);
    expect(calls).toEqual([POSTING]);

    // Multi-step /apply route with fresh: false returns cached entry without re-probing POSTING.
    const cached = await resolver.resolve({ tabId: 7, tabURL: APPLY_STEP }, APPLY_STEP);
    expect(isFoundJobReply(cached)).toBe(true);
    expect(calls).toEqual([POSTING, APPLY_STEP]);

    // Now the job is marked Applied in the Mac app; fresh: true (Submit) re-validates entry.pageKey!
    mark = "applied";
    const freshRes = await resolver.resolve({ tabId: 7, tabURL: APPLY_STEP }, APPLY_STEP, { fresh: true }) as {
      found: boolean;
      job?: { mark?: string };
    };
    expect(freshRes.found).toBe(true);
    expect(freshRes.job?.mark).toBe("applied");
    expect(calls).toEqual([POSTING, APPLY_STEP, APPLY_STEP, POSTING]);
  });

  test("fresh lookup does not re-probe entry.pageKey twice when already probed via explicit candidates", async () => {
    let tracked = true;
    const { resolver, calls } = setup(url => (tracked && url === POSTING ? TRACKED() : { found: false }));

    await resolver.resolve({ tabId: 7, tabURL: POSTING }, POSTING);
    expect(calls).toEqual([POSTING]);

    // Job removed from tracker; fresh resolve with explicit candidate POSTING probes POSTING once, not twice.
    tracked = false;
    const res = await resolver.resolve(
      { tabId: 7, tabURL: APPLY_STEP },
      APPLY_STEP,
      { fresh: true, candidates: [POSTING] },
    );
    expect(res).toEqual({ found: false });
    expect(calls).toEqual([POSTING, APPLY_STEP, POSTING]);
  });

  test("explicit candidates survive cross-subdomain redirects even after invalidate clears tabJobStore", async () => {
    const { resolver, calls } = setup(url => (url === POSTING ? TRACKED() : { found: false }));
    await resolver.resolve({ tabId: 7, tabURL: POSTING }, POSTING);

    // Cross-subdomain redirect invalidates tabJobStore.
    await resolver.invalidate(7, CONFIRM_SUBDOMAIN);
    expect(await resolver.cachedJobUrl(7, CONFIRM_SUBDOMAIN, CONFIRM_SUBDOMAIN)).toBeUndefined();

    // Passing the snapshotted POSTING via candidates still resolves on fresh confirmation.
    const res = await resolver.resolve(
      { tabId: 7, tabURL: CONFIRM_SUBDOMAIN },
      CONFIRM_SUBDOMAIN,
      { fresh: true, candidates: [POSTING] },
    );
    expect(isFoundJobReply(res)).toBe(true);
    expect(calls).toEqual([POSTING, CONFIRM_SUBDOMAIN, POSTING]);
  });

  test("stops immediately on ambiguous primary or candidate replies without falling back to tabJobStore", async () => {
    const AMBIGUOUS = { found: false, matches: 2, ambiguous: true };
    const { resolver, calls } = setup(url => (url === POSTING ? TRACKED() : AMBIGUOUS));

    // Seed tabJobStore with POSTING.
    await resolver.resolve({ tabId: 7, tabURL: POSTING }, POSTING);
    expect(calls).toEqual([POSTING]);

    // Ambiguous primary reply stops without probing frames or returning tabJobStore.
    const r1 = await resolver.resolve({ tabId: 7, tabURL: APPLY_STEP }, APPLY_STEP);
    expect(r1).toEqual(AMBIGUOUS);
    expect(calls).toEqual([POSTING, APPLY_STEP]);

    // Ambiguous candidate reply also stops immediately without returning tabJobStore.
    const ambigCand = setup(
      url => {
        if (url === POSTING) return TRACKED();
        if (url === ATS_IFRAME) return AMBIGUOUS;
        return { found: false };
      },
      { frames: { 7: [ATS_IFRAME] } },
    );
    await ambigCand.resolver.resolve({ tabId: 7, tabURL: POSTING }, POSTING);
    const r2 = await ambigCand.resolver.resolve({ tabId: 7, tabURL: APPLY_STEP }, APPLY_STEP);
    expect(r2).toEqual(AMBIGUOUS);
  });

  test("normalizeResolvedJobUrl enforces pageKey and MAX_JOB_URL bounds", () => {
    expect(normalizeResolvedJobUrl("https://Careers.Acme.com/jobs/42/?utm=1#top")).toBe("https://careers.acme.com/jobs/42");
    expect(normalizeResolvedJobUrl("javascript:alert(1)")).toBeUndefined();
    expect(normalizeResolvedJobUrl("")).toBeUndefined();
    expect(normalizeResolvedJobUrl("https://careers.acme.com/" + "a".repeat(MAX_JOB_URL))).toBeUndefined();
  });
});
