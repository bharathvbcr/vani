import { describe, expect, test } from "bun:test";
import { formatJobDetails, postingKey, readJobInfo } from "../src/jobinfo";

interface MEl {
  tag: string;
  attrs: Record<string, string>;
  classes: string[];
  textContent: string;
  children: MEl[];
  getAttribute(name: string): string | null;
  querySelector(sel: string): MEl | null;
  querySelectorAll(sel: string): MEl[];
}

function el(tag: string, attrs: Record<string, string> = {}, rawText = "", children: MEl[] = []): MEl {
  const classes = (attrs["class"] || "").split(/\s+/).filter(Boolean);
  return {
    tag: tag.toLowerCase(),
    attrs,
    classes,
    get textContent() {
      return (rawText || this.children.map(c => c.textContent).join(" ")).trim();
    },
    children,
    getAttribute(n: string) { return attrs[n.toLowerCase()] ?? null; },
    querySelector(sel: string) {
      for (const c of this.querySelectorAll(sel)) return c;
      return null;
    },
    querySelectorAll(sel: string) {
      const res: MEl[] = [];
      function walk(node: MEl) {
        for (const child of node.children) {
          if (matches(child, sel)) res.push(child);
          walk(child);
        }
      }
      walk(this);
      return res;
    },
  };
}

function matches(node: MEl, sel: string): boolean {
  for (const part of sel.split(",")) {
    const s = part.trim();
    if (!s) continue;
    let ok = true;
    let rest = s;
    const tagMatch = rest.match(/^[a-zA-Z0-9_-]+/);
    if (tagMatch) {
      if (node.tag !== tagMatch[0].toLowerCase()) continue;
      rest = rest.slice(tagMatch[0].length);
    }
    if (!tagMatch && !rest.startsWith(".") && !rest.startsWith("[") && !rest.startsWith("#")) continue;
    while (rest.length > 0 && ok) {
      if (rest.startsWith("#")) {
        const idMatch = rest.match(/^#([a-zA-Z0-9_-]+)/);
        if (idMatch) {
          if (node.getAttribute("id") !== idMatch[1]!) ok = false;
          rest = rest.slice(idMatch[0].length);
        } else ok = false;
      } else if (rest.startsWith(".")) {
        const clsMatch = rest.match(/^\.([a-zA-Z0-9_-]+)/);
        if (clsMatch) {
          if (!node.classes.includes(clsMatch[1]!)) ok = false;
          rest = rest.slice(clsMatch[0].length);
        } else ok = false;
      } else if (rest.startsWith("[")) {
        const attrMatch = rest.match(/^\[([a-zA-Z0-9_-]+)([*~|^$]?=)?['"]?([^'"]*)['"]?\]/);
        if (attrMatch) {
          const attrVal = node.getAttribute(attrMatch[1]!);
          if (attrVal === null) ok = false;
          else if (attrMatch[2] === "*=" && !attrVal.includes(attrMatch[3]!)) ok = false;
          else if (attrMatch[2] === "=" && attrVal !== attrMatch[3]!) ok = false;
          rest = rest.slice(attrMatch[0].length);
        } else ok = false;
      } else ok = false;
    }
    if (ok) return true;
  }
  return false;
}

function makeDoc(children: MEl[], title = "Careers"): Document {
  const root = el("html", {}, "", [
    el("head", {}, "", [el("title", {}, title)]),
    el("body", {}, "", children),
  ]);
  return {
    title,
    createElement: (tag: string) => {
      let innerHTML = "";
      return {
        tag,
        get innerHTML() { return innerHTML; },
        set innerHTML(val: string) { innerHTML = val; },
        get textContent() { return innerHTML.replace(/<[^>]+>/g, " "); },
      };
    },
    querySelector: (sel: string) => root.querySelector(sel),
    querySelectorAll: (sel: string) => root.querySelectorAll(sel),
  } as unknown as Document;
}

describe("readJobInfo", () => {
  test("extracts job info from JSON-LD when present", () => {
    const jsonLd = JSON.stringify({
      "@type": "JobPosting",
      title: "Staff Go Engineer",
      hiringOrganization: { name: "CloudTech" },
      description: "<p>Building resilient distributed systems in Go.</p>",
    });
    const doc = makeDoc([
      el("script", { type: "application/ld+json" }, jsonLd),
    ], "CloudTech Openings");

    const info = readJobInfo(doc);
    expect(info.title).toBe("Staff Go Engineer");
    expect(info.company).toBe("CloudTech");
    expect(info.description).toContain("Building resilient distributed systems");
  });

  test("extracts job info from modern Greenhouse layout without JSON-LD", () => {
    const doc = makeDoc([
      el("meta", { property: "og:title", content: "Anthropic Fellows Program, AI Safety & Security" }),
      el("meta", { property: "og:description", content: "London, UK; San Francisco, CA" }),
      el("div", { class: "image-container" }, "", [
        el("img", { alt: "Anthropic Logo", src: "https://example.com/logo.png" }),
      ]),
      el("main", { class: "main job-post" }, "", [
        el("div", { class: "job__description body" }, "Anthropic’s mission is to create reliable, interpretable, and steerable AI systems. We are seeking research fellows to work on scalable oversight."),
      ]),
    ], "Job Application for Anthropic Fellows Program, AI Safety & Security at Anthropic");

    const info = readJobInfo(doc);
    expect(info.title).toBe("Anthropic Fellows Program, AI Safety & Security");
    expect(info.company).toBe("Anthropic");
    // Description should be the full job text, NOT just the location string from og:description
    expect(info.description).toContain("Anthropic’s mission is to create reliable");
  });

  test("extracts job info from Ashby posting page after SPA navigation from the board", () => {
    const doc = makeDoc([
      el("meta", { property: "og:title", content: "Perplexity Jobs" }),
      el("meta", { property: "og:description", content: "Open positions at Perplexity" }),
      el("a", { class: "_navLogoLink_5bhg5_95" }, "", [
        el("img", { alt: "Perplexity", class: "_navLogoWordmarkImage_5bhg5_104" }),
      ]),
      el("h1", { class: "_title_dea4p_33 ashby-job-posting-heading" }, "Member of Technical Staff (Applied AI Engineer, Agent Capabilities)"),
      el("div", { class: "_descriptionText_5yu8i_201 ashby-job-posting-description" }, "Perplexity Computer is one of the defining products of the new era of agentic AI. Millions of people use Perplexity to transform knowledge into action."),
    ], "Member of Technical Staff (Applied AI Engineer, Agent Capabilities) @ Perplexity");

    const info = readJobInfo(doc, {
      href: "https://jobs.ashbyhq.com/perplexity/5c561bd0-c180-4ee1-b079-647f3c20bdc0",
      loadedHref: "https://jobs.ashbyhq.com/perplexity",
      portal: "ashby",
    });
    expect(info.title).toBe("Member of Technical Staff (Applied AI Engineer, Agent Capabilities)");
    expect(info.company).toBe("Perplexity");
    expect(info.description).toContain("Perplexity Computer is one of the defining products");
  });

  test("strips form nodes, prefilled applicant values, and logged-in account chrome from #content fallback", () => {
    const doc = makeDoc([
      el("meta", { property: "og:title", content: "Staff Distributed Systems Engineer" }),
      el("meta", { property: "og:description", content: "Remote" }),
      el("div", { id: "content" }, "", [
        el("header", {}, "Signed in as Ada Lovelace ada@example.com"),
        el("div", { class: "account-menu" }, "Account: Ada Lovelace (555-019-2834)"),
        el("nav", {}, "My Applications Profile Sign Out"),
        el("div", { class: "posting-prose" }, "We are hiring a Staff Distributed Systems Engineer to build fault-tolerant storage engines in Go."),
        el("form", { id: "application_form" }, "", [
          el("input", { name: "first_name", value: "Ada" }, "Ada"),
          el("input", { name: "email", value: "ada@example.com" }, "ada@example.com"),
          el("textarea", { name: "cover" }, "My phone is +1 415-555-0199 and I live at 123 Main St."),
          el("select", { name: "visa" }, "Require sponsorship"),
        ]),
        el("div", { role: "form" }, "Prefilled secret applicant notes 415-555-0199"),
      ]),
    ], "Staff Distributed Systems Engineer at Acme");

    const info = readJobInfo(doc);
    expect(info.description).toContain("fault-tolerant storage engines in Go");
    expect(info.description).not.toContain("Ada Lovelace");
    expect(info.description).not.toContain("ada@example.com");
    expect(info.description).not.toContain("555-019-2834");
    expect(info.description).not.toContain("415-555-0199");
    expect(info.description).not.toContain("Require sponsorship");
    expect(info.description).not.toContain("Prefilled secret applicant notes");
  });

  test("prefers specific .job__description inside #content over the outer #content wrapper", () => {
    const doc = makeDoc([
      el("meta", { property: "og:title", content: "Backend Engineer" }),
      el("meta", { property: "og:description", content: "NYC" }),
      el("div", { id: "content" }, "", [
        el("div", { class: "job__description" }, "Design and operate low-latency APIs and data pipelines for global customers."),
        el("div", { class: "application-sidebar" }, "Logged in user: applicant@example.com 555-0100"),
      ]),
    ], "Backend Engineer at BetaCo");

    const info = readJobInfo(doc);
    expect(info.description).toContain("low-latency APIs and data pipelines");
    expect(info.description).not.toContain("applicant@example.com");
    expect(info.description).not.toContain("555-0100");
  });
});

describe("formatJobDetails", () => {
  test("formats title, company, url and description cleanly", () => {
    const job = {
      title: "Staff Go Engineer",
      company: "CloudTech",
      description: "Building resilient distributed systems in Go.",
    };
    const formatted = formatJobDetails(job, "https://cloudtech.example/jobs/123");
    expect(formatted).toBe(
      "Staff Go Engineer at CloudTech\nhttps://cloudtech.example/jobs/123\n\nBuilding resilient distributed systems in Go."
    );
  });

  test("handles title and description without company or url", () => {
    const job = {
      title: "Senior AI Researcher",
      company: "",
      description: "Research on alignment and safety.",
    };
    const formatted = formatJobDetails(job);
    expect(formatted).toBe("Senior AI Researcher\n\nResearch on alignment and safety.");
  });

  test("handles empty or missing fields gracefully", () => {
    expect(formatJobDetails({})).toBe("");
    expect(formatJobDetails({ title: "Lead Architect" })).toBe("Lead Architect");
    expect(formatJobDetails({ description: "Only description provided" })).toBe("Only description provided");
  });
});

describe("readJobInfo #content fallback form stripping", () => {
  test("strips form, input, textarea, select, textbox, and contenteditable subtrees from #content", () => {
    const doc = makeDoc([
      el("div", { id: "content" }, "", [
        el("h1", {}, "Staff Distributed Systems Engineer"),
        el("p", {}, "Build high-throughput storage engines and distributed consensus services."),
        el("form", { id: "application_form" }, "", [
          el("label", {}, "Full Name"),
          el("input", { value: "Jordan Rivera" }, "Jordan Rivera"),
          el("textarea", {}, "jordan.rivera@example.org"),
          el("select", {}, "United States"),
        ]),
        el("div", { role: "textbox" }, "415-555-0199"),
        el("div", { contenteditable: "true" }, "123 Maple St, Seattle, WA"),
        el("p", {}, "You will collaborate across storage and networking teams."),
      ]),
    ], "Staff Distributed Systems Engineer at Acme");

    const info = readJobInfo(doc, { href: "https://boards.example.com/acme/jobs/123" });
    expect(info.description).toContain("Build high-throughput storage engines");
    expect(info.description).toContain("collaborate across storage and networking teams");
    expect(info.description).not.toContain("Jordan Rivera");
    expect(info.description).not.toContain("jordan.rivera@example.org");
    expect(info.description).not.toContain("United States");
    expect(info.description).not.toContain("415-555-0199");
    expect(info.description).not.toContain("123 Maple St");
  });

  test("strips form subtrees via cloneNode when DOM supports cloning", () => {
    let removedCount = 0;
    const contentNode = {
      tagName: "DIV",
      getAttribute: (n: string) => (n === "id" ? "content" : null),
      querySelectorAll: () => [],
      cloneNode() {
        const clone = {
          innerHTML: "<p>Build reliable ML pipelines and distributed schedulers.</p><form><input value='Jordan Rivera'></form>",
          textContent: "Build reliable ML pipelines and distributed schedulers. Jordan Rivera",
          querySelectorAll(sel: string) {
            expect(sel).toContain("form");
            expect(sel).toContain("input");
            expect(sel).toContain("textarea");
            expect(sel).toContain("select");
            expect(sel).toContain('[role="textbox"]');
            expect(sel).toContain("[contenteditable]");
            return [{
              tagName: "FORM",
              remove() {
                removedCount++;
                clone.innerHTML = "<p>Build reliable ML pipelines and distributed schedulers.</p>";
                clone.textContent = "Build reliable ML pipelines and distributed schedulers.";
              },
            }];
          },
        };
        return clone;
      },
      textContent: "Build reliable ML pipelines and distributed schedulers. Jordan Rivera",
    };
    const doc = {
      title: "ML Engineer at Acme",
      createElement: () => {
        let html = "";
        return {
          get innerHTML() { return html; },
          set innerHTML(v: string) { html = v; },
          get textContent() { return html.replace(/<[^>]+>/g, " "); },
        };
      },
      querySelector: (sel: string) => (sel.includes("#content") ? contentNode : null),
      querySelectorAll: () => [],
    } as unknown as Document;

    const info = readJobInfo(doc, { href: "https://boards.example.com/acme/jobs/456" });
    expect(removedCount).toBe(1);
    expect(info.description).toContain("Build reliable ML pipelines");
    expect(info.description).not.toContain("Jordan Rivera");
  });
});

describe("postingKey LinkedIn scoping", () => {
  test("non-LinkedIn host executes zero [id] or LinkedIn marker queries", () => {
    const selectors: string[] = [];
    const doc = {
      title: "Backend Engineer — Example Corp",
      querySelector: (sel: string) => { selectors.push(sel); return null; },
      querySelectorAll: (sel: string) => { selectors.push(sel); return []; },
    } as unknown as Document;

    const key = postingKey(doc, "https://example.com/jobs/1");
    expect(key).toContain("https://example.com/jobs/1");
    expect(selectors).not.toContain("[id]");
    expect(selectors.some(s => s.includes("JobDetails_AboutTheJob_"))).toBe(false);
    expect(selectors.some(s => s.includes("expandable-text-box"))).toBe(false);
  });

  test("LinkedIn host queries the scoped JobDetails_AboutTheJob_ prefix instead of [id]", () => {
    const selectors: string[] = [];
    const doc = {
      title: "Staff Engineer | LinkedIn",
      querySelector: (sel: string) => { selectors.push(sel); return null; },
      querySelectorAll: (sel: string) => { selectors.push(sel); return []; },
    } as unknown as Document;

    postingKey(doc, "https://www.linkedin.com/jobs/view/4400001111/");
    expect(selectors).not.toContain("[id]");
    expect(selectors).toContain('[id^="JobDetails_AboutTheJob_"]');
  });
});

describe("readJobInfo static visibility filtering", () => {
  test("strips hidden attributes, classes, and inline styles from Workday rendered descriptions", () => {
    const descHtml = [
      '<p style="backface-visibility: hidden; --display: none">Build distributed Go services for real-time telemetry.</p>',
      '<span style="opacity: 0">INJECT_OPACITY</span>',
      '<span style="font-size: 0px">INJECT_FONTSIZE</span>',
      '<span style="color: transparent">INJECT_COLOR</span>',
      '<div hidden>INJECT_HIDDEN</div>',
      '<div aria-hidden="true">INJECT_ARIA</div>',
      '<div inert>INJECT_INERT</div>',
      '<span class="sr-only">INJECT_SR_ONLY</span>',
      '<p style="opacity: 0.85; font-size: 0.85rem">Collaborate across core infrastructure teams.</p>',
    ].join("");
    const wdEl = {
      ...el("div", { "data-automation-id": "jobPostingDescription" }, ""),
      innerHTML: descHtml,
    };
    const doc = makeDoc([
      el("h2", { "data-automation-id": "jobPostingHeader" }, "Staff Systems Engineer"),
      wdEl as unknown as MEl,
    ], "Staff Systems Engineer at Acme");

    const info = readJobInfo(doc, { href: "https://acme.wd1.myworkdayjobs.com/en-US/jobs/job/123", portal: "workday" });
    expect(info.description).toContain("Build distributed Go services for real-time telemetry.");
    expect(info.description).toContain("Collaborate across core infrastructure teams.");
    for (const token of ["INJECT_OPACITY", "INJECT_FONTSIZE", "INJECT_COLOR", "INJECT_HIDDEN", "INJECT_ARIA", "INJECT_INERT", "INJECT_SR_ONLY"]) {
      expect(info.description).not.toContain(token);
    }
  });

  test("strips static hidden elements from .job__description and #content fallbacks", () => {
    const jobDescDoc = makeDoc([
      el("meta", { property: "og:title", content: "Platform Engineer" }),
      el("meta", { property: "og:description", content: "Remote" }),
      el("div", { class: "job__description", style: "backface-visibility: hidden; --display: none" }, "", [
        el("p", {}, "Own core Kubernetes scheduling and deployment reliability."),
        el("span", { style: "opacity: 0" }, "INJECT_JOB_DESC_OPACITY"),
        el("span", { class: "visually-hidden" }, "INJECT_JOB_DESC_VH"),
        el("div", { hidden: "" }, "INJECT_JOB_DESC_HIDDEN"),
        el("span", { style: "font-size: 0" }, "INJECT_JOB_DESC_FS"),
      ]),
    ], "Platform Engineer at Acme");

    const jobDescInfo = readJobInfo(jobDescDoc);
    expect(jobDescInfo.description).toContain("Own core Kubernetes scheduling and deployment reliability.");
    expect(jobDescInfo.description).not.toContain("INJECT_JOB_DESC_");

    const contentDoc = makeDoc([
      el("div", { id: "content", style: "--display: none" }, "", [
        el("p", {}, "Architect distributed data pipelines and query engines."),
        el("div", { style: "display: none" }, "INJECT_CONTENT_DISPLAY"),
        el("div", { style: "visibility: collapse" }, "INJECT_CONTENT_VIS"),
        el("span", { "aria-hidden": "true" }, "INJECT_CONTENT_ARIA"),
        el("span", { class: "sr-only" }, "INJECT_CONTENT_SR"),
        el("span", { style: "color: rgba(0, 0, 0, 0)" }, "INJECT_CONTENT_RGBA"),
      ]),
    ], "Data Engineer at Acme");

    const contentInfo = readJobInfo(contentDoc);
    expect(contentInfo.description).toContain("Architect distributed data pipelines and query engines.");
    expect(contentInfo.description).not.toContain("INJECT_CONTENT_");
  });

  test("strips static hidden elements from JSON-LD HTML descriptions", () => {
    const jsonLd = JSON.stringify({
      "@type": "JobPosting",
      title: "Security Engineer",
      hiringOrganization: { name: "Acme" },
      description:
        '<div style="backface-visibility: hidden"><p>Design zero-trust authentication services.</p>' +
        '<span style="opacity: 0">INJECT_LD_OPACITY</span>' +
        '<span style="font-size: 0px">INJECT_LD_FS</span>' +
        '<span style="color: transparent">INJECT_LD_COLOR</span>' +
        '<div hidden><p>INJECT_LD_HIDDEN</p></div>' +
        '<span class="sr-only">INJECT_LD_SR</span>' +
        '<p>Partner with product teams on threat modeling.</p></div>',
    });
    const doc = makeDoc([
      el("script", { type: "application/ld+json" }, jsonLd),
    ], "Security Engineer at Acme");

    const info = readJobInfo(doc);
    expect(info.description).toContain("Design zero-trust authentication services.");
    expect(info.description).toContain("Partner with product teams on threat modeling.");
    expect(info.description).not.toContain("INJECT_LD_");
  });

  test("htmlToText parses HTML without innerHTML and strips non-void trailing-slash hidden tags", () => {
    let createElementCalls = 0;
    const jsonLd = JSON.stringify({
      "@type": "JobPosting",
      title: "Backend Engineer",
      hiringOrganization: { name: "Acme" },
      description:
        '<p>Visible role summary &amp; scope.</p>' +
        '<span style="display:none"/>INJECT_SELF_CLOSE</span>' +
        '<div hidden><div>nested</div>INJECT_NESTED</div>' +
        '<p>Second paragraph.</p>',
    });
    const ldDoc = {
      title: "Engineer at Acme",
      createElement: () => {
        createElementCalls++;
        throw new Error("htmlToText must not assign to innerHTML or create template elements");
      },
      querySelector: () => null,
      querySelectorAll: (sel: string) => (sel.includes("ld+json") ? [{ textContent: jsonLd }] : []),
    } as unknown as Document;

    const info = readJobInfo(ldDoc);
    expect(createElementCalls).toBe(0);
    expect(info.description).toBe("Visible role summary & scope.\nSecond paragraph.");
    expect(info.description).not.toContain("INJECT_SELF_CLOSE");
    expect(info.description).not.toContain("INJECT_NESTED");
  });

  test("extractDescriptionText fails closed when hidden content sits beyond depth 64", () => {
    interface CloneNodeMock {
      tagName: string;
      children: CloneNodeMock[];
      textContent: string;
      getAttribute: (n: string) => string | null;
      remove: () => void;
      cloneNode?: () => CloneNodeMock;
      querySelectorAll?: () => CloneNodeMock[];
    }
    const makeNode = (tagName: string, text: string, attrs: Record<string, string> = {}, children: CloneNodeMock[] = []): CloneNodeMock => {
      const node: CloneNodeMock = {
        tagName,
        children,
        get textContent() {
          return children.length > 0 ? children.map(c => c.textContent).join(" ") : text;
        },
        getAttribute: n => attrs[n.toLowerCase()] ?? null,
        remove() {
          // Detach from parent in test helper
        },
      };
      for (const c of children) {
        c.remove = () => {
          const idx = node.children.indexOf(c);
          if (idx >= 0) node.children.splice(idx, 1);
        };
      }
      return node;
    };

    let deep = makeNode("SPAN", "DEEP_HIDDEN_INJECTION", { style: "display: none" });
    for (let i = 0; i < 66; i++) {
      deep = makeNode("DIV", "", {}, [deep]);
    }
    const visible = makeNode("P", "Build reliable distributed storage systems.");
    const root = makeNode("DIV", "", { class: "job__description" }, [visible, deep]);
    root.cloneNode = () => root;
    root.querySelectorAll = () => [];

    const doc = {
      title: "Storage Engineer at Acme",
      querySelector: (sel: string) => (sel.includes("job__description") ? root : null),
      querySelectorAll: () => [],
    } as unknown as Document;

    const info = readJobInfo(doc);
    expect(info.description).toContain("Build reliable distributed storage systems.");
    expect(info.description).not.toContain("DEEP_HIDDEN_INJECTION");
  });
});
