// Regression and guardrail tests for centralized visible text extraction (visibletext.ts).
// Verifies that all four previously bypassed capture paths strip hidden elements uniformly
// and enforces static guardrails preventing .innerHTML = sinks and unfiltered text bypasses.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { cardRest, readCard } from "../src/card";
import { crawlListing, crawlWorkday, parseWorkdayBoard, type Http, type PageDeps } from "../src/crawler";
import { extractDetail } from "../src/detail";
import { htmlToText, postingIsCurrent, readJobInfo } from "../src/jobinfo";
import { scrapePageJobs } from "../src/scraper";
import { extractVisibleElement, extractVisibleField, extractVisibleHtml, type HtmlParser, type StyleCache } from "../src/visibletext";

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

function matchesSimple(n: MockNode, sel: string): boolean {
  let rest = sel.trim();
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
}

function matchesSelector(n: MockNode, sel: string): boolean {
  return sel.split(",").some(part => {
    const segments = part.trim().split(/\s+/).filter(Boolean);
    if (segments.length === 0) return false;
    if (!matchesSimple(n, segments[segments.length - 1]!)) return false;
    let cur = n.parent;
    for (let i = segments.length - 2; i >= 0; i--) {
      while (cur && !matchesSimple(cur, segments[i]!)) cur = cur.parent;
      if (!cur) return false;
      cur = cur.parent;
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

  test("extractVisibleField folds whitespace, skips NON_PROSE_TAGS and hidden nodes, caches styles, and supports allowChrome/staticOnly", () => {
    const doc = makeDocFromHtml(
      '<header id="hdr"><h1>  Staff\n  <span>Go</span>  Engineer <span hidden>TRAP_H</span><span class="css-hide">TRAP_C</span><script>TRAP_S</script><style>.a{}</style></h1></header>',
    );
    const hdr = doc.querySelector("#hdr")!;
    const cssHide = hdr.querySelector(".css-hide")!;
    const styleReads = new Map<unknown, number>();
    const styles = new Map<unknown, Partial<CSSStyleDeclaration>>([
      [cssHide, { display: "none" }],
    ]);
    const liveDoc = {
      defaultView: {
        DOMParser: MockDOMParser,
        getComputedStyle: (n: unknown) => {
          styleReads.set(n, (styleReads.get(n) ?? 0) + 1);
          return (styles.get(n) ?? {}) as CSSStyleDeclaration;
        },
      },
    } as unknown as Document;

    const cache: StyleCache = new WeakMap();
    // Default allowChrome: true keeps heading inside <header> while stripping hidden descendants and non-prose tags
    expect(extractVisibleField(hdr, liveDoc, { styleCache: cache })).toBe("Staff Go Engineer");
    const readsAfterFirst = styleReads.get(hdr) ?? 0;
    expect(readsAfterFirst).toBe(1);
    // Reusing styleCache avoids repeat getComputedStyle calls
    expect(extractVisibleField(hdr, liveDoc, { styleCache: cache })).toBe("Staff Go Engineer");
    expect(styleReads.get(hdr)).toBe(1);

    // allowChrome: false excludes <header> / <nav> containers
    expect(extractVisibleField(hdr, liveDoc, { allowChrome: false, styleCache: cache })).toBe("");

    // staticOnly: true skips static hidden traps without calling getComputedStyle
    styleReads.clear();
    expect(extractVisibleField(hdr, liveDoc, { staticOnly: true })).toBe("Staff Go Engineer TRAP_C");
    expect(styleReads.size).toBe(0);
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

describe("regression tests for visible field extraction across boards and readJobInfo", () => {
  function docWithHiddenClass(html: string, title = "Careers"): Document {
    const parsed = inertParseHtml(html) as unknown as {
      body: MockNode;
      documentElement: MockNode;
      querySelector: (s: string) => MockNode | null;
      querySelectorAll: (s: string) => MockNode[];
    };
    const styles = new Map<unknown, Partial<CSSStyleDeclaration>>();
    for (const el of parsed.querySelectorAll(".sheet-hidden")) {
      styles.set(el, { display: "none" });
    }
    for (const el of parsed.querySelectorAll(".sheet-opacity")) {
      styles.set(el, { opacity: "0" });
    }
    return {
      title,
      body: parsed.body,
      documentElement: parsed.documentElement,
      querySelector: (s: string) => parsed.querySelector(s),
      querySelectorAll: (s: string) => parsed.querySelectorAll(s),
      defaultView: {
        DOMParser: MockDOMParser,
        getComputedStyle: (n: unknown) => (styles.get(n) ?? {}) as CSSStyleDeclaration,
      },
    } as unknown as Document;
  }

  const FIELD_TRAP =
    '<span hidden>TRAP_H</span>' +
    '<span inert>TRAP_I</span>' +
    '<span aria-hidden="true">TRAP_A</span>' +
    '<span class="sr-only">TRAP_SR</span>' +
    '<span style="display:none">TRAP_DN</span>' +
    '<span style="visibility:hidden">TRAP_VH</span>' +
    '<span style="opacity:0">TRAP_OP</span>' +
    '<span style="font-size:0px">TRAP_FS</span>' +
    '<span class="sheet-hidden">TRAP_CSS</span>' +
    '<span class="sheet-opacity">TRAP_CSS_OP</span>' +
    '<script>TRAP_SC</script><style>TRAP_ST</style>';

  const assertNoFieldTrap = (s: string | undefined): void => {
    for (const tok of ["TRAP_H", "TRAP_I", "TRAP_A", "TRAP_SR", "TRAP_DN", "TRAP_VH", "TRAP_OP", "TRAP_FS", "TRAP_CSS", "TRAP_CSS_OP", "TRAP_SC", "TRAP_ST"]) {
      expect(s ?? "").not.toContain(tok);
    }
  };

  test("Indeed strips static and computed-style traps from title, company, location, salary, and snippet", () => {
    const doc = docWithHiddenClass(`
      <div class="job_seen_beacon">
        <h2 class="jobTitle"><a href="/viewjob?jk=abc123">Staff Go Engineer${FIELD_TRAP}</a></h2>
        <span data-testid="company-name">Acme Cloud${FIELD_TRAP}</span>
        <div data-testid="text-location">Seattle, WA${FIELD_TRAP}</div>
        <div class="salary-snippet-container">$180,000 - $210,000 a year${FIELD_TRAP}</div>
        <div class="job-snippet">Build resilient distributed systems.${FIELD_TRAP}</div>
      </div>
    `);
    const res = scrapePageJobs(doc, "www.indeed.com", undefined, "https://www.indeed.com/jobs?q=go");
    expect(res.jobs).toHaveLength(1);
    const job = res.jobs[0]!;
    expect(job.title).toBe("Staff Go Engineer");
    expect(job.company).toBe("Acme Cloud");
    expect(job.location).toBe("Seattle, WA");
    expect(job.salary).toBe("$180,000 - $210,000 a year");
    expect(job.snippet).toBe("Build resilient distributed systems.");
    assertNoFieldTrap(`${job.title} ${job.company} ${job.location} ${job.salary} ${job.snippet}`);
  });

  test("Workday strips static and computed-style traps from company, title, location, and postedOn", () => {
    const doc = docWithHiddenClass(`
      <div data-automation-id="companyName">Nvidia${FIELD_TRAP}</div>
      <ul>
        <li>
          <a data-automation-id="jobTitle" href="/en-US/External/job/Santa-Clara/Senior-Systems-Engineer_JR12345">Senior Systems Engineer${FIELD_TRAP}</a>
          <div data-automation-id="locations">Santa Clara, CA${FIELD_TRAP}</div>
          <div data-automation-id="postedOn">Posted Today${FIELD_TRAP}</div>
        </li>
      </ul>
    `);
    const res = scrapePageJobs(doc, "nvidia.wd5.myworkdayjobs.com", undefined, "https://nvidia.wd5.myworkdayjobs.com/en-US/External");
    expect(res.jobs).toHaveLength(1);
    const job = res.jobs[0]!;
    expect(job.title).toBe("Senior Systems Engineer");
    expect(job.company).toBe("Nvidia");
    expect(job.location).toBe("Santa Clara, CA");
    expect(job.posted).toBe("Posted Today");
    assertNoFieldTrap(`${job.title} ${job.company} ${job.location} ${job.posted} ${job.snippet}`);
  });

  test("Greenhouse (modern and classic) strips hidden traps from title, company, location, and department snippet", () => {
    const modernDoc = docWithHiddenClass(`
      <header><h1>Acme AI${FIELD_TRAP}</h1></header>
      <section class="job-posts--table--department">
        <h3>Core Infrastructure${FIELD_TRAP}</h3>
        <table><tbody>
          <tr class="job-post">
            <td>
              <a href="/acme/jobs/1001">
                <p class="body--medium">Principal Platform Engineer${FIELD_TRAP}</p>
                <p class="body__secondary">San Francisco, CA${FIELD_TRAP}</p>
              </a>
            </td>
          </tr>
        </tbody></table>
      </section>
    `);
    const modernRes = scrapePageJobs(modernDoc, "job-boards.greenhouse.io", undefined, "https://job-boards.greenhouse.io/acme");
    expect(modernRes.jobs).toHaveLength(1);
    expect(modernRes.jobs[0]!.title).toBe("Principal Platform Engineer");
    expect(modernRes.jobs[0]!.company).toBe("Acme AI");
    expect(modernRes.jobs[0]!.location).toBe("San Francisco, CA");
    expect(modernRes.jobs[0]!.snippet).toBe("Core Infrastructure • San Francisco, CA");
    assertNoFieldTrap(`${modernRes.jobs[0]!.title} ${modernRes.jobs[0]!.company} ${modernRes.jobs[0]!.location} ${modernRes.jobs[0]!.snippet}`);

    const classicDoc = docWithHiddenClass(`
      <h1>Beta Labs${FIELD_TRAP}</h1>
      <div class="opening">
        <a href="/betalabs/jobs/2002">Staff Backend Engineer${FIELD_TRAP}</a>
        <span class="location">New York, NY${FIELD_TRAP}</span>
      </div>
    `);
    const classicRes = scrapePageJobs(classicDoc, "boards.greenhouse.io", undefined, "https://boards.greenhouse.io/betalabs");
    expect(classicRes.jobs).toHaveLength(1);
    expect(classicRes.jobs[0]!.title).toBe("Staff Backend Engineer");
    expect(classicRes.jobs[0]!.company).toBe("Beta Labs");
    expect(classicRes.jobs[0]!.location).toBe("New York, NY");
    assertNoFieldTrap(`${classicRes.jobs[0]!.title} ${classicRes.jobs[0]!.company} ${classicRes.jobs[0]!.location}`);
  });

  test("Lever strips hidden traps from title, company, and location", () => {
    const doc = docWithHiddenClass(`
      <h1>Shield Robotics${FIELD_TRAP}</h1>
      <div class="posting">
        <a class="posting-title" href="https://jobs.lever.co/shield/a2627727-1714-46fd-8724-3557bc17c696">
          <h5 data-qa="posting-name">Autonomy Systems Engineer${FIELD_TRAP}</h5>
        </a>
        <span class="location">San Diego, CA${FIELD_TRAP}</span>
      </div>
    `);
    const res = scrapePageJobs(doc, "jobs.lever.co", undefined, "https://jobs.lever.co/shield");
    expect(res.jobs).toHaveLength(1);
    const job = res.jobs[0]!;
    expect(job.title).toBe("Autonomy Systems Engineer");
    expect(job.company).toBe("Shield Robotics");
    expect(job.location).toBe("San Diego, CA");
    assertNoFieldTrap(`${job.title} ${job.company} ${job.location} ${job.snippet}`);
  });

  test("Ashby cards and single posting strip hidden traps from title, location, salary, and snippet", () => {
    const boardDoc = docWithHiddenClass(`
      <h1>Perplexity${FIELD_TRAP}</h1>
      <a href="/perplexity/11111111-2222-3333-4444-555555555555">
        <div class="ashby-job-posting-brief">
          <h3 class="ashby-job-posting-brief-title">Applied AI Engineer${FIELD_TRAP}</h3>
          <div class="ashby-job-posting-brief-details">
            <p>Engineering • San Francisco, CA • Full time • Hybrid${FIELD_TRAP}</p>
            <p class="compensation">$200K – $250K${FIELD_TRAP}</p>
          </div>
        </div>
      </a>
    `);
    const boardRes = scrapePageJobs(boardDoc, "jobs.ashbyhq.com", undefined, "https://jobs.ashbyhq.com/perplexity");
    expect(boardRes.jobs).toHaveLength(1);
    expect(boardRes.jobs[0]!.title).toBe("Applied AI Engineer");
    expect(boardRes.jobs[0]!.location).toBe("San Francisco, CA");
    expect(boardRes.jobs[0]!.salary).toBe("$200K – $250K");
    assertNoFieldTrap(`${boardRes.jobs[0]!.title} ${boardRes.jobs[0]!.location} ${boardRes.jobs[0]!.salary} ${boardRes.jobs[0]!.snippet}`);

    const singleDoc = docWithHiddenClass(`
      <h1 class="ashby-job-posting-heading">Staff Search Engineer${FIELD_TRAP}</h1>
      <div class="ashby-job-posting-left-pane">
        <div><h2>Location${FIELD_TRAP}</h2><p>San Francisco, CA${FIELD_TRAP}</p></div>
        <div><h2>Compensation${FIELD_TRAP}</h2><p>$220K – $260K${FIELD_TRAP}</p></div>
      </div>
      <div class="ashby-job-posting-description"><p>Build large-scale retrieval systems.${FIELD_TRAP}</p></div>
    `);
    const singleRes = scrapePageJobs(singleDoc, "jobs.ashbyhq.com", undefined, "https://jobs.ashbyhq.com/perplexity/11111111-2222-3333-4444-555555555555");
    expect(singleRes.jobs).toHaveLength(1);
    expect(singleRes.jobs[0]!.title).toBe("Staff Search Engineer");
    expect(singleRes.jobs[0]!.location).toBe("San Francisco, CA");
    expect(singleRes.jobs[0]!.salary).toBe("$220K – $260K");
    assertNoFieldTrap(`${singleRes.jobs[0]!.title} ${singleRes.jobs[0]!.location} ${singleRes.jobs[0]!.salary} ${singleRes.jobs[0]!.snippet} ${singleRes.jobs[0]!.description}`);
  });

  test("Generic cards (readCard, cardRest, and scrapeGeneric) strip static and computed-style traps", () => {
    const doc = docWithHiddenClass(`
      <div class="job-card">
        <a href="/careers/staff-platform-1234">
          <h3 class="sheet-hidden">TRAP_HIDDEN_HEADING</h3>
          <h3>Staff Platform Engineer${FIELD_TRAP}</h3>
          <div class="job-location">Austin, TX${FIELD_TRAP}</div>
        </a>
        <p>Own core Kubernetes clusters.${FIELD_TRAP}</p>
        <p class="sheet-hidden">TRAP_HIDDEN_PARAGRAPH $999,000 - $1,000,000</p>
      </div>
    `, "Acme | Careers");

    const cardEl = doc.querySelector("a")!;
    const card = readCard(cardEl, doc);
    expect(card.title).toBe("Staff Platform Engineer");
    expect(card.location).toBe("Austin, TX");
    const rest = cardRest(doc.querySelector(".job-card")!, card.title, doc);
    expect(rest).toBe("Own core Kubernetes clusters.");
    assertNoFieldTrap(`${card.title} ${card.location} ${rest}`);

    const res = scrapePageJobs(doc, "careers.acme.example", undefined, "https://careers.acme.example/careers");
    expect(res.jobs).toHaveLength(1);
    expect(res.jobs[0]!.title).toBe("Staff Platform Engineer");
    expect(res.jobs[0]!.location).toBe("Austin, TX");
    expect(res.jobs[0]!.snippet).toBe("Own core Kubernetes clusters.");
    expect(res.jobs[0]!.salary).toBeUndefined();
    assertNoFieldTrap(`${res.jobs[0]!.title} ${res.jobs[0]!.location} ${res.jobs[0]!.snippet} ${res.jobs[0]!.salary}`);
  });

  test("readJobInfo and postingIsCurrent strip hidden traps from Workday/Ashby titles, ids, and locations", () => {
    const wdDoc = docWithHiddenClass(`
      <header>
        <h1 data-automation-id="jobPostingHeader">Senior Go Engineer${FIELD_TRAP}</h1>
      </header>
      <dl data-automation-id="requisitionId"><dt>ID</dt><dd>JR_9001${FIELD_TRAP}</dd></dl>
      <dl data-automation-id="locations"><dt>Location</dt><dd>Remote, US${FIELD_TRAP}</dd></dl>
      <div data-automation-id="jobPostingDescription">
        <p>Design and operate high-throughput distributed services in Go and TypeScript across multiple regions.${FIELD_TRAP}</p>
      </div>
    `, "Senior Go Engineer");

    const wdInfo = readJobInfo(wdDoc, { href: "https://acme.wd5.myworkdayjobs.com/en-US/Ext/job/Remote/Senior-Go-Engineer_JR_9001", portal: "workday" });
    expect(wdInfo.title).toBe("Senior Go Engineer");
    expect(wdInfo.location).toBe("Remote, US");
    assertNoFieldTrap(`${wdInfo.title} ${wdInfo.location} ${wdInfo.description}`);
    expect(postingIsCurrent({ title: "Senior Go Engineer", identifier: "JR_9001" }, wdDoc, { href: "https://acme.wd5.myworkdayjobs.com/en-US/Ext/job/Remote/Senior-Go-Engineer_JR_9001" })).toBe(true);

    const ashbyDoc = docWithHiddenClass(`
      <h1 class="ashby-job-posting-heading">Staff ML Engineer${FIELD_TRAP}</h1>
      <div class="job__location">New York, NY${FIELD_TRAP}</div>
      <div class="ashby-job-posting-description">
        <p>Train and serve production language models with strict latency and reliability targets.${FIELD_TRAP}</p>
      </div>
    `, "Staff ML Engineer @ Acme");

    const ashbyInfo = readJobInfo(ashbyDoc, {
      href: "https://jobs.ashbyhq.com/acme/11111111-2222-3333-4444-555555555555",
      loadedHref: "https://jobs.ashbyhq.com/acme",
      portal: "ashby",
    });
    expect(ashbyInfo.title).toBe("Staff ML Engineer");
    expect(ashbyInfo.location).toBe("New York, NY");
    assertNoFieldTrap(`${ashbyInfo.title} ${ashbyInfo.location} ${ashbyInfo.description}`);
  });
});

describe("static guardrails for centralized visible text extraction", () => {
  const SRC_DIR = join(import.meta.dir, "..", "src");
  const CAPTURE_FILES = ["detail.ts", "crawler.ts", "scraper.ts", "jobinfo.ts", "linkedin.ts", "visibletext.ts"];

  /** Strips JS/TS line and block comments while preserving line breaks and string literals. */
  function stripComments(src: string): string {
    let out = "";
    let i = 0;
    while (i < src.length) {
      const ch = src[i]!;
      const next = src[i + 1] ?? "";
      if (ch === "'" || ch === '"' || ch === "`") {
        const q = ch;
        out += ch;
        i++;
        while (i < src.length) {
          const c = src[i]!;
          out += c;
          if (c === "\\" && i + 1 < src.length) {
            out += src[i + 1]!;
            i += 2;
            continue;
          }
          i++;
          if (c === q) break;
        }
        continue;
      }
      if (ch === "/" && next === "/") {
        i += 2;
        while (i < src.length && src[i] !== "\n") i++;
        continue;
      }
      if (ch === "/" && next === "*") {
        i += 2;
        while (i < src.length && !(src[i] === "*" && src[i + 1] === "/")) {
          if (src[i] === "\n") out += "\n";
          i++;
        }
        i += 2;
        continue;
      }
      out += ch;
      i++;
    }
    return out;
  }

  // Allowlist of permitted .textContent reads across capture modules:
  // ONLY structured <script> data blocks (JSON-LD, __remixContext, __appData) and low-level text-node/leaf walks.
  // Any other .textContent or any .innerText read must route through extension/src/visibletext.ts (extractVisibleField / extractVisibleElement).
  const ALLOWED_TEXT_READS: Readonly<Record<string, { maxCount: number; patterns: readonly RegExp[] }>> = {
    "scraper.ts": {
      maxCount: 3, // readAshbyAppData (__appData), scrapeJsonLd (JSON-LD), scrapeRemixGreenhouse (__remixContext)
      patterns: [
        /^const raw = s\.textContent \?\? "";$/,
        /^const parsed = JSON\.parse\(s\.textContent \?\? ""\);$/,
      ],
    },
    "jobinfo.ts": {
      maxCount: 6, // 2 <script> reads (JSON-LD, __remixContext/__appData) + 4 low-level walk reads in boundedBodyFingerprint
      patterns: [
        /^const raw = s\.textContent \?\? "";$/,
        /^const t = (?:node|el)\.textContent \?\? "";$/,
      ],
    },
    "card.ts": {
      maxCount: 4, // 4 low-level TEXT_NODE reads gated by c.nodeType === TEXT_NODE
      patterns: [
        /^out \+= c\.textContent \?\? "";$/,
        /^const t = clean\(c\.textContent\);$/,
        /^if \(c\.nodeType === TEXT_NODE\) out \+= c\.textContent \?\? "";$/,
      ],
    },
    "detail.ts": {
      maxCount: 5, // 1 JSON-LD <script> read + 4 low-level walkPruned/walkRaw text-node/leaf reads
      patterns: [
        /^const raw = s\.textContent \?\? "";$/,
        /^if \(nt === TEXT_NODE\) return leafTextRes\(node\.textContent \?\? "", inAnchor\);$/,
        /^const raw = e\.textContent \?\? "";$/,
        /^if \(nt === TEXT_NODE\) return node\.textContent \?\? "";$/,
        /^if \(nodes\.length === 0\) return wrapElementText\(tag, e\.textContent \?\? ""\);$/,
      ],
    },
    "crawler.ts": {
      maxCount: 0,
      patterns: [],
    },
  };

  function findDisallowedTextReads(file: string, content: string): string[] {
    const rule = ALLOWED_TEXT_READS[file]!;
    const stripped = stripComments(content);
    const lines = stripped.split("\n");
    const violations: string[] = [];
    let allowedCount = 0;

    for (let idx = 0; idx < lines.length; idx++) {
      const line = lines[idx]!.trim();
      if (!/(?:\?\.|\.)(?:textContent|innerText)\b/.test(line)) continue;
      if (/(?:\?\.|\.)innerText\b/.test(line)) {
        violations.push(`${file}:${idx + 1}: disallowed .innerText read (${line}) — use extractVisibleField / extractVisibleElement from extension/src/visibletext.ts`);
        continue;
      }
      if (rule.patterns.some(re => re.test(line))) {
        allowedCount++;
      } else {
        violations.push(`${file}:${idx + 1}: unallowlisted .textContent read (${line}) — use extractVisibleField / extractVisibleElement from extension/src/visibletext.ts`);
      }
    }

    if (allowedCount > rule.maxCount) {
      violations.push(`${file}: found ${allowedCount} allowlisted .textContent reads, exceeding limit ${rule.maxCount} — route new DOM reads through extension/src/visibletext.ts`);
    }
    return violations;
  }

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

  test("allowlist guardrail blocks unapproved .textContent and .innerText reads across scraper.ts, jobinfo.ts, card.ts, detail.ts, and crawler.ts", () => {
    for (const file of Object.keys(ALLOWED_TEXT_READS)) {
      const content = readFileSync(join(SRC_DIR, file), "utf8");
      expect(findDisallowedTextReads(file, content)).toEqual([]);
    }

    const jobinfo = readFileSync(join(SRC_DIR, "jobinfo.ts"), "utf8");
    expect(/createElement\(\s*["']template["']\s*\)/.test(jobinfo)).toBe(false);

    // Self-check: synthetic bypasses are immediately rejected and point to visibletext.ts
    expect(findDisallowedTextReads("scraper.ts", "const title = clean(el?.textContent);")[0]).toContain("visibletext.ts");
    expect(findDisallowedTextReads("jobinfo.ts", "const heading = el.innerText;")[0]).toContain("visibletext.ts");
    expect(findDisallowedTextReads("card.ts", "const title = clean(a.textContent);")[0]).toContain("visibletext.ts");
    expect(findDisallowedTextReads("crawler.ts", "const label = el.textContent;")[0]).toContain("visibletext.ts");
  });
});
