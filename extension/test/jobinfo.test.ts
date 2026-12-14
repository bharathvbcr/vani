import { describe, expect, test } from "bun:test";
import { MAX_COMPANY_CHARS, MAX_DESCRIPTION_CHARS, MAX_TITLE_CHARS, buildDraftRequest } from "../src/draft";
import { formatJobDetails, htmlToText, postingKey, readJobInfo } from "../src/jobinfo";
import { sanitizeDraftPayload } from "../src/messages";
import { scrubJobInfo } from "../src/privacy";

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

  test("walks live DOM childNodes without cloning and strips excluded form subtrees", () => {
    let cloneCalled = false;
    const textNode = (s: string) => ({ nodeType: 3, textContent: s });
    const pNode = {
      nodeType: 1,
      tagName: "P",
      getAttribute: () => null,
      childNodes: [textNode("Build reliable ML pipelines and distributed schedulers.")],
    };
    const formNode = {
      nodeType: 1,
      tagName: "FORM",
      getAttribute: () => null,
      childNodes: [
        {
          nodeType: 1,
          tagName: "INPUT",
          getAttribute: () => null,
          childNodes: [textNode("Jordan Rivera")],
        },
      ],
    };
    const contentNode = {
      nodeType: 1,
      tagName: "DIV",
      getAttribute: (n: string) => (n === "id" ? "content" : null),
      childNodes: [pNode, formNode],
      cloneNode() {
        cloneCalled = true;
        throw new Error("should not clone live DOM");
      },
      textContent: "Build reliable ML pipelines and distributed schedulers. Jordan Rivera",
    };
    const doc = {
      title: "ML Engineer at Acme",
      defaultView: null,
      querySelector: (sel: string) => (sel.includes("#content") ? contentNode : null),
      querySelectorAll: () => [],
    } as unknown as Document;

    const info = readJobInfo(doc, { href: "https://boards.example.com/acme/jobs/456" });
    expect(cloneCalled).toBe(false);
    expect(info.description).toContain("Build reliable ML pipelines");
    expect(info.description).not.toContain("Jordan Rivera");
  });
});

describe("readJobInfo and htmlToText hidden-element filtering", () => {
  function makeLiveDoc(children: MEl[], computedStyles: Map<unknown, Partial<CSSStyleDeclaration>>, title = "Role at Acme"): Document {
    const base = makeDoc(children, title) as unknown as Record<string, unknown>;
    base.defaultView = {
      getComputedStyle(node: unknown) {
        return (computedStyles.get(node) ?? {}) as CSSStyleDeclaration;
      },
    };
    return base as unknown as Document;
  }

  test("strips static and computed-style hidden nodes across Workday, .job__description, and #content", () => {
    const cases: Array<{ label: string; attrs: Record<string, string> }> = [
      { label: "Workday jobPostingDescription", attrs: { "data-automation-id": "jobPostingDescription" } },
      { label: ".job__description", attrs: { class: "job__description" } },
      { label: "#content", attrs: { id: "content" } },
    ];

    for (const { label, attrs } of cases) {
      const sheetHidden = el("span", { class: "css-hidden" }, "STYLESHEET_INJECTION");
      const zeroOpacity = el("span", { class: "fade-zero" }, "COMPUTED_OPACITY_INJECTION");
      const gradientTitle = el("span", { class: "grad" }, "Visible Gradient Highlight");
      const container = el("div", attrs, "", [
        el("p", {}, "Build reliable Go services and distributed infrastructure."),
        el("span", { hidden: "" }, "HIDDEN_ATTR_INJECTION"),
        el("span", { "aria-hidden": "true" }, "ARIA_HIDDEN_INJECTION"),
        el("span", { style: "display: none" }, "INLINE_DISPLAY_INJECTION"),
        el("span", { style: "opacity: 0" }, "INLINE_OPACITY_INJECTION"),
        el("span", { class: "sr-only" }, "SR_ONLY_INJECTION"),
        sheetHidden,
        zeroOpacity,
        gradientTitle,
      ]);

      const styles = new Map<unknown, Partial<CSSStyleDeclaration>>([
        [sheetHidden, { display: "none" }],
        [zeroOpacity, { opacity: "0" }],
        [gradientTitle, { color: "rgba(0, 0, 0, 0)", backgroundClip: "text" }],
      ]);
      const doc = makeLiveDoc([container], styles, "Staff Engineer at Acme");
      const info = readJobInfo(doc);

      expect([label, info.description.includes("Build reliable Go services")]).toEqual([label, true]);
      expect([label, info.description.includes("Visible Gradient Highlight")]).toEqual([label, true]);
      for (const secret of [
        "HIDDEN_ATTR_INJECTION",
        "ARIA_HIDDEN_INJECTION",
        "INLINE_DISPLAY_INJECTION",
        "INLINE_OPACITY_INJECTION",
        "SR_ONLY_INJECTION",
        "STYLESHEET_INJECTION",
        "COMPUTED_OPACITY_INJECTION",
      ]) {
        expect([label, secret, info.description.includes(secret)]).toEqual([label, secret, false]);
      }
    }
  });

  test("htmlToText strips hidden inline elements inside JSON-LD HTML descriptions", () => {
    // Minimal inert <template> parser supporting element attributes, querySelectorAll("*"), and remove()
    interface TNode {
      nodeType: number;
      tag: string;
      attrs: Record<string, string>;
      text: string;
      parent: TNode | null;
      children: TNode[];
      getAttribute(n: string): string | null;
      remove(): void;
      readonly textContent: string;
    }
    const makeNode = (nodeType: number, tag: string, attrs: Record<string, string>, text: string): TNode => {
      const node: TNode = {
        nodeType,
        tag,
        attrs,
        text,
        parent: null,
        children: [],
        getAttribute: n => attrs[n.toLowerCase()] ?? null,
        remove() {
          if (!this.parent) return;
          const idx = this.parent.children.indexOf(this);
          if (idx >= 0) this.parent.children.splice(idx, 1);
          this.parent = null;
        },
        get textContent() {
          return this.nodeType === 3 ? this.text : this.children.map(c => c.textContent).join("");
        },
      };
      return node;
    };
    const parseFragment = (html: string): TNode => {
      const root = makeNode(11, "#fragment", {}, "");
      const stack: TNode[] = [root];
      const re = /<\/([a-zA-Z][\w-]*)\s*>|<([a-zA-Z][\w-]*)((?:"[^"]*"|'[^']*'|[^'">])*)>|([^<]+)/g;
      let m: RegExpExecArray | null;
      while ((m = re.exec(html)) !== null) {
        if (m[1]) {
          const name = m[1].toLowerCase();
          for (let i = stack.length - 1; i > 0; i--) {
            if (stack[i]!.tag === name) { stack.length = i; break; }
          }
        } else if (m[2]) {
          const attrs: Record<string, string> = {};
          for (const a of (m[3] ?? "").matchAll(/([^\s=/>]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g)) {
            attrs[a[1]!.toLowerCase()] = a[2] ?? a[3] ?? a[4] ?? "";
          }
          const n = makeNode(1, m[2].toLowerCase(), attrs, "");
          const top = stack[stack.length - 1]!;
          n.parent = top;
          top.children.push(n);
          if (m[2].toLowerCase() !== "br") stack.push(n);
        } else if (m[4]) {
          const t = makeNode(3, "#text", {}, m[4]);
          const top = stack[stack.length - 1]!;
          t.parent = top;
          top.children.push(t);
        }
      }
      return root;
    };
    const parseInertDoc = (html: string): Document => {
      const frag = parseFragment(html);
      return {
        body: frag,
        documentElement: frag,
        querySelector: () => null,
      } as unknown as Document;
    };
    const domParserDoc = {
      defaultView: {
        DOMParser: class {
          parseFromString(html: string): Document {
            return parseInertDoc(html);
          }
        },
      },
    } as unknown as Document;

    const rawHtml = [
      "<p>Own distributed storage pipelines.</p>",
      '<span style="display:none">IGNORE_ME_DISPLAY</span>',
      '<span style="opacity:0">IGNORE_ME_OPACITY</span>',
      '<span class="sr-only">IGNORE_ME_SR</span>',
      '<div hidden>IGNORE_ME_HIDDEN</div>',
      '<div style="backface-visibility: hidden"><p>Keep visible transformed prose.</p></div>',
    ].join("");

    for (const out of [htmlToText(rawHtml, domParserDoc), htmlToText(rawHtml, undefined, parseInertDoc)]) {
      expect(out).toContain("Own distributed storage pipelines.");
      expect(out).toContain("Keep visible transformed prose.");
      expect(out).not.toContain("IGNORE_ME_DISPLAY");
      expect(out).not.toContain("IGNORE_ME_OPACITY");
      expect(out).not.toContain("IGNORE_ME_SR");
      expect(out).not.toContain("IGNORE_ME_HIDDEN");
    }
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

describe("readJobInfo #content fallback account chrome (selector parity)", () => {
  // The fallback used to clone the container and remove EXCLUDED_DESCRIPTION_SELECTOR matches; the live walk
  // checks each element instead, so every substring that selector matched must still exclude its element.
  test("drops account chrome matched only by attribute substrings, not by the token regex", () => {
    const doc = makeDoc([
      el("div", { id: "content" }, "", [
        el("p", {}, "Build reliable ML pipelines and distributed schedulers for the data platform."),
        el("div", { "data-automation-id": "accountSettingsButton" }, "AUTOMATION_ACCOUNT Jordan Rivera"),
        el("div", { "data-testid": "accountDropdownToggle" }, "TESTID_ACCOUNT Jordan Rivera"),
        el("div", { id: "mainUserProfileCard" }, "ID_USERPROFILE Jordan Rivera"),
        el("div", { class: "navaccount-dropdown" }, "CLASS_LOGGEDIN Jordan Rivera"),
        el("div", { "data-automation-id": "utilitySignInLink" }, "AUTOMATION_SIGNIN Jordan Rivera"),
        el("div", { id: "ACCOUNT" }, "ID_EXACT_ACCOUNT Jordan Rivera"),
      ]),
    ], "Data Engineer at Acme");
    const info = readJobInfo(doc);
    expect(info.description).toContain("Build reliable ML pipelines and distributed schedulers");
    for (const marker of ["AUTOMATION_ACCOUNT", "TESTID_ACCOUNT", "ID_USERPROFILE", "CLASS_LOGGEDIN", "AUTOMATION_SIGNIN", "ID_EXACT_ACCOUNT", "Jordan Rivera"]) {
      expect(info.description).not.toContain(marker);
    }
  });

  test("keeps prose whose attributes merely resemble chrome words", () => {
    const doc = makeDoc([
      el("div", { id: "content" }, "", [
        el("p", { class: "accountable-ownership" }, "You will own accountable delivery of streaming systems end to end."),
      ]),
    ], "Data Engineer at Acme");
    expect(readJobInfo(doc).description).toContain("accountable delivery of streaming systems");
  });
});

describe("readJobInfo embedded state and host classification", () => {
  test("extracts company from __remixContext and __appData even when strings contain '};'", () => {
    const remix = {
      state: {
        loaderData: {
          "routes/$url_token": {
            jobPost: {
              content: "Example code: const x = { a: 1 };",
              company_name: "RemixCorp",
            },
          },
        },
      },
    };
    const remixDoc = makeDoc([
      el("div", { class: "job__description" }, "Build scalable distributed systems in Go."),
      el("script", {}, `window.__remixContext = ${JSON.stringify(remix)};`),
    ], "Staff Engineer");
    expect(readJobInfo(remixDoc).company).toBe("RemixCorp");

    const appData = {
      organization: { name: "Ashby }; Labs" },
    };
    const ashbyDoc = makeDoc([
      el("h1", { class: "ashby-job-posting-heading" }, "ML Engineer"),
      el("div", { class: "ashby-job-posting-description" }, "Train and evaluate models."),
      el("script", {}, `window.__appData = ${JSON.stringify(appData)};`),
    ], "ML Engineer");
    expect(readJobInfo(ashbyDoc).company).toBe("Ashby }; Labs");
  });

  test("blocks stale embedded state company fallback after SPA route change", () => {
    const doc = makeDoc([
      el("div", { class: "job__description" }, "New route description."),
      el("script", {}, `window.__appData = ${JSON.stringify({ organization: { name: "StaleOrg" } })};`),
    ], "New Role");
    const info = readJobInfo(doc, {
      href: "https://jobs.ashbyhq.com/neworg/222",
      loadedHref: "https://jobs.ashbyhq.com/staleorg/111",
    });
    expect(info.company).toBe("");
  });

  test("does not classify spoofed linkedin.com.evil.example as LinkedIn", () => {
    const doc = makeDoc([
      el("div", { class: "job__description" }, "Distributed systems engineering role."),
    ], "Systems Engineer at LegitCo");
    const info = readJobInfo(doc, { href: "https://linkedin.com.evil.example/jobs/view/123456" });
    expect(info.title).toBe("Systems Engineer at LegitCo");
    expect(info.description).toContain("Distributed systems engineering role.");
  });
});

describe("readJobInfo location (Ports #489)", () => {
  const ld = (extra: Record<string, unknown>) => JSON.stringify({
    "@type": "JobPosting",
    title: "Staff Go Engineer",
    hiringOrganization: { name: "CloudTech" },
    description: "<p>Building resilient distributed systems in Go for a streaming platform.</p>",
    ...extra,
  });

  test("reads the place from JSON-LD jobLocation, TELECOMMUTE and the DOM", () => {
    const austin = readJobInfo(makeDoc([el("script", { type: "application/ld+json" }, ld({
      jobLocation: { "@type": "Place", address: { "@type": "PostalAddress", addressLocality: "Austin", addressRegion: "TX", addressCountry: "US" } },
    }))], "CloudTech Openings"));
    expect(austin.location).toBe("Austin, TX, US");
    expect(readJobInfo(makeDoc([el("script", { type: "application/ld+json" }, ld({ jobLocationType: "TELECOMMUTE" }))])).location).toBe("Remote");
    const dom = readJobInfo(makeDoc([
      el("div", { class: "job__location" }, "San Francisco, CA"),
      el("div", { class: "job__description" }, "Build products with TypeScript and React for a growing team."),
    ], "Frontend Engineer at Acme"));
    expect(dom.location).toBe("San Francisco, CA");
    expect("location" in readJobInfo(makeDoc([el("script", { type: "application/ld+json" }, ld({}))]))).toBe(false);
  });

  test("a place is bounded", () => {
    const info = readJobInfo(makeDoc([el("script", { type: "application/ld+json" }, ld({ jobLocation: "Springfield ".repeat(100) }))]));
    expect(info.location!.length).toBeLessThanOrEqual(200);
  });

  test("the location never reaches a draft, suggest or resume request: every outbound builder drops it", () => {
    const job = { company: "CloudTech", title: "Staff Go Engineer", description: "Building resilient distributed systems in Go for a streaming platform.", location: "Austin, TX, US" };
    const scrubbed = scrubJobInfo(job, [], MAX_COMPANY_CHARS, MAX_TITLE_CHARS, MAX_DESCRIPTION_CHARS);
    expect("location" in scrubbed).toBe(false);
    expect("location" in sanitizeDraftPayload("Why this role?", job).job).toBe(false);
    const req = buildDraftRequest("Why do you want this role?", job).request;
    expect(JSON.stringify(req)).not.toContain("Austin");
  });

  test("jobinfo's JSON-LD collection follows an ItemList like the other readers", () => {
    const post = (n: number) => ({ "@type": "JobPosting", title: "Engineer " + n, hiringOrganization: { name: "Acme" }, description: "<p>Build the number " + n + " service with Go and Postgres for customers.</p>" });
    const list = JSON.stringify({ "@type": "ItemList", itemListElement: [{ item: post(1) }] });
    expect(readJobInfo(makeDoc([el("script", { type: "application/ld+json" }, list)])).title).toBe("Engineer 1");
  });
});
