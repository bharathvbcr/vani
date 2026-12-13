import { describe, expect, test } from "bun:test";
import { loadReviewContacts } from "../src/contacts";
import type { FieldRef } from "../src/extract";
import { fillAll } from "../src/fill";
import { bankIdentifyingWords } from "../src/privacy";
import { emptyBank, type FieldInfo } from "../src/types";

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
  constructor(doc = new Doc()) { this.ownerDocument = doc; }
  focus() {}
  blur() {}
  dispatchEvent() { return true; }
  getAttribute(k: string) { return this.attrs[k] ?? null; }
  setAttribute(k: string, v: string) { this.attrs[k] = v; }
  removeAttribute(k: string) { delete this.attrs[k]; }
}

function makeRef(label: string, over: Partial<FieldInfo> = {}): FieldRef {
  const el = new Box() as unknown as HTMLInputElement;
  const info: FieldInfo = {
    kind: "text",
    label,
    name: "",
    autocomplete: "",
    automationId: "",
    options: [],
    required: false,
    value: [],
    ...over,
  };
  return { info, els: [el], widget: "native" };
}

const JARVIS_ONLY: Record<string, string> = {
  given_name: "Zqjarvisgiven",
  family_name: "Zqjarvisfamily",
  github: "zqjarvishandle",
};

describe("fillAllPass Jarvis contact containment before contacts.choose", () => {
  test("uses supplied containmentContacts to block Jarvis-only identifying labels while allowing benign labels", async () => {
    const asked: string[] = [];
    const contacts = {
      get: async () => ({ status: "missing" as const }),
      choose: async (label: string) => {
        asked.push(label);
        return { status: "none" as const };
      },
    };
    const refs = [
      makeRef("Portfolio for Zqjarvisgiven"),
      makeRef("Account zqjarvishandle"),
      makeRef("Sales region"),
    ];
    await fillAll(refs, emptyBank(), "jobs.example", {
      contacts,
      containmentContacts: JARVIS_ONLY,
    });
    expect(asked).toEqual(["Sales region"]);
  });

  test("shares one precomputed idents promise across multi-round Fill passes without redundant contact lookups", async () => {
    let getCalls = 0;
    const asked: string[] = [];
    const bank = emptyBank();
    const sharedIdents = loadReviewContacts(async key => {
      getCalls++;
      return key in JARVIS_ONLY ? { status: "value", text: JARVIS_ONLY[key] } : { status: "missing" };
    }).then(loaded => (loaded.ok ? bankIdentifyingWords(bank, loaded.contacts) : null));

    const contacts = {
      get: async () => ({ status: "missing" as const }),
      choose: async (label: string) => {
        asked.push(label);
        return { status: "none" as const };
      },
    };

    // Round 1
    await fillAll(
      [makeRef("Portfolio for Zqjarvisgiven"), makeRef("Preferred team")],
      bank,
      "jobs.example",
      { contacts, idents: sharedIdents },
    );
    const callsAfterRound1 = getCalls;

    // Round 2 (dynamically revealed fields) reuses the same sharedIdents promise
    await fillAll(
      [makeRef("Notes for Zqjarvisfamily"), makeRef("Office preference")],
      bank,
      "jobs.example",
      { contacts, idents: sharedIdents },
    );

    expect(callsAfterRound1).toBeGreaterThan(0);
    expect(getCalls).toBe(callsAfterRound1);
    expect(asked).toEqual(["Preferred team", "Office preference"]);
  });

  test("fails closed with reason not_run and never calls contacts.choose when shared idents resolves to null", async () => {
    const asked: string[] = [];
    const contacts = {
      get: async () => ({ status: "missing" as const }),
      choose: async (label: string) => {
        asked.push(label);
        return { status: "none" as const };
      },
    };
    const outcomes = await fillAll(
      [makeRef("Sales region")],
      emptyBank(),
      "jobs.example",
      { contacts, idents: Promise.resolve(null) },
    );
    expect(asked).toEqual([]);
    expect(outcomes[0]?.reason).toBe("not_run");
  });
});
