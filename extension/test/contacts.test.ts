import { afterAll, describe, expect, test } from "bun:test";
import { emptyBank, type Bank, type FieldInfo } from "../src/types";
import type { FieldRef } from "../src/extract";
import { CONTACT_FROM_BANK, clearMarks, fillAll } from "../src/fill";
import { mergeCapture } from "../src/bank";
import {
  ANSWER_KEY_BY_JARVIS, MAX_CONTACT_ASKS, NOT_RUN_NOTE, contactItems, createFillContacts, jarvisKeyOf, mayAskContactKey,
  contactFallback, noJarvisHere, omitContactAnswers, putStored, readChoice, readGet, readImport,
} from "../src/contacts";
import { exportBank } from "../src/bank";
import { bankIdentifyingWords } from "../src/privacy";

const secret = "contact-secret-example-9f3a";

function info(over: Partial<FieldInfo>): FieldInfo {
  return { kind: "text", label: "", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over };
}

class Ev {
  constructor(public type: string) {}
}

class FakeInputProto {
  set value(v: string) {
    if ((this as unknown as { localName?: string }).localName !== "input") throw new TypeError("Illegal invocation");
    (this as unknown as { _value: string })._value = v;
  }
  get value(): string {
    if ((this as unknown as { localName?: string }).localName !== "input") throw new TypeError("Illegal invocation");
    return (this as unknown as { _value: string })._value;
  }
}

class Doc {
  hidden = false;
  body = { append() {} };
  defaultView = {
    Event: Ev,
    InputEvent: Ev,
    HTMLInputElement: FakeInputProto,
    HTMLTextAreaElement: class {},
    requestAnimationFrame: (cb: () => void) => { cb(); return 1; },
  };
}

class Box {
  localName = "input";
  type = "text";
  _value = "";
  get value(): string { return this._value; }
  set value(v: string) { this._value = v; }
  isConnected = true;
  style: Record<string, string> = {};
  attrs: Record<string, string> = {};
  ownerDocument: Doc;
  constructor(doc: Doc) { this.ownerDocument = doc; }
  getAttribute(name: string): string | null { return this.attrs[name] ?? null; }
  setAttribute(name: string, value: string): void { this.attrs[name] = value; }
  removeAttribute(name: string): void { delete this.attrs[name]; }
  dispatchEvent(): boolean { return true; }
  focus(): void {}
  blur(): void {}
}

class SelectBox {
  localName = "select";
  multiple = false;
  options: { value: string; text: string; selected: boolean }[];
  isConnected = true;
  style: Record<string, string> = {};
  attrs: Record<string, string> = {};
  ownerDocument: Doc;
  constructor(doc: Doc, opts: { value: string; text: string; selected?: boolean }[]) {
    this.ownerDocument = doc;
    const hasSelected = opts.some(o => o.selected === true);
    this.options = opts.map((o, i) => ({ value: o.value, text: o.text, selected: hasSelected ? o.selected === true : i === 0 }));
  }
  get selectedIndex(): number { return this.options.findIndex(o => o.selected); }
  get selectedOptions(): { value: string; text: string; selected: boolean }[] { return this.options.filter(o => o.selected); }
  get value(): string { return this.options[this.selectedIndex]?.value ?? ""; }
  set value(v: string) {
    const idx = this.options.findIndex(o => o.value === v);
    this.options.forEach((o, i) => { o.selected = i === idx; });
  }
  getAttribute(name: string): string | null { return this.attrs[name] ?? null; }
  setAttribute(name: string, value: string): void { this.attrs[name] = value; }
  removeAttribute(name: string): void { delete this.attrs[name]; }
  dispatchEvent(): boolean { return true; }
  focus(): void {}
  blur(): void {}
}

function ref(box: Box | SelectBox, field: Partial<FieldInfo>): FieldRef {
  return { info: info(field), els: [box as unknown as HTMLElement], widget: "native", manual: "" };
}

function bankWithEmail(): Bank {
  const b = emptyBank();
  const captured = mergeCapture(b, [info({ kind: "email", label: "Email", autocomplete: "email", value: [secret] })], "vani-basics", new Date());
  captured.bank.answers["visa sponsorship"] = {
    key: "visa sponsorship", labels: ["Will you require visa sponsorship?"], kind: "select", value: ["No"],
    sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: new Date().toISOString(), review: false,
  };
  return captured.bank;
}

describe("catalog", () => {
  test("autocomplete and contact labels map to jarvis keys, and other labels do not", () => {
    expect(jarvisKeyOf(info({ autocomplete: "given-name", label: "Legal first name" }))).toBe("given_name");
    expect(jarvisKeyOf(info({ label: "Email address" }))).toBe("email");
    expect(jarvisKeyOf(info({ label: "GitHub profile" }))).toBe("github");
    expect(jarvisKeyOf(info({ label: "Sales region" }))).toBe("");
    expect(jarvisKeyOf(info({ label: "Will you require visa sponsorship?" }))).toBe("");
  });

  test("work authorization, consent, self-id and secrets are not asked", () => {
    expect(mayAskContactKey(info({ label: "Will you now or in the future require visa sponsorship?" }))).toBe(false);
    expect(mayAskContactKey(info({ label: "I agree to the privacy policy" }))).toBe(false);
    expect(mayAskContactKey(info({ label: "Gender" }))).toBe(false);
    expect(mayAskContactKey(info({ label: "Date of birth" }))).toBe(false);
    expect(mayAskContactKey(info({ label: "National ID" }))).toBe(false);
    expect(mayAskContactKey(info({ kind: "password", label: "Password" }))).toBe(false);
    expect(mayAskContactKey(info({ label: "Portfolio URL" }))).toBe(true);
  });

  test("a one-time copy lists bank basics, and an export after that omits them", () => {
    const bank = bankWithEmail();
    expect(contactItems(bank).map(i => i.key)).toContain("email");
    expect(contactItems(bank).some(i => i.text === secret)).toBe(true);
    const exported = exportBank(omitContactAnswers(bank));
    expect(exported).not.toContain(secret);
    expect(exported).toContain("visa sponsorship");
    expect(omitContactAnswers(bank).answers.email).toBeUndefined();
    expect(ANSWER_KEY_BY_JARVIS.email).toBe("email");
  });

  test("a missing bank is not an empty catalog or a filled value", () => {
    const missing = readGet({ error: "inputs read failed: bank executable is missing", code: "E_JARVIS" });
    expect(missing.status).toBe("not_run");
    expect(missing.note).toContain("bank executable is missing");
    expect(missing.text).toBeUndefined();
    const empty = readChoice({ status: "empty" });
    expect(empty.status).toBe("empty");
    const refused = readChoice({ status: "filled", key: "Ada", text: secret });
    expect(refused.status).toBe("not_run");
    expect(readChoice({ status: "filled", key: "website", text: secret, review: true })).toMatchObject({ status: "filled", review: true });
    expect(readImport({ error: "jarvis executable is missing", code: "unavailable" }).ok).toBe(false);
    expect(readImport({ stored: ["email"], failed: [{ key: "phone", code: "E_JARVIS", error: "inputs read failed: bank executable is missing" }] }).note)
      .toContain("bank executable is missing");
  });
});

describe("fill", () => {
  afterAll(() => clearMarks({ querySelectorAll: () => [] } as unknown as ParentNode));
  const logs: string[] = [];
  const orig = console.log;
  console.log = (...args: unknown[]) => { logs.push(args.map(String).join(" ")); orig(...args); };

  function box(): Box { return new Box(new Doc()); }

  test("a known contact label is filled from get, in code, and the value is not logged", async () => {
    logs.length = 0;
    const el = box();
    const calls: string[] = [];
    const out = await fillAll([ref(el, { label: "Email", kind: "email", autocomplete: "email" })], emptyBank(), "jobs.example", {
      contacts: {
        get: async key => { calls.push("get:" + key); return { status: "value", text: secret }; },
        choose: async () => { calls.push("choose"); return { status: "empty" }; },
      },
    });
    expect(calls).toEqual(["get:email"]);
    expect(out[0]).toMatchObject({ filled: true, review: false, key: "email" });
    expect(el.value).toBe(secret);
    expect(el.attrs["data-vani-why"]).toBe("contact");
    expect(el.attrs["data-vani-why"]).not.toContain(secret);
    expect(logs.join("\n")).not.toContain(secret);
  });

  test("Jarvis that cannot be asked leaves a contact basic to the answer bank, filled for a look", async () => {
    // Before: the field stayed empty whenever Jarvis could not run, though the bank held the answer (every Safari
    // fill, and Chrome with no Jarvis set up). The bank is the source Fill had before Jarvis; not_run is kept for a
    // field it cannot answer either.
    const el = box();
    let chose = 0;
    const out = await fillAll([ref(el, { label: "Email", autocomplete: "email", kind: "email" })], bankWithEmail(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "not_run", note: `${NOT_RUN_NOTE}: bank executable is missing` }),
        choose: async () => { chose++; return { status: "empty" }; },
      },
    });
    expect(out[0]).toMatchObject({ filled: true });
    expect(out[0]?.reason).toBeUndefined();
    expect(el.value).toBe(secret);
    expect(chose).toBe(0);
    // Jarvis holds the current contact once it owns one, so the bank's copy is never filled as confident.
    expect(out[0]?.review).toBe(true);
    expect(el.attrs["data-vani-why"]).toContain(CONTACT_FROM_BANK);
    expect(el.attrs["data-vani-why"]).not.toContain(secret);
  });

  test("Safari's host, which has no contacts, reads as a check that did not run, so the bank still fills", async () => {
    // NativeProtocol.swift answers a contacts op with no contacts backend this way (the Safari handler passes none),
    // saying whether Jarvis holds the contacts here.
    const safari = (owns: boolean) => ({ status: "not_run", note: "the check did not run", code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: owns });
    expect(readGet(safari(false))).toMatchObject({ status: "not_run", owned: false });
    expect(readGet(safari(true)).owned).toBe(true);
    expect(readGet({ status: "not_run" }).owned).toBeUndefined();
    const fill = async (reply: unknown) => {
      const el = box();
      const out = await fillAll([ref(el, { label: "Email", autocomplete: "email", kind: "email" })], bankWithEmail(), "jobs.example", {
        contacts: { get: async () => readGet(reply), choose: async () => ({ status: "empty" }) },
      });
      return { out: out[0], el };
    };
    // No Jarvis here: the bank is the only copy, as sure as any saved answer.
    const alone = await fill(safari(false));
    expect(alone.out).toMatchObject({ filled: true, review: false });
    expect(alone.el.value).toBe(secret);
    expect(alone.el.attrs["data-vani-why"] ?? "").not.toContain(CONTACT_FROM_BANK);
    // Jarvis holds them, or the host could not say: the bank's copy may be older, so it is filled for a look.
    for (const reply of [safari(true), { status: "not_run", note: "the check did not run" }]) {
      const r = await fill(reply);
      expect(r.out).toMatchObject({ filled: true, review: true });
      expect(r.el.attrs["data-vani-why"]).toContain(CONTACT_FROM_BANK);
    }
  });

  test("Jarvis that answers keeps its value confident, and a bank answer is not asked for", async () => {
    const el = box();
    const out = await fillAll([ref(el, { label: "Email", autocomplete: "email", kind: "email" })], bankWithEmail(), "jobs.example", {
      contacts: { get: async () => ({ status: "value", text: "jarvis@example.com" }), choose: async () => ({ status: "empty" }) },
    });
    expect(out[0]).toMatchObject({ filled: true, review: false });
    expect(el.value).toBe("jarvis@example.com");
  });

  test("a missing bank with no saved answer does not fill and does not look like no keys", async () => {
    const el = box();
    let chose = 0;
    const out = await fillAll([ref(el, { label: "Email", autocomplete: "email", kind: "email" })], emptyBank(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "not_run", note: `${NOT_RUN_NOTE}: bank executable is missing` }),
        choose: async () => { chose++; return { status: "empty" }; },
      },
    });
    expect(out[0]).toMatchObject({ filled: false, reason: "not_run" });
    expect(out[0]?.detail).toContain("bank executable is missing");
    expect(el.value).toBe("");
    expect(chose).toBe(0);
  });

  
  test("an empty catalog does not ask the model, and a non-key reply stays empty", async () => {
    const portfolio = box();
    const calls: string[] = [];
    const out = await fillAll([ref(portfolio, { label: "Portfolio URL" })], emptyBank(), "jobs.example", {
      contacts: {
        get: async key => { calls.push(key); return { status: "missing" }; },
        choose: async () => { calls.push("choose"); return { status: "empty" }; },
      },
    });
    expect(calls).toEqual(["choose"]);
    expect(out[0]).toMatchObject({ filled: false, reason: "no_match" });
    expect(out[0]?.reason).not.toBe("not_run");

    const again = box();
    const refused = await fillAll([ref(again, { label: "Portfolio URL" })], emptyBank(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "missing" }),
        choose: async () => ({ status: "refused" }),
      },
    });
    expect(refused[0]).toMatchObject({ filled: false, reason: "no_match" });
    expect(again.value).toBe("");
  });

  test("abstain-then-a-key is written yellow, and a model that cannot be asked is not a fill", async () => {
    logs.length = 0;
    const el = box();
    const out = await fillAll([ref(el, { label: "Where can we read your writing?" })], emptyBank(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "missing" }),
        choose: async () => ({ status: "filled", key: "website", text: secret, review: true }),
      },
    });
    expect(out[0]).toMatchObject({ filled: true, review: true, key: "website" });
    expect(el.attrs["data-vani-fill"]).toBe("review");
    expect(el.attrs["data-vani-why"]).not.toContain(secret);
    expect(logs.join("\n")).not.toContain(secret);

    const down = box();
    const missed = await fillAll([ref(down, { label: "Where can we read your writing?" })], emptyBank(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "missing" }),
        choose: async () => ({ status: "not_run", note: NOT_RUN_NOTE }),
      },
    });
    expect(missed[0]).toMatchObject({ filled: false, reason: "not_run" });
    expect(missed[0]?.detail).toContain(NOT_RUN_NOTE);
    expect(down.value).toBe("");
  });

  test("work authorization still fills from the saved answer and is not sent to the model", async () => {
    const el = box();
    let chose = 0;
    const bank = bankWithEmail();
    const out = await fillAll([ref(el, { label: "Will you require visa sponsorship?", kind: "text" })], bank, "jobs.example", {
      contacts: {
        get: async () => ({ status: "missing" }),
        choose: async () => { chose++; return { status: "filled", key: "email", text: secret, review: true }; },
      },
    });
    expect(chose).toBe(0);
    expect(out[0]?.filled).toBe(true);
    expect(out[0]?.key).not.toBe("email");
    expect(el.value).toBe("No");
  });

  test("a page stops asking after the cap, and the rest did not run", async () => {
    let n = 0;
    const refs = Array.from({ length: MAX_CONTACT_ASKS + 1 }, (_, i) => ref(box(), { label: `Hobby ${i}` }));
    const out = await fillAll(refs, emptyBank(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "missing" }),
        choose: async () => { n++; return { status: "none" }; },
      },
    });
    expect(n).toBe(MAX_CONTACT_ASKS);
    expect(out[MAX_CONTACT_ASKS]).toMatchObject({ filled: false, reason: "not_run" });
    expect(out[MAX_CONTACT_ASKS]?.detail).toContain(NOT_RUN_NOTE);
    expect(out.slice(0, MAX_CONTACT_ASKS).every(o => o.reason === "no_match")).toBe(true);
  });

  test("native select contact field fills via setSelect alongside subsequent fields without throwing", async () => {
    const doc = new Doc();
    const country = new SelectBox(doc, [
      { value: "", text: "Select a country" },
      { value: "CA", text: "Canada" },
      { value: "US", text: "United States" },
    ]);
    const email = new Box(doc);
    const out = await fillAll(
      [
        ref(country, { label: "Country", kind: "select", autocomplete: "country-name", options: ["Select a country", "Canada", "United States"] }),
        ref(email, { label: "Email", kind: "email", autocomplete: "email" }),
      ],
      emptyBank(),
      "jobs.example",
      {
        contacts: {
          get: async key => {
            if (key === "country") return { status: "value", text: "United States" };
            if (key === "email") return { status: "value", text: secret };
            return { status: "missing" };
          },
          choose: async () => ({ status: "empty" }),
        },
      },
    );
    expect(out[0]).toMatchObject({ filled: true, review: false, key: "country" });
    expect(country.value).toBe("US");
    expect(out[1]).toMatchObject({ filled: true, review: false, key: "email" });
    expect(email.value).toBe(secret);
    expect(email.attrs["data-vani-why"]).toBe("contact");
  });

  test("native select contact field with no matching option reports no_option and does not abort later fields", async () => {
    const doc = new Doc();
    const country = new SelectBox(doc, [
      { value: "", text: "Select a country" },
      { value: "CA", text: "Canada" },
    ]);
    const email = new Box(doc);
    const out = await fillAll(
      [
        ref(country, { label: "Country", kind: "select", autocomplete: "country-name", options: ["Select a country", "Canada"] }),
        ref(email, { label: "Email", kind: "email", autocomplete: "email" }),
      ],
      emptyBank(),
      "jobs.example",
      {
        contacts: {
          get: async key => {
            if (key === "country") return { status: "value", text: "United States" };
            if (key === "email") return { status: "value", text: secret };
            return { status: "missing" };
          },
          choose: async () => ({ status: "empty" }),
        },
      },
    );
    expect(out[0]).toMatchObject({ filled: false, reason: "no_option", key: "country" });
    expect(country.value).toBe("");
    expect(out[1]).toMatchObject({ filled: true, review: false, key: "email" });
    expect(email.value).toBe(secret);
  });

  test("native select contact resolves formatted options and propagates inferred review", async () => {
    const doc = new Doc();
    const dialCountry = new SelectBox(doc, [
      { value: "", text: "Select a country" },
      { value: "CA", text: "Canada (+1)" },
      { value: "US", text: "United States (+1)" },
    ]);
    const formalCountry = new SelectBox(doc, [
      { value: "", text: "Select a country" },
      { value: "CA", text: "Canada" },
      { value: "US", text: "United States of America" },
    ]);
    const inferredCity = new SelectBox(doc, [
      { value: "", text: "Select a city" },
      { value: "MO", text: "Springfield, Missouri, United States" },
      { value: "OR", text: "Springfield, Oregon, United States" },
    ]);
    const out = await fillAll(
      [
        ref(dialCountry, { label: "Country", kind: "select", autocomplete: "country-name", options: ["Select a country", "Canada (+1)", "United States (+1)"] }),
        ref(formalCountry, { label: "Country of residence", kind: "select", autocomplete: "country-name", options: ["Select a country", "Canada", "United States of America"] }),
        ref(inferredCity, { label: "City", kind: "select", autocomplete: "address-level2", options: ["Select a city", "Springfield, Missouri, United States", "Springfield, Oregon, United States"] }),
      ],
      emptyBank(),
      "jobs.example",
      {
        contacts: {
          get: async key => {
            if (key === "country") return { status: "value", text: "United States" };
            if (key === "city") return { status: "value", text: "Springfield, Missouri" };
            return { status: "missing" };
          },
          choose: async () => ({ status: "empty" }),
        },
      },
    );
    expect(out[0]).toMatchObject({ filled: true, review: false, key: "country" });
    expect(dialCountry.value).toBe("US");
    expect(out[1]).toMatchObject({ filled: true, review: false, key: "country" });
    expect(formalCountry.value).toBe("US");
    expect(out[2]).toMatchObject({ filled: true, review: true, key: "city" });
    expect(inferredCity.value).toBe("MO");
  });

  test("a Jarvis contact value no select option takes is not filled, and the bank's other answer is not used in its place", async () => {
    const doc = new Doc();
    const country = new SelectBox(doc, [
      { value: "", text: "Select a country" },
      { value: "CA", text: "Canada" },
    ]);
    const bank = emptyBank();
    bank.answers.country = {
      key: "country", labels: ["Country"], kind: "select", value: ["Canada"],
      sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: new Date().toISOString(), review: false,
    };
    const out = await fillAll(
      [ref(country, { label: "Country", kind: "select", autocomplete: "country-name", options: ["Select a country", "Canada"] })],
      bank,
      "jobs.example",
      {
        contacts: {
          get: async key => (key === "country" ? { status: "value", text: "United States" } : { status: "missing" }),
          choose: async () => ({ status: "empty" }),
        },
      },
    );
    expect(out[0]).toMatchObject({ filled: false, reason: "no_option", key: "country" });
    expect(country.value).toBe("");
  });

  test("opts.overwrite controls prefilled native inputs and selects for contacts.get", async () => {
    logs.length = 0;
    const contacts = {
      get: async (key: string) => {
        if (key === "email") return { status: "value" as const, text: secret };
        if (key === "country") return { status: "value" as const, text: "United States" };
        return { status: "missing" as const };
      },
      choose: async () => ({ status: "empty" as const }),
    };

    const doc1 = new Doc();
    const prefilledEmail = new Box(doc1);
    prefilledEmail.value = "existing@example.com";
    const prefilledCountry = new SelectBox(doc1, [
      { value: "", text: "Select" },
      { value: "CA", text: "Canada", selected: true },
      { value: "US", text: "United States" },
    ]);
    const keepOut = await fillAll(
      [
        ref(prefilledEmail, { label: "Email", kind: "email", autocomplete: "email" }),
        ref(prefilledCountry, { label: "Country", kind: "select", autocomplete: "country-name" }),
      ],
      emptyBank(),
      "jobs.example",
      { contacts, overwrite: false },
    );
    expect(keepOut[0]).toMatchObject({ filled: false, reason: "has_value", key: "email" });
    expect(prefilledEmail.value).toBe("existing@example.com");
    expect(keepOut[1]).toMatchObject({ filled: false, reason: "has_value", key: "country" });
    expect(prefilledCountry.value).toBe("CA");

    const doc2 = new Doc();
    const overwriteEmail = new Box(doc2);
    overwriteEmail.value = "existing@example.com";
    const overwriteCountry = new SelectBox(doc2, [
      { value: "", text: "Select" },
      { value: "CA", text: "Canada", selected: true },
      { value: "US", text: "United States" },
    ]);
    const overOut = await fillAll(
      [
        ref(overwriteEmail, { label: "Email", kind: "email", autocomplete: "email" }),
        ref(overwriteCountry, { label: "Country", kind: "select", autocomplete: "country-name" }),
      ],
      emptyBank(),
      "jobs.example",
      { contacts, overwrite: true },
    );
    expect(overOut[0]).toMatchObject({ filled: true, review: false, key: "email" });
    expect(overwriteEmail.value).toBe(secret);
    expect(overwriteEmail.attrs["data-vani-why"]).toBe("contact");
    expect(overOut[1]).toMatchObject({ filled: true, review: false, key: "country" });
    expect(overwriteCountry.value).toBe("US");
    expect(logs.join("\n")).not.toContain(secret);
  });

  test("opts.overwrite controls prefilled native inputs for contacts.choose", async () => {
    logs.length = 0;
    const contacts = {
      get: async () => ({ status: "missing" as const }),
      choose: async () => ({ status: "filled" as const, key: "website", text: secret, review: true }),
    };

    const kept = box();
    kept.value = "https://existing.example";
    const keepOut = await fillAll(
      [ref(kept, { label: "Where can we read your writing?" })],
      emptyBank(),
      "jobs.example",
      { contacts, overwrite: false },
    );
    expect(keepOut[0]).toMatchObject({ filled: false, reason: "has_value", key: "website" });
    expect(kept.value).toBe("https://existing.example");

    const overwritten = box();
    overwritten.value = "https://existing.example";
    const overOut = await fillAll(
      [ref(overwritten, { label: "Where can we read your writing?" })],
      emptyBank(),
      "jobs.example",
      { contacts, overwrite: true },
    );
    expect(overOut[0]).toMatchObject({ filled: true, review: true, key: "website" });
    expect(overwritten.value).toBe(secret);
    expect(overwritten.attrs["data-vani-fill"]).toBe("review");
    expect(overwritten.attrs["data-vani-why"]).not.toContain(secret);
    expect(logs.join("\n")).not.toContain(secret);
  });

  test("an exception on one field is isolated as fill_error and remaining fields still fill", async () => {
    const doc = new Doc();
    const throwingGet = new Box(doc);
    const throwingWrite = new Box(doc);
    throwingWrite.dispatchEvent = () => { throw new Error("page handler threw"); };
    const healthy = new Box(doc);

    const out = await fillAll(
      [
        ref(throwingGet, { label: "First name", autocomplete: "given-name" }),
        ref(throwingWrite, { label: "Last name", autocomplete: "family-name" }),
        ref(healthy, { label: "Email", kind: "email", autocomplete: "email" }),
      ],
      emptyBank(),
      "jobs.example",
      {
        contacts: {
          get: async key => {
            if (key === "given_name") throw new Error("boom");
            if (key === "family_name") return { status: "value", text: "Lovelace" };
            if (key === "email") return { status: "value", text: secret };
            return { status: "missing" };
          },
          choose: async () => ({ status: "empty" }),
        },
      },
    );
    expect(out[0]).toEqual({ label: "First name", filled: false, reason: "manual", code: "fill_error" });
    expect(out[1]).toMatchObject({ label: "Last name", filled: false, reason: "manual", code: "fill_error", key: "family_name" });
    expect(out[2]).toMatchObject({ label: "Email", filled: true, review: false, key: "email" });
    expect(healthy.value).toBe(secret);
  });
});

describe("the popup leaves contacts Jarvis did not store to the answer bank", () => {
  const f = (label: string) => info({ label, value: ["x"] });
  test("only an explicit stored reply counts as stored", () => {
    expect(putStored({ stored: true })).toBe(true);
    for (const r of [null, undefined, {}, { stored: false }, { stored: "true" }, { error: "jarvis serve did not answer" }, [true]]) expect(putStored(r)).toBe(false);
  });
  test("unstored contact basics go to the bank with a note; stored ones and other questions do not", () => {
    const fields = [f("Email"), f("Phone"), f("City"), f("Are you open to relocation?")];
    const out = contactFallback(fields, new Set(["email", "city"]));
    expect(out.fields.map(x => x.label)).toEqual(["Email", "City"]);
    expect(out.note).toBe("Jarvis could not be reached, so 2 contact values were saved with your answers.");
    expect(contactFallback(fields, new Set(["phone"])).note).toBe("Jarvis could not be reached, so 1 contact value was saved with your answers.");
  });
  test("everything stored, or nothing to save, adds nothing and says nothing", () => {
    expect(contactFallback([f("Email")], new Set())).toEqual({ fields: [], note: null });
    expect(contactFallback([], new Set(["email"]))).toEqual({ fields: [], note: null });
    expect(contactFallback([f("Are you open to relocation?")], new Set(["email"]))).toEqual({ fields: [], note: null });
  });
});

describe("with no Jarvis set up, saving basics to the answers is not reported as a failure", () => {
  test("the host's no-Jarvis reply is read as such, and only that", () => {
    expect(noJarvisHere({ status: "not_run", jarvis_owns_contacts: false })).toBe(true);
    for (const r of [{ status: "not_run", jarvis_owns_contacts: true }, { status: "not_run" }, null, { error: "port closed" }]) expect(noJarvisHere(r)).toBe(false);
  });
  test("the fields still go to the answers, without the Jarvis note", () => {
    const out = contactFallback([info({ label: "Email", value: ["x"] })], new Set(["email"]), true);
    expect(out.fields.map(f => f.label)).toEqual(["Email"]);
    expect(out.note).toBe(null);
  });
});

describe("a host with no Jarvis behind it (unsupported, jarvis_owns_contacts false) is not a check that did not run", () => {
  const safari = (owns: boolean) => ({ status: "not_run", note: NOT_RUN_NOTE, code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: owns });
  const box = (): Box => new Box(new Doc());
  const emailField = () => ref(box(), { label: "Email", autocomplete: "email", kind: "email" });

  test("get and choose replies are marked absent for exactly that reply, never for owned, uncoded, unreachable or silent hosts", () => {
    expect(readGet(safari(false))).toMatchObject({ status: "not_run", owned: false, absent: true });
    expect(readChoice(safari(false))).toMatchObject({ status: "not_run", absent: true });
    const notAbsent: unknown[] = [
      safari(true),
      { ...safari(false), code: "unreachable" },
      { ...safari(false), code: undefined },
      { status: "not_run", note: NOT_RUN_NOTE, jarvis_owns_contacts: false },
      { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" },
      { status: "not_run", note: NOT_RUN_NOTE, code: "unsupported" },
      null, undefined, "unsupported",
    ];
    for (const r of notAbsent) {
      expect((readGet(r) as { absent?: boolean }).absent, JSON.stringify(r)).toBeUndefined();
      expect((readChoice(r) as { absent?: boolean }).absent, JSON.stringify(r)).toBeUndefined();
    }
  });

  test("a contact field the bank cannot answer is a new question (no_match), and the choose call is not made", async () => {
    let chose = 0;
    const out = await fillAll([emailField()], emptyBank(), "jobs.example", {
      contacts: { get: async () => readGet(safari(false)), choose: async () => { chose++; return readChoice(safari(false)); } },
    });
    expect(out[0]).toMatchObject({ filled: false, reason: "no_match" });
    expect(out[0]?.detail).toBeUndefined();
    expect(chose).toBe(0);
  });

  test("the same field is still a check that did not run when Jarvis owns the contacts, or the host was unreachable or silent", async () => {
    for (const reply of [safari(true), { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" }, { status: "not_run", note: NOT_RUN_NOTE }, null]) {
      const out = await fillAll([emailField()], emptyBank(), "jobs.example", {
        contacts: { get: async () => readGet(reply), choose: async () => ({ status: "empty" }) },
      });
      expect(out[0], JSON.stringify(reply)).toMatchObject({ filled: false, reason: "not_run" });
      expect(out[0]?.detail).toContain(NOT_RUN_NOTE);
    }
  });

  test("a non-contact field asks once; every field after that is a new question, not a check that did not run", async () => {
    let chose = 0;
    const refs = Array.from({ length: 4 }, (_, i) => ref(box(), { label: `Hobby ${i}` }));
    const out = await fillAll(refs, emptyBank(), "jobs.example", {
      contacts: { get: async () => ({ status: "missing" }), choose: async () => { chose++; return readChoice(safari(false)); } },
    });
    expect(chose).toBe(1);
    expect(out.map(o => o.reason)).toEqual(["no_match", "no_match", "no_match", "no_match"]);
  });

  test("the stop outlives the fill's rounds: a shared budget that saw the absent host asks no more and still answers no_match", async () => {
    let chose = 0;
    const budget = { chooseLeft: MAX_CONTACT_ASKS, chooseMsLeft: 1_000_000 };
    const contacts = { get: async () => ({ status: "missing" as const }), choose: async () => { chose++; return readChoice(safari(false)); } };
    await fillAll([ref(box(), { label: "Hobby A" })], emptyBank(), "jobs.example", { contacts, chooseBudget: budget });
    const second = await fillAll([ref(box(), { label: "Hobby B" })], emptyBank(), "jobs.example", { contacts, chooseBudget: budget });
    expect(chose).toBe(1);
    expect(second[0]).toMatchObject({ filled: false, reason: "no_match" });
  });

  test("a choose that did not run for another reason still stops the asking and still reads as not_run", async () => {
    let chose = 0;
    const refs = Array.from({ length: 3 }, (_, i) => ref(box(), { label: `Hobby ${i}` }));
    const out = await fillAll(refs, emptyBank(), "jobs.example", {
      contacts: { get: async () => ({ status: "missing" }), choose: async () => { chose++; return readChoice(safari(true)); } },
    });
    expect(chose).toBe(1);
    expect(out.map(o => o.reason)).toEqual(["not_run", "not_run", "not_run"]);
  });

  test("a bank answer still fills a contact field when Jarvis is absent", async () => {
    const el = box();
    const out = await fillAll([ref(el, { label: "Email", autocomplete: "email", kind: "email" })], bankWithEmail(), "jobs.example", {
      contacts: { get: async () => readGet(safari(false)), choose: async () => ({ status: "empty" }) },
    });
    expect(out[0]).toMatchObject({ filled: true, review: false });
    expect(el.value).toBe(secret);
  });
});

describe("contacts timeout margins with Fill budgetMs", () => {
  test("budgeted clamps 15,000 ms short ops and 55,000 ms choose ops to Fill budgetMs and leaves unbudgeted calls at full margin", async () => {
    const { budgeted } = await import("../src/nativewait");
    const calls: Array<{ op: string; ms: number }> = [];
    const mockNative = async (msg: object, ms: number) => {
      const req = (msg as { request?: { op?: string } }).request;
      calls.push({ op: req?.op ?? "", ms });
      return { status: "ok" };
    };
    // Unbudgeted calls keep the full 15,000 ms (short) and 55,000 ms (choose) margins.
    await budgeted(mockNative, undefined)({ op: "contacts", request: { op: "get", key: "email" } }, 15_000);
    await budgeted(mockNative, undefined)({ op: "contacts", request: { op: "choose", label: "Hobby", kind: "text" } }, 55_000);
    // Budgeted Fill calls clamp to remaining budgetMs.
    let t = 1_000;
    await budgeted(mockNative, 4_000, () => t)({ op: "contacts", request: { op: "get", key: "email" } }, 15_000);
    await budgeted(mockNative, 12_000, () => t)({ op: "contacts", request: { op: "choose", label: "Hobby", kind: "text" } }, 55_000);
    expect(calls).toEqual([
      { op: "get", ms: 15_000 },
      { op: "choose", ms: 55_000 },
      { op: "get", ms: 4_000 },
      { op: "choose", ms: 12_000 },
    ]);
  });
});

describe("mayAskContactKey privacy guards", () => {
  function bankWithOwner(): Bank {
    const b = emptyBank();
    b.answers["first name"] = {
      key: "first name", labels: ["First name"], kind: "text", value: ["Ada Lovelace"],
      sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: new Date().toISOString(), review: false,
    };
    return b;
  }

  test("rejects emails, phone numbers, URLs, bank identifying words, and adversarial labels", () => {
    const idents = bankIdentifyingWords(bankWithOwner());
    expect(mayAskContactKey(info({ label: "Reach ada@example.com" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Call +1 415-555-0199" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Local 555-0199" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Profile https://linkedin.com/in/ada" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Site www.ada.example" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Portfolio for Ada" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Portfolio for Ada Lovelace" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "" }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "   " }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "x".repeat(1001) }), idents)).toBe(false);
    expect(mayAskContactKey(info({ label: "Preferred n\u0430me" }), idents)).toBe(false);
    // Clean unmatched label still allowed, and whole-word matching does not block "adapt".
    expect(mayAskContactKey(info({ label: "How do you adapt to change?" }), idents)).toBe(true);
    expect(mayAskContactKey(info({ label: "Sales region" }), idents)).toBe(true);
  });

  test("fillAll skips contacts.choose for personalized or contact-shaped labels", async () => {
    const doc = new Doc();
    const box = () => new Box(doc);
    let chose = 0;
    const refs = [
      ref(box(), { label: "Reach ada@example.com" }),
      ref(box(), { label: "Call +1 415-555-0199" }),
      ref(box(), { label: "Profile https://linkedin.com/in/ada" }),
      ref(box(), { label: "Note for Ada Lovelace" }),
    ];
    const out = await fillAll(refs, bankWithOwner(), "jobs.example", {
      contacts: {
        get: async () => ({ status: "missing" }),
        choose: async () => { chose++; return { status: "none" }; },
      },
    });
    expect(chose).toBe(0);
    expect(out.map(o => o.reason)).toEqual(["no_match", "no_match", "no_match", "no_match"]);
  });
});

describe("per-Fill contacts short-circuiting (createFillContacts)", () => {
  const unsupported = (owns: boolean) => ({
    status: "not_run",
    note: NOT_RUN_NOTE,
    code: "unsupported",
    error: "contacts are not available here",
    jarvis_owns_contacts: owns,
  });

  test("when host returns unsupported(false), prefetch + get + choose send at most 1 native call total", async () => {
    const calls: string[] = [];
    const client = createFillContacts(
      async key => { calls.push(`get:${key}`); return unsupported(false); },
      async label => { calls.push(`choose:${label}`); return unsupported(false); },
    );

    const p = client.prefetch(["given_name", "family_name", "email", "phone"]);
    const [g1, g2, c1, c2] = await Promise.all([
      client.get("given_name"),
      client.get("email"),
      client.choose("Hobby", "text"),
      client.choose("Favorite color", "text"),
    ]);
    await p;

    expect(calls).toEqual(["get:given_name"]);
    expect(client.stats().sends).toBe(1);
    expect(g1).toMatchObject({ status: "not_run", absent: true, owned: false });
    expect(g2).toMatchObject({ status: "not_run", absent: true, owned: false });
    expect(c1).toEqual({ status: "not_run", note: NOT_RUN_NOTE, absent: true, failure_scope: "store" });
    expect(c2).toEqual({ status: "not_run", note: NOT_RUN_NOTE, absent: true, failure_scope: "store" });
  });

  test("when choose receives not_run first (no catalog keys), subsequent choose and get short-circuit with 0 extra calls", async () => {
    const calls: string[] = [];
    const client = createFillContacts(
      async key => { calls.push(`get:${key}`); return unsupported(false); },
      async label => { calls.push(`choose:${label}`); return unsupported(false); },
    );

    await client.prefetch([]);
    const c1 = await client.choose("Hobby", "text");
    const c2 = await client.choose("Favorite color", "text");
    const g1 = await client.get("email");

    expect(calls).toEqual(["choose:Hobby"]);
    expect(client.stats().sends).toBe(0);
    expect(c1).toEqual({ status: "not_run", note: NOT_RUN_NOTE, absent: true, failure_scope: "store" });
    expect(c2).toEqual({ status: "not_run", note: NOT_RUN_NOTE, absent: true, failure_scope: "store" });
    expect(g1).toEqual({ status: "not_run", note: NOT_RUN_NOTE, absent: true, owned: false });
  });

  test("when choose receives non-absent not_run, down does not set absent or owned: false", async () => {
    const calls: string[] = [];
    const client = createFillContacts(
      async key => { calls.push(`get:${key}`); return { status: "missing" }; },
      async label => { calls.push(`choose:${label}`); return { status: "not_run", code: "unreachable", error: "host down" }; },
    );

    const c1 = await client.choose("Hobby", "text");
    const g1 = await client.get("email");
    expect(calls).toEqual(["choose:Hobby"]);
    expect(c1.status).toBe("not_run");
    expect(c1.failure_scope).toBe("store");
    expect(c1.absent).toBeUndefined();
    expect(g1.status).toBe("not_run");
    expect(g1.absent).toBeUndefined();
    expect(g1.owned).toBeUndefined();
  });

  test("readChoice parses failure_scope and defaults missing or unrecognized values to store", () => {
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, failure_scope: "model" }).failure_scope).toBe("model");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, failure_scope: "store" }).failure_scope).toBe("store");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, failure_scope: "host" }).failure_scope).toBe("host");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE }).failure_scope).toBe("store");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, failure_scope: "unknown" }).failure_scope).toBe("store");
    expect(readChoice({ error: "host unreachable", failure_scope: "host" }).failure_scope).toBe("host");
    expect(readChoice({ error: "legacy error" }).failure_scope).toBe("store");
    expect(readChoice(null).failure_scope).toBe("store");
  });

  test("readChoice: an explicit failure_scope wins over detail; a host that names no scope is read from its model-only detail", () => {
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, detail: "decision", failure_scope: "store" }).failure_scope).toBe("store");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, detail: "jarvis", failure_scope: "model" }).failure_scope).toBe("model");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, detail: "claude" }).failure_scope).toBe("model");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, detail: "jarvis" }).failure_scope).toBe("store");
    expect(readChoice({ status: "not_run", note: NOT_RUN_NOTE, detail: "decision", failure_scope: "bogus" }).failure_scope).toBe("store");
  });

  test("failure_scope: model latches only chooseDown so later contacts.get lookups still hit Jarvis", async () => {
    const calls: string[] = [];
    const values: string[] = [];
    const client = createFillContacts(
      async key => {
        calls.push(`get:${key}`);
        return key === "country" ? { text: "United States" } : { status: "missing" };
      },
      async label => {
        calls.push(`choose:${label}`);
        return { status: "not_run", detail: "decision", note: NOT_RUN_NOTE, failure_scope: "model" };
      },
      { onValue: v => values.push(v) },
    );

    const c1 = await client.choose("Hobby", "text");
    const c2 = await client.choose("Favorite color", "text");
    const g1 = await client.get("country");

    expect(c1).toEqual({ status: "not_run", note: NOT_RUN_NOTE, detail: "decision", failure_scope: "model" });
    expect(c2).toEqual({ status: "not_run", note: NOT_RUN_NOTE, detail: "decision", failure_scope: "model" });
    expect(g1).toEqual({ status: "value", text: "United States" });
    expect(calls).toEqual(["choose:Hobby", "get:country"]);
    expect(values).toEqual(["United States"]);
  });

  test("failure_scope: store, host, or omitted on choose latches storeDown for both get and choose", async () => {
    for (const reply of [
      { status: "not_run", note: NOT_RUN_NOTE, failure_scope: "store" },
      { status: "not_run", note: NOT_RUN_NOTE, failure_scope: "host" },
      { status: "not_run", note: NOT_RUN_NOTE },
    ]) {
      const calls: string[] = [];
      const client = createFillContacts(
        async key => { calls.push(`get:${key}`); return { text: "United States" }; },
        async label => { calls.push(`choose:${label}`); return reply; },
      );

      const c1 = await client.choose("Hobby", "text");
      const c2 = await client.choose("Favorite color", "text");
      const g1 = await client.get("country");

      expect(c1.status).toBe("not_run");
      expect(c2.status).toBe("not_run");
      expect(g1.status).toBe("not_run");
      expect(calls).toEqual(["choose:Hobby"]);
    }
  });

  test("filled choose reply invokes opts.onValue for telemetry scrubbing", async () => {
    const values: string[] = [];
    const client = createFillContacts(
      async () => ({ status: "missing" }),
      async () => ({ status: "filled", key: "website", text: secret, review: true }),
      { onValue: v => values.push(v) },
    );

    const choice = await client.choose("Portfolio URL", "url");
    expect(choice).toEqual({ status: "filled", key: "website", text: secret, review: true });
    expect(values).toEqual([secret]);
  });

  test("when Jarvis is present, prefetch fetches remaining keys in parallel and deduplicates repeated gets", async () => {
    const calls: string[] = [];
    const values: string[] = [];
    const client = createFillContacts(
      async key => {
        calls.push(`get:${key}`);
        return key === "email" ? { text: "zqfill@example.invalid" } : { status: "missing" };
      },
      async label => {
        calls.push(`choose:${label}`);
        return { status: "none" };
      },
      { onValue: v => values.push(v) },
    );

    await client.prefetch(["given_name", "email", "phone"]);
    expect(await client.get("email")).toEqual({ status: "value", text: "zqfill@example.invalid" });
    expect(await client.choose("Hobby", "text")).toEqual({ status: "none", note: undefined });
    expect(calls).toEqual(["get:given_name", "get:email", "get:phone", "choose:Hobby"]);
    expect(client.stats().sends).toBe(3);
    expect(values).toEqual(["zqfill@example.invalid"]);
  });

  test("when choose returns model-only not_run (decision or claude), later choose short-circuits while later get still queries Jarvis", async () => {
    for (const detail of ["decision", "claude"] as const) {
      const calls: string[] = [];
      const values: string[] = [];
      const client = createFillContacts(
        async key => {
          calls.push(`get:${key}`);
          return key === "country" ? { text: "United States" } : { status: "missing" };
        },
        async label => {
          calls.push(`choose:${label}`);
          return { status: "not_run", detail, note: NOT_RUN_NOTE };
        },
        { onValue: v => values.push(v) },
      );

      await client.prefetch(["email"]);
      const c1 = await client.choose("Hobby", "text");
      const c2 = await client.choose("Favorite color", "text");
      const gCountry = await client.get("country");

      expect(c1).toEqual({ status: "not_run", note: NOT_RUN_NOTE, detail, failure_scope: "model" });
      expect(c2).toEqual({ status: "not_run", note: NOT_RUN_NOTE, detail, failure_scope: "model" });
      expect(gCountry).toEqual({ status: "value", text: "United States" });
      expect(calls).toEqual(["get:email", "choose:Hobby", "get:country"]);
      expect(client.stats().sends).toBe(2);
      expect(values).toEqual(["United States"]);
    }
  });

  test("when choose returns store or host not_run (jarvis, bank_missing, unreachable, unsupported), both later choose and get short-circuit", async () => {
    const replies: Array<{ name: string; reply: Record<string, unknown>; absent?: true; owned?: false }> = [
      { name: "jarvis", reply: { status: "not_run", detail: "jarvis", note: NOT_RUN_NOTE } },
      { name: "bank_missing", reply: { status: "not_run", detail: "bank_missing", note: `${NOT_RUN_NOTE}: bank executable is missing` } },
      { name: "unreachable", reply: { status: "not_run", code: "unreachable", error: "host down" } },
      { name: "unsupported(false)", reply: unsupported(false), absent: true, owned: false },
      { name: "decision+unsupported(false)", reply: { ...unsupported(false), detail: "decision" }, absent: true, owned: false },
    ];

    for (const tc of replies) {
      const calls: string[] = [];
      const client = createFillContacts(
        async key => { calls.push(`get:${key}`); return { text: "should-not-run" }; },
        async label => { calls.push(`choose:${label}`); return tc.reply; },
      );

      const c1 = await client.choose("Hobby", "text");
      const c2 = await client.choose("Favorite color", "text");
      const g1 = await client.get("country");

      expect(calls, tc.name).toEqual(["choose:Hobby"]);
      expect(client.stats().sends, tc.name).toBe(0);
      expect(c1.status, tc.name).toBe("not_run");
      expect(c2.status, tc.name).toBe("not_run");
      expect(g1.status, tc.name).toBe("not_run");
      expect(c1.absent, tc.name).toBe(tc.absent);
      expect(c2.absent, tc.name).toBe(tc.absent);
      expect(g1.absent, tc.name).toBe(tc.absent);
      expect(g1.owned, tc.name).toBe(tc.owned);
    }
  });

  test("when choose returns filled with review: true, opts.onValue receives choice.text exactly once", async () => {
    const values: string[] = [];
    const client = createFillContacts(
      async () => ({ status: "missing" }),
      async () => ({ status: "filled", key: "linkedin", text: "https://linkedin.example/in/ada", review: true }),
      { onValue: v => values.push(v) },
    );

    const choice = await client.choose("Social profile", "url");
    expect(choice).toEqual({
      status: "filled",
      key: "linkedin",
      text: "https://linkedin.example/in/ada",
      review: true,
    });
    expect(values).toEqual(["https://linkedin.example/in/ada"]);
  });

  test("bankIdentifyingWords includes Jarvis city and country while keeping non-Jarvis bank city and country excluded", () => {
    const bankWithCityCountry = mergeCapture(emptyBank(), [
      info({ label: "City", value: ["Zqtownplace"] }),
      info({ label: "Country", value: ["Zqlandplace"] }),
      info({ label: "Full name", value: ["Zqadaname Zqlovesurname"] }),
    ], "jobs.example", new Date("2026-12-01T00:00:00.000Z")).bank;

    // Non-Jarvis bank city and country remain excluded (preserving personal-containment.json vectors).
    const bankOnly = bankIdentifyingWords(bankWithCityCountry);
    expect(bankOnly).toContain("zqadaname");
    expect(bankOnly).not.toContain("zqtownplace");
    expect(bankOnly).not.toContain("zqlandplace");

    // Jarvis catalog city and country are included as identifying words.
    const withJarvis = bankIdentifyingWords(bankWithCityCountry, {
      city: "Zqjarviscity",
      country: "Zqjarviscountry",
      github: "zqjarvishandle",
    });
    expect(withJarvis).toContain("zqjarviscity");
    expect(withJarvis).toContain("zqjarviscountry");
    expect(withJarvis).toContain("zqjarvishandle");
    expect(withJarvis).toContain("zqadaname");
  });

  test("fillAllPass withholds contacts.choose when a field label contains a known or fetched Jarvis value including city or country", async () => {
    const doc = new Doc();
    const cityBox = new Box(doc);
    const cityLeakBox = new Box(doc);
    const countryLeakBox = new Box(doc);
    const safeBox = new Box(doc);
    const askedLabels: string[] = [];

    const client = createFillContacts(
      async key => {
        if (key === "city") return { text: "Zqjarviscity" };
        if (key === "country") return { text: "Zqjarviscountry" };
        return { status: "missing" };
      },
      async label => {
        askedLabels.push(label);
        return { status: "none" };
      },
    );

    // Pre-fetch country so it is known via client.known(), while city is fetched during the pass via contacts.get.
    await client.prefetch(["country"]);

    const out = await fillAll(
      [
        ref(cityBox, { label: "City", autocomplete: "address-level2" }),
        ref(cityLeakBox, { label: "Preferred office near Zqjarviscity" }),
        ref(countryLeakBox, { label: "Work hub in Zqjarviscountry" }),
        ref(safeBox, { label: "Favorite programming paradigm" }),
      ],
      emptyBank(),
      "jobs.example",
      {
        contacts: {
          get: client.get,
          choose: client.choose,
          known: client.known,
        },
      },
    );

    expect(out[0]?.filled).toBe(true);
    expect(cityBox.value).toBe("Zqjarviscity");
    expect(askedLabels).toEqual(["Favorite programming paradigm"]);
    expect(askedLabels).not.toContain("Preferred office near Zqjarviscity");
    expect(askedLabels).not.toContain("Work hub in Zqjarviscountry");
  });
});
