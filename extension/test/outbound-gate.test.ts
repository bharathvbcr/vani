import { describe, expect, test } from "bun:test";
import { NOT_RUN_NOTE } from "../src/contacts";
import {
  JOB_START_POLICY,
  type OutboundGateDeps,
  gateContactsChoose,
  gateDraft,
  gateJobStart,
  isJobKind,
  loadOutboundContainment,
  scrubAutofillJobStart,
} from "../src/outboundGate";
import type { JobKind } from "../src/suggestjob";
import { emptyBank, type Bank } from "../src/types";

function bankWith(entries: Bank["answers"], captureSelfId = false): Bank {
  return {
    version: 1,
    answers: entries,
    settings: { captureSelfId, disabledHosts: [] },
  };
}

const SAMPLE_BANK = bankWith({
  "first name": {
    key: "first name",
    labels: ["First name"],
    kind: "text",
    value: ["Zqbankgiven"],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 1,
    updatedAt: "2026-12-01T00:00:00.000Z",
    review: false,
  },
  "years_go": {
    key: "years_go",
    labels: ["Years of Go"],
    kind: "text",
    value: ["8"],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 1,
    updatedAt: "2026-12-01T00:00:00.000Z",
    review: false,
  },
  "ssn_secret": {
    key: "ssn_secret",
    labels: ["Social Security Number"],
    kind: "text",
    value: ["000-00-0000"],
    sensitivity: "secret",
    signatures: [],
    uses: 0,
    fills: 0,
    updatedAt: "2026-12-01T00:00:00.000Z",
    review: false,
  },
});

const SAMPLE_JARVIS: Record<string, string> = {
  given_name: "Zqjarvisgiven",
  family_name: "Zqjarvisfamily",
  email: "zqjarvis@example.invalid",
  phone: "+1 415-555-0199",
  github: "zqjarvishandle",
};

function okDeps(bank: Bank = SAMPLE_BANK, contacts: Record<string, string> = SAMPLE_JARVIS): OutboundGateDeps {
  return {
    loadBank: async () => bank,
    loadContacts: async () => ({ ok: true, contacts }),
  };
}

describe("JOB_START_POLICY exhaustiveness and runtime guard", () => {
  test("every JobKind has an explicit policy entry and isJobKind validates against it", () => {
    const allKinds: readonly JobKind[] = ["draft", "suggest", "autofill", "resume", "resumeJob"];
    expect(Object.keys(JOB_START_POLICY).sort()).toEqual([...allKinds].sort());
    for (const k of allKinds) {
      expect(isJobKind(k)).toBe(true);
    }
    expect(isJobKind("unknown")).toBe(false);
    expect(isJobKind(null)).toBe(false);
    expect(isJobKind("__proto__")).toBe(false);
  });
});

describe("loadOutboundContainment", () => {
  test("computes idents, personalKeys, and heldValues from bank and Jarvis contacts", async () => {
    const res = await loadOutboundContainment(okDeps());
    expect(res.ok).toBe(true);
    if (!res.ok) return;
    expect(res.containment.idents).toContain("zqbankgiven");
    expect(res.containment.idents).toContain("zqjarvisgiven");
    expect(res.containment.idents).toContain("zqjarvishandle");
    expect(res.containment.personalKeys.has("first name")).toBe(true);
    expect(res.containment.personalKeys.has("github")).toBe(true);
    expect(res.containment.heldValues.has("zqbankgiven")).toBe(true);
    expect(res.containment.heldValues.has("zqjarvishandle")).toBe(true);
  });

  test("fails closed when loadBank throws", async () => {
    const res = await loadOutboundContainment({
      loadBank: async () => { throw new Error("storage broken"); },
      loadContacts: async () => ({ ok: true, contacts: {} }),
    });
    expect(res).toEqual({ ok: false, source: "bank", note: "could not read your saved answers" });
  });

  test("fails closed when loadContacts returns ok: false or throws", async () => {
    const failed = await loadOutboundContainment({
      loadBank: async () => emptyBank(),
      loadContacts: async () => ({ ok: false, note: "jarvis unavailable" }),
    });
    expect(failed).toEqual({ ok: false, source: "contacts", note: "jarvis unavailable" });

    const threw = await loadOutboundContainment({
      loadBank: async () => emptyBank(),
      loadContacts: async () => { throw new Error("boom"); },
    });
    expect(threw).toEqual({ ok: false, source: "contacts", note: NOT_RUN_NOTE });
  });
});

describe("gateDraft", () => {
  test("scrubs Jarvis/bank identifying words and contact tokens, and refuses identifying questions", async () => {
    const ok = await gateDraft(
      "Why do you want to work at Acme?",
      {
        company: "Acme for Zqjarvisgiven",
        title: "Staff Engineer (zqjarvishandle)",
        description: "Build Go systems.\nContact Zqbankgiven at ada@example.com.\nDocs: https://acme.example/eng",
      },
      okDeps(),
    );
    expect(ok.ok).toBe(true);
    if (ok.ok) {
      expect(ok.job.company).toBe("");
      expect(ok.job.title).toBe("");
      expect(ok.job.description).not.toContain("Zqbankgiven");
      expect(ok.job.description).not.toContain("ada@example.com");
      expect(ok.job.description).toContain("https://acme.example/eng");
    }

    const refused = await gateDraft(
      "Why Acme, Zqjarvisgiven?",
      { company: "Acme", title: "Engineer", description: "Build distributed systems for customers." },
      okDeps(),
    );
    expect(refused.ok).toBe(false);
    if (!refused.ok) {
      expect(refused.reply.code).toBe("bad_request");
    }
  });

  test("fails closed with code unavailable when Jarvis fails", async () => {
    const res = await gateDraft(
      "Why Acme?",
      { company: "Acme", title: "Engineer", description: "Build distributed systems." },
      { loadBank: async () => emptyBank(), loadContacts: async () => ({ ok: false, note: NOT_RUN_NOTE }) },
    );
    expect(res.ok).toBe(false);
    if (!res.ok) {
      expect(res.reply.code).toBe("unavailable");
      expect(res.reply.error).toContain("Jarvis contacts");
    }
  });
});

describe("gateJobStart: autofill scrubbing and fail-closed behavior", () => {
  test("omits identifying/personal-shape/secret fields, withholds personal values, filters leaking bank keys, and scrubs job", async () => {
    const res = await gateJobStart(
      "autofill",
      {
        v: 1,
        provider: "manvi",
        job: {
          company: "Acme for Zqjarvisgiven",
          title: "Engineer (zqjarvishandle)",
          description: "Build Go services.\nCandidate: Zqbankgiven.\nCall +1 415-555-0199.\nDocs: https://acme.example/eng",
          url: "https://boards.greenhouse.io/acme/jobs/4123456789?token=secret",
        },
        fields: [
          { id: "a0", label: "Years of Go", kind: "text", value: ["8"], fill: { state: "confident", key: "years_go" } },
          { id: "a1", label: "Notes for Zqjarvisgiven", kind: "text", value: ["ok"], fill: { state: "none" } },
          { id: "a2", label: "Reach ada@example.com", kind: "text", value: ["ok"], fill: { state: "none" } },
          { id: "a3", label: "Choose handle", kind: "select", options: ["zqjarvishandle", "Other"], fill: { state: "none" } },
          { id: "a4", label: "Social Security Number", kind: "text", value: ["000-00-0000"], fill: { state: "none" } },
          { id: "a5", label: "Additional notes", kind: "text", value: ["My name is Zqjarvisfamily"], fill: { state: "typed" } },
          { id: "a6", label: "Work email", kind: "email", value: ["zqjarvis@example.invalid"], fill: { state: "confident", key: "email" } },
          { id: "a7", label: "Custom ref", kind: "text", value: ["normal"], fill: { state: "confident", key: "Zqjarvisgiven_key" } },
        ],
        bank: [
          { key: "years_go", labels: ["Years of Go", "For Zqjarvisgiven"], value: ["8"], kind: "text", updated_at: "2026-12-09T12:00:00.000Z" },
          { key: "Zqjarvisgiven_key", labels: ["Custom"], value: ["secret"], kind: "text" },
          { key: "first name", labels: ["First name"], value: ["Zqbankgiven"], kind: "text" },
          { key: "ssn_secret", labels: ["SSN"], value: ["000-00-0000"], kind: "text" },
        ],
      },
      okDeps(),
    );

    expect(res.ok).toBe(true);
    if (!res.ok) return;
    const wire = JSON.stringify(res.request);
    expect(wire).not.toContain("Zqjarvisgiven");
    expect(wire).not.toContain("Zqjarvisfamily");
    expect(wire).not.toContain("zqjarvishandle");
    expect(wire).not.toContain("zqjarvis@example.invalid");
    expect(wire).not.toContain("Zqbankgiven");
    expect(wire).not.toContain("ada@example.com");
    expect(wire).not.toContain("415-555-0199");
    expect(wire).not.toContain("000-00-0000");
    expect(wire).not.toContain("token=secret");

    const req = res.request as {
      job: { company: string; title: string; description: string; url: string };
      fields: Array<{ id: string; value?: string[]; value_withheld?: true; fill?: { key?: string } }>;
      bank: Array<{ key: string; labels?: string[]; value?: string[]; value_withheld?: true; updated_at?: string }>;
    };

    expect(req.job.company).toBe("");
    expect(req.job.title).toBe("");
    expect(req.job.description).toContain("Build Go services.");
    expect(req.job.description).toContain("https://acme.example/eng");
    expect(req.job.url).toBe("https://boards.greenhouse.io/acme/jobs/4123456789");

    // a1 (identifying label), a2 (personalShape), a3 (identifying option), a4 (secret) are omitted.
    expect(req.fields.map(f => f.id)).toEqual(["a0", "a5", "a6", "a7"]);
    expect(req.fields.find(f => f.id === "a0")?.value).toEqual(["8"]);
    // a5 holds Jarvis identifying value -> value stripped, value_withheld: true
    expect(req.fields.find(f => f.id === "a5")?.value).toBeUndefined();
    expect(req.fields.find(f => f.id === "a5")?.value_withheld).toBe(true);
    // a6 is email kind -> value stripped, value_withheld: true
    expect(req.fields.find(f => f.id === "a6")?.value).toBeUndefined();
    expect(req.fields.find(f => f.id === "a6")?.value_withheld).toBe(true);
    // a7 referenced dropped leaking bank key -> fill.key stripped and value withheld
    expect(req.fields.find(f => f.id === "a7")?.fill?.key).toBeUndefined();
    expect(req.fields.find(f => f.id === "a7")?.value).toBeUndefined();
    expect(req.fields.find(f => f.id === "a7")?.value_withheld).toBe(true);

    // Bank: Zqjarvisgiven_key and ssn_secret dropped; first name withheld; years_go kept with leaking label removed.
    expect(req.bank.map(a => a.key)).toEqual(["years_go", "first name"]);
    expect(req.bank[0]).toEqual({
      key: "years_go",
      labels: ["Years of Go"],
      value: ["8"],
      kind: "text",
      updated_at: "2026-12-09T12:00:00.000Z",
    });
    expect(req.bank[1]).toEqual({
      key: "first name",
      labels: ["First name"],
      value_withheld: true,
      kind: "text",
    });
  });

  test("returns bad_request when every autofill field is omitted", async () => {
    const loaded = await loadOutboundContainment(okDeps());
    expect(loaded.ok).toBe(true);
    if (!loaded.ok) return;
    const res = scrubAutofillJobStart(
      {
        v: 1,
        fields: [{ id: "a0", label: "Notes for Zqjarvisgiven", kind: "text", fill: { state: "none" } }],
        bank: [],
      },
      loaded.containment,
    );
    expect(res.ok).toBe(false);
    if (!res.ok) expect(res.code).toBe("bad_request");
  });

  test("autofill fails closed with code unavailable when bank or Jarvis load fails", async () => {
    const bankErr = await gateJobStart(
      "autofill",
      { v: 1, fields: [{ id: "a0", label: "Years of Go", kind: "text", fill: { state: "none" } }], bank: [] },
      { loadBank: async () => { throw new Error("fail"); }, loadContacts: async () => ({ ok: true, contacts: {} }) },
    );
    expect(bankErr.ok).toBe(false);
    if (!bankErr.ok) expect(bankErr.reply.code).toBe("unavailable");

    const jarvisErr = await gateJobStart(
      "autofill",
      { v: 1, fields: [{ id: "a0", label: "Years of Go", kind: "text", fill: { state: "none" } }], bank: [] },
      { loadBank: async () => emptyBank(), loadContacts: async () => ({ ok: false, note: NOT_RUN_NOTE }) },
    );
    expect(jarvisErr.ok).toBe(false);
    if (!jarvisErr.ok) expect(jarvisErr.reply.code).toBe("unavailable");
  });

  test("resume scrubs contact tokens and resumeJob passes tracked keys through without requiring Jarvis", async () => {
    let loaded = 0;
    const deps: OutboundGateDeps = {
      loadBank: async () => { loaded++; return emptyBank(); },
      loadContacts: async () => { loaded++; return { ok: false, note: NOT_RUN_NOTE }; },
    };

    const resume = await gateJobStart("resume", {
      job: { company: "Acme", title: "Engineer", description: "Contact ada@example.com or +1 415-555-0199" },
    }, deps);
    expect(resume.ok).toBe(true);
    if (resume.ok) {
      const desc = (resume.request as { job: { description: string } }).job.description;
      expect(desc).not.toContain("ada@example.com");
      expect(desc).not.toContain("415-555-0199");
    }

    const resumeJob = await gateJobStart("resumeJob", { key: "gh:acme:4123456789" }, deps);
    expect(resumeJob).toEqual({ ok: true, request: { key: "gh:acme:4123456789" } });
    expect(loaded).toBe(0);
  });
});

describe("gateContactsChoose", () => {
  test("rejects personalShape, contactToken, and empty labels with { status: 'skipped' } without loading contacts", async () => {
    let loads = 0;
    const deps: OutboundGateDeps = {
      loadBank: async () => { loads++; return SAMPLE_BANK; },
      loadContacts: async () => { loads++; return { ok: true, contacts: SAMPLE_JARVIS }; },
    };
    for (const bad of [
      "",
      "   ",
      "Reach ada@example.com",
      "Call +1 415-555-0199",
      "Local 555-0199",
      "Profile https://linkedin.com/in/ada",
      "Site www.ada.example",
    ]) {
      expect(await gateContactsChoose(bad, "text", deps), bad).toEqual({ ok: false, reply: { status: "skipped" } });
    }
    expect(loads).toBe(0);
  });

  test("rejects bank and Jarvis identifying labels with { status: 'skipped' }", async () => {
    expect(await gateContactsChoose("Portfolio for Zqbankgiven", "text", okDeps())).toEqual({
      ok: false,
      reply: { status: "skipped" },
    });
    expect(await gateContactsChoose("Portfolio for Zqjarvisgiven", "text", okDeps())).toEqual({
      ok: false,
      reply: { status: "skipped" },
    });
    expect(await gateContactsChoose("Account zqjarvishandle", "text", okDeps())).toEqual({
      ok: false,
      reply: { status: "skipped" },
    });
  });

  test("returns { status: 'not_run' } when bank or Jarvis load fails", async () => {
    const bankFail = await gateContactsChoose("Hobby", "text", {
      loadBank: async () => { throw new Error("broken"); },
      loadContacts: async () => ({ ok: true, contacts: {} }),
    });
    expect(bankFail).toEqual({ ok: false, reply: { status: "not_run", note: NOT_RUN_NOTE } });

    const jarvisFail = await gateContactsChoose("Hobby", "text", {
      loadBank: async () => SAMPLE_BANK,
      loadContacts: async () => ({ ok: false, note: NOT_RUN_NOTE }),
    });
    expect(jarvisFail).toEqual({ ok: false, reply: { status: "not_run", note: NOT_RUN_NOTE } });
  });

  test("forwards benign labels when bank and Jarvis load succeed", async () => {
    const ok = await gateContactsChoose("Sales region", "text", okDeps());
    expect(ok).toEqual({ ok: true, request: { op: "choose", label: "Sales region", kind: "text" } });
  });
});
