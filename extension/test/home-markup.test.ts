import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The popup's header, tab bar and Home tab as markup: what must hold for them to fit,
// to stay accessible, and to keep working with the ids popup.ts binds.
const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
const ts = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf-8");
const home = html.slice(html.indexOf("<body>"), html.indexOf('<section id="tab-scraper"'));

describe("header and tab bar", () => {
  const tabs = [...html.matchAll(/<button class="tab-btn[^"]*" data-tab="(\w+)"[^>]*title="([^"]+)"[^>]*>([\s\S]*?)<\/button>/g)];

  test("five tabs keep their data-tab values, with short labels and the full name as a tooltip", () => {
    expect(tabs.map(t => t[1])).toEqual(["page", "scraper", "basics", "answers", "settings"]);
    expect(tabs.map(t => t[2])).toEqual(["Home &amp; Fill", "Job Scraper", "Your Basics", "Saved Answers", "Settings &amp; Data"]);
    const labels = tabs.map(t => /<span>([^<]+)<\/span>/.exec(t[3])![1]);
    expect(labels).toEqual(["Home", "Jobs", "Basics", "Answers", "Settings"]);
    // 494px wide, 8px padding each side, five equal tabs: 95px each; at 11px a label of 8 characters is about 50px.
    for (const l of labels) expect(l.length).toBeLessThanOrEqual(8);
  });

  test("tabs are exposed as a tablist, and the script keeps aria-selected in step", () => {
    expect(html).toContain('role="tablist"');
    expect(tabs.length).toBe(5);
    for (const t of tabs) expect(t[0]).toContain('role="tab"');
    expect(ts).toContain('setAttribute("aria-selected"');
  });

  test("no emoji in the header, tab bar or Home markup except the portal's own data-driven icon", () => {
    // The cards between the portal strip and the dashboard (portal, job, relevance, missed) belong to the job-card work; the rest is checked here.
    const mine = home.slice(0, home.indexOf('id="portal-card"')) + home.slice(home.indexOf('id="home-empty-card"'));
    expect(mine.match(/[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/gu) ?? []).toEqual([]);
  });

  test("icon-only and icon-first buttons have accessible names, and icons are hidden from assistive tech", () => {
    expect(home).toContain('id="btn-rescan" class="icon-btn" title="Re-scan current tab (⌥⇧R)" aria-label="Re-scan page"');
    for (const m of home.matchAll(/<svg class="ico[^"]*"([^>]*)>/g)) expect(m[1]).toContain('aria-hidden="true"');
  });

  test("buttons are real buttons: no inline handlers (MV3 CSP) and no clickable divs", () => {
    expect(home).not.toMatch(/\son(click|change|input|load)=/i);
    expect(home).not.toMatch(/<(div|span)[^>]*role="button"/);
  });
});

describe("Home tab states", () => {
  test("the tab declares its view, and each state's block starts hidden", () => {
    expect(home).toContain('id="tab-page" class="tab-pane active" data-view="idle"');
    for (const id of ["form-view", "form-extra", "job-area", "home-empty-card"]) {
      expect(home).toMatch(new RegExp(`id="${id}"[^>]*hidden`));
    }
  });

  test("the dashboard carries the profile card, quick actions and shortcut hints", () => {
    const dash = home.slice(home.indexOf('id="home-empty-card"'), home.indexOf('id="form-view"'));
    for (const id of ["home-profile", "profile-pct", "profile-track", "profile-bar", "profile-text", "profile-meta", "btn-profile-next", "btn-empty-rescan", "btn-goto-scraper", "btn-goto-basics", "btn-goto-answers", "answers-label", "home-title", "home-desc"]) {
      expect(dash).toContain(`id="${id}"`);
    }
    expect(dash).toContain("<kbd>⌥⇧R</kbd>");
    expect(dash).toContain("<kbd>⌥⇧F</kbd>");
    expect(dash).toContain('role="progressbar"');
  });

  test("the dashboard and form blocks use classes, not inline style attributes", () => {
    const mine = home.slice(home.indexOf('id="home-empty-card"'));
    expect(mine).not.toContain('style="');
  });

  test("Fill options are a native disclosure holding both toggles, closed by default", () => {
    const start = home.indexOf('<details id="fill-options"');
    const d = home.slice(start, home.indexOf("</details>", start));
    expect(d).not.toMatch(/<details[^>]*\sopen/);
    expect(d).toContain("<summary>Fill options</summary>");
    expect(d).toContain('id="overwrite"');
    expect(d).toContain('id="typeahead"');
  });

  test("Fill is one prominent action with Save and Clear beside it", () => {
    const row = home.slice(home.indexOf('class="fill-row"'), home.indexOf('id="fill-options"'));
    expect(row.indexOf('id="fill"')).toBeLessThan(row.indexOf('id="save"'));
    expect(row.indexOf('id="save"')).toBeLessThan(row.indexOf('id="clear-marks"'));
    expect(row.match(/class="hero-cta"/g)?.length).toBe(1);
    for (const id of ["fill", "save"]) expect(row).toMatch(new RegExp(`id="${id}"[\\s\\S]*?<span class="lbl">`));
  });

  test("every id popup.ts binds at load exists, so no handler throws at start-up", () => {
    const bound = new Set([...ts.matchAll(/\$\(\s*["']#([\w-]+)["']\s*\)\s*\.(?:onclick|onchange|oninput)\s*=/g)].map(m => m[1]!));
    expect(bound.size).toBeGreaterThan(5);
    for (const id of bound) expect(html).toContain(`id="${id}"`);
    // The import button is opened from the script (MV3 drops inline handlers). #import stays the file input.
    expect(bound.has("import-btn")).toBe(true);
    for (const id of ["home-title", "home-desc", "home-profile", "form-view", "form-extra", "job-area", "job-actions", "job-track", "missed-card"]) {
      expect(html).toContain(`id="${id}"`);
    }
  });

  test("the resume card stays available when the site is off or the scan failed, and stays hidden on an idle page", () => {
    expect(html).toContain('#tab-page[data-view="idle"] > #resume { display: none; }');
    expect(html).toContain('#tab-page:is([data-view="disabled"], [data-view="error"]) > #resume { order: 2; }');
    expect(html).not.toContain('[data-view="disabled"], [data-view="error"]) > #resume { display: none; }');
    expect(html).not.toContain('[data-view="error"]) > #resume { display: none; }');
  });

  test("status is a polite live region with a tone attribute", () => {
    expect(html).toContain('id="status" role="status" aria-live="polite" data-tone="info"');
    for (const tone of ["ok", "warn", "error"]) expect(html).toContain(`#status[data-tone="${tone}"]`);
  });

  test("toast and basic-status are atomic polite live regions", () => {
    const toastTag = html.match(/<[^>]*id="toast"[^>]*>/)?.[0] ?? "";
    const basicStatusTag = html.match(/<[^>]*id="basic-status"[^>]*>/)?.[0] ?? "";
    for (const tag of [toastTag, basicStatusTag]) {
      expect(tag).toContain('role="status"');
      expect(tag).toContain('aria-live="polite"');
      expect(tag).toContain('aria-atomic="true"');
    }
  });

  test("all 10 section cards use h2 headings without nested buttons", () => {
    expect(html).toContain(".section-card-title h2 {");
    const h2Titles = [...html.matchAll(/<h2 class="section-card-title"[^>]*>[\s\S]*?<\/h2>/g)];
    const divTitles = [...html.matchAll(/<div class="section-card-title"[^>]*>([\s\S]*?)<\/div>/g)];
    expect(h2Titles.length).toBe(5);
    expect(divTitles.length).toBe(5);
    expect(h2Titles.length + divTitles.length).toBe(10);
    for (const m of divTitles) {
      expect(m[1]).toMatch(/<h2\b[^>]*>[\s\S]*?<\/h2>/);
    }
    const allH2s = [...html.matchAll(/<h2\b[^>]*>([\s\S]*?)<\/h2>/g)];
    expect(allH2s.length).toBeGreaterThanOrEqual(10);
    for (const h2 of allH2s) {
      expect(h2[1]).not.toMatch(/<button\b/i);
    }
  });

  test("every static decorative emoji in popup.html is hidden from assistive technology", () => {
    const body = html.slice(html.indexOf("<body>"));
    const emojiRe = /\p{Extended_Pictographic}/gu;
    const allEmojis = body.match(emojiRe) ?? [];
    expect(allEmojis.length).toBeGreaterThanOrEqual(7);
    const hiddenEmojiContainers = [...body.matchAll(/<(span|div)\b[^>]*aria-hidden="true"[^>]*>([^<]*)<\/\1>/g)];
    const hiddenEmojis = hiddenEmojiContainers.flatMap(m => m[2].match(emojiRe) ?? []);
    expect(hiddenEmojis.length).toBe(allEmojis.length);
  });

  test("focus is visible and colour tokens give readable text on the accent", () => {
    expect(html).toContain("button:focus-visible, summary:focus-visible");
    expect(html).toContain("--accent: #047857;"); // white text on it: 5.5:1
  });

  test("focus-visible styles cover all interactive controls without suppressing outlines", () => {
    expect(html).not.toMatch(/outline\s*:\s*none/i);
    const focusRule = /([^{}]*:focus-visible[^{}]*)\{([^}]*)\}/.exec(
      html.slice(html.indexOf("button:focus-visible, summary:focus-visible"))
    );
    expect(focusRule).not.toBeNull();
    const selectors = focusRule![1]!;
    const declarations = focusRule![2]!;
    for (const sel of ["button:focus-visible", "summary:focus-visible", "input:focus-visible", "textarea:focus-visible", "select:focus-visible", "a:focus-visible"]) {
      expect(selectors).toContain(sel);
    }
    expect(declarations).toContain("outline: 2px solid var(--accent-text)");
    expect(declarations).toContain("outline-offset: 2px");
  });

  test("focused input borders use high-contrast --accent-text instead of low-contrast --ok", () => {
    const gridFocus = /\.grid input:focus,\s*\.grid select:focus\s*\{([^}]*)\}/.exec(html);
    expect(gridFocus).not.toBeNull();
    expect(gridFocus![1]).toContain("border-color: var(--accent-text)");
    expect(gridFocus![1]).not.toContain("border-color: var(--ok)");

    const searchFocus = /input\[type=search\]:focus\s*\{([^}]*)\}/.exec(html);
    expect(searchFocus).not.toBeNull();
    expect(searchFocus![1]).toContain("border-color: var(--accent-text)");
    expect(searchFocus![1]).not.toContain("border-color: var(--ok)");
  });

  test("popup markup has no inline onclick (MV3 CSP drops it)", () => {
    expect(html).not.toContain("onclick");
  });

  test("variant buttons define explicit hover and active rules that beat generic button states", () => {
    expect(html).toContain("button.accent:hover:not(:disabled)");
    expect(html).toContain("button.accent:active:not(:disabled)");
    expect(html).toContain("button.primary:active:not(:disabled)");
    expect(html).toContain("button.danger:active:not(:disabled)");
    expect(html).toContain(".hero-cta:active:not(:disabled)");
  });

  test("job-meta-row aligns company text and copy buttons on one row with ellipsis truncation", () => {
    const metaRow = /\.job-meta-row\s*\{([^}]*)\}/.exec(html);
    expect(metaRow).not.toBeNull();
    expect(metaRow![1]).toContain("display: flex");
    expect(metaRow![1]).toContain("align-items: center");
    expect(metaRow![1]).toContain("justify-content: space-between");
    expect(metaRow![1]).toContain("gap: 8px");

    const company = /#job-company-text\s*\{([^}]*)\}/.exec(html);
    expect(company).not.toBeNull();
    expect(company![1]).toContain("flex: 1");
    expect(company![1]).toContain("min-width: 0");
    expect(company![1]).toContain("text-overflow: ellipsis");

    const actions = /\.job-meta-actions\s*\{([^}]*)\}/.exec(html);
    expect(actions).not.toBeNull();
    expect(actions![1]).toContain("flex-shrink: 0");
  });

  test("relevance progress bar gradients use theme tokens without hardcoded hex values", () => {
    const okFill = /\.rel-bar-fill\.fill-ok\s*\{([^}]*)\}/.exec(html);
    const revFill = /\.rel-bar-fill\.fill-rev\s*\{([^}]*)\}/.exec(html);
    expect(okFill).not.toBeNull();
    expect(revFill).not.toBeNull();
    expect(okFill![1]).toContain("var(--ok)");
    expect(okFill![1]).toContain("var(--ok-dark)");
    expect(okFill![1]).not.toMatch(/#[0-9a-f]{3,8}/i);
    expect(revFill![1]).toContain("var(--rev)");
    expect(revFill![1]).toContain("var(--rev-dark)");
    expect(revFill![1]).not.toMatch(/#[0-9a-f]{3,8}/i);
  });

  test("toast uses theme tokens instead of hardcoded dark hex colors", () => {
    const toastRule = /\.toast\s*\{([^}]*)\}/.exec(html);
    expect(toastRule).not.toBeNull();
    expect(toastRule![1]).toContain("background: var(--text)");
    expect(toastRule![1]).toContain("color: var(--bg)");
    expect(toastRule![1]).not.toMatch(/#[0-9a-f]{3,8}/i);
  });
});
