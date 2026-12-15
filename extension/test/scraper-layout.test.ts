import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
const css = html.slice(html.indexOf("<style>"), html.indexOf("</style>"));
const start = html.indexOf('<section id="tab-scraper"');
const end = html.indexOf('<section id="tab-basics"');
const pane = html.slice(start, end);

describe("Jobs tab sticky header split and unified search inputs", () => {
  test("splits .scraper-head (non-sticky controls) from .scraper-sticky (sticky filter bar)", () => {
    const headRule = /\.scraper-head\s*\{([^}]*)\}/.exec(css);
    expect(headRule).not.toBeNull();
    expect(headRule![1]).not.toContain("position: sticky");

    const stickyRule = /\.scraper-sticky\s*\{([^}]*)\}/.exec(css);
    expect(stickyRule).not.toBeNull();
    expect(stickyRule![1]).toContain("position: sticky");
    expect(stickyRule![1]).toContain("top: 0");

    const headStart = pane.indexOf('<div class="scraper-head">');
    const stickyStart = pane.indexOf('<div class="scraper-sticky">');
    const listStart = pane.indexOf('<div id="scraper-list"');
    expect(headStart).toBeGreaterThan(-1);
    expect(stickyStart).toBeGreaterThan(headStart);
    expect(listStart).toBeGreaterThan(stickyStart);

    const headBlock = pane.slice(headStart, stickyStart);
    const stickyBlock = pane.slice(stickyStart, listStart);

    // Non-sticky top section holds scrape actions, daily toggle, tools, disclosure, and status notes.
    for (const id of ["scrape-page-btn", "scraper-save", "scraper-save-search", "scraper-scope", "scraper-save-result"]) {
      expect(headBlock).toContain(`id="${id}"`);
    }
    expect(headBlock).toContain('class="scraper-sub"');

    // Sticky bar holds only the filter input and match chips/count.
    expect(stickyBlock).toContain('class="filter-input-wrap scraper-search"');
    expect(stickyBlock).toContain('id="scraper-filter"');
    expect(stickyBlock).toContain('class="scraper-meta"');
    expect(stickyBlock).toContain('id="scraper-count"');
    expect(stickyBlock).not.toContain('id="scrape-page-btn"');
    expect(stickyBlock).not.toContain('id="scraper-scope"');
    expect(stickyBlock).not.toContain('id="scraper-save-result"');
    expect(stickyBlock).not.toContain('class="jobsite-search"');
  });

  test("wraps .jobsite-search inside a collapsed native <details> disclosure with Search job sites summary", () => {
    const detailsMatch = /<details\b([^>]*)>([\s\S]*?)<\/details>/.exec(pane);
    expect(detailsMatch).not.toBeNull();
    expect(detailsMatch![1]).not.toMatch(/\bopen\b/);
    const inner = detailsMatch![2]!;
    expect(inner).toContain("<summary>Search job sites</summary>");
    expect(inner).toContain('class="jobsite-search"');
    expect(inner).toContain('id="jobsite-q"');
    expect(inner).toContain('id="jobsite-loc"');
    for (const site of ["linkedin", "glassdoor", "naukri"]) {
      expect(inner).toContain(`data-jobsite="${site}"`);
    }
  });

  test("scopes 28px search left padding to .filter-input-wrap and shares token styles across jobsite inputs", () => {
    const sharedInputRule = /input\[type=search\],\s*\.jobsite-row input\s*\{([^}]*)\}/.exec(css);
    expect(sharedInputRule).not.toBeNull();
    expect(sharedInputRule![1]).toContain("padding: 6px 8px");
    expect(sharedInputRule![1]).toContain("border-radius: var(--radius-sm)");
    expect(sharedInputRule![1]).toContain("border: 1px solid var(--border-control)");
    expect(sharedInputRule![1]).toContain("background: var(--surface)");
    expect(sharedInputRule![1]).toContain("color: var(--text)");
    expect(sharedInputRule![1]).toContain("font-size: 12px");

    const wrappedPaddingRule = /\.filter-input-wrap input\[type=search\]\s*\{([^}]*)\}/.exec(css);
    expect(wrappedPaddingRule).not.toBeNull();
    expect(wrappedPaddingRule![1]).toContain("padding-left: 28px");

    const focusRule = /\.jobsite-row input:focus,\s*input\[type=search\]:focus\s*\{([^}]*)\}/.exec(css);
    expect(focusRule).not.toBeNull();
    expect(focusRule![1]).toContain("border-color: var(--accent-text)");
    expect(focusRule![1]).toContain("box-shadow: 0 0 0 2px var(--ok-bg)");
  });
});
