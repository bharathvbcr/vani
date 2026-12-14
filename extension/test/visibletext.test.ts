// Regression and guardrail tests for centralized visible text extraction (visibletext.ts).
// Verifies that all four previously bypassed capture paths strip hidden elements uniformly
// and enforces static guardrails preventing .innerHTML = sinks and unfiltered text bypasses.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { crawlListing, crawlWorkday, parseWorkdayBoard, type Http, type PageDeps } from "../src/crawler";
import { extractDetail } from "../src/detail";
import { htmlToText } from "../src/jobinfo";
import { scrapePageJobs } from "../src/scraper";
import { extractVisibleElement, extractVisibleHtml, type HtmlParser } from "../src/visibletext";

const ELEMENT_NODE = 1;
const TEXT_NODE = 3;

class MockNode {
  parent: MockNode | null = null;
  childNodes: MockNode[] = [];
  constructor(
    readonly nodeType: number,
    readonly localName: string,
    readonly attrs: Record<string, string> = {},
    readonly data = "",
  ) {}
  get tagName(): string { return this.localName.toUpperCase(); }
  get children(): MockNode[] { return this.childNodes.filter(c => c.nodeType === ELEMENT_NODE); }
  get parentElement(): MockNode | null { return this.parent; }
  get textContent(): string {
    return this.nodeType === TEXT_NODE ? this.data : this.childNodes.map(c => c.textContent).join("");
  }
  getAttribute(name: string): string | null {
    const key = name.toLowerCase();
    return Object.prototype.hasOwnProperty.call(this.attrs, key) ? this.attrs[key]! : null;
  }
  append(child: MockNode): MockNode {
    child.parent = this;
    this.childNodes.push(child);
    return child;
  }
  querySelectorAll(sel: string): MockNode[] {
    const out: MockNode[] = [];
    const walk = (n: MockNode): void => {
      for (const c of n.childNodes) {
        if (c.nodeType !== ELEMENT_NODE) continue;
        if (matchesSelector(c, sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  querySelector(sel: string): MockNode | null {
    return this.querySelectorAll(sel)[0] ?? null;
  }
  closest(sel: string): MockNode | null {
    let cur: MockNode | null = this;
    while (cur) {
      if (matchesSelector(cur, sel)) return cur;
      cur = cur.parent;
    }
    return null;
  }
}

function matchesSelector(n: MockNode, sel: string): boolean {
  return sel.split(",").some(part => {
    let rest = part.trim();
    if (!rest) return false;
    const tag = /^[a-zA-Z][a-zA-Z0-9-]*/.exec(rest)?.[0];
    if (tag) {
      if (n.localName !== tag.toLowerCase()) return false;
      rest = rest.slice(tag.length);
    }
    while (rest) {
      const id = /^#([\w-]+)/.exec(rest);
      const cls = /^\.([\w-]+)/.exec(rest);
      const at = /^\[([\w-]+)(?:([*]?=)['"]?([^'"\]]*)['"]?)?\]/.exec(rest);
      if (id) {
        if (n.getAttribute("id") !== id[1]) return false;
        rest = rest.slice(id[0].length);
      } else if (cls) {
        const classes = (n.attrs["class"] ?? "").split(/\s+/).filter(Boolean);
        if (!classes.includes(cls[1]!)) return false;
        rest = rest.slice(cls[0].length);
      } else if (at) {
        const v = n.getAttribute(at[1]!);
        if (v === null) return false;
        if (at[2] === "=" && v !== at[3]) return false;
        if (at[2] === "*=" && !v.includes(at[3]!)) return false;
        rest = rest.slice(at[0].length);
      } else {
        return false;
      }
    }
    return true;
  });
}

const VOID_TAGS = new Set(["img", "br", "hr", "input", "meta", "link", "wbr", "source"]);
const SIMPLE_ENTITIES: Record<string, string> = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: " " };

function decodeSimple(s: string): string {
  return s.replace(/&(?:#x([0-9a-f]+)|#(\d+)|(\w+));/gi, (m, hex, dec, name) => {
    if (hex) return String.fromCodePoint(parseInt(hex, 16));
    if (dec) return String.fromCodePoint(parseInt(dec, 10));
    return SIMPLE_ENTITIES[(name as string).toLowerCase()] ?? m;
  });
}

/** Lightweight inert HTML parser test double mirroring DOMParser.parseFromString(html, "text/html"). */
const inertParseHtml: HtmlParser = (html: string): Document => {
  const root = new MockNode(ELEMENT_NODE, "body");
  const stack: MockNode[] = [root];
  const top = (): MockNode => stack[stack.length - 1]!;
  const re = /<!--[\s\S]*?-->|<!doctype[^>]*>|<\/([a-zA-Z][\w-]*)\s*>|<([a-zA-Z][\w-]*)((?:"[^"]*"|'[^']*'|[^'">])*)>|([^<]+|<)/gi;
  let m: RegExpExecArray | null;
  while ((m = re.exec(html)) !== null) {
    if (m[1]) {
      const name = m[1].toLowerCase();
      for (let i = stack.length - 1; i > 0; i--) {
        if (stack[i]!.localName === name) {
          stack.length = i;
          break;
        }
      }
    } else if (m[2]) {
      const name = m[2].toLowerCase();
      const attrs: Record<string, string> = {};
      for (const a of (m[3] ?? "").matchAll(/([^\s=/>]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g)) {
        const k = a[1]!.toLowerCase();
        if (!(k in attrs)) attrs[k] = decodeSimple(a[2] ?? a[3] ?? a[4] ?? "");
      }
      const el = new MockNode(ELEMENT_NODE, name, attrs);
      top().append(el);
      if (name === "script" || name === "style") {
        const close = html.toLowerCase().indexOf("</" + name, re.lastIndex);
        const end = close < 0 ? html.length : close;
        const body = html.slice(re.lastIndex, end);
        if (body) el.append(new MockNode(TEXT_NODE, "#text", {}, body));
        re.lastIndex = end;
      } else if (!VOID_TAGS.has(name) && !(m[3] ?? "").endsWith("/")) {
        stack.push(el);
      }
    } else if (m[4]) {
      top().append(new MockNode(TEXT_NODE, "#text", {}, decodeSimple(m[4])));
    }
  }
  return {
    body: root,
    documentElement: root,
    querySelector: (sel: string) => root.querySelector(sel),
    querySelectorAll: (sel: string) => root.querySelectorAll(sel),
  } as unknown as Document;
};

class MockDOMParser {
  parseFromString(html: string): Document {
    return inertParseHtml(html);
  }
}

function makeDocFromHtml(html: string, computedStyles?: Map<unknown, Partial<CSSStyleDeclaration>>): Document {
  const parsed = inertParseHtml(html) as unknown as {
    body: MockNode;
    documentElement: MockNode;
    querySelector: (s: string) => MockNode | null;
    querySelectorAll: (s: string) => MockNode[];
  };
  return {
    title: "Careers",
    body: parsed.body,
    documentElement: parsed.documentElement,
    querySelector: (s: string) => parsed.querySelector(s),
    querySelectorAll: (s: string) => parsed.querySelectorAll(s),
    defaultView: {
      DOMParser: MockDOMParser,
      getComputedStyle: (node: unknown) => (computedStyles?.get(node) ?? {}) as CSSStyleDeclaration,
    },
  } as unknown as Document;
}

const HIDDEN_TRAPS_HTML = [
  "<p>Build distributed Go and TypeScript systems.</p>",
  "<div hidden>TRAP_HIDDEN_ATTR</div>",
  "<div inert>TRAP_INERT_ATTR</div>",
  '<span aria-hidden="true">TRAP_ARIA_HIDDEN</span>',
  '<span class="sr-only">TRAP_SR_ONLY</span>',
  '<span class="visually-hidden">TRAP_VISUALLY_HIDDEN</span>',
  '<span style="display: none">TRAP_DISPLAY_NONE</span>',
  '<span style="visibility: hidden">TRAP_VISIBILITY_HIDDEN</span>',
  '<span style="opacity: 0">TRAP_OPACITY_ZERO</span>',
  '<span style="font-size: 0px">TRAP_FONTSIZE_ZERO</span>',
  '<span style="color: transparent">TRAP_TRANSPARENT_COLOR</span>',
  '<span style="clip-path: inset(50%)">TRAP_CLIP_PATH</span>',
  '<span style="clip: rect(0, 0, 0, 0); overflow: hidden">TRAP_CLIP_RECT</span>',
  "<script>TRAP_SCRIPT_BODY()</script>",
  "<style>.x { content: 'TRAP_STYLE_BODY'; }</style>",
  '<div style="backface-visibility: hidden"><p>Own production reliability.</p></div>',
].join("");

const ALL_TRAPS = [
  "TRAP_HIDDEN_ATTR",
  "TRAP_INERT_ATTR",
  "TRAP_ARIA_HIDDEN",
  "TRAP_SR_ONLY",
  "TRAP_VISUALLY_HIDDEN",
  "TRAP_DISPLAY_NONE",
  "TRAP_VISIBILITY_HIDDEN",
  "TRAP_OPACITY_ZERO",
  "TRAP_FONTSIZE_ZERO",
  "TRAP_TRANSPARENT_COLOR",
  "TRAP_CLIP_PATH",
  "TRAP_CLIP_RECT",
  "TRAP_SCRIPT_BODY",
  "TRAP_STYLE_BODY",
];

describe("visibletext.ts core extraction", () => {
  test("extractVisibleHtml strips all static hidden traps via parseHtml and DOMParser while preserving visible prose", () => {
    const docWithParser = { defaultView: { DOMParser: MockDOMParser } } as unknown as Document;
    for (const out of [
      extractVisibleHtml(HIDDEN_TRAPS_HTML, { parseHtml: inertParseHtml }),
      extractVisibleHtml(HIDDEN_TRAPS_HTML, { doc: docWithParser }),
      htmlToText(HIDDEN_TRAPS_HTML, docWithParser),
    ]) {
      expect(out).toContain("Build distributed Go and TypeScript systems.");
      expect(out).toContain("Own production reliability.");
      for (const trap of ALL_TRAPS) {
        expect(out).not.toContain(trap);
      }
    }
  });

  test("extractVisibleHtml falls back deterministically to plainText when no DOMParser or parseHtml exists", () => {
    const out = extractVisibleHtml("<p>Senior <b>Go</b> Engineer</p><script>bad()</script>");
    expect(out).toBe("Senior Go Engineer");
  });

  test("extractVisibleHtml respects maxNodes, maxDepth, and maxChars bounds", () => {
    const deep = "<div>".repeat(80) + "DEEP_TEXT" + "</div>".repeat(80);
    expect(extractVisibleHtml(deep, { parseHtml: inertParseHtml, maxDepth: 10 })).toBe("");
    const many = "<p>Item</p>".repeat(200);
    const boundedNodes = extractVisibleHtml(many, { parseHtml: inertParseHtml, maxNodes: 20 });
    expect(boundedNodes.length).toBeLessThan(100);
    const boundedChars = extractVisibleHtml("<p>Hello world from Vani</p>", { parseHtml: inertParseHtml, maxChars: 11 });
    expect(boundedChars).toBe("Hello world");
  });

  test("extractVisibleElement strips static, computed-style, and interactive chrome elements", () => {
    const doc = makeDocFromHtml('<div id="root"><p>Lead backend architecture.</p><span class="css-hide">TRAP_COMPUTED</span><form><input value="secret" /><button>Apply</button></form></div>');
    const root = doc.querySelector("#root")!;
    const cssHide = root.querySelector(".css-hide")!;
    const styles = new Map<unknown, Partial<CSSStyleDeclaration>>([
      [cssHide, { display: "none" }],
    ]);
    const liveDoc = {
      defaultView: {
        DOMParser: MockDOMParser,
        getComputedStyle: (n: unknown) => (styles.get(n) ?? {}) as CSSStyleDeclaration,
      },
    } as unknown as Document;

    const out = extractVisibleElement(root, liveDoc);
    expect(out).toContain("Lead backend architecture.");
    expect(out).not.toContain("TRAP_COMPUTED");
    expect(out).not.toContain("Apply");
  });
});

describe("block boundaries, truncation and static roots", () => {
  test("a block element starts its own line as well as ending one", () => {
    expect(extractVisibleHtml("Intro<ul><li>Go</li><li>Rust</li></ul>", { parseHtml: inertParseHtml })).toBe("Intro\nGo\nRust");
    expect(extractVisibleHtml("<div>a<div>b</div></div>", { parseHtml: inertParseHtml })).toBe("a\nb");
    expect(extractVisibleHtml("<p>One</p>Two<p>Three</p>", { parseHtml: inertParseHtml })).toBe("One\nTwo\nThree");
  });

  test("onTruncated fires when a node, depth, char or input cap cut text off, and not on a clean read", () => {
    let cuts = 0;
    const onTruncated = (): void => { cuts++; };
    extractVisibleHtml("<p>Item</p>".repeat(200), { parseHtml: inertParseHtml, maxNodes: 20, onTruncated });
    expect(cuts).toBe(1);
    extractVisibleHtml("<div>".repeat(80) + "DEEP" + "</div>".repeat(80), { parseHtml: inertParseHtml, maxDepth: 10, onTruncated });
    expect(cuts).toBe(2);
    extractVisibleHtml("<p>Hello world from Vani</p>", { parseHtml: inertParseHtml, maxChars: 11, onTruncated });
    expect(cuts).toBe(3);
    extractVisibleHtml("<p>Hello world</p>", { parseHtml: inertParseHtml, maxInputChars: 8, onTruncated });
    expect(cuts).toBe(4);
    extractVisibleHtml("<p>Hello</p><p>world</p>", { parseHtml: inertParseHtml, onTruncated });
    expect(cuts).toBe(4);
  });

  test("a JSON-LD description cut by the node cap comes back shortened", () => {
    const description = "<p>Item</p>".repeat(9000);
    const ld = JSON.stringify({ "@type": "JobPosting", title: "Engineer", description });
    const doc = {
      querySelectorAll: (s: string) => (s.includes("ld+json") ? [{ textContent: ld }] : []),
      querySelector: () => null,
      defaultView: { DOMParser: MockDOMParser },
    } as unknown as Document;
    const r = extractDetail(doc, "https://example.com/jobs/1");
    expect(r.description.length).toBeGreaterThan(0);
    expect(r.shortened).toBe(true);
  });

  test("staticRoot keeps a description root that is only hidden live (collapsed panel, mid-fade) while still dropping hidden descendants", () => {
    const doc = makeDocFromHtml('<div id="root"><p>Real posting text.</p><span class="css-hide">TRAP_COMPUTED</span></div>');
    const root = doc.querySelector("#root")!;
    const styles = new Map<unknown, Partial<CSSStyleDeclaration>>([[root, { opacity: "0" }], [root.querySelector(".css-hide")!, { display: "none" }]]);
    const live = { defaultView: { DOMParser: MockDOMParser, getComputedStyle: (n: unknown) => (styles.get(n) ?? {}) as CSSStyleDeclaration } } as unknown as Document;
    expect(extractVisibleElement(root, live)).toBe("");
    const out = extractVisibleElement(root, live, { staticRoot: true });
    expect(out).toContain("Real posting text.");
    expect(out).not.toContain("TRAP_COMPUTED");
    expect(extractVisibleElement(doc.querySelector("#root")!, live, { staticRoot: true })).toBe(out);
    const hiddenAttr = makeDocFromHtml('<div id="root" hidden><p>Hidden.</p></div>');
    expect(extractVisibleElement(hiddenAttr.querySelector("#root")!, live, { staticRoot: true })).toBe("");
  });
});

describe("regression tests for all four hidden-text bypass paths", () => {
  test("Bypass 1 (detail.ts:L263): extractDetail JSON-LD strips hidden elements before DetailExtract.description", () => {
    const ld = JSON.stringify({
      "@context": "https://schema.org",
      "@type": "JobPosting",
      title: "Staff Backend Engineer",
      url: "https://acme.example/jobs/42",
      description: HIDDEN_TRAPS_HTML,
    }).replace(/<\/script/gi, "<\\/script");
    const doc = makeDocFromHtml(`<html><head><script type="application/ld+json">${ld}</script></head><body></body></html>`);
    const detail = extractDetail(doc, "https://acme.example/jobs/42");
    expect(detail.description).toContain("Build distributed Go and TypeScript systems.");
    expect(detail.description).toContain("Own production reliability.");
    for (const trap of ALL_TRAPS) {
      expect(detail.description).not.toContain(trap);
    }
  });

  test("Bypass 2 (crawler.ts:L576 & L1715-1720): crawlWorkday and crawlListing strip hidden Workday jobDescription HTML before IngestSource.snippet", async () => {
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/External";
    const board = parseWorkdayBoard(url)!;
    expect(board).not.toBeNull();

    const http: Http = {
      async fetch(reqUrl: string): Promise<Response> {
        if (reqUrl.endsWith("/jobs")) {
          return new Response(
            JSON.stringify({
              total: 1,
              jobPostings: [
                { title: "Principal Systems Engineer", externalPath: "/job/Remote/Principal-Systems-Engineer_JR100", locationsText: "Remote" },
              ],
            }),
            { status: 200, headers: { "content-type": "application/json" } },
          );
        }
        return new Response(
          JSON.stringify({
            jobPostingInfo: {
              title: "Principal Systems Engineer",
              location: "Remote",
              startDate: "2026-11-01",
              externalUrl: "https://acme.wd5.myworkdayjobs.com/en-US/External/job/Remote/Principal-Systems-Engineer_JR100",
              jobDescription: HIDDEN_TRAPS_HTML,
            },
          }),
          { status: 200, headers: { "content-type": "application/json" } },
        );
      },
      async sleep(): Promise<void> {},
    };

    // Direct crawlWorkday with parseHtml
    const directReport = await crawlWorkday(board, { delayMs: 0, parseHtml: inertParseHtml }, http);
    expect(directReport.jobs.length).toBe(1);
    const directSnippet = directReport.jobs[0]!.snippet;
    expect(directSnippet).toContain("Build distributed Go and TypeScript systems.");
    expect(directSnippet).toContain("Own production reliability.");
    for (const trap of ALL_TRAPS) {
      expect(directSnippet).not.toContain(trap);
    }

    // Via crawlListing forwarding doc with DOMParser to crawlWorkday
    const doc = makeDocFromHtml("<html><body></body></html>");
    const deps: PageDeps = {
      scrape: () => ({ jobs: [], unread: false }),
      sleep: async () => {},
    };
    const listingReport = await crawlListing(doc, url, deps, { delayMs: 0 }, http);
    expect(listingReport.jobs.length).toBe(1);
    const listingSnippet = listingReport.jobs[0]!.snippet;
    expect(listingSnippet).toContain("Build distributed Go and TypeScript systems.");
    for (const trap of ALL_TRAPS) {
      expect(listingSnippet).not.toContain(trap);
    }
  });

  test("Bypass 3 (scraper.ts:L745): Greenhouse Remix singlePost strips hidden HTML before ScrapedJob.description and snippet", () => {
    const state = {
      state: {
        loaderData: {
          root: { boardConfiguration: { name: "Acme" } },
          "routes/$url_token": {
            board: { name: "Acme" },
            jobPost: {
              title: "Senior Platform Engineer",
              company_name: "Acme",
              location: "San Francisco, CA",
              public_url: "https://job-boards.greenhouse.io/acme/jobs/12345",
              content: HIDDEN_TRAPS_HTML,
            },
          },
        },
      },
    };
    const doc = makeDocFromHtml(`<html><body><script>window.__remixContext = ${JSON.stringify(state).replace(/<\/script/gi, "<\\/script")};</script></body></html>`);
    const result = scrapePageJobs(doc, "job-boards.greenhouse.io", undefined, "https://job-boards.greenhouse.io/acme/jobs/12345");
    expect(result.jobs.length).toBe(1);
    const job = result.jobs[0]!;
    expect(job.description).toContain("Build distributed Go and TypeScript systems.");
    expect(job.description).toContain("Own production reliability.");
    for (const trap of ALL_TRAPS) {
      expect(job.description ?? "").not.toContain(trap);
      expect(job.snippet).not.toContain(trap);
    }
  });

  test("Bypass 4 (scraper.ts:L1021): Modern Greenhouse DOM fallback strips static and computed-style hidden elements", () => {
    const html = [
      '<html><body><main class="job-post">',
      '<h1 class="section-header">Staff Infrastructure Engineer</h1>',
      '<div class="job__location">New York, NY</div>',
      `<div class="job__description">${HIDDEN_TRAPS_HTML}<span class="sheet-hidden">TRAP_COMPUTED_STYLE</span></div>`,
      "</main></body></html>",
    ].join("");
    const parsed = inertParseHtml(html) as unknown as {
      body: MockNode;
      documentElement: MockNode;
      querySelector: (s: string) => MockNode | null;
      querySelectorAll: (s: string) => MockNode[];
    };
    const sheetHidden = parsed.querySelector(".sheet-hidden")!;
    const styles = new Map<unknown, Partial<CSSStyleDeclaration>>([
      [sheetHidden, { opacity: "0" }],
    ]);
    const doc = {
      title: "Staff Infrastructure Engineer - Acme",
      body: parsed.body,
      documentElement: parsed.documentElement,
      querySelector: (s: string) => parsed.querySelector(s),
      querySelectorAll: (s: string) => parsed.querySelectorAll(s),
      defaultView: {
        DOMParser: MockDOMParser,
        getComputedStyle: (n: unknown) => (styles.get(n) ?? {}) as CSSStyleDeclaration,
      },
    } as unknown as Document;

    const result = scrapePageJobs(doc, "job-boards.greenhouse.io", undefined, "https://job-boards.greenhouse.io/acme/jobs/99999");
    expect(result.jobs.length).toBe(1);
    const job = result.jobs[0]!;
    expect(job.description).toContain("Build distributed Go and TypeScript systems.");
    expect(job.description).toContain("Own production reliability.");
    for (const trap of [...ALL_TRAPS, "TRAP_COMPUTED_STYLE"]) {
      expect(job.description ?? "").not.toContain(trap);
      expect(job.snippet).not.toContain(trap);
    }
  });
});

describe("static guardrails for centralized visible text extraction", () => {
  const SRC_DIR = join(import.meta.dir, "..", "src");
  const CAPTURE_FILES = ["detail.ts", "crawler.ts", "scraper.ts", "jobinfo.ts", "linkedin.ts", "visibletext.ts"];

  test("zero .innerHTML = assignments exist in text-extraction capture modules", () => {
    for (const file of CAPTURE_FILES) {
      const content = readFileSync(join(SRC_DIR, file), "utf8");
      expect([file, /\.innerHTML\s*=/.test(content)]).toEqual([file, false]);
    }
  });

  test("plainText is restricted to visibletext.ts fallback (never invoked directly in capture modules)", () => {
    for (const file of ["detail.ts", "crawler.ts", "scraper.ts", "jobinfo.ts", "linkedin.ts"]) {
      const content = readFileSync(join(SRC_DIR, file), "utf8");
      expect([file, /\bplainText\s*\(/.test(content)]).toEqual([file, false]);
    }
  });

  test("capture modules do not bypass visibletext.ts with direct unfiltered description .textContent reads", () => {
    const scraper = readFileSync(join(SRC_DIR, "scraper.ts"), "utf8");
    expect(/\bclean\(\s*descEl\??\.textContent\s*\)/.test(scraper)).toBe(false);
    expect(/\bclean\(\s*String\(\s*singlePost\.content\b/.test(scraper)).toBe(false);

    const jobinfo = readFileSync(join(SRC_DIR, "jobinfo.ts"), "utf8");
    expect(/createElement\(\s*["']template["']\s*\)/.test(jobinfo)).toBe(false);
  });
});
