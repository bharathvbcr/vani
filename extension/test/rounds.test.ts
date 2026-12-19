import { describe, expect, test } from "bun:test";
import { MAX_OBSERVED_ROOTS, SETTLE_ATTRIBUTES, SETTLE_OBSERVER_INIT, carryMatches, createRetryState, observeRoots, recordAttempts, runRounds, untriedRefs, waitForQuiet } from "../src/rounds";

// A fake page: fields appear when another is filled, as a state list does after the country.
interface FakeEl { id: string; isConnected: boolean }
interface FakeRef { id: string; els: FakeEl[]; info: { value: string[]; kind: string; label: string; name: string; options: string[]; multi?: boolean }; widget: string; manual: string }
interface FakeOutcome { filled: boolean; reason?: string; retryable?: boolean; mutated?: boolean; wiped?: boolean }

const el = (id: string, isConnected = true): FakeEl => ({ id, isConnected });
const field = (id: string, e: FakeEl = el(id), value: string[] = []): FakeRef =>
  ({ id, els: [e], info: { value, kind: "text", label: id, name: id, options: [] }, widget: "native", manual: "" });
const asEl = (e: FakeEl): Element => e as unknown as Element;

function page(initial: FakeRef[]) {
  const p = {
    fields: initial,
    rounds: [] as string[][],
    clock: 0,
    settles: [] as number[],
    /** What filling does to the page: id -> fields it adds. */
    reveals: {} as Record<string, FakeRef[]>,
    cost: 0,
    never: new Set<string>(),
  };
  const deps = {
    scan: () => p.fields.slice(),
    fill: async (refs: FakeRef[], round: number): Promise<FakeOutcome[]> => {
      p.rounds.push(refs.map(r => r.id));
      p.clock += p.cost;
      return refs.map(r => {
        if (p.never.has(r.id)) return { filled: false, reason: "no_match" };
        r.info.value = ["x"];
        if (p.reveals[r.id]) p.fields = [...p.fields, ...p.reveals[r.id]!.map(f => ({ ...f }))];
        return { filled: true };
      });
    },
    settle: async (ms: number) => { p.settles.push(ms); p.clock += 250; },
    now: () => p.clock,
  };
  return { p, deps };
}

describe("runRounds", () => {
  test("a caller's wall-clock deadline that has passed ends the rounds with the budget stop: no settle, no rescan, no round 2", async () => {
    const { p, deps } = page([field("country"), field("name")]);
    p.reveals.country = [field("state")];
    const stops: Array<string | undefined> = [];
    const out = await runRounds<FakeRef, FakeOutcome>({ ...deps, pastDeadline: () => true, onRound: s => stops.push(s.stop) } as never);
    expect(p.rounds).toEqual([["country", "name"]]);
    expect(p.settles).toEqual([]);
    expect(stops).toEqual(["budget"]);
    expect(out.length).toBe(2);
  });

  test("a deadline that passes while the page settles ends the rounds before the rescan", async () => {
    const { p, deps } = page([field("country")]);
    p.reveals.country = [field("state")];
    let passed = false;
    const out = await runRounds<FakeRef, FakeOutcome>({ ...deps, settle: async (ms: number) => { p.settles.push(ms); passed = true; }, pastDeadline: () => passed } as never);
    expect(p.rounds).toEqual([["country"]]);
    expect(out.length).toBe(1);
  });

  test("a state list that appears only after the country is filled is filled in round 2", async () => {
    const { p, deps } = page([field("country"), field("name")]);
    p.reveals.country = [field("state")];
    const out = await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["country", "name"], ["state"]]);
    expect(out.filter(o => o.filled).length).toBe(3);
  });

  test("an 'Other: please specify' box that appears after a radio is filled", async () => {
    const { p, deps } = page([field("choice")]);
    p.reveals.choice = [field("other")];
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["choice"], ["other"]]);
  });

  test("a page where nothing appears settles once and stops after round 1", async () => {
    const { p, deps } = page([field("a"), field("b")]);
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["a", "b"]]);
    expect(p.settles.length).toBe(1);
  });

  test("a round that filled nothing does not wait for the page", async () => {
    const { p, deps } = page([field("a")]);
    p.never.add("a");
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.settles).toEqual([]);
  });

  test("a page that grows a new field after every fill stops after 3 rounds", async () => {
    const { p, deps } = page([field("f0")]);
    for (let i = 0; i < 10; i++) p.reveals[`f${i}`] = [field(`f${i + 1}`)];
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["f0"], ["f1"], ["f2"]]);
  });

  test("a slow page stops at the 6 s budget, not starting a round it has no time for", async () => {
    const { p, deps } = page([field("f0")]);
    for (let i = 0; i < 10; i++) p.reveals[`f${i}`] = [field(`f${i + 1}`)];
    p.cost = 3000; // each round takes 3 s
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    // round 1 ends at 3000, settle to 3250, round 2 ends at 6250: the budget is spent, so no round 3.
    expect(p.rounds).toEqual([["f0"], ["f1"]]);
  });

  test("the wait for quiet is capped by what is left of the budget", async () => {
    const { p, deps } = page([field("f0")]);
    p.reveals.f0 = [field("f1")];
    p.cost = 5500;
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.settles[0]).toBe(500);
  });

  test("a field the user cleared between rounds is not refilled", async () => {
    const { p, deps } = page([field("country"), field("name")]);
    p.reveals.country = [field("state")];
    const settle = deps.settle;
    deps.settle = async ms => {
      await settle(ms);
      for (const f of p.fields) if (f.id === "name") f.info.value = []; // the user empties it while the page settles
    };
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["country", "name"], ["state"]]);
  });

  test("a field that already has a value is left to the fill (which never overwrites in later rounds)", async () => {
    const { p, deps } = page([field("country")]);
    p.reveals.country = [field("state", el("state"), ["Bavaria"])];
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["country"]]);
  });

  test("a field detached between the scan and the round is skipped", async () => {
    const gone = el("state", false);
    const { p, deps } = page([field("country")]);
    p.reveals.country = [field("state", gone)];
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["country"]]);
  });

  test("a list that had no options yet is tried again in a later round", async () => {
    const { p, deps } = page([field("country"), field("state")]);
    let tries = 0;
    const fill = deps.fill;
    deps.fill = async (refs, round) => {
      const out = await fill(refs, round);
      return refs.map((r, i) => {
        if (r.id !== "state" || tries++ > 0) return out[i]!;
        r.info.value = []; // nothing was chosen: the list had no options yet
        return { filled: false, reason: "no_option" };
      });
    };
    // the first fill of "state" fails with no_option but "country" filled, so the page is rescanned
    const out = await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds[0]).toEqual(["country", "state"]);
    expect(p.rounds[1]).toEqual(["state"]);
    expect(out.length).toBe(3);
  });

  test("a field marked retryable is tried again in round 2, while terminal failures stay locked out", async () => {
    const { p, deps } = page([field("country"), field("state"), field("locked_val"), field("locked_long"), field("locked_slow"), field("locked_err")]);
    let stateTries = 0;
    const fill = deps.fill;
    deps.fill = async (refs, round) => {
      const out = await fill(refs, round);
      return refs.map((r, i) => {
        if (r.id === "state" && stateTries++ === 0) {
          r.info.value = [];
          return { filled: false, reason: "manual", retryable: true };
        }
        if (r.id === "locked_val") { r.info.value = []; return { filled: false, reason: "has_value" }; }
        if (r.id === "locked_long") { r.info.value = []; return { filled: false, reason: "too_long" }; }
        if (r.id === "locked_slow") { r.info.value = []; return { filled: false, reason: "manual" }; }
        if (r.id === "locked_err") { r.info.value = []; return { filled: false, reason: "manual" }; }
        return out[i]!;
      });
    };
    const out = await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([
      ["country", "state", "locked_val", "locked_long", "locked_slow", "locked_err"],
      ["state"],
    ]);
    expect(out.at(-1)?.filled).toBe(true);
  });

  test("the round number is passed through, so the caller can restrict overwriting to round 1", async () => {
    const seen: number[] = [];
    const { p, deps } = page([field("country")]);
    p.reveals.country = [field("state")];
    const fill = deps.fill;
    deps.fill = async (refs, round) => { seen.push(round); return fill(refs, round); };
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(seen).toEqual([1, 2]);
  });

  test("a round with zero owned fills but a mutated outcome settles, rescans, and fills revealed fields without re-touching the mutated field", async () => {
    const { p, deps } = page([field("drafted")]);
    p.reveals.drafted = [field("followup")];
    const stats: Array<{ round: number; filled: number; stop?: string }> = [];
    const fill = deps.fill;
    deps.fill = async (refs, round) => {
      if (round === 1) {
        p.rounds.push(refs.map(r => r.id));
        p.fields = [...p.fields, ...p.reveals.drafted!.map(f => ({ ...f }))];
        return [{ filled: false, reason: "has_value", mutated: true }];
      }
      return fill(refs, round);
    };
    const out = await runRounds<FakeRef, FakeOutcome>({
      ...deps,
      onRound: s => stats.push({ round: s.round, filled: s.filled, ...(s.stop ? { stop: s.stop } : {}) }),
    } as never);
    expect(p.rounds).toEqual([["drafted"], ["followup"]]);
    expect(p.settles.length).toBe(2);
    expect(stats).toEqual([
      { round: 1, filled: 0 },
      { round: 2, filled: 1, stop: "nothing_new" },
    ]);
    expect(out).toEqual([
      { filled: false, reason: "has_value", mutated: true },
      { filled: true },
    ]);
  });

  test("a round with zero fills and no mutated outcome (false or undefined) ends as quiet with zero settle wait", async () => {
    const { p, deps } = page([field("a"), field("b")]);
    const stops: Array<string | undefined> = [];
    deps.fill = async (refs) => {
      p.rounds.push(refs.map(r => r.id));
      return [
        { filled: false, reason: "has_value" },
        { filled: false, reason: "has_value", mutated: false },
      ];
    };
    await runRounds<FakeRef, FakeOutcome>({
      ...deps,
      onRound: s => stops.push(s.stop),
    } as never);
    expect(p.rounds).toEqual([["a", "b"]]);
    expect(p.settles).toEqual([]);
    expect(stops).toEqual(["quiet"]);
  });

  test("a mutated round still stops when the round cap or deadline is reached", async () => {
    const { p, deps } = page([field("a")]);
    const stops: Array<string | undefined> = [];
    deps.fill = async (refs) => {
      p.rounds.push(refs.map(r => r.id));
      return [{ filled: false, reason: "has_value", mutated: true }];
    };
    await runRounds<FakeRef, FakeOutcome>({
      ...deps,
      onRound: s => stops.push(s.stop),
    } as never, { maxRounds: 1 });
    expect(p.settles).toEqual([]);
    expect(stops).toEqual(["max_rounds"]);
  });

  test("conditional unchecked single checkboxes and ARIA switches revealed after round 1 are filled in round 2, while pre-checked and already-attempted toggles stay untouched", async () => {
    const mkToggle = (id: string, value: string[], widget = "native"): FakeRef => ({
      id,
      els: [el(id)],
      info: { value, kind: "checkbox", label: id, name: id, options: [] },
      widget,
      manual: "",
    });
    const round1Toggle = mkToggle("r1_unchecked", ["no"]);
    const { p, deps } = page([field("country"), round1Toggle]);
    p.never.add("r1_unchecked");
    p.reveals.country = [
      mkToggle("cond_checkbox", ["no"]),
      mkToggle("cond_switch", ["no"], "aria-checkbox"),
      mkToggle("cond_prechecked", ["yes"]),
      { id: "cond_multi_select", els: [el("cond_multi_select")], info: { value: ["no"], kind: "checkbox", label: "cond_multi_select", name: "cond_multi_select", options: ["no"], multi: true }, widget: "native", manual: "" },
      { id: "cond_group", els: [el("cg1"), el("cg2")], info: { value: ["no"], kind: "checkbox", label: "cond_group", name: "cond_group", options: ["yes", "no"] }, widget: "native", manual: "" },
      field("cond_text_no", el("cond_text_no"), ["no"]),
    ];
    const out = await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([
      ["country", "r1_unchecked"],
      ["cond_checkbox", "cond_switch"],
    ]);
    expect(out.filter(o => o.filled).length).toBe(3);
  });
});

describe("untriedRefs / recordAttempts", () => {
  test("only never-attempted, attached, empty fields", () => {
    const a = field("a"), b = field("b"), c = field("c", el("c", false)), d = field("d", el("d"), ["v"]), e = field("e");
    const seen = new WeakSet<Element>();
    recordAttempts(seen, [a], [{ filled: true }]);
    expect(untriedRefs(seen, [a, b, c, d, e] as never).map(r => (r as unknown as FakeRef).id)).toEqual(["b", "e"]);
  });

  test("every element of a group counts as attempted", () => {
    const radios: FakeRef = { ...field("g"), els: [el("g1"), el("g2")] };
    const seen = new WeakSet<Element>();
    recordAttempts(seen, [radios] as never, [{ filled: true }]);
    const again: FakeRef = { ...field("g"), els: [radios.els[1]!] };
    expect(untriedRefs(seen, [again] as never)).toEqual([]);
    expect(seen.has(asEl(radios.els[0]!))).toBe(true);
  });

  test("recordAttempts skips retryable outcomes and records non-retryable terminal failures", () => {
    const retryable = field("retryable");
    const noOpt = field("no_opt");
    const hasVal = field("has_value");
    const tooLong = field("too_long");
    const detached = field("detached");
    const refused = field("refused");
    const untouchable = field("untouchable");
    const manual = field("manual");
    const seen = new WeakSet<Element>();
    recordAttempts(
      seen,
      [retryable, noOpt, hasVal, tooLong, detached, refused, untouchable, manual] as never,
      [
        { filled: false, reason: "manual", retryable: true },
        { filled: false, reason: "no_option" },
        { filled: false, reason: "has_value" },
        { filled: false, reason: "too_long" },
        { filled: false, reason: "detached" },
        { filled: false, reason: "refused" },
        { filled: false, reason: "untouchable" },
        { filled: false, reason: "manual" },
      ],
    );
    expect(seen.has(asEl(retryable.els[0]!))).toBe(false);
    expect(seen.has(asEl(noOpt.els[0]!))).toBe(false);
    for (const f of [hasVal, tooLong, detached, refused, untouchable, manual]) {
      expect(seen.has(asEl(f.els[0]!))).toBe(true);
    }
  });

  test("treats unchecked single checkboxes and ARIA switches (['no']) as empty, while excluding checked, attempted, multi-select, multi-checkbox groups, and text fields", () => {
    const uncheckedBox: FakeRef = {
      id: "unchecked_box",
      els: [el("unchecked_box")],
      info: { value: ["no"], kind: "checkbox", label: "Consent", name: "consent", options: [] },
      widget: "native",
      manual: "",
    };
    const checkedBox: FakeRef = {
      id: "checked_box",
      els: [el("checked_box")],
      info: { value: ["yes"], kind: "checkbox", label: "Prechecked", name: "prechecked", options: [] },
      widget: "native",
      manual: "",
    };
    const uncheckedSwitch: FakeRef = {
      id: "unchecked_switch",
      els: [el("unchecked_switch")],
      info: { value: ["no"], kind: "checkbox", label: "Alerts", name: "", options: [] },
      widget: "aria-checkbox",
      manual: "",
    };
    const checkedSwitch: FakeRef = {
      id: "checked_switch",
      els: [el("checked_switch")],
      info: { value: ["yes"], kind: "checkbox", label: "Alerts On", name: "", options: [] },
      widget: "aria-checkbox",
      manual: "",
    };
    const attemptedToggle: FakeRef = {
      id: "attempted_toggle",
      els: [el("attempted_toggle")],
      info: { value: ["no"], kind: "checkbox", label: "Already Tried", name: "", options: [] },
      widget: "native",
      manual: "",
    };
    const selectMultiple: FakeRef = {
      id: "select_multiple",
      els: [el("select_multiple")],
      info: { value: ["no"], kind: "checkbox", label: "Options", name: "opts", options: ["no"], multi: true },
      widget: "native",
      manual: "",
    };
    const multiGroupTwoEls: FakeRef = {
      id: "multi_group_els",
      els: [el("mg1"), el("mg2")],
      info: { value: ["no"], kind: "checkbox", label: "Choices", name: "choices", options: ["yes", "no"] },
      widget: "native",
      manual: "",
    };
    const multiGroupTwoOpts: FakeRef = {
      id: "multi_group_opts",
      els: [el("mgo1")],
      info: { value: ["no"], kind: "checkbox", label: "Choices", name: "choices2", options: ["yes", "no"] },
      widget: "native",
      manual: "",
    };
    const textWithNo = field("text_no", el("text_no"), ["no"]);
    const selectWithNo: FakeRef = {
      id: "select_no",
      els: [el("select_no")],
      info: { value: ["no"], kind: "select", label: "Answer", name: "ans", options: ["yes", "no"] },
      widget: "native",
      manual: "",
    };

    const seen = new WeakSet<Element>();
    recordAttempts(seen, [attemptedToggle] as never, [{ filled: false, reason: "no_match" }]);

    const result = untriedRefs(seen, [
      uncheckedBox,
      checkedBox,
      uncheckedSwitch,
      checkedSwitch,
      attemptedToggle,
      selectMultiple,
      multiGroupTwoEls,
      multiGroupTwoOpts,
      textWithNo,
      selectWithNo,
    ] as never);

    expect(result.map(r => (r as unknown as FakeRef).id)).toEqual(["unchecked_box", "unchecked_switch"]);
  });

  test("allows at most one bounded retry for an in-place cleared field without a user edit, and never retries user-cleared fields", async () => {
    // 1. Portal clears a filled field between rounds without user edit -> retried once, then locked out if cleared again.
    const { p, deps } = page([field("country"), field("name")]);
    let nameWipes = 0;
    const settle = deps.settle;
    deps.settle = async ms => {
      await settle(ms);
      if (nameWipes < 2) {
        nameWipes++;
        for (const f of p.fields) if (f.id === "name") f.info.value = [];
      }
    };
    await runRounds<FakeRef, FakeOutcome>({
      ...deps,
      userEdited: () => false,
    } as never);
    expect(p.rounds).toEqual([["country", "name"], ["name"]]);

    // 2. Trusted user edit clears a filled field -> never retried in later rounds.
    const { p: p2, deps: deps2 } = page([field("country"), field("name")]);
    p2.reveals.country = [field("state")];
    const settle2 = deps2.settle;
    deps2.settle = async ms => {
      await settle2(ms);
      for (const f of p2.fields) if (f.id === "name") f.info.value = [];
    };
    await runRounds<FakeRef, FakeOutcome>({
      ...deps2,
      userEdited: (r: FakeRef) => r.id === "name",
    } as never);
    expect(p2.rounds).toEqual([["country", "name"], ["state"]]);

    // 3. Portal-wiped field (wiped: true, mutated: true) gets 1 bounded retry even when it is the only field, and stops if wiped again.
    const { p: p3, deps: deps3 } = page([field("email")]);
    deps3.fill = async (refs) => {
      p3.rounds.push(refs.map(r => r.id));
      for (const r of refs) r.info.value = [];
      return refs.map(() => ({ filled: false, reason: "manual", mutated: true, wiped: true }));
    };
    await runRounds<FakeRef, FakeOutcome>(deps3 as never);
    expect(p3.rounds).toEqual([["email"], ["email"]]);
  });

  test("recordAttempts + untriedRefs cap in-place clear retries to once per element", () => {
    const a = field("a");
    const seen = new WeakSet<Element>();
    const retry = createRetryState();
    recordAttempts(seen, [a] as never, [{ filled: false, reason: "manual", wiped: true }], retry);
    // First rescan returns a for its one bounded retry.
    expect(untriedRefs(seen, [a] as never, { retry }).map(r => (r as unknown as FakeRef).id)).toEqual(["a"]);
    // Even if wiped again, a has spent its one retry and is excluded.
    recordAttempts(seen, [a] as never, [{ filled: false, reason: "manual", wiped: true }], retry);
    expect(untriedRefs(seen, [a] as never, { retry })).toEqual([]);
  });
});

describe("carryMatches", () => {
  const withInfo = (id: string, e: FakeEl, label = id): FakeRef => ({ ...field(id, e), info: { ...field(id, e).info, label } });

  test("carries a match to a fresh field over the same elements with the same description", () => {
    const e1 = el("a"), e2 = el("b");
    const oldA = withInfo("a", e1), oldB = withInfo("b", e2);
    const matches = new Map<FakeRef, string | null>([[oldA, "A"], [oldB, null]]);
    const freshA = withInfo("a", e1), freshB = withInfo("b", e2);
    const out = carryMatches([freshA, freshB] as never, { refs: [oldA, oldB] as never, matches: matches as never });
    expect(out.get(freshA as never)).toBe("A");
    expect(out.has(freshB as never)).toBe(true);
    expect(out.get(freshB as never)).toBeNull();
  });

  test("leaves out a field whose label changed, whose element was replaced, or that is detached", () => {
    const e1 = el("a"), e2 = el("b"), e3 = el("c");
    const oldA = withInfo("a", e1), oldB = withInfo("b", e2), oldC = withInfo("c", e3);
    const matches = new Map<FakeRef, string | null>([[oldA, "A"], [oldB, "B"], [oldC, "C"]]);
    const relabelled = withInfo("a", e1, "now a different question");
    const replaced = withInfo("b", el("b2"));
    const detached = withInfo("c", { ...e3, isConnected: false });
    const out = carryMatches([relabelled, replaced, detached] as never, { refs: [oldA, oldB, oldC] as never, matches: matches as never });
    expect(out.size).toBe(0);
  });

  test("a field the earlier scan never matched (skipped) is not invented", () => {
    const e1 = el("a");
    const oldA = withInfo("a", e1);
    const out = carryMatches([withInfo("a", e1)] as never, { refs: [oldA] as never, matches: new Map() as never });
    expect(out.size).toBe(0);
  });

  test("does not carry a null match for native select fields with empty or placeholder-only options", () => {
    const eEmpty = el("s1"), ePlaceholder = el("s2"), ePopulated = el("s3");
    const mkSelect = (id: string, e: FakeEl, options: string[]): FakeRef => ({
      ...field(id, e),
      info: { value: [], kind: "select", label: id, name: id, options },
      widget: "native",
    });
    const oldEmpty = mkSelect("state1", eEmpty, []);
    const oldPlaceholder = mkSelect("state2", ePlaceholder, ["", "Select state...", "-- Choose --"]);
    const oldPopulated = mkSelect("state3", ePopulated, ["Select state...", "California", "Texas"]);
    const matches = new Map<FakeRef, string | null>([
      [oldEmpty, null],
      [oldPlaceholder, null],
      [oldPopulated, null],
    ]);
    const freshEmpty = mkSelect("state1", eEmpty, []);
    const freshPlaceholder = mkSelect("state2", ePlaceholder, ["", "Select state...", "-- Choose --"]);
    const freshPopulated = mkSelect("state3", ePopulated, ["Select state...", "California", "Texas"]);
    const out = carryMatches(
      [freshEmpty, freshPlaceholder, freshPopulated] as never,
      { refs: [oldEmpty, oldPlaceholder, oldPopulated] as never, matches: matches as never },
    );
    expect(out.has(freshEmpty as never)).toBe(false);
    expect(out.has(freshPlaceholder as never)).toBe(false);
    expect(out.has(freshPopulated as never)).toBe(true);
    expect(out.get(freshPopulated as never)).toBeNull();
  });
});

describe("waitForQuiet", () => {
  test("resolves after the quiet period when nothing changes", async () => {
    let stopped = 0;
    const t0 = Date.now();
    await waitForQuiet(() => () => { stopped++; }, 30, 500);
    expect(Date.now() - t0).toBeGreaterThanOrEqual(25);
    expect(Date.now() - t0).toBeLessThan(400);
    expect(stopped).toBe(1);
  });

  test("changes push the quiet period back, but the cap ends the wait on a page that never settles", async () => {
    let change: () => void = () => undefined;
    let stopped = 0;
    const timer = setInterval(() => change(), 10);
    const t0 = Date.now();
    await waitForQuiet(onChange => { change = onChange; return () => { stopped++; }; }, 50, 150);
    clearInterval(timer);
    const took = Date.now() - t0;
    expect(took).toBeGreaterThanOrEqual(140);
    expect(took).toBeLessThan(400);
    expect(stopped).toBe(1);
  });

  test("an observer that cannot start does not hang the fill", async () => {
    await waitForQuiet(() => { throw new Error("no observer"); }, 20, 200);
  });
});

// A MutationObserver that records what it watches, so a shadow root is a root of its own, as in a browser.
class FakeMO {
  static live = new Set<FakeMO>();
  static created = 0;
  static failOn: unknown = undefined;
  static lastInit: MutationObserverInit | undefined = undefined;
  target: unknown;
  init: MutationObserverInit | undefined;
  constructor(private cb: (records?: MutationRecord[]) => void) { FakeMO.created++; }
  observe(target: unknown, init?: MutationObserverInit): void {
    if (target === FakeMO.failOn) throw new Error("cannot observe");
    this.target = target;
    this.init = init;
    FakeMO.lastInit = init;
    FakeMO.live.add(this);
  }
  disconnect(): void { FakeMO.live.delete(this); }
  /** A node was added under `root`: only observers of that very root hear it. */
  static mutate(root: unknown, records?: MutationRecord[]): void { for (const o of [...FakeMO.live]) if (o.target === root) o.cb(records); }
}
const fakeDoc = { nodeType: 9, defaultView: { MutationObserver: FakeMO } };
const fakeShadow = (): Node => ({ nodeType: 11, ownerDocument: fakeDoc }) as unknown as Node;
const docNode = fakeDoc as unknown as Node;
const resetMO = (): void => { FakeMO.live.clear(); FakeMO.created = 0; FakeMO.failOn = undefined; FakeMO.lastInit = undefined; };

describe("observeRoots / waitForQuiet over shadow roots", () => {
  test("a field inserted into a shadow root during the quiet window delays quiet and is filled in the next round", async () => {
    resetMO();
    const shadow = fakeShadow();
    const roots = [docNode, shadow];
    const { p, deps } = page([field("country")]);
    const QUIET = 60;
    const fill = deps.fill;
    // The country's fill makes a dependent field appear 50 ms later, inside the shadow root only.
    deps.fill = async (refs, round) => {
      const out = await fill(refs, round);
      if (round === 1) setTimeout(() => { p.fields = [...p.fields, field("state")]; FakeMO.mutate(shadow); }, 50);
      return out;
    };
    let settled = 0;
    deps.settle = async ms => {
      const t0 = performance.now();
      await waitForQuiet(onChange => observeRoots(roots, onChange), QUIET, ms);
      settled ||= performance.now() - t0; // the first settle is the one the insertion lands in
    };
    await runRounds<FakeRef, FakeOutcome>(deps as never);
    expect(p.rounds).toEqual([["country"], ["state"]]);
    // quiet restarts at the insertion (50 ms): it ends >= 50 + 60 ms after the settle began. Watching the document alone would end at 60.
    expect(settled).toBeGreaterThanOrEqual(100);
    expect(FakeMO.live.size).toBe(0);
  });

  test("the same insertion is invisible to an observer on the document alone (what the roots fix)", async () => {
    resetMO();
    const shadow = fakeShadow();
    const t0 = performance.now();
    setTimeout(() => FakeMO.mutate(shadow), 40);
    await waitForQuiet(onChange => observeRoots([docNode], onChange), 60, 500);
    expect(performance.now() - t0).toBeLessThan(95);
    expect(FakeMO.live.size).toBe(0);
  });

  test("every root's observer is disconnected after quiet", async () => {
    resetMO();
    await waitForQuiet(onChange => observeRoots([docNode, fakeShadow(), fakeShadow()], onChange), 20, 500);
    expect(FakeMO.created).toBe(3);
    expect(FakeMO.live.size).toBe(0);
  });

  test("every root's observer is disconnected after the budget cap on a page that never settles", async () => {
    resetMO();
    const shadow = fakeShadow();
    const timer = setInterval(() => FakeMO.mutate(shadow), 10);
    const t0 = performance.now();
    await waitForQuiet(onChange => observeRoots([docNode, shadow, fakeShadow()], onChange), 50, 150);
    clearInterval(timer);
    expect(performance.now() - t0).toBeGreaterThanOrEqual(140);
    expect(FakeMO.created).toBe(3);
    expect(FakeMO.live.size).toBe(0);
  });

  test("a root that cannot be observed leaves none of the others running", async () => {
    resetMO();
    const bad = fakeShadow();
    FakeMO.failOn = bad;
    expect(() => observeRoots([docNode, fakeShadow(), bad, fakeShadow()], () => undefined)).toThrow("cannot observe");
    expect(FakeMO.live.size).toBe(0);
    await waitForQuiet(onChange => observeRoots([docNode, bad], onChange), 20, 200); // does not hang or leak
    expect(FakeMO.live.size).toBe(0);
  });

  test("a stop that throws still resolves the wait, with every observer disconnected", async () => {
    resetMO();
    const roots = [docNode, fakeShadow()];
    await waitForQuiet(onChange => {
      const stop = observeRoots(roots, onChange);
      return () => { stop(); throw new Error("stop failed"); };
    }, 20, 100);
    expect(FakeMO.live.size).toBe(0);
  });

  test("no more than 64 roots are observed", () => {
    resetMO();
    const stop = observeRoots([docNode, ...Array.from({ length: 100 }, fakeShadow)], () => undefined);
    expect(FakeMO.created).toBe(MAX_OBSERVED_ROOTS);
    expect(MAX_OBSERVED_ROOTS).toBe(64);
    stop();
    expect(FakeMO.live.size).toBe(0);
  });

  test("defaults to filtered attribute observation for visibility/enablement attributes and ignores Vani marks and UI", async () => {
    resetMO();
    let changes = 0;
    const stop = observeRoots([docNode], () => { changes++; });
    expect(FakeMO.lastInit).toEqual(SETTLE_OBSERVER_INIT);
    expect(FakeMO.lastInit?.attributes).toBe(true);
    expect(FakeMO.lastInit?.attributeOldValue).toBe(true);
    expect(FakeMO.lastInit?.attributeFilter).toEqual([...SETTLE_ATTRIBUTES]);

    const mkEl = (attrs: Record<string, string>, inVaniUi = false) => ({
      nodeType: 1,
      getAttribute: (name: string) => attrs[name] ?? null,
      hasAttribute: (name: string) => name in attrs,
      closest: (sel: string) => (sel === "[data-vani-ui]" && inVaniUi ? {} : null),
    });

    // Ignored: data-vani-* attributes, outline-only style changes, and Vani UI host mutations.
    const markedEl = mkEl({ "data-vani-fill": "ok", style: "outline: 2px solid green; outline-offset: 2px;" });
    const uiEl = mkEl({ "data-vani-ui": "1", class: "open" }, true);
    FakeMO.mutate(docNode, [
      { type: "attributes", target: markedEl, attributeName: "data-vani-fill", oldValue: null } as unknown as MutationRecord,
      { type: "attributes", target: markedEl, attributeName: "style", oldValue: "" } as unknown as MutationRecord,
      { type: "attributes", target: uiEl, attributeName: "class", oldValue: "" } as unknown as MutationRecord,
      { type: "childList", target: docNode, addedNodes: [uiEl], removedNodes: [] } as unknown as MutationRecord,
    ]);
    expect(changes).toBe(0);

    // Ignored: removing outline while keeping other inline styles unchanged.
    const styledEl = mkEl({ style: "display: block;" });
    FakeMO.mutate(docNode, [
      { type: "attributes", target: styledEl, attributeName: "style", oldValue: "display: block; outline: 2px solid green; outline-offset: 2px;" } as unknown as MutationRecord,
    ]);
    expect(changes).toBe(0);

    // Relevant: each visibility/enablement attribute change fires onChange.
    const targetEl = mkEl({ style: "display: block;" });
    for (const attr of ["hidden", "disabled", "aria-hidden", "inert", "class"] as const) {
      const before = changes;
      FakeMO.mutate(docNode, [
        { type: "attributes", target: targetEl, attributeName: attr, oldValue: "true" } as unknown as MutationRecord,
      ]);
      expect(changes).toBe(before + 1);
    }
    // Relevant: non-outline style change (e.g. display: none -> display: block).
    const beforeStyle = changes;
    FakeMO.mutate(docNode, [
      { type: "attributes", target: targetEl, attributeName: "style", oldValue: "display: none;" } as unknown as MutationRecord,
    ]);
    expect(changes).toBe(beforeStyle + 1);
    stop();

    // Repeated outline-only style mutations must not stall waitForQuiet until capMs.
    resetMO();
    const timer = setInterval(() => {
      FakeMO.mutate(docNode, [
        { type: "attributes", target: markedEl, attributeName: "style", oldValue: "" } as unknown as MutationRecord,
      ]);
    }, 10);
    const t0 = performance.now();
    await waitForQuiet(onChange => observeRoots([docNode], onChange), 50, 300);
    clearInterval(timer);
    expect(performance.now() - t0).toBeLessThan(200);
  });
});
