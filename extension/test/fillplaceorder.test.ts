// Fill writes a state after the page's countries and counties, and a county after its countries: choosing either can reset or
// re-list the state. Every other field keeps its place. Fake DOM (fakedom.ts); every label and value is synthetic.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import { fillAll, placeLevel, placeOrder } from "../src/fill";
import { type Answer, type FieldInfo, type Match, emptyBank } from "../src/types";
import { FakeDoc, FakeEl, FakeInput, mutate } from "./fakedom";

const saved: Record<string, unknown> = {};
beforeAll(() => {
  for (const k of ["Node", "NodeFilter"]) saved[k] = (globalThis as Record<string, unknown>)[k];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => { Object.assign(globalThis, saved); });

const info = (label: string, kind: FieldInfo["kind"], autocomplete = ""): FieldInfo =>
  ({ kind, label, name: "", autocomplete, automationId: "", options: [], required: false, value: [] });
const answer = (key: string, value: string): Answer =>
  ({ key, labels: [key], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false });
const match = (key: string, value: string): Match => ({ answer: answer(key, value), via: "label", score: 0.9, value: [value], review: false });

/** A text box that logs its writes. */
function box(doc: FakeDoc, name: string, log: string[]): FakeInput {
  const el = doc.body.append(new FakeInput(doc, () => log.push(`${name}=${el.value}`))) as FakeInput;
  return el;
}
const textRef = (el: FakeEl, label: string, autocomplete = ""): FieldRef =>
  ({ info: info(label, "text", autocomplete), els: [el as unknown as HTMLElement], widget: "native", manual: "" });

/** A combobox that lists `options` when opened; choosing one logs it, puts its text in the box and closes the list. */
function combo(doc: FakeDoc, id: string, name: string, options: string[], log: string[], onChoose: () => void = () => {}): FieldRef & { trigger: FakeInput } {
  const trigger = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = id;
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set(id, list);
  trigger.on("click", () => {
    if (list.children.length) return;
    for (const t of options) {
      const opt = list.append(new FakeEl(doc, "div", t));
      opt.attrs["role"] = "option";
      opt.on("click", () => { log.push(`${name}=${t}`); trigger.value = t; list.children = []; onChoose(); mutate(); });
    }
    mutate();
  });
  return { info: info(name, "select"), els: [trigger as unknown as HTMLElement], widget: "combobox", manual: "", trigger };
}

describe("placeLevel", () => {
  test("countries, counties and states as real pages word them", () => {
    for (const l of ["Country", "Country/Region", "Country * (vani section 2)", "Country Select One Required"]) expect([l, placeLevel(info(l, "select"))]).toEqual([l, 1]);
    for (const l of ["County", "County of residence", "County (vani section 3)"]) expect([l, placeLevel(info(l, "text"))]).toEqual([l, 2]);
    for (const l of ["State", "State *", "State Select One", "State/Province", "State / Province / Region * (vani section 2)", "Province", "State or Territory"]) expect([l, placeLevel(info(l, "select"))]).toEqual([l, 3]);
    expect(placeLevel(info("Region", "text", "shipping address-level1"))).toBe(3);
    expect(placeLevel(info("Where", "text", "country-name"))).toBe(1);
  });

  test("wordings that only mention a place are not one", () => {
    for (const l of ["", "Location (city, state or zip code)", "Sales Region", "Statement of Purpose", "Countryside experience", "County clerk experience",
      "Are you legally authorized to work in the country where this job is located?", "City", "Postal code"]) expect([l, placeLevel(info(l, "text"))]).toEqual([l, 0]);
  });
});

describe("fillAll: country, then county, then state", () => {
  test("a dropdown country is chosen before a text county and state that come before it on the page", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State");
    const city = textRef(box(doc, "city", log), "City");
    const county = textRef(box(doc, "county", log), "County");
    const country = combo(doc, "ctry", "Country", ["Canada", "United States"], log);
    const refs = [state, city, county, country];
    const matches = new Map<FieldRef, Match | null>([
      [state, match("state", "Texas")], [city, match("city", "Gamma City")], [county, match("county", "Delta County")], [country, match("country", "United States")],
    ]);
    const out = await fillAll(refs, emptyBank(), "jobs.example.test", { matches });
    expect(log).toEqual(["city=Gamma City", "Country=United States", "county=Delta County", "state=Texas"]);
    expect(out.map(o => [o.label, o.filled])).toEqual([["State", true], ["City", true], ["County", true], ["Country", true]]);
  });

  test("with no country or county on the page, a state keeps its place before the dropdowns", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const color = combo(doc, "col", "Favorite color", ["Teal", "Amber"], log);
    const state = textRef(box(doc, "state", log), "State");
    const city = textRef(box(doc, "city", log), "City");
    const matches = new Map<FieldRef, Match | null>([[color, match("favorite color", "Teal")], [state, match("state", "Texas")], [city, match("city", "Gamma City")]]);
    await fillAll([color, state, city], emptyBank(), "jobs.example.test", { matches });
    expect(log).toEqual(["state=Texas", "city=Gamma City", "Favorite color=Teal"]);
  });

  test("a state with only a county above it waits for the county, not for the other dropdowns' order", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State Select One");
    const county = textRef(box(doc, "county", log), "County");
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [county, match("county", "Delta County")]]);
    await fillAll([state, county], emptyBank(), "jobs.example.test", { matches });
    expect(log).toEqual(["county=Delta County", "state=Texas"]);
  });

  test("a state the hold would let through early still waits when its country is late", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State");
    const email = textRef(box(doc, "email", log), "Email");
    const country = combo(doc, "ctry2", "Country", ["Canada", "United States"], log);
    const refs = [state, email, country];
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [email, match("email", "a@example.test")], [country, match("country", "Canada")]]);
    const heldWith: number[] = [];
    const out = await fillAll(refs, emptyBank(), "jobs.example.test", {
      matches, early: r => r !== country, hold: async ({ filled }) => { heldWith.push(filled); log.push("hold"); },
    });
    expect(heldWith).toEqual([1]); // only the email: the state was held back with its country
    expect(log).toEqual(["email=a@example.test", "hold", "Country=Canada", "state=Texas"]);
    expect(out.every(o => o.filled)).toBe(true);
  });

  test("an early country lets its state through before the hold", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State");
    const late = textRef(box(doc, "late", log), "Late question");
    const country = combo(doc, "ctry3", "Country", ["Canada", "United States"], log);
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [late, match("late", "ok")], [country, match("country", "United States")]]);
    await fillAll([state, late, country], emptyBank(), "jobs.example.test", {
      matches, early: r => r !== late, hold: async () => { log.push("hold"); },
    });
    expect(log).toEqual(["Country=United States", "state=Texas", "hold", "late=ok"]);
  });

  test("the state is written right after its country, not behind the dropdowns that follow it", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State");
    const country = combo(doc, "ctry4", "Country", ["Canada", "United States"], log);
    const color = combo(doc, "col2", "Favorite color", ["Teal", "Amber"], log);
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [country, match("country", "United States")], [color, match("favorite color", "Teal")]]);
    await fillAll([state, country, color], emptyBank(), "jobs.example.test", { matches });
    expect(log).toEqual(["Country=United States", "state=Texas", "Favorite color=Teal"]);
  });

  test("a country choice that clears the state leaves the state filled, as it ends up", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const stateBox = box(doc, "state", log);
    const state = textRef(stateBox, "State");
    // The page resets the state whenever a country is chosen, as an address form re-listing its states does.
    const country = combo(doc, "ctry5", "Country", ["Canada", "United States"], log, () => { if (stateBox.value !== "") stateBox.value = ""; });
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [country, match("country", "United States")]]);
    const out = await fillAll([state, country], emptyBank(), "jobs.example.test", { matches });
    expect(stateBox.value).toBe("Texas");
    expect(out.map(o => o.filled)).toEqual([true, true]);
  });

  test("a country that cannot be chosen does not stop the state", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State");
    const country = combo(doc, "ctry6", "Country", ["Canada", "Mexico"], log);
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [country, match("country", "Atlantis")]]);
    const out = await fillAll([state, country], emptyBank(), "jobs.example.test", { matches });
    expect(log).toEqual(["state=Texas"]);
    expect(out.map(o => [o.label, o.filled])).toEqual([["State", true], ["Country", false]]);
  });

  test("a detached country is skipped and the state is still written", async () => {
    const doc = new FakeDoc();
    const log: string[] = [];
    const state = textRef(box(doc, "state", log), "State");
    const country = combo(doc, "ctry7", "Country", ["Canada", "United States"], log);
    (country.trigger as unknown as { isConnected: boolean }).isConnected = false;
    const matches = new Map<FieldRef, Match | null>([[state, match("state", "Texas")], [country, match("country", "United States")]]);
    const out = await fillAll([state, country], emptyBank(), "jobs.example.test", { matches });
    expect(log).toEqual(["state=Texas"]);
    expect(out[0]!.filled).toBe(true);
    expect(out[1]!.filled).toBe(false);
  });
});

describe("placeOrder", () => {
  // levels: 0 other, 1 country, 2 county, 3 state
  test("nothing moves without a country or county before a later one", () => {
    expect(placeOrder([], [])).toEqual([]);
    expect(placeOrder([0, 1, 2], [0, 3, 0])).toEqual([0, 1, 2]);
    expect(placeOrder([0, 1, 2], [2, 3, 0])).toEqual([0, 1, 2]); // the county already comes before its state
    expect(placeOrder([0, 1, 2], [1, 0, 3])).toEqual([0, 1, 2]); // the state already comes after its country
  });

  test("states and counties move to just after the last country or county, in their own order", () => {
    expect(placeOrder([0, 1, 2, 3], [3, 0, 3, 1])).toEqual([1, 3, 0, 2]);
    expect(placeOrder([0, 1, 2, 3, 4], [3, 2, 0, 1, 0])).toEqual([2, 3, 1, 0, 4]);
  });

  test("repeated sections: every state waits for the last country", () => {
    // Page: Country, State, Country (vani section 2), State (vani section 2), a dropdown that is neither. Text states are
    // plain and come first; the countries and the dropdown are driven.
    expect(placeOrder([1, 3, 0, 2, 4], [1, 3, 1, 3, 0])).toEqual([0, 2, 1, 3, 4]);
  });

  test("an index seq that leaves fields out (one side of the hold) orders only what it has", () => {
    expect(placeOrder([2, 0], [3, 0, 1])).toEqual([2, 0]);
    expect(placeOrder([0, 2], [3, 0, 1])).toEqual([2, 0]);
  });
});
