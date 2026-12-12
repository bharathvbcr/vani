import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { detectPortal, type PortalId, type QueryableDoc } from "../src/portal";

interface PortalFixtureEntry {
  portalId: PortalId;
  name: string;
  manifestHostPatterns: string[];
  sampleUrl: string;
  primaryFormFixture: string;
  fixtures: string[];
  minFields: number;
  expectedIntents: string[];
  hasResumeUpload: boolean;
  hasSubmitControl: boolean;
}

interface FixtureManifest {
  schemaVersion: number;
  baseDir: string;
  portals: PortalFixtureEntry[];
}

interface ExtensionManifest {
  content_scripts: Array<{ matches: string[] }>;
}

/** The six target ATS portals requiring dedicated HTML fixture coverage. */
const TARGET_ATS_PORTALS: ReadonlyArray<{ portalId: PortalId; hostPattern: RegExp }> = [
  { portalId: "greenhouse", hostPattern: /greenhouse\.io/ },
  { portalId: "workday", hostPattern: /myworkday(?:jobs|site)\.com/ },
  { portalId: "lever", hostPattern: /lever\.co/ },
  { portalId: "ashby", hostPattern: /ashbyhq\.com/ },
  { portalId: "icims", hostPattern: /icims\.com/ },
  { portalId: "successfactors", hostPattern: /(?:successfactors|sapsf)\.(?:com|eu)/ },
];

/** Minimal DOM query shim matching extension/test/portal.test.ts for static HTML checks. */
function makeDoc(html: string): QueryableDoc {
  interface MockNode {
    tag: string;
    attrs: Record<string, string>;
    classes: string[];
    textContent: string;
    src: string;
    href: string;
    getAttribute(name: string): string | null;
    classList: { contains(c: string): boolean };
  }
  const nodes: MockNode[] = [];
  const tagRegex = /<([a-zA-Z0-9]+)([^>]*)>/g;
  let match: RegExpExecArray | null;
  while ((match = tagRegex.exec(html)) !== null) {
    if (match[1]!.startsWith("/")) continue;
    const tag = match[1]!.toLowerCase();
    const attrString = match[2]!;
    const attrs: Record<string, string> = {};
    const attrRegex = /([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
    let attrMatch: RegExpExecArray | null;
    while ((attrMatch = attrRegex.exec(attrString)) !== null) {
      const key = attrMatch[1]!.toLowerCase();
      attrs[key] = attrMatch[2] ?? attrMatch[3] ?? attrMatch[4] ?? "";
    }
    const classes = (attrs["class"] || "").split(/\s+/).filter(Boolean);
    nodes.push({
      tag,
      attrs,
      classes,
      textContent: "",
      src: attrs["src"] || "",
      href: attrs["href"] || "",
      getAttribute(name: string) {
        return attrs[name.toLowerCase()] ?? null;
      },
      classList: {
        contains(c: string) {
          return classes.includes(c);
        },
      },
    });
  }

  function matchesOne(node: MockNode, sel: string): boolean {
    const s = sel.trim();
    if (!s) return false;
    if (s.includes(",")) return s.split(",").some(part => matchesOne(node, part));
    if (s.includes("#")) {
      const [t, id] = s.split("#");
      if (t && node.tag !== t.toLowerCase()) return false;
      return node.attrs["id"] === id;
    }
    if (s.startsWith(".")) return node.classList.contains(s.slice(1));
    if (s.includes("[")) {
      const tagPrefix = s.match(/^([a-zA-Z0-9]+)\[/);
      if (tagPrefix && node.tag !== tagPrefix[1]!.toLowerCase()) return false;
      const attrMatch = s.match(/\[([a-zA-Z0-9_-]+)(?:(\*?=)['"]?([^'"]*)['"]?)?\]/);
      if (attrMatch) {
        const [, attrName, op, expectedVal] = attrMatch;
        const actualVal = node.getAttribute(attrName!);
        if (actualVal === null) return false;
        if (!op) return true;
        if (op === "=") return actualVal === expectedVal;
        if (op === "*=") return actualVal.includes(expectedVal ?? "");
      }
    }
    if (/^[a-zA-Z0-9]+$/.test(s)) return node.tag === s.toLowerCase();
    return false;
  }

  return {
    querySelector(sel: string) {
      return nodes.find(n => matchesOne(n, sel)) ?? null;
    },
    querySelectorAll(sel: string) {
      return nodes.filter(n => matchesOne(n, sel));
    },
  };
}

const TEST_DIR = import.meta.dir;
const FIXTURE_MANIFEST_PATH = join(TEST_DIR, "fixtures/manifest.json");
const EXT_MANIFEST_PATH = join(TEST_DIR, "../static/manifest.json");

function loadFixtureManifest(): FixtureManifest {
  return JSON.parse(readFileSync(FIXTURE_MANIFEST_PATH, "utf8")) as FixtureManifest;
}

function loadExtensionManifest(): ExtensionManifest {
  return JSON.parse(readFileSync(EXT_MANIFEST_PATH, "utf8")) as ExtensionManifest;
}

describe("portal fixture matrix contract", () => {
  test("every target ATS portal in extension/static/manifest.json has a fixture entry in fixtures/manifest.json", () => {
    const extManifest = loadExtensionManifest();
    const contentMatches = extManifest.content_scripts.flatMap(cs => cs.matches);
    const fixtureManifest = loadFixtureManifest();
    const byPortal = new Map(fixtureManifest.portals.map(p => [p.portalId, p]));

    expect(fixtureManifest.portals.length).toBeGreaterThanOrEqual(TARGET_ATS_PORTALS.length);

    for (const target of TARGET_ATS_PORTALS) {
      const extHosts = contentMatches.filter(m => target.hostPattern.test(m));
      expect(extHosts.length, `${target.portalId} must be declared in extension/static/manifest.json`).toBeGreaterThan(0);

      const entry = byPortal.get(target.portalId);
      expect(entry, `${target.portalId} is missing from extension/test/fixtures/manifest.json`).toBeDefined();
      expect(entry!.fixtures.length, `${target.portalId} must list at least one fixture`).toBeGreaterThan(0);
      expect(entry!.fixtures).toContain(entry!.primaryFormFixture);
      for (const pattern of extHosts) {
        expect(entry!.manifestHostPatterns, `${target.portalId} manifestHostPatterns missing ${pattern}`).toContain(pattern);
      }
    }
  });

  test("every listed fixture file exists on disk and is non-empty", () => {
    const fixtureManifest = loadFixtureManifest();
    for (const entry of fixtureManifest.portals) {
      for (const relPath of entry.fixtures) {
        const abs = join(TEST_DIR, relPath);
        expect(existsSync(abs), `missing fixture file: ${relPath}`).toBe(true);
        const content = readFileSync(abs, "utf8");
        expect(content.trim().length, `empty fixture file: ${relPath}`).toBeGreaterThan(0);
      }
    }
  });

  test("detectPortal identifies the expected PortalId for every fixture in the matrix", () => {
    const fixtureManifest = loadFixtureManifest();
    for (const entry of fixtureManifest.portals) {
      const html = readFileSync(join(TEST_DIR, entry.primaryFormFixture), "utf8");
      const doc = makeDoc(html);
      const detected = detectPortal(doc, entry.sampleUrl);
      expect(detected.id, `${entry.portalId} (${entry.primaryFormFixture})`).toBe(entry.portalId);
      expect(detected.isATS, `${entry.portalId} should be recognized as ATS`).toBe(true);
      expect(detected.isJobBoard, `${entry.portalId} form fixture should not be a job board`).toBe(false);
    }
  });

  test("sanitized HTML fixtures in extension/test/fixtures/ contain zero external network assets, tracking scripts, or auth tokens", () => {
    const fixtureManifest = loadFixtureManifest();
    for (const entry of fixtureManifest.portals) {
      for (const relPath of entry.fixtures) {
        if (!relPath.startsWith("fixtures/")) continue;
        const html = readFileSync(join(TEST_DIR, relPath), "utf8");
        // Strip HTML comments before checking for remote URLs (header comments document capture provenance).
        const bodyOnly = html.replace(/<!--[\s\S]*?-->/g, "");
        expect(bodyOnly, `${relPath} must not load remote scripts, styles, images, or frames`).not.toMatch(
          /<(?:script|link|img|iframe|source|video|audio)\b[^>]*\b(?:src|href)\s*=\s*["']https?:\/\//i,
        );
        expect(bodyOnly, `${relPath} must not contain tracking scripts`).not.toMatch(
          /\b(?:googletagmanager|google-analytics|gtag|analytics\.js|fbevents|hotjar|segment\.com|doubleclick|recaptcha)\b/i,
        );
        expect(bodyOnly, `${relPath} must not contain auth tokens or secrets`).not.toMatch(
          /\b(?:Bearer\s+[A-Za-z0-9._-]{16,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|csrf[_-]?token["']?\s*[:=]\s*["']?[A-Za-z0-9_-]{16,})\b/i,
        );
      }
    }
  });
});
